package kube

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	kubevirts       = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "kubevirts"}
	storageClasses  = schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "storageclasses"}
	snapshotClasses = schema.GroupVersionResource{Group: "snapshot.storage.k8s.io", Version: "v1", Resource: "volumesnapshotclasses"}
)

// The answers to one question of a check.
const (
	Good    = "ok"
	Missing = "missing"
	Unknown = "unknown" // nobody could look
)

// Check is one thing that desktops need.
type Check struct {
	Name   string `json:"name"`
	Is     string `json:"is"`
	Detail string `json:"detail"`
}

func good(name, format string, args ...any) Check {
	return Check{name, Good, fmt.Sprintf(format, args...)}
}

func missing(name, format string, args ...any) Check {
	return Check{name, Missing, fmt.Sprintf(format, args...)}
}

// Unclear is a check that could not look. That is never the same as good.
func Unclear(name string, err error) Check {
	return Check{name, Unknown, "could not look: " + err.Error()}
}

// all lists a resource in all namespaces. A cluster that does not know the resource
// has none.
func (c *Cluster) all(ctx context.Context, what schema.GroupVersionResource, opts metav1.ListOptions) ([]unstructured.Unstructured, error) {
	list, err := c.dyn.Resource(what).List(ctx, opts)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// Requirements looks at what a pool needs from the cluster, and changes nothing. An
// empty storageClass is the default one.
func (c *Cluster) Requirements(ctx context.Context, storageClass string) []Check {
	out := c.kubeVirt(ctx)
	out = append(out, c.storage(ctx, storageClass)...)
	out = append(out, c.namespace(ctx), c.flightControl(ctx))
	return append(out, c.corral(ctx)...)
}

func (c *Cluster) kubeVirt(ctx context.Context) []Check {
	const name, snapshots = "KubeVirt", "KubeVirt's snapshots"
	found, err := c.all(ctx, kubevirts, metav1.ListOptions{})
	switch {
	case err != nil:
		return []Check{Unclear(name, err)}
	case len(found) == 0:
		return []Check{missing(name, "install it: https://kubevirt.io/user-guide/cluster_admin/installation/")}
	}
	kv := &found[0]
	version := text(kv, "status", "observedKubeVirtVersion")
	out := []Check{good(name, "%s", version)}
	if phase := text(kv, "status", "phase"); phase != "Deployed" {
		out[0] = missing(name, "it is not ready: its phase is %q", phase)
	}
	if !snapshotsOn(kv, version) {
		return append(out, missing(snapshots, "clones are snapshots. Add Snapshot to spec.configuration.developerConfiguration.featureGates of KubeVirt %s/%s", kv.GetNamespace(), kv.GetName()))
	}
	return append(out, good(snapshots, "on"))
}

// snapshotsOn is whether KubeVirt lets VMs have snapshots. From 1.9 on, it does if
// nobody turned them off.
func snapshotsOn(kv *unstructured.Unstructured, version string) bool {
	gates := func(key string) []string {
		list, _, _ := unstructured.NestedStringSlice(kv.Object, "spec", "configuration", "developerConfiguration", key) //nolint:errcheck // another type is no list
		return list
	}
	if slices.Contains(gates("disabledFeatureGates"), "Snapshot") {
		return false
	}
	return slices.Contains(gates("featureGates"), "Snapshot") || atLeast(version, 1, 9)
}

func atLeast(version string, major, minor int) bool {
	parts := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 3)
	if len(parts) < 2 {
		return false
	}
	x, errX := strconv.Atoi(parts[0])
	y, errY := strconv.Atoi(parts[1])
	return errX == nil && errY == nil && (x > major || x == major && y >= minor)
}

func (c *Cluster) storage(ctx context.Context, class string) []Check {
	const name, snapshots = "Storage", "Snapshots of the storage"
	classes, err := c.all(ctx, storageClasses, metav1.ListOptions{})
	if err != nil {
		return []Check{Unclear(name, err)}
	}
	driver, names := "", []string{}
	for i := range classes {
		o := &classes[i]
		names = append(names, o.GetName())
		if o.GetName() == class || class == "" && o.GetAnnotations()["storageclass.kubernetes.io/is-default-class"] == "true" {
			driver, class = text(o, "provisioner"), o.GetName()
			break
		}
	}
	switch {
	case driver == "" && class == "":
		return []Check{missing(name, "no storage class is the default one. Name one with --storage-class, here and for corral vdi pool create. There are: %s", strings.Join(names, ", "))}
	case driver == "":
		return []Check{missing(name, "there is no storage class %s. There are: %s", class, strings.Join(names, ", "))}
	}
	out := []Check{good(name, "%s, by %s", class, driver)}
	snaps, err := c.all(ctx, snapshotClasses, metav1.ListOptions{})
	if err != nil {
		return append(out, Unclear(snapshots, err))
	}
	for i := range snaps {
		if text(&snaps[i], "driver") == driver {
			return append(out, good(snapshots, "%s", snaps[i].GetName()))
		}
	}
	return append(out, missing(snapshots, "%s has no VolumeSnapshotClass, so desktops cannot be cloned on %s. Install the one of your storage, or take another storage class", driver, class))
}

func (c *Cluster) namespace(ctx context.Context) Check {
	name := "Namespace " + c.ns
	err := c.HasNamespaces(ctx, []string{c.ns})
	switch {
	case err == nil:
		return good(name, "is there")
	case strings.HasPrefix(err.Error(), "there is no namespace"):
		return missing(name, "kubectl create namespace %s", c.ns)
	}
	return Unclear(name, err)
}

func (c *Cluster) flightControl(ctx context.Context) Check {
	const name = "Flight Control"
	found, err := c.all(ctx, services, metav1.ListOptions{FieldSelector: "metadata.name=flightctl-api"})
	if err != nil {
		return Unclear(name, err)
	}
	var where []string
	for i := range found {
		if found[i].GetName() == "flightctl-api" {
			where = append(where, found[i].GetNamespace())
		}
	}
	if len(where) == 0 {
		return missing(name, "this cluster has no Service flightctl-api: https://docs.flightctl.io")
	}
	return good(name, "in namespace %s", strings.Join(where, " and "))
}

// corral looks at the web page where people get their desktops.
func (c *Cluster) corral(ctx context.Context) []Check {
	const name, broker, admins = "Corral's page", "Desktops in Corral", "Admins of Corral"
	found, err := c.all(ctx, deployments, metav1.ListOptions{LabelSelector: "app=corral-web"})
	switch {
	case err != nil:
		return []Check{Unclear(name, err)}
	case len(found) == 0:
		return []Check{{name, Unknown, "no Deployment has the label app=corral-web. If corral web runs somewhere else, look there for CORRAL_VDI_BROKER=1 and CORRAL_ADMINS"}}
	}
	o := &found[0]
	env, hidden := settings(o)
	out := []Check{good(name, "in namespace %s", o.GetNamespace())}
	set := fmt.Sprintf("kubectl -n %s set env deployment/%s ", o.GetNamespace(), o.GetName())
	look := func(name, key, fix string, isGood func(string) bool) {
		value, there := env[key]
		switch {
		case there && isGood(value):
			out = append(out, good(name, "%s is set", key))
		case hidden[key]:
			out = append(out, Check{name, Unknown, key + " comes from a Secret or a ConfigMap. Look there"})
		default:
			out = append(out, missing(name, "%s", fix))
		}
	}
	look(broker, "CORRAL_VDI_BROKER", "people cannot get a desktop: "+set+"CORRAL_VDI_BROKER=1", func(v string) bool { return slices.Contains([]string{"1", "true", "yes"}, strings.ToLower(v)) })
	look(admins, "CORRAL_ADMINS", "everybody is an admin and can open every screen: "+set+"CORRAL_ADMINS=YOUR-LOGIN", func(v string) bool { return strings.Trim(v, ", ") != "" })
	return out
}

// settings are the variables of a Deployment, and those whose value is elsewhere.
func settings(o *unstructured.Unstructured) (map[string]string, map[string]bool) {
	env, hidden := map[string]string{}, map[string]bool{}
	containers, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers") //nolint:errcheck // another type is no list
	for _, one := range containers {
		c, _ := one.(map[string]any)
		vars, _, _ := unstructured.NestedSlice(c, "env") //nolint:errcheck // as above
		for _, one := range vars {
			v, _ := one.(map[string]any)
			key, _ := v["name"].(string)
			if value, ok := v["value"].(string); ok {
				env[key] = value
			} else if v["valueFrom"] != nil {
				hidden[key] = true
			}
		}
		if from, _, _ := unstructured.NestedSlice(c, "envFrom"); len(from) > 0 { //nolint:errcheck // as above
			for _, key := range []string{"CORRAL_VDI_BROKER", "CORRAL_ADMINS"} {
				hidden[key] = true
			}
		}
	}
	return env, hidden
}
