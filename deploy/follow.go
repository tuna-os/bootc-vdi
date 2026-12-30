package deploy

import (
	_ "embed"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

//go:embed follow/follow.yaml
var followFile []byte

const (
	// FollowName is the name of the account that gives pools the image of their
	// fleet, of its Roles, and of a label on its Deployments.
	FollowName = "bootc-vdi-follow"
	// LabelApp has FollowName, and LabelSpace and LabelPool say for which pool a
	// Deployment works.
	LabelApp   = "app.kubernetes.io/name"
	LabelSpace = "bootc-vdi.corral.dev/namespace"
	LabelPool  = "bootc-vdi.corral.dev/pool"
)

// What Corral reads for its builds.
const (
	EnvMirror  = "CORRAL_REGISTRY_MIRROR"
	EnvBuilder = "CORRAL_BOOTC_BUILDER_IMAGE"
	EnvCA      = "CORRAL_BOOTC_CA_FILE"
)

// Follow is what a pool that follows its fleet in the cluster needs.
type Follow struct {
	Pool, Fleet string
	Every       string        // such as 5m0s
	Try         time.Duration // for Corral to start a new image first; 0 does not
	Mirror      string        // a mirror of ghcr.io for the build; may be empty
	Builder     string        // the image that makes disks from bootc images; empty is Corral's
	RegistryCA  string        // certificates that the build trusts, in PEM; may be empty
}

// registryCA is where the Pod has RegistryCA: in an annotation, so that each pool has
// its own, a new one starts the Pod again, and nothing is left when the pool goes.
const (
	registryCANote = "bootc-vdi.corral.dev/registry-ca"
	registryCADir  = "/etc/registry-ca"
)

// Deployment is the name of the Deployment for a pool.
func (f Follow) Deployment(namespace string) string {
	return FollowName + "-" + namespace + "-" + f.Pool
}

// FollowObjects are the objects that let one pool follow its fleet. o has one
// namespace of pools.
func FollowObjects(o Options, f Follow) ([]*unstructured.Unstructured, error) {
	if err := o.check(); err != nil {
		return nil, err
	}
	if len(o.Namespaces) != 1 || f.Pool == "" || f.Fleet == "" {
		return nil, errors.New("name one pool, its namespace and its fleet")
	}
	raw, err := decode("follow.yaml", followFile)
	if err != nil {
		return nil, err
	}
	for _, obj := range raw {
		if obj.GetKind() != "Deployment" {
			continue
		}
		if err := o.fillFollower(obj, f); err != nil {
			return nil, err
		}
	}
	return o.place(raw)
}

func (o Options) fillFollower(obj *unstructured.Unstructured, f Follow) error {
	ns := o.Namespaces[0]
	labels := map[string]string{LabelApp: FollowName, LabelSpace: ns, LabelPool: f.Pool}
	obj.SetName(f.Deployment(ns))
	obj.SetLabels(labels)
	for _, path := range [][]string{{"spec", "selector", "matchLabels"}, {"spec", "template", "metadata", "labels"}} {
		if err := unstructured.SetNestedStringMap(obj.Object, labels, path...); err != nil {
			return err
		}
	}
	at := []string{"spec", "template", "spec", "containers"}
	containers, _, err := unstructured.NestedSlice(obj.Object, at...)
	if err != nil {
		return err
	}
	if len(containers) != 1 {
		return fmt.Errorf("the Deployment has %d containers and not one", len(containers))
	}
	c, _ := containers[0].(map[string]any)
	c["image"] = o.Image
	c["args"] = []any{
		"follow", f.Pool, "--fleet=" + f.Fleet, "--every=" + f.Every, "--namespace=" + ns,
		"--server=https://flightctl-api." + o.Fleets + ".svc.cluster.local:3443",
		"--ca-file=/etc/flightctl-ca/ca.crt",
		// Kubernetes makes this token and renews it, as for the controller.
		"--token-file=/var/run/secrets/kubernetes.io/serviceaccount/token",
	}
	if f.Try > 0 {
		c["args"] = append(c["args"].([]any), "--try="+f.Try.String())
	}
	env, _, err := unstructured.NestedSlice(c, "env")
	if err != nil {
		return err
	}
	caFile := ""
	if f.RegistryCA != "" {
		caFile = registryCADir + "/ca.crt"
		if err := mountCA(obj, c, f.RegistryCA); err != nil {
			return err
		}
	}
	for _, e := range []struct{ name, value string }{{EnvMirror, f.Mirror}, {EnvBuilder, f.Builder}, {EnvCA, caFile}} {
		if e.value != "" {
			env = append(env, map[string]any{"name": e.name, "value": e.value})
		}
	}
	if len(env) > 0 {
		c["env"] = env
	}
	if err := unstructured.SetNestedSlice(obj.Object, containers, at...); err != nil {
		return err
	}
	return o.stampCA(obj)
}

// mountCA gives container c of the Deployment the certificates as a file.
func mountCA(obj *unstructured.Unstructured, c map[string]any, ca string) error {
	if err := unstructured.SetNestedField(obj.Object, ca, "spec", "template", "metadata", "annotations", registryCANote); err != nil {
		return err
	}
	mounts, _, err := unstructured.NestedSlice(c, "volumeMounts")
	if err != nil {
		return err
	}
	c["volumeMounts"] = append(mounts, map[string]any{"name": "registry-ca", "mountPath": registryCADir, "readOnly": true})
	at := []string{"spec", "template", "spec", "volumes"}
	volumes, _, err := unstructured.NestedSlice(obj.Object, at...)
	if err != nil {
		return err
	}
	return unstructured.SetNestedSlice(obj.Object, append(volumes, map[string]any{
		"name": "registry-ca",
		"downwardAPI": map[string]any{"items": []any{map[string]any{
			"path": "ca.crt", "fieldRef": map[string]any{"fieldPath": "metadata.annotations['" + registryCANote + "']"},
		}}},
	}), at...)
}
