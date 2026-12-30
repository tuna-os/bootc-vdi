package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

// lab is Flight Control and Corral, and stops where fails says.
type lab struct {
	fleet *flightctl.Fleet
	pool  kube.Pool
	did   []string
	fails string
}

func (l *lab) do(what string) error {
	l.did = append(l.did, what)
	if l.fails != "" && strings.HasPrefix(what, l.fails) {
		return errors.New("it broke")
	}
	return nil
}

func (l *lab) Fleet(context.Context, string) (flightctl.Fleet, error) {
	if l.fleet == nil {
		return flightctl.Fleet{}, flightctl.ErrNotFound
	}
	return *l.fleet, nil
}

func (l *lab) NewFleet(_ context.Context, _, image string, labels map[string]string) error {
	l.fleet = &flightctl.Fleet{Image: image, Selector: labels}
	return l.do("fleet " + image)
}

func (l *lab) creation(ephemeral bool) *creation {
	return &creation{
		pool: "office", fleet: "f", image: "r/x:1", size: 3, ephemeral: ephemeral, out: io.Discard, fleets: l,
		where: []string{"-n=desks"}, settings: []string{"--everybody=true"}, build: []string{"--mem=2G"},
		look: func(context.Context) (kube.Pool, error) { return l.pool, nil },
		corral: func(_ context.Context, args ...string) error {
			if err := l.do(strings.Join(args, " ")); err != nil {
				return err
			}
			l.pool.Known, l.pool.Ephemeral, l.pool.Desktops, l.pool.Apart, l.pool.HasGolden, l.pool.Golden = true, ephemeral, 3, 3, true, "r/x:1"
			return nil
		},
		join: func(context.Context) error {
			err := l.do("join")
			if err == nil {
				l.pool.Apart = 0
			}
			return err
		},
		follow: func(context.Context) error { return l.do("follow") },
	}
}

const newPool = "vdi pool create office --size=3 --image=r/x:1 --mem=2G --everybody=true -n=desks"

func TestCreate(t *testing.T) {
	right := map[string]string{desk.DevicePool: "office", desk.DeviceUpdates: "on"}
	there := &flightctl.Fleet{Image: "r/x:1", Selector: right}
	for name, tt := range map[string]struct {
		lab       lab
		ephemeral bool
		did       []string
		says      string
	}{
		"new":                 {did: []string{"fleet r/x:1", newPool, "join"}},
		"new, for sessions":   {ephemeral: true, did: []string{"fleet r/x:1", newPool, "follow"}},
		"the template is all": {lab: lab{fleet: there, pool: kube.Pool{HasGolden: true, Golden: "r/x:1"}}, did: []string{"vdi pool create office --size=3 --from=office-golden --everybody=true -n=desks", "join"}},
		"another template":    {lab: lab{fleet: there, pool: kube.Pool{HasGolden: true, Golden: "r/x:0"}}, says: "office-golden"},
		"half the desktops":   {lab: lab{fleet: there, pool: kube.Pool{Known: true, Desktops: 1}}, did: []string{"vdi pool scale office --size=3 -n=desks", "join"}},
		"more desktops":       {lab: lab{fleet: there, pool: kube.Pool{Known: true, Desktops: 9, Apart: 1}}, did: []string{"join"}},
		"all is done":         {lab: lab{fleet: there, pool: kube.Pool{Known: true, Desktops: 3}}},
		"the other kind":      {lab: lab{pool: kube.Pool{Known: true, Ephemeral: true}}, says: "with --ephemeral"},
		"another image":       {lab: lab{fleet: &flightctl.Fleet{Image: "r/x:7", Selector: right}}, says: "r/x:7"},
		"a wrong fleet":       {lab: lab{fleet: &flightctl.Fleet{Image: "r/x:1"}}, says: "matchLabels"},
	} {
		t.Run(name, func(t *testing.T) {
			err := tt.lab.creation(tt.ephemeral).run(t.Context())
			if (err != nil) != (tt.says != "") || err != nil && !strings.Contains(err.Error(), tt.says) {
				t.Error(err)
			}
			if !slices.Equal(tt.lab.did, tt.did) {
				t.Errorf("%q", tt.lab.did)
			}
		})
	}
}

// Wherever it stops, the next run finishes, and makes no fleet or desktop twice.
func TestCreateAgain(t *testing.T) {
	for _, stop := range []string{"vdi", "join"} {
		l := &lab{fails: stop}
		if err := l.creation(false).run(t.Context()); err == nil {
			t.Fatal("no error")
		}
		l.fails, l.did = "", nil
		if err := l.creation(false).run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(l.did, "fleet r/x:1") || stop == "join" && !slices.Equal(l.did, []string{"join"}) {
			t.Errorf("%s: %q", stop, l.did)
		}
		l.did = nil
		if err := l.creation(false).run(t.Context()); err != nil || l.did != nil {
			t.Errorf("the third run: %v %q", err, l.did)
		}
	}
}

func TestCredential(t *testing.T) {
	bin, tmp := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\nfor a; do case $a in --output-dir=*) echo key >\"${a#*=}/x.key\";; esac; done\n[ -z \"$BROKEN\" ] && echo config\n"
	if err := os.WriteFile(filepath.Join(bin, "flightctl"), []byte(script), 0o700); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMPDIR", tmp)
	for _, broken := range []string{"", "1"} {
		t.Setenv("BROKEN", broken)
		data, err := credential(t.Context(), "1d")
		if (err != nil) != (broken != "") || broken == "" && string(data) != "config\n" {
			t.Errorf("%q %v", data, err)
		}
		if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
			t.Errorf("the key is still there: %v %v", left, err)
		}
	}
}

// The flags that go on to Corral.
func TestFlagsFor(t *testing.T) {
	c := createCmd(&options{})
	if err := c.ParseFlags([]string{"--allow=a", "--allow=group:b", "--mem", "8G", "--ephemeral"}); err != nil {
		t.Fatal(err)
	}
	got := flagsFor(c, "ephemeral", "allow", "everybody", "mem", "cpu")
	if want := []string{"--ephemeral=true", "--allow=a", "--allow=group:b", "--mem=8G"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Home disks are on the storage that the admin named for the pool.
func TestHomeStorage(t *testing.T) {
	for args, want := range map[string]string{
		"":                                  "",
		"--home-size=1Gi":                   "--home-size=1Gi",
		"--storage-class=a":                 "",
		"--storage-class=a --home-size=1Gi": "--home-size=1Gi --home-storage-class=a",
		"--storage-class=a --home-size=1Gi --home-storage-class=b": "--home-size=1Gi --home-storage-class=b",
		"--home-storage-class=b":                                   "error",
	} {
		c := createCmd(&options{})
		if err := c.ParseFlags(strings.Fields(args)); err != nil {
			t.Fatal(err)
		}
		got := "error"
		if err := homeStorage(c); err == nil {
			got = strings.Join(flagsFor(c, "home-size", "home-storage-class"), " ")
		}
		if got != want {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}
