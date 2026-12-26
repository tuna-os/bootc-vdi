package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"

	"github.com/tuna-os/bootc-vdi/internal/scan"
)

// ScansName is the ConfigMap with the last scans of images, in the namespace of the
// pools. `scan --save` writes it, and only people read it.
const ScansName = "bootc-vdi-scans"

// maxScans keeps it small. The oldest go first.
const maxScans = 50

// SaveScan keeps the result for an image, in place of the last one.
func (c *Cluster) SaveScan(ctx context.Context, s scan.Summary) error {
	text, err := json.Marshal(s)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(s.Name))
	api := c.dyn.Resource(configMaps).Namespace(c.ns)
	// Another scan can save its own at the same time.
	again := func(err error) bool { return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) }
	err = retry.OnError(retry.DefaultRetry, again, func() error {
		o, err := api.Get(ctx, ScansName, metav1.GetOptions{})
		isNew := apierrors.IsNotFound(err)
		if isNew {
			o, err = &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": ScansName, "namespace": c.ns},
			}}, nil
		}
		if err != nil {
			return err
		}
		data, _, err := unstructured.NestedStringMap(o.Object, "data")
		if err != nil {
			return err
		}
		if data == nil {
			data = map[string]string{}
		}
		data[hex.EncodeToString(sum[:8])] = string(text)
		for len(data) > maxScans {
			delete(data, oldest(data))
		}
		if err := unstructured.SetNestedStringMap(o.Object, data, "data"); err != nil {
			return err
		}
		if isNew {
			_, err = api.Create(ctx, o, metav1.CreateOptions{})
		} else {
			_, err = api.Update(ctx, o, metav1.UpdateOptions{})
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("saving the scan: %w", err)
	}
	return nil
}

// oldest is the key of the first scan. One that nobody can read is older than all.
func oldest(data map[string]string) (first string) {
	at := ""
	for key, text := range data {
		var s scan.Summary
		if json.Unmarshal([]byte(text), &s) != nil {
			return key
		}
		if first == "" || s.Scanned < at {
			first, at = key, s.Scanned
		}
	}
	return first
}

// Scans has the last results. Without any, it is empty.
func (c *Cluster) Scans(ctx context.Context) ([]scan.Summary, error) {
	o, err := c.dyn.Resource(configMaps).Namespace(c.ns).Get(ctx, ScansName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	data, _, err := unstructured.NestedStringMap(o.Object, "data")
	if err != nil {
		return nil, err
	}
	var out []scan.Summary
	for key, text := range data {
		var s scan.Summary
		if err := json.Unmarshal([]byte(text), &s); err != nil {
			return nil, fmt.Errorf("scan %s: %w", key, err)
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b scan.Summary) int { return strings.Compare(b.Scanned, a.Scanned) })
	return out, nil
}
