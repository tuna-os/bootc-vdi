// Package desk lets the desktops of Corral pools join Flight Control, and
// updates each one only while nobody uses it. docs/design.md says why.
//
// Corral gives a desktop to a person by making a Lease, and the first writer
// wins. This package makes the same Lease before it lets a desktop update. So a
// person never gets a desktop that is about to restart, and Corral needs no
// change for it.
package desk

import (
	"context"
	"strings"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

const (
	// Holder is the holder of the Lease while a desktop joins or updates.
	Holder = "bootc-vdi"

	// Corral's contract (pkg/vdi in tuna-os/corral).
	LabelPool     = "corral.dev/vdi-pool"
	LabelMode     = "corral.dev/vdi-mode"
	LabelAssigned = "corral.dev/vdi-assigned-to"
	LeasePrefix   = "corral-vdi-"
	LabelReserved = "corral.dev/vdi-reserved" // on our own Leases

	// On the Lease of a person: the version that waits for them, and the
	// version that they said yes to. Both end with the claim.
	AnnoUpdateReady = "corral.dev/vdi-update-ready"
	AnnoUpdateNow   = "corral.dev/vdi-update-now"

	// LabelFleet is on a VM that should be in Flight Control.
	LabelFleet = "bootc-vdi.corral.dev/fleet"

	// On the device. Only a device with DeviceUpdates=on is in the fleet.
	DevicePool    = "corral.dev/pool"
	DeviceSpace   = "corral.dev/namespace"
	DeviceVM      = "corral.dev/vm"
	DeviceVMUID   = "corral.dev/vm-uid"
	DeviceUpdates = "corral.dev/updates"
	DeviceFailed  = "corral.dev/failed-version"
)

// Lease is the claim on a desktop.
type Lease struct {
	Holder  string
	Since   time.Time
	Version string
	Ready   string // AnnoUpdateReady
	Now     string // AnnoUpdateNow
}

// VM is one member of a pool.
type VM struct {
	Name, UID, Pool, Fleet string
	Assigned               string // a person that Corral assigned without a Lease
	Stopped                bool   // it is off, and has no instance
	Ready                  bool   // it has a running instance
	BoardUUID              string // of the running instance
	Lease                  *Lease
}

func (v VM) ours() bool { return v.Lease != nil && v.Lease.Holder == Holder }
func (v VM) taken() bool {
	return v.Assigned != "" || v.Lease != nil && v.Lease.Holder != "" && v.Lease.Holder != Holder
}

// said reports a person's yes to version.
func (v VM) said(version string) bool {
	return version != "" && v.Lease != nil && v.Lease.Now == version
}

// Cluster is what the controller needs from Kubernetes.
type Cluster interface {
	VMs(ctx context.Context) ([]VM, error)
	// UIDs are the UIDs of all VMs of the namespace, in a pool or not. An error
	// means that nobody knows, and never that there are none.
	UIDs(ctx context.Context) (map[string]bool, error)
	Start(ctx context.Context, vm string) error
	Stop(ctx context.Context, vm string) error
	// Acquire makes the Lease of a VM. It is false when there is one already.
	Acquire(ctx context.Context, vm VM) (bool, error)
	// Renew starts the time of our own Lease again.
	Renew(ctx context.Context, vm VM) error
	// Offer tells the person who has the VM that version waits for them. Empty
	// takes the offer back.
	Offer(ctx context.Context, vm VM, version string) error
	// Release deletes the Lease, if it is still the one that vm shows.
	Release(ctx context.Context, vm VM) error
}

// Fleets is what the controller needs from Flight Control.
type Fleets interface {
	Devices(ctx context.Context, selector string) ([]flightctl.Device, error)
	Requests(ctx context.Context) ([]flightctl.Request, error)
	FleetVersion(ctx context.Context, fleet string) (string, error)
	Approve(ctx context.Context, request string, labels map[string]string) error
	SetLabels(ctx context.Context, device string, labels map[string]string) error
}

// State says what a desktop does now, for people.
type State struct {
	VM     string `json:"vm"`
	Pool   string `json:"pool"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	Image  string `json:"image,omitempty"`
	// Busy means that the controller has not finished with this desktop: if it
	// went away now, the desktop would stay reserved, or restart under a person.
	Busy bool `json:"busy,omitempty"`
}

// Report is what one round found.
type Report struct {
	Draining bool    `json:"draining,omitempty"`
	Desktops []State `json:"desktops"`
	Gone     []Gone  `json:"gone,omitempty"`
}

// Gone is a device in Flight Control whose VM was deleted.
type Gone struct {
	Device string `json:"device"`
	VM     string `json:"vm"`
	UID    string `json:"uid"`
	Pool   string `json:"pool"`
}

// maxGone keeps the report small enough for a ConfigMap. The next ones show when
// these are cleaned.
const maxGone = 1000

func sameUUID(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
