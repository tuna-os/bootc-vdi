package desk

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A pool with a new desktop for each session is not in Flight Control: its VMs live
// for hours. It gets the image of a fleet through its template, which Corral builds.

// Corral's marks on the VMs of such a pool, and on its templates.
const (
	AnnoGolden   = "corral.dev/vdi-golden"    // the template for the next session
	AnnoMadeFrom = "corral.dev/vdi-made-from" // the template that the disk came from
	AnnoImage    = "corral.bootc/image"

	// AnnoNoImage is our own, on the template in use: why the pool did not get a
	// new image.
	AnnoNoImage = "bootc-vdi.corral.dev/no-new-image"
)

// Session is one desktop of such a pool.
type Session struct {
	VM, Golden, MadeFrom string
	Ephemeral, Taken     bool
}

// Template is a VM that desktops can be cloned from.
type Template struct{ VM, Image string }

// Step is what brings a pool to an image. Both empty: it has it.
type Step struct {
	Build string // the image to build a template from
	From  string // a template that has it
}

// Next says how pool gets image. templates are the VMs that are in no pool.
func Next(pool, image string, desktops []Session, templates []Template) (Step, error) {
	switch {
	case len(desktops) == 0:
		return Step{}, fmt.Errorf("no pool %s here", pool)
	case image == "":
		return Step{}, errors.New("the fleet has no image")
	case slices.ContainsFunc(desktops, func(s Session) bool { return !s.Ephemeral }):
		return Step{}, fmt.Errorf("the desktops of %s keep their disks: let them join the fleet with corral bootc-vdi join", pool)
	}
	var from string
	for _, t := range templates {
		// An update that stopped in the middle has left one. The one in use wins.
		used := slices.ContainsFunc(desktops, func(s Session) bool { return s.Golden == t.VM })
		if t.Image == image && (used || from == "" && Built(pool, t.VM)) {
			from = t.VM
		}
	}
	if from == "" {
		return Step{Build: image}, nil
	}
	if slices.ContainsFunc(desktops, func(s Session) bool {
		return s.Golden != from || !s.Taken && s.MadeFrom != from
	}) {
		return Step{From: from}, nil
	}
	return Step{}, nil
}

// Fresh says what the desktops of such a pool have now, and what the next session gets.
func Fresh(pool string, desktops []Session, templates []Template) []State {
	images := map[string]string{}
	for _, t := range templates {
		images[t.VM] = t.Image
	}
	out := make([]State, 0, len(desktops))
	for _, d := range desktops {
		s := State{VM: d.VM, Pool: pool, State: "free", Image: images[d.MadeFrom]}
		if d.Taken {
			s.State = "in use"
		}
		if d.Golden != d.MadeFrom {
			next := images[d.Golden]
			if next == "" {
				next = "template " + d.Golden
			}
			s.Detail = "the next session gets " + next
		}
		out = append(out, s)
	}
	return out
}

// Built reports the names that Corral gives to the templates of pool.
func Built(pool, vm string) bool {
	rest, ok := strings.CutPrefix(vm, pool+"-golden")
	return ok && (rest == "" || strings.Trim(rest, "0123456789") == "-")
}
