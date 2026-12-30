package kube

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestRecord(t *testing.T) {
	c := cluster(t)
	c.dyn.(*fake.FakeDynamicClient).PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &unstructured.Unstructured{Object: map[string]any{
			"status": map[string]any{"userInfo": map[string]any{"username": "oidc:root-of-desks"}},
		}}, nil
	})
	if err := c.Record(t.Context(), Act{Action: "LimitSet", Kind: "Pool", Name: "office", Note: "limit 7d"}); err != nil {
		t.Fatal(err)
	}
	list, err := c.dyn.Resource(events).Namespace(c.ns).List(t.Context(), metav1.ListOptions{})
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	e := &list.Items[0]
	if text(e, "message") != "oidc:root-of-desks: limit 7d" || text(e, "reason") != "LimitSet" || text(e, "involvedObject", "namespace") != c.ns || e.GetAnnotations()["corral.dev/by"] != "oidc:root-of-desks" {
		t.Errorf("%v", e.Object)
	}
}
