package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

var now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func text(t *testing.T, d document) string {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDocuments(t *testing.T) {
	all := map[string]kube.Status{"desks": {Time: now, Report: desk.Report{Desktops: []desk.State{
		{VM: "office-1", Pool: "office", State: "up to date", Image: "desk:v2"},
		{VM: "office-2", Pool: "office", State: "failed", Detail: strings.Repeat("é", 300)},
		{VM: "lab-1", Pool: "lab", State: "update waits"},
	}}}}
	page := desktopsPage(screen{status: all}, now)
	rows := page.Rows.([][]string)
	if rows[0][1] != "office-2" || len(rows[0][4]) > maxText || rows[2][1] != "office-1" {
		t.Errorf("%q", rows)
	}
	want := `{"kind":"rows","rows":[{"label":"lab","value":"0 of 1 up to date","state":"warn"},{"label":"office","value":"1 of 2 up to date, 1 failed","state":"bad"}]}`
	if got := text(t, poolsWidget(screen{status: all}, now)); got != want {
		t.Error(got)
	}
	gone := map[string]kube.Status{"desks": {Time: now, Report: desk.Report{Gone: []desk.Gone{{Device: "abc", VM: "office-3", Pool: "office"}}}}}
	if got := text(t, desktopsPage(screen{status: gone}, now)); !strings.Contains(got, `"office","office-3","VM deleted","","its device abc is left`) {
		t.Error(got)
	}
	soon := map[string]kube.Status{"desks": {Time: now, Report: desk.Report{
		Desktops:    []desk.State{{VM: "office-1", Pool: "office", State: "up to date"}},
		Credentials: []desk.Credential{{Pool: "office", Ends: now.Add(48 * time.Hour)}, {Pool: "lab", Ends: now.Add(9999 * time.Hour)}},
	}}}
	if got := text(t, poolsWidget(screen{status: soon}, now)); !strings.Contains(got, `"1 of 1 up to date, credential ends 2026-01-03","state":"warn"`) {
		t.Error(got)
	}
	if got := desktopsPage(screen{status: soon}, now).Rows.([][]string); len(got) != 2 || got[0][0] != "office" || !strings.Contains(got[0][4], "in 2 days") {
		t.Errorf("%q", got)
	}
	later := now.Add(time.Hour)
	if got := text(t, poolsWidget(screen{status: all}, later)); !strings.Contains(got, "Is it running?") {
		t.Error(got)
	}
	if got := desktopsPage(screen{status: all}, later).Rows.([][]string); got[0][2] != "controller silent" {
		t.Errorf("%q", got[0])
	}
	if d := desktopsPage(screen{}, now); d.Kind != "message" {
		t.Errorf("%+v", d)
	}
}

func TestBrokenStatusIsShown(t *testing.T) {
	all := map[string]kube.Status{
		"labs":  {Broken: errors.New("the status of labs: cut off")},
		"desks": {Time: time.Now(), Report: desk.Report{Desktops: []desk.State{{VM: "office-1", Pool: "office", State: "up to date"}}}},
	}
	if got := text(t, desktopsPage(screen{status: all}, time.Now())); !strings.Contains(got, "cut off") || !strings.Contains(got, "office-1") {
		t.Error(got)
	}
}

func TestLongPageIsCut(t *testing.T) {
	var many []desk.State
	for i := range 300 {
		many = append(many, desk.State{VM: fmt.Sprint(i), State: "up to date"})
	}
	many = append(many, desk.State{VM: "broken", State: "problem"})
	rows := desktopsPage(screen{status: map[string]kube.Status{"d": {Time: now, Report: desk.Report{Desktops: many}}}}, now).Rows.([][]string)
	if len(rows) != maxRows || rows[0][1] != "broken" || rows[maxRows-1][2] != "and 102 more" {
		t.Errorf("%d %q", len(rows), rows[len(rows)-1])
	}
}

// A pool with a new desktop for each session has no controller that speaks for it.
func TestScreensWithFreshPools(t *testing.T) {
	good := kube.FreshPool{Name: "kiosk", Desktops: []desk.State{{VM: "kiosk-1", Pool: "kiosk", State: "free", Image: "k:v2"}}}
	waits := kube.FreshPool{Name: "class", Desktops: []desk.State{
		{VM: "class-1", Pool: "class", State: "free", Image: "c:v2"},
		{VM: "class-2", Pool: "class", State: "in use", Image: "c:v1", Detail: "the next session gets c:v2"},
	}}
	failed := kube.FreshPool{Name: "lab", NoImage: "the build of l:v3 failed", Desktops: []desk.State{{VM: "lab-1", Pool: "lab", State: "free", Image: "l:v2"}}}
	joined := map[string]kube.Status{"desks": {Time: now, Report: desk.Report{Desktops: []desk.State{{VM: "office-1", Pool: "office", State: "up to date"}}}}}

	only := screen{fresh: map[string][]kube.FreshPool{"desks": {waits, good, failed}}}
	want := `{"kind":"rows","rows":[{"label":"class","value":"1 of 2 up to date","state":"warn"},{"label":"kiosk","value":"1 of 1 up to date","state":"ok"},{"label":"lab","value":"1 of 1 up to date, the new image failed","state":"bad"}]}`
	if got := text(t, poolsWidget(only, now)); got != want {
		t.Error(got)
	}
	rows := desktopsPage(only, now).Rows.([][]string)
	if len(rows) != 5 || rows[0][2] != "no new image" || rows[0][4] != failed.NoImage || rows[1][1] != "class-2" {
		t.Errorf("%q", rows)
	}

	both := screen{status: joined, fresh: map[string][]kube.FreshPool{"desks": {good}, "school": {waits}}}
	want = `{"kind":"rows","rows":[{"label":"office","value":"1 of 1 up to date","state":"ok"},{"label":"kiosk","value":"1 of 1 up to date","state":"ok"},{"label":"class","value":"1 of 2 up to date","state":"warn"}]}`
	if got := text(t, poolsWidget(both, now)); got != want {
		t.Error(got)
	}

	hidden := screen{status: joined, missing: "may not read VMs"}
	if got := text(t, desktopsPage(hidden, now)); !strings.Contains(got, "may not read VMs") || !strings.Contains(got, "office-1") {
		t.Error(got)
	}
	if got := text(t, poolsWidget(hidden, now)); !strings.Contains(got, "office") || strings.Contains(got, "may not") {
		t.Error(got)
	}
	if got := poolsWidget(screen{missing: "may not read VMs"}, now); got.Kind != "message" || !strings.Contains(got.Text, "may not read VMs") {
		t.Errorf("%+v", got)
	}
}
