package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

// document is what Corral draws. Its limits are in pkg/plugin/sdk there.
type document struct {
	Kind    string   `json:"kind"`
	Text    string   `json:"text,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Rows    any      `json:"rows,omitempty"`
}

type row struct {
	Label string `json:"label"`
	Value string `json:"value"`
	State string `json:"state,omitempty"`
}

const (
	maxRows = 200
	maxText = 200
)

func cut(s string) string {
	if len(s) <= maxText {
		return s
	}
	return strings.ToValidUTF8(s[:maxText-3], "") + "…"
}

// stale says that the controller has stopped.
func stale(s kube.Status, now time.Time) string {
	if s.Broken != nil {
		return s.Broken.Error()
	}
	if age := now.Sub(s.Time); age > 5*time.Minute {
		return fmt.Sprintf("The controller has said nothing for %s. Is it running?", age.Round(time.Minute))
	}
	return ""
}

// screen is what Corral's screens are drawn from.
type screen struct {
	status map[string]kube.Status      // what the controllers say, by namespace
	fresh  map[string][]kube.FreshPool // pools without a controller, by namespace
	// missing says which pools could not be read.
	missing string
}

func (s screen) namespaces() []string {
	return slices.Compact(slices.Sorted(func(yield func(string) bool) {
		for ns := range s.status {
			if !yield(ns) {
				return
			}
		}
		for ns := range s.fresh {
			if !yield(ns) {
				return
			}
		}
	}))
}

// screen reads both kinds of pools. One of them can be missing: a cluster without a
// controller, or an account that may read its status and not the VMs.
func (o *options) screen(ctx context.Context) (screen, error) {
	all, err := kube.Connect(o.context, "")
	if err != nil {
		return screen{}, err
	}
	var s screen
	if s.fresh, err = all.FreshPools(ctx); apierrors.IsForbidden(err) && len(o.namespaces) == 1 {
		var one *kube.Cluster
		if one, err = o.connect(); err != nil {
			return s, err
		}
		if s.fresh, err = one.FreshPools(ctx); err == nil {
			s.missing = "pools with a new desktop for each session are shown only for namespace " + o.namespaces[0]
		}
	}
	unread := err
	if unread != nil {
		s.missing = "pools with a new desktop for each session: " + unread.Error()
	}
	s.status, err = all.ReadStatus(ctx, o.home)
	switch {
	case err == nil || unread != nil:
		return s, err
	case errors.Is(err, kube.ErrNoController):
		return s, nil
	case len(s.fresh) > 0:
		s.missing = "desktops that keep their disks: " + err.Error()
		return s, nil
	}
	return s, err
}

// rank puts what needs an admin first.
func rank(s desk.State) int {
	switch s.State {
	case "problem", "failed":
		return 0
	case "not joined":
		return 1
	case "up to date":
		return 3
	}
	return 2
}

// silent says that the controller of ns has stopped. There may be none.
func (s screen) silent(ns string, now time.Time) string {
	if status, ok := s.status[ns]; ok {
		return stale(status, now)
	}
	return ""
}

func desktopsPage(s screen, now time.Time) document {
	all := s.status
	type line struct {
		rank  int
		cells []string
	}
	var lines []line
	for _, ns := range s.namespaces() {
		if note := s.silent(ns, now); note != "" {
			lines = append(lines, line{-1, []string{ns, "", "controller silent", "", note}})
		}
		for _, d := range all[ns].Desktops {
			lines = append(lines, line{rank(d), []string{cut(d.Pool), cut(d.VM), cut(d.State), cut(d.Image), cut(d.Detail)}})
		}
		for _, cred := range all[ns].Credentials {
			if warning := cred.Warning(now); warning != "" {
				lines = append(lines, line{0, []string{cut(cred.Pool), "", "credential", "", cut(warning)}})
			}
		}
		for _, g := range all[ns].Gone {
			lines = append(lines, line{1, []string{cut(g.Pool), cut(g.VM), "VM deleted", "", cut("its device " + g.Device + " is left: corral bootc-vdi clean")}})
		}
		for _, p := range s.fresh[ns] {
			if p.NoImage != "" {
				lines = append(lines, line{0, []string{cut(p.Name), "", "no new image", "", cut(p.NoImage)}})
			}
			for _, d := range p.Desktops {
				at := 3
				if d.Detail != "" {
					at = 2
				}
				lines = append(lines, line{at, []string{cut(d.Pool), cut(d.VM), cut(d.State), cut(d.Image), cut(d.Detail)}})
			}
		}
	}
	if s.missing != "" {
		lines = append(lines, line{1, []string{"", "", "not shown", "", cut(s.missing)}})
	}
	if len(lines) == 0 {
		return document{Kind: "message", Text: "No pool here gets its image from a fleet. See corral bootc-vdi create --help."}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return a.rank - b.rank })
	rows := make([][]string, 0, min(len(lines), maxRows))
	for i, l := range lines {
		if i == maxRows-1 && len(lines) > maxRows {
			rows = append(rows, []string{"", "", fmt.Sprintf("and %d more", len(lines)-i), "", "corral bootc-vdi status shows all"})
			break
		}
		rows = append(rows, l.cells)
	}
	return document{Kind: "table", Columns: []string{"Pool", "Desktop", "State", "Image", "Detail"}, Rows: rows}
}

func poolsWidget(s screen, now time.Time) document {
	all := s.status
	var rows []row
	for _, ns := range s.namespaces() {
		if note := s.silent(ns, now); note != "" {
			rows = append(rows, row{cut(ns), note, "bad"})
		}
		type count struct{ all, good, bad int }
		pools := map[string]*count{}
		var names []string
		for _, d := range all[ns].Desktops {
			p := pools[d.Pool]
			if p == nil {
				p = &count{}
				pools[d.Pool] = p
				names = append(names, d.Pool)
			}
			p.all++
			switch rank(d) {
			case 0:
				p.bad++
			case 3:
				p.good++
			}
		}
		slices.Sort(names)
		for _, name := range names {
			p := pools[name]
			r := row{cut(name), fmt.Sprintf("%d of %d up to date", p.good, p.all), "ok"}
			if p.bad > 0 {
				r.Value, r.State = fmt.Sprintf("%s, %d failed", r.Value, p.bad), "bad"
			} else if p.good < p.all {
				r.State = "warn"
			}
			for _, cred := range all[ns].Credentials {
				if cred.Pool != name || cred.Warning(now) == "" {
					continue
				}
				if r.Value += ", credential ends " + cred.Ends.UTC().Format(time.DateOnly); r.State == "ok" {
					r.State = "warn"
				}
			}
			rows = append(rows, r)
		}
		for _, p := range s.fresh[ns] {
			rows = append(rows, freshRow(p))
		}
	}
	if len(rows) == 0 && s.missing != "" {
		return document{Kind: "message", Text: cut("Not shown: " + s.missing)}
	}
	if len(rows) == 0 {
		return document{Kind: "message", Text: "No pool here gets its image from a fleet."}
	}
	return document{Kind: "rows", Rows: rows[:min(len(rows), maxRows)]}
}

// freshRow counts the desktops that have what the next session gets.
func freshRow(p kube.FreshPool) row {
	good := 0
	for _, d := range p.Desktops {
		if d.Detail == "" {
			good++
		}
	}
	r := row{cut(p.Name), fmt.Sprintf("%d of %d up to date", good, len(p.Desktops)), "ok"}
	if p.NoImage != "" {
		r.Value, r.State = r.Value+", the new image failed", "bad"
	} else if good < len(p.Desktops) {
		r.State = "warn"
	}
	return r
}
