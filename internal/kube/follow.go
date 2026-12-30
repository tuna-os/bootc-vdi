package kube

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

func session(o *unstructured.Unstructured) desk.Session {
	notes := o.GetAnnotations()
	return desk.Session{
		VM: o.GetName(), Golden: notes[desk.AnnoGolden], MadeFrom: notes[desk.AnnoMadeFrom],
		Ephemeral: o.GetLabels()[desk.LabelMode] == "ephemeral", Taken: toVM(o).Assigned != "",
	}
}

func template(o *unstructured.Unstructured) desk.Template {
	return desk.Template{VM: o.GetName(), Image: o.GetAnnotations()[desk.AnnoImage]}
}

// Sessions reads the desktops of a pool, and the VMs in no pool, which can be its
// template.
func (c *Cluster) Sessions(ctx context.Context, pool string) ([]desk.Session, []desk.Template, error) {
	var desktops []desk.Session
	var templates []desk.Template
	err := c.each(ctx, vms, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		switch o.GetLabels()[desk.LabelPool] {
		case "":
			templates = append(templates, template(o))
		case pool:
			desktops = append(desktops, session(o))
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return desktops, templates, nil
}

// FreshPool is a pool whose desktops are made again for each session. They are not in
// Flight Control, so the controller knows nothing of them.
type FreshPool struct {
	Name     string
	Desktops []desk.State
	// NoImage says why the pool did not get a new image. Empty: nothing failed.
	NoImage string
}

// FreshPools lists these pools by namespace. A Cluster without a namespace has them all.
func (c *Cluster) FreshPools(ctx context.Context) (map[string][]FreshPool, error) {
	type space struct {
		pools     map[string][]desk.Session
		templates []desk.Template
		reasons   map[string]string
	}
	spaces := map[string]*space{}
	err := c.each(ctx, vms, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		s := spaces[o.GetNamespace()]
		if s == nil {
			s = &space{pools: map[string][]desk.Session{}, reasons: map[string]string{}}
			spaces[o.GetNamespace()] = s
		}
		if pool := o.GetLabels()[desk.LabelPool]; pool != "" {
			s.pools[pool] = append(s.pools[pool], session(o))
			return nil
		}
		s.templates = append(s.templates, template(o))
		if reason := o.GetAnnotations()[desk.AnnoNoImage]; reason != "" {
			s.reasons[o.GetName()] = reason
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := map[string][]FreshPool{}
	for ns, s := range spaces {
		for _, name := range slices.Sorted(maps.Keys(s.pools)) {
			desktops := s.pools[name]
			if !slices.ContainsFunc(desktops, func(d desk.Session) bool { return d.Ephemeral }) {
				continue
			}
			p := FreshPool{Name: name, Desktops: desk.Fresh(name, desktops, s.templates)}
			for _, d := range desktops {
				p.NoImage = cmp.Or(p.NoImage, s.reasons[d.Golden])
			}
			out[ns] = append(out[ns], p)
		}
	}
	return out, nil
}

// Fresh lists the desktops of these pools in the namespace, with the image that they have.
func (c *Cluster) Fresh(ctx context.Context) ([]desk.State, error) {
	pools, err := c.FreshPools(ctx)
	if err != nil {
		return nil, err
	}
	var out []desk.State
	for _, p := range pools[c.ns] {
		out = append(out, p.Desktops...)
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
