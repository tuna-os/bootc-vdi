package monitor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

func TestHealth(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := New(func() time.Time { return now }, []string{"desks", "labs"})
	expect := func(when string, health, ready int) {
		t.Helper()
		for path, want := range map[string]int{"/healthz": health, "/readyz": ready} {
			w := httptest.NewRecorder()
			m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != want {
				t.Errorf("%s: %s is %d: %s", when, path, w.Code, w.Body)
			}
		}
	}
	expect("at the start", 200, 503)
	m.Round("desks", &desk.Report{}, nil)
	expect("one of two namespaces", 200, 503)
	m.Round("labs", &desk.Report{}, errors.New("one desktop has a problem"))
	expect("both seen", 200, 200)
	// Flight Control is away: a new start of the controller would not help.
	for range 3 {
		now = now.Add(10 * time.Minute)
		m.Round("desks", nil, errors.New("no answer"))
		m.Round("labs", nil, errors.New("no answer"))
	}
	expect("Flight Control is away", 200, 503)
	now = now.Add(10 * time.Minute)
	m.Round("desks", &desk.Report{}, nil)
	now = now.Add(6 * time.Minute)
	expect("labs hangs", 503, 503)
}

func TestMetrics(t *testing.T) {
	now := time.Unix(1000, 0)
	m := New(func() time.Time { return now }, []string{"desks", "labs"})
	m.Round("labs", nil, errors.New("no answer"))
	m.Round("desks", &desk.Report{
		Desktops: []desk.State{
			{VM: "b", Pool: "office", State: "up to date"}, {VM: "a", Pool: "office", State: "failed"}, {VM: "c", Pool: "office", State: "up to date"},
		},
		Credentials: []desk.Credential{{Pool: "office", Ends: time.Unix(5000, 0)}},
		Gone:        []desk.Gone{{Device: "d"}},
	}, nil)
	got := m.metrics()
	for _, want := range []string{
		"# TYPE bootc_vdi_desktops gauge\n" +
			`bootc_vdi_desktops{namespace="desks",pool="office",state="failed"} 1` + "\n" +
			`bootc_vdi_desktops{namespace="desks",pool="office",state="up to date"} 2` + "\n#",
		`bootc_vdi_rounds_total{namespace="labs",result="error"} 1`,
		`bootc_vdi_rounds_total{namespace="desks",result="ok"} 1`,
		`bootc_vdi_last_report_timestamp_seconds{namespace="desks"} 1000`,
		`bootc_vdi_last_report_timestamp_seconds{namespace="labs"} 0`,
		`bootc_vdi_credential_end_timestamp_seconds{namespace="desks",pool="office"} 5000`,
		`bootc_vdi_devices_of_deleted_desktops{namespace="desks"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
}

func TestServeEnds(t *testing.T) {
	m := New(time.Now, nil)
	if err := m.Serve(t.Context(), "not an address"); err == nil {
		t.Error("it listens nowhere, and nobody knows")
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- m.Serve(ctx, "127.0.0.1:0") }()
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestWaits(t *testing.T) {
	now := time.Unix(1000, 0)
	m := New(func() time.Time { return now }, []string{"desks"})
	leader := false
	m.Wait(func() bool { return leader })
	get := func(path string, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != code {
			t.Errorf("%s is %d: %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	get("/readyz", 503) // nobody works
	leader = true
	now = now.Add(24 * time.Hour)
	get("/readyz", 200)
	get("/healthz", 200)
	if got := get("/metrics", 200); !strings.Contains(got, "\nbootc_vdi_leader 0\n") || strings.Contains(got, "desktops") {
		t.Error(got)
	}
	m.Lead() // after a day: it does not hang
	get("/healthz", 200)
	get("/readyz", 503)
	if got := get("/metrics", 200); !strings.Contains(got, "\nbootc_vdi_leader 1\n") {
		t.Error(got)
	}
}
