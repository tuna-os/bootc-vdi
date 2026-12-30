package kube

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tuna-os/bootc-vdi/internal/desk"
)

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// StatusName is the ConfigMap with what the controller did last. People and
// Corral read it, so they need no account in Flight Control. It has no names of
// persons.
const StatusName = "bootc-vdi-status"

// Status is the last report about one namespace.
type Status struct {
	Time time.Time `json:"time"`
	desk.Report
	// Broken says why the report cannot be read. The controller writes a new one
	// within a minute.
	Broken error `json:"-"`
}

// All namespaces share one ConfigMap, and Kubernetes takes 1 MiB for it. A report
// longer than this is compressed, which makes it about a tenth.
const (
	plainReport = 32 << 10
	compressed  = "gzip:"
	maxReport   = 64 << 20
)

func (s Status) encode() (string, error) {
	data, err := json.Marshal(s)
	if err != nil || len(data) <= plainReport {
		return string(data), err
	}
	var out bytes.Buffer
	out.WriteString(compressed)
	b64 := base64.NewEncoder(base64.StdEncoding, &out)
	zip := gzip.NewWriter(b64)
	_, err = zip.Write(data)
	err = errors.Join(err, zip.Close(), b64.Close()) // before the text is taken
	return out.String(), err
}

func decodeStatus(text string) (Status, error) {
	var s Status
	in := io.Reader(strings.NewReader(text))
	if packed, ok := strings.CutPrefix(text, compressed); ok {
		zip, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(packed)))
		if err != nil {
			return s, err
		}
		in = io.LimitReader(zip, maxReport)
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(data, &s)
	return s, err
}

// Publisher writes the reports about this cluster's namespace to the ConfigMap in
// the namespace home: at once when they change, and else each minute, so that a
// reader sees whether the controller works.
func (c *Cluster) Publisher(home string) func(context.Context, desk.Report) error {
	var mu sync.Mutex
	var last desk.Report
	var at time.Time
	return func(ctx context.Context, report desk.Report) error {
		mu.Lock()
		defer mu.Unlock()
		if now := c.now(); now.Sub(at) < time.Minute && reflect.DeepEqual(report, last) {
			return nil
		}
		data, err := Status{Time: c.now().UTC(), Report: report}.encode()
		if err != nil {
			return err
		}
		patch, err := json.Marshal(map[string]any{"data": map[string]string{c.ns: data}})
		if err != nil {
			return err
		}
		if _, err := c.dyn.Resource(configMaps).Namespace(home).Patch(ctx, StatusName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return fmt.Errorf("publishing the status: %w", err)
		}
		last, at = report, c.now()
		return nil
	}
}

// ErrNoController is what ReadStatus says when nothing was ever installed. Pools with
// a new desktop for each session need no controller.
var ErrNoController = errors.New("the controller is not installed")

// ReadStatus reads what all controllers with this home have published, by
// namespace. A report that is broken does not hide the others.
func (c *Cluster) ReadStatus(ctx context.Context, home string) (map[string]Status, error) {
	o, err := c.dyn.Resource(configMaps).Namespace(home).Get(ctx, StatusName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w in namespace %s: run corral bootc-vdi install", ErrNoController, home)
	}
	if err != nil {
		return nil, err
	}
	data, _, err := unstructured.NestedStringMap(o.Object, "data")
	if err != nil {
		return nil, err
	}
	out := map[string]Status{}
	for ns, text := range data {
		s, err := decodeStatus(text)
		if err != nil {
			s = Status{Broken: fmt.Errorf("the status of %s: %w", ns, err)}
		}
		out[ns] = s
	}
	return out, nil
}
