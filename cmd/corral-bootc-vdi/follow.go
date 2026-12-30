package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

// runCorral runs Corral's command, which builds the template.
func runCorral(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "corral", args...)
	var said lastError
	cmd.Stdout, cmd.Stderr = os.Stdout, io.MultiWriter(os.Stderr, &said)
	err := cmd.Run()
	if err != nil && said.text() != "" {
		return errors.New(said.text())
	}
	return err
}

// lastError keeps the last line that begins with "error:". The exit status alone does
// not say why a pool has no new image.
type lastError struct{ line, last []byte }

const maxLine = 4 << 10

func (e *lastError) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			e.end()
		} else if len(e.line) < maxLine {
			e.line = append(e.line, b)
		}
	}
	return len(p), nil
}

func (e *lastError) end() {
	if len(e.line) > 6 && strings.EqualFold(string(e.line[:6]), "error:") {
		e.last = append(e.last[:0], e.line[6:]...)
	}
	e.line = e.line[:0]
}

func (e *lastError) text() string {
	e.end()
	return strings.TrimSpace(strings.ToValidUTF8(string(e.last), ""))
}

// follower gives a pool the image of a fleet.
type follower struct {
	pool, fleet, namespace, context string
	try                             time.Duration // how long a new image may take to start; 0 does not try it

	image  func(context.Context, string) (string, error)
	pools  sessions
	corral func(context.Context, ...string) error

	failed string    // the image that could not be used
	again  time.Time // when to try that one again
}

type sessions interface {
	Sessions(ctx context.Context, pool string) ([]desk.Session, []desk.Template, error)
	NoNewImage(ctx context.Context, template, reason string) error
}

// A build takes minutes and much disk, so one that failed waits before it runs again.
const retryAfter = time.Hour

// look brings the pool to the image that the fleet has now.
func (f *follower) look(ctx context.Context, now time.Time) error {
	image, err := f.image(ctx, f.fleet)
	if err != nil {
		return fmt.Errorf("fleet %s: %w", f.fleet, err)
	}
	if image == f.failed && now.Before(f.again) {
		return nil
	}
	desktops, templates, err := f.pools.Sessions(ctx, f.pool)
	if err != nil {
		return err
	}
	step, err := desk.Next(f.pool, image, desktops, templates)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, d := range desktops {
		used[d.Golden] = d.Golden != ""
	}
	if step == (desk.Step{}) {
		f.failed = ""
		return f.say(ctx, used, templates, "")
	}
	// With "=", an image can never look like another flag.
	args := []string{"vdi", "pool", "update", f.pool, "--namespace=" + f.namespace}
	if f.context != "" {
		args = append(args, "--context="+f.context)
	}
	if step.Build != "" {
		args = append(args, "--image="+step.Build)
	} else {
		args = append(args, "--from="+step.From)
	}
	if f.try > 0 {
		args = append(args, "--try="+f.try.String())
	}
	fmt.Printf("Pool %s gets %s\n", f.pool, image)
	if err := f.corral(ctx, args...); err != nil {
		if ctx.Err() != nil { // somebody stopped us, which says nothing about the image
			return ctx.Err()
		}
		f.failed, f.again = image, now.Add(retryAfter)
		err = fmt.Errorf("pool %s did not get %s completely: %w", f.pool, image, err)
		return errors.Join(err, f.say(ctx, used, templates, now.UTC().Format("2006-01-02 15:04 UTC")+": "+err.Error()))
	}
	f.failed = ""
	fmt.Printf("Pool %s has %s. A desktop that a person uses gets it when they leave\n", f.pool, image)
	return f.say(ctx, used, templates, "")
}

// say writes reason on the templates that the pool used. No reason takes it away from
// all templates of the pool: one that was replaced half way may still have it.
func (f *follower) say(ctx context.Context, used map[string]bool, templates []desk.Template, reason string) error {
	var errs []error
	for _, t := range templates {
		if used[t.VM] || reason == "" && desk.Built(f.pool, t.VM) {
			errs = append(errs, f.pools.NoNewImage(ctx, t.VM, reason))
		}
	}
	return errors.Join(errs...)
}

func followCmd(o *options) *cobra.Command {
	var fleet string
	var every, try time.Duration
	var account account
	in := inCluster{o: o}
	c := &cobra.Command{
		Use: "follow POOL", Args: cobra.ExactArgs(1),
		Example: `  corral bootc-vdi follow office --fleet office --in-cluster
  corral bootc-vdi follow office --fleet office --in-cluster --dry-run > follow.yaml
  corral bootc-vdi follow office --fleet office`,
		Short: "Give a pool with a new desktop for each session the image of a fleet",
		Long: `Give a pool with a new desktop for each session the image of a fleet.

Such desktops live for hours and do not join Flight Control. When the fleet has
another image, this has Corral build a new template from it. Free desktops are
then made again, and one that a person uses changes when they leave. If the build
fails, the pool keeps its image, and status says why.

It looks once. With --every it goes on until you stop it, and tries an image that
failed again after an hour. It uses your own account in Kubernetes, which must be
allowed to build images there, and in Flight Control: the sign-in of the flightctl
command, or --server and --token-file.

With --try 10m, Corral first starts one VM from the new image that nobody can get. If
its QEMU guest agent does not answer in that time, the pool keeps its image, as after a
build that fails. The image needs qemu-guest-agent for this, and the cluster needs room
for one more desktop. An image that starts and has no working session passes. It needs
a Corral newer than 0.10.0.

With --in-cluster it runs in the cluster instead, and goes on without you. It gets an
account of its own there, which can read the fleets and nothing else in Flight Control.
In the namespace of the pools it can run any VM and read each Secret, because that is
what a build takes. It shows all this, and asks first. The controller gets no more
rights. --dry-run prints the YAML, for example for GitOps.

Only the image counts, and not other settings of the fleet. Give each image a tag
or a digest of its own: nobody can see here that a tag has moved.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if every != 0 && every < time.Minute {
				return errors.New("--every must be a minute or more")
			}
			if try != 0 && try < time.Minute {
				return errors.New("--try must be a minute or more, for example 10m")
			}
			if in.on {
				if every == 0 {
					every = 5 * time.Minute
				}
				in.caFile = account.fc.CAFile
				return in.install(cmd, deploy.Follow{Pool: args[0], Fleet: fleet, Every: every.String(), Try: try, Mirror: in.mirror, Builder: in.builder})
			}
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			fc, err := account.config()
			if err != nil {
				return err
			}
			fleets, err := flightctl.New(fc)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			f := &follower{pool: args[0], fleet: fleet, namespace: o.namespaces[0], context: o.context, try: try,
				image: fleets.FleetImage, pools: cluster, corral: runCorral}
			for {
				err := f.look(ctx, time.Now())
				if every == 0 || ctx.Err() != nil {
					return err
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, "Error:", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(every):
				}
			}
		},
	}
	c.Flags().StringVar(&fleet, "fleet", "", "Name of the fleet in Flight Control")
	c.Flags().DurationVar(&every, "every", 0, "Look again after this time, for example 5m (default: look once, and 5m with --in-cluster)")
	c.Flags().DurationVar(&try, "try", 0, "Start one VM from a new image first, and wait this long for its guest agent, for example 10m")
	account.flags(c)
	in.flags(c)
	if err := c.MarkFlagRequired("fleet"); err != nil {
		panic(err)
	}
	return c
}

var _ sessions = (*kube.Cluster)(nil)
