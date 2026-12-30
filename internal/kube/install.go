package kube

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/desk"
)

var (
	namespaces  = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	services    = schema.GroupVersionResource{Version: "v1", Resource: "services"}
	accounts    = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
	roles       = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}
	bindings    = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}
	deployments = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

	byKind = map[string]schema.GroupVersionResource{
		"Namespace": namespaces, "ConfigMap": configMaps, "ServiceAccount": accounts,
		"Lease": leases, "Role": roles, "RoleBinding": bindings, "Deployment": deployments,
	}
)

// FindFlightControl looks for the one Flight Control of this cluster and says
// in which namespace it is.
func (c *Cluster) FindFlightControl(ctx context.Context) (string, error) {
	list, err := c.dyn.Resource(services).List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=flightctl-api"})
	if err != nil {
		return "", fmt.Errorf("looking for Flight Control: %w", err)
	}
	var found []string
	for i := range list.Items {
		if list.Items[i].GetName() == "flightctl-api" {
			found = append(found, list.Items[i].GetNamespace())
		}
	}
	switch len(found) {
	case 0:
		return "", errors.New("this cluster has no Service flightctl-api. Install Flight Control in it first")
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("more than one namespace has a Flight Control: %v. Choose one with --flightctl-namespace", found)
}

// FlightControlCA reads the CA certificate of Flight Control in namespace ns.
func (c *Cluster) FlightControlCA(ctx context.Context, ns string) (string, error) {
	o, err := c.dyn.Resource(secrets).Namespace(ns).Get(ctx, "flightctl-ca-bundle", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the CA of Flight Control: %w. Give it with --ca-file", err)
	}
	data, err := base64.StdEncoding.DecodeString(text(o, "data", "ca-bundle.crt"))
	if err != nil || len(data) == 0 {
		return "", fmt.Errorf("the Secret flightctl-ca-bundle in namespace %s has no ca-bundle.crt. Give the CA with --ca-file", ns)
	}
	return string(data), nil
}

// HasNamespaces fails if one of these does not exist.
func (c *Cluster) HasNamespaces(ctx context.Context, names []string) error {
	for _, ns := range names {
		if _, err := c.dyn.Resource(namespaces).Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return fmt.Errorf("there is no namespace %s: name the one of your pools with --namespace", ns)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// ID is the same as long as the cluster exists, and no other cluster has it: the UID
// of the namespace kube-system, as others use it too.
func (c *Cluster) ID(ctx context.Context) (string, error) {
	o, err := c.dyn.Resource(namespaces).Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading which cluster this is: %w", err)
	}
	return string(o.GetUID()), nil
}

// Installed lists the namespaces in which an account of the controller has
// rights, by the namespace of that account.
func (c *Cluster) Installed(ctx context.Context) (map[string][]string, error) {
	return c.RightsOf(ctx, deploy.Name)
}

// RightsOf is Installed for another account of ours.
func (c *Cluster) RightsOf(ctx context.Context, account string) (map[string][]string, error) {
	list, err := c.dyn.Resource(bindings).List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + account})
	if err != nil {
		return nil, fmt.Errorf("looking for the rights of %s: %w", account, err)
	}
	out := map[string][]string{}
	for i := range list.Items {
		b := &list.Items[i]
		subjects, _, err := unstructured.NestedSlice(b.Object, "subjects")
		if err != nil {
			return nil, err
		}
		if b.GetName() != account || len(subjects) != 1 {
			continue // not one that install made
		}
		if s, ok := subjects[0].(map[string]any); ok && s["kind"] == "ServiceAccount" && s["name"] == account {
			home, _ := s["namespace"].(string)
			out[home] = append(out[home], b.GetNamespace())
		}
	}
	for _, spaces := range out {
		slices.Sort(spaces)
	}
	return out, nil
}

// Apply makes the objects, or changes them to be so.
func (c *Cluster) Apply(ctx context.Context, objs []*unstructured.Unstructured) error {
	for _, o := range objs {
		resource, ok := byKind[o.GetKind()]
		if !ok {
			return fmt.Errorf("install does not know %s", o.GetKind())
		}
		if _, err := c.dyn.Resource(resource).Namespace(o.GetNamespace()).Apply(ctx, o.GetName(), o,
			metav1.ApplyOptions{FieldManager: desk.Holder, Force: true}); err != nil {
			return fmt.Errorf("%s %s: %w", o.GetKind(), o.GetName(), err)
		}
	}
	return nil
}

// Runs reports whether a Deployment runs as it was asked for last, and
// no older Pod of it is left.
func (c *Cluster) Runs(ctx context.Context, home, name string) (bool, error) {
	o, err := c.dyn.Resource(deployments).Namespace(home).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	number := func(path ...string) int64 {
		n, _, _ := unstructured.NestedInt64(o.Object, path...) //nolint:errcheck // another type is no number
		return n
	}
	want := number("spec", "replicas")
	return want > 0 && number("status", "observedGeneration") >= o.GetGeneration() && number("status", "replicas") == want &&
		number("status", "updatedReplicas") == want && number("status", "availableReplicas") == want, nil
}

// Works reports whether the controller runs, and has looked at the desktops of
// all these namespaces since before was read.
func (c *Cluster) Works(ctx context.Context, home string, spaces []string, before map[string]Status) (bool, error) {
	if done, err := c.Runs(ctx, home, deploy.Name); err != nil || !done {
		return false, err
	}
	now, err := c.ReadStatus(ctx, home)
	if err != nil {
		return false, err
	}
	for _, ns := range spaces {
		if s, ok := now[ns]; !ok || s.Time.Equal(before[ns].Time) {
			return false, nil
		}
	}
	return true, nil
}
