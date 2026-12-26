package main

import (
	"context"
	"errors"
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

	// Ctrl-C is no failure of the image.
	pool.templates = pool.templates[:1]
	ctx, stop := context.WithCancel(t.Context())
	stop()
	fails, pool.notes = errors.New("killed"), map[string]string{}
	if err := f.look(ctx, now); !errors.Is(err, context.Canceled) || len(pool.notes) != 0 {
		t.Errorf("stopped by hand: %v, %v", err, pool.notes)
	}
}
