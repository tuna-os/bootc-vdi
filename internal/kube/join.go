package kube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

// diskName is the disk that carries the credential into the VM.
const diskName = "bootc-vdi-join"

// Join marks the members of a pool for a fleet, and gives them the agent's
// configuration through cloud-init. It is safe to run again, for example after
// the pool grew or for a new credential.
func (c *Cluster) Join(ctx context.Context, pool, fleet string, agentConfig []byte) ([]string, error) {
	list, err := c.dyn.Resource(vms).Namespace(c.ns).List(ctx, metav1.ListOptions{LabelSelector: desk.LabelPool + "=" + pool})
	if err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, fmt.Errorf("pool %q has no desktops in namespace %s", pool, c.ns)
	}
	secret := pool + "-bootc-vdi"
	patches := map[string][]byte{}
	for i := range list.Items {
		// Look at all of them before the first change.
		if patches[list.Items[i].GetName()], err = joinPatch(&list.Items[i], fleet, secret); err != nil {
			return nil, err
		}
	}
	if err := c.applySecret(ctx, secret, userData(agentConfig)); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		name := list.Items[i].GetName()
		if _, err := c.dyn.Resource(vms).Namespace(c.ns).Patch(ctx, name, types.JSONPatchType, patches[name], metav1.PatchOptions{}); err != nil {
			return names, fmt.Errorf("changing %s: %w", name, err)
		}
		names = append(names, name)
	}
	return names, nil
}

// userData puts the agent's configuration where the agent looks for it.
func userData(agentConfig []byte) string {
	return "#cloud-config\nwrite_files:\n  - path: /etc/flightctl/config.yaml\n    permissions: \"0600\"\n" +
		"    encoding: b64\n    content: " + base64.StdEncoding.EncodeToString(agentConfig) + "\n"
}

func (c *Cluster) applySecret(ctx context.Context, name, data string) error {
	o := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata":   map[string]any{"name": name, "namespace": c.ns},
		"stringData": map[string]any{"userdata": data},
	}}
	_, err := c.dyn.Resource(secrets).Namespace(c.ns).Apply(ctx, name, o, metav1.ApplyOptions{FieldManager: desk.Holder, Force: true})
	return err
}

// joinPatch is the change to one VM: a label, and the disk if it is missing. It
// fails if the VM is no longer the one that was read.
func joinPatch(vm *unstructured.Unstructured, fleet, secret string) ([]byte, error) {
	name := vm.GetName()
	if vm.GetLabels()[desk.LabelMode] == "ephemeral" {
		return nil, fmt.Errorf("%s is made new for each session, so it must not join: build its pool from the new image instead", name)
	}
	base := []string{"spec", "template", "spec"}
	volumes, _, err := unstructured.NestedSlice(vm.Object, append(base, "volumes")...)
	if err != nil {
		return nil, err
	}
	disks, _, err := unstructured.NestedSlice(vm.Object, append(base, "domain", "devices", "disks")...)
	if err != nil {
		return nil, err
	}
	if len(volumes) == 0 || len(disks) == 0 {
		return nil, fmt.Errorf("%s has no disk", name)
	}
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	ops := []op{
		{"test", "/metadata/resourceVersion", vm.GetResourceVersion()},
		{"add", "/metadata/labels/bootc-vdi.corral.dev~1fleet", fleet},
	}
	for _, v := range volumes {
		volume, _ := v.(map[string]any)
		if volume["name"] == diskName {
			return json.Marshal(ops)
		}
		if volume["cloudInitNoCloud"] != nil || volume["cloudInitConfigDrive"] != nil {
			return nil, fmt.Errorf("%s has cloud-init data of its own already", name)
		}
	}
	ops = append(ops,
		op{"add", "/spec/template/spec/domain/devices/disks/-", map[string]any{"name": diskName, "disk": map[string]any{"bus": "virtio"}}},
		op{"add", "/spec/template/spec/volumes/-", map[string]any{
			"name": diskName, "cloudInitNoCloud": map[string]any{"secretRef": map[string]any{"name": secret}},
		}})
	return json.Marshal(ops)
}

// UpdateNow says that this version may restart the desktop of a person.
func (c *Cluster) UpdateNow(ctx context.Context, vm, version string) error {
	if version == "" {
		return errors.New("the fleet has no version yet")
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{desk.AnnoUpdateNow: version}}})
	if err != nil {
		return err
	}
	_, err = c.dyn.Resource(vms).Namespace(c.ns).Patch(ctx, vm, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// FleetOf is the fleet of one desktop.
func (c *Cluster) FleetOf(ctx context.Context, vm string) (string, error) {
	o, err := c.dyn.Resource(vms).Namespace(c.ns).Get(ctx, vm, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if fleet := o.GetLabels()[desk.LabelFleet]; fleet != "" {
		return fleet, nil
	}
	return "", fmt.Errorf("%s has not joined a fleet", vm)
}
