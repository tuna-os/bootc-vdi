package kube

import (
	"fmt"
	"testing"

	"github.com/tuna-os/bootc-vdi/internal/scan"
)

func TestScans(t *testing.T) {
	c := cluster(t)
	if got, err := c.Scans(t.Context()); err != nil || got != nil {
		t.Fatalf("none: %v, %v", got, err)
	}
	for i := range maxScans + 2 {
		if err := c.SaveScan(t.Context(), scan.Summary{Name: fmt.Sprint("image-", i), Scanned: fmt.Sprintf("2026-01-01T00:%02d:00Z", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SaveScan(t.Context(), scan.Summary{Name: "image-5", Scanned: "2026-02-01T00:00:00Z", Serious: 7}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Scans(t.Context())
	if err != nil || len(got) != maxScans || got[0].Name != "image-5" || got[0].Serious != 7 || got[len(got)-1].Name != "image-2" {
		t.Errorf("%d scans: %+v, %v", len(got), got, err)
	}
}
