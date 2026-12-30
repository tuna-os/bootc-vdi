// Package monitor tells Kubernetes whether the controller works, and Prometheus
// what it sees. It has no names of persons.
package monitor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

const (
	// hangs is after what time without the end of a round the controller hangs. A
	// round with an error ends too: when Flight Control is away, a new start of the
	// controller does not help.
	hangs = 15 * time.Minute
	// blind is after what time without a report nobody should count on it.
	blind = 5 * time.Minute
)

type space struct {
	ended, seen  time.Time // the end of the last round, and of the last one with a report
	good, failed int
	report       desk.Report
}

// Monitor keeps what the last rounds found. Several controllers may use it at once.
type Monitor struct {
	now    func() time.Time
	mu     sync.Mutex
	waits  func() bool // while another controller works: whether there is one
	spaces map[string]*space
}

// New is for the controllers of these namespaces, which begin now.
func New(now func() time.Time, namespaces []string) *Monitor {
	m := &Monitor{now: now, spaces: map[string]*space{}}
	for _, ns := range namespaces {
		m.spaces[ns] = &space{ended: now()}
	}
	return m
}

// Wait says that this controller only waits, until Lead. leader reports whether
// there is another one that works.
func (m *Monitor) Wait(leader func() bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waits = leader
}

// Lead says that this controller works from now on.
func (m *Monitor) Lead() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waits = nil
	for _, s := range m.spaces {
		s.ended = m.now()
	}
}

func (m *Monitor) waiting() func() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.waits
}

// Round notes the end of a round in a namespace of New.
func (m *Monitor) Round(ns string, report *desk.Report, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.spaces[ns]
	s.ended = m.now()
	if err != nil {
		s.failed++
	} else {
		s.good++
	}
	if report != nil {
		s.report, s.seen = *report, s.ended
	}
}

// late names the namespaces where at is longer ago than limit.
func (m *Monitor) late(limit time.Duration, at func(*space) time.Time) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, ns := range slices.Sorted(maps.Keys(m.spaces)) {
		if m.now().Sub(at(m.spaces[ns])) > limit {
			out = append(out, ns)
		}
	}
	return out
}

// Handler has /healthz, /readyz and /metrics.
func (m *Monitor) Handler() http.Handler {
	check := func(what string, limit time.Duration, at func(*space) time.Time) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if late := m.late(limit, at); len(late) > 0 {
				http.Error(w, what+" "+strings.Join(late, ", "), http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "ok") //nolint:errcheck // who asked is gone
		}
	}
	mux := http.NewServeMux()
	healthy := check("hangs in", hangs, func(s *space) time.Time { return s.ended })
	ready := check("sees nothing in", blind, func(s *space) time.Time { return s.seen })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if m.waiting() != nil {
			fmt.Fprintln(w, "waits") //nolint:errcheck // who asked is gone
			return
		}
		healthy(w, r)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		switch leader := m.waiting(); {
		case leader == nil:
			ready(w, r)
		case leader():
			fmt.Fprintln(w, "waits") //nolint:errcheck // who asked is gone
		default:
			http.Error(w, "no controller works", http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		io.WriteString(w, m.metrics()) //nolint:errcheck // who asked is gone
	})
	return mux
}

type group struct{ pool, state string }

// metrics is in the text format of Prometheus. Its values are names of Kubernetes
// and our own words, which %q writes as that format wants them.
func (m *Monitor) metrics() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out strings.Builder
	leads := 1
	if m.waits != nil {
		leads = 0
	}
	fmt.Fprintf(&out, "# HELP bootc_vdi_leader Whether this controller works (1) or waits for another one to end (0).\n"+
		"# TYPE bootc_vdi_leader gauge\nbootc_vdi_leader %d\n", leads)
	if leads == 0 {
		return out.String() // the one that works knows the rest
	}
	names := slices.Sorted(maps.Keys(m.spaces))
	metric := func(name, kind, help string, lines func(ns string, s *space, line func(labels string, value int64))) {
		fmt.Fprintf(&out, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
		for _, ns := range names {
			lines(ns, m.spaces[ns], func(labels string, value int64) {
				fmt.Fprintf(&out, "%s{namespace=%q%s} %d\n", name, ns, labels, value)
			})
		}
	}
	metric("bootc_vdi_desktops", "gauge", "Desktops by what the controller does with them.", func(_ string, s *space, line func(string, int64)) {
		count := map[group]int64{}
		for _, d := range s.report.Desktops {
			count[group{d.Pool, d.State}]++
		}
		for _, g := range slices.SortedFunc(maps.Keys(count), func(a, b group) int {
			return cmp.Or(cmp.Compare(a.pool, b.pool), cmp.Compare(a.state, b.state))
		}) {
			line(fmt.Sprintf(",pool=%q,state=%q", g.pool, g.state), count[g])
		}
	})
	metric("bootc_vdi_rounds_total", "counter", "Looks at the desktops, by how they ended.", func(_ string, s *space, line func(string, int64)) {
		line(`,result="ok"`, int64(s.good))
		line(`,result="error"`, int64(s.failed))
	})
	metric("bootc_vdi_last_report_timestamp_seconds", "gauge", "When the controller last saw the desktops. 0 is never.", func(_ string, s *space, line func(string, int64)) {
		if s.seen.IsZero() {
			line("", 0)
			return
		}
		line("", s.seen.Unix())
	})
	metric("bootc_vdi_credential_end_timestamp_seconds", "gauge", "When the credential ends with which new desktops of a pool join.", func(_ string, s *space, line func(string, int64)) {
		for _, c := range s.report.Credentials {
			line(fmt.Sprintf(",pool=%q", c.Pool), c.Ends.Unix())
		}
	})
	metric("bootc_vdi_devices_of_deleted_desktops", "gauge", "Devices in Flight Control that corral bootc-vdi clean removes.", func(_ string, s *space, line func(string, int64)) {
		line("", int64(len(s.report.Gone)))
	})
	return out.String()
}

// Serve answers at address until ctx ends.
func (m *Monitor) Serve(ctx context.Context, address string) error {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: m.Handler(), ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	stop := context.AfterFunc(ctx, func() { server.Close() }) //nolint:errcheck // the program ends
	defer stop()
	if err := server.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
