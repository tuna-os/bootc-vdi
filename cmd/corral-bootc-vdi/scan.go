package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
	"github.com/tuna-os/bootc-vdi/internal/scan"
)

// tool runs a command that the admin has to install, with more variables such as A=b.
func tool(name, home string, env ...string) scan.Grype {
	return func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // grype or cosign
		cmd.Env = append(os.Environ(), env...)
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("this needs the %s command: %s", name, home)
		}
		if err != nil {
			err = fmt.Errorf("%w\n%s", err, strings.TrimSpace(errs.String()))
		}
		return out.Bytes(), err
	}
}

// scanner decides whether an image may go to people.
type scanner struct {
	grype  scan.Grype
	cosign scan.Grype
	signer scan.Signer
	out    io.Writer
	limit  string
	maxAge time.Duration // of the data. 0 leaves it to grype
	allow  map[string]string
	report string
	save   func(context.Context, scan.Report) error // may be nil
}

func (s scanner) check(ctx context.Context, image, than string) error {
	say := func(format string, args ...any) { fmt.Fprintf(s.out, format+"\n", args...) } //nolint:errcheck // a terminal
	next, err := s.grype.Image(ctx, image)
	if err != nil {
		return err
	}
	if s.report != "" {
		data, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(s.report, append(data, '\n'), 0o600); err != nil {
			return err
		}
	}
	if s.save != nil { // also if the image fails: people may run it already
		if err := s.save(ctx, next); err != nil {
			return err
		}
	}
	say("%s\nSystem %s, scanned %s with data from %s", next.Image, next.System, next.Scanned, next.Data)
	if s.maxAge > 0 {
		if err := next.Fresh(s.maxAge, time.Now()); err != nil {
			return err
		}
	}
	if s.signer.Identity != "" {
		if err := s.signer.Verify(ctx, s.cosign, next.Image); err != nil {
			return err
		}
		say("Signed by %s", s.signer.Identity)
		if len(s.signer.Attestations) > 0 {
			say("Attested by the same: %s", strings.Join(s.signer.Attestations, ", "))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.allow)) {
		say("Allowed: %s, because %s", id, s.allow[id])
	}
	if !next.Known {
		say("Grype does not know this system: %s", next.Why)
	}
	if !next.Known && s.allow[scan.NoData] == "" {
		return fmt.Errorf("%w: it could find nothing in %q, which does not mean that nothing is there. To go on all the same: --allow '%s=why'", scan.ErrNoData, next.System, scan.NoData)
	}
	if next.Ended {
		say("WARNING: %s gets no updates any more, so new vulnerabilities in it can be missing here", next.System)
	}
	var now *scan.Report
	if than != "" {
		r, err := s.grype.Image(ctx, than)
		if err != nil {
			return err
		}
		if !r.Known && next.Known {
			say("Grype has no data for the system of %s, so all that is in the new image counts as new", r.Image)
		}
		now = &r
	}
	worse := scan.Worse(next, now, s.limit, s.allow)
	if next.Unfixed > 0 {
		today := ""
		if now != nil {
			today = fmt.Sprintf(" (%d in the image of today)", now.Unfixed)
		}
		say("%d serious ones have no fix yet%s, and do not count", next.Unfixed, today)
	}
	if len(worse) == 0 {
		say("Good: nothing that reaches %q and has a fix%s. In the fleet, use the name with the digest", s.limit, map[bool]string{true: " is new"}[now != nil])
		return nil
	}
	w := tabwriter.NewWriter(s.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSEVERITY\tPACKAGE\tVERSION\tFIXED IN\tFILE") //nolint:errcheck // Flush reports it
	for _, f := range worse {
		severity := f.Severity
		if f.Exploited {
			severity += ", used in attacks"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", f.ID, severity, f.Package, f.Version, f.Fix, f.Path) //nolint:errcheck // Flush reports it
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return fmt.Errorf("%s has %d vulnerabilities that reach %q and have a fix%s. To let one through: --allow 'ID:PACKAGE=why'",
		image, len(worse), s.limit, map[bool]string{true: ", and are not in " + than}[now != nil])
}

// grypeData has the variables that make grype use a folder and a limit for the age.
func grypeData(dir, age string) (env []string, limit time.Duration, err error) {
	if dir != "" {
		env = append(env, "GRYPE_DB_CACHE_DIR="+dir, "GRYPE_DB_AUTO_UPDATE=false")
	}
	if age == "" {
		return env, 0, nil
	}
	if limit, err = waits(age); err != nil || limit == 0 {
		return nil, 0, fmt.Errorf("--max-data-age %q: give for example 24h or 14d", age)
	}
	return append(env, "GRYPE_DB_VALIDATE_AGE=true", "GRYPE_DB_MAX_ALLOWED_BUILT_AGE="+limit.String()), limit, nil
}

func scanCmd(o *options) *cobra.Command {
	var than, fleet, limit, report, as, age, data string
	var save bool
	var allow []string
	var signer scan.Signer
	var account account
	c := &cobra.Command{
		Use: "scan IMAGE", Args: cobra.ExactArgs(1),
		Short: "Look for known vulnerabilities in an image before a fleet gets it",
		Long: `Look for known vulnerabilities in an image before a fleet gets it.

It fails if the image has a serious vulnerability with a fix that the image of today
does not have: give that one with --than, or the fleet that runs it with --fleet.
Without both, each serious one with a fix counts, and nearly every image has some.

One that is used in attacks counts whatever its severity is. It also fails if the
scanner has no data for the system in the image, because then it finds nothing.

With --signer-identity and --signer-issuer, it also fails unless that identity signed
the image, by the digest that was scanned. That needs the cosign command.

It needs the grype command, and changes no fleet. --save keeps the numbers in the
namespace of the pools, and status shows them. It runs well as a check on the change of
the fleet in Git. What people install in their home folder is not in the image.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !slices.Contains(scan.Severities, limit) {
				return fmt.Errorf("--limit must be one of %s", strings.Join(scan.Severities, ", "))
			}
			allowed, err := scan.Allowed(allow)
			if err != nil {
				return err
			}
			// An empty variable in a pipeline must not switch the check off.
			for _, name := range []string{"signer-identity", "signer-issuer", "trusted-root"} {
				if f := cmd.Flags().Lookup(name); f.Changed && f.Value.String() == "" {
					return fmt.Errorf("--%s is empty", name)
				}
			}
			env, maxAge, err := grypeData(data, age)
			if err != nil {
				return err
			}
			if err := signer.Check(); err != nil {
				return err
			}
			if fleet != "" {
				fc, err := account.config()
				if err != nil {
					return err
				}
				fleets, err := flightctl.New(fc)
				if err != nil {
					return err
				}
				if than, err = fleets.FleetImage(cmd.Context(), fleet); err != nil {
					return err
				}
				if than == "" {
					return fmt.Errorf("fleet %s has no image", fleet)
				}
			}
			s := scanner{grype: tool("grype", "https://github.com/anchore/grype", env...), cosign: tool("cosign", "https://github.com/sigstore/cosign"), signer: signer,
				out: cmd.OutOrStdout(), limit: limit, maxAge: maxAge, allow: allowed, report: report}
			if save {
				cluster, err := o.connect()
				if err != nil {
					return err
				}
				s.save = func(ctx context.Context, r scan.Report) error {
					return cluster.SaveScan(ctx, r.Summary(cmp.Or(as, args[0])))
				}
			}
			return s.check(cmd.Context(), args[0], than)
		},
	}
	f := c.Flags()
	f.StringVar(&than, "than", "", "Image that people have today")
	f.StringVar(&fleet, "fleet", "", "Fleet whose image people have today")
	f.StringVar(&limit, "limit", "high", "Least severity that counts: "+strings.Join(scan.Severities, ", "))
	f.StringArrayVar(&allow, "allow", nil, "Let one through and say why: ID:PACKAGE@VERSION=why, ID:PACKAGE=why, ID=why, or "+scan.NoData+"=why for a system without data")
	f.StringVar(&report, "report", "", "Write the result to this file, as JSON")
	f.StringVar(&age, "max-data-age", "", "How old the data of grype may be, for example 24h or 14d (default: grype's own limit, which is 5 days)")
	f.StringVar(&data, "grype-db-dir", "", "Folder with the data of grype. Nothing is downloaded then")
	f.StringVar(&signer.Identity, "signer-identity", "", "Who must have signed the image, such as the address of a workflow")
	f.StringVar(&signer.Issuer, "signer-issuer", "", "Who vouches for that identity, such as https://token.actions.githubusercontent.com")
	f.StringArrayVar(&signer.Attestations, "attestation", nil, "What the signer must have attested too, such as spdxjson for a list of the packages")
	f.StringVar(&signer.TrustedRoot, "trusted-root", "", "File with the keys of Sigstore, for a place without internet (default: cosign downloads them)")
	f.BoolVar(&save, "save", false, "Keep the numbers in the cluster, for status")
	f.StringVar(&as, "as", "", "With --save: the name that the fleet has for the image, if you scan it at another address")
	account.flags(c)
	c.MarkFlagsMutuallyExclusive("than", "fleet")
	return c
}
