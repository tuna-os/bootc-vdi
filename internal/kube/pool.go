package kube

import (
	"context"
	"encoding/json"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

// Pool is how far a pool has come.
type Pool struct {
	Known     bool   // Corral has its settings
	Ephemeral bool   // of a pool that is known
	Desktops  int    // VMs in it
	Apart     int    // desktops without a credential for the fleet, and the template
	Golden    string // image of the VM from which corral vdi pool create clones
	HasGolden bool
}

// Pool looks at a pool, which may not exist yet.
func (c *Cluster) Pool(ctx context.Context, pool, fleet string) (Pool, error) {
	var p Pool
	settings, err := c.dyn.Resource(configMaps).Namespace(c.ns).Get(ctx, poolPrefix+pool, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return p, err
	}
	if err == nil {
		var spec struct {
			Source struct {
				Mode string `json:"mode"`
			} `json:"source"`
		}
		if err := json.Unmarshal([]byte(text(settings, "data", "spec")), &spec); err != nil {
			return p, fmt.Errorf("reading Corral's settings of pool %s: %w", pool, err)
		}
		p.Known, p.Ephemeral = true, spec.Source.Mode == "ephemeral"
	}
	err = c.each(ctx, vms, metav1.ListOptions{}, func(o *unstructured.Unstructured) error {
		switch labels := o.GetLabels(); {
		case labels[desk.LabelPool] == pool:
			p.Desktops++
			if !inFleet(o) || labels[desk.LabelFleet] != fleet {
				p.Apart++
			}
		case labels[desk.LabelPool] == "" && o.GetName() == GoldenOf(pool):
			p.HasGolden, p.Golden = true, o.GetAnnotations()[desk.AnnoImage]
			if labels[desk.LabelFleet] != fleet {
				p.Apart++ // the desktops that come later are clones of it
			}
		}
		return nil
	})
	return p, err
}

// GoldenOf is the name that Corral gives to the first template of a pool. The VM is
// there only when its image is complete.
func GoldenOf(pool string) string { return pool + "-golden" }
