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
	"fmt"
	"slices"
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

	// AnnoCredentialEnds is on the same VM: when the credential of its pool ends.
	// The controller may not read the Secret that has the credential.
	AnnoCredentialEnds = "bootc-vdi.corral.dev/credential-ends"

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
	CredentialEnds         time.Time // zero: not known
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
	// Credentials has those pools whose end date is known.
	Credentials []Credential `json:"credentials,omitempty"`
	Gone        []Gone       `json:"gone,omitempty"`
}

// Credential is what new desktops of a pool join with.
type Credential struct {
	Pool string    `json:"pool"`
	Ends time.Time `json:"ends"`
}

const newCredential = "corral bootc-vdi join with a new one replaces it"

// Warning is empty while the credential is valid for 30 days or more.
func (c Credential) Warning(now time.Time) string {
	left := c.Ends.Sub(now)
	switch day := c.Ends.UTC().Format(time.DateOnly); {
	case left <= 0:
		return "the credential of pool " + c.Pool + " ended on " + day + ", so new desktops cannot join: " + newCredential
	case left < 30*24*time.Hour:
		return fmt.Sprintf("the credential of pool %s ends on %s, in %d days: %s", c.Pool, day, int(left.Hours()/24), newCredential)
	}
	return ""
}

// credentials has the end date for each pool. join writes it on each VM, so
// after a join that stopped in the middle the latest one is right.
func credentials(vms []VM) []Credential {
	var out []Credential
	for _, vm := range vms {
		if vm.CredentialEnds.IsZero() {
			continue
		}
		i := slices.IndexFunc(out, func(c Credential) bool { return c.Pool == vm.Pool })
		if i < 0 {
			out = append(out, Credential{vm.Pool, vm.CredentialEnds})
		} else if vm.CredentialEnds.After(out[i].Ends) {
			out[i].Ends = vm.CredentialEnds
		}
	}
	return out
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
