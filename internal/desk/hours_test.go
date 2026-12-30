package desk

import (
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	out, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHours(t *testing.T) {
	// 2026-01-02 is a Friday. Berlin is one hour before UTC then.
	for _, test := range []struct {
		when, now string
		want      bool
	}{
		{"mon-fri 20:00-06:00 Europe/Berlin", "2026-01-02 18:59", false},
		{"mon-fri 20:00-06:00 Europe/Berlin", "2026-01-02 19:00", true},
		{"mon-fri 20:00-06:00 Europe/Berlin", "2026-01-03 04:59", true}, // Friday's night
		{"mon-fri 20:00-06:00 Europe/Berlin", "2026-01-03 05:00", false},
		{"mon-fri 20:00-06:00 Europe/Berlin", "2026-01-03 20:00", false},
		{"sat-mon,wed 01:00-02:00 UTC", "2026-01-04 01:30", true},
		{"sat-mon,wed 01:00-02:00 UTC", "2026-01-06 01:30", false},
		{"daily 00:00-24:00 UTC", "2026-01-06 23:59", true},
		{"mon-fri 20:00-06:00 Europe/Berlin", "2026-07-03 18:00", true}, // summer
	} {
		h, err := ParseHours(test.when)
		if err != nil || h.Hold(at(t, test.now)) != test.want {
			t.Errorf("%s at %s: want %v, %v", test.when, test.now, test.want, err)
		}
	}
	for _, bad := range []string{"", "daily", "daily 20:00-06:00", "daily 20:00-06:00 Local", "daily 20:00-06:00 Mars/Base", "x 20:00-06:00 UTC", "mon-x 1:00-2:00 UTC", "daily 20-06 UTC", "daily 20:00-20:00 UTC", "daily 24:00-06:00 UTC", "daily 20:00-25:00 UTC"} {
		if _, err := ParseHours(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestClosedHours(t *testing.T) {
	night, day := "daily 20:00-06:00 UTC", "daily 06:00-20:00 UTC"
	got := closedHours([]VM{
		{Pool: "none"}, {Pool: "day", Hours: day}, {Pool: "day"}, {Pool: "night"}, {Pool: "night", Hours: night},
		{Pool: "both", Hours: day}, {Pool: "both", Hours: night}, {Pool: "bad", Hours: "soon"},
	}, at(t, "2026-01-02 12:00"))
	if len(got) != 3 || !strings.Contains(got["night"], night) || got["both"] == "" || !strings.Contains(got["bad"], "soon") {
		t.Errorf("%q", got)
	}
}

func TestSchedule(t *testing.T) {
	for _, test := range []struct {
		schedule flightctl.Schedule
		now      string
		open     bool
	}{
		{flightctl.Schedule{At: "0 4 * * 1", TimeZone: "America/New_York", Grace: "1h"}, "2026-01-05 08:59", false},
		{flightctl.Schedule{At: "0 4 * * 1", TimeZone: "America/New_York", Grace: "1h"}, "2026-01-05 09:00", true},
		{flightctl.Schedule{At: "0 4 * * 1", TimeZone: "America/New_York", Grace: "1h"}, "2026-01-05 10:00", true},
		{flightctl.Schedule{At: "0 4 * * 1", TimeZone: "America/New_York", Grace: "1h"}, "2026-01-05 10:01", false},
		{flightctl.Schedule{At: "0 4 * * *"}, "2026-01-05 04:00", true},
		{flightctl.Schedule{At: "0 4 30 2 *", Grace: "1h"}, "2026-01-05 04:00", false}, // never
		{flightctl.Schedule{At: "soon", Grace: "1h"}, "2026-01-05 04:00", false},
		{flightctl.Schedule{At: "* * * * *", Grace: "x"}, "2026-01-05 04:00", false},
		{flightctl.Schedule{At: "* * * * *", TimeZone: "Mars/Base"}, "2026-01-05 04:00", false},
	} {
		if got := closedSchedule("f", &test.schedule, at(t, test.now)); (got == "") != test.open {
			t.Errorf("%+v at %s: %q", test.schedule, test.now, got)
		}
	}
	if got := closedSchedule("f", nil, time.Time{}); got != "" {
		t.Error(got)
	}
}

// Free desktops, and those whose person is away, wait for the hours of the pool. A
// person's yes does not.
func TestUpdatesWaitForTheHours(t *testing.T) {
	w, c := newWorld(t, 3)
	w.rounds(c, 60) // it is 01:00
	w.vm("office-2").Hours = "daily 04:00-08:00 UTC"
	hours, err := ParseHours(w.vm("office-2").Hours)
	if err != nil {
		t.Fatal(err)
	}
	w.begin = hours.Hold
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.using["office-1"] = true
	w.shut("office-1")
	w.version = "v2"
	states := w.rounds(c, 60)
	for _, s := range states {
		if s.State != "update waits" || !strings.Contains(s.Detail, "04:00-08:00") || s.Busy {
			t.Errorf("%+v", s)
		}
	}
	for _, name := range []string{"office-1", "office-2", "office-3"} {
		if w.image(name) != "desk:v1" || !w.vm(name).Stopped || w.vm(name).ours() {
			t.Errorf("%s changed before its hours", name)
		}
	}
	w.rounds(c, 180)
	for _, name := range []string{"office-1", "office-2", "office-3"} {
		if w.image(name) != "desk:v2" || w.vm(name).ours() {
			t.Errorf("%s runs %s in its hours", name, w.image(name))
		}
	}
	if len(w.late) > 0 {
		t.Errorf("began out of the hours: %v", w.late)
	}

	w.begin = nil
	for w.now.Hour() != 9 {
		w.now = w.now.Add(time.Hour)
	}
	start, ok := w.open("office-1")
	if !ok {
		t.Fatal("Ana cannot start her desktop")
	}
	start()
	w.version = "v3"
	w.rounds(c, 2)
	w.vm("office-1").Lease.Now = "v3"
	w.rounds(c, 10)
	if w.image("office-1") != "desk:v3" || w.image("office-3") != "desk:v2" {
		t.Errorf("Ana said yes: %s, and nobody has %s", w.image("office-1"), w.image("office-3"))
	}
}

// A fleet with an updateSchedule: its agents wait for it. That is no failure, and no
// desktop is kept from people in the meantime.
func TestUpdatesWaitForTheScheduleOfTheFleet(t *testing.T) {
	w, c := newWorld(t, 2)
	w.schedule = &flightctl.Schedule{At: "0 4 * * *", Grace: "2h"}
	w.begin = func(now time.Time) bool { return closedSchedule("office", w.schedule, now) == "" }
	w.rounds(c, 60)
	for _, v := range w.vms {
		if w.device(v) == nil || v.Lease != nil || w.device(v).Metadata.Labels[DeviceFailed] != "" {
			t.Errorf("%s has not joined, or is not free: %+v", v.Name, v)
		}
	}
	w.rounds(c, 240)
	if w.image("office-1") != "desk:v1" || w.image("office-2") != "desk:v1" || len(w.late) > 0 {
		t.Errorf("%s %s, late %v", w.image("office-1"), w.image("office-2"), w.late)
	}
	w.lease("office-1", "ana")
	_ = w.Start(t.Context(), "office-1")
	w.version = "v2"
	w.rounds(c, 70) // it is after 06:00
	w.vm("office-1").Lease.Now = "v2"
	if s := w.rounds(c, 60)[0]; s.State != "update waits" || !strings.Contains(s.Detail, "updateSchedule") {
		t.Errorf("Ana said yes: %+v", s)
	}
}

// The schedule closes after the desktop was given the version, and before it began. The
// version is not bad: the desktop has it in the next window.
func TestDesktopMissesTheScheduleOfTheFleet(t *testing.T) {
	for _, away := range []bool{false, true} {
		w, c, _ := joined(t, 1)
		if w.shut("office-1"); !away {
			w.vm("office-1").Lease, w.vm("office-1").Assigned = nil, ""
		}
		w.version = "v2"
		w.schedule = &flightctl.Schedule{At: "0 0 * * *", Grace: "24h"}
		for range 60 {
			if w.rounds(c, 1); w.device(w.vm("office-1")).Metadata.Annotations["fleet-controller/templateVersion"] == "v2" {
				break
			}
		}
		w.schedule = &flightctl.Schedule{At: "0 12 * * *", Grace: "1h"} // closed until noon
		w.rounds(c, 120)
		v := w.vm("office-1")
		if w.device(v).Metadata.Labels[DeviceFailed] != "" || w.image("office-1") != "desk:v1" {
			t.Errorf("away %v: %+v runs %s", away, w.device(v).Metadata.Labels, w.image("office-1"))
		}
		if v.borrowed() || v.ours() == away {
			t.Errorf("away %v: it would restart under a new person, or its own cannot have it: %+v", away, v.Lease)
		}
		w.now = at(t, "2026-01-01 12:00")
		w.rounds(c, 50)
		if w.image("office-1") != "desk:v2" || w.vm("office-1").ours() {
			t.Errorf("away %v: runs %s in the next window, %+v", away, w.image("office-1"), w.vm("office-1").Lease)
		}
	}
}
