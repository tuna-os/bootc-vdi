package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

// creation makes a pool that updates itself. Each step looks first whether it is done.
type creation struct {
	pool, fleet, image string
	size               int
	ephemeral          bool
	where              []string // flags for Corral: the namespace and the context
	settings           []string // flags for Corral that count for each new pool
	build              []string // and those that count only for the build of its template

	out    io.Writer
	fleets interface {
		fleetReader
		NewFleet(ctx context.Context, name, image string, labels map[string]string) error
	}
	look   func(ctx context.Context) (kube.Pool, error)
	corral func(ctx context.Context, args ...string) error
	join   func(ctx context.Context) error // for desktops that people keep
	follow func(ctx context.Context) error // for the others
}

func (c *creation) say(format string, args ...any) {
	fmt.Fprintf(c.out, format+"\n", args...) //nolint:errcheck // a terminal
}

func (c *creation) run(ctx context.Context) error {
	p, err := c.look(ctx) // before the first change
	if err != nil {
		return err
	}
	if p.Known && p.Ephemeral != c.ephemeral {
		return fmt.Errorf("pool %s is there and is of the other kind: use another name, or run this %s --ephemeral", c.pool, map[bool]string{true: "with", false: "without"}[p.Ephemeral])
	}
	if err := c.makeFleet(ctx); err != nil {
		return err
	}
	if err := c.makePool(ctx, p); err != nil {
		return fmt.Errorf("%w\nRun the same command again after you repaired this: it goes on from here", err)
	}
	if c.ephemeral {
		return c.follow(ctx)
	}
	if p, err = c.look(ctx); err != nil {
		return err
	}
	if p.Apart == 0 {
		c.say("All desktops have a credential for fleet %s", c.fleet)
		return nil
	}
	return c.join(ctx)
}

func (c *creation) makeFleet(ctx context.Context) error {
	f, err := c.fleets.Fleet(ctx, c.fleet)
	switch {
	case errors.Is(err, flightctl.ErrNotFound) && c.image == "":
		return fmt.Errorf("there is no fleet %s: give the image that it should have with --image", c.fleet)
	case errors.Is(err, flightctl.ErrNotFound):
		if err := c.fleets.NewFleet(ctx, c.fleet, c.image, map[string]string{desk.DevicePool: c.pool, desk.DeviceUpdates: "on"}); err != nil {
			return fmt.Errorf("making fleet %s: %w", c.fleet, err)
		}
		c.say("Fleet %s has the image %s", c.fleet, c.image)
		return nil
	case err != nil:
		return err
	case f.Image == "":
		return fmt.Errorf("fleet %s has no image: set spec.template.spec.os.image", c.fleet)
	case c.image != "" && c.image != f.Image:
		return fmt.Errorf("fleet %s has the image %s: leave --image out to take that one, or change the fleet", c.fleet, f.Image)
	}
	if !c.ephemeral {
		if wrong := wrongSelector(f.Selector, c.pool); wrong != "" {
			return fmt.Errorf("fleet %s: %s", c.fleet, wrong)
		}
	}
	c.image = f.Image
	c.say("Fleet %s is there, with the image %s", c.fleet, c.image)
	return nil
}

func (c *creation) makePool(ctx context.Context, p kube.Pool) error {
	size := "--size=" + strconv.Itoa(c.size)
	switch {
	case p.Known && p.Desktops >= c.size:
		c.say("Pool %s is there, with %d desktops", c.pool, p.Desktops)
		return nil
	case p.Known:
		c.say("Pool %s has %d of %d desktops", c.pool, p.Desktops, c.size)
		return c.corral(ctx, slices.Concat([]string{"vdi", "pool", "scale", c.pool, size}, c.where)...)
	case p.HasGolden && p.Golden != c.image:
		return fmt.Errorf("the VM %s is there, and has the image %q instead of %s: delete it if you do not need it", kube.GoldenOf(c.pool), p.Golden, c.image)
	case p.HasGolden:
		c.say("The template %s is there", kube.GoldenOf(c.pool))
		return c.corral(ctx, slices.Concat([]string{"vdi", "pool", "create", c.pool, size, "--from=" + kube.GoldenOf(c.pool)}, c.settings, c.where)...)
	}
	return c.corral(ctx, slices.Concat([]string{"vdi", "pool", "create", c.pool, size, "--image=" + c.image}, c.build, c.settings, c.where)...)
}

// credential gets one from the flightctl command. That writes a key to the disk, so it
// does so in a folder that only this user can read, and that is gone afterwards.
func credential(ctx context.Context, lasts string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "bootc-vdi-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // nothing to do about it
	cmd := exec.CommandContext(ctx, "flightctl", "certificate", "request", "--expiration="+lasts, "--output-dir="+dir)
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err == nil && len(data) == 0 {
		err = errors.New("it said nothing")
	}
	if err != nil {
		return nil, fmt.Errorf("flightctl certificate request: %w", err)
	}
	return data, nil
}

// flagsFor are the flags of Corral that were given here, with the same names.
func flagsFor(c *cobra.Command, names ...string) []string {
	var out []string
	for _, name := range names {
		f := c.Flags().Lookup(name)
		if list, err := c.Flags().GetStringArray(name); err == nil {
			for _, one := range list {
				out = append(out, "--"+name+"="+one)
			}
		} else if f.Changed {
			out = append(out, "--"+name+"="+f.Value.String())
		}
	}
	return out
}

func createCmd(o *options) *cobra.Command {
	var lasts, mirror string
	var skip bool
	n := &creation{corral: runCorral}
	in := inCluster{o: o, on: true}
	c := &cobra.Command{
		Use: "create POOL", Args: cobra.ExactArgs(1),
		Short: "Make a pool that updates itself: the fleet, the desktops and what joins them",
		Long: `Make a pool that updates itself: the fleet, the desktops and what joins them.

It makes the fleet if there is none, and has Corral build the template and clone the
desktops. With --ephemeral, each session gets a new desktop, and it installs what gives
the pool the image of the fleet. Without, people keep their desktops: it gets a
credential with the flightctl command, and the desktops join.

First it looks what is missing, as check does. If it stops half way, run the same
command again: it goes on, and makes nothing twice. It never changes a fleet that is
there. To change the image later, change the fleet.

It uses your own accounts: in Kubernetes, and in Flight Control the sign-in of the
flightctl command.`,
		Example: `  corral bootc-vdi create office --image registry.example.com/desktop:1 --size 25 \
    --ephemeral --accounts --home-size 20Gi --allow group:office
  corral bootc-vdi create devs --image registry.example.com/devs:1 --size 10 --allow group:devs`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			n.pool, n.out = args[0], cmd.OutOrStdout()
			n.fleet = cmp.Or(n.fleet, n.pool)
			if n.size < 1 {
				return errors.New("--size must be 1 or more")
			}
			life, err := waits(lasts)
			if err != nil || life == 0 {
				return fmt.Errorf("--expiration %q: give for example 365d", lasts)
			}
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			var account account
			fc, err := account.config()
			if err != nil {
				return err
			}
			fleets, err := flightctl.New(fc)
			if err != nil {
				return err
			}
			storage, err := cmd.Flags().GetString("storage-class")
			if err != nil {
				return err
			}
			if !skip {
				if err := n.ready(ctx, o, cluster, storage); err != nil {
					return err
				}
			}
			// Before anything is built.
			if _, err := readCA(in.registryCA); err != nil {
				return err
			}
			for name, value := range map[string]string{deploy.EnvMirror: mirror, deploy.EnvBuilder: in.builder, deploy.EnvCA: in.registryCA} {
				if value != "" {
					if err := os.Setenv(name, value); err != nil {
						return err
					}
				}
			}
			n.fleets = fleets
			n.where = []string{"--namespace=" + o.namespaces[0]}
			if o.context != "" {
				n.where = append(n.where, "--context="+o.context)
			}
			if err := homeStorage(cmd); err != nil {
				return err
			}
			n.settings = flagsFor(cmd, "ephemeral", "accounts", "home-size", "home-storage-class", "allow", "everybody")
			n.build = flagsFor(cmd, "disk", "mem", "cpu", "storage-class", "ssh-key")
			n.look = func(ctx context.Context) (kube.Pool, error) { return cluster.Pool(ctx, n.pool, n.fleet) }
			n.follow = func(context.Context) error {
				in.mirror = mirror
				return in.install(cmd, deploy.Follow{Pool: n.pool, Fleet: n.fleet, Every: (5 * time.Minute).String(), Mirror: mirror, Builder: in.builder})
			}
			n.join = func(ctx context.Context) error {
				data, err := credential(ctx, lasts)
				if err != nil {
					return fmt.Errorf("%w\nRun the same command again after you repaired this: only this step is left", err)
				}
				return joinPool(ctx, cluster, n.out, n.pool, n.fleet, "the credential", data)
			}
			return n.run(ctx)
		},
	}
	f := c.Flags()
	f.StringVar(&n.image, "image", "", "Bootc image of the desktops (default: the one of the fleet)")
	f.IntVar(&n.size, "size", 1, "Number of desktops")
	f.StringVar(&n.fleet, "fleet", "", "Name of the fleet (default: that of the pool)")
	f.BoolVar(&n.ephemeral, "ephemeral", false, "Each session gets a new desktop")
	f.Bool("accounts", false, "With --ephemeral: sign each person in with an account of their own")
	f.String("home-size", "", "Give each person a home disk of this size, such as 20Gi")
	f.StringArray("allow", nil, "Who may use the pool: a login or group:NAME; give it once for each")
	f.Bool("everybody", false, "Open the pool to everybody who signs in")
	f.String("disk", "", "Disk of each desktop, such as 80Gi (default: Corral's)")
	f.String("mem", "", "Memory of each desktop, such as 8G (default: Corral's)")
	f.Int("cpu", 0, "CPUs of each desktop (default: Corral's)")
	f.String("storage-class", "", "Storage class of the disks (default: the cluster's)")
	f.String("home-storage-class", "", "Storage class of the home disks (default: that of --storage-class)")
	f.String("ssh-key", "", "SSH public key for the desktops (default: ~/.ssh/*.pub)")
	f.StringVar(&lasts, "expiration", "365d", "How long new desktops can join with the credential")
	f.StringVar(&mirror, "registry-mirror", "", "Host and port of a mirror of ghcr.io for the builds")
	f.StringVar(&in.builder, "builder-image", "", builderHelp)
	f.StringVar(&in.registryCA, "registry-ca", "", registryCAHelp)
	f.BoolVar(&skip, "skip-check", false, "Begin although something is missing")
	f.BoolVar(&in.yes, "yes", false, "Do not ask before it installs something with rights in the cluster")
	f.StringVar(&in.image, "follow-image", followImage, "With --ephemeral: the image that follows the fleet")
	f.StringVar(&in.fleets, "flightctl-namespace", "", "Namespace of Flight Control (default: where it is found)")
	f.DurationVar(&in.wait, "wait", 3*time.Minute, "With --ephemeral: how long to wait until that runs. 0 does not wait")
	c.MarkFlagsOneRequired("allow", "everybody")
	c.MarkFlagsMutuallyExclusive("allow", "everybody")
	return c
}

// homeStorage puts home disks on the storage of the desktops, if nobody named another.
// The default of the cluster can be one without snapshots, and so without a backup.
func homeStorage(cmd *cobra.Command) error {
	f := cmd.Flags()
	if f.Changed("home-storage-class") && !f.Changed("home-size") {
		return errors.New("--home-storage-class needs --home-size")
	}
	if f.Changed("home-storage-class") || !f.Changed("home-size") || !f.Changed("storage-class") {
		return nil
	}
	return f.Set("home-storage-class", f.Lookup("storage-class").Value.String())
}

// ready stops before the first change when something is missing.
func (c *creation) ready(ctx context.Context, o *options, cluster *kube.Cluster, storage string) error {
	found := cluster.Requirements(ctx, storage)
	if !c.ephemeral {
		s, err := o.report(ctx)
		found = append(found, controllerCheck(s, err, o.namespaces[0], time.Now()))
	}
	if err := tell(c.out, found, false); err != nil {
		return fmt.Errorf("%w. Nothing was changed. --skip-check begins all the same", err)
	}
	return nil
}
