package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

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

func namespaces(all map[string]kube.Status) []string {
	names := make([]string, 0, len(all))
	for ns := range all {
		names = append(names, ns)
	}
	slices.Sort(names)
	return names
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

func desktopsPage(all map[string]kube.Status, now time.Time) document {
	type line struct {
		rank  int
		cells []string
	}
	var lines []line
	for _, ns := range namespaces(all) {
		note := stale(all[ns], now)
		if note != "" {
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
	}
	if len(lines) == 0 {
		return document{Kind: "message", Text: "No desktop has joined a fleet. See corral bootc-vdi join --help."}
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

func poolsWidget(all map[string]kube.Status, now time.Time) document {
	var rows []row
	for _, ns := range namespaces(all) {
		if note := stale(all[ns], now); note != "" {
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
	}
	if len(rows) == 0 {
		return document{Kind: "message", Text: "No desktop has joined a fleet."}
	}
	return document{Kind: "rows", Rows: rows[:min(len(rows), maxRows)]}
}
