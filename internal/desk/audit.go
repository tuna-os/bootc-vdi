package desk

import (
	"context"
	"log/slog"
	"time"
)

// Audited is a Cluster that logs each change to a desktop. All changes go through it,
// so none can be forgotten. It leaves out Renew, which says only that we still work.
type Audited struct {
	Cluster
	Log *slog.Logger
}

func note(log *slog.Logger, action string, err error, about ...any) {
	about = append([]any{"action", action}, about...)
	if err != nil {
		log.Error("audit", append(about, "error", err)...)
		return
	}
	log.Info("audit", about...)
}

func (a Audited) about(action string, vm VM, err error, more ...any) error {
	note(a.Log, action, err, append([]any{"vm", vm.Name, "pool", vm.Pool}, more...)...)
	return err
}

// Start starts a VM.
func (a Audited) Start(ctx context.Context, vm string) error {
	err := a.Cluster.Start(ctx, vm)
	note(a.Log, "start", err, "vm", vm)
	return err
}

// Stop stops a VM.
func (a Audited) Stop(ctx context.Context, vm string) error {
	err := a.Cluster.Stop(ctx, vm)
	note(a.Log, "stop", err, "vm", vm)
	return err
}

// Acquire reserves a VM. One that somebody else has is not a change.
func (a Audited) Acquire(ctx context.Context, vm VM) (bool, error) {
	got, err := a.Cluster.Acquire(ctx, vm)
	if got || err != nil {
		err = a.about("reserve", vm, err)
	}
	return got, err
}

// Borrow takes a VM from its person for a time.
func (a Audited) Borrow(ctx context.Context, vm VM, until time.Time) (bool, error) {
	got, err := a.Cluster.Borrow(ctx, vm, until)
	if got || err != nil {
		err = a.about("borrow", vm, err, "until", until)
	}
	return got, err
}

// Begin runs a VM that is borrowed.
func (a Audited) Begin(ctx context.Context, vm VM) error {
	return a.about("begin", vm, a.Cluster.Begin(ctx, vm))
}

// Return gives a VM back to its person.
func (a Audited) Return(ctx context.Context, vm VM) error {
	return a.about("return", vm, a.Cluster.Return(ctx, vm))
}

// Offer tells the person that a version waits.
func (a Audited) Offer(ctx context.Context, vm VM, version string, by time.Time) error {
	more := []any{"version", version}
	if !by.IsZero() {
		more = append(more, "by", by)
	}
	return a.about("offer", vm, a.Cluster.Offer(ctx, vm, version, by), more...)
}

// Release frees a VM.
func (a Audited) Release(ctx context.Context, vm VM) error {
	return a.about("release", vm, a.Cluster.Release(ctx, vm))
}

// AuditedFleets is Audited for Flight Control.
type AuditedFleets struct {
	Fleets
	Log *slog.Logger
}

// Approve lets a device in.
func (a AuditedFleets) Approve(ctx context.Context, request string, labels map[string]string) error {
	err := a.Fleets.Approve(ctx, request, labels)
	note(a.Log, "approve", err, "request", request, "vm", labels[DeviceVM], "pool", labels[DevicePool])
	return err
}

// SetLabels changes a device, for example so that it takes the version of its fleet.
func (a AuditedFleets) SetLabels(ctx context.Context, device string, labels map[string]string) error {
	err := a.Fleets.SetLabels(ctx, device, labels)
	note(a.Log, "label", err, "device", device, "labels", labels)
	return err
}
