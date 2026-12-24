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
