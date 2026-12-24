package flightctl

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSignIn(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	file := filepath.Join(t.TempDir(), "client.yaml")
	read := func(text string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return SignIn(file, now)
	}
	const service = "service: {server: https://api.test, certificate-authority-data: Q0E=, tls-server-name: fc}\norganization: org\n"
	got, err := read(service + "authentication: {access-token: a, id-token: i, token-to-use: access, access-token-expiry: \"2026-01-01T00:00:01Z\"}")
	if err != nil || got.Server != "https://api.test" || string(got.CA) != "CA" || got.ServerName != "fc" || got.Token != "a" || got.Organization != "org" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err = read(service + "authentication: {access-token: a, id-token: i, token-to-use: id}"); err != nil || got.Token != "i" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err = read("service: {server: https://x, certificate-authority: ca.crt}\nauthentication: {access-token: a}"); err != nil || got.CAFile != filepath.Join(filepath.Dir(file), "ca.crt") {
		t.Errorf("%+v %v", got, err)
	}
	for text, want := range map[string]string{
		service: "no token",
		service + "authentication: {access-token: a, access-token-expiry: \"2026-01-01T00:00:00Z\"}": "has ended",
		"service: {server: https://x, insecureSkipVerify: true}\nauthentication: {access-token: a}":  "does not check",
		"[": "client.yaml",
	} {
		if _, err := read(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if _, err := SignIn(file+"x", now); err == nil || !strings.Contains(err.Error(), "flightctl login") {
		t.Errorf("%v", err)
	}
}

func TestAdminCalls(t *testing.T) {
	var seen []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.String()+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"metadata":{"name":"d"}}`))
	})
	c.cfg.Organization, c.cfg.TokenFile, c.cfg.Token = "org", "", "mine"
	d, err := c.Device(t.Context(), "d")
	if err != nil || d.Metadata.Name != "d" {
		t.Errorf("%+v %v", d, err)
	}
	if err := c.DeleteDevice(t.Context(), "../fleets"); err != nil {
		t.Error(err)
	}
	if _, err := c.Devices(t.Context(), "a=b"); err != nil {
		t.Error(err)
	}
	want := []string{
		"GET /api/v1/devices/d?org_id=org Bearer mine",
		"DELETE /api/v1/devices/..%2Ffleets?org_id=org Bearer mine",
		"GET /api/v1/devices?labelSelector=a%3Db&limit=500&org_id=org Bearer mine",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("%q", seen)
	}
}

func TestCredentialEnds(t *testing.T) {
	ends := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: ends}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	// As flightctl certificate request prints it.
	config := "enrollment-service:\n  authentication:\n    client-certificate-data: " + cert + "\n    client-key-data: eA==\n  service:\n    server: https://x\n"
	if got, err := CredentialEnds([]byte(config)); err != nil || !got.Equal(ends) {
		t.Errorf("%v %v", got, err)
	}
	if got, err := CredentialEnds([]byte("enrollment-service: {authentication: {client-certificate: certs/x.crt}}")); err != nil || !got.IsZero() {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{"[", "enrollment-service: {authentication: {client-certificate-data: eA==}}"} {
		if _, err := CredentialEnds([]byte(bad)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
