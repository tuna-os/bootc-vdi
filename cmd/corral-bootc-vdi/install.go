package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

// image is the controller of this version. The release sets it, with a digest.
var image string

// confirm asks a person. No answer, as in a script, is a no.
func confirm(in io.Reader, out io.Writer, question string) error {
	fmt.Fprintf(out, "%s [y/N] ", question) //nolint:errcheck // a prompt
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	}
	return errors.New("nothing was changed. Answer y, or use --yes in a script")
}

// every calls look each few seconds until it is done, fails or ctx ends.
func every(ctx context.Context, pause time.Duration, look func() (bool, error)) error {
	for {
		if done, err := look(); done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

func installCmd(o *options) *cobra.Command {
	var yes, dryRun bool
	var fleets, caFile, controllerImage string
	var wait time.Duration
	c := &cobra.Command{
		Use: "install [-- FLAGS OF THE CONTROLLER]",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && cmd.ArgsLenAtDash() != 0 {
				return fmt.Errorf("unknown argument %q: flags for the controller come after --", args[0])
			}
			return nil
		},
		Short: "Install the controller in the cluster, or change how it is installed",
		Long: `Install the controller in the cluster, or change how it is installed.

It finds Flight Control in the cluster and copies its CA certificate. Then it
shows what the controller may do, and asks before it changes anything.

Pools in more than one namespace: --namespace desks,labs. A second install must
name all of them again, and also the flags after --.`,
		Example: `  corral bootc-vdi install --namespace desks
  corral bootc-vdi install --namespace desks --dry-run > bootc-vdi.yaml
  corral bootc-vdi install --namespace desks -- --parallel=5`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if controllerImage == "" {
				return errors.New("this build does not know its image: build one with the Containerfile and name it with --image")
			}
			// Flags that the controller refuses would only show in its log.
			if run := runCmd(&options{}); run.ParseFlags(args) != nil || run.Flags().NArg() > 0 {
				return fmt.Errorf("the controller does not take %q. See corral bootc-vdi run --help", args)
			}
			opts := deploy.Options{Home: o.home, Namespaces: o.namespaces, Fleets: fleets, Image: controllerImage, Args: args}
			var cluster *kube.Cluster
			if !dryRun || fleets == "" || caFile == "" {
				var err error
				if cluster, err = kube.Connect(o.context, o.namespaces[0]); err != nil {
					return err
				}
			}
			var err error
			if cluster != nil {
				if opts.Cluster, err = cluster.ID(ctx); err != nil {
					return err
				}
			}
			if opts.Fleets == "" {
				if opts.Fleets, err = cluster.FindFlightControl(ctx); err != nil {
					return err
				}
			}
			if caFile != "" {
				data, err := os.ReadFile(caFile)
				if err != nil {
					return err
				}
				opts.CA = string(data)
			} else if opts.CA, err = cluster.FlightControlCA(ctx, opts.Fleets); err != nil {
				return err
			}
			objs, err := deploy.Objects(opts)
			if err != nil {
				return err
			}
			if dryRun {
				return printYAML(cmd.OutOrStdout(), objs)
			}
			if err := cluster.HasNamespaces(ctx, append(slices.Clone(opts.Namespaces), opts.Fleets)); err != nil {
				return err
			}
			now, err := cluster.Installed(ctx)
			if err != nil {
				return err
			}
			if err := leftOver(now, opts); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "The controller runs in namespace %s, from the image\n  %s\nFlight Control is in namespace %s. The controller may do this, and no more:\n", //nolint:errcheck // a terminal
				opts.Home, opts.Image, opts.Fleets)
			for _, line := range deploy.Rights(objs) {
				fmt.Fprintln(out, "  "+line) //nolint:errcheck // a terminal
			}
			if len(args) > 0 {
				fmt.Fprintln(out, "Its flags: "+strings.Join(args, " ")) //nolint:errcheck // a terminal
			}
			if !yes {
				if err := confirm(cmd.InOrStdin(), out, "Install it?"); err != nil {
					return err
				}
			}
			before, err := cluster.ReadStatus(ctx, opts.Home)
			if err != nil {
				before = nil // the first install
			}
			if err := cluster.Apply(ctx, objs); err != nil {
				return fmt.Errorf("%w\nIt is installed in part. Run the command again after you repaired this", err)
			}
			record(ctx, cluster, kube.Act{Action: "Installed", Kind: "Deployment", Name: deploy.Name, Namespace: opts.Home, Note: "installed the controller for " + strings.Join(opts.Namespaces, ", ")})
			if wait <= 0 {
				return nil
			}
			fmt.Fprintln(out, "Waiting for its first look at the desktops") //nolint:errcheck // a terminal
			ctx, stop := context.WithTimeout(ctx, wait)
			defer stop()
			if err := every(ctx, 2*time.Second, func() (bool, error) { return cluster.Works(ctx, opts.Home, opts.Namespaces, before) }); err != nil {
				return fmt.Errorf("the controller is installed, but did not work in %s: %w\nSee kubectl -n %s logs deployment/%s", wait, err, opts.Home, deploy.Name)
			}
			fmt.Fprintln(out, "It works. Let a pool join with corral bootc-vdi join") //nolint:errcheck // a terminal
			return nil
		},
	}
	f := c.Flags()
	f.BoolVar(&yes, "yes", false, "Do not ask")
	f.BoolVar(&dryRun, "dry-run", false, "Print the YAML and change nothing")
	f.StringVar(&controllerImage, "image", image, "Image of the controller")
	f.StringVar(&fleets, "flightctl-namespace", "", "Namespace of Flight Control (default: where it is found)")
	f.StringVar(&caFile, "ca-file", "", "CA certificate of Flight Control (default: read from the cluster)")
	f.DurationVar(&wait, "wait", 3*time.Minute, "How long to wait for the controller to work. 0 does not wait")
	return c
}

// leftOver fails if an install would leave an older one behind with rights that
// nobody sees.
func leftOver(now map[string][]string, opts deploy.Options) error {
	for home, spaces := range now {
		if home != opts.Home {
			return fmt.Errorf("a controller is installed in namespace %s already: uninstall it first", home)
		}
		for _, ns := range spaces {
			if ns != opts.Fleets && !slices.Contains(opts.Namespaces, ns) {
				return fmt.Errorf("the controller works for namespace %s now: name that too with --namespace, or uninstall it first", ns)
			}
		}
	}
	return nil
}

func printYAML(out io.Writer, objs []*unstructured.Unstructured) error {
	for _, obj := range objs {
		text, err := yaml.Marshal(obj.Object)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "---\n%s", text); err != nil {
			return err
		}
	}
	return nil
}
