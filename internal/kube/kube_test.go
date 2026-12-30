package kube

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const objects = `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-1, namespace: desks, uid: u1, labels: {corral.dev/vdi-pool: office, bootc-vdi.corral.dev/fleet: f}, annotations: {bootc-vdi.corral.dev/credential-ends: "2026-02-03T04:05:06Z"}}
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
		services: "ServiceList", bindings: "RoleBindingList", deployments: "DeploymentList", namespaces: "NamespaceList", events: "EventList",
		kubevirts: "KubeVirtList", storageClasses: "StorageClassList", snapshotClasses: "VolumeSnapshotClassList",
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
		one.Lease == nil || one.Lease.Holder != "ben" || one.Lease.Ready != "v3" || one.Lease.Since.Year() != 2026 || one.CredentialEnds.Month() != time.February {
		t.Errorf("%+v", one)
	}
	if two.Ready || !two.Stopped || two.Assigned != "ana" || !two.CredentialEnds.IsZero() || two.Lease != nil {
		t.Errorf("%+v", two)
	}
}

// A desktop that crashed, or that a person turned off from the inside, is off.
// KubeVirt keeps its instance. One that still shuts down is not.
func TestVMThatEndedByItself(t *testing.T) {
	for _, test := range []struct {
		status, phase string
		stopped       bool
	}{
		{"Stopped", "Succeeded", true}, {"Stopped", "Failed", true},
		{"Stopped", "Running", false}, {"Stopping", "Succeeded", false}, {"CrashLoopBackOff", "Failed", false},
	} {
		text := strings.Replace(objects, "printableStatus: Running", "printableStatus: "+test.status, 1)
		text = strings.Replace(text, "phase: Running", "phase: "+test.phase, 1)
		got, err := clusterOf(t, text).VMs(t.Context())
		if err != nil || got[0].Stopped != test.stopped {
			t.Errorf("%s, instance %s: %+v %v", test.status, test.phase, got[0], err)
		}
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

// A big pool comes in pages. A page that does not come is an error, and never a
// shorter list: from that, clean would take desktops for deleted.
func TestListsInPages(t *testing.T) {
	c := cluster(t)
	var lost bool
	c.dyn.(*fake.FakeDynamicClient).PrependReactor("list", "virtualmachines", func(a k8stesting.Action) (bool, runtime.Object, error) {
		opts := a.(k8stesting.ListActionImpl).ListOptions
		if opts.Limit != 500 {
			t.Errorf("asked for %d at once", opts.Limit)
		}
		page, last := &unstructured.UnstructuredList{Object: map[string]any{"kind": "VirtualMachineList", "apiVersion": "kubevirt.io/v1"}}, opts.Continue == "2"
		if last && lost {
			return true, nil, apierrors.NewResourceExpired("too old")
		}
		if !last {
			page.SetContinue(map[string]string{"": "1", "1": "2"}[opts.Continue])
		}
		page.Items = append(page.Items, *load(t, "kind: VirtualMachine\napiVersion: kubevirt.io/v1\nmetadata: {name: vm"+opts.Continue+", uid: u"+opts.Continue+", labels: {corral.dev/vdi-pool: office, bootc-vdi.corral.dev/fleet: f}}")[0])
		return true, page, nil
	})
	if got, err := c.VMs(t.Context()); err != nil || len(got) != 3 || got[2].Name != "vm2" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := c.UIDs(t.Context()); err != nil || len(got) != 3 {
		t.Errorf("%v %v", got, err)
	}
	lost = true
	if got, err := c.VMs(t.Context()); err == nil {
		t.Errorf("a list without its last page: %+v", got)
	}
	if got, err := c.UIDs(t.Context()); err == nil || got != nil {
		t.Errorf("a list without its last page: %v", got)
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

// Corral reads the mark (pkg/vdi/release.go there), so its text is a contract.
func TestBorrow(t *testing.T) {
	c := cluster(t)
	one := func() desk.VM {
		t.Helper()
		got, err := c.VMs(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	until := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	if ok, err := c.Borrow(t.Context(), one(), until); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	l, err := c.dyn.Resource(leases).Namespace("desks").Get(t.Context(), "corral-vdi-office-1", metav1.GetOptions{})
	if err != nil || l.GetAnnotations()["corral.dev/vdi-release"] != "2026-01-01T01:00:00Z bootc-vdi update" || text(l, "spec", "holderIdentity") != "ben" {
		t.Fatalf("%v %v", l, err)
	}
	if got := one().Lease; got.Mark != (desk.Mark{By: desk.Holder, Until: until}) || got.Began {
		t.Fatalf("%+v", got)
	}
	if err := c.Begin(t.Context(), one()); err != nil || !one().Lease.Began {
		t.Fatalf("%+v %v", one().Lease, err)
	}
	if err := c.Return(t.Context(), one()); err != nil || one().Lease.Began || one().Lease.Mark.By != "" {
		t.Fatalf("%+v %v", one().Lease, err)
	}
	c.dyn.(*fake.FakeDynamicClient).PrependReactor("patch", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "leases"}, "corral-vdi-office-1", errors.New("changed"))
	})
	if ok, err := c.Borrow(t.Context(), one(), until); err != nil || ok {
		t.Fatalf("borrowed a Lease that changed: %v %v", ok, err)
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
	if err := c.Offer(t.Context(), vms[0], "", time.Time{}); err != nil {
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

func TestLimit(t *testing.T) {
	c := cluster(t)
	if _, err := c.Limit(t.Context(), "other", time.Hour); err == nil {
		t.Error("a limit for a pool that does not exist")
	}
	pool := func() []desk.VM {
		t.Helper()
		got, err := c.VMs(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, limit := range []time.Duration{7 * 24 * time.Hour, 0} {
		if n, err := c.Limit(t.Context(), pool()[0].Pool, limit); err != nil || n != 2 {
			t.Fatalf("%d %v", n, err)
		}
		if got := pool(); got[0].Limit != limit || got[1].Limit != limit {
			t.Errorf("%s: %+v", limit, got)
		}
	}
	by := time.Date(2026, 1, 8, 9, 0, 0, 0, time.UTC)
	for _, by := range []time.Time{by, {}} {
		if err := c.Offer(t.Context(), pool()[0], "v4", by); err != nil {
			t.Fatal(err)
		}
		if l := pool()[0].Lease; l.Ready != "v4" || !l.By.Equal(by) {
			t.Errorf("%+v", l)
		}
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

// Kubernetes takes 1 MiB for the whole ConfigMap.
func TestStatusOfManyDesktops(t *testing.T) {
	var big desk.Report
	id := func(i int) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(strconv.Itoa(i)))) }
	for i := range 5000 {
		big.Desktops = append(big.Desktops, desk.State{VM: "office-" + id(i)[:10], Pool: "office", State: "waits for a person",
			Detail: "the person was asked", Image: "registry.example.com/desktops/office@sha256:" + id(i%3)})
	}
	for i := range 1000 {
		big.Gone = append(big.Gone, desk.Gone{Device: id(i)[:52], VM: "office-" + id(i)[:10], UID: id(-i)[:36], Pool: "office"})
	}
	c := cluster(t)
	c.dyn.(*fake.FakeDynamicClient).PrependReactor("patch", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if size := len(a.(k8stesting.PatchAction).GetPatch()); size > 512<<10 {
			t.Errorf("the report has %d KiB", size>>10)
		}
		return false, nil, nil
	})
	o := load(t, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: bootc-vdi-status, namespace: home}\ndata: {broken: 'gzip:%', cut: '{'}")[0]
	if _, err := c.dyn.Resource(configMaps).Namespace("home").Create(t.Context(), o, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Publisher("home")(t.Context(), big); err != nil {
		t.Fatal(err)
	}
	got, err := c.ReadStatus(t.Context(), "home")
	if err != nil || got["desks"].Broken != nil || !reflect.DeepEqual(got["desks"].Report, big) {
		t.Errorf("read %d desktops: %v %v", len(got["desks"].Desktops), got["desks"].Broken, err)
	}
	for _, ns := range []string{"broken", "cut"} {
		if s := got[ns]; s.Broken == nil || !strings.Contains(s.Broken.Error(), ns) {
			t.Errorf("%s: %+v", ns, s)
		}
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
	got, err := joinPatch(vm(""), "p", "f", "s", time.Time{})
	if err != nil || !strings.Contains(string(got), `"secretRef":{"name":"s"}`) || !strings.Contains(string(got), `"test","path":"/metadata/resourceVersion","value":"5"`) {
		t.Errorf("%s %v", got, err)
	}
	got, err = joinPatch(vm(", {name: bootc-vdi-join, cloudInitNoCloud: {}}"), "p", "f", "s", time.Time{})
	if err != nil || strings.Contains(string(got), "volumes") {
		t.Errorf("a second disk: %s %v", got, err)
	}
	if _, err = joinPatch(vm(", {name: own, cloudInitNoCloud: {}}"), "p", "f", "s", time.Time{}); err == nil {
		t.Error("two cloud-init disks")
	}
	// The end date of the credential, on a VM with annotations and without.
	ends := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	const add = `{"op":"add","path":"/metadata/annotations/bootc-vdi.corral.dev~1credential-ends","value":"2026-02-03T04:05:06Z"}`
	if got, err = joinPatch(vm(""), "p", "f", "s", ends); err != nil || !strings.Contains(string(got), `{"op":"add","path":"/metadata/annotations","value":{}},`+add) {
		t.Errorf("%s %v", got, err)
	}
	old := vm("")
	old.SetAnnotations(map[string]string{desk.AnnoCredentialEnds: "x"})
	if got, err = joinPatch(old, "p", "f", "s", ends); err != nil || !strings.Contains(string(got), add) || strings.Contains(string(got), `"value":{}}`) {
		t.Errorf("%s %v", got, err)
	}
	if got, err = joinPatch(old, "p", "f", "s", time.Time{}); err != nil || !strings.Contains(string(got), `"remove","path":"/metadata/annotations/bootc-vdi.corral.dev~1credential-ends"`) {
		t.Errorf("an old date stays: %s %v", got, err)
	}
	ephemeral := vm("")
	ephemeral.SetLabels(map[string]string{desk.LabelMode: "ephemeral"})
	if _, err = joinPatch(ephemeral, "p", "f", "s", time.Time{}); err == nil {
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

// Runs the part of the user data that runs at each start, with a new credential.
func TestNewCredentialAtNextStart(t *testing.T) {
	dir := t.TempDir()
	config, cert, log := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "agent.crt"), filepath.Join(dir, "log")
	var o struct {
		Bootcmd []string `json:"bootcmd"`
	}
	if err := yaml.Unmarshal([]byte(userData([]byte("key: new\n"))), &o); err != nil || len(o.Bootcmd) != 1 {
		t.Fatalf("%+v %v", o, err)
	}
	script := strings.NewReplacer("/etc/flightctl/config.yaml", config, "/var/lib/flightctl/certs/agent.crt", cert).Replace(o.Bootcmd[0])
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\necho \"$@\" >>"+log+"\n"), 0o700); err != nil { //nolint:gosec // a script
		t.Fatal(err)
	}
	start := func() (string, string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("%s %v", out, err)
		}
		got, _ := os.ReadFile(config)
		calls, _ := os.ReadFile(log)
		return string(got), string(calls)
	}
	if got, calls := start(); got != "" || calls != "" {
		t.Errorf("the first start is for write_files: %q %q", got, calls)
	}
	if err := os.WriteFile(config, []byte("key: old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second start changes nothing
		if got, calls := start(); got != "key: new\n" || calls != "--no-block try-restart flightctl-agent.service\n" {
			t.Errorf("%q %q", got, calls)
		}
	}
	if info, err := os.Stat(config); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
	if err := errors.Join(os.WriteFile(cert, nil, 0o600), os.WriteFile(config, []byte("key: old\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got, _ := start(); got != "key: old\n" {
		t.Error("changed a desktop that has joined")
	}
}

func TestFreshPools(t *testing.T) {
	c := clusterOf(t, `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: p-1
  namespace: desks
  labels: {corral.dev/vdi-pool: p, corral.dev/vdi-mode: ephemeral}
  annotations: {corral.dev/vdi-golden: golden, corral.dev/vdi-made-from: golden}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: golden, namespace: desks, annotations: {corral.bootc/image: "img:1"}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: kept-1, namespace: desks, labels: {corral.dev/vdi-pool: kept}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: p-1
  namespace: school
  labels: {corral.dev/vdi-pool: p, corral.dev/vdi-mode: ephemeral}
  annotations: {corral.dev/vdi-golden: golden, corral.dev/vdi-made-from: golden}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: golden, namespace: school, annotations: {corral.bootc/image: "img:7", bootc-vdi.corral.dev/no-new-image: no space}}
`)
	pool := func(image, reason string) []FreshPool {
		return []FreshPool{{Name: "p", NoImage: reason, Desktops: []desk.State{{VM: "p-1", Pool: "p", State: "free", Image: image}}}}
	}
	here, school := pool("img:1", ""), pool("img:7", "no space")
	got, err := c.FreshPools(t.Context())
	if want := map[string][]FreshPool{"desks": here}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("one namespace: %+v %v", got, err)
	}
	c.ns = ""
	got, err = c.FreshPools(t.Context())
	if want := map[string][]FreshPool{"desks": here, "school": school}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("all: %+v %v", got, err)
	}
}

func TestSessions(t *testing.T) {
	c := clusterOf(t, `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: p-1
  namespace: desks
  labels: {corral.dev/vdi-pool: p, corral.dev/vdi-mode: ephemeral}
  annotations: {corral.dev/vdi-golden: p-golden-2, corral.dev/vdi-made-from: p-golden, corral.dev/vdi-assigned-to: ana}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: p-golden
  namespace: desks
  annotations: {corral.bootc/image: "img:1"}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: q-1
  namespace: desks
  labels: {corral.dev/vdi-pool: q}
`)
	desktops, templates, err := c.Sessions(t.Context(), "p")
	if err != nil || len(desktops) != 1 || desktops[0] != (desk.Session{VM: "p-1", Golden: "p-golden-2", MadeFrom: "p-golden", Ephemeral: true, Taken: true}) ||
		len(templates) != 1 || templates[0] != (desk.Template{VM: "p-golden", Image: "img:1"}) {
		t.Fatalf("%+v %+v %v", desktops, templates, err)
	}
	fresh, err := c.Fresh(t.Context())
	want := desk.State{VM: "p-1", Pool: "p", State: "in use", Image: "img:1", Detail: "the next session gets template p-golden-2"}
	if err != nil || len(fresh) != 1 || fresh[0] != want {
		t.Errorf("fresh desktops: %+v %v", fresh, err)
	}
	for _, reason := range []string{"no space", ""} {
		if err := c.NoNewImage(t.Context(), "p-golden", reason); err != nil {
			t.Fatal(err)
		}
		if got, err := c.WithoutNewImage(t.Context()); err != nil || got["p-golden"] != reason {
			t.Errorf("%q: %v %v", reason, got, err)
		}
	}
}

const grown = `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-1, namespace: desks, resourceVersion: "1", labels: {corral.dev/vdi-pool: office}}
spec: {template: {spec: {volumes: [{name: root}], domain: {devices: {disks: [{name: root}]}}}}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: golden, namespace: desks, resourceVersion: "1"}
spec: {template: {spec: {volumes: [{name: root}], domain: {devices: {disks: [{name: root}]}}}}}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: corral-vdi-pool-office, namespace: desks}
data: {spec: '{"version":1,"source":{"from":"golden","mode":"persistent"}}'}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: corral-vdi-pool-labs, namespace: desks}
data: {spec: '{"version":1,"source":{"from":"OTHER","mode":"ephemeral"}}'}
`

// The desktops that a pool gets later are clones of its template, so join changes that
// too, if it is known and for this pool alone.
func TestJoinPreparesTheTemplate(t *testing.T) {
	joinWith := func(objects string) (*Cluster, string) {
		t.Helper()
		c := clusterOf(t, objects)
		// The fake has no Apply for the Secret, and a patch may not test its version.
		c.dyn.(*fake.FakeDynamicClient).PrependReactor("patch", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret"}}, nil
		})
		names, why, err := c.Join(t.Context(), "office", "f", []byte("x: y"), time.Time{})
		if err != nil || !reflect.DeepEqual(names, []string{"office-1"}) {
			t.Fatalf("%v %v", names, err)
		}
		return c, why
	}
	c, why := joinWith(grown)
	golden, err := c.dyn.Resource(vms).Namespace("desks").Get(t.Context(), "golden", metav1.GetOptions{})
	if err != nil || why != "" {
		t.Fatal(why, err)
	}
	volumes, _, err := unstructured.NestedSlice(golden.Object, "spec", "template", "spec", "volumes")
	if l := golden.GetLabels(); err != nil || len(volumes) != 2 || l[desk.LabelFleet] != "f" || l[desk.LabelFor] != "office" {
		t.Errorf("%v %v %v", l, volumes, err)
	}
	if n, err := c.Hours(t.Context(), "office", "daily 20:00-06:00 UTC"); err != nil || n != 1 {
		t.Errorf("%d %v", n, err)
	}
	golden, err = c.dyn.Resource(vms).Namespace("desks").Get(t.Context(), "golden", metav1.GetOptions{})
	if err != nil || golden.GetAnnotations()[desk.AnnoHours] == "" {
		t.Errorf("new desktops would not know the hours: %v %v", golden.GetAnnotations(), err)
	}
	for name, objects := range map[string]string{
		"the same template": strings.Replace(grown, "OTHER", "golden", 1),
		"does not know":     strings.Replace(grown, `"from":"golden",`, "", 1),
		"was deleted":       strings.Replace(grown, "name: golden", "name: silver", 1),
	} {
		if _, why := joinWith(objects); !strings.Contains(why, name) {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// A pool that joined shows also those members that did not. A clone of its template in
// another pool, and a pool with a new desktop for each session, never join.
func TestMembersThatDidNotJoin(t *testing.T) {
	const more = `
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: office-3, namespace: desks, uid: u3, labels: {corral.dev/vdi-pool: office}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: labs-1, namespace: desks, uid: u4, labels: {corral.dev/vdi-pool: labs, bootc-vdi.corral.dev/fleet: f, bootc-vdi.corral.dev/pool: office}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: fresh-1, namespace: desks, uid: u5, labels: {corral.dev/vdi-pool: fresh, corral.dev/vdi-mode: ephemeral, bootc-vdi.corral.dev/fleet: f}}
`
	got, err := clusterOf(t, strings.TrimSuffix(objects, "\n")+more).VMs(t.Context())
	if err != nil || len(got) != 3 || got[2].Name != "office-3" && got[2].Fleet != "" {
		t.Errorf("%+v %v", got, err)
	}
	for _, vm := range got {
		if (vm.Fleet == "") != (vm.Name == "office-3") {
			t.Errorf("%+v", vm)
		}
	}
}
