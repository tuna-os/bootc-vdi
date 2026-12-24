package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/bootc-vdi/deploy"
)

// command runs the plugin with these arguments and this input.
func command(t *testing.T, in string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := root()
	c.SetArgs(args)
	c.SetIn(strings.NewReader(in))
	c.SetOut(&out)
	c.SetErr(io.Discard)
	err := c.ExecuteContext(t.Context())
	return out.String(), err
}

// With all that it would look for in its flags, a dry run needs no cluster.
func TestInstallDryRun(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca")
	if err := os.WriteFile(ca, []byte("-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"install", "--dry-run", "-n", "desks,labs", "--flightctl-namespace", "fc", "--ca-file", ca}
	got, err := command(t, "", append(base, "--image", "i@sha256:1", "--", "--parallel=5")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"image: i@sha256:1\n", "- --namespace=desks,labs\n", "- --parallel=5\n", "namespace: labs\n", "kind: Deployment\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, bad := range [][]string{
		{},                                     // a build that has no image
		{"--image", "i", "stray"},              // not after --
		{"--image", "i", "--", "--paralel=5"},  // the controller has no such flag
		{"--image", "i", "--", "x"},            //
		{"--image", "i", "--", "-n", "secret"}, // rights for one namespace, work in another
		{"--image", "i", "-n", "fc"},
	} {
		if _, err := command(t, "", append(base, bad...)...); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestConfirm(t *testing.T) {
	for answer, want := range map[string]bool{"y\n": true, "Yes\n": true, "y": true, "\n": false, "": false, "no\n": false} {
		if got := confirm(strings.NewReader(answer), io.Discard, "?") == nil; got != want {
			t.Errorf("%q: %v", answer, got)
		}
	}
}

func TestLeftOver(t *testing.T) {
	opts := deploy.Options{Home: "home", Fleets: "fc", Namespaces: []string{"desks", "labs"}}
	for _, ok := range []map[string][]string{nil, {"home": {"desks", "fc"}}} {
		if err := leftOver(ok, opts); err != nil {
			t.Error(err)
		}
	}
	for _, bad := range []map[string][]string{{"home": {"desks", "fc", "old"}}, {"else": {"fc"}}} {
		if leftOver(bad, opts) == nil {
			t.Errorf("%v: no error", bad)
		}
	}
}
