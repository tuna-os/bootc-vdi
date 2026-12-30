package desk

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAudit(t *testing.T) {
	w, c := newWorld(t, 1)
	var log bytes.Buffer
	c.Log = slog.New(slog.NewJSONHandler(&log, nil))
	c.Cluster, c.Fleets = Audited{w, c.Log}, AuditedFleets{w, c.Log}
	w.rounds(c, 40)
	w.version = "v2"
	w.rounds(c, 40)
	w.stopErr = errors.New("no right")
	if err := c.Cluster.Stop(t.Context(), "office-1"); err == nil {
		t.Error("the error is lost")
	}
	var did []string
	for line := range strings.Lines(log.String()) {
		var l struct{ Msg, Action, VM, Error string }
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if l.Msg == "audit" {
			did = append(did, strings.TrimSpace(l.Action+" "+l.VM+" "+l.Error))
		}
	}
	for _, want := range []string{"reserve office-1", "start office-1", "approve office-1", "stop office-1", "release office-1", "label", "stop office-1 no right"} {
		if !slices.Contains(did, want) {
			t.Errorf("no %q in %q", want, did)
		}
	}
}

// A new method that changes something needs an own one in the audit log.
func TestAuditKnowsAll(t *testing.T) {
	known := []string{
		"VMs", "UIDs", "Renew", "Devices", "Requests", "Fleet", // these change nothing
		"Start", "Stop", "Acquire", "Borrow", "Begin", "Return", "Offer", "Release", "Approve", "SetLabels",
	}
	for _, all := range []reflect.Type{reflect.TypeFor[Cluster](), reflect.TypeFor[Fleets]()} {
		for m := range all.Methods() {
			if !slices.Contains(known, m.Name) {
				t.Errorf("does %s change something? Then add it to Audited, and here", m.Name)
			}
		}
	}
}
