package scan

import (
	"strings"
	"testing"
	"time"
)

func TestSay(t *testing.T) {
	r, err := grype(`[{}]`, nil).Image(t.Context(), "reg:5000/desk:v2")
	if err != nil {
		t.Fatal(err)
	}
	r.Scanned = "2026-12-26T08:00:00.5Z"
	s := r.Summary("desk:v2")
	if s.Serious != 3 || s.Exploited != 1 || s.Unfixed != 1 {
		t.Errorf("summary: %+v", s)
	}
	day := func(n int) time.Time { return time.Date(2026, 12, n, 9, 0, 0, 0, time.UTC) }
	images := []string{"desk:v2", s.Image, "other"}
	if got := Say(images, nil, day(26)); got != nil {
		t.Errorf("without a scan: %q", got)
	}
	got := Say(images, []Summary{s}, day(26))
	want := ": 3 serious vulnerabilities with a fix, 1 without, 1 used in attacks. centos:9 gets no updates any more, so there can be more (scanned 2026-12-26)"
	if len(got) != 3 || got[0] != "desk:v2"+want || got[1] != s.Image+want || got[2] != "other: nobody has scanned it" {
		t.Errorf("%q", got)
	}
	s.Known = false
	if got := Say(images[:1], []Summary{s}, day(26).AddDate(0, 0, 9)); !strings.Contains(got[0], "no data for centos:9") || !strings.Contains(got[0], "9 days ago: scan it again") {
		t.Errorf("%q", got)
	}
}
