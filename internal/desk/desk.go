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
	// AnnoUpdateBy is there too if the pool has a limit: from then on, we do not
	// wait for a yes. Corral shows it, so it never comes forward.
	AnnoUpdateBy = "corral.dev/vdi-update-by"

	// AnnoStoppedAt is on the Lease of a person whose session is over: Corral has
	// stopped the desktop and keeps it for them.
	AnnoStoppedAt = "corral.dev/vdi-stopped-at"

	// AnnoMark is "<time> <who> <action>" on the Lease of a person. Until that time,
	// Corral does not start the desktop or give it back, and who has it to
	// themselves. With "update", Corral tells the person so, and stops the
	// desktop when we did not end in time.
	AnnoMark   = "corral.dev/vdi-release"
	markUpdate = "update"
	// AnnoBorrowed is our own, beside our mark: from here on the desktop runs for us.
	AnnoBorrowed = "bootc-vdi.corral.dev/borrowed"

	// LabelFleet is on a VM that should be in Flight Control.
	LabelFleet = "bootc-vdi.corral.dev/fleet"

	// LabelFor is on the template of a pool that joined, and so on its clones: the
	// pool. LabelFleet on a VM of another pool means nothing then.
	LabelFor = "bootc-vdi.corral.dev/pool"

	// AnnoCredentialEnds is on the same VM: when the credential of its pool ends.
	// The controller may not read the Secret that has the credential.
	AnnoCredentialEnds = "bootc-vdi.corral.dev/credential-ends"

	// AnnoLimit is on a VM too: how long an update of its pool waits for a person.
	// It counts for all VMs of the pool.
	AnnoLimit = "bootc-vdi.corral.dev/update-within"

	// AnnoHours is on a VM too: the hours when updates of its pool may begin. It
	// counts for all VMs of the pool.
	AnnoHours = "bootc-vdi.corral.dev/update-hours"

	// On the device. Only a device with DeviceUpdates=on is in the fleet.
	DevicePool    = "corral.dev/pool"
	DeviceSpace   = "corral.dev/namespace"
	DeviceVM      = "corral.dev/vm"
	DeviceVMUID   = "corral.dev/vm-uid"
	DeviceUpdates = "corral.dev/updates"
	DeviceFailed  = "corral.dev/failed-version"
	// DeviceCluster is the cluster of the VM. Two clusters can use one Flight Control,
	// and have namespaces and VMs with the same names.
	DeviceCluster = "corral.dev/cluster"
)

// Lease is the claim on a desktop.
type Lease struct {
	Holder  string
	Since   time.Time
	Version string
	Ready   string    // AnnoUpdateReady
	Now     string    // AnnoUpdateNow
	By      time.Time // AnnoUpdateBy
	Over    bool      // AnnoStoppedAt: the person's session is over
	Mark    Mark      // AnnoMark
	Began   bool      // AnnoBorrowed
}

// Mark is who has a person's desktop to themselves, and until when.
type Mark struct {
	By    string
	Until time.Time
}

// ParseMark reads AnnoMark.
func ParseMark(s string) Mark {
	until, rest, _ := strings.Cut(s, " ")
	by, _, _ := strings.Cut(rest, " ")
	at, err := time.Parse(time.RFC3339Nano, until)
	if err != nil {
		return Mark{By: s} // Corral does the same: it is somebody's
	}
	return Mark{By: by, Until: at}
}

// UpdateMark is what AnnoMark says while we have a desktop until then.
func UpdateMark(until time.Time) string {
	return until.UTC().Format(time.RFC3339Nano) + " " + Holder + " " + markUpdate
}

// VM is one member of a pool that joined. Fleet is empty for one that was made since
// and was not prepared.
type VM struct {
	Name, UID, Pool, Fleet string
	Assigned               string // a person that Corral assigned without a Lease
	Stopped                bool   // it is off, and has no instance
	Ready                  bool   // it has a running instance
	BoardUUID              string // of the running instance
	Lease                  *Lease
	CredentialEnds         time.Time     // zero: not known
	Limit                  time.Duration // AnnoLimit; 0: none
	Hours                  string        // AnnoHours; empty: any
}

// ours means that nobody else starts, stops or gets the desktop: it is reserved, or
// borrowed from the person who has it.
func (v VM) ours() bool     { return v.Lease != nil && v.Lease.Holder == Holder || v.borrowed() }
func (v VM) borrowed() bool { return v.persons() && v.Lease.Mark.By == Holder }
func (v VM) taken() bool    { return !v.borrowed() && (v.Assigned != "" || v.persons()) }

// persons means that a person has the Lease.
func (v VM) persons() bool {
	return v.Lease != nil && v.Lease.Holder != "" && v.Lease.Holder != Holder
}

// away means that a person has the desktop and does not use it: Corral ended their
// session, and it is off since.
func (v VM) away() bool { return v.persons() && v.Lease.Over && v.Lease.Mark.By == "" && v.Stopped }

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
	// Borrow marks the Lease of the person who has the VM until then. It is false
	// when somebody changed the Lease.
	Borrow(ctx context.Context, vm VM, until time.Time) (bool, error)
	// Begin says on that Lease that the desktop runs for us from here on.
	Begin(ctx context.Context, vm VM) error
	// Return takes the mark away, and the person can start the desktop again.
	Return(ctx context.Context, vm VM) error
	// Offer tells the person who has the VM that version waits for them, until by
	// if that is not zero. An empty version takes the offer back.
	Offer(ctx context.Context, vm VM, version string, by time.Time) error
	// Release deletes the Lease, if it is still the one that vm shows.
	Release(ctx context.Context, vm VM) error
}

// Fleets is what the controller needs from Flight Control.
type Fleets interface {
	Devices(ctx context.Context, selector string) ([]flightctl.Device, error)
	Requests(ctx context.Context) ([]flightctl.Request, error)
	Fleet(ctx context.Context, fleet string) (flightctl.Fleet, error)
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

// limits has the limit for each pool that has one. limit writes it on each VM, so
// after one that stopped in the middle the longest counts, and new VMs have it too.
func limits(vms []VM) map[string]time.Duration {
	out := map[string]time.Duration{}
	for _, vm := range vms {
		if vm.Limit > out[vm.Pool] {
			out[vm.Pool] = vm.Limit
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
	// Cluster is empty when the device does not say which cluster it is from.
	Cluster string `json:"cluster,omitempty"`
}

// maxGone keeps the report small enough for a ConfigMap. The next ones show when
// these are cleaned.
const maxGone = 1000

func sameUUID(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
