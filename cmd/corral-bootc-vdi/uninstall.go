package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

func uninstallCmd(o *options) *cobra.Command {
	var yes, dryRun, now bool
	var wait time.Duration
	c := &cobra.Command{
		Use: "uninstall", Args: cobra.NoArgs,
		Short: "Take the controller and its rights away",
		Long: `Take the controller and its rights away, for all pools.

It leaves the desktops, who has them, and their devices in Flight Control. The
pools that follow a fleet in the cluster do so no more, and keep their image. The
controller first finishes the updates that it has begun and gives those desktops
back. That can take as long as an update. Without the controller, desktops keep the
image that they have.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			say := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) } //nolint:errcheck // a terminal
			cluster, err := kube.Connect(o.context, "")
			if err != nil {
				return err
			}
			installed, err := cluster.Installed(ctx)
			if err != nil {
				return err
			}
			pools, err := cluster.PoolsOf(ctx, o.home)
			if err != nil && !now {
				return fmt.Errorf("%w. --now removes the controller all the same", err)
			}
			followers, err := cluster.Followers(ctx, o.home)
			if err != nil {
				return err
			}
			following, err := cluster.RightsOf(ctx, deploy.FollowName)
			if err != nil {
				return err
			}
			rights, controller := installed[o.home], len(installed[o.home]) > 0 || len(pools) > 0
			if !controller && len(followers) == 0 && len(following[o.home]) == 0 {
				return fmt.Errorf("no controller is installed in namespace %s", o.home)
			}
			if controller {
				say("This removes the controller in namespace %s and its rights in %s.", o.home, strings.Join(rights, ", "))
			}
			for _, f := range followers {
				say("This removes %s, so pool %s in namespace %s follows its fleet no more.", f.Name, f.Pool, f.Namespace)
			}
			if spaces := following[o.home]; len(spaces) > 0 {
				say("It removes the account that does this, %s, and its rights in %s.", deploy.FollowName, strings.Join(spaces, ", "))
			}
			say("Desktops, claims and devices stay.")
			if dryRun {
				return nil
			}
			if !yes {
				if err := confirm(cmd.InOrStdin(), out, "Remove it?"); err != nil {
					return err
				}
			}
			ctx, stop := context.WithTimeout(ctx, wait)
			defer stop()
			if err := cluster.RemoveFollowers(ctx, o.home, followers, following[o.home]); err != nil {
				return err
			}
			if !now && len(pools) > 0 {
				if err := drain(ctx, cluster, o.home, pools, say); err != nil {
					return fmt.Errorf("the controller has not finished: %w\nIt is still there and takes no more desktops. Run uninstall again, or install to go on with updates.\nWith --now it is removed at once", err)
				}
			}
			if err := every(ctx, 2*time.Second, func() (bool, error) { return cluster.StopController(ctx, o.home) }); err != nil {
				return fmt.Errorf("stopping the controller: %w", err)
			}
			if err := cluster.Remove(ctx, o.home, rights); err != nil {
				return err
			}
			record(ctx, cluster, kube.Act{Action: "Uninstalled", Kind: "Deployment", Name: deploy.Name, Namespace: o.home, Note: "removed the controller and its rights in " + strings.Join(rights, ", ")})
			say("The controller is gone. Its namespace is still there: kubectl delete namespace %s", o.home)
			for _, ns := range rights {
				held, err := cluster.Reserved(ctx, ns)
				if err != nil {
					return err
				}
				if len(held) == 0 {
					continue
				}
				say("\nThese desktops of namespace %s stay reserved, because an update failed or was not finished:\n  %s\nTheir agent can try it again and restart. When one is good, or is deleted, give it back:",
					ns, strings.Join(held, "\n  "))
				say("  kubectl -n %s delete lease %s%s", ns, desk.LeasePrefix, held[0])
			}
			return nil
		},
	}
	f := c.Flags()
	f.BoolVar(&yes, "yes", false, "Do not ask")
	f.BoolVar(&dryRun, "dry-run", false, "Say what it would remove, and change nothing")
	f.BoolVar(&now, "now", false, "Do not wait for updates. Desktops in the middle of one stay reserved")
	f.DurationVar(&wait, "wait", time.Hour, "How long to wait for updates that have begun")
	return c
}

// drain waits until the controller holds no desktop that it could give back.
func drain(ctx context.Context, cluster *kube.Cluster, home string, pools []string, say func(string, ...any)) error {
	before, err := cluster.ReadStatus(ctx, home)
	if err != nil {
		return err
	}
	if err := cluster.Drain(ctx, home); err != nil {
		return err
	}
	var last []string
	err = every(ctx, 2*time.Second, func() (bool, error) {
		if works, err := cluster.Works(ctx, home, pools, before); err != nil || !works {
			return false, err
		}
		busy, known, err := cluster.Busy(ctx, home, pools)
		if err != nil || !known {
			return false, err
		}
		if len(busy) > 0 && !slices.Equal(busy, last) {
			say("Waiting for %s", strings.Join(busy, ", "))
		}
		last = busy
		return len(busy) == 0, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if len(last) > 0 {
		return fmt.Errorf("it still works on %s", strings.Join(last, ", "))
	}
	return errors.New("it does not answer")
}
