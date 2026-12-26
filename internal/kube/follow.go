package kube

import (
	"context"
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

// Sessions reads the desktops of a pool, and the VMs in no pool, which can be its
// template.
func (c *Cluster) Sessions(ctx context.Context, pool string) ([]desk.Session, []desk.Template, error) {
	list, err := c.dyn.Resource(vms).Namespace(c.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, err
	}
	var desktops []desk.Session
	var templates []desk.Template
	for i := range list.Items {
		o := &list.Items[i]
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
	}
	return desktops, templates, nil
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
	list, err := c.dyn.Resource(vms).Namespace(c.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i := range list.Items {
		if reason := list.Items[i].GetAnnotations()[desk.AnnoNoImage]; reason != "" {
			out[list.Items[i].GetName()] = reason
		}
	}
	return out, nil
}
