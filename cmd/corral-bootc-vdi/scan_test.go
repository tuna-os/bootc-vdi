package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
