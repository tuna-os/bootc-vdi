package kube

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const installation = `
apiVersion: v1
kind: Service
metadata: {name: flightctl-api, namespace: fc}
---
apiVersion: v1
kind: Service
metadata: {name: other, namespace: elsewhere}
---
apiVersion: v1
kind: Secret
metadata: {name: flightctl-ca-bundle, namespace: fc}
data: {ca-bundle.crt: Q0E=}
---
apiVersion: v1
kind: Namespace
metadata: {name: desks}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: bootc-vdi, namespace: fc}
subjects: [{kind: ServiceAccount, name: bootc-vdi, namespace: home}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: bootc-vdi, namespace: desks}
subjects: [{kind: ServiceAccount, name: bootc-vdi, namespace: home}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: bootc-vdi, namespace: else}
subjects: [{kind: User, name: bootc-vdi}]
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: bootc-vdi, namespace: home, generation: 2}
spec: {replicas: 2, template: {spec: {containers: [{name: controller, args: [run, "--namespace=desks,labs", --parallel=5]}]}}}
status: {observedGeneration: 2, replicas: 2, updatedReplicas: 2, availableReplicas: 2}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: bootc-vdi-status, namespace: home}
data: {other: '{}', desks: '{"time":"2026-01-01T00:00:00Z"}'}
`

func TestFindsFlightControl(t *testing.T) {
	c := clusterOf(t, installation)
	ns, err := c.FindFlightControl(t.Context())
	if err != nil || ns != "fc" {
		t.Fatalf("%q %v", ns, err)
	}
	if ca, err := c.FlightControlCA(t.Context(), ns); err != nil || ca != "CA" {
		t.Errorf("%q %v", ca, err)
	}
	if _, err := c.FlightControlCA(t.Context(), "desks"); err == nil {
		t.Error("a CA from nowhere")
	}
	two := clusterOf(t, installation+"---\napiVersion: v1\nkind: Service\nmetadata: {name: flightctl-api, namespace: fc2}\n")
	if _, err := two.FindFlightControl(t.Context()); err == nil || !strings.Contains(err.Error(), "fc2") {
		t.Errorf("chose one of two: %v", err)
	}
	if _, err := cluster(t).FindFlightControl(t.Context()); err == nil {
		t.Error("found none, and no error")
	}
}

func TestInstalled(t *testing.T) {
	c := clusterOf(t, installation)
	got, err := c.Installed(t.Context())
	if want := map[string][]string{"home": {"desks", "fc"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v %v", got, err)
	}
	if err := c.HasNamespaces(t.Context(), []string{"desks"}); err != nil {
		t.Error(err)
	}
	if err := c.HasNamespaces(t.Context(), []string{"desks", "typo"}); err == nil || !strings.Contains(err.Error(), "typo") {
		t.Errorf("%v", err)
	}
}

func TestWorks(t *testing.T) {
	c := clusterOf(t, installation)
	works := func(spaces ...string) bool {
		t.Helper()
		ok, err := c.Works(t.Context(), "home", spaces, map[string]Status{"desks": {Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if works("desks") {
		t.Error("an old look is no proof")
	}
	if err := c.Publisher("home")(t.Context(), desk.Report{}); err != nil {
		t.Fatal(err)
	}
	if works("desks") {
		t.Error("the time is the same")
	}
	c.now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	if err := c.Publisher("home")(t.Context(), desk.Report{}); err != nil {
		t.Fatal(err)
	}
	if !works("desks") || works("desks", "labs") {
		t.Error("it looked at desks, and not at labs")
	}
	o, err := c.dyn.Resource(deployments).Namespace("home").Get(t.Context(), "bootc-vdi", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	o.SetGeneration(3) // changed, and the old Pod still runs
	if _, err := c.dyn.Resource(deployments).Namespace("home").Update(t.Context(), o, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if works("desks") {
		t.Error("the old controller is no proof")
	}
}

func TestDrainAndRemove(t *testing.T) {
	ctx, c := t.Context(), clusterOf(t, installation+`---
apiVersion: coordination.k8s.io/v1
kind: Lease
metadata: {name: corral-vdi-office-2, namespace: desks, labels: {corral.dev/vdi-reserved: office-2}}
spec: {holderIdentity: bootc-vdi}
---
apiVersion: coordination.k8s.io/v1
kind: Lease
metadata: {name: corral-vdi-office-1, namespace: desks, labels: {corral.dev/vdi-reserved: office-1}}
spec: {holderIdentity: ana}
`)
	pools, err := c.PoolsOf(ctx, "home")
	if err != nil || !slices.Equal(pools, []string{"desks", "labs"}) {
		t.Fatalf("%v %v", pools, err)
	}
	if none, err := c.PoolsOf(ctx, "nowhere"); err != nil || none != nil {
		t.Errorf("%v %v", none, err)
	}
	for range 2 {
		if err := c.Drain(ctx, "home"); err != nil {
			t.Fatal(err)
		}
	}
	if _, args, err := c.controllerArgs(ctx, "home"); err != nil || !slices.Equal(args, []string{"run", "--namespace=desks,labs", "--parallel=5", "--drain"}) {
		t.Errorf("%q %v", args, err)
	}

	if _, known, err := c.Busy(ctx, "home", []string{"desks"}); err != nil || known {
		t.Errorf("a report from before the drain counts: %v", err)
	}
	if err := c.Publisher("home")(ctx, desk.Report{Draining: true, Desktops: []desk.State{{VM: "a", State: "updating", Busy: true}, {VM: "b"}}}); err != nil {
		t.Fatal(err)
	}
	if busy, known, err := c.Busy(ctx, "home", []string{"desks"}); err != nil || !known || !slices.Equal(busy, []string{"a: updating"}) {
		t.Errorf("%q %v %v", busy, known, err)
	}
	if _, known, err := c.Busy(ctx, "home", []string{"desks", "labs"}); err != nil || known {
		t.Errorf("labs has no report yet: %v", err)
	}

	if held, err := c.Reserved(ctx, "desks"); err != nil || !slices.Equal(held, []string{"office-2"}) {
		t.Errorf("%q %v", held, err)
	}
	if gone, err := c.StopController(ctx, "home"); err != nil || gone {
		t.Errorf("%v %v", gone, err)
	}
	if gone, err := c.StopController(ctx, "home"); err != nil || !gone {
		t.Errorf("%v %v", gone, err)
	}
	for range 2 {
		if err := c.Remove(ctx, "home", []string{"desks", "fc"}); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := c.Installed(ctx); err != nil || len(left) != 0 {
		t.Errorf("%v %v", left, err)
	}
	// What others own is still there.
	if held, err := c.Reserved(ctx, "desks"); err != nil || len(held) != 1 {
		t.Errorf("%q %v", held, err)
	}
	if err := c.HasNamespaces(ctx, []string{"desks"}); err != nil {
		t.Error(err)
	}
	if _, err := c.FindFlightControl(ctx); err != nil {
		t.Error(err)
	}
}

func TestRemoveFollowers(t *testing.T) {
	ctx, c := t.Context(), clusterOf(t, installation+`---
apiVersion: apps/v1
kind: Deployment
metadata: {name: bootc-vdi-follow-desks-fresh, namespace: home, labels: {app.kubernetes.io/name: bootc-vdi-follow, bootc-vdi.corral.dev/pool: fresh, bootc-vdi.corral.dev/namespace: desks}}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: bootc-vdi-follow, namespace: desks}
subjects: [{kind: ServiceAccount, name: bootc-vdi-follow, namespace: home}]
`)
	followers, err := c.Followers(ctx, "home")
	if err != nil || !slices.Equal(followers, []Follower{{"bootc-vdi-follow-desks-fresh", "fresh", "desks"}}) {
		t.Fatalf("%v %v", followers, err)
	}
	rights, err := c.RightsOf(ctx, "bootc-vdi-follow")
	if err != nil || !reflect.DeepEqual(rights, map[string][]string{"home": {"desks"}}) {
		t.Fatalf("%v %v", rights, err)
	}
	for range 2 {
		if err := c.RemoveFollowers(ctx, "home", followers, rights["home"]); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := c.Followers(ctx, "home"); err != nil || len(left) > 0 {
		t.Errorf("%v %v", left, err)
	}
	if left, err := c.RightsOf(ctx, "bootc-vdi-follow"); err != nil || len(left) > 0 {
		t.Errorf("%v %v", left, err)
	}
	if left, err := c.Installed(ctx); err != nil || len(left["home"]) != 2 {
		t.Errorf("the controller lost its rights: %v %v", left, err)
	}
}
