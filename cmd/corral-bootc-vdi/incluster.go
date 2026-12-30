package main

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/deploy"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

// followImage has this plugin with Corral and kubectl. The release sets it, with a
// digest.
var followImage string

const builderHelp = "Image of the VM that makes the disks, if the cluster cannot get Corral's, quay.io/containerdisks/fedora"

const registryCAHelp = "PEM file with the CA of your registry, which the VM that makes the disks then trusts. A --registry-mirror must then have TLS"

// readCA reads such a file. The certificates get into the cluster where others read
// them, so it must have nothing else, such as a private key.
func readCA(file string) (string, error) {
	if file == "" {
		return "", nil
	}
	rest, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var out []byte
	for {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return "", fmt.Errorf("%s has a %s. It may have certificates only", file, block.Type)
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes})...)
	}
	if len(out) == 0 {
		return "", fmt.Errorf("no certificate in %s", file)
	}
	// Kubernetes keeps it in an annotation, and those have 256 KiB together.
	if len(out) > 128<<10 {
		return "", fmt.Errorf("%s is too big: give the CA of your registry only", file)
	}
	return string(out), nil
}

// inCluster has the flags of follow that are for --in-cluster.
type inCluster struct {
	o                             *options
	on, dryRun, yes               bool
	image, fleets, mirror, caFile string
	builder, registryCA           string
	wait                          time.Duration
}

func (in *inCluster) flags(c *cobra.Command) {
	f := c.Flags()
	f.BoolVar(&in.on, "in-cluster", false, "Install what follows the fleet in the cluster, instead of doing it here")
	f.BoolVar(&in.dryRun, "dry-run", false, "With --in-cluster: print the YAML and change nothing")
	f.BoolVar(&in.yes, "yes", false, "With --in-cluster: do not ask")
	f.StringVar(&in.image, "image", followImage, "With --in-cluster: the image that runs there")
	f.StringVar(&in.fleets, "flightctl-namespace", "", "With --in-cluster: namespace of Flight Control (default: where it is found)")
	f.StringVar(&in.mirror, "registry-mirror", "", "With --in-cluster: host and port of a mirror of ghcr.io for the builds")
	f.StringVar(&in.builder, "builder-image", "", builderHelp+" (with --in-cluster)")
	f.StringVar(&in.registryCA, "registry-ca", "", registryCAHelp+" (with --in-cluster)")
	f.DurationVar(&in.wait, "wait", 3*time.Minute, "With --in-cluster: how long to wait until it runs. 0 does not wait")
	c.MarkFlagsMutuallyExclusive("in-cluster", "server")
	c.MarkFlagsMutuallyExclusive("in-cluster", "flightctl-config")
	// The usual check says nothing about a flag that has no use here.
	c.PreRunE = func(cmd *cobra.Command, _ []string) error {
		for _, name := range []string{"dry-run", "yes", "image", "flightctl-namespace", "registry-mirror", "builder-image", "registry-ca", "wait"} {
			if !in.on && cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s is only for --in-cluster", name)
			}
		}
		return nil
	}
}

func (in *inCluster) install(cmd *cobra.Command, f deploy.Follow) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	if in.image == "" {
		return errors.New("this build does not know its image: build one with Containerfile.follow and name it with --image")
	}
	if len(in.o.namespaces) != 1 {
		return errors.New("name one namespace with --namespace")
	}
	var err error
	if f.RegistryCA, err = readCA(in.registryCA); err != nil {
		return err
	}
	opts := deploy.Options{Home: in.o.home, Namespaces: in.o.namespaces, Fleets: in.fleets, Image: in.image}
	var cluster *kube.Cluster
	if !in.dryRun || opts.Fleets == "" || in.caFile == "" {
		if cluster, err = in.o.connect(); err != nil {
			return err
		}
	}
	if opts.Fleets == "" {
		if opts.Fleets, err = cluster.FindFlightControl(ctx); err != nil {
			return err
		}
	}
	if in.caFile != "" {
		data, err := os.ReadFile(in.caFile)
		if err != nil {
			return err
		}
		opts.CA = string(data)
	} else if opts.CA, err = cluster.FlightControlCA(ctx, opts.Fleets); err != nil {
		return err
	}
	objs, err := deploy.FollowObjects(opts, f)
	if err != nil {
		return err
	}
	if in.dryRun {
		return printYAML(out, objs)
	}
	if err := cluster.HasNamespaces(ctx, []string{opts.Namespaces[0], opts.Fleets}); err != nil {
		return err
	}
	name := f.Deployment(opts.Namespaces[0])
	fmt.Fprintf(out, "%s runs in namespace %s, from the image\n  %s\nIt gives pool %s the image of fleet %s, and looks every %s. Its account may do this, and no more:\n", //nolint:errcheck // a terminal
		name, opts.Home, opts.Image, f.Pool, f.Fleet, f.Every)
	for _, line := range deploy.Rights(objs) {
		fmt.Fprintln(out, "  "+line) //nolint:errcheck // a terminal
	}
	fmt.Fprintf(out, "So who has this account can run any VM and Pod in namespace %s, and read its Secrets.\n", opts.Namespaces[0]) //nolint:errcheck // a terminal
	if !in.yes {
		if err := confirm(cmd.InOrStdin(), out, "Install it?"); err != nil {
			return err
		}
	}
	if err := cluster.Apply(ctx, objs); err != nil {
		return fmt.Errorf("%w\nIt is installed in part. Run the command again after you repaired this", err)
	}
	record(ctx, cluster, kube.Act{Action: "Installed", Kind: "Deployment", Name: name, Namespace: opts.Home, Note: "pool " + f.Pool + " follows fleet " + f.Fleet})
	if in.wait > 0 {
		ctx, stop := context.WithTimeout(ctx, in.wait)
		defer stop()
		if err := every(ctx, 2*time.Second, func() (bool, error) { return cluster.Runs(ctx, opts.Home, name) }); err != nil {
			return fmt.Errorf("it is installed, but did not run in %s: %w\nSee kubectl -n %s describe deployment/%s", in.wait, err, opts.Home, name)
		}
	}
	fmt.Fprintf(out, "Installed. What it does: kubectl -n %s logs deployment/%s\nTo end it for this pool: kubectl -n %[1]s delete deployment/%[2]s\ncorral bootc-vdi uninstall removes it with its account, and the controller\n", opts.Home, name) //nolint:errcheck // a terminal
	return nil
}
