package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

type oneFleet struct {
	fleet flightctl.Fleet
	err   error
}

func (o oneFleet) Fleet(context.Context, string) (flightctl.Fleet, error) { return o.fleet, o.err }

func TestFleetChecks(t *testing.T) {
	right := map[string]string{desk.DevicePool: "office", desk.DeviceUpdates: "on"}
	for name, tt := range map[string]struct {
		fleets    oneFleet
		signIn    error
		fleet     string
		ephemeral bool
		is, says  string
	}{
		"good":                 {fleets: oneFleet{fleet: flightctl.Fleet{Image: "r/x:1", Selector: right}}, fleet: "f", is: kube.Good, says: "r/x:1"},
		"not signed in":        {signIn: errors.New("run flightctl login"), fleet: "f", is: kube.Missing, says: "flightctl login"},
		"no right":             {fleets: oneFleet{err: errors.New("no right")}, fleet: "f", is: kube.Unknown, says: "no right"},
		"no fleet asked":       {fleets: oneFleet{err: flightctl.ErrNotFound}, is: kube.Good, says: "answers"},
		"fleet is not there":   {fleets: oneFleet{err: flightctl.ErrNotFound}, fleet: "f", is: kube.Missing, says: "not there"},
		"no image":             {fleets: oneFleet{fleet: flightctl.Fleet{Selector: right}}, fleet: "f", is: kube.Missing, says: "os.image"},
		"updates at all times": {fleets: oneFleet{fleet: flightctl.Fleet{Image: "x", Selector: map[string]string{desk.DevicePool: "office"}}}, fleet: "f", is: kube.Missing, says: `corral.dev/updates: "on"`},
		"another pool":         {fleets: oneFleet{fleet: flightctl.Fleet{Image: "x", Selector: map[string]string{desk.DevicePool: "labs", desk.DeviceUpdates: "on"}}}, fleet: "f", is: kube.Missing, says: `corral.dev/pool: "office"`},
		"a label too many":     {fleets: oneFleet{fleet: flightctl.Fleet{Image: "x", Selector: map[string]string{desk.DevicePool: "office", desk.DeviceUpdates: "on", "site": "b"}}}, fleet: "f", is: kube.Missing, says: "site=b"},
		"no devices":           {fleets: oneFleet{fleet: flightctl.Fleet{Image: "x"}}, fleet: "f", ephemeral: true, is: kube.Good, says: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			got := fleetChecks(t.Context(), func() (fleetReader, error) { return tt.fleets, tt.signIn }, "office", tt.fleet, tt.ephemeral)
			if last := got[len(got)-1]; last.Is != tt.is || !strings.Contains(last.Detail, tt.says) {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestControllerCheck(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for want, got := range map[string]kube.Check{
		"looked at the desktops": controllerCheck(kube.Status{Time: now}, nil, "desks", now),
		"said nothing for":       controllerCheck(kube.Status{Time: now.Add(-time.Hour)}, nil, "desks", now),
		"--namespace desks":      controllerCheck(kube.Status{}, kube.ErrNoController, "desks", now),
		"could not look":         controllerCheck(kube.Status{}, errors.New("no right"), "desks", now),
	} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("%+v does not say %q", got, want)
		}
	}
}

func TestTell(t *testing.T) {
	var out bytes.Buffer
	if err := tell(&out, []kube.Check{{Name: "a", Is: kube.Good}, {Name: "b", Is: kube.Unknown}}, false); err != nil {
		t.Error("what nobody could look at is not missing:", err)
	}
	if err := tell(&out, []kube.Check{{Name: "a", Is: kube.Missing}}, true); err == nil || !strings.Contains(out.String(), `"is":"missing"`) {
		t.Error(err, out.String())
	}
}
