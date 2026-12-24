package flightctl

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"sigs.k8s.io/yaml"
)

// SignInFile is where the flightctl command keeps its sign-in.
func SignInFile() (string, error) {
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "flightctl", "client.yaml"), err
}

// SignIn reads the sign-in of the flightctl command.
func SignIn(file string, now time.Time) (Config, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, errors.New("you are not signed in to Flight Control: run flightctl login")
	}
	if err != nil {
		return Config{}, err
	}
	var f struct {
		Service struct {
			Server     string `json:"server"`
			ServerName string `json:"tls-server-name"`
			CAFile     string `json:"certificate-authority"`
			CA         []byte `json:"certificate-authority-data"`
			Insecure   bool   `json:"insecureSkipVerify"`
		} `json:"service"`
		Authentication struct {
			Access  string `json:"access-token"`
			Expires string `json:"access-token-expiry"`
			ID      string `json:"id-token"`
			Use     string `json:"token-to-use"`
		} `json:"authentication"`
		Organization string `json:"organization"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Config{}, fmt.Errorf("%s: %w", file, err)
	}
	s, a := f.Service, f.Authentication
	if s.Insecure {
		return Config{}, errors.New("your sign-in to Flight Control does not check its certificate: sign in again with flightctl login --certificate-authority FILE")
	}
	// The flightctl command renews the token when it runs, and this does not.
	if end, err := time.Parse(time.RFC3339, a.Expires); err == nil && !now.Before(end) {
		return Config{}, errors.New("your sign-in to Flight Control has ended: run flightctl get devices, or flightctl login, and try again")
	}
	cfg := Config{Server: s.Server, ServerName: s.ServerName, CA: s.CA, Token: a.Access, Organization: f.Organization}
	if a.Use == "id" {
		cfg.Token = a.ID
	}
	if cfg.Token == "" {
		return Config{}, errors.New("your sign-in to Flight Control has no token: run flightctl login")
	}
	if len(s.CA) == 0 && s.CAFile != "" {
		cfg.CAFile = s.CAFile
		if !filepath.IsAbs(cfg.CAFile) {
			cfg.CAFile = filepath.Join(filepath.Dir(file), cfg.CAFile)
		}
	}
	return cfg, nil
}
