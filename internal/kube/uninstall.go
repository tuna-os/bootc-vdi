package kube

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const drainFlag = "--drain"

// PoolsOf lists the namespaces that the controller in home works for, and is
// empty when there is no Deployment.
func (c *Cluster) PoolsOf(ctx context.Context, home string) ([]string, error) {
	_, args, err := c.controllerArgs(ctx, home)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, a := range args {
		if list, ok := strings.CutPrefix(a, "--namespace="); ok && list != "" {
			return strings.Split(list, ","), nil
		}
	}
	return nil, errors.New("the Deployment does not say which namespaces it works for")
}

func (c *Cluster) controllerArgs(ctx context.Context, home string) (*unstructured.Unstructured, []string, error) {
	o, err := c.dyn.Resource(deployments).Namespace(home).Get(ctx, deploy.Name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, err
	}
	containers, _, err := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	if err != nil {
		return nil, nil, err
	}
	if len(containers) != 1 {
		return nil, nil, fmt.Errorf("the Deployment has %d containers and not one", len(containers))
	}
	first, _ := containers[0].(map[string]any)
	args, _, err := unstructured.NestedStringSlice(first, "args")
	return o, args, err
}

// Drain tells the controller to finish what it has begun, and to begin nothing.
func (c *Cluster) Drain(ctx context.Context, home string) error {
	o, args, err := c.controllerArgs(ctx, home)
	if err != nil || slices.Contains(args, drainFlag) {
		return err
	}
	containers, _, err := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	if err != nil {
		return err
	}
	first, _ := containers[0].(map[string]any)
	if err := unstructured.SetNestedStringSlice(first, append(args, drainFlag), "args"); err != nil {
		return err
	}
	if err := unstructured.SetNestedSlice(o.Object, containers, "spec", "template", "spec", "containers"); err != nil {
		return err
	}
	_, err = c.dyn.Resource(deployments).Namespace(home).Update(ctx, o, metav1.UpdateOptions{FieldManager: desk.Holder})
	return err
}

// Busy lists the desktops that a controller which drains has not finished with.
// The second result is false until each of these namespaces has such a report.
func (c *Cluster) Busy(ctx context.Context, home string, spaces []string) ([]string, bool, error) {
	all, err := c.ReadStatus(ctx, home)
	if err != nil {
		return nil, false, err
	}
	var busy []string
	for _, ns := range spaces {
		if !all[ns].Draining {
			return nil, false, nil
		}
		for _, d := range all[ns].Desktops {
			if d.Busy {
				busy = append(busy, d.VM+": "+strings.TrimSpace(d.State+" "+d.Detail))
			}
		}
	}
	return busy, true, nil
}

// Reserved lists the desktops of a namespace that the controller's Lease keeps
// from people.
func (c *Cluster) Reserved(ctx context.Context, ns string) ([]string, error) {
	list, err := c.dyn.Resource(leases).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: desk.LabelReserved})
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range list.Items {
		if l := &list.Items[i]; text(l, "spec", "holderIdentity") == desk.Holder {
			out = append(out, strings.TrimPrefix(l.GetName(), desk.LeasePrefix))
		}
	}
	return out, nil
}

// StopController deletes the Deployment. It is true when no Pod of it is left.
func (c *Cluster) StopController(ctx context.Context, home string) (bool, error) {
	foreground := metav1.DeletePropagationForeground
	err := c.dyn.Resource(deployments).Namespace(home).Delete(ctx, deploy.Name, metav1.DeleteOptions{PropagationPolicy: &foreground})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	return false, err
}

type object struct {
	resource schema.GroupVersionResource
	ns, name string
}

func (c *Cluster) delete(ctx context.Context, all []object) error {
	for _, o := range all {
		if err := c.dyn.Resource(o.resource).Namespace(o.ns).Delete(ctx, o.name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %s %s in namespace %s: %w", o.resource.Resource, o.name, o.ns, err)
		}
	}
	return nil
}

// Remove deletes the rest of what install made. It leaves the namespaces: other
// things may be in them.
func (c *Cluster) Remove(ctx context.Context, home string, spaces []string) error {
	all := []object{
		{roles, home, StatusName}, {bindings, home, StatusName},
		{configMaps, home, StatusName}, {configMaps, home, deploy.CAName}, {leases, home, deploy.Name}, {accounts, home, deploy.Name},
	}
	for _, ns := range spaces {
		// The binding last: it is how the next try finds the namespace.
		all = append(all, object{roles, ns, deploy.Name}, object{bindings, ns, deploy.Name})
	}
	return c.delete(ctx, all)
}

// Follower is what gives one pool the image of its fleet in the cluster.
type Follower struct{ Name, Pool, Namespace string }

// Followers lists them. One that somebody made by hand has no pool.
func (c *Cluster) Followers(ctx context.Context, home string) ([]Follower, error) {
	list, err := c.dyn.Resource(deployments).Namespace(home).List(ctx, metav1.ListOptions{LabelSelector: deploy.LabelApp + "=" + deploy.FollowName})
	if err != nil {
		return nil, err
	}
	var out []Follower
	for i := range list.Items {
		l := list.Items[i].GetLabels()
		out = append(out, Follower{list.Items[i].GetName(), l[deploy.LabelPool], l[deploy.LabelSpace]})
	}
	return out, nil
}

// RemoveFollowers deletes these, and then the account that all of them have, with its
// rights in these namespaces.
func (c *Cluster) RemoveFollowers(ctx context.Context, home string, followers []Follower, spaces []string) error {
	var all []object
	for _, f := range followers {
		all = append(all, object{deployments, home, f.Name})
	}
	for _, ns := range spaces {
		// The binding last: it is how the next try finds the namespace.
		all = append(all, object{roles, ns, deploy.FollowName}, object{bindings, ns, deploy.FollowName})
	}
	all = append(all, object{configMaps, home, deploy.FollowName}, object{accounts, home, deploy.FollowName})
	return c.delete(ctx, all)
}
