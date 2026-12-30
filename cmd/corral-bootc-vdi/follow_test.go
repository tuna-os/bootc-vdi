package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

type fakePool struct {
	desktops  []desk.Session
	templates []desk.Template
	notes     map[string]string
}

func (p *fakePool) Sessions(context.Context, string) ([]desk.Session, []desk.Template, error) {
	return p.desktops, p.templates, nil
}

func (p *fakePool) NoNewImage(_ context.Context, template, reason string) error {
	p.notes[template] = reason
	return nil
}

func TestFollow(t *testing.T) {
	pool := &fakePool{
		desktops:  []desk.Session{{VM: "p-1", Golden: "p-golden", MadeFrom: "p-golden", Ephemeral: true}},
		templates: []desk.Template{{VM: "p-golden", Image: "img:1"}},
		notes:     map[string]string{},
	}
	image, now := "img:1", time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	var ran []string
	var fails error
	f := &follower{pool: "p", fleet: "f", namespace: "desks", context: "lab", pools: pool,
		image:  func(context.Context, string) (string, error) { return image, nil },
		corral: func(_ context.Context, args ...string) error { ran = args; return fails }}
	look := func(after time.Duration) ([]string, error) {
		ran = nil
		err := f.look(t.Context(), now.Add(after))
		return ran, err
	}

	if got, err := look(0); got != nil || err != nil {
		t.Fatalf("nothing is new: %v, %v", got, err)
	}
	image, fails = "img:2", errors.New("no space")
	want := []string{"vdi", "pool", "update", "p", "--namespace=desks", "--context=lab", "--image=img:2"}
	if got, err := look(0); !slices.Equal(got, want) || err == nil {
		t.Fatalf("a build that fails: %v, %v", got, err)
	}
	if note := pool.notes["p-golden"]; !strings.Contains(note, "03:00 UTC") || !strings.Contains(note, "no space") {
		t.Errorf("the template says %q", note)
	}
	if got, err := look(59 * time.Minute); got != nil || err != nil {
		t.Errorf("tried again too soon: %v, %v", got, err)
	}
	image, fails = "img:3", nil
	if got, err := look(59 * time.Minute); len(got) == 0 || got[6] != "--image=img:3" || err != nil {
		t.Errorf("another image does not wait: %v, %v", got, err)
	}
	if note := pool.notes["p-golden"]; note != "" {
		t.Errorf("the template still says %q", note)
	}

	// The build ended, and the desktops did not all change.
	image, pool.templates = "img:2", append(pool.templates, desk.Template{VM: "p-golden-2", Image: "img:2"})
	if got, err := look(time.Hour); len(got) == 0 || got[6] != "--from=p-golden-2" || err != nil {
		t.Errorf("it builds twice: %v, %v", got, err)
	}

	f.try = 10 * time.Minute
	if got, err := look(2 * time.Hour); len(got) != 8 || got[7] != "--try=10m0s" || err != nil {
		t.Errorf("no try: %v, %v", got, err)
	}

	// Ctrl-C is no failure of the image.
	pool.templates = pool.templates[:1]
	ctx, stop := context.WithCancel(t.Context())
	stop()
	fails, pool.notes = errors.New("killed"), map[string]string{}
	if err := f.look(ctx, now); !errors.Is(err, context.Canceled) || len(pool.notes) != 0 {
		t.Errorf("stopped by hand: %v, %v", err, pool.notes)
	}
}

func TestFollowInClusterDryRun(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca")
	if err := os.WriteFile(ca, []byte("-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"follow", "office", "--fleet", "f", "-n", "desks", "--ca-file", ca}
	in := append(slices.Clone(base), "--in-cluster", "--dry-run", "--flightctl-namespace", "fc")
	got, err := command(t, "", append(slices.Clone(in), "--image", "i@sha256:1", "--try", "10m")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"image: i@sha256:1\n", "- --every=5m0s\n", "- --try=10m0s\n", "name: bootc-vdi-follow-desks-office\n", "kind: ServiceAccount\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, bad := range [][]string{
		in, // a build that has no image
		append(slices.Clone(in), "--image", "i", "-n", "labs"),    // two namespaces
		append(slices.Clone(in), "--image", "i", "--every", "1s"), // too often
		append(slices.Clone(in), "--image", "i", "--try", "1s"),
		append(slices.Clone(base), "--dry-run"), // it would change something here
	} {
		if _, err := command(t, "", bad...); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// Status shows why Corral stopped, and not only that it did.
func TestRunCorralSaysWhy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	for script, want := range map[string]string{
		"echo 'Error: first' >&2; echo 'error: no space (pool did not change)' >&2; echo 'exit status 1' >&2; exit 1": "no space (pool did not change)",
		"printf 'error: no newline' >&2; exit 1": "no newline",
		"echo something else >&2; exit 3":        "exit status 3",
		"echo 'error: a warning' >&2":            "",
	} {
		if err := os.WriteFile(filepath.Join(dir, "corral"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		got := ""
		if err := runCorral(t.Context()); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: %q, want %q", script, got, want)
		}
	}
}
