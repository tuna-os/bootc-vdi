// Package flightctl is a small client for the few Flight Control API calls
// that the controller needs. Its account has rights for these calls only: see
// deploy/flightctl-role.yaml.
package flightctl

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is returned for an object that does not exist.
var ErrNotFound = errors.New("not found")

const (
	annoTemplateVersion         = "fleet-controller/templateVersion"
	annoRenderedTemplateVersion = "fleet-controller/renderedTemplateVersion"
	annoRenderedVersion         = "device-controller/renderedVersion"
)

type metadata struct {
	Name        string            `json:"name"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	Owner       string            `json:"owner"`
	Continue    string            `json:"continue"`
}

type condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// Device is a desktop that has joined.
type Device struct {
	Metadata metadata `json:"metadata"`
	Status   struct {
		Conditions []condition `json:"conditions"`
		Config     struct {
			RenderedVersion string `json:"renderedVersion"`
		} `json:"config"`
		OS struct {
			Image string `json:"image"`
		} `json:"os"`
		Updated struct {
			Status string `json:"status"`
		} `json:"updated"`
	} `json:"status"`
}

// TemplateVersion is the version of the fleet that the device was last given.
func (d Device) TemplateVersion() string { return d.Metadata.Annotations[annoTemplateVersion] }

// Runs reports whether the device says that it runs version of its fleet, and
// not only that it was told to.
func (d Device) Runs(version string) bool {
	a := d.Metadata.Annotations
	return version != "" && a[annoTemplateVersion] == version && a[annoRenderedTemplateVersion] == version &&
		a[annoRenderedVersion] != "" && a[annoRenderedVersion] == d.Status.Config.RenderedVersion &&
		d.Status.Updated.Status == "UpToDate"
}

// Pending reports a version that the device was given and does not run yet. It
// installs that and restarts, also after it left the fleet.
func (d Device) Pending() bool {
	given := d.Metadata.Annotations[annoRenderedVersion]
	return given != "" && given != d.Status.Config.RenderedVersion
}

// Waits reports a device that has a version to install and has not begun, as when its
// updateSchedule does not let it.
func (d Device) Waits() bool { return d.Pending() && d.Status.Updated.Status == "OutOfDate" }

// UpdateError is why the last update failed, or empty.
func (d Device) UpdateError() string {
	for _, c := range d.Status.Conditions {
		if c.Type == "Updating" && c.Reason == "Error" {
			if c.Message == "" {
				return "the update failed"
			}
			return c.Message
		}
	}
	return ""
}

// Request is a device that asks to join.
type Request struct {
	Metadata metadata `json:"metadata"`
	Spec     struct {
		DeviceStatus struct {
			SystemInfo map[string]any `json:"systemInfo"`
		} `json:"deviceStatus"`
	} `json:"spec"`
	Status struct {
		Conditions []condition `json:"conditions"`
	} `json:"status"`
}

// BoardUUID is the UUID that the machine reports. In a VM, KubeVirt sets it.
func (r Request) BoardUUID() string {
	s, _ := r.Spec.DeviceStatus.SystemInfo["productUuid"].(string)
	return strings.ToLower(strings.TrimSpace(s))
}

// Pending reports whether nobody has decided about the request yet.
func (r Request) Pending() bool {
	for _, c := range r.Status.Conditions {
		if (c.Type == "Approved" || c.Type == "Denied") && c.Status == "True" {
			return false
		}
	}
	return true
}

// Config says how to reach the service.
type Config struct {
	Server       string // https://…
	CAFile       string // empty: the system's CAs
	CA           []byte // PEM, instead of CAFile
	ServerName   string // in the certificate, if it is not the one in Server
	TokenFile    string // read for each request, because Kubernetes renews it
	Token        string // instead of TokenFile
	Organization string // empty: the only one of the account
}

// Client talks to one Flight Control service.
type Client struct {
	base string
	cfg  Config
	http *http.Client
	gap  time.Duration // before the second try; it doubles
}

// New makes a client. The certificate of the server is always checked.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.Server)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("the Flight Control server must be an https:// address, not %q", cfg.Server)
	}
	if cfg.TokenFile == "" && cfg.Token == "" {
		return nil, errors.New("a file with the Flight Control token is needed")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.ServerName}
	if cfg.CAFile != "" {
		if cfg.CA, err = os.ReadFile(cfg.CAFile); err != nil {
			return nil, err
		}
	}
	if cfg.CAFile != "" || len(cfg.CA) > 0 {
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM(cfg.CA) {
			return nil, errors.New("the CA of Flight Control has no certificate")
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return &Client{
		base: strings.TrimRight(cfg.Server, "/"), cfg: cfg, gap: 500 * time.Millisecond,
		http: &http.Client{
			Transport: transport, Timeout: 30 * time.Second,
			// The token must not follow a redirect to another place.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

const maxAnswer = 64 << 20

const (
	tries      = 3
	longestGap = 10 * time.Second // also when the server asks for more
)

// call tries again when the server is busy or away for a moment. Every call here
// may come twice without harm, except that only a read or a change of labels is
// sent again when nobody knows whether the first one arrived.
func (c *Client) call(ctx context.Context, method, path, contentType string, body, into any) error {
	for try := 1; ; try++ {
		err := c.once(ctx, method, path, contentType, body, into)
		gap, again := retryIn(method, err, c.gap<<(try-1))
		if !again || try == tries {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(gap):
		}
	}
}

// answerError is an answer that says no.
type answerError struct {
	text  string
	code  int
	after time.Duration // when the server wants the next try; 0: it did not say
}

func (e *answerError) Error() string { return e.text }

// retryIn says whether to try again after err, and when.
func retryIn(method string, err error, gap time.Duration) (time.Duration, bool) {
	gap += rand.N(gap/2 + 1) //nolint:gosec // so that not all come back at once
	twice := method == http.MethodGet || method == http.MethodPatch
	var answer *answerError
	if errors.As(err, &answer) {
		if answer.after > 0 {
			gap = answer.after
		}
		switch answer.code {
		case http.StatusTooManyRequests:
			return min(gap, longestGap), true
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return min(gap, longestGap), twice
		}
		return 0, false
	}
	// No answer. After a timeout, the next try would take as long again.
	var lost *url.Error
	return gap, twice && errors.As(err, &lost) && !lost.Timeout() && !errors.Is(err, context.Canceled)
}

func (c *Client) once(ctx context.Context, method, path, contentType string, body, into any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return err
	}
	token := c.cfg.Token
	if c.cfg.TokenFile != "" {
		data, err := os.ReadFile(c.cfg.TokenFile)
		if err != nil {
			return fmt.Errorf("reading the Flight Control token: %w", err)
		}
		token = string(data)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	if c.cfg.Organization != "" {
		query := req.URL.Query()
		query.Set("org_id", c.cfg.Organization)
		req.URL.RawQuery = query.Encode()
	}
	req.Header.Set("Flightctl-API-Version", "v1beta1")
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close() //nolint:errcheck // nothing is written
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return err
	}
	if len(data) > maxAnswer {
		return fmt.Errorf("%s %s: the answer has more than %d MiB", method, path, maxAnswer>>20)
	}
	switch {
	case res.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s: %w", path, ErrNotFound)
	case res.StatusCode < 200 || res.StatusCode > 299:
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After")) //nolint:errcheck // a date or nothing: our own time
		return &answerError{
			text: fmt.Sprintf("%s %s: %s: %s", method, path, res.Status, message(data)),
			code: res.StatusCode, after: time.Duration(max(0, min(seconds, 3600))) * time.Second,
		}
	case into == nil:
		return nil
	}
	return json.Unmarshal(data, into)
}

func message(data []byte) string {
	var status struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &status) == nil && status.Message != "" {
		return status.Message
	}
	if len(data) > 200 {
		data = data[:200]
	}
	return string(data)
}

// list reads all pages of a list.
func list[T any](ctx context.Context, c *Client, path string, query url.Values) ([]T, error) {
	var all []T
	query.Set("limit", "500")
	for {
		var page struct {
			Metadata metadata `json:"metadata"`
			Items    []T      `json:"items"`
		}
		if err := c.call(ctx, http.MethodGet, path+"?"+query.Encode(), "", nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.Metadata.Continue == "" || page.Metadata.Continue == query.Get("continue") {
			return all, nil
		}
		query.Set("continue", page.Metadata.Continue)
	}
}

// Devices lists the devices with these labels.
func (c *Client) Devices(ctx context.Context, selector string) ([]Device, error) {
	return list[Device](ctx, c, "/api/v1/devices", url.Values{"labelSelector": {selector}})
}

// Device reads one device.
func (c *Client) Device(ctx context.Context, name string) (Device, error) {
	var d Device
	err := c.call(ctx, http.MethodGet, "/api/v1/devices/"+url.PathEscape(name), "", nil, &d)
	return d, err
}

// DeleteDevice removes a device from Flight Control. The controller may not do
// this: it is for an admin's own account.
func (c *Client) DeleteDevice(ctx context.Context, name string) error {
	return c.call(ctx, http.MethodDelete, "/api/v1/devices/"+url.PathEscape(name), "", nil, nil)
}

// Requests lists all requests to join.
func (c *Client) Requests(ctx context.Context) ([]Request, error) {
	return list[Request](ctx, c, "/api/v1/enrollmentrequests", url.Values{})
}

// Fleet is what we need of a fleet.
type Fleet struct {
	// Version is the version of the template that its devices should run. It is
	// empty for a moment after the fleet was made.
	Version  string
	Image    string            // may be empty
	Schedule *Schedule         // nil: its devices may update at any time
	Selector map[string]string // the labels of its devices
}

// Schedule is the updateSchedule of a fleet. Its devices begin an update only for
// Grace after At, which is a line of cron.
type Schedule struct {
	At       string `json:"at"`
	TimeZone string `json:"timeZone"`
	Grace    string `json:"startGraceDuration"`
}

// Fleet reads one fleet.
func (c *Client) Fleet(ctx context.Context, fleet string) (Fleet, error) {
	var f struct {
		Metadata metadata `json:"metadata"`
		Spec     struct {
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
			Template struct {
				Spec struct {
					OS struct {
						Image string `json:"image"`
					} `json:"os"`
					Policy struct {
						Update *Schedule `json:"updateSchedule"`
					} `json:"updatePolicy"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/fleets/"+url.PathEscape(fleet), "", nil, &f); err != nil {
		return Fleet{}, err
	}
	spec := f.Spec.Template.Spec
	return Fleet{f.Metadata.Annotations[annoTemplateVersion], spec.OS.Image, spec.Policy.Update, f.Spec.Selector.MatchLabels}, nil
}

// NewFleet makes a fleet that gives image to the devices with these labels. It never
// changes one that exists: that is an error.
func (c *Client) NewFleet(ctx context.Context, name, image string, labels map[string]string) error {
	return c.call(ctx, http.MethodPost, "/api/v1/fleets", "application/json", map[string]any{
		"apiVersion": "flightctl.io/v1beta1", "kind": "Fleet",
		"metadata": map[string]any{"name": name},
		"spec": map[string]any{
			"selector": map[string]any{"matchLabels": labels},
			"template": map[string]any{"spec": map[string]any{"os": map[string]any{"image": image}}},
		},
	}, nil)
}

// FleetImage is the image that a fleet has now. It is empty when the fleet has none.
func (c *Client) FleetImage(ctx context.Context, fleet string) (string, error) {
	f, err := c.Fleet(ctx, fleet)
	return f.Image, err
}

// Approve lets a device in with exactly these labels. The labels that the
// device asked for are dropped.
func (c *Client) Approve(ctx context.Context, request string, labels map[string]string) error {
	return c.call(ctx, http.MethodPut, "/api/v1/enrollmentrequests/"+url.PathEscape(request)+"/approval", "application/json",
		map[string]any{"approved": true, "replaceLabels": true, "labels": labels}, nil)
}

// SetLabels changes some labels of a device and leaves the others.
func (c *Client) SetLabels(ctx context.Context, device string, labels map[string]string) error {
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value string `json:"value"`
	}
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	ops := make([]op, 0, len(labels))
	for k, v := range labels {
		ops = append(ops, op{"add", "/metadata/labels/" + escape.Replace(k), v}) // "add" replaces, too
	}
	return c.call(ctx, http.MethodPatch, "/api/v1/devices/"+url.PathEscape(device), "application/json-patch+json", ops, nil)
}
