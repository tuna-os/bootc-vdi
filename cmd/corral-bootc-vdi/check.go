package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/internal/desk"
	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/kube"
)

func checkCmd(o *options) *cobra.Command {
	var pool, fleet, storageClass string
	var ephemeral, asJSON bool
	var account account
	c := &cobra.Command{
		Use: "check [POOL --fleet FLEET]",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 1 || (len(args) == 1) != (fleet != "") {
				return errors.New("name a pool and its --fleet, or neither of them")
			}
			return nil
		},
		Short: "Say what is missing before a pool can work, and change nothing",
		Long: `Say what is missing before a pool can work, and change nothing.

It looks at KubeVirt, the storage, Flight Control, Corral's page and the controller.
With a pool and a fleet, it also looks whether the fleet has an image and takes the
desktops of this pool. The pool does not have to exist yet.

--ephemeral is for a pool with a new desktop for each session: it needs no controller,
and its desktops are no devices.

"unknown" means that it could not look, for example because you have no right to. It
ends with an error when something is missing, and not when something is unknown.`,
		Example: `  corral bootc-vdi check --ephemeral
  corral bootc-vdi check office --fleet office -n desks`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cluster, err := o.connect()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				pool = args[0]
			}
			ctx := cmd.Context()
			found := cluster.Requirements(ctx, storageClass)
			if !ephemeral {
				s, err := o.report(ctx)
				found = append(found, controllerCheck(s, err, o.namespaces[0], time.Now()))
			}
			found = append(found, fleetChecks(ctx, func() (fleetReader, error) {
				fc, err := account.config()
				if err != nil {
					return nil, err
				}
				return flightctl.New(fc)
			}, pool, fleet, ephemeral)...)
			return tell(cmd.OutOrStdout(), found, asJSON)
		},
	}
	f := c.Flags()
	f.StringVar(&fleet, "fleet", "", "Fleet that the pool gets its image from")
	f.StringVar(&storageClass, "storage-class", "", "Storage class of the desktops (default: the cluster's)")
	f.BoolVar(&ephemeral, "ephemeral", false, "For a pool with a new desktop for each session")
	f.BoolVar(&asJSON, "json", false, "Print JSON")
	account.flags(c)
	return c
}

func tell(out io.Writer, found []kube.Check, asJSON bool) error {
	n := 0
	for _, x := range found {
		if x.Is == kube.Missing {
			n++
		}
	}
	if asJSON {
		if err := json.NewEncoder(out).Encode(found); err != nil {
			return err
		}
	} else {
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, x := range found {
			fmt.Fprintf(w, "%s\t%s\t%s\n", x.Is, x.Name, x.Detail) //nolint:errcheck // Flush reports it
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	switch n {
	case 0:
		return nil
	case 1:
		return errors.New("one thing is missing")
	}
	return fmt.Errorf("%d things are missing", n)
}

// controllerCheck is for what report says of namespace.
func controllerCheck(s kube.Status, err error, namespace string, now time.Time) kube.Check {
	const name = "The controller"
	switch {
	case errors.Is(err, kube.ErrNoController):
		return kube.Check{Name: name, Is: kube.Missing, Detail: "it does not work for this namespace: corral bootc-vdi install --namespace " + namespace + ". Name the other namespaces of your pools too"}
	case err != nil:
		return kube.Unclear(name, err)
	}
	if old := stale(s, now); old != "" {
		return kube.Check{Name: name, Is: kube.Missing, Detail: old}
	}
	return kube.Check{Name: name, Is: kube.Good, Detail: "it looked at the desktops at " + s.Time.UTC().Format("15:04:05 UTC")}
}

type fleetReader interface {
	Fleet(ctx context.Context, fleet string) (flightctl.Fleet, error)
}

func fleetChecks(ctx context.Context, signIn func() (fleetReader, error), pool, fleet string, ephemeral bool) []kube.Check {
	const account = "Your sign-in to Flight Control"
	fleets, err := signIn()
	if err != nil {
		return []kube.Check{{Name: account, Is: kube.Missing, Detail: err.Error()}}
	}
	name, ask := "Fleet "+fleet, fleet
	if ask == "" {
		ask = "corral-bootc-vdi-check" // only to see whether we get an answer
	}
	f, err := fleets.Fleet(ctx, ask)
	if err != nil && !errors.Is(err, flightctl.ErrNotFound) {
		return []kube.Check{kube.Unclear(account, err)}
	}
	out := []kube.Check{{Name: account, Is: kube.Good, Detail: "Flight Control answers"}}
	switch {
	case fleet == "":
		return out
	case err != nil:
		return append(out, kube.Check{Name: name, Is: kube.Missing, Detail: "it is not there"})
	case f.Image == "":
		return append(out, kube.Check{Name: name, Is: kube.Missing, Detail: "it has no image: set spec.template.spec.os.image"})
	}
	if !ephemeral {
		if wrong := wrongSelector(f.Selector, pool); wrong != "" {
			return append(out, kube.Check{Name: name, Is: kube.Missing, Detail: wrong})
		}
	}
	return append(out, kube.Check{Name: name, Is: kube.Good, Detail: "it has the image " + f.Image})
}

// wrongSelector says why a fleet does not take the desktops of a pool, or takes them at
// the wrong time.
func wrongSelector(have map[string]string, pool string) string {
	var add, bad []string
	for _, l := range [][2]string{{desk.DevicePool, pool}, {desk.DeviceUpdates, "on"}} {
		if have[l[0]] != l[1] {
			add = append(add, fmt.Sprintf("%s: %q", l[0], l[1]))
		}
	}
	for key, value := range have {
		if key != desk.DevicePool && key != desk.DeviceUpdates && key != desk.DeviceSpace && key != desk.DeviceCluster {
			bad = append(bad, key+"="+value)
		}
	}
	switch {
	case len(add) > 0:
		return "set in spec.selector.matchLabels: " + strings.Join(add, ", ") + ". Without both, desktops get no updates, or get them while people work"
	case len(bad) > 0:
		return "desktops do not have these labels of its selector: " + strings.Join(bad, ", ")
	}
	return ""
}
