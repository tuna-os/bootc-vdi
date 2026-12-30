package kube

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

var ready = map[string]string{
	"kubevirt": `
apiVersion: kubevirt.io/v1
kind: KubeVirt
metadata: {name: kv, namespace: kubevirt}
spec: {configuration: {developerConfiguration: {featureGates: [Snapshot]}}}
status: {phase: Deployed, observedKubeVirtVersion: v1.8.2}`,
	"class": `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast, annotations: {storageclass.kubernetes.io/is-default-class: "true"}}
provisioner: csi.example.com`,
	"snapshots": `
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshotClass
metadata: {name: snaps}
driver: csi.example.com`,
	"namespace": `
apiVersion: v1
kind: Namespace
metadata: {name: desks}`,
	"flightctl": `
apiVersion: v1
kind: Service
metadata: {name: flightctl-api, namespace: flightctl}`,
	"corral": `
apiVersion: apps/v1
kind: Deployment
metadata: {name: corral-web, namespace: corral, labels: {app: corral-web}}
spec: {template: {spec: {containers: [{name: web, env: [{name: CORRAL_VDI_BROKER, value: "1"}, {name: CORRAL_ADMINS, value: alice}]}]}}}`,
}

func TestRequirements(t *testing.T) {
	for name, tt := range map[string]struct {
		without, old, new, class string
		missing, says            string // the one that is not good
	}{
		"all is there":          {},
		"no KubeVirt":           {without: "kubevirt", missing: "KubeVirt"},
		"KubeVirt starts":       {old: "Deployed", new: "Deploying", missing: "KubeVirt"},
		"no snapshots":          {old: "featureGates: [Snapshot]", new: "featureGates: []", missing: "KubeVirt's snapshots", says: "kubevirt/kv"},
		"on in a new KubeVirt":  {old: "[Snapshot]}}}\nstatus: {phase: Deployed, observedKubeVirtVersion: v1.8.2}", new: "[]}}}\nstatus: {phase: Deployed, observedKubeVirtVersion: v1.10.0}"},
		"no storage class":      {without: "class", missing: "Storage"},
		"none is the default":   {old: `"true"`, new: `"false"`, missing: "Storage", says: "fast"},
		"named and not default": {old: `"true"`, new: `"false"`, class: "fast"},
		"a wrong name":          {class: "slow", missing: "Storage", says: "slow"},
		"no snapshot class":     {without: "snapshots", missing: "Snapshots of the storage"},
		"of another storage":    {old: "driver: csi", new: "driver: nfs", missing: "Snapshots of the storage"},
		"no namespace":          {without: "namespace", missing: "Namespace desks"},
		"no Flight Control":     {without: "flightctl", missing: "Flight Control"},
		"no desktops in Corral": {old: "name: CORRAL_VDI_BROKER", new: "name: X", missing: "Desktops in Corral", says: "-n corral set env deployment/corral-web CORRAL_VDI_BROKER=1"},
		"everybody is an admin": {old: "value: alice", new: `value: ""`, missing: "Admins of Corral"},
	} {
		t.Run(name, func(t *testing.T) {
			var docs []string
			for _, key := range slices.Sorted(maps.Keys(ready)) {
				if key != tt.without {
					docs = append(docs, strings.Replace(ready[key], tt.old, tt.new, 1))
				}
			}
			for _, c := range clusterOf(t, strings.Join(docs, "\n---")).Requirements(t.Context(), tt.class) {
				if (c.Name == tt.missing) != (c.Is == Missing) || c.Is == Unknown {
					t.Errorf("%+v", c)
				}
				if c.Name == tt.missing && !strings.Contains(c.Detail, tt.says) {
					t.Errorf("%+v does not say %s", c, tt.says)
				}
			}
		})
	}
}

// Without the right to look, nothing is called good or missing.
func TestRequirementsUnknown(t *testing.T) {
	c := cluster(t)
	c.dyn.(*fake.FakeDynamicClient).PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no right")
	})
	for _, x := range c.Requirements(t.Context(), "") {
		if x.Is != Unknown {
			t.Errorf("%+v", x)
		}
	}
}
