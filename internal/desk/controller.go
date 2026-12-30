package desk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

// Controller works on the desktops of one namespace.
type Controller struct {
	Cluster   Cluster
	Fleets    Fleets
	Namespace string
	ID        string        // of the cluster, for the devices; empty: not known
	Parallel  int           // desktops of a pool that join or update at once
	Timeout   time.Duration // for one join or one update
	Now       func() time.Time
	Log       *slog.Logger
	Publish   func(context.Context, Report) error // may be nil
	Ended     func(*Report, error)                // after each round; may be nil
	Drain     bool                                // finish what has begun, and begin nothing

	last     map[string]string    // the last state that was logged, by VM UID
	joinWait map[string]time.Time // when to try a failed join again, by VM UID and end of the credential
	began    map[string]time.Time // when an update was first seen, by VM UID and version
	forced   map[string]int       // updates of a pool that began in this round because of its limit
}

// staleError is how long a device may still show the error of an older version
// after it was given a new one.
const staleError = 3 * time.Minute

// A desktop that is borrowed from its person stays so for Timeout and spareTime at
// most. Then Corral stops it and the person can have it, also if we are gone.
const spareTime = 15 * time.Minute

// lookAgain is how long a desktop is marked before we start it. Corral reads the
// Lease a moment before it starts a desktop, so a person can be faster than the mark.
const lookAgain = 30 * time.Second

// view is one desktop with all that is known about it in this round.
type view struct {
	VM
	device    *flightctl.Device
	request   *flightctl.Request
	version   string        // what the fleet wants
	ends      time.Time     // of the pool's credential
	limit     time.Duration // of the pool: how long an update waits for a person
	window    window        // whether an update may begin now
	scheduled bool          // the fleet has an updateSchedule
	first     string        // a free desktop that has to run the version before a person's does
	problem   string
}

func (v view) label(key string) string {
	if v.device == nil {
		return ""
	}
	return v.device.Metadata.Labels[key]
}

// by is when the update stops to wait for the person. A person may have seen the
// time on the Lease, so that one stays, also for a newer version.
func (v view) by(now time.Time) time.Time {
	switch {
	case v.limit == 0:
		return time.Time{}
	case !v.Lease.By.IsZero():
		return v.Lease.By
	}
	return now.Add(v.limit).UTC().Truncate(time.Second)
}

// due means that the update has waited for the person long enough.
func (v view) due(now time.Time) bool {
	return v.limit > 0 && v.persons() && !v.Lease.By.IsZero() && !now.Before(v.Lease.By)
}
func (v view) on() bool     { return v.label(DeviceUpdates) == "on" }
func (v view) failed() bool { return v.version != "" && v.label(DeviceFailed) == v.version }

// missed means that the schedule of the fleet closed before the desktop could install
// what it was given.
func (v view) missed() bool { return v.device.Waits() && v.scheduled }

// busy is State.Busy. A desktop that failed stays reserved without us, and one
// with a problem waits for an admin.
func (v view) busy() bool {
	switch {
	case v.problem != "" || v.Fleet == "":
		return false
	case v.borrowed():
		return true
	case v.on():
		return true
	case v.taken():
		return false
	case v.failed():
		return !v.ours() || !v.Stopped
	case v.ours():
		return true
	}
	return v.device != nil && v.device.Pending() && v.device.TemplateVersion() != v.version
}

// Run works until ctx ends.
func (c *Controller) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		report, err := c.Round(ctx)
		if report != nil && c.Publish != nil {
			err = errors.Join(err, c.Publish(ctx, *report))
		}
		if err != nil && ctx.Err() == nil {
			c.Log.Error("round", "error", err)
		}
		if c.Ended != nil {
			c.Ended(report, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Round looks at every desktop and takes at most one step for each. All that it
// must remember is in the Lease and in the labels of the device, so it can stop
// at any point and go on after a restart. Without a report it saw nothing.
func (c *Controller) Round(ctx context.Context) (*Report, error) {
	vms, err := c.Cluster.VMs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the desktops: %w", err)
	}
	views, report, err := c.observe(ctx, vms)
	if err != nil {
		return nil, errors.Join(err, c.letGo(ctx, vms))
	}
	if c.last == nil {
		c.last, c.joinWait, c.began = map[string]string{}, map[string]time.Time{}, map[string]time.Time{}
	}
	c.forced = map[string]int{}
	busy, broken := map[string]int{}, map[string]string{}
	first := firstOnes(views)
	for _, v := range views {
		if v.failed() {
			broken[v.Pool] = v.Name
		} else if v.ours() {
			busy[v.Pool]++
		}
	}
	var errs []error
	if err := c.nameCluster(ctx, views); err != nil {
		errs = append(errs, err)
	}
	states := make([]State, 0, len(views))
	for _, v := range views {
		v.first = first[v.Pool]
		state, detail, err := c.step(ctx, v, busy, broken)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", v.Name, err))
		}
		s := State{VM: v.Name, Pool: v.Pool, State: state, Detail: detail, Busy: v.busy()}
		if v.device != nil {
			s.Image = v.device.Status.OS.Image
		}
		states = append(states, s)
		if line := state + detail; line != c.last[v.UID] {
			c.last[v.UID] = line
			c.Log.Info(state, "vm", v.Name, "pool", v.Pool, "detail", detail)
		}
	}
	report.Desktops = states
	return report, errors.Join(errs...)
}

// firstOnes has a free desktop for each pool where none runs the fleet's version
// yet. A version that fails must not fail on a person's own desktop first.
func firstOnes(views []view) map[string]string {
	first, good := map[string]string{}, map[string]bool{}
	for _, v := range views {
		switch {
		case v.device == nil || v.problem != "":
		case v.device.TemplateVersion() == v.version && v.device.Runs(v.version):
			good[v.Pool] = true
		case !v.persons() && v.Assigned == "":
			first[v.Pool] = v.Name
		}
	}
	for pool := range good {
		delete(first, pool)
	}
	return first
}

// letGo is for a Flight Control that does not answer. A person cannot start a
// desktop that we borrowed, so they get it back if its update has not begun.
func (c *Controller) letGo(ctx context.Context, vms []VM) error {
	var errs []error
	for _, vm := range vms {
		if ctx.Err() == nil && vm.borrowed() && !vm.Lease.Began {
			errs = append(errs, c.Cluster.Return(ctx, vm))
		}
	}
	return errors.Join(errs...)
}

func (c *Controller) observe(ctx context.Context, vms []VM) ([]view, *Report, error) {
	devices, err := c.Fleets.Devices(ctx, DeviceSpace+"="+c.Namespace)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the devices: %w", err)
	}
	gone, err := c.gone(ctx, vms, devices)
	if err != nil {
		return nil, nil, err
	}
	requests, err := c.Fleets.Requests(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the requests to join: %w", err)
	}
	byUID := map[string][]*flightctl.Device{}
	for i := range devices {
		uid := devices[i].Metadata.Labels[DeviceVMUID]
		byUID[uid] = append(byUID[uid], &devices[i])
	}
	boards := map[string]int{}
	for _, vm := range vms {
		boards[vm.BoardUUID]++
	}
	ends := map[string]time.Time{}
	for _, cred := range credentials(vms) {
		ends[cred.Pool] = cred.Ends
	}
	fleets := map[string]flightctl.Fleet{}
	views, limit, closed := make([]view, 0, len(vms)), limits(vms), closedHours(vms, c.Now())
	for _, vm := range vms {
		v := view{VM: vm, ends: ends[vm.Pool], limit: limit[vm.Pool]}
		if vm.Fleet == "" {
			views = append(views, v)
			continue
		}
		if _, ok := fleets[vm.Fleet]; !ok {
			fleet, err := c.Fleets.Fleet(ctx, vm.Fleet)
			if err != nil && !errors.Is(err, flightctl.ErrNotFound) {
				return nil, nil, fmt.Errorf("reading fleet %s: %w", vm.Fleet, err)
			}
			fleets[vm.Fleet] = fleet
		}
		v.version = fleets[vm.Fleet].Version
		v.window = window{hours: closed[vm.Pool], schedule: closedSchedule(vm.Fleet, fleets[vm.Fleet].Schedule, c.Now())}
		v.scheduled = fleets[vm.Fleet].Schedule != nil
		var pending []*flightctl.Request
		for i := range requests {
			if requests[i].Pending() && sameUUID(requests[i].BoardUUID(), vm.BoardUUID) {
				pending = append(pending, &requests[i])
			}
		}
		switch joined := byUID[vm.UID]; {
		case len(joined) > 1:
			v.problem = "Flight Control has two devices for this VM: delete the wrong one"
		case len(joined) == 1:
			v.device = joined[0]
			if len(pending) > 0 {
				// A new disk, or somebody who pretends to be this VM.
				c.Log.Warn("refused a second request to join for a VM that has joined", "vm", vm.Name, "request", pending[0].Metadata.Name)
			}
		case len(pending) > 1:
			v.problem = "two devices ask to join as this VM: none is let in"
		case len(pending) == 1 && boards[vm.BoardUUID] > 1:
			v.problem = "another VM has the same board UUID: it cannot be told apart"
		case len(pending) == 1:
			v.request = pending[0]
		}
		if v.version == "" && v.problem == "" {
			v.problem = "fleet " + vm.Fleet + " does not exist or has no version yet"
		}
		views = append(views, v)
	}
	return views, &Report{Draining: c.Drain, Gone: gone, Credentials: credentials(vms)}, nil
}

func (c *Controller) step(ctx context.Context, v view, busy map[string]int, broken map[string]string) (string, string, error) {
	switch {
	case v.Fleet == "":
		return "not joined", "it is new and has no credential: run corral bootc-vdi join for its pool again", nil
	case v.problem != "":
		return "problem", v.problem, nil
	case v.borrowed() && !v.Lease.Began:
		return c.begin(ctx, v)
	case v.ours() && !v.borrowed() && v.Assigned != "":
		// Corral assigned it by hand in the moment when we took it.
		if v.on() {
			break // too late: finish first
		}
		return "given back", "", c.Cluster.Release(ctx, v.VM)
	}
	if v.device == nil {
		return c.join(ctx, v, busy)
	}
	if v.on() {
		return c.finish(ctx, v)
	}
	return c.idle(ctx, v, busy, broken)
}

// take gets the Lease, or says why not.
func (c *Controller) take(ctx context.Context, v view, busy map[string]int, state string) (string, string, error) {
	if c.Drain {
		return state, "the controller is being removed", nil
	}
	if busy[v.Pool] >= max(c.Parallel, 1) {
		return state, "for its turn", nil
	}
	got, err := c.Cluster.Acquire(ctx, v.VM)
	if err != nil || !got {
		return state, "for the desktop to be free", err
	}
	busy[v.Pool]++
	return "reserved", "", nil
}

// borrow takes the desktop of a person whose session is over, without ending
// their claim, or says why not.
func (c *Controller) borrow(ctx context.Context, v view, busy map[string]int) (string, string, error) {
	const state = "update waits"
	switch {
	case !v.window.open():
		return state, v.window.why(), nil
	case v.first != "":
		return state, "for " + v.first + " to try the version", nil
	case busy[v.Pool] >= max(c.Parallel, 1):
		return state, "for its turn", nil
	}
	got, err := c.Cluster.Borrow(ctx, v.VM, c.Now().Add(c.Timeout+spareTime))
	if err != nil || !got {
		return state, "a person has this desktop", err
	}
	busy[v.Pool]++
	return "borrowed", "while its person is away", nil
}

// begin looks again after borrow. Whoever started the desktop in the meantime
// has it.
func (c *Controller) begin(ctx context.Context, v view) (string, string, error) {
	switch marked := v.Lease.Mark.Until.Add(-c.Timeout - spareTime); {
	case !v.Stopped || c.Drain && !v.on():
		return "update waits", "a person has this desktop", c.Cluster.Return(ctx, v.VM)
	case c.Now().Sub(marked) < lookAgain:
		return "borrowed", "while its person is away", nil
	}
	return "borrowed", "to update", c.Cluster.Begin(ctx, v.VM)
}

func (c *Controller) timedOut(v view) bool {
	if v.borrowed() {
		return !c.Now().Before(v.Lease.Mark.Until.Add(-spareTime))
	}
	return v.ours() && c.Now().Sub(v.Lease.Since) > c.Timeout
}

// join lets a new desktop into Flight Control. A free one is started for it.
func (c *Controller) join(ctx context.Context, v view, busy map[string]int) (string, string, error) {
	if c.Drain && v.ours() {
		return c.giveBack(ctx, v, "not joined")
	}
	if v.request != nil && v.Ready && (v.ours() || v.taken()) && !c.Drain {
		updates := "on" // take the fleet's version now, before a person gets it
		if !v.ours() || v.window.schedule != "" {
			updates = "off" // the agent would wait for the schedule, and the desktop with it
		}
		labels := map[string]string{DevicePool: v.Pool, DeviceSpace: c.Namespace, DeviceVM: v.Name, DeviceVMUID: v.UID, DeviceUpdates: updates}
		if c.ID != "" {
			labels[DeviceCluster] = c.ID
		}
		return "let in", v.request.Metadata.Name, c.Fleets.Approve(ctx, v.request.Metadata.Name, labels)
	}
	try, ended := v.UID+" "+v.ends.String(), !v.ends.IsZero() && !c.Now().Before(v.ends)
	switch {
	case ended && !v.ours():
		return "not joined", Credential{v.Pool, v.ends}.Warning(c.Now()), nil
	case v.taken():
		return "not joined", "it asks when the person's desktop starts next", nil
	case !v.ours():
		if c.Now().Before(c.joinWait[try]) {
			return "not joined", "it did not ask in time: is the agent in the image, and cloud-init on?", nil
		}
		return c.take(ctx, v, busy, "waits to join")
	case ended:
		return c.giveBack(ctx, v, "not joined")
	case c.timedOut(v):
		c.joinWait[try] = c.Now().Add(time.Hour)
		return c.giveBack(ctx, v, "not joined")
	case v.Stopped:
		return "starting", "to join", c.Cluster.Start(ctx, v.Name)
	}
	return "joining", "", nil
}

// finish waits for an update that has begun, and then takes the desktop out of
// the fleet, so that the next version waits for us again.
func (c *Controller) finish(ctx context.Context, v view) (string, string, error) {
	if !v.ours() && !v.taken() {
		// The person who said "update now" has left. Nobody may get it yet.
		if got, err := c.Cluster.Acquire(ctx, v.VM); err != nil || !got {
			return "updating", "", err
		}
		return "updating", "reserved", nil
	}
	if v.away() {
		// The person who said "update now" has left, and keeps the desktop.
		_, err := c.Cluster.Borrow(ctx, v.VM, c.Now().Add(c.Timeout+spareTime))
		return "updating", "borrowed", err
	}
	name, key := v.device.Metadata.Name, v.UID+" "+v.version
	if v.taken() && !v.said(v.version) && !v.due(c.Now()) && v.device.TemplateVersion() != v.version {
		// The fleet changed after the person said yes to an older version.
		return "update waits", "a person has this desktop", c.Fleets.SetLabels(ctx, name, map[string]string{DeviceUpdates: "off"})
	}
	if v.device.Runs(v.version) {
		delete(c.began, key)
		return "updated", "to version " + v.version, c.Fleets.SetLabels(ctx, name, map[string]string{DeviceUpdates: "off", DeviceFailed: ""})
	}
	if c.began[key].IsZero() {
		c.began[key] = c.Now()
	}
	why := v.device.UpdateError()
	if v.device.TemplateVersion() != v.version || c.Now().Sub(c.began[key]) < staleError {
		why = "" // it can be an older version's
	}
	if why == "" && c.timedOut(v) && v.window.schedule != "" && v.device.Waits() {
		// It was too slow for the schedule of the fleet. The version is not bad.
		delete(c.began, key)
		return "update waits", v.window.schedule, c.Fleets.SetLabels(ctx, name, map[string]string{DeviceUpdates: "off"})
	}
	if why == "" && c.timedOut(v) {
		why = "it did not finish in " + c.Timeout.String()
	}
	if why != "" {
		delete(c.began, key)
		return "failed", why, c.Fleets.SetLabels(ctx, name, map[string]string{DeviceUpdates: "off", DeviceFailed: v.version})
	}
	if v.Stopped && v.ours() {
		return "starting", "to update", c.Cluster.Start(ctx, v.Name)
	}
	return "updating", "to version " + v.version, nil
}

// idle is for a desktop that is not in the fleet now.
func (c *Controller) idle(ctx context.Context, v view, busy map[string]int, broken map[string]string) (string, string, error) {
	on := map[string]string{DeviceUpdates: "on", DeviceFailed: ""}
	switch {
	case v.failed():
		// Its agent tries the same version again at the next start, so a
		// person must not get it. It stays reserved until the fleet changes. But a
		// person's own desktop goes back to them, with their files. It restarts once
		// more after their next start, then. firstOnes makes this rare.
		if v.borrowed() {
			return c.giveBack(ctx, v, "failed")
		}
		if !v.ours() && !v.taken() {
			_, err := c.Cluster.Acquire(ctx, v.VM)
			return "failed", "reserved", err
		}
		if v.ours() && !v.Stopped {
			return "failed", "", c.Cluster.Stop(ctx, v.Name)
		}
		if v.persons() && v.Lease.Ready != "" {
			return "failed", "", c.Cluster.Offer(ctx, v.VM, "", time.Time{}) // nobody should want it
		}
		return "failed", "version " + v.version + ": change the fleet to go on", nil
	case v.device.TemplateVersion() == v.version && (v.ours() || !v.missed()):
		if v.Lease != nil && v.Lease.Ready != "" && v.device.Runs(v.version) {
			return "up to date", "", c.Cluster.Offer(ctx, v.VM, "", time.Time{})
		}
		if !v.ours() {
			return "up to date", "", nil
		}
		if v.device.Metadata.Owner != "" {
			return "updated", "leaving the fleet", nil
		}
		if !v.device.Runs(v.version) && v.window.schedule != "" {
			return c.hold(ctx, v)
		}
		if !v.device.Runs(v.version) {
			// The fleet changed just before the desktop left it.
			return "updating", "to version " + v.version, c.Fleets.SetLabels(ctx, v.device.Metadata.Name, on)
		}
		return c.giveBack(ctx, v, "up to date")
	case c.Drain && v.taken():
		// Nobody will be there to hear a yes.
		if v.Lease != nil && v.Lease.Ready != "" {
			return "update waits", "", c.Cluster.Offer(ctx, v.VM, "", time.Time{})
		}
		return "update waits", "the controller is being removed", nil
	case (c.Drain || !v.window.open()) && v.ours() && !v.device.Pending() && v.device.Metadata.Owner == "":
		return c.giveBack(ctx, v, "update waits") // its update has not begun
	case v.ours() && v.window.schedule != "":
		return c.hold(ctx, v)
	case v.away() && broken[v.Pool] == "":
		return c.borrow(ctx, v, busy)
	case v.said(v.version) && v.window.schedule != "":
		return "update waits", v.window.schedule, nil // the agent does not begin before
	case v.said(v.version):
		return "updating", "because the person said so", c.Fleets.SetLabels(ctx, v.device.Metadata.Name, on)
	case v.taken():
		return c.wait(ctx, v, broken[v.Pool])
	case !v.ours() && v.device.Pending():
		// It restarts at some point after its next start. The person who said yes
		// to that has left, so it does not wait for its turn.
		_, err := c.Cluster.Acquire(ctx, v.VM)
		return "reserved", "to finish an update", err
	case broken[v.Pool] != "" && !v.ours():
		return "update waits", broken[v.Pool] + " failed with this version", nil
	case !v.ours() && !v.window.open():
		return "update waits", v.window.why(), nil
	case !v.ours():
		return c.take(ctx, v, busy, "update waits")
	case v.label(DeviceFailed) != "" || c.timedOut(v):
		// Reserved since an older version failed. The time for this one starts
		// now.
		if err := c.Cluster.Renew(ctx, v.VM); err != nil {
			return "reserved", "", err
		}
		return "reserved", "for a new version", c.Fleets.SetLabels(ctx, v.device.Metadata.Name, map[string]string{DeviceFailed: ""})
	case v.Stopped:
		return "starting", "to update", c.Cluster.Start(ctx, v.Name)
	}
	return "updating", "to version " + v.version, c.Fleets.SetLabels(ctx, v.device.Metadata.Name, on)
}

// hold is for a desktop that is ours and was given a version which its agent may not
// install now. Nobody gets it before it has done so. A person's own desktop goes back
// to them all the same, and is borrowed again in the next session that ends.
func (c *Controller) hold(ctx context.Context, v view) (string, string, error) {
	if v.borrowed() {
		return c.giveBack(ctx, v, "update waits")
	}
	return "reserved", v.window.schedule, nil
}

// wait tells the person that an update waits for them, and since when it did so
// for too long. broken is a desktop of the pool that failed with the version.
func (c *Controller) wait(ctx context.Context, v view, broken string) (string, string, error) {
	const state, why = "update waits", "a person has this desktop"
	switch {
	case !v.persons():
		return state, why, nil // assigned without a Lease, so there is no place to say it
	case broken != "":
		if v.Lease.Ready != "" {
			return state, broken + " failed with this version", c.Cluster.Offer(ctx, v.VM, "", time.Time{})
		}
		return state, broken + " failed with this version", nil
	}
	by := v.by(c.Now())
	switch {
	case v.Lease.Ready != v.version || !v.Lease.By.Equal(by):
		return state, why, c.Cluster.Offer(ctx, v.VM, v.version, by)
	case by.IsZero():
		return state, why, nil
	case !v.due(c.Now()):
		return state, why + ", until " + by.Format("2006-01-02 15:04 MST") + " at the latest", nil
	case v.window.schedule != "":
		return state, v.window.schedule, nil
	case v.first != "":
		return state, "for " + v.first + " to try the version", nil
	case c.forced[v.Pool] >= max(c.Parallel, 1):
		return state, "for its turn", nil // they have the same time, and need not all begin at once
	}
	c.forced[v.Pool]++
	return "updating", "because it waited for its person until " + by.Format("2006-01-02 15:04 MST"),
		c.Fleets.SetLabels(ctx, v.device.Metadata.Name, map[string]string{DeviceUpdates: "on", DeviceFailed: ""})
}

// giveBack stops the desktop, as Corral does at the end of a claim, and then
// lets people have it.
func (c *Controller) giveBack(ctx context.Context, v view, state string) (string, string, error) {
	if !v.Stopped {
		return state, "stopping", c.Cluster.Stop(ctx, v.Name)
	}
	if v.borrowed() {
		return state, "", c.Cluster.Return(ctx, v.VM)
	}
	return state, "", c.Cluster.Release(ctx, v.VM)
}
