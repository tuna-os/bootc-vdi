package desk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

// world is a small Corral, KubeVirt and Flight Control. A device in the fleet
// that runs takes the fleet's version, and restarts for it.
type world struct {
	t       *testing.T
	now     time.Time
	vms     []*VM
	devices []*flightctl.Device
	asks    []flightctl.Request
	version string
	bad     map[string]bool // versions that fail
	silent  bool            // agents do not ask to join
	leases  int
	stopErr error
	away    error // Flight Control does not answer
	listErr error
	yes     map[string]string // the last version that a person said yes to, by Lease
	hit     []string          // people whose desktop restarted without their word
	using   map[string]bool   // VMs that a person started
	past    map[string]bool   // people whose last day has come, by Lease
	retry   map[string]string // the version that failed on a person's desktop while they were away
	// schedule is the updateSchedule of the fleet. late has the updates that began when
	// begin does not let them.
	schedule *flightctl.Schedule
	begin    func(time.Time) bool
	late     []string
}

// open is Corral's Start for the person who has the desktop. It reads the Lease,
// and starts the desktop when the caller says so.
func (w *world) open(name string) (start func(), ok bool) {
	v := w.vm(name)
	if !v.persons() || v.Lease.Mark.By != "" || !v.Stopped {
		return nil, false
	}
	return func() {
		if v.Stopped {
			_ = w.Start(w.t.Context(), name)
			w.using[name] = true
		}
		if v.Lease != nil {
			v.Lease.Over = false
		}
	}, true
}

// shut is what Corral does when a session is over: the desktop stops, and the
// person keeps it.
func (w *world) shut(name string) {
	v := w.vm(name)
	_ = w.Stop(w.t.Context(), name)
	w.using[name], v.Lease.Over = false, true
}
func (w *world) Borrow(_ context.Context, vm VM, until time.Time) (bool, error) {
	l := w.vm(vm.Name).Lease
	if l == nil || l.Version != vm.Lease.Version || l.Mark.By != "" {
		return false, nil
	}
	l.Mark = ParseMark(UpdateMark(until))
	return true, nil
}
func (w *world) Begin(_ context.Context, vm VM) error {
	w.vm(vm.Name).Lease.Began = true
	return nil
}
func (w *world) Return(_ context.Context, vm VM) error {
	l := w.vm(vm.Name).Lease
	l.Began, l.Mark = false, Mark{}
	return nil
}

func newWorld(t *testing.T, n int) (*world, *Controller) {
	w := &world{t: t, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), version: "v1", bad: map[string]bool{}, yes: map[string]string{}, using: map[string]bool{}, retry: map[string]string{}, past: map[string]bool{}}
	for i := range n {
		w.vms = append(w.vms, &VM{Name: fmt.Sprintf("office-%d", i+1), UID: fmt.Sprintf("uid-%d", i+1), Pool: "office", Fleet: "office", Stopped: true})
	}
	return w, w.controller()
}

func (w *world) controller() *Controller {
	return &Controller{
		Cluster: w, Fleets: w, Namespace: "desks", Parallel: 1, Timeout: 30 * time.Minute,
		Now: func() time.Time { return w.now }, Log: slog.New(slog.DiscardHandler),
	}
}

func (w *world) vm(name string) *VM {
	for _, v := range w.vms {
		if v.Name == name {
			return v
		}
	}
	w.t.Fatalf("no VM %s", name)
	return nil
}

func (w *world) device(vm *VM) *flightctl.Device {
	for _, d := range w.devices {
		if d.Metadata.Labels[DeviceVMUID] == vm.UID {
			return d
		}
	}
	return nil
}

func (w *world) VMs(context.Context) ([]VM, error) {
	var out []VM
	for _, v := range w.vms {
		c := *v
		if v.Lease != nil {
			l := *v.Lease
			c.Lease = &l
		}
		out = append(out, c)
	}
	return out, nil
}
func (w *world) UIDs(context.Context) (map[string]bool, error) {
	out := map[string]bool{"golden": true}
	for _, v := range w.vms {
		out[v.UID] = true
	}
	return out, w.listErr
}
func (w *world) Start(_ context.Context, name string) error {
	v := w.vm(name)
	v.Stopped, v.Ready, v.BoardUUID = false, true, "BOARD-"+v.UID
	return nil
}
func (w *world) Stop(_ context.Context, name string) error {
	if w.stopErr != nil {
		return w.stopErr
	}
	v := w.vm(name)
	v.Stopped, v.Ready, v.BoardUUID = true, false, ""
	return nil
}
func (w *world) Acquire(_ context.Context, vm VM) (bool, error) { return w.lease(vm.Name, Holder), nil }
func (w *world) lease(name, holder string) bool {
	v := w.vm(name)
	if v.Lease != nil {
		return false
	}
	w.leases++
	v.Lease = &Lease{Holder: holder, Since: w.now, Version: fmt.Sprint(w.leases)}
	return true
}
func (w *world) Renew(_ context.Context, vm VM) error {
	w.vm(vm.Name).Lease.Since = w.now
	return nil
}
func (w *world) Offer(_ context.Context, vm VM, version string, by time.Time) error {
	l := w.vm(vm.Name).Lease
	if l.Version != vm.Lease.Version || l.Holder == Holder {
		return errors.New("an offer to nobody")
	}
	if !by.IsZero() && !l.By.IsZero() && !by.Equal(l.By) {
		return errors.New("another date than the person has seen")
	}
	l.By = by
	if l.Ready = version; version == "" {
		l.Now = ""
	}
	return nil
}
func (w *world) Release(_ context.Context, vm VM) error {
	v := w.vm(vm.Name)
	if v.Lease == nil || v.Lease.Version != vm.Lease.Version {
		return errors.New("another Lease")
	}
	v.Lease = nil
	return nil
}
func (w *world) Devices(_ context.Context, selector string) ([]flightctl.Device, error) {
	if selector != DeviceSpace+"=desks" {
		w.t.Errorf("selector %q", selector)
	}
	var out []flightctl.Device
	for _, d := range w.devices {
		out = append(out, *d)
	}
	return out, w.away
}
func (w *world) Requests(context.Context) ([]flightctl.Request, error) {
	return slices.Clone(w.asks), nil
}
func (w *world) Fleet(context.Context, string) (flightctl.Fleet, error) {
	return flightctl.Fleet{Version: w.version, Schedule: w.schedule}, nil
}
func (w *world) Approve(_ context.Context, name string, labels map[string]string) error {
	d := &flightctl.Device{}
	d.Metadata.Name, d.Metadata.Labels, d.Metadata.Annotations = name, labels, map[string]string{}
	w.devices = append(w.devices, d)
	keep := w.asks[:0]
	for _, r := range w.asks {
		if r.Metadata.Name != name {
			keep = append(keep, r)
		}
	}
	w.asks = keep
	return nil
}
func (w *world) SetLabels(_ context.Context, name string, labels map[string]string) error {
	for _, d := range w.devices {
		if d.Metadata.Name == name {
			if w.begin != nil && labels[DeviceUpdates] == "on" && !w.begin(w.now) {
				w.late = append(w.late, name+" "+w.now.String())
			}
			for k, v := range labels {
				d.Metadata.Labels[k] = v
			}
		}
	}
	return nil
}

func (w *world) ask(name, uuid string) {
	r := flightctl.Request{}
	r.Metadata.Name = name
	r.Spec.DeviceStatus.SystemInfo = map[string]any{"productUuid": strings.ToLower(uuid)}
	w.asks = append(w.asks, r)
}

// live is what the agents and Flight Control do between two rounds.
func (w *world) live() {
	w.now = w.now.Add(time.Minute)
	for _, v := range w.vms {
		if v.Lease != nil && v.Lease.Now != "" {
			w.yes[v.Lease.Version] = v.Lease.Now
		}
		if v.Lease != nil && !v.Lease.By.IsZero() && !w.now.Before(v.Lease.By) {
			w.past[v.Lease.Version] = true
		}
		d := w.device(v)
		if d == nil {
			if v.Ready && !w.silent && !w.asked(v) {
				w.ask("dev-"+v.UID, v.BoardUUID)
			}
			continue
		}
		a := d.Metadata.Annotations
		d.Metadata.Owner = ""
		if d.Metadata.Labels[DeviceUpdates] == "on" {
			d.Metadata.Owner = "Fleet/office"
			if a["fleet-controller/templateVersion"] != w.version {
				a["fleet-controller/templateVersion"], a["fleet-controller/renderedTemplateVersion"] = w.version, w.version
				a["device-controller/renderedVersion"] = w.version
				d.Status.Updated.Status = "OutOfDate"
				continue
			}
		}
		// A device installs what it was given, also after it left the fleet.
		given := a["fleet-controller/templateVersion"]
		if !v.Ready || given == "" || d.Status.Config.RenderedVersion == given {
			continue
		}
		if closedSchedule("office", w.schedule, w.now) != "" {
			if v.borrowed() {
				w.retry[v.Name] = given // it goes back like this, and does it later
			}
			continue // the agent waits
		}
		if (v.taken() || w.using[v.Name]) && w.yes[v.Lease.Version] != given && !w.past[v.Lease.Version] && w.retry[v.Name] != given {
			w.hit = append(w.hit, fmt.Sprintf("%s of %s: given %s, fleet %s, lease %+v, failed %q, on %s", v.Name, v.Lease.Holder, given, w.version, *v.Lease, d.Metadata.Labels[DeviceFailed], d.Metadata.Labels[DeviceUpdates]))
		}
		d.Status.Conditions = nil
		if w.bad[given] {
			if v.borrowed() {
				w.retry[v.Name] = given
			}
			d.Status.Conditions = append(d.Status.Conditions, cond("no such image"))
			continue
		}
		d.Status.Config.RenderedVersion, d.Status.Updated.Status, d.Status.OS.Image = given, "UpToDate", "desk:"+given
	}
}

func cond(message string) (c struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}) {
	c.Type, c.Status, c.Reason, c.Message = "Updating", "False", "Error", message
	return c
}

func (w *world) asked(v *VM) bool {
	for _, r := range w.asks {
		if sameUUID(r.BoardUUID(), v.BoardUUID) {
			return true
		}
	}
	return false
}

func (w *world) rounds(c *Controller, n int) []State {
	w.t.Helper()
	var states []State
	for range n {
		report, err := c.Round(context.Background())
		if err != nil {
			w.t.Fatal(err)
		}
		states = report.Desktops
		w.live()
	}
	if len(w.hit) > 0 {
		w.t.Fatalf("restarted under a person: %v", w.hit)
	}
	return states
}

func (w *world) image(name string) string {
	if d := w.device(w.vm(name)); d != nil {
		return d.Status.OS.Image
	}
	return ""
}

func TestFreeDesktopsJoinAndUpdate(t *testing.T) {
	w, c := newWorld(t, 3)
	for range 60 {
		w.rounds(c, 1)
		held := 0
		for _, v := range w.vms {
			if v.ours() {
				held++
			}
		}
		if held > 1 {
			t.Fatalf("%d desktops at once, the limit is 1", held)
		}
	}
	for _, v := range w.vms {
		if w.image(v.Name) != "desk:v1" || v.Lease != nil || !v.Stopped {
			t.Fatalf("%s did not join and stop: %+v", v.Name, v)
		}
		if d := w.device(v); d.Metadata.Labels[DeviceVM] != v.Name || d.Metadata.Labels[DeviceUpdates] != "off" {
			t.Fatalf("labels %v", d.Metadata.Labels)
		}
	}
	w.version = "v2"
	for _, s := range w.rounds(c, 60) {
		if s.State != "up to date" || s.Image != "desk:v2" {
			t.Fatalf("%+v", s)
		}
	}
}

func TestUsedDesktopWaits(t *testing.T) {
	w, c := newWorld(t, 2)
	w.rounds(c, 40)
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.version = "v2"
	w.rounds(c, 40)
	if w.image("office-1") != "desk:v1" || w.image("office-2") != "desk:v2" {
		t.Fatalf("images %s %s", w.image("office-1"), w.image("office-2"))
	}
	// Ana leaves: Corral stops the desktop and ends the claim.
	_ = w.Stop(t.Context(), "office-1")
	w.vm("office-1").Lease = nil
	w.rounds(c, 40)
	if w.image("office-1") != "desk:v2" {
		t.Fatal("it did not update after Ana left")
	}
}

func TestPersonCanSayNow(t *testing.T) {
	w, c := newWorld(t, 1)
	w.rounds(c, 40)
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.version = "v2"
	w.vm("office-1").Lease.Now = "v1" // the word for an older version does not count
	w.rounds(c, 10)
	if w.image("office-1") != "desk:v1" {
		t.Fatal("it updated for an old word")
	}
	w.vm("office-1").Lease.Now = "v2"
	w.rounds(c, 10)
	if w.image("office-1") != "desk:v2" || w.vm("office-1").Lease.Holder != "ana" {
		t.Fatal("it did not update, or Ana lost the desktop")
	}
}

func TestPersonLeavesDuringUpdateNow(t *testing.T) {
	w, c := newWorld(t, 1)
	w.rounds(c, 40)
	w.lease("office-1", "ana")
	w.version = "v2"
	w.vm("office-1").Lease.Now = "v2"
	w.rounds(c, 1)
	w.vm("office-1").Lease = nil
	w.rounds(c, 1)
	if w.lease("office-1", "ben") {
		t.Fatal("Ben got a desktop that is about to restart")
	}
	w.rounds(c, 20)
	if w.image("office-1") != "desk:v2" || w.vm("office-1").Lease != nil {
		t.Fatal("it did not finish")
	}
}

func TestBadVersionStopsAtOneDesktop(t *testing.T) {
	w, c := newWorld(t, 3)
	w.rounds(c, 60)
	w.version, w.bad["v2"] = "v2", true
	w.rounds(c, 60)
	tried := 0
	for _, v := range w.vms {
		if w.device(v).TemplateVersion() == "v2" {
			tried++
			if !v.ours() || !v.Stopped {
				t.Fatalf("a person can get the broken %s", v.Name)
			}
		} else if v.Lease != nil {
			t.Fatalf("%s is good and must stay free", v.Name)
		}
	}
	if tried != 1 {
		t.Fatalf("%d desktops tried a bad version", tried)
	}
	w.version = "v3"
	for _, s := range w.rounds(c, 90) {
		if s.Image != "desk:v3" || s.State != "up to date" {
			t.Fatalf("the next version did not repair it: %+v", s)
		}
	}
}

func TestDesktopThatNeverFinishes(t *testing.T) {
	w, c := newWorld(t, 1)
	w.rounds(c, 40)
	w.version = "v2"
	w.rounds(c, 3)
	// The agent stops talking.
	w.vm("office-1").Ready = false
	for range 40 {
		if _, err := c.Round(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.now = w.now.Add(time.Minute)
		w.vm("office-1").Ready = false
	}
	if got := w.device(w.vm("office-1")).Metadata.Labels[DeviceFailed]; got != "v2" {
		t.Fatalf("failed version %q", got)
	}
}

func TestImageWithoutAgentGivesDesktopBack(t *testing.T) {
	w, c := newWorld(t, 2)
	w.silent = true
	w.rounds(c, 80)
	for _, v := range w.vms {
		if v.Lease != nil || !v.Stopped {
			t.Fatalf("%s is still reserved", v.Name)
		}
	}
}

func TestOnlyTheRightMachineIsLetIn(t *testing.T) {
	ctx := context.Background()
	prepare := func(t *testing.T) (*world, *Controller) {
		w, c := newWorld(t, 2)
		w.silent = true
		w.lease("office-1", Holder)
		_ = w.Start(ctx, "office-1")
		return w, c
	}
	t.Run("another machine", func(t *testing.T) {
		w, c := prepare(t)
		w.ask("stranger", "11111111-2222-3333-4444-555555555555")
		w.ask("no uuid", "")
		w.rounds(c, 5)
		if len(w.devices) != 0 {
			t.Fatal("let a stranger in")
		}
	})
	t.Run("two that say they are the same VM", func(t *testing.T) {
		w, c := prepare(t)
		w.ask("a", "BOARD-uid-1")
		w.ask("b", "BOARD-uid-1")
		if s := w.rounds(c, 5); len(w.devices) != 0 || s[0].State != "problem" {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("two VMs with one board", func(t *testing.T) {
		w, c := prepare(t)
		_ = w.Start(ctx, "office-2")
		w.vm("office-2").BoardUUID = "BOARD-uid-1"
		w.ask("a", "BOARD-uid-1")
		if s := w.rounds(c, 5); len(w.devices) != 0 || s[0].State != "problem" {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("a VM that has joined", func(t *testing.T) {
		w, c := prepare(t)
		w.ask("a", "BOARD-uid-1")
		w.rounds(c, 1)
		w.ask("b", "BOARD-uid-1")
		w.rounds(c, 1)
		if len(w.devices) != 1 || w.devices[0].Metadata.Name != "a" {
			t.Fatal("let a second device in for one VM")
		}
	})
}

func TestStopErrorKeepsDesktopReserved(t *testing.T) {
	w, c := newWorld(t, 1)
	w.stopErr = errors.New("no")
	for range 20 {
		_, _ = c.Round(t.Context())
		w.live()
	}
	if !w.vm("office-1").ours() {
		t.Fatal("given away although it still runs")
	}
}

func TestPersonSeesTheUpdateThatWaits(t *testing.T) {
	w, c := newWorld(t, 1)
	w.rounds(c, 40)
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.rounds(c, 1)
	l := w.vm("office-1").Lease
	if l.Ready != "" {
		t.Fatalf("offered %q, but Ana has it", l.Ready)
	}
	w.version = "v2"
	w.rounds(c, 1)
	if l.Ready != "v2" {
		t.Fatalf("offered %q", l.Ready)
	}
	l.Now = l.Ready
	w.rounds(c, 10)
	if l.Ready != "" || l.Now != "" {
		t.Fatalf("still offers %q after the update", l.Ready)
	}
}

// People come and go, versions change and the controller restarts, all at
// random. Nobody's desktop may restart, and at the end all are up to date.
func TestRandomDays(t *testing.T) {
	randomDays(t, func(seed uint64, w *world, c *Controller) {
		w.version = "last"
		w.leave()
		for _, s := range w.rounds(c, 200) {
			if s.State != "up to date" || s.Image != "desk:last" {
				t.Fatalf("seed %d: %+v", seed, s)
			}
		}
	})
}

// The same when people keep their desktops: it is enough that they are away.
func TestRandomDaysThenAllAreAway(t *testing.T) {
	randomDays(t, func(seed uint64, w *world, c *Controller) {
		w.version = "last"
		held := map[string]*Lease{}
		for _, v := range w.vms {
			if v.persons() && v.Lease.Mark.By == "" {
				w.shut(v.Name)
				held[v.Name] = v.Lease
			}
		}
		for _, s := range w.rounds(c, 300) {
			joined := w.device(w.vm(s.VM)) != nil // one that never joined asks when its person starts it
			if joined && (s.State != "up to date" || s.Image != "desk:last") {
				t.Fatalf("seed %d: %+v", seed, s)
			}
		}
		for name, l := range held {
			if v := w.vm(name); v.Lease != l || l.Holder != "person" || l.Mark.By != "" || !v.Stopped {
				t.Fatalf("seed %d: %s: %+v %+v", seed, name, v, l)
			}
		}
	})
}

// leave ends the claims of all persons.
func (w *world) leave() {
	for _, v := range w.vms {
		if v.taken() {
			_ = w.Stop(w.t.Context(), v.Name)
			v.Lease, w.using[v.Name] = nil, false
		}
	}
}

// A controller that is being removed finishes what it has begun. After it is
// gone, no desktop restarts, and only those with a bad version stay reserved.
func TestDrain(t *testing.T) {
	randomDays(t, func(seed uint64, w *world, c *Controller) {
		c.Drain = true
		busy := func(states []State) bool {
			return slices.ContainsFunc(states, func(s State) bool { return s.Busy })
		}
		left := 200
		for ; busy(w.rounds(c, 1)); left-- {
			if left == 0 {
				t.Fatalf("seed %d: it never ends", seed)
			}
		}
		for _, v := range w.vms {
			d := w.device(v)
			if d == nil {
				if v.ours() {
					t.Fatalf("seed %d: %s did not join and is reserved", seed, v.Name)
				}
				continue
			}
			bad := d.Metadata.Labels[DeviceFailed] == w.version
			if d.Metadata.Labels[DeviceUpdates] == "on" || !v.taken() && (v.ours() != bad || bad && !v.Stopped) {
				t.Fatalf("seed %d: %s: labels %v lease %+v stopped %v", seed, v.Name, d.Metadata.Labels, v.Lease, v.Stopped)
			}
		}
		// People work on, and the fleet changes, without a controller.
		w.version = "later"
		for _, v := range w.vms {
			if w.lease(v.Name, "person") {
				_ = w.Start(t.Context(), v.Name)
			}
		}
		for range 5 {
			w.live()
		}
		if len(w.hit) > 0 {
			t.Fatalf("seed %d: %v", seed, w.hit)
		}
	})
}

func TestLastDay(t *testing.T) {
	start := func(t *testing.T, n int) (*world, *Controller, *Lease) {
		w, c := newWorld(t, n)
		w.vms[n-1].Limit = 24 * time.Hour // it counts for the pool
		w.rounds(c, 60)
		w.lease("office-1", "ana")
		_ = w.Start(t.Context(), "office-1")
		w.version = "v2"
		w.rounds(c, 1)
		return w, c, w.vm("office-1").Lease
	}
	t.Run("restarts then, and not before", func(t *testing.T) {
		w, c, l := start(t, 2)
		by := l.By
		if left := by.Sub(w.now); left < 23*time.Hour || left > 24*time.Hour {
			t.Fatalf("Ana sees %s", by)
		}
		w.rounds(c, 60)
		w.version = "v3" // the date stays
		w.now = by.Add(-10 * time.Minute)
		w.rounds(c, 9)
		if w.image("office-1") != "desk:v1" || !l.By.Equal(by) || l.Ready != "v3" {
			t.Fatalf("runs %s, %+v", w.image("office-1"), l)
		}
		w.rounds(c, 10)
		if w.image("office-1") != "desk:v3" || l.Holder != "ana" || !l.By.IsZero() || l.Ready != "" {
			t.Fatalf("runs %s, %+v", w.image("office-1"), l)
		}
		w.version = "v4" // from the start again
		w.rounds(c, 5)
		if w.image("office-1") != "desk:v3" || l.By.Sub(w.now) < 23*time.Hour {
			t.Fatalf("runs %s, %+v", w.image("office-1"), l)
		}
	})
	t.Run("a version that failed forces nobody", func(t *testing.T) {
		w, c, l := start(t, 2)
		w.version, w.bad["v3"] = "v3", true
		w.rounds(c, 60)
		if l.Ready != "" || !l.By.IsZero() {
			t.Fatalf("still offers %+v", l)
		}
		w.now = w.now.Add(48 * time.Hour)
		w.rounds(c, 20)
		if w.image("office-1") != "desk:v1" {
			t.Fatal("it updated")
		}
	})
	t.Run("a failure under the person is not tried again at once", func(t *testing.T) {
		w, c, l := start(t, 1)
		w.bad["v2"] = true
		w.now = l.By
		w.rounds(c, 20)
		if l.Ready != "" || !l.By.IsZero() || w.device(w.vm("office-1")).Metadata.Labels[DeviceFailed] != "v2" {
			t.Fatalf("%+v", l)
		}
		w.version = "v3"
		w.rounds(c, 20)
		if w.image("office-1") != "desk:v1" || l.Ready != "v3" || l.By.Sub(w.now) < 23*time.Hour {
			t.Fatalf("runs %s, %+v", w.image("office-1"), l)
		}
	})
	t.Run("without a limit any more", func(t *testing.T) {
		w, c, l := start(t, 1)
		w.now = l.By.Add(-5 * time.Minute)
		w.vms[0].Limit = 0
		w.rounds(c, 30)
		if w.image("office-1") != "desk:v1" || !l.By.IsZero() || l.Ready != "v2" {
			t.Fatalf("runs %s, %+v", w.image("office-1"), l)
		}
	})
	t.Run("not all at once", func(t *testing.T) {
		w, c := newWorld(t, 4)
		w.vms[0].Limit = 24 * time.Hour
		w.rounds(c, 100)
		for _, v := range w.vms {
			w.lease(v.Name, "ana")
			_ = w.Start(t.Context(), v.Name)
		}
		w.version = "v2"
		w.rounds(c, 1)
		w.now = w.now.Add(24 * time.Hour)
		on := func() (n int) {
			for _, d := range w.devices {
				if d.Metadata.Labels[DeviceUpdates] == "on" {
					n++
				}
			}
			return n
		}
		if _, err := c.Round(t.Context()); err != nil || on() != 1 {
			t.Fatalf("%d began at once, %v", on(), err)
		}
		w.rounds(c, 20)
		for _, v := range w.vms {
			if w.image(v.Name) != "desk:v2" {
				t.Errorf("%s runs %s", v.Name, w.image(v.Name))
			}
		}
	})
}

func TestDrainTakesTheOfferBack(t *testing.T) {
	w, c := newWorld(t, 2)
	w.rounds(c, 60)
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.version = "v2"
	w.rounds(c, 1)
	l := w.vm("office-1").Lease
	if l.Ready != "v2" {
		t.Fatalf("offered %q", l.Ready)
	}
	l.Now = "v2" // Ana says yes in the last moment
	c.Drain = true
	w.rounds(c, 40)
	if l.Ready != "" || w.image("office-1") != "desk:v1" {
		t.Fatalf("offers %q, runs %s", l.Ready, w.image("office-1"))
	}
}

func randomDays(t *testing.T, end func(seed uint64, w *world, c *Controller)) {
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 1))
		w, c := newWorld(t, 4)
		c.Parallel = 2
		if seed%2 == 1 { // the other half of the pools has no limit
			w.vms[0].Limit = 40 * time.Minute
		}
		switch seed % 5 {
		case 0:
			w.vms[1].Hours = "daily 00:30-01:30 UTC"
		case 1:
			w.schedule = &flightctl.Schedule{At: "*/50 * * * *", Grace: "20m"}
		}
		next := 1
		for range 200 {
			v := w.vms[r.IntN(len(w.vms))]
			var late func()
			switch r.IntN(14) {
			case 0, 1:
				if w.lease(v.Name, "person") {
					_ = w.Start(t.Context(), v.Name)
					w.using[v.Name] = true
				}
			case 2, 3:
				if v.taken() {
					_ = w.Stop(t.Context(), v.Name)
					v.Lease, w.using[v.Name] = nil, false
				}
			case 12:
				if v.taken() && !v.Stopped {
					w.shut(v.Name)
				}
			case 13:
				if start, ok := w.open(v.Name); ok {
					if late = start; r.IntN(2) == 0 {
						start()
						late = nil
					}
				}
			case 4:
				if r.IntN(4) == 0 {
					next++
					w.version = fmt.Sprintf("v%d", next)
					w.bad[w.version] = r.IntN(3) == 0
				}
			case 5:
				c = w.controller()
				c.Parallel = 2
			case 6:
				if v.taken() {
					v.Lease.Now = v.Lease.Ready
				}
			}
			if late != nil { // the controller looks between Corral's look and its start
				if _, err := c.Round(t.Context()); err != nil {
					t.Fatal(err)
				}
				w.now = w.now.Add(20 * time.Second)
				late()
			}
			w.rounds(c, 1)
		}
		w.vms[1].Hours, w.schedule = "", nil // the hours have come
		end(seed, w, c)
	}
}

func TestFreeDesktopWithBadVersionIsReserved(t *testing.T) {
	w, c := newWorld(t, 1)
	w.rounds(c, 40)
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.version, w.bad["v2"] = "v2", true
	w.vm("office-1").Lease.Now = "v2"
	w.rounds(c, 10)
	_ = w.Stop(t.Context(), "office-1")
	w.vm("office-1").Lease = nil
	w.rounds(c, 1)
	if w.lease("office-1", "ben") {
		t.Fatal("Ben got the broken desktop")
	}
}

func TestDesktopIsNotGivenBackTooEarly(t *testing.T) {
	ready := func(t *testing.T) (*world, *Controller, *flightctl.Device) {
		w, c := newWorld(t, 1)
		w.rounds(c, 40)
		w.lease("office-1", Holder)
		_ = w.Start(t.Context(), "office-1")
		return w, c, w.devices[0]
	}
	t.Run("still in the fleet", func(t *testing.T) {
		w, c, d := ready(t)
		d.Metadata.Owner = "Fleet/office"
		if _, err := c.Round(t.Context()); err != nil || w.vm("office-1").Stopped {
			t.Fatal("the fleet can still send it a version")
		}
	})
	t.Run("given a version it does not run", func(t *testing.T) {
		w, c, d := ready(t)
		w.version = "v2"
		d.Metadata.Annotations["fleet-controller/templateVersion"] = "v2"
		if _, err := c.Round(t.Context()); err != nil || w.vm("office-1").Stopped || d.Metadata.Labels[DeviceUpdates] != "on" {
			t.Fatal("it restarts for v2 under the next person")
		}
	})
}

func TestCredentialThatEnded(t *testing.T) {
	w, c := newWorld(t, 2)
	w.silent = true // the agents cannot ask with it
	day := 24 * time.Hour
	for _, v := range w.vms {
		v.CredentialEnds = w.now.Add(10 * time.Minute)
	}
	w.lease("office-2", "ana")
	// It ends while office-1 tries.
	states := w.rounds(c, 20)
	for i, s := range states {
		if s.State != "not joined" || !strings.Contains(s.Detail, "ended on 2026-01-01") {
			t.Errorf("%+v", s)
		}
		if v := w.vms[i]; v.ours() || !v.Stopped {
			t.Errorf("%s is started for nothing: %+v", v.Name, v)
		}
	}
	// A new one works at once.
	w.silent = false
	for _, v := range w.vms {
		v.CredentialEnds = w.now.Add(365 * day)
	}
	w.rounds(c, 20)
	if w.image("office-1") != "desk:v1" {
		t.Error("it does not join with the new credential")
	}
}

func TestCredentialWarning(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for left, want := range map[time.Duration]string{
		30 * day: "", 30*day - time.Second: "ends on 2026-01-30, in 29 days", time.Hour: "in 0 days", 0: "ended on 2026-01-01", -day: "ended on 2025-12-31",
	} {
		got := Credential{"office", now.Add(left)}.Warning(now)
		if (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", left, got)
		}
	}
	got := credentials([]VM{{Pool: "a", CredentialEnds: now}, {Pool: "a", CredentialEnds: now.Add(day)}, {Pool: "a"}, {Pool: "b"}})
	if !slices.Equal(got, []Credential{{"a", now.Add(day)}}) {
		t.Errorf("%+v", got)
	}
}

// joined is a pool where Ana had office-1, and Corral ended her session.
func joined(t *testing.T, n int) (*world, *Controller, *Lease) {
	t.Helper()
	w, c := newWorld(t, n)
	w.rounds(c, 30*n)
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.using["office-1"], w.vm("office-1").Assigned = true, "ana" // Corral writes both
	return w, c, w.vm("office-1").Lease
}

// A persistent desktop stays with its person after their session. It updates
// while it is off, and stays theirs.
func TestDesktopUpdatesWhileItsPersonIsAway(t *testing.T) {
	w, c, lease := joined(t, 1)
	w.version = "v2"
	w.rounds(c, 20)
	if w.image("office-1") != "desk:v1" {
		t.Fatal("it updated while Ana works")
	}
	w.shut("office-1")
	refused := false
	for range 20 {
		w.rounds(c, 1)
		if _, ok := w.open("office-1"); !ok {
			refused = true
		}
	}
	v := w.vm("office-1")
	if w.image("office-1") != "desk:v2" || !refused {
		t.Fatalf("runs %s, a start was refused: %v", w.image("office-1"), refused)
	}
	if v.Lease != lease || v.Lease.Holder != "ana" || v.Lease.Mark.By != "" || v.Lease.Began || v.Lease.Ready != "" || !v.Stopped {
		t.Fatalf("Ana does not have it back as it was: %+v %+v", v, v.Lease)
	}
	if _, ok := w.open("office-1"); !ok {
		t.Fatal("Ana cannot start it")
	}
}

func TestPersonIsFasterThanTheController(t *testing.T) {
	w, c, lease := joined(t, 1)
	w.shut("office-1")
	w.version = "v2"
	start, _ := w.open("office-1")
	if _, err := c.Round(t.Context()); err != nil || lease.Mark.By != Holder {
		t.Fatalf("not borrowed: %+v %v", lease, err)
	}
	w.now = w.now.Add(lookAgain - time.Second)
	if _, err := c.Round(t.Context()); err != nil || lease.Began {
		t.Fatalf("it did not wait to look again: %v", err)
	}
	start()
	w.rounds(c, 20)
	if w.image("office-1") != "desk:v1" || lease.Mark.By != "" || w.vm("office-1").Stopped {
		t.Fatalf("Ana lost it: %+v", lease)
	}
}

// Nobody waits for a Flight Control that does not answer, if the update has not
// begun. One that has begun goes on when it answers again.
func TestFlightControlIsAway(t *testing.T) {
	for _, began := range []bool{false, true} {
		w, c, lease := joined(t, 1)
		w.shut("office-1")
		w.version = "v2"
		if _, err := c.Round(t.Context()); err != nil {
			t.Fatal(err)
		}
		if began {
			w.now = w.now.Add(lookAgain)
			if _, err := c.Round(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if lease.Mark.By != Holder || lease.Began != began {
			t.Fatalf("began %v: %+v", began, lease)
		}
		w.away = errors.New("connection refused")
		for range 3 {
			if _, err := c.Round(t.Context()); !errors.Is(err, w.away) {
				t.Fatalf("the round says %v", err)
			}
		}
		if _, ok := w.open("office-1"); ok == began {
			t.Fatalf("began %v: Ana can start it: %v", began, ok)
		}
		w.away = nil
		w.rounds(c, 20)
		if _, ok := w.open("office-1"); !ok || w.image("office-1") != "desk:v2" || lease.Holder != "ana" {
			t.Fatalf("began %v: Ana can start it: %v, runs %s, %+v", began, ok, w.image("office-1"), lease)
		}
	}
}

func TestFreeDesktopTriesTheVersionFirst(t *testing.T) {
	w, c, lease := joined(t, 2)
	w.shut("office-1")
	w.version, w.bad["v2"] = "v2", true
	w.rounds(c, 40)
	if d := w.device(w.vm("office-1")); d.TemplateVersion() == "v2" || lease.Mark.By != "" {
		t.Fatal("the bad version went to Ana's desktop")
	}
	w.version = "v3"
	w.rounds(c, 60)
	if w.image("office-1") != "desk:v3" || w.image("office-2") != "desk:v3" {
		t.Fatalf("runs %s and %s", w.image("office-1"), w.image("office-2"))
	}
}

func TestBadVersionOnThePersonsDesktop(t *testing.T) {
	w, c, lease := joined(t, 1)
	w.shut("office-1")
	w.version, w.bad["v2"] = "v2", true
	states := w.rounds(c, 40)
	if states[0].State != "failed" || lease.Holder != "ana" || lease.Mark.By != "" || !w.vm("office-1").Stopped {
		t.Fatalf("%+v %+v", states, lease)
	}
}

// An update that hangs ends before Corral takes the desktop back.
func TestBorrowedDesktopThatNeverFinishes(t *testing.T) {
	w, c, lease := joined(t, 1)
	w.shut("office-1")
	w.version = "v2"
	w.rounds(c, 4)
	if !lease.Began {
		t.Fatalf("it did not begin: %+v", lease)
	}
	until := lease.Mark.Until
	for lease.Mark.By == Holder {
		w.vm("office-1").Ready = false // the agent stops talking
		if _, err := c.Round(t.Context()); err != nil {
			t.Fatal(err)
		}
		if w.now = w.now.Add(time.Minute); w.now.After(until) {
			t.Fatal("it still has the desktop when Corral takes it back")
		}
	}
	if v := w.vm("office-1"); !v.Stopped || lease.Holder != "ana" || w.device(v).Metadata.Labels[DeviceFailed] != "v2" {
		t.Fatalf("%+v %+v", v, lease)
	}
}

// Corral has the desktop for itself while it stops or releases it.
func TestCorralsOwnMark(t *testing.T) {
	w, c, lease := joined(t, 1)
	w.shut("office-1")
	lease.Mark = ParseMark("2026-01-02T00:00:00Z corral-1 release")
	w.version = "v2"
	w.rounds(c, 20)
	if lease.Mark.By != "corral-1" || w.image("office-1") != "desk:v1" {
		t.Fatalf("%+v", lease)
	}
	for text, want := range map[string]Mark{"": {}, "broken": {By: "broken"}} {
		if got := ParseMark(text); got != want {
			t.Errorf("%q: %+v", text, got)
		}
	}
}

// A desktop that was made after join, and has no credential: it says so, and the others
// go on.
func TestDesktopWithoutCredential(t *testing.T) {
	w, c := newWorld(t, 2)
	w.vms[1].Fleet = ""
	got := w.rounds(c, 40)
	if got[0].State != "up to date" || got[1].State != "not joined" || !strings.Contains(got[1].Detail, "join for its pool again") || got[1].Busy {
		t.Errorf("%+v", got)
	}
	if w.vms[1].Lease != nil || !w.vms[1].Stopped {
		t.Errorf("%+v", w.vms[1])
	}
}
