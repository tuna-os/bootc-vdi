package desk

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the controller's image has no time zones

	"github.com/robfig/cron/v3"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

// Hours are the hours of the week when desktops may begin to update. The text is
// the same as for the busy hours of a Corral pool.
type Hours struct {
	days     [7]bool
	from, to int // minutes since midnight. to is the next day if it is not after from
	zone     *time.Location
}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

var errHours = errors.New(`want days, hours and a time zone, such as "mon-fri 20:00-06:00 Europe/Berlin"`)

// ParseHours reads days, hours and a time zone. The days are those on which the
// hours begin.
func ParseHours(when string) (h Hours, err error) {
	fields := strings.Fields(when)
	if len(fields) != 3 {
		return h, fmt.Errorf("update hours %q: %w", when, errHours)
	}
	for part := range strings.SplitSeq(strings.ToLower(fields[0]), ",") {
		first, last, isRange := strings.Cut(part, "-")
		if !isRange {
			last = first
		}
		if part == "daily" {
			first, last = "sun", "sat"
		}
		day, end := slices.Index(weekdays, first), slices.Index(weekdays, last)
		if day < 0 || end < 0 {
			return h, fmt.Errorf("update hours %q: %q are no days: %w", when, part, errHours)
		}
		for ; day != end; day = (day + 1) % 7 { // sat-mon goes over the end of the week
			h.days[day] = true
		}
		h.days[end] = true
	}
	from, to, _ := strings.Cut(fields[1], "-")
	var ok, ok2 bool
	h.from, ok = minuteOfDay(from)
	h.to, ok2 = minuteOfDay(to)
	if !ok || !ok2 || h.from == h.to || h.from == 24*60 {
		return h, fmt.Errorf("update hours %q: %q are no hours: %w", when, fields[1], errHours)
	}
	// The zone of this machine is not that of the controller.
	if fields[2] == "Local" {
		return h, fmt.Errorf("update hours %q: name the time zone: %w", when, errHours)
	}
	if h.zone, err = time.LoadLocation(fields[2]); err != nil {
		return h, fmt.Errorf("update hours %q: %w: %w", when, err, errHours)
	}
	return h, nil
}

// minuteOfDay reads 00:00 to 24:00.
func minuteOfDay(s string) (int, bool) {
	hh, mm, _ := strings.Cut(s, ":")
	hour, err := strconv.ParseUint(hh, 10, 8)
	minute, err2 := strconv.ParseUint(mm, 10, 8)
	at := int(hour*60 + minute)
	return at, err == nil && err2 == nil && len(hh) == 2 && len(mm) == 2 && minute < 60 && at <= 24*60
}

// Hold goes by the clock on the wall of the zone, also on the days when it changes.
func (h Hours) Hold(at time.Time) bool {
	at = at.In(h.zone)
	minute, day := at.Hour()*60+at.Minute(), int(at.Weekday())
	if h.from < h.to {
		return h.days[day] && h.from <= minute && minute < h.to
	}
	return h.days[day] && minute >= h.from || h.days[(day+6)%7] && minute < h.to
}

// window says whether an update may begin now.
type window struct {
	hours    string // why the pool's hours do not let it; empty: they do
	schedule string // why the fleet's updateSchedule does not
}

func (w window) open() bool { return w.hours == "" && w.schedule == "" }

// why is for people.
func (w window) why() string {
	if w.schedule != "" {
		return w.schedule
	}
	return w.hours
}

// closedHours says for each pool why it may not update now. hours writes them on each
// VM, so new VMs of the pool have them too. After one that stopped in the middle, all
// of them must allow it.
func closedHours(vms []VM, now time.Time) map[string]string {
	out := map[string]string{}
	for _, vm := range vms {
		if vm.Hours == "" || out[vm.Pool] != "" {
			continue
		}
		if h, err := ParseHours(vm.Hours); err != nil {
			out[vm.Pool] = err.Error()
		} else if !h.Hold(now) {
			out[vm.Pool] = "for the update hours of the pool, " + vm.Hours
		}
	}
	return out
}

// closedSchedule says why the agent of a desktop would not begin an update now. It
// goes by the same rule as the agent (internal/agent/device/policy in Flight Control).
func closedSchedule(name string, s *flightctl.Schedule, now time.Time) string {
	if s == nil {
		return ""
	}
	zone, err := time.LoadLocation(s.TimeZone) // empty is UTC. The agent takes the zone of its desktop
	if err != nil {
		return "the updateSchedule of fleet " + name + " cannot be read: " + err.Error()
	}
	grace, err := time.ParseDuration(s.Grace)
	if err != nil && s.Grace != "" {
		return "the updateSchedule of fleet " + name + " cannot be read: " + err.Error()
	}
	at, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(s.At)
	if err != nil {
		return "the updateSchedule of fleet " + name + " cannot be read: " + err.Error()
	}
	now = now.In(zone)
	if next := at.Next(now.Add(-grace - time.Nanosecond)); next.IsZero() || next.After(now) {
		return "for the updateSchedule of fleet " + name + ", " + strings.TrimSpace(s.At+" "+s.TimeZone)
	}
	return ""
}
