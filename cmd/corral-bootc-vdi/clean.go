package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

func cleanCmd(o *options) *cobra.Command {
	var yes bool
	var account account
	c := &cobra.Command{
		Use: "clean", Args: cobra.NoArgs,
		Short: "Remove the devices of deleted desktops from Flight Control",
		Long: `Remove the devices of deleted desktops from Flight Control.

The controller finds them, and has no right to remove them. So this uses your own
account: the sign-in of the flightctl command, or --server and --token-file. It
shows the devices and asks first. Just before it removes one, it looks again
whether the VM is gone.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			say := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) } //nolint:errcheck // a terminal
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			s, err := o.report(ctx)
			if err != nil {
				return err
			}
			// Only what the controller of this cluster has found: with a
			// kubeconfig for another cluster, all desktops look deleted.
			if old := stale(s, time.Now()); old != "" {
				return errors.New(old)
			}
			if len(s.Gone) == 0 {
				say("Flight Control has no devices of deleted desktops.")
				return nil
			}
			fc, err := account.config()
			if err != nil {
				return err
			}
			admin, err := flightctl.New(fc)
			if err != nil {
				return err
			}
			for _, g := range s.Gone {
				say("%s\tpool %s\tdevice %s", g.VM, g.Pool, g.Device)
			}
			if n := unnamed(s.Gone); n > 0 {
				say("%d of them do not say which cluster they are from. If another cluster uses this Flight Control too, update its controller first: it names the devices of its desktops. Without that, its desktops can be in this list.", n)
			}
			if !yes {
				question := fmt.Sprintf("Remove these %d devices from Flight Control at %s?", len(s.Gone), fc.Server)
				if err := confirm(cmd.InOrStdin(), out, question); err != nil {
					return err
				}
			}
			removed := 0
			for _, g := range s.Gone {
				done, err := desk.Forget(ctx, cluster, admin, o.namespaces[0], g)
				if err != nil {
					return fmt.Errorf("removed %d devices. The device %s of %s stays: %w", removed, g.Device, g.VM, err)
				}
				if done {
					removed++
					record(ctx, cluster, kube.Act{Action: "DeviceRemoved", Kind: "VirtualMachine", Name: g.VM, Note: "removed device " + g.Device + " of the deleted desktop from Flight Control"})
				}
			}
			say("Removed %d devices.", removed)
			return nil
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "Do not ask")
	account.flags(c)
	return c
}

// unnamed counts the devices that do not say which cluster they are from.
func unnamed(gone []desk.Gone) int {
	n := 0
	for _, g := range gone {
		if g.Cluster == "" {
			n++
		}
	}
	return n
}
