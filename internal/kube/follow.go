package kube

import (
	"context"
	"encoding/json"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

// Sessions reads the desktops of a pool, and the VMs in no pool, which can be its
// template.
func (c *Cluster) Sessions(ctx context.Context, pool string) ([]desk.Session, []desk.Template, error) {
	var desktops []desk.Session
	var templates []desk.Template
	err := c.each(ctx, vms, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		notes, labels := o.GetAnnotations(), o.GetLabels()
		switch labels[desk.LabelPool] {
		case "":
			templates = append(templates, desk.Template{VM: o.GetName(), Image: notes[desk.AnnoImage]})
		case pool:
			desktops = append(desktops, desk.Session{
				VM: o.GetName(), Golden: notes[desk.AnnoGolden], MadeFrom: notes[desk.AnnoMadeFrom],
				Ephemeral: labels[desk.LabelMode] == "ephemeral", Taken: toVM(o).Assigned != "",
			})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return desktops, templates, nil
}

// Fresh lists the desktops that are made again for each session, with the image that
// they have. They are not in Flight Control, so the controller knows nothing of them.
func (c *Cluster) Fresh(ctx context.Context) ([]desk.State, error) {
	var pools []string
	err := c.each(ctx, vms, metav1.ListOptions{LabelSelector: desk.LabelMode + "=ephemeral"}, func(o *unstructured.Unstructured) error {
		if pool := o.GetLabels()[desk.LabelPool]; pool != "" && !slices.Contains(pools, pool) {
			pools = append(pools, pool)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(pools)
	var out []desk.State
	for _, pool := range pools {
		desktops, templates, err := c.Sessions(ctx, pool)
		if err != nil {
			return nil, err
		}
		out = append(out, desk.Fresh(pool, desktops, templates)...)
	}
	return out, nil
}

// NoNewImage writes on a template why its pool did not get a new image. An empty
// reason takes that away.
func (c *Cluster) NoNewImage(ctx context.Context, template, reason string) error {
	var value any
	if reason != "" {
		value = reason
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{desk.AnnoNoImage: value}}})
	if err != nil {
		return err
	}
	_, err = c.dyn.Resource(vms).Namespace(c.ns).Patch(ctx, template, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: desk.Holder})
	return err
}

// WithoutNewImage has those reasons, by template.
func (c *Cluster) WithoutNewImage(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	err := c.each(ctx, vms, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		if reason := o.GetAnnotations()[desk.AnnoNoImage]; reason != "" {
			out[o.GetName()] = reason
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
