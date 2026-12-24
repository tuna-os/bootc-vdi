package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// StatusName is the ConfigMap with what the controller did last. People and
// Corral read it, so they need no account in Flight Control. It has no names of
// persons.
const StatusName = "bootc-vdi-status"

// Status is the desktops of one namespace at one time.
type Status struct {
	Time     time.Time    `json:"time"`
	Desktops []desk.State `json:"desktops"`
}

// Publisher writes the states of this cluster's namespace to the ConfigMap in
// the namespace home: at once when they change, and else each minute, so that a
// reader sees whether the controller works.
func (c *Cluster) Publisher(home string) func(context.Context, []desk.State) error {
	var last []desk.State
	var at time.Time
	return func(ctx context.Context, states []desk.State) error {
		if now := c.now(); now.Sub(at) < time.Minute && slices.Equal(states, last) {
			return nil
		}
		data, err := json.Marshal(Status{Time: c.now().UTC(), Desktops: states})
		if err != nil {
			return err
		}
		patch, err := json.Marshal(map[string]any{"data": map[string]string{c.ns: string(data)}})
		if err != nil {
			return err
		}
		if _, err := c.dyn.Resource(configMaps).Namespace(home).Patch(ctx, StatusName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return fmt.Errorf("publishing the status: %w", err)
		}
		last, at = states, c.now()
		return nil
	}
}

// ReadStatus reads what all controllers with this home have published, by
// namespace.
func (c *Cluster) ReadStatus(ctx context.Context, home string) (map[string]Status, error) {
	o, err := c.dyn.Resource(configMaps).Namespace(home).Get(ctx, StatusName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("the controller is not installed in namespace %s: run corral bootc-vdi install", home)
	}
	if err != nil {
		return nil, err
	}
	data, _, err := unstructured.NestedStringMap(o.Object, "data")
	if err != nil {
		return nil, err
	}
	out := map[string]Status{}
	for ns, text := range data {
		var s Status
		if err := json.Unmarshal([]byte(text), &s); err != nil {
			return nil, fmt.Errorf("the status of %s: %w", ns, err)
		}
		out[ns] = s
	}
	return out, nil
}
