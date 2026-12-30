// Package deploy has the objects that install the controller. The YAML files
// beside it are the only source: `corral bootc-vdi install`, `kubectl apply` and
// the test cluster all use them.
package deploy

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
)

//go:embed *.yaml
var files embed.FS

const (
	// Name is the name of the account, its Roles and the Deployment.
	Name = "bootc-vdi"
	// CAName is the ConfigMap with the CA of Flight Control. It is not in the
	// YAML files, because it is different in each cluster.
	CAName = "flightctl-ca"

	// The namespaces in the YAML files.
	homeNamespace  = "bootc-vdi"
	poolNamespace  = "corral-vms"
	fleetNamespace = "flightctl"
)

// Options is what differs between clusters.
type Options struct {
	Home       string   // namespace of the controller
	Namespaces []string // of the pools
	Fleets     string   // namespace of Flight Control
	CA         string   // its CA certificate, PEM
	Image      string
	Cluster    string   // its ID, for the devices; empty: not known
	Args       []string // more flags for the controller
}

func (o Options) check() error {
	if o.Home == "" || o.Fleets == "" || o.Image == "" || len(o.Namespaces) == 0 {
		return errors.New("the namespaces and the image must be set")
	}
	if !strings.Contains(o.CA, "-----BEGIN CERTIFICATE-----") {
		return errors.New("the CA of Flight Control is not a PEM certificate")
	}
	for _, ns := range o.Namespaces {
		// Who may run Pods beside the controller gets its account.
		if ns == o.Home || ns == o.Fleets || ns == "" {
			return fmt.Errorf("the pools, the controller and Flight Control need namespaces of their own, not all %q", ns)
		}
	}
	if o.Home == o.Fleets {
		return fmt.Errorf("the controller and Flight Control need namespaces of their own, not both %q", o.Home)
	}
	return nil
}

// Objects are the objects of the YAML files with o put in, and the CA.
func Objects(o Options) ([]*unstructured.Unstructured, error) {
	if err := o.check(); err != nil {
		return nil, err
	}
	raw, err := read()
	if err != nil {
		return nil, err
	}
	for _, obj := range raw {
		if obj.GetKind() == "Deployment" {
			if err := o.fillDeployment(obj); err != nil {
				return nil, err
			}
		}
	}
	return o.place(raw)
}

// place puts the objects of the files into the namespaces of o, and adds the CA.
func (o Options) place(raw []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	out := make([]*unstructured.Unstructured, 0, len(raw)+2*len(o.Namespaces))
	for _, obj := range raw {
		if obj.GetKind() == "RoleBinding" {
			if err := o.fillBinding(obj); err != nil {
				return nil, err
			}
		}
		switch {
		case obj.GetKind() == "Namespace":
			obj.SetName(o.Home)
			out = append(out, obj, o.ca())
		case obj.GetNamespace() == homeNamespace:
			obj.SetNamespace(o.Home)
			out = append(out, obj)
		case obj.GetNamespace() == fleetNamespace:
			obj.SetNamespace(o.Fleets)
			out = append(out, obj)
		case obj.GetNamespace() == poolNamespace:
			for _, ns := range o.Namespaces {
				one := obj.DeepCopy()
				one.SetNamespace(ns)
				out = append(out, one)
			}
		default:
			return nil, fmt.Errorf("%s %s has a namespace that install does not know", obj.GetKind(), obj.GetName())
		}
	}
	return out, nil
}

func read() ([]*unstructured.Unstructured, error) {
	names, err := files.ReadDir(".")
	if err != nil {
		return nil, err
	}
	var out []*unstructured.Unstructured
	for _, name := range names {
		data, err := files.ReadFile(name.Name())
		if err != nil {
			return nil, err
		}
		objs, err := decode(name.Name(), data)
		if err != nil {
			return nil, err
		}
		out = append(out, objs...)
	}
	return out, nil
}

func decode(name string, data []byte) ([]*unstructured.Unstructured, error) {
	var out []*unstructured.Unstructured
	docs := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := docs.Decode(obj); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, obj)
	}
}

func (o Options) ca() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": CAName, "namespace": o.Home},
		"data":     map[string]any{"ca.crt": o.CA},
	}}
}

func (o Options) fillBinding(obj *unstructured.Unstructured) error {
	subjects, _, err := unstructured.NestedSlice(obj.Object, "subjects")
	if err != nil {
		return err
	}
	for _, s := range subjects {
		subject, ok := s.(map[string]any)
		if !ok || subject["namespace"] != homeNamespace {
			return fmt.Errorf("the RoleBinding in %s is for another account", obj.GetNamespace())
		}
		subject["namespace"] = o.Home
	}
	return unstructured.SetNestedSlice(obj.Object, subjects, "subjects")
}

// stampCA is for a program that reads the CA once, so a new one must start it again.
func (o Options) stampCA(obj *unstructured.Unstructured) error {
	return unstructured.SetNestedField(obj.Object, fmt.Sprintf("%x", sha256.Sum256([]byte(o.CA))),
		"spec", "template", "metadata", "annotations", "bootc-vdi.corral.dev/ca-sha256")
}

func (o Options) fillDeployment(obj *unstructured.Unstructured) error {
	template := []string{"spec", "template", "spec", "containers"}
	containers, _, err := unstructured.NestedSlice(obj.Object, template...)
	if err != nil {
		return err
	}
	if len(containers) != 1 {
		return fmt.Errorf("the Deployment has %d containers and not one", len(containers))
	}
	c, _ := containers[0].(map[string]any)
	c["image"] = o.Image
	old, _, err := unstructured.NestedStringSlice(c, "args")
	if err != nil {
		return err
	}
	at := slices.Index(old, "--namespace="+poolNamespace)
	if at < 0 {
		return errors.New("the Deployment does not name the namespace of the pools")
	}
	old[at] = "--namespace=" + strings.Join(o.Namespaces, ",")
	if o.Home != homeNamespace {
		old = append(old, "--controller-namespace="+o.Home)
	}
	if o.Cluster != "" {
		old = append(old, "--cluster="+o.Cluster)
	}
	if err := unstructured.SetNestedStringSlice(c, append(old, o.Args...), "args"); err != nil {
		return err
	}
	env, _, err := unstructured.NestedSlice(c, "env")
	if err != nil {
		return err
	}
	found := false
	for _, e := range env {
		if v, _ := e.(map[string]any); v["name"] == "FLIGHTCTL_SERVER" {
			address, _ := v["value"].(string)
			v["value"] = strings.Replace(address, "."+fleetNamespace+".svc", "."+o.Fleets+".svc", 1)
			found = true
		}
	}
	if !found {
		return errors.New("the Deployment does not have the address of Flight Control")
	}
	c["env"] = env
	if err := unstructured.SetNestedSlice(obj.Object, containers, template...); err != nil {
		return err
	}
	return o.stampCA(obj)
}

// Rights says in one line for each rule what the objects let the controller do.
func Rights(objs []*unstructured.Unstructured) []string {
	var out []string
	for _, obj := range objs {
		if obj.GetKind() != "Role" && obj.GetKind() != "ClusterRole" {
			continue
		}
		where := "namespace " + obj.GetNamespace()
		if obj.GetNamespace() == "" {
			where = "every namespace"
		}
		rules, _, _ := unstructured.NestedSlice(obj.Object, "rules") //nolint:errcheck // the test compares all rules
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			words := func(key string) string {
				list, _, _ := unstructured.NestedStringSlice(rule, key) //nolint:errcheck // as above
				return strings.Join(list, ", ")
			}
			line := fmt.Sprintf("%s: %s %s", where, words("verbs"), words("resources"))
			if group := words("apiGroups"); group != "" {
				line += " (" + group + ")"
			}
			if only := words("resourceNames"); only != "" {
				line += ", only " + only
			}
			out = append(out, line)
		}
	}
	return out
}
