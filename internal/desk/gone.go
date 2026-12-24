package desk

import (
	"context"
	"errors"
	"fmt"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

// gone finds the devices whose VM was deleted. It looks at the VMs after it was
// given the devices, so a VM that has just joined is never missing.
func (c *Controller) gone(ctx context.Context, vms []VM, devices []flightctl.Device) ([]Gone, error) {
	known := map[string]bool{"": true} // a device without the label is not ours
	for _, vm := range vms {
		known[vm.UID] = true
	}
	var exist map[string]bool
	var out []Gone
	for _, d := range devices {
		l := d.Metadata.Labels
		uid := l[DeviceVMUID]
		if known[uid] || l[DeviceSpace] != c.Namespace || len(out) == maxGone {
			continue
		}
		if exist == nil {
			// Also a VM that somebody took out of its pool exists.
			var err error
			if exist, err = c.Cluster.UIDs(ctx); err != nil {
				return nil, fmt.Errorf("listing all VMs: %w", err)
			}
		}
		if !exist[uid] {
			out = append(out, Gone{Device: d.Metadata.Name, VM: l[DeviceVM], UID: uid, Pool: l[DevicePool]})
		}
	}
	return out, nil
}

// Admin is Flight Control with the account of an admin. The controller has no
// right to delete a device.
type Admin interface {
	Device(ctx context.Context, name string) (flightctl.Device, error)
	DeleteDevice(ctx context.Context, name string) error
}

// Forget deletes the device of a VM that was deleted. It looks at both again
// first, and does nothing when it is not sure. False means that the device was
// not there any more.
func Forget(ctx context.Context, vms interface {
	UIDs(ctx context.Context) (map[string]bool, error)
}, admin Admin, namespace string, g Gone) (bool, error) {
	d, err := admin.Device(ctx, g.Device)
	if errors.Is(err, flightctl.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	l := d.Metadata.Labels
	if d.Metadata.Name != g.Device || g.UID == "" || l[DeviceVMUID] != g.UID || l[DeviceSpace] != namespace {
		return false, errors.New("it is for another VM now")
	}
	exist, err := vms.UIDs(ctx)
	if err != nil {
		return false, fmt.Errorf("listing the VMs: %w", err)
	}
	if exist[g.UID] {
		return false, errors.New("its VM exists")
	}
	return true, admin.DeleteDevice(ctx, g.Device)
}
