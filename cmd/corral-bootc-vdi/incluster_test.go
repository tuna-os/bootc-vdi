package main

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadCA(t *testing.T) {
	if ca, err := readCA(""); ca != "" || err != nil {
		t.Errorf("no file: %q, %v", ca, err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	for _, c := range []struct {
		types []string
		err   string
	}{
		{[]string{"CERTIFICATE", "CERTIFICATE"}, ""},
		{[]string{"CERTIFICATE", "PRIVATE KEY"}, "has a PRIVATE KEY"},
		{nil, "no certificate"},
	} {
		data := []byte("a comment\n")
		for _, typ := range c.types {
			data = append(data, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: []byte("x")})...)
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		ca, err := readCA(file)
		if c.err == "" {
			if err != nil || strings.Count(ca, "BEGIN CERTIFICATE") != 2 || strings.Contains(ca, "comment") {
				t.Errorf("%v: %q, %v", c.types, ca, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%v: got %v, want %q", c.types, err, c.err)
		}
	}
}
