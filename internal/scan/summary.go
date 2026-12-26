package scan

import (
	"fmt"
	"time"
)

// Summary is what `status` says about an image. The names of the vulnerabilities are
// not in it: who may look at the desktops does not have to know them.
type Summary struct {
	Name      string `json:"name"`  // as the fleet has it
	Image     string `json:"image"` // with the digest
	System    string `json:"system"`
	Known     bool   `json:"known"`
	Ended     bool   `json:"ended,omitempty"`
	Scanned   string `json:"scanned"`
	Data      string `json:"data"`
	Serious   int    `json:"serious"` // with a fix
	Exploited int    `json:"exploited"`
	Unfixed   int    `json:"unfixed"`
}

// Summary counts all of the image, also what the image of today has and what somebody
// allowed.
func (r Report) Summary(name string) Summary {
	s := Summary{Name: name, Image: r.Image, System: r.System, Known: r.Known, Ended: r.Ended, Scanned: r.Scanned, Data: r.Data, Unfixed: r.Unfixed}
	for _, f := range r.Findings {
		if f.atLeast("high") {
			s.Serious++
		}
		if f.Exploited {
			s.Exploited++
		}
	}
	return s
}

// scanOld is when a result says little about today.
const scanOld = 7 * 24 * time.Hour

// Say describes the last scan of each image that desktops run. Without any scan it
// says nothing, because then nobody uses this.
func Say(images []string, scans []Summary, now time.Time) []string {
	if len(scans) == 0 {
		return nil
	}
	var out []string
	for _, image := range images {
		line := "nobody has scanned it"
		for _, s := range scans { // the newest first
			if s.Name == image || s.Image == image {
				line = s.say(now)
				break
			}
		}
		out = append(out, image+": "+line)
	}
	return out
}

func (s Summary) say(now time.Time) string {
	day, old := s.Scanned, ""
	if at, err := time.Parse(time.RFC3339, s.Scanned); err == nil {
		day = at.UTC().Format(time.DateOnly)
		if days := now.Sub(at); days > scanOld {
			old = fmt.Sprintf(", %d days ago: scan it again", int(days.Hours()/24))
		}
	}
	text := fmt.Sprintf("%d serious vulnerabilities with a fix, %d without", s.Serious, s.Unfixed)
	if s.Exploited > 0 {
		text += fmt.Sprintf(", %d used in attacks", s.Exploited)
	}
	switch {
	case !s.Known:
		text += ". The scanner has no data for " + s.System + ", so there can be many more"
	case s.Ended:
		text += ". " + s.System + " gets no updates any more, so there can be more"
	}
	return text + " (scanned " + day + old + ")"
}
