package kube

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

// The server refuses what KubeVirt 1.8 refuses: its routes for start and stop
// name no type of answer, so only a client that accepts anything gets one.
func TestPower(t *testing.T) {
	var got []string
	status := http.StatusAccepted
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "*/*") {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		got = append(got, r.Method+" "+r.URL.Path)
		w.WriteHeader(status)
	}))
	defer s.Close()
	client, err := powerClient(&rest.Config{Host: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	c := &Cluster{ns: "desks", sub: client}
	if err := c.Start(t.Context(), "office-1"); err != nil {
		t.Error(err)
	}
	if err := c.Stop(t.Context(), "office-1"); err != nil {
		t.Error(err)
	}
	const vm = "PUT /apis/subresources.kubevirt.io/v1/namespaces/desks/virtualmachines/office-1/"
	if want := []string{vm + "start", vm + "stop"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	status = http.StatusConflict // it starts already
	if err := c.Start(t.Context(), "office-1"); err != nil {
		t.Error(err)
	}
	status = http.StatusForbidden
	if err := c.Start(t.Context(), "office-1"); err == nil {
		t.Error("the refusal was lost")
	}
}
