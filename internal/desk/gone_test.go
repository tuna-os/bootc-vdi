package desk

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

func device(name string, labels map[string]string) *flightctl.Device {
	d := &flightctl.Device{}
	d.Metadata.Name, d.Metadata.Labels = name, labels
	return d
}

func TestGone(t *testing.T) {
	w, c := newWorld(t, 2)
	w.rounds(c, 40)
	lost := w.vm("office-2").UID
	w.vms = w.vms[:1]
	w.devices = append(w.devices,
		device("kept", map[string]string{DeviceSpace: "desks", DeviceVMUID: "golden"}), // its VM exists, but is in no pool now
		device("labs", map[string]string{DeviceSpace: "labs", DeviceVMUID: "uid-1-of-labs"}),
		device("stranger", map[string]string{DeviceSpace: "desks"}))
	r, err := c.Round(t.Context())
	want := []Gone{{Device: "dev-" + lost, VM: "office-2", UID: lost, Pool: "office"}}
	if err != nil || !slices.Equal(r.Gone, want) {
		t.Fatalf("%+v %v", r, err)
	}
	w.vms = nil // the last desktop too: it must still say so
	if r, err = c.Round(t.Context()); err != nil || len(r.Gone) != 2 || r.Desktops == nil {
		t.Fatalf("%+v %v", r, err)
	}
	w.listErr = errors.New("no answer")
	if r, err = c.Round(t.Context()); err == nil || r != nil {
		t.Fatalf("called VMs deleted that it could not list: %+v", r)
	}
}

type admin struct {
	device  *flightctl.Device
	err     error
	deleted []string
	onRead  func()
}

func (a *admin) Device(context.Context, string) (flightctl.Device, error) {
	if a.onRead != nil {
		a.onRead()
	}
	if a.device == nil {
		return flightctl.Device{}, a.err
	}
	return *a.device, a.err
}
func (a *admin) DeleteDevice(_ context.Context, name string) error {
	a.deleted = append(a.deleted, name)
	return nil
}

func TestForget(t *testing.T) {
	labels := func(ns, uid string) map[string]string { return map[string]string{DeviceSpace: ns, DeviceVMUID: uid} }
	g := Gone{Device: "d", VM: "office-9", UID: "uid-9"}
	for name, tt := range map[string]struct {
		change          func(*world, *admin)
		gone            Gone
		removed, failed bool
	}{
		"deleted VM":                  {removed: true},
		"device is not there":         {change: func(_ *world, a *admin) { a.device, a.err = nil, flightctl.ErrNotFound }},
		"device cannot be read":       {change: func(_ *world, a *admin) { a.device, a.err = nil, errors.New("no right") }, failed: true},
		"VM exists":                   {change: func(w *world, _ *admin) { w.vms[0].UID = "uid-9" }, failed: true},
		"VMs cannot be listed":        {change: func(w *world, _ *admin) { w.listErr = errors.New("no answer") }, failed: true},
		"device got another VM":       {change: func(_ *world, a *admin) { a.device = device("d", labels("desks", "uid-1")) }, failed: true},
		"device of other pools":       {change: func(_ *world, a *admin) { a.device = device("d", labels("labs", "uid-9")) }, failed: true},
		"device without a VM":         {change: func(_ *world, a *admin) { a.device = device("d", labels("desks", "")) }, gone: Gone{Device: "d"}, failed: true},
		"device of another cluster":   {change: func(_ *world, a *admin) { a.device.Metadata.Labels[DeviceCluster] = "berlin" }, failed: true},
		"VM is back while it is read": {change: func(w *world, a *admin) { a.onRead = func() { w.vms[0].UID = "uid-9" } }, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := newWorld(t, 1)
			a := &admin{device: device("d", labels("desks", "uid-9"))}
			if tt.change != nil {
				tt.change(w, a)
			}
			if tt.gone == (Gone{}) {
				tt.gone = g
			}
			removed, err := Forget(t.Context(), w, a, "desks", tt.gone)
			if (err != nil) != tt.failed || err == nil && removed != tt.removed || (len(a.deleted) == 1) != tt.removed {
				t.Errorf("removed %v, deleted %v, error %v", removed, a.deleted, err)
			}
		})
	}
}

// Two clusters use one Flight Control, with the same namespace and names of VMs.
func TestTwoClusters(t *testing.T) {
	w, c := newWorld(t, 2)
	w.rounds(c, 40) // before the controller knew its cluster
	c.ID = "berlin"
	// The label of a VM that is here can be wrong. Its device is ours all the same.
	w.device(w.vm("office-1")).Metadata.Labels[DeviceCluster] = "old-name"
	w.vms = append(w.vms, &VM{Name: "office-3", UID: "uid-3", Pool: "office", Fleet: "office", Stopped: true})
	w.rounds(c, 40)
	for _, vm := range w.vms {
		if d := w.device(vm); d == nil || d.Metadata.Labels[DeviceCluster] != "berlin" {
			t.Errorf("the device of %s: %+v", vm.Name, d)
		}
	}
	lost := w.vm("office-2").UID
	w.vms = append(w.vms[:1], w.vms[2:]...)
	theirs := func(name, cluster string) *flightctl.Device {
		return device(name, map[string]string{DeviceSpace: "desks", DeviceVM: "office-1", DeviceVMUID: "uid-of-" + name, DeviceCluster: cluster})
	}
	w.devices = append(w.devices, theirs("paris", "paris"), theirs("older", ""))
	r, err := c.Round(t.Context())
	want := []Gone{{Device: "dev-" + lost, VM: "office-2", UID: lost, Pool: "office", Cluster: "berlin"}, {Device: "older", VM: "office-1", UID: "uid-of-older"}}
	if err != nil || !slices.Equal(r.Gone, want) {
		t.Fatalf("%+v %v", r.Gone, err)
	}
}
