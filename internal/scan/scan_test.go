package scan

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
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
		{"an exception for the package", "high", "CVE-3", now, map[string]string{"CVE-1:a": "not used"}},
		{"an exception for the version", "high", "CVE-3", now, map[string]string{"CVE-1:a@1": "not used"}},
		{"an exception for another package", "high", "CVE-1 CVE-3", now, map[string]string{"CVE-1:b": "not used"}},
		{"an exception for another version", "high", "CVE-1 CVE-3", now, map[string]string{"CVE-1:a@2": "not used"}},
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
	if got, err := Allowed([]string{"CVE-1:@scope/pkg@1:2.0-1=why"}); err != nil || got["CVE-1:@scope/pkg@1:2.0-1"] != "why" {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range []string{"CVE-1", "CVE-1= ", "=why", ":a=why", "CVE-1:=why", "CVE-1:a@=why"} {
		if _, err := Allowed([]string{bad}); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestPinned(t *testing.T) {
	for _, c := range []struct {
		name, image, want string
		digests           []string
	}{
		{"the repository of the image, not the first", "reg:5000/desk:v1", "reg:5000/desk@sha256:2", []string{"other/desk@sha256:1", "reg:5000/desk@sha256:2"}},
		{"none is of this repository", "reg:5000/desk:v1", "reg:5000/desk@sha256:m", []string{"other/desk@sha256:1"}},
		{"a name of Docker Hub", "fedora:43", "fedora@sha256:1", []string{"index.docker.io/library/fedora@sha256:1"}},
		{"no digests", "reg:5000/desk", "reg:5000/desk@sha256:m", nil},
		{"a digest already", "a/b@sha256:3", "a/b@sha256:3", []string{"a/b@sha256:1"}},
	} {
		var g grypeReport
		g.Source.Target.RepoDigests, g.Source.Target.ManifestDigest = c.digests, "sha256:m"
		if got := pinned(c.image, g); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if got := pinned("a/b:v1", grypeReport{}); got != "a/b:v1" {
		t.Errorf("without any digest: %s", got)
	}
}

func TestSigner(t *testing.T) {
	var calls []string
	bad := ""
	cosign := func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == bad {
			return nil, errors.New("nothing matches")
		}
		return nil, nil
	}
	s := Signer{Identity: "me", Issuer: "https://issuer", Attestations: []string{"spdxjson"}}
	if err := s.Verify(t.Context(), cosign, "a/b@sha256:1"); err != nil {
		t.Fatal(err)
	}
	who := " --certificate-identity=me --certificate-oidc-issuer=https://issuer a/b@sha256:1"
	if want := []string{"verify" + who, "verify-attestation --type=spdxjson" + who}; !slices.Equal(calls, want) {
		t.Errorf("calls: %q", calls)
	}
	for _, bad = range []string{"verify", "verify-attestation"} {
		if err := s.Verify(t.Context(), cosign, "a/b@sha256:1"); err == nil {
			t.Errorf("%s failed, and the image passed", bad)
		}
	}
	bad = ""
	if err := s.Verify(t.Context(), cosign, "a/b:v1"); err == nil {
		t.Error("an image without a digest passed")
	}
	for _, c := range []struct {
		signer Signer
		ok     bool
	}{{Signer{}, true}, {s, true}, {Signer{Identity: "me"}, false}, {Signer{Issuer: "x"}, false}, {Signer{Attestations: []string{"spdxjson"}}, false}} {
		if err := c.signer.Check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.signer, err)
		}
	}
}

func TestFresh(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for data, ok := range map[string]bool{"2026-12-28T12:00:00Z": true, "2026-12-28T11:59:00Z": false, "": false, "B": false} {
		if err := (Report{Data: data}).Fresh(24*time.Hour, now); (err == nil) != ok {
			t.Errorf("%q: %v", data, err)
		}
	}
}
