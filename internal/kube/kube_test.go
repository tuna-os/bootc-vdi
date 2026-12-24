package kube

import (
	"encoding/base64"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const objects = `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-1, namespace: desks, uid: u1, labels: {corral.dev/vdi-pool: office, bootc-vdi.corral.dev/fleet: f}}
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
metadata: {name: corral-vdi-office-1, namespace: desks, resourceVersion: "9", annotations: {corral.dev/vdi-update-ready: v3}}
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
	return clusterOf(t, objects)
}

func clusterOf(t *testing.T, objects string) *Cluster {
	t.Helper()
	var objs []runtime.Object
	for _, o := range load(t, objects) {
		objs = append(objs, o)
	}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		vms: "VirtualMachineList", instances: "VirtualMachineInstanceList", configMaps: "ConfigMapList", leases: "LeaseList", secrets: "SecretList",
		services: "ServiceList", bindings: "RoleBindingList", deployments: "DeploymentList", namespaces: "NamespaceList",
	}, objs...)
	return &Cluster{ns: "desks", dyn: client, now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }}
}

func TestVMs(t *testing.T) {
	got, err := cluster(t).VMs(t.Context())
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	one, two := got[0], got[1]
	if !one.Ready || one.Stopped || one.BoardUUID != "abc" || one.Fleet != "f" ||
		one.Lease == nil || one.Lease.Holder != "ben" || one.Lease.Ready != "v3" || one.Lease.Since.Year() != 2026 {
		t.Errorf("%+v", one)
	}
	if two.Ready || !two.Stopped || two.Assigned != "ana" || two.Lease != nil {
		t.Errorf("%+v", two)
	}
}

// Also the VM that is in no pool counts, and no answer is an error.
func TestUIDs(t *testing.T) {
	c := cluster(t)
	if _, err := c.UIDs(t.Context()); err == nil {
		t.Error("the golden VM of this test has no UID")
	}
	c = clusterOf(t, strings.Replace(objects, "office-golden,", "office-golden, uid: u3,", 1))
	if got, err := c.UIDs(t.Context()); err != nil || !reflect.DeepEqual(got, map[string]bool{"u1": true, "u2": true, "u3": true}) {
		t.Errorf("%v %v", got, err)
	}
	c.dyn.(*fake.FakeDynamicClient).PrependReactor("list", "virtualmachines", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no answer")
	})
	if got, err := c.UIDs(t.Context()); err == nil || got != nil {
		t.Errorf("%v %v", got, err)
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

func TestUpdateNow(t *testing.T) {
	c := cluster(t)
	if v, err := c.UpdateNow(t.Context(), "office-1"); err != nil || v != "v3" {
		t.Fatalf("%q %v", v, err)
	}
	vms, err := c.VMs(t.Context())
	if err != nil || vms[0].Lease.Now != "v3" {
		t.Fatalf("%+v %v", vms, err)
	}
	if err := c.Offer(t.Context(), vms[0], ""); err != nil {
		t.Fatal(err)
	}
	if vms, err = c.VMs(t.Context()); err != nil || vms[0].Lease.Now != "" || vms[0].Lease.Ready != "" {
		t.Fatalf("%+v %v", vms[0].Lease, err)
	}
	if _, err := c.UpdateNow(t.Context(), "office-1"); err == nil {
		t.Error("said yes to nothing")
	}
	if _, err := c.UpdateNow(t.Context(), "office-2"); err == nil {
		t.Error("said yes for nobody")
	}
}

func TestStatus(t *testing.T) {
	c := cluster(t)
	if _, err := c.ReadStatus(t.Context(), "home"); err == nil {
		t.Error("read a status that does not exist")
	}
	publish := c.Publisher("home")
	report := desk.Report{Desktops: []desk.State{{VM: "office-1", Pool: "office", State: "up to date"}}}
	if err := publish(t.Context(), report); err == nil {
		t.Error("the failure was lost")
	}
	o := load(t, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: bootc-vdi-status, namespace: home}")[0]
	if _, err := c.dyn.Resource(configMaps).Namespace("home").Create(t.Context(), o, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := publish(t.Context(), report); err != nil {
		t.Fatal(err)
	}
	got, err := c.ReadStatus(t.Context(), "home")
	if err != nil || !reflect.DeepEqual(got["desks"].Report, report) || got["desks"].Time.Year() != 2026 {
		t.Fatalf("%+v %v", got, err)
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
