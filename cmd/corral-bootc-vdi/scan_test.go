package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/scan"
)

// fakeGrype finds the vulnerability with the name of the image, and knows centos only.
func fakeGrype(_ context.Context, args ...string) ([]byte, error) {
	if args[0] == "db" {
		if args[2] == "--distro=centos:9" {
			return []byte(`[{}]`), nil
		}
		return nil, errors.New("not there")
	}
	system, id, _ := strings.Cut(strings.TrimPrefix(args[0], "registry:"), "/")
	match := ""
	if id != "clean" {
		match = `{"vulnerability":{"id":"` + id + `","severity":"High","fix":{"state":"fixed","versions":["2"]}},"artifact":{"name":"a","type":"rpm"}}`
	}
	return nil, os.WriteFile(strings.TrimPrefix(args[2], "--file="), []byte(`{"matches":[`+match+`],"distro":{"name":"`+system+`","version":"9"}}`), 0o600)
}

func TestScan(t *testing.T) {
	for _, c := range []struct {
		name, image, than, err string
		allow                  map[string]string
	}{
		{name: "clean", image: "centos/clean"},
		{name: "a hole", image: "centos/CVE-1", err: "1 vulnerabilities"},
		{name: "a hole that people have today", image: "centos/CVE-1", than: "centos/CVE-1"},
		{name: "a new hole", image: "centos/CVE-1", than: "centos/CVE-2", err: "are not in centos/CVE-2"},
		{name: "an exception", image: "centos/CVE-1", allow: map[string]string{"CVE-1": "not used"}},
		{name: "no data", image: "other/clean", err: "does not mean that nothing is there"},
		{name: "no data, also today", image: "other/clean", than: "other/clean", err: "does not mean that nothing is there"},
		{name: "no data, allowed", image: "other/clean", allow: map[string]string{scan.NoData: "too new"}},
		{name: "no data, allowed, with a hole", image: "other/CVE-1", allow: map[string]string{scan.NoData: "too new"}, err: "1 vulnerabilities"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			saved := ""
			report := filepath.Join(t.TempDir(), "r.json")
			err := scanner{grype: fakeGrype, out: &out, limit: "high", allow: c.allow, report: report, save: func(_ context.Context, r scan.Report) error { saved = r.System; return nil }}.check(t.Context(), c.image, c.than)
			if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("error %v, want %q\n%s", err, c.err, &out)
			}
			if data, err := os.ReadFile(report); err != nil || !strings.Contains(string(data), `"system"`) {
				t.Errorf("the report is missing: %v", err)
			}
			if saved == "" {
				t.Error("the result is not saved")
			}
		})
	}
}

// The signature must be of the digest that was scanned, and a bad one stops the image.
func TestScanSigner(t *testing.T) {
	grype := func(ctx context.Context, args ...string) ([]byte, error) {
		if args[0] == "db" {
			return []byte(`[{}]`), nil
		}
		return nil, os.WriteFile(strings.TrimPrefix(args[2], "--file="), []byte(`{"source":{"target":{"repoDigests":["other/desk@sha256:1","reg/desk@sha256:2"]}},"distro":{"name":"centos","version":"9"}}`), 0o600)
	}
	for _, bad := range []error{nil, errors.New("no signatures found")} {
		var out bytes.Buffer
		image := ""
		cosign := func(_ context.Context, args ...string) ([]byte, error) {
			image = args[len(args)-1]
			if !slices.Contains(args, "--trusted-root=keys.json") {
				t.Errorf("cosign gets no keys: %q", args)
			}
			return nil, bad
		}
		s := scanner{grype: grype, cosign: cosign, out: &out, limit: "high", signer: scan.Signer{Identity: "me", Issuer: "x", TrustedRoot: "keys.json"}}
		err := s.check(t.Context(), "reg/desk:v1", "")
		if (err == nil) != (bad == nil) || strings.Contains(out.String(), "Signed by me") != (bad == nil) {
			t.Errorf("cosign says %v: %v\n%s", bad, err, &out)
		}
		if image != "reg/desk@sha256:2" {
			t.Errorf("cosign looked at %s", image)
		}
	}
	for _, args := range [][]string{{"--signer-identity=", "--signer-issuer="}, {"--signer-identity=me"}, {"--attestation=spdxjson"}, {"--trusted-root=keys.json"}} {
		c := root()
		c.SetArgs(append([]string{"scan", "reg/desk:v1"}, args...))
		c.SetOut(&bytes.Buffer{})
		c.SetErr(&bytes.Buffer{})
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "--signer-") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

func TestGrypeData(t *testing.T) {
	env, limit, err := grypeData("/db", "14d")
	if want := "GRYPE_DB_CACHE_DIR=/db GRYPE_DB_AUTO_UPDATE=false GRYPE_DB_VALIDATE_AGE=true GRYPE_DB_MAX_ALLOWED_BUILT_AGE=336h0m0s"; err != nil || limit != 14*24*time.Hour || strings.Join(env, " ") != want {
		t.Errorf("%q, %v, %v", env, limit, err)
	}
	if env, limit, err := grypeData("", ""); len(env) != 0 || limit != 0 || err != nil {
		t.Errorf("without the flags: %q, %v, %v", env, limit, err)
	}
	for _, bad := range []string{"none", "soon", "-1h"} {
		if _, _, err := grypeData("", bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
	s := scanner{grype: fakeGrype, out: &bytes.Buffer{}, limit: "high", maxAge: time.Hour}
	if err := s.check(t.Context(), "centos/clean", ""); err == nil || !strings.Contains(err.Error(), "how old") {
		t.Errorf("data without a date: %v", err)
	}
}
