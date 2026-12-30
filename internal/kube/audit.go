package kube

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	events  = schema.GroupVersionResource{Version: "v1", Resource: "events"}
	reviews = schema.GroupVersionResource{Group: "authentication.k8s.io", Version: "v1", Resource: "selfsubjectreviews"}
)

// Act is something that a person changed with a command.
type Act struct {
	Action    string // one word, such as LimitSet
	Kind      string // of what it changed
	Name      string
	Namespace string // empty: the one of the desktops
	Note      string
}

// Record writes an Event that says who did it. The name is the one that the cluster
// knows the person by. It is for people who look at events: only the audit log of the
// cluster proves who did what.
func (c *Cluster) Record(ctx context.Context, a Act) error {
	me, err := c.dyn.Resource(reviews).Create(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "authentication.k8s.io/v1", "kind": "SelfSubjectReview",
	}}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("asking the cluster who you are: %w", err)
	}
	who := text(me, "status", "userInfo", "username")
	if who == "" {
		who = "unknown"
	}
	if a.Namespace == "" {
		a.Namespace = c.ns
	}
	about := map[string]any{"kind": a.Kind, "name": a.Name, "namespace": a.Namespace}
	if a.Kind == "VirtualMachine" {
		about["apiVersion"] = "kubevirt.io/v1"
	}
	now := c.now().UTC()
	at := now.Format("2006-01-02T15:04:05Z")
	_, err = c.dyn.Resource(events).Namespace(a.Namespace).Create(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Event",
		"metadata": map[string]any{
			"name": fmt.Sprintf("bootc-vdi.%x", now.UnixNano()), "namespace": a.Namespace,
			"annotations": map[string]any{"corral.dev/by": who},
		},
		"type": "Normal", "reason": a.Action, "message": who + ": " + a.Note,
		"involvedObject": about, "source": map[string]any{"component": "corral-bootc-vdi"},
		"firstTimestamp": at, "lastTimestamp": at, "count": int64(1),
	}}, metav1.CreateOptions{})
	return err
}
