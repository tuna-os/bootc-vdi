package flightctl

import (
	"crypto/x509"
	"encoding/pem"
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

// CredentialEnds is the end date of the certificate in an agent's configuration
// from `flightctl certificate request`. It is zero when the certificate is not
// in it, but in a file of the image.
func CredentialEnds(agentConfig []byte) (time.Time, error) {
	var f struct {
		Enrollment struct {
			Authentication struct {
				Certificate []byte `json:"client-certificate-data"`
			} `json:"authentication"`
		} `json:"enrollment-service"`
	}
	if err := yaml.Unmarshal(agentConfig, &f); err != nil {
		return time.Time{}, fmt.Errorf("this is not an agent's configuration: %w", err)
	}
	if len(f.Enrollment.Authentication.Certificate) == 0 {
		return time.Time{}, nil
	}
	block, _ := pem.Decode(f.Enrollment.Authentication.Certificate)
	if block == nil {
		return time.Time{}, errors.New("the certificate in the agent's configuration is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("the certificate in the agent's configuration: %w", err)
	}
	return cert.NotAfter.UTC(), nil
}
