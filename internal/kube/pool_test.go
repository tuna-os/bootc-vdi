package kube

import (
	"strings"
	"testing"
)

func TestPool(t *testing.T) {
	const vm = `
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: NAME, namespace: desks, annotations: {corral.bootc/image: "r/x:1"}, labels: {LABELS}}`
	c := clusterOf(t, `
apiVersion: v1
kind: ConfigMap
metadata: {name: corral-vdi-pool-office, namespace: desks}
data: {spec: '{"source":{"from":"office-golden","mode":"persistent"}}'}
---`+one(vm, "office-golden", "")+"\n---"+
		one(vm, "office-1", `corral.dev/vdi-pool: office, bootc-vdi.corral.dev/fleet: f`)+"\n---"+
		one(vm, "office-2", `corral.dev/vdi-pool: office`)+"\n---"+
		one(vm, "labs-1", `corral.dev/vdi-pool: labs`)+"\n---"+
		one(vm, "new-golden", ""))
	for pool, want := range map[string]Pool{
		"office": {Known: true, Desktops: 2, Apart: 2, HasGolden: true, Golden: "r/x:1"},
		"new":    {Apart: 1, HasGolden: true, Golden: "r/x:1"},
		"none":   {},
	} {
		if got, err := c.Pool(t.Context(), pool, "f"); err != nil || got != want {
			t.Errorf("%s: %+v %v", pool, got, err)
		}
	}
}

func one(doc, name, labels string) string {
	return strings.NewReplacer("NAME", name, "LABELS", labels).Replace(doc)
}
