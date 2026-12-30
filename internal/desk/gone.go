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
		if in := l[DeviceCluster]; in != "" && c.ID != "" && in != c.ID {
			continue // of a VM in another cluster, which may well exist
		}
		if exist == nil {
			// Also a VM that somebody took out of its pool exists.
			var err error
			if exist, err = c.Cluster.UIDs(ctx); err != nil {
				return nil, fmt.Errorf("listing all VMs: %w", err)
			}
		}
		if !exist[uid] {
			out = append(out, Gone{Device: d.Metadata.Name, VM: l[DeviceVM], UID: uid, Pool: l[DevicePool], Cluster: l[DeviceCluster]})
		}
	}
	return out, nil
}

// manyNames is how many devices get the label of the cluster in one round. All that
// joined before the label existed need it, and that can be thousands.
const manyNames = 50

// nameCluster labels the devices of our VMs with the cluster. The UID of a VM is the
// only one in the world, so a device with the UID of a VM here is of this cluster,
// whatever its label says.
func (c *Controller) nameCluster(ctx context.Context, views []view) error {
	if c.ID == "" {
		return nil
	}
	left := manyNames
	var errs []error
	for _, v := range views {
		if v.device == nil || v.label(DeviceCluster) == c.ID {
			continue
		}
		if left--; left < 0 || ctx.Err() != nil {
			break
		}
		if err := c.Fleets.SetLabels(ctx, v.device.Metadata.Name, map[string]string{DeviceCluster: c.ID}); err != nil {
			errs = append(errs, fmt.Errorf("naming the cluster on the device of %s: %w", v.Name, err))
		}
	}
	return errors.Join(errs...)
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
	if d.Metadata.Name != g.Device || g.UID == "" || l[DeviceVMUID] != g.UID || l[DeviceSpace] != namespace || l[DeviceCluster] != g.Cluster {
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
