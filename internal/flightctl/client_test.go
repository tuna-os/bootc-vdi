package flightctl

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	ca, token := filepath.Join(t.TempDir(), "ca"), filepath.Join(t.TempDir(), "token")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	if err := errors.Join(os.WriteFile(ca, block, 0o600), os.WriteFile(token, []byte("secret\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Server: s.URL, CAFile: ca, TokenFile: token})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAnswerThatIsTooLong(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.CopyN(w, spaces{}, maxAnswer+1)
	})
	if _, err := c.Devices(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "more than 64 MiB") {
		t.Error(err)
	}
}

type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestListReadsAllPages(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.URL.Query().Get("labelSelector") != "a=b" {
			t.Errorf("%v %v", r.Header, r.URL)
		}
		if r.URL.Query().Get("continue") == "" {
			_, _ = io.WriteString(w, `{"metadata":{"continue":"next"},"items":[{"metadata":{"name":"one"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{},"items":[{"metadata":{"name":"two"}}]}`)
	})
	got, err := c.Devices(t.Context(), "a=b")
	if err != nil || len(got) != 2 || got[1].Metadata.Name != "two" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestChangesAreSmall(t *testing.T) {
	var seen []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Content-Type")+" "+string(b))
	})
	if err := c.SetLabels(t.Context(), "d", map[string]string{"corral.dev/updates": "on"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Approve(t.Context(), "d", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`PATCH /api/v1/devices/d application/json-patch+json [{"op":"add","path":"/metadata/labels/corral.dev~1updates","value":"on"}]`,
		`PUT /api/v1/enrollmentrequests/d/approval application/json {"approved":true,"labels":{"a":"b"},"replaceLabels":true}`,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%q", seen)
	}
}

func TestErrors(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/fleets/none":
			w.WriteHeader(http.StatusNotFound)
		case "/api/v1/fleets/moved":
			http.Redirect(w, r, "/api/v1/fleets/other", http.StatusFound)
		case "/api/v1/fleets/other":
			t.Error("followed a redirect with the token")
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"no right"}`)
		}
	})
	if _, err := c.FleetVersion(t.Context(), "none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("%v", err)
	}
	if _, err := c.FleetVersion(t.Context(), "moved"); err == nil {
		t.Error("a redirect is no answer")
	}
	if _, err := c.FleetVersion(t.Context(), "x"); err == nil || !strings.Contains(err.Error(), "no right") {
		t.Errorf("%v", err)
	}
	if _, err := New(Config{Server: "http://x", TokenFile: "t"}); err == nil {
		t.Error("a token over plain http")
	}
}

func TestDeviceAndRequest(t *testing.T) {
	const running = `{"metadata":{"annotations":{"fleet-controller/templateVersion":"v2","fleet-controller/renderedTemplateVersion":"v2","device-controller/renderedVersion":"7"}},
	 "status":{"config":{"renderedVersion":"SEEN"},"updated":{"status":"UpToDate"},"conditions":[{"type":"Updating","status":"False","reason":"Error","message":"no"}]}}`
	for seen, want := range map[string]bool{"7": true, "6": false} {
		var d Device
		if err := json.Unmarshal([]byte(strings.Replace(running, "SEEN", seen, 1)), &d); err != nil {
			t.Fatal(err)
		}
		if d.Runs("v2") != want || d.Runs("v3") || d.Runs("") || d.UpdateError() != "no" {
			t.Errorf("seen %s", seen)
		}
	}
	var r Request
	if err := json.Unmarshal([]byte(`{"spec":{"deviceStatus":{"systemInfo":{"productUuid":" ABC ","n":1}}},"status":{"conditions":[{"type":"Approved","status":"True"}]}}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.BoardUUID() != "abc" || r.Pending() || !(Request{}).Pending() {
		t.Errorf("%+v", r)
	}
}
