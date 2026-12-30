package kube

import (
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const twoWithDisks = `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-1, namespace: desks, resourceVersion: "1", labels: {corral.dev/vdi-pool: office}}
spec: {template: {spec: {domain: {devices: {disks: [{name: root}]}}, volumes: [{name: root}]}}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-2, namespace: desks, resourceVersion: "1", labels: {corral.dev/vdi-pool: office}}
spec: {template: {spec: {domain: {devices: {disks: [{name: root}]}}, volumes: [{name: root}]}}}
`

// KubeVirt changes a VM between our look and our change. Kubernetes answers 422
// when the version is another one. One desktop that fails does not stop the rest.
func TestJoinWhileOthersChangeTheVM(t *testing.T) {
	for name, test := range map[string]struct {
		fails   int
		code    error
		joined  string
		problem string
	}{
		"changed twice":  {2, apierrors.NewInvalid(schema.GroupKind{Kind: "VirtualMachine"}, "office-1", nil), "office-1 office-2", ""},
		"changed always": {99, apierrors.NewInvalid(schema.GroupKind{Kind: "VirtualMachine"}, "office-1", nil), "office-2", "office-1"},
		"not allowed":    {99, apierrors.NewForbidden(vms.GroupResource(), "office-1", nil), "office-2", "office-1"},
		"deleted":        {99, apierrors.NewNotFound(vms.GroupResource(), "office-1"), "office-2", ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := clusterOf(t, twoWithDisks)
			tried := 0
			client := c.dyn.(*fake.FakeDynamicClient)
			client.PrependReactor("patch", "virtualmachines", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.(k8stesting.PatchAction).GetName() == "office-1" && tried < test.fails {
					tried++
					return true, nil, test.code
				}
				return true, &unstructured.Unstructured{}, nil
			})
			client.PrependReactor("patch", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, &unstructured.Unstructured{}, nil
			})
			got, _, err := c.Join(t.Context(), "office", "f", []byte("x"), time.Time{})
			if strings.Join(got, " ") != test.joined {
				t.Errorf("joined %q", got)
			}
			if (err != nil) != (test.problem != "") || err != nil && !strings.Contains(err.Error(), test.problem) {
				t.Error(err)
			}
		})
	}
}

func TestPublishFromSeveral(t *testing.T) {
	c := cluster(t)
	home := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": StatusName, "namespace": "home"}}}
	if _, err := c.dyn.Resource(configMaps).Namespace("home").Create(t.Context(), home, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	publish := c.Publisher("home")
	var all sync.WaitGroup
	for i := range 20 {
		all.Go(func() {
			if err := publish(t.Context(), desk.Report{Draining: i%2 == 0}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if s, err := c.ReadStatus(t.Context(), "home"); err != nil || s["desks"].Broken != nil {
		t.Errorf("%+v %v", s, err)
	}
}
