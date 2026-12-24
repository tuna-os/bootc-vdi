package kube

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic/fake"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const objects = `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-1, namespace: desks, uid: u1, labels: {corral.dev/vdi-pool: office, bootc-vdi.corral.dev/fleet: f}, annotations: {bootc-vdi.corral.dev/update-now: v3}}
status: {printableStatus: Running}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-2, namespace: desks, uid: u2, labels: {corral.dev/vdi-pool: office, bootc-vdi.corral.dev/fleet: f, corral.dev/vdi-assigned-to: ana}}
status: {printableStatus: Stopped}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-golden, namespace: desks, labels: {}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachineInstance
metadata: {name: office-1, namespace: desks}
spec: {domain: {firmware: {uuid: abc}}}
status: {phase: Running}
---
apiVersion: coordination.k8s.io/v1
kind: Lease
metadata: {name: corral-vdi-office-1, namespace: desks, resourceVersion: "9"}
spec: {holderIdentity: ben, acquireTime: "2026-01-02T03:04:05.000000Z"}
`

func load(t *testing.T, text string) []*unstructured.Unstructured {
	t.Helper()
	var out []*unstructured.Unstructured
	for doc := range strings.SplitSeq(text, "\n---\n") {
		o := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(doc), &o.Object); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	return out
}

func cluster(t *testing.T) *Cluster {
	t.Helper()
	var objs []runtime.Object
	for _, o := range load(t, objects) {
		objs = append(objs, o)
	}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		vms: "VirtualMachineList", instances: "VirtualMachineInstanceList", leases: "LeaseList", secrets: "SecretList",
	}, objs...)
	return &Cluster{ns: "desks", dyn: client, now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }}
}

func TestVMs(t *testing.T) {
	got, err := cluster(t).VMs(t.Context())
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	one, two := got[0], got[1]
	if !one.Ready || one.Stopped || one.BoardUUID != "abc" || one.UpdateNow != "v3" || one.Fleet != "f" ||
		one.Lease == nil || one.Lease.Holder != "ben" || one.Lease.Since.Year() != 2026 {
		t.Errorf("%+v", one)
	}
	if two.Ready || !two.Stopped || two.Assigned != "ana" || two.Lease != nil {
		t.Errorf("%+v", two)
	}
}

func TestLease(t *testing.T) {
	c := cluster(t)
	if got, err := c.Acquire(t.Context(), desk.VM{Name: "office-1"}); err != nil || got {
		t.Fatalf("took Ben's desktop: %v %v", got, err)
	}
	if err := c.Release(t.Context(), desk.VM{Name: "office-1", Lease: &desk.Lease{Holder: "ben"}}); err == nil {
		t.Fatal("ended Ben's claim")
	}
	if got, err := c.Acquire(t.Context(), desk.VM{Name: "office-2"}); err != nil || !got {
		t.Fatalf("%v %v", got, err)
	}
	l, err := c.dyn.Resource(leases).Namespace("desks").Get(t.Context(), "corral-vdi-office-2", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Corral must not take our Lease for a session of a person.
	if _, ok := l.GetLabels()["corral.dev/vdi-member"]; ok || text(l, "spec", "holderIdentity") != desk.Holder {
		t.Errorf("%v", l)
	}
	if err := c.Release(t.Context(), desk.VM{Name: "office-2", Lease: &desk.Lease{Holder: desk.Holder}}); err != nil {
		t.Fatal(err)
	}
}

const member = `
metadata: {name: office-1, resourceVersion: "5", labels: {corral.dev/vdi-pool: office}}
spec: {template: {spec: {domain: {devices: {disks: [{name: rootdisk}]}}, volumes: [{name: rootdisk}EXTRA]}}}
`

func TestJoinPatch(t *testing.T) {
	vm := func(extra string) *unstructured.Unstructured {
		return load(t, strings.Replace(member, "EXTRA", extra, 1))[0]
	}
	got, err := joinPatch(vm(""), "f", "s")
	if err != nil || !strings.Contains(string(got), `"secretRef":{"name":"s"}`) || !strings.Contains(string(got), `"test","path":"/metadata/resourceVersion","value":"5"`) {
		t.Errorf("%s %v", got, err)
	}
	got, err = joinPatch(vm(", {name: bootc-vdi-join, cloudInitNoCloud: {}}"), "f", "s")
	if err != nil || strings.Contains(string(got), "volumes") {
		t.Errorf("a second disk: %s %v", got, err)
	}
	if _, err = joinPatch(vm(", {name: own, cloudInitNoCloud: {}}"), "f", "s"); err == nil {
		t.Error("two cloud-init disks")
	}
	ephemeral := vm("")
	ephemeral.SetLabels(map[string]string{desk.LabelMode: "ephemeral"})
	if _, err = joinPatch(ephemeral, "f", "s"); err == nil {
		t.Error("joined a desktop that is made new each time")
	}
}

func TestUserData(t *testing.T) {
	var o struct {
		WriteFiles []struct{ Path, Permissions, Content string } `json:"write_files"`
	}
	if err := yaml.Unmarshal([]byte(userData([]byte("key: secret\n"))), &o); err != nil {
		t.Fatal(err)
	}
	f := o.WriteFiles[0]
	content, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil || string(content) != "key: secret\n" || f.Permissions != "0600" || f.Path != "/etc/flightctl/config.yaml" {
		t.Errorf("%+v %v", f, err)
	}
}
