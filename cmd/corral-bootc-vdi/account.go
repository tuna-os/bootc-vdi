package main

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/tuna-os/bootc-vdi/internal/flightctl"
)

// account is the person's own account in Flight Control.
type account struct {
	file string
	fc   flightctl.Config
}

func (a *account) flags(c *cobra.Command) {
	f := c.Flags()
	f.StringVar(&a.file, "flightctl-config", "", "Sign-in of the flightctl command (default: where flightctl login puts it)")
	f.StringVar(&a.fc.Server, "server", "", "Address of Flight Control, instead of the sign-in")
	f.StringVar(&a.fc.TokenFile, "token-file", "", "File with your token for it")
	f.StringVar(&a.fc.CAFile, "ca-file", "", "Its CA certificate")
	c.MarkFlagsRequiredTogether("server", "token-file")
	c.MarkFlagsMutuallyExclusive("server", "flightctl-config")
}

func (a *account) config() (flightctl.Config, error) {
	if a.fc.Server != "" {
		return a.fc, nil
	}
	file := a.file
	if file == "" {
		var err error
		if file, err = flightctl.SignInFile(); err != nil {
			return flightctl.Config{}, err
		}
	}
	fc, err := flightctl.SignIn(file, time.Now())
	if err == nil && a.fc.CAFile != "" {
		fc.CAFile = a.fc.CAFile
	}
	return fc, err
}
