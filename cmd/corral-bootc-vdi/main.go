// corral-bootc-vdi is a Corral plugin. Its desktops join Flight Control by
// themselves, and an update waits while a person uses the desktop.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
	"github.com/tuna-os/bootc-vdi/internal/monitor"
	"github.com/tuna-os/bootc-vdi/internal/scan"
)

var version = "0.1.0"

// metadata is Corral's plugin handshake (docs/plugin-marketplace.md there).
func metadata() map[string]any {
	return map[string]any{
		"api": "corral.plugin/v1", "name": "bootc-vdi", "version": version,
		"description":       "Desktops join Flight Control, and update while nobody uses them",
		"capabilities":      []string{"cli-command"},
		"permissions":       []string{"read, start and stop pool VMs", "reserve pool VMs with Leases", "add a cloud-init disk to pool VMs and write its Secret", "mark claims with an update that waits, and restart a desktop in use after a limit that you set", "install a controller and its Roles in the cluster, when you ask for it", "approve and label devices in Flight Control", "have Corral build a pool's template from the image of a fleet with your own account, when you ask for it", "install an account and a Deployment that do this in the cluster, when you ask for it", "make a fleet in Flight Control and a pool with your own accounts, and get a credential with the flightctl command, when you ask for it", "write Events about what you change", "run the grype and cosign commands on images, when you ask for it", "delete the devices of deleted VMs with your own account, when you ask for it"},
		"supportedBackends": []string{"kubevirt"},
		"ui": map[string]any{
			"widgets":  []map[string]string{{"id": "pools", "title": "Desktop updates", "icon": "desktop", "command": "ui pools", "refresh": "30s"}},
			"sections": []map[string]string{{"id": "desktops", "title": "Desktop images", "icon": "desktop", "command": "ui desktops"}},
		},
	}
}

type options struct {
	namespaces    []string
	context, home string
	fc            flightctl.Config
}

// connect is for commands that work on the pools of one namespace.
func (o *options) connect() (*kube.Cluster, error) {
	if len(o.namespaces) != 1 {
		return nil, errors.New("name one namespace with --namespace")
	}
	return kube.Connect(o.context, o.namespaces[0])
}

// record says in an Event who changed what. The change is made, so no Event is no
// reason to fail.
func record(ctx context.Context, cluster *kube.Cluster, a kube.Act) {
	if err := cluster.Record(ctx, a); err != nil {
		fmt.Fprintln(os.Stderr, "Warning: it is done, but there is no Event about it:", err)
	}
}

func root() *cobra.Command {
	o := &options{}
	c := &cobra.Command{
		Use: "bootc-vdi", Version: version, SilenceUsage: true,
		Short: "Desktops join Flight Control, and update while nobody uses them",
	}
	f := c.PersistentFlags()
	f.StringSliceVarP(&o.namespaces, "namespace", "n", []string{"corral-vms"}, "Namespace of the pools. install and run take more than one")
	f.StringVar(&o.context, "context", os.Getenv("CORRAL_KUBE_CONTEXT"), "Kubernetes context (default: the current one)")
	f.StringVar(&o.home, "controller-namespace", "bootc-vdi", "Namespace of the controller")
	c.AddCommand(installCmd(o), uninstallCmd(o), joinCmd(o), runCmd(o), statusCmd(o), updateCmd(o), limitCmd(o), hoursCmd(o), followCmd(o), scanCmd(o), cleanCmd(o), checkCmd(o), createCmd(o), uiCmd(o))
	return c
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
desktop, lets it in and stops it again.

The template of the pool gets the same, so desktops that Corral makes later join too.
If join says that it could not, run it again after the pool grew. A template that you
use for another pool too is left alone: this one needs its own.

Run join with a new file before the credential ends: status warns 30 days before. The new one replaces the old one, and desktops
that have joined do not need it.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := os.ReadFile(config)
			if err != nil {
				return err
			}
			if len(data) == 0 {
				return fmt.Errorf("%s is empty", config)
			}
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			return joinPool(cmd.Context(), cluster, cmd.OutOrStdout(), args[0], fleet, config, data)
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

// joinPool gives the desktops of a pool the credential in data, which is from a file or
// from somewhere else.
func joinPool(ctx context.Context, cluster *kube.Cluster, out io.Writer, pool, fleet, from string, data []byte) error {
	say := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) } //nolint:errcheck // a terminal
	ends, err := flightctl.CredentialEnds(data)
	if err != nil {
		return fmt.Errorf("%s: %w", from, err)
	}
	if !ends.IsZero() && !time.Now().Before(ends) {
		return fmt.Errorf("the credential in %s ended on %s: request a new one", from, ends.Format(time.DateOnly))
	}
	names, why, err := cluster.Join(ctx, pool, fleet, data, ends)
	if err != nil && len(names) == 0 {
		return err
	}
	record(ctx, cluster, kube.Act{Action: "CredentialSet", Kind: "Pool", Name: pool, Note: fmt.Sprintf("a credential to join fleet %s for %d desktops", fleet, len(names))})
	if err != nil {
		return fmt.Errorf("%d desktops can join now, but not all: %w. Run the command again", len(names), err)
	}
	say("%d desktops can join fleet %s", len(names), fleet)
	if why != "" {
		say("Desktops that the pool gets later do not join: %s. Run this again then", why)
	}
	if ends.IsZero() {
		say("%s has no certificate in it, so nothing will say when it ends", from)
		return nil
	}
	say("New desktops can join until %s", ends.Format(time.DateOnly))
	return nil
}

func runCmd(o *options) *cobra.Command {
	var parallel int
	var drain bool
	var timeout, every time.Duration
	var listen, id string
	c := &cobra.Command{
		Use: "run", Args: cobra.NoArgs,
		Short: "Run the controller (deploy/ runs this in the cluster)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if parallel < 1 || timeout <= 0 || every <= 0 || len(o.namespaces) == 0 {
				return errors.New("--parallel, --timeout and --every must be more than 0, and --namespace not empty")
			}
			if wrong := validation.IsValidLabelValue(id); len(wrong) > 0 {
				return fmt.Errorf("--cluster %q: %s", id, wrong[0])
			}
			fleets, err := flightctl.New(o.fc)
			if err != nil {
				return err
			}
			log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
			watch := monitor.New(time.Now, o.namespaces)
			controllers := make([]*desk.Controller, 0, len(o.namespaces))
			for _, ns := range o.namespaces {
				cluster, err := kube.Connect(o.context, ns)
				if err != nil {
					return err
				}
				log := log.With("namespace", ns)
				controllers = append(controllers, &desk.Controller{
					Cluster: desk.Audited{Cluster: cluster, Log: log}, Fleets: desk.AuditedFleets{Fleets: fleets, Log: log}, Namespace: ns, ID: id, Parallel: parallel, Timeout: timeout,
					Now: time.Now, Log: log, Publish: cluster.Publisher(o.home), Drain: drain,
					Ended: func(r *desk.Report, err error) { watch.Round(ns, r, err) },
				})
			}
			klog.SetSlogLogger(log)
			election, err := o.election()
			if err != nil {
				return err
			}
			watch.Wait(election.HasLeader)
			ctx, stop := context.WithCancel(cmd.Context())
			defer stop()
			var all sync.WaitGroup
			var listening error
			if listen != "" {
				all.Go(func() {
					if listening = watch.Serve(ctx, listen); listening != nil {
						stop()
					}
				})
			}
			err = election.Run(ctx, func(ctx context.Context) {
				watch.Lead()
				log.Info("this controller works now")
				var rounds sync.WaitGroup
				for _, c := range controllers {
					rounds.Go(func() { c.Run(ctx, every) })
				}
				rounds.Wait()
			})
			stop()
			all.Wait()
			return errors.Join(listening, err)
		},
	}
	c.Flags().StringVar(&o.fc.Server, "server", os.Getenv("FLIGHTCTL_SERVER"), "Address of Flight Control, https://…")
	c.Flags().StringVar(&o.fc.CAFile, "ca-file", os.Getenv("FLIGHTCTL_CA_FILE"), "Its CA certificate (default: the system's)")
	c.Flags().StringVar(&o.fc.TokenFile, "token-file", os.Getenv("FLIGHTCTL_TOKEN_FILE"), "File with the token for it")
	c.Flags().StringVar(&id, "cluster", "", "ID of this cluster, for a Flight Control that more than one cluster uses. install sets it")
	c.Flags().IntVar(&parallel, "parallel", 2, "Desktops of a pool that may join or update at once")
	c.Flags().BoolVar(&drain, "drain", false, "Finish what has begun, and begin nothing. uninstall sets this")
	c.Flags().DurationVar(&timeout, "timeout", 45*time.Minute, "Longest time for one update")
	c.Flags().StringVar(&listen, "listen", ":9090", "Address for /healthz, /readyz and /metrics. Empty: none")
	c.Flags().DurationVar(&every, "every", 10*time.Second, "Time between two looks at the desktops")
	return c
}

func (o *options) election() (*kube.Election, error) {
	cluster, err := kube.Connect(o.context, "")
	if err != nil {
		return nil, err
	}
	return cluster.Election(o.home)
}

func (o *options) status(ctx context.Context) (map[string]kube.Status, error) {
	cluster, err := kube.Connect(o.context, "")
	if err != nil {
		return nil, err
	}
	return cluster.ReadStatus(ctx, o.home)
}

// report is the status of the one namespace that the person named.
func (o *options) report(ctx context.Context) (kube.Status, error) {
	if len(o.namespaces) != 1 {
		return kube.Status{}, errors.New("name one namespace with --namespace")
	}
	all, err := o.status(ctx)
	if err != nil {
		return kube.Status{}, err
	}
	s, ok := all[o.namespaces[0]]
	if !ok {
		return s, fmt.Errorf("%w for namespace %s", kube.ErrNoController, o.namespaces[0])
	}
	return s, s.Broken
}

// fresh lists the desktops that are made again for each session.
func (o *options) fresh(ctx context.Context) []desk.State {
	cluster, err := o.connect()
	var out []desk.State
	if err == nil {
		out, err = cluster.Fresh(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Warning: desktops that are new for each session are not in this list:", err)
	}
	return out
}

// noNewImages warns of pools that could not follow their fleet. Who may see the
// status may not always see the VMs.
func (o *options) noNewImages(ctx context.Context) {
	cluster, err := o.connect()
	var failed map[string]string
	if err == nil {
		failed, err = cluster.WithoutNewImage(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Warning: nobody knows whether a pool waits for a new image:", err)
	}
	for _, template := range slices.Sorted(maps.Keys(failed)) {
		fmt.Fprintf(os.Stderr, "Warning: template %s stays in use. %s\n", template, failed[template])
	}
}

// scans says what the last scan found in the images that desktops run.
func (o *options) scans(ctx context.Context, desktops []desk.State) {
	images := map[string]bool{}
	for _, d := range desktops {
		if d.Image != "" {
			images[d.Image] = true
		}
	}
	cluster, err := o.connect()
	var scans []scan.Summary
	if err == nil {
		scans, err = cluster.Scans(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Warning: the last scans of the images cannot be read:", err)
		return
	}
	for _, line := range scan.Say(slices.Sorted(maps.Keys(images)), scans, time.Now()) {
		fmt.Println(line)
	}
}

func statusCmd(o *options) *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use: "status", Args: cobra.NoArgs,
		Short: "Show the desktops, their image and what they wait for",
		RunE: func(cmd *cobra.Command, _ []string) error {
			o.noNewImages(cmd.Context()) // also without a controller
			fresh := o.fresh(cmd.Context())
			s, err := o.report(cmd.Context())
			alone := errors.Is(err, kube.ErrNoController) && len(fresh) > 0
			if err != nil && !alone {
				return err
			}
			s.Desktops = append(s.Desktops, fresh...)
			if asJSON {
				return json.NewEncoder(os.Stdout).Encode(s)
			}
			if old := stale(s, time.Now()); old != "" && !alone {
				fmt.Fprintln(os.Stderr, old)
			}
			for _, cred := range s.Credentials {
				if warning := cred.Warning(time.Now()); warning != "" {
					fmt.Fprintln(os.Stderr, "Warning: "+warning)
				}
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "POOL\tDESKTOP\tSTATE\tIMAGE\tDETAIL") //nolint:errcheck // Flush reports it
			for _, d := range s.Desktops {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", d.Pool, d.VM, d.State, d.Image, d.Detail) //nolint:errcheck // Flush reports it
			}
			for _, g := range s.Gone {
				fmt.Fprintf(w, "%s\t%s\tVM deleted\t\tits device %s is left: corral bootc-vdi clean\n", g.Pool, g.VM, g.Device) //nolint:errcheck // Flush reports it
			}
			if err := w.Flush(); err != nil {
				return err
			}
			o.scans(cmd.Context(), s.Desktops)
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return c
}

func updateCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use: "update-now DESKTOP", Args: cobra.ExactArgs(1),
		Short: "Update a desktop now, although a person has it. It restarts",
		RunE: func(cmd *cobra.Command, args []string) error {
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			wanted, err := cluster.UpdateNow(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			record(cmd.Context(), cluster, kube.Act{Action: "UpdateNow", Kind: "VirtualMachine", Name: args[0], Note: "update to version " + wanted + " now, although a person has it"})
			fmt.Printf("%s updates to version %s and restarts\n", args[0], wanted)
			return nil
		},
	}
}

// waits reads a limit such as 7d or 36h. 0 is none.
func waits(s string) (time.Duration, error) {
	if s == "none" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		var days int
		days, err = strconv.Atoi(n)
		d = time.Duration(days) * 24 * time.Hour
	}
	if err != nil || d < time.Hour || d > 365*24*time.Hour {
		return 0, fmt.Errorf("%q is no limit: give for example 7d or 36h, from 1h to 365d, or none", s)
	}
	return d, nil
}

func limitCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use: "limit POOL TIME|none", Args: cobra.ExactArgs(2),
		Short: "Set how long an update waits for a person, for example 7d",
		Long: `Set how long an update waits for a person, for example 7d.

Without a limit, a desktop that a person uses all the time never updates. With
one, it restarts after that time, also under them. The time begins when Corral
first tells them of the update.

Corral shows the date beside the desktop, and warns in an open console an hour, ten
minutes and a minute before. Corral 0.10.0 and older do not show it, so update
Corral first.

A new limit counts from the next update on: nobody's date comes forward or moves.
"none" also takes away the dates that people have now.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			limit, err := waits(args[1])
			if err != nil {
				return err
			}
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			n, err := cluster.Limit(cmd.Context(), args[0], limit)
			if err != nil {
				return err
			}
			record(cmd.Context(), cluster, kube.Act{Action: "LimitSet", Kind: "Pool", Name: args[0], Note: "updates wait for a person for at most: " + args[1]})
			if limit == 0 {
				fmt.Printf("Updates of the %d desktops of %s wait until their person agrees or leaves\n", n, args[0])
				return nil
			}
			fmt.Printf("Updates of the %d desktops of %s wait for a person for %s at most. Then the desktop restarts\n", n, args[0], args[1])
			return nil
		},
	}
}

func hoursCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use: "hours POOL HOURS|any", Args: cobra.ExactArgs(2),
		Short: `Set when updates of a pool may begin, for example "mon-fri 20:00-06:00 Europe/Berlin"`,
		Long: `Set when updates of a pool may begin, for example "mon-fri 20:00-06:00 Europe/Berlin".

Without hours, a desktop updates as soon as nobody uses it, also in the middle of
the day. With them, desktops that nobody uses wait. The days are those on which the
hours begin. "daily" is each day, and "any" takes the hours away.

These do not wait for the hours: a new desktop that joins, a person who says yes, and
a desktop whose limit is over. An update that began in the hours may end after them,
so let them end before people come.`,
		Example: `  corral bootc-vdi hours office "daily 20:00-06:00 Europe/Berlin"
  corral bootc-vdi hours office any`,
		RunE: func(cmd *cobra.Command, args []string) error {
			hours := strings.Join(strings.Fields(args[1]), " ")
			if hours == "any" {
				hours = ""
			} else if _, err := desk.ParseHours(hours); err != nil {
				return err
			}
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			n, err := cluster.Hours(cmd.Context(), args[0], hours)
			if err != nil {
				return err
			}
			record(cmd.Context(), cluster, kube.Act{Action: "HoursSet", Kind: "Pool", Name: args[0], Note: "updates may begin: " + cmp.Or(hours, "any time")})
			if hours == "" {
				fmt.Printf("The %d desktops of %s update at any time when nobody uses them\n", n, args[0])
				return nil
			}
			fmt.Printf("The %d desktops of %s begin to update only %s\n", n, args[0], hours)
			return nil
		},
	}
}

// uiCmd prints the documents that Corral draws on its screens.
func uiCmd(o *options) *cobra.Command {
	c := &cobra.Command{Use: "ui", Hidden: true, Short: "Print a document for Corral's screens"}
	for name, draw := range map[string]func(map[string]kube.Status, time.Time) document{"desktops": desktopsPage, "pools": poolsWidget} {
		c.AddCommand(&cobra.Command{Use: name, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			all, err := o.status(cmd.Context())
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(draw(all, time.Now()))
		}})
	}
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
