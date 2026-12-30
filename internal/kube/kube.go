// Package kube reads and changes the desktops of one namespace.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

var (
	vms       = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachines"}
	instances = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}
	leases    = schema.GroupVersionResource{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}
	secrets   = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

// leaseSeconds only shows on the Lease. Corral never takes over a Lease that
// somebody else holds, not even an old one.
const leaseSeconds = 3600

// Cluster is the desktops of one namespace.
type Cluster struct {
	ns  string
	dyn dynamic.Interface
	sub *rest.RESTClient // KubeVirt's start and stop
	cfg *rest.Config
	now func() time.Time
}

// Connect uses the Pod's own account in a cluster, and else the kubeconfig.
func Connect(kubeContext, namespace string) (*Cluster, error) {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	client, err := powerClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Cluster{ns: namespace, dyn: dyn, sub: client, cfg: cfg, now: time.Now}, nil
}

// powerClient is for the start and stop of VMs. KubeVirt does not say what those
// answer with, so it refuses (406) who does not accept anything.
func powerClient(cfg *rest.Config) (*rest.RESTClient, error) {
	sub := dynamic.ConfigFor(cfg)
	sub.APIPath = "/apis"
	sub.GroupVersion = &schema.GroupVersion{Group: "subresources.kubevirt.io", Version: "v1"}
	sub.AcceptContentTypes = "application/json, */*"
	return rest.RESTClientFor(sub)
}

func text(o *unstructured.Unstructured, path ...string) string {
	s, _, _ := unstructured.NestedString(o.Object, path...) //nolint:errcheck // another type is no text
	return s
}

func toVM(o *unstructured.Unstructured) desk.VM {
	labels, notes := o.GetLabels(), o.GetAnnotations()
	vm := desk.VM{
		Name: o.GetName(), UID: string(o.GetUID()),
		Pool: labels[desk.LabelPool], Fleet: labels[desk.LabelFleet],
		Assigned: notes[desk.LabelAssigned],
	}
	if vm.Assigned == "" {
		vm.Assigned = labels[desk.LabelAssigned]
	}
	vm.CredentialEnds, _ = time.Parse(time.RFC3339, notes[desk.AnnoCredentialEnds]) //nolint:errcheck // zero is not known
	vm.Limit, _ = time.ParseDuration(notes[desk.AnnoLimit])                         //nolint:errcheck // zero is none
	vm.Hours = notes[desk.AnnoHours]
	return vm
}

// inFleet reports whether a member of a pool is prepared to join.
func inFleet(o *unstructured.Unstructured) bool {
	labels := o.GetLabels()
	made := labels[desk.LabelFor]
	return labels[desk.LabelFleet] != "" && labels[desk.LabelMode] != "ephemeral" && (made == "" || made == labels[desk.LabelPool])
}

// VMs lists the members of the pools that joined. One that joined not, because it was
// made later, has no fleet.
func (c *Cluster) VMs(ctx context.Context) ([]desk.VM, error) {
	var out []desk.VM
	stopped, joined := map[string]bool{}, map[string]bool{}
	err := c.each(ctx, vms, metav1.ListOptions{LabelSelector: desk.LabelPool}, func(o *unstructured.Unstructured) error {
		if o.GetLabels()[desk.LabelMode] == "ephemeral" {
			return nil
		}
		vm := toVM(o)
		if inFleet(o) {
			joined[vm.Pool] = true
		} else {
			vm.Fleet = ""
		}
		out = append(out, vm)
		stopped[o.GetName()] = text(o, "status", "printableStatus") == "Stopped"
		return nil
	})
	if err != nil {
		return nil, err
	}
	out = slices.DeleteFunc(out, func(vm desk.VM) bool { return !joined[vm.Pool] })
	type instance struct{ phase, uuid string }
	running := map[string]instance{}
	err = c.each(ctx, instances, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		running[o.GetName()] = instance{text(o, "status", "phase"), text(o, "spec", "domain", "firmware", "uuid")}
		return nil
	})
	if err != nil {
		return nil, err
	}
	claims := map[string]*desk.Lease{}
	err = c.each(ctx, leases, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		claims[o.GetName()] = toLease(o)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		vm := &out[i]
		// KubeVirt keeps the instance of a VM that crashed, or that somebody turned
		// off from the inside, until the next start.
		ended := true
		if vmi, ok := running[vm.Name]; ok {
			vm.Ready, ended = vmi.phase == "Running", vmi.phase == "Succeeded" || vmi.phase == "Failed"
			vm.BoardUUID = vmi.uuid
		}
		vm.Stopped = ended && stopped[vm.Name]
		vm.Lease = claims[desk.LeasePrefix+vm.Name]
	}
	return out, nil
}

func toLease(o *unstructured.Unstructured) *desk.Lease {
	notes := o.GetAnnotations()
	l := &desk.Lease{
		Holder: text(o, "spec", "holderIdentity"), Version: o.GetResourceVersion(),
		Ready: notes[desk.AnnoUpdateReady], Now: notes[desk.AnnoUpdateNow],
		Over: notes[desk.AnnoStoppedAt] != "", Began: notes[desk.AnnoBorrowed] != "",
		Mark: desk.ParseMark(notes[desk.AnnoMark]),
	}
	l.By, _ = time.Parse(time.RFC3339, notes[desk.AnnoUpdateBy])              //nolint:errcheck // zero is none
	l.Since, _ = time.Parse(time.RFC3339Nano, text(o, "spec", "acquireTime")) //nolint:errcheck // zero is very old
	return l
}

// UIDs lists all VMs of the namespace, in a pool or not.
func (c *Cluster) UIDs(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	err := c.each(ctx, vms, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		uid := string(o.GetUID())
		if uid == "" {
			return fmt.Errorf("the VM %s has no UID", o.GetName())
		}
		out[uid] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Cluster) power(ctx context.Context, vm, verb string) error {
	err := c.sub.Put().Namespace(c.ns).Resource("virtualmachines").Name(vm).SubResource(verb).
		Body([]byte("{}")).Do(ctx).Error()
	if apierrors.IsConflict(err) {
		return nil // it is on its way already; the next round looks again
	}
	return err
}

// Start starts a VM.
func (c *Cluster) Start(ctx context.Context, vm string) error { return c.power(ctx, vm, "start") }

// Stop shuts a VM down.
func (c *Cluster) Stop(ctx context.Context, vm string) error { return c.power(ctx, vm, "stop") }

func (c *Cluster) lease(vm desk.VM) *unstructured.Unstructured {
	now := c.now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "coordination.k8s.io/v1", "kind": "Lease",
		// Without Corral's member label, Corral does not take this for a person's
		// session, and its time limits for sessions do not end it.
		"metadata": map[string]any{
			"name": desk.LeasePrefix + vm.Name, "namespace": c.ns,
			"labels": map[string]any{desk.LabelReserved: vm.Name},
		},
		"spec": map[string]any{
			"holderIdentity": desk.Holder, "acquireTime": now, "renewTime": now, "leaseDurationSeconds": int64(leaseSeconds),
		},
	}}
}

// Acquire makes the Lease. The first writer wins, so this and Corral cannot
// both have a desktop.
func (c *Cluster) Acquire(ctx context.Context, vm desk.VM) (bool, error) {
	_, err := c.dyn.Resource(leases).Namespace(c.ns).Create(ctx, c.lease(vm), metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return false, nil
	}
	return err == nil, err
}

// Renew sets the time of our Lease to now.
func (c *Cluster) Renew(ctx context.Context, vm desk.VM) error {
	l := c.lease(vm)
	l.SetResourceVersion(vm.Lease.Version)
	_, err := c.dyn.Resource(leases).Namespace(c.ns).Update(ctx, l, metav1.UpdateOptions{})
	return err
}

// Offer writes on the Lease of the person who has the VM. Corral shows it.
func (c *Cluster) Offer(ctx context.Context, vm desk.VM, version string, by time.Time) error {
	marks := map[string]any{desk.AnnoUpdateReady: version, desk.AnnoUpdateBy: nil}
	if version == "" {
		marks = map[string]any{desk.AnnoUpdateReady: nil, desk.AnnoUpdateNow: nil, desk.AnnoUpdateBy: nil}
	} else if !by.IsZero() {
		marks[desk.AnnoUpdateBy] = by.UTC().Format(time.RFC3339)
	}
	_, err := c.mark(ctx, vm, marks)
	return err
}

// Borrow writes the mark that Corral also has for its own stops and releases on a person's Lease.
func (c *Cluster) Borrow(ctx context.Context, vm desk.VM, until time.Time) (bool, error) {
	return c.mark(ctx, vm, map[string]any{desk.AnnoMark: desk.UpdateMark(until), desk.AnnoBorrowed: nil})
}

// Begin writes that the borrowed desktop runs for us.
func (c *Cluster) Begin(ctx context.Context, vm desk.VM) error {
	_, err := c.mark(ctx, vm, map[string]any{desk.AnnoBorrowed: "true"})
	return err
}

// Return takes both marks away.
func (c *Cluster) Return(ctx context.Context, vm desk.VM) error {
	_, err := c.mark(ctx, vm, map[string]any{desk.AnnoMark: nil, desk.AnnoBorrowed: nil})
	return err
}

// mark changes annotations of a person's Lease. It is false when somebody has
// changed the Lease since: the next round looks again.
func (c *Cluster) mark(ctx context.Context, vm desk.VM, marks map[string]any) (bool, error) {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": vm.Lease.Version, "annotations": marks}})
	if err != nil {
		return false, err
	}
	_, err = c.dyn.Resource(leases).Namespace(c.ns).Patch(ctx, desk.LeasePrefix+vm.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// Release deletes our Lease.
func (c *Cluster) Release(ctx context.Context, vm desk.VM) error {
	if vm.Lease == nil || vm.Lease.Holder != desk.Holder {
		return fmt.Errorf("the claim on %s is not ours", vm.Name)
	}
	err := c.dyn.Resource(leases).Namespace(c.ns).Delete(ctx, desk.LeasePrefix+vm.Name,
		metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &vm.Lease.Version}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
