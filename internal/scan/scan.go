// Package scan compares what Grype finds in two desktop images. Few images have no
// serious vulnerability at all, so a fixed limit would block nearly each of them, and
// people would switch it off. What counts is whether the new image is worse.
package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// NoData is the name of the exception for a system that Grype knows nothing about.
const NoData = "no-data"

// Severities from the least to the most serious.
var Severities = []string{"negligible", "low", "medium", "high", "critical"}

// Finding is one vulnerability in one package that has a fix.
type Finding struct {
	ID        string `json:"id"`
	Severity  string `json:"severity"`
	Package   string `json:"package"`
	Type      string `json:"type"`
	Version   string `json:"version"`
	Fix       string `json:"fix,omitempty"`
	Path      string `json:"path,omitempty"`
	Exploited bool   `json:"exploited,omitempty"` // attacks with it are known
}

// key is the same in two images. The version may differ: an update that does not fix
// a vulnerability adds none.
func (f Finding) key() string { return f.ID + "\x00" + f.Type + "\x00" + f.Package }

func (f Finding) atLeast(limit string) bool {
	return f.Exploited || slices.Index(Severities, f.Severity) >= slices.Index(Severities, limit)
}

// Report is what Grype knows about an image.
type Report struct {
	Image    string    `json:"image"` // with its digest
	System   string    `json:"system"`
	Known    bool      `json:"known"`         // Grype has data for the packages of the system
	Why      string    `json:"why,omitempty"` // what Grype said, if it does not know the system
	Scanned  string    `json:"scanned"`       // time of the scan
	Data     string    `json:"data"`          // how old the data is
	Findings []Finding `json:"findings"`
	likes    []string  // systems whose data Grype takes if it has none for this one
	Unfixed  int       `json:"unfixed"` // serious ones without a fix
	Ended    bool      `json:"ended"`   // the system gets no updates any more
}

type grypeReport struct {
	Matches []struct {
		Vulnerability struct {
			ID       string `json:"id"`
			Severity string `json:"severity"`
			Fix      struct {
				Versions []string `json:"versions"`
				State    string   `json:"state"`
			} `json:"fix"`
			KnownExploited []struct{} `json:"knownExploited"`
		} `json:"vulnerability"`
		Artifact struct {
			Name      string `json:"name"`
			Version   string `json:"version"`
			Type      string `json:"type"`
			Locations []struct {
				Path string `json:"path"`
			} `json:"locations"`
		} `json:"artifact"`
	} `json:"matches"`
	Alerts []struct {
		Alerts []struct {
			Type string `json:"type"`
		} `json:"alerts"`
	} `json:"alertsByPackage"`
	Source struct {
		Target struct {
			ManifestDigest string   `json:"manifestDigest"`
			RepoDigests    []string `json:"repoDigests"`
		} `json:"target"`
	} `json:"source"`
	Distro struct {
		Name    string   `json:"name"`
		Version string   `json:"version"`
		Like    []string `json:"idLike"`
	} `json:"distro"`
	Descriptor struct {
		Timestamp string `json:"timestamp"`
		DB        struct {
			Status struct {
				Built string `json:"built"`
			} `json:"status"`
			Built string `json:"built"`
		} `json:"db"`
	} `json:"descriptor"`
}

// read turns Grype's report into ours.
func read(image string, r io.Reader) (Report, error) {
	var g grypeReport
	if err := json.NewDecoder(r).Decode(&g); err != nil {
		return Report{}, fmt.Errorf("the report of grype: %w", err)
	}
	out := Report{Image: pinned(image, g), Scanned: g.Descriptor.Timestamp, Data: g.Descriptor.DB.Status.Built, Findings: []Finding{}}
	if out.Data == "" {
		out.Data = g.Descriptor.DB.Built
	}
	if g.Distro.Name != "" {
		out.System = g.Distro.Name + ":" + g.Distro.Version
		for _, like := range g.Distro.Like {
			out.likes = append(out.likes, like+":"+g.Distro.Version)
		}
	}
	for _, p := range g.Alerts {
		for _, a := range p.Alerts {
			out.Ended = out.Ended || a.Type == "distro-eol"
		}
	}
	// The same package can be in several places, with a fix for one of them only.
	fixed, open := map[string]bool{}, map[string]bool{}
	for _, m := range g.Matches {
		f := Finding{
			ID: m.Vulnerability.ID, Severity: strings.ToLower(m.Vulnerability.Severity), Package: m.Artifact.Name, Type: m.Artifact.Type,
			Version: m.Artifact.Version, Fix: strings.Join(m.Vulnerability.Fix.Versions, ", "), Exploited: len(m.Vulnerability.KnownExploited) > 0,
		}
		if len(m.Artifact.Locations) > 0 {
			f.Path = m.Artifact.Locations[0].Path
		}
		if m.Vulnerability.Fix.State != "fixed" {
			if f.atLeast("high") {
				open[f.key()] = true
			}
			continue
		}
		if !fixed[f.key()] {
			fixed[f.key()] = true
			out.Findings = append(out.Findings, f)
		}
	}
	for key := range open {
		if !fixed[key] {
			out.Unfixed++
		}
	}
	slices.SortStableFunc(out.Findings, func(a, b Finding) int {
		if d := slices.Index(Severities, b.Severity) - slices.Index(Severities, a.Severity); d != 0 {
			return d
		}
		return strings.Compare(a.key(), b.key())
	})
	return out, nil
}

// pinned is the image by its digest: the tag can name another one tomorrow.
func pinned(image string, g grypeReport) string {
	if strings.Contains(image, "@") {
		return image
	}
	name := image
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		name = image[:i]
	}
	// The same image can be in more repositories, with another digest in each.
	for _, d := range g.Source.Target.RepoDigests {
		if repo, digest, ok := strings.Cut(d, "@"); ok && short(repo) == short(name) {
			return name + "@" + digest
		}
	}
	if d := g.Source.Target.ManifestDigest; d != "" {
		return name + "@" + d
	}
	return image
}

// short is the name of a repository without what Docker Hub's names may leave out.
func short(repo string) string {
	for _, hub := range []string{"index.docker.io/", "docker.io/"} {
		if rest, ok := strings.CutPrefix(repo, hub); ok {
			repo = rest
			break
		}
	}
	return strings.TrimPrefix(repo, "library/")
}

// Grype runs the grype command.
type Grype func(ctx context.Context, args ...string) ([]byte, error)

// Image scans an image in a registry.
func (run Grype) Image(ctx context.Context, image string) (Report, error) {
	dir, err := os.MkdirTemp("", "corral-scan-")
	if err != nil {
		return Report{}, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a report in the temporary folder
	file := filepath.Join(dir, "report.json")
	if _, err := run(ctx, "registry:"+image, "--output=json", "--file="+file); err != nil {
		return Report{}, fmt.Errorf("grype could not scan %s: %w", image, err)
	}
	in, err := os.Open(file) //nolint:gosec // our own folder
	if err != nil {
		return Report{}, err
	}
	defer in.Close() //nolint:errcheck // only read
	r, err := read(image, in)
	if err != nil || r.System == "" {
		return r, err
	}
	for _, system := range append([]string{r.System}, r.likes...) {
		if err := run.knows(ctx, system); err == nil {
			r.Known, r.Why = true, ""
			break
		} else if r.Why == "" {
			r.Why = err.Error()
		}
	}
	return r, ctx.Err()
}

// knows fails if Grype has no data for a system. A scan warns then, finds nothing in
// its packages and ends well. So this asks the database for packages that each Linux
// system has, and that had vulnerabilities in each release so far.
func (run Grype) knows(ctx context.Context, system string) error {
	args := []string{"db", "search", "--distro=" + system, "--limit=0", "--output=json",
		"--pkg=openssl", "--pkg=curl", "--pkg=glibc"}
	// With a limit, Grype fails when it has more, and prints nothing.
	rows, err := run(ctx, args...)
	if err != nil {
		return err
	}
	var found []struct{}
	if err := json.Unmarshal(rows, &found); err != nil {
		return fmt.Errorf("the answer of grype about %s: %w", system, err)
	}
	if len(found) == 0 {
		return fmt.Errorf("%s: no entries", system)
	}
	return nil
}

// Worse has what is in next, reaches limit, and is not in now. Without now, all of
// next that reaches limit. allowed is from Allowed.
func Worse(next Report, now *Report, limit string, allowed map[string]string) []Finding {
	have := map[string]bool{}
	if now != nil {
		for _, f := range now.Findings {
			have[f.key()] = true
		}
	}
	var out []Finding
	for _, f := range next.Findings {
		if f.atLeast(limit) && !have[f.key()] && !f.allowed(allowed) {
			out = append(out, f)
		}
	}
	return out
}

func (f Finding) allowed(reasons map[string]string) bool {
	inPackage := f.ID + ":" + f.Package
	return reasons[f.ID] != "" || reasons[inPackage] != "" || reasons[inPackage+"@"+f.Version] != ""
}

// Allowed reads exceptions such as CVE-2026-1=reason. An exception can be for one
// package, CVE-2026-1:openssl=reason, or for one version, CVE-2026-1:openssl@3.2=reason.
func Allowed(args []string) (map[string]string, error) {
	out := map[string]string{}
	for _, a := range args {
		what, reason, _ := strings.Cut(a, "=")
		what, reason = strings.TrimSpace(what), strings.TrimSpace(reason)
		id, pkg, scoped := strings.Cut(what, ":")
		if id == "" || reason == "" {
			return nil, fmt.Errorf("%q needs a reason: ID=why", a)
		}
		if scoped && (pkg == "" || strings.HasSuffix(pkg, "@")) {
			return nil, fmt.Errorf("%q names no package or version: ID:PACKAGE=why or ID:PACKAGE@VERSION=why", a)
		}
		out[what] = reason
	}
	return out, nil
}

// Fresh fails if the data of the scan is older than a limit, or does not say how old it is.
func (r Report) Fresh(limit time.Duration, now time.Time) error {
	built, err := time.Parse(time.RFC3339, r.Data)
	if err != nil {
		return fmt.Errorf("grype does not say how old its data is: %w", err)
	}
	if age := now.Sub(built); age > limit {
		return fmt.Errorf("the data of grype is %d hours old, and the limit is %d. New vulnerabilities are not in it: bring newer data, see `grype db`", int(age.Hours()), int(limit.Hours()))
	}
	return nil
}

// ErrNoData is for an image whose system Grype knows nothing about.
var ErrNoData = errors.New("grype has no data for the packages of the system")
