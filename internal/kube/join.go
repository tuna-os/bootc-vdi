package kube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

// diskName is the disk that carries the credential into the VM.
const diskName = "bootc-vdi-join"

// Join marks the members of a pool for a fleet, and gives them the agent's
// configuration through cloud-init. It is safe to run again, for example after
// the pool grew or for a new credential. ends is the end date of the credential,
// or zero when it is not known.
//
// The template of the pool gets the same, so that new desktops have it from the start.
// The second result says why it did not.
func (c *Cluster) Join(ctx context.Context, pool, fleet string, agentConfig []byte, ends time.Time) ([]string, string, error) {
	secret := pool + "-bootc-vdi"
	var members []string
	// Look at all of them before the first change.
	err := c.each(ctx, vms, metav1.ListOptions{LabelSelector: desk.LabelPool + "=" + pool}, func(o *unstructured.Unstructured) error {
		members = append(members, o.GetName())
		_, err := joinPatch(o, pool, fleet, secret, ends)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if len(members) == 0 {
		return nil, "", fmt.Errorf("pool %q has no desktops in namespace %s", pool, c.ns)
	}
	template, why, err := c.template(ctx, pool)
	if err != nil {
		return nil, "", err
	}
	if err := c.applySecret(ctx, secret, userData(agentConfig)); err != nil {
		return nil, "", err
	}
	names := make([]string, 0, len(members))
	var errs []error
	for _, name := range members {
		err := c.joinOne(ctx, name, pool, fleet, secret, ends)
		switch {
		case err == nil:
			names = append(names, name)
		case !apierrors.IsNotFound(err): // deleted since then
			errs = append(errs, fmt.Errorf("changing %s: %w", name, err))
		}
	}
	if template == nil || len(errs) > 0 {
		return names, why, errors.Join(errs...)
	}
	if err := c.joinOne(ctx, template.GetName(), pool, fleet, secret, ends); err != nil {
		return names, "", fmt.Errorf("changing the template %s: %w", template.GetName(), err)
	}
	return names, "", nil
}

// poolPrefix is the name of Corral's ConfigMap for a pool, without the pool.
const poolPrefix = "corral-vdi-pool-"

// template is the VM that Corral clones the new desktops of pool from. It is nil, with
// the reason, when nobody knows it or when it is not for this pool alone.
func (c *Cluster) template(ctx context.Context, pool string) (*unstructured.Unstructured, string, error) {
	from := map[string]string{}
	err := c.each(ctx, configMaps, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		if name, ok := strings.CutPrefix(o.GetName(), poolPrefix); ok {
			var spec struct {
				Source struct {
					From string `json:"from"`
				} `json:"source"`
			}
			if err := json.Unmarshal([]byte(text(o, "data", "spec")), &spec); err != nil && name == pool {
				return fmt.Errorf("reading Corral's settings of pool %s: %w", pool, err)
			}
			from[name] = spec.Source.From
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	name := from[pool]
	if name == "" {
		return nil, "Corral does not know the template of this pool", nil
	}
	for other, theirs := range from {
		if other != pool && theirs == name {
			return nil, fmt.Sprintf("pool %s has the same template, %s", other, name), nil
		}
	}
	o, err := c.dyn.Resource(vms).Namespace(c.ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, "its template " + name + " was deleted", nil
	}
	return o, "", err
}

// joinOne reads the VM and changes it. KubeVirt and Corral change VMs too: if one
// of them did so in between, it begins again.
func (c *Cluster) joinOne(ctx context.Context, name, pool, fleet, secret string, ends time.Time) error {
	api := c.dyn.Resource(vms).Namespace(c.ns)
	changed := func(err error) bool { return apierrors.IsConflict(err) || apierrors.IsInvalid(err) } // a "test" that fails is "invalid"
	return retry.OnError(retry.DefaultBackoff, changed, func() error {
		o, err := api.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		patch, err := joinPatch(o, pool, fleet, secret, ends)
		if err != nil {
			return err
		}
		_, err = api.Patch(ctx, name, types.JSONPatchType, patch, metav1.PatchOptions{})
		return err
	})
}

// userData puts the agent's configuration where the agent looks for it.
// cloud-init writes files only at the first start of a VM. bootcmd runs at each
// start, so a desktop that did not get in with an old credential takes the new
// one. A desktop that has joined has agent.crt and stays as it is.
func userData(agentConfig []byte) string {
	const file = "/etc/flightctl/config.yaml"
	config := base64.StdEncoding.EncodeToString(agentConfig)
	return "#cloud-config\nwrite_files:\n  - path: " + file + "\n    permissions: \"0600\"\n" +
		"    encoding: b64\n    content: " + config + "\n" +
		"bootcmd:\n  - |\n" +
		"    if [ ! -e /var/lib/flightctl/certs/agent.crt ] && [ -e " + file + " ] &&\n" +
		"       [ \"$(base64 -w0 <" + file + ")\" != '" + config + "' ]; then\n" +
		"      echo '" + config + "' | base64 -d >" + file + "\n" +
		"      systemctl --no-block try-restart flightctl-agent.service\n" +
		"    fi\n"
}

func (c *Cluster) applySecret(ctx context.Context, name, data string) error {
	o := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata":   map[string]any{"name": name, "namespace": c.ns},
		"stringData": map[string]any{"userdata": data},
	}}
	_, err := c.dyn.Resource(secrets).Namespace(c.ns).Apply(ctx, name, o, metav1.ApplyOptions{FieldManager: desk.Holder, Force: true})
	return err
}

// joinPatch is the change to one VM: its labels, the end date of the credential, and
// the disk if it is missing. It fails if the VM is no longer the one that was read.
func joinPatch(vm *unstructured.Unstructured, pool, fleet, secret string, ends time.Time) ([]byte, error) {
	name := vm.GetName()
	if vm.GetLabels()[desk.LabelMode] == "ephemeral" {
		return nil, fmt.Errorf("%s is made new for each session, so it must not join: build its pool from the new image instead", name)
	}
	base := []string{"spec", "template", "spec"}
	volumes, _, err := unstructured.NestedSlice(vm.Object, append(base, "volumes")...)
	if err != nil {
		return nil, err
	}
	disks, _, err := unstructured.NestedSlice(vm.Object, append(base, "domain", "devices", "disks")...)
	if err != nil {
		return nil, err
	}
	if len(volumes) == 0 || len(disks) == 0 {
		return nil, fmt.Errorf("%s has no disk", name)
	}
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	ops := []op{{"test", "/metadata/resourceVersion", vm.GetResourceVersion()}}
	if vm.GetLabels() == nil {
		ops = append(ops, op{"add", "/metadata/labels", map[string]any{}})
	}
	ops = append(ops, op{"add", "/metadata/labels/bootc-vdi.corral.dev~1fleet", fleet},
		op{"add", "/metadata/labels/bootc-vdi.corral.dev~1pool", pool})
	const endsPath = "/metadata/annotations/bootc-vdi.corral.dev~1credential-ends"
	if _, has := vm.GetAnnotations()[desk.AnnoCredentialEnds]; !ends.IsZero() {
		if vm.GetAnnotations() == nil {
			ops = append(ops, op{"add", "/metadata/annotations", map[string]any{}})
		}
		ops = append(ops, op{"add", endsPath, ends.UTC().Format(time.RFC3339)})
	} else if has {
		ops = append(ops, op{Op: "remove", Path: endsPath})
	}
	for _, v := range volumes {
		volume, _ := v.(map[string]any)
		if volume["name"] == diskName {
			return json.Marshal(ops)
		}
		if volume["cloudInitNoCloud"] != nil || volume["cloudInitConfigDrive"] != nil {
			return nil, fmt.Errorf("%s has cloud-init data of its own already", name)
		}
	}
	ops = append(ops,
		op{"add", "/spec/template/spec/domain/devices/disks/-", map[string]any{"name": diskName, "disk": map[string]any{"bus": "virtio"}}},
		op{"add", "/spec/template/spec/volumes/-", map[string]any{
			"name": diskName, "cloudInitNoCloud": map[string]any{"secretRef": map[string]any{"name": secret}},
		}})
	return json.Marshal(ops)
}

// Limit writes on each member of a pool how long an update waits for a person. 0
// takes the limit away.
func (c *Cluster) Limit(ctx context.Context, pool string, limit time.Duration) (int, error) {
	if limit > 0 {
		return c.note(ctx, pool, desk.AnnoLimit, limit.String())
	}
	return c.note(ctx, pool, desk.AnnoLimit, "")
}

// Hours writes on each member of a pool when its updates may begin. No hours means
// that they may at any time.
func (c *Cluster) Hours(ctx context.Context, pool, hours string) (int, error) {
	return c.note(ctx, pool, desk.AnnoHours, hours)
}

// note writes an annotation on each member of a pool that joins, and on its template,
// which new members come from. An empty value takes it away. It counts the members.
func (c *Cluster) note(ctx context.Context, pool, key, value string) (int, error) {
	var members, templates []string
	err := c.each(ctx, vms, metav1.ListOptions{LabelSelector: desk.LabelFleet}, func(o *unstructured.Unstructured) error {
		switch labels := o.GetLabels(); {
		case labels[desk.LabelPool] == pool && inFleet(o):
			members = append(members, o.GetName())
		case labels[desk.LabelPool] == "" && labels[desk.LabelFor] == pool:
			templates = append(templates, o.GetName())
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(members) == 0 {
		return 0, fmt.Errorf("pool %q has no desktops in namespace %s that join a fleet: run corral bootc-vdi join first", pool, c.ns)
	}
	var to any
	if value != "" {
		to = value
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{key: to}}})
	if err != nil {
		return 0, err
	}
	for i, name := range append(templates, members...) {
		if _, err := c.dyn.Resource(vms).Namespace(c.ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return max(0, i-len(templates)), fmt.Errorf("changing %s: %w. Run the command again", name, err)
		}
	}
	return len(members), nil
}

// UpdateNow says yes in the name of the person who has the desktop, as Corral's
// Update button does. It returns the version.
func (c *Cluster) UpdateNow(ctx context.Context, vm string) (string, error) {
	l, err := c.dyn.Resource(leases).Namespace(c.ns).Get(ctx, desk.LeasePrefix+vm, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", fmt.Errorf("nobody has %s, so it updates by itself", vm)
	}
	if err != nil {
		return "", err
	}
	version := l.GetAnnotations()[desk.AnnoUpdateReady]
	if version == "" {
		return "", fmt.Errorf("no update waits for %s", vm)
	}
	lease := &desk.Lease{Version: l.GetResourceVersion()}
	_, err = c.mark(ctx, desk.VM{Name: vm, Lease: lease}, map[string]any{desk.AnnoUpdateNow: version})
	return version, err
}
