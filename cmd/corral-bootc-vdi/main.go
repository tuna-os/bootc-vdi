// corral-bootc-vdi is a Corral plugin. Its desktops join Flight Control by
// themselves, and an update waits while a person uses the desktop.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

var version = "0.1.0"

// metadata is Corral's plugin handshake (docs/plugin-marketplace.md there).
func metadata() map[string]any {
	return map[string]any{
		"api": "corral.plugin/v1", "name": "bootc-vdi", "version": version,
		"description":       "Desktops join Flight Control, and update while nobody uses them",
		"capabilities":      []string{"cli-command"},
		"permissions":       []string{"read, start and stop pool VMs", "reserve pool VMs with Leases", "add a cloud-init disk to pool VMs and write its Secret", "approve and label devices in Flight Control"},
		"supportedBackends": []string{"kubevirt"},
	}
}

type options struct {
	namespace, context string
	fc                 flightctl.Config
}

func (o options) controller(log *slog.Logger) (*desk.Controller, *kube.Cluster, error) {
	cluster, err := kube.Connect(o.context, o.namespace)
	if err != nil {
		return nil, nil, err
	}
	fleets, err := flightctl.New(o.fc)
	if err != nil {
		return nil, nil, err
	}
	return &desk.Controller{Cluster: cluster, Fleets: fleets, Namespace: o.namespace, Now: time.Now, Log: log}, cluster, nil
}

func root() *cobra.Command {
	o := &options{}
	c := &cobra.Command{
		Use: "bootc-vdi", Version: version, SilenceUsage: true,
		Short: "Desktops join Flight Control, and update while nobody uses them",
	}
	f := c.PersistentFlags()
	f.StringVarP(&o.namespace, "namespace", "n", "corral-vms", "Namespace of the pools")
	f.StringVar(&o.context, "context", os.Getenv("CORRAL_KUBE_CONTEXT"), "Kubernetes context (default: the current one)")
	c.AddCommand(joinCmd(o), runCmd(o), statusCmd(o), updateCmd(o))
	return c
}

func (o *options) serviceFlags(c *cobra.Command) {
	c.Flags().StringVar(&o.fc.Server, "server", os.Getenv("FLIGHTCTL_SERVER"), "Address of Flight Control, https://…")
	c.Flags().StringVar(&o.fc.CAFile, "ca-file", os.Getenv("FLIGHTCTL_CA_FILE"), "Its CA certificate (default: the system's)")
	c.Flags().StringVar(&o.fc.TokenFile, "token-file", os.Getenv("FLIGHTCTL_TOKEN_FILE"), "File with the token for it")
}

func joinCmd(o *options) *cobra.Command {
	var fleet, config string
	c := &cobra.Command{
		Use: "join POOL", Args: cobra.ExactArgs(1),
		Short: "Prepare a pool's desktops to join a fleet",
		Long: `Prepare a pool's desktops to join a fleet.

First get the agent's configuration from Flight Control:

  flightctl certificate request --expiration 365d > agent.yaml

join puts it into a Secret and adds it to each desktop as a cloud-init disk. The
image needs the agent and cloud-init. The controller then starts each free
desktop, lets it in and stops it again. Run join again after the pool grew.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := os.ReadFile(config)
			if err != nil {
				return err
			}
			if len(data) == 0 {
				return fmt.Errorf("%s is empty", config)
			}
			cluster, err := kube.Connect(o.context, o.namespace)
			if err != nil {
				return err
			}
			names, err := cluster.Join(cmd.Context(), args[0], fleet, data)
			if err != nil {
				return err
			}
			fmt.Printf("%d desktops can join fleet %s\n", len(names), fleet)
			return nil
		},
	}
	c.Flags().StringVar(&fleet, "fleet", "", "Name of the fleet in Flight Control")
	c.Flags().StringVar(&config, "agent-config", "", "File from `flightctl certificate request`")
	for _, name := range []string{"fleet", "agent-config"} {
		if err := c.MarkFlagRequired(name); err != nil {
			panic(err)
		}
	}
	return c
}

func runCmd(o *options) *cobra.Command {
	var parallel int
	var timeout, every time.Duration
	c := &cobra.Command{
		Use: "run", Args: cobra.NoArgs,
		Short: "Run the controller (deploy/ runs this in the cluster)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if parallel < 1 || timeout <= 0 || every <= 0 {
				return errors.New("--parallel, --timeout and --every must be more than 0")
			}
			controller, _, err := o.controller(slog.New(slog.NewTextHandler(os.Stderr, nil)))
			if err != nil {
				return err
			}
			controller.Parallel, controller.Timeout = parallel, timeout
			return controller.Run(cmd.Context(), every)
		},
	}
	o.serviceFlags(c)
	c.Flags().IntVar(&parallel, "parallel", 2, "Desktops of a pool that may join or update at once")
	c.Flags().DurationVar(&timeout, "timeout", 45*time.Minute, "Longest time for one update")
	c.Flags().DurationVar(&every, "every", 10*time.Second, "Time between two looks at the desktops")
	return c
}

func statusCmd(o *options) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use: "status", Args: cobra.NoArgs,
		Short: "Show the desktops, their image and what they wait for",
		RunE: func(cmd *cobra.Command, _ []string) error {
			controller, _, err := o.controller(slog.New(slog.DiscardHandler))
			if err != nil {
				return err
			}
			states, err := controller.Observe(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(os.Stdout).Encode(states)
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "POOL\tDESKTOP\tSTATE\tIMAGE\tDETAIL") //nolint:errcheck // Flush reports it
			for _, s := range states {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.Pool, s.VM, s.State, s.Image, s.Detail) //nolint:errcheck // Flush reports it
			}
			return w.Flush()
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	o.serviceFlags(c)
	return c
}

func updateCmd(o *options) *cobra.Command {
	c := &cobra.Command{
		Use: "update-now DESKTOP", Args: cobra.ExactArgs(1),
		Short: "Update a desktop now, although a person has it. It restarts",
		RunE: func(cmd *cobra.Command, args []string) error {
			controller, cluster, err := o.controller(slog.New(slog.DiscardHandler))
			if err != nil {
				return err
			}
			fleet, err := cluster.FleetOf(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			wanted, err := controller.Fleets.FleetVersion(cmd.Context(), fleet)
			if err != nil {
				return err
			}
			if err := cluster.UpdateNow(cmd.Context(), args[0], wanted); err != nil {
				return err
			}
			fmt.Printf("%s updates to version %s and restarts\n", args[0], wanted)
			return nil
		},
	}
	o.serviceFlags(c)
	return c
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--corral-plugin-metadata" {
		if err := json.NewEncoder(os.Stdout).Encode(metadata()); err != nil {
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := root().ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(1)
	}
}
