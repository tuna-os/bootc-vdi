package scan

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

const report = `{
 "matches": [
  {"vulnerability":{"id":"CVE-1","severity":"High","fix":{"versions":[],"state":"not-fixed"}},"artifact":{"name":"a","version":"1","type":"rpm"}},
  {"vulnerability":{"id":"CVE-1","severity":"High","fix":{"versions":["2"],"state":"fixed"}},"artifact":{"name":"a","version":"1","type":"rpm","locations":[{"path":"/a"}]}},
  {"vulnerability":{"id":"CVE-1","severity":"High","fix":{"versions":["2"],"state":"fixed"}},"artifact":{"name":"a","version":"1","type":"rpm","locations":[{"path":"/b"}]}},
  {"vulnerability":{"id":"CVE-2","severity":"Critical","fix":{"versions":["3"],"state":"fixed"}},"artifact":{"name":"b","version":"1","type":"go-module"}},
  {"vulnerability":{"id":"CVE-3","severity":"Low","fix":{"versions":["3"],"state":"fixed"},"knownExploited":[{"cve":"CVE-3"}]},"artifact":{"name":"c","version":"1","type":"rpm"}},
  {"vulnerability":{"id":"CVE-4","severity":"Medium","fix":{"versions":["3"],"state":"fixed"}},"artifact":{"name":"c","version":"1","type":"rpm"}},
  {"vulnerability":{"id":"CVE-5","severity":"High","fix":{"state":"wont-fix"}},"artifact":{"name":"c","version":"1","type":"rpm"}}
 ],
 "alertsByPackage": [{"alerts":[{"type":"distro-eol"}]}],
 "source": {"target": {"repoDigests": ["reg:5000/desk@sha256:abc"]}},
 "distro": {"name":"centos","version":"9","idLike":["rhel","fedora"]},
 "descriptor": {"timestamp":"T","db":{"status":{"built":"B"}}}
}`

func grype(rows string, dbErr error) Grype {
	return func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "db" {
			return []byte(rows), dbErr
		}
		return nil, os.WriteFile(strings.TrimPrefix(args[len(args)-1], "--file="), []byte(report), 0o600)
	}
}

func ids(found []Finding) string {
	var out []string
	for _, f := range found {
		out = append(out, f.ID)
	}
	return strings.Join(out, " ")
}

func TestImage(t *testing.T) {
	r, err := grype(`[{}]`, nil).Image(t.Context(), "reg:5000/desk:v2")
	if err != nil {
		t.Fatal(err)
	}
	if r.Image != "reg:5000/desk@sha256:abc" || r.System != "centos:9" || !r.Known || !r.Ended || r.Data != "B" || r.Unfixed != 1 {
		t.Errorf("report: %+v", r)
	}
	if got := ids(r.Findings); got != "CVE-2 CVE-1 CVE-4 CVE-3" {
		t.Errorf("findings: %s", got)
	}
	for name, g := range map[string]Grype{"no rows": grype(`[]`, nil), "not in the database": grype("", errors.New("no such distro"))} {
		if r, err := g.Image(t.Context(), "x"); err != nil || r.Known || r.Why == "" {
			t.Errorf("%s: known %v, %v", name, r.Known, err)
		}
	}
	// Grype takes the data of the system that this one is like, so this does as well.
	like := Grype(func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "db" && args[2] != "--distro=rhel:9" {
			return nil, errors.New("no such distro")
		}
		return grype(`[{}]`, nil)(ctx, args...)
	})
	if r, err := like.Image(t.Context(), "x"); err != nil || !r.Known || r.Why != "" {
		t.Errorf("a system like one with data: %+v, %v", r, err)
	}
	if _, err := (Grype(func(context.Context, ...string) ([]byte, error) { return nil, errors.New("old data") })).Image(t.Context(), "x"); err == nil {
		t.Error("a scan that failed passed")
	}
}

func TestWorse(t *testing.T) {
	next, err := grype(`[{}]`, nil).Image(t.Context(), "x")
	if err != nil {
		t.Fatal(err)
	}
	now := &Report{Findings: []Finding{{ID: "CVE-2", Package: "b", Type: "go-module", Version: "0"}, {ID: "CVE-1", Package: "other", Type: "rpm"}}}
	for _, c := range []struct {
		name, limit, want string
		now               *Report
		allowed           map[string]string
	}{
		{"all", "high", "CVE-2 CVE-1 CVE-3", nil, nil},
		{"what is new", "high", "CVE-1 CVE-3", now, nil},
		{"a higher limit keeps the ones used in attacks", "critical", "CVE-3", now, nil},
		{"an exception", "high", "CVE-3", now, map[string]string{"CVE-1": "not used"}},
		{"the same image", "low", "", &next, nil},
	} {
		if got := ids(Worse(next, c.now, c.limit, c.allowed)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAllowed(t *testing.T) {
	if got, err := Allowed([]string{"CVE-1=a=b"}); err != nil || got["CVE-1"] != "a=b" {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range []string{"CVE-1", "CVE-1= ", "=why"} {
		if _, err := Allowed([]string{bad}); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
}
