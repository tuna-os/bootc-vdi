package deploy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func followed(t *testing.T) (Options, Follow) {
	t.Helper()
	o := options()
	o.Home, o.Namespaces, o.Fleets, o.Image = "ctl", []string{"desks"}, "fc", "r/x@sha256:1"
	return o, Follow{Pool: "office", Fleet: "f", Every: "5m0s", Mirror: "mirror:5000", Builder: "mirror:5000/fedora:42", RegistryCA: "PEM"}
}

func TestFollowObjects(t *testing.T) {
	objs, err := FollowObjects(followed(t))
	if err != nil {
		t.Fatal(err)
	}
	var where []string
	for _, obj := range objs {
		where = append(where, obj.GetKind()+" "+obj.GetNamespace()+"/"+obj.GetName())
		text, err := json.Marshal(obj.Object)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(text), poolNamespace) || obj.GetNamespace() == fleetNamespace || obj.GetNamespace() == homeNamespace {
			t.Errorf("an old namespace: %s", text)
		}
		if obj.GetKind() == "RoleBinding" && !strings.Contains(string(text), `"name":"bootc-vdi-follow","namespace":"ctl"`) {
			t.Errorf("%s", text)
		}
		if obj.GetKind() != "Deployment" {
			continue
		}
		for _, want := range []string{
			`"args":["follow","office","--fleet=f","--every=5m0s","--namespace=desks","--server=https://flightctl-api.fc.svc.cluster.local:3443"`,
			`"image":"r/x@sha256:1"`, `{"name":"CORRAL_REGISTRY_MIRROR","value":"mirror:5000"}`, `{"name":"CORRAL_BOOTC_BUILDER_IMAGE","value":"mirror:5000/fedora:42"}`,
			`{"name":"CORRAL_BOOTC_CA_FILE","value":"/etc/registry-ca/ca.crt"}`, `"bootc-vdi.corral.dev/registry-ca":"PEM"`,
			`{"mountPath":"/etc/registry-ca","name":"registry-ca","readOnly":true}`, `{"fieldPath":"metadata.annotations['bootc-vdi.corral.dev/registry-ca']"}`,
			`"serviceAccountName":"bootc-vdi-follow"`, `ca-sha256`,
			`"matchLabels":{"app.kubernetes.io/name":"bootc-vdi-follow","bootc-vdi.corral.dev/namespace":"desks","bootc-vdi.corral.dev/pool":"office"}`,
		} {
			if !strings.Contains(string(text), want) {
				t.Errorf("no %s in %s", want, text)
			}
		}
	}
	for _, want := range []string{"Namespace /ctl", "ConfigMap ctl/flightctl-ca", "ServiceAccount ctl/bootc-vdi-follow", "Role desks/bootc-vdi-follow", "Role fc/bootc-vdi-follow", "Deployment ctl/bootc-vdi-follow-desks-office"} {
		if !slices.Contains(where, want) {
			t.Errorf("no %s in %q", want, where)
		}
	}
	if len(where) != 9 {
		t.Errorf("%q", where)
	}
}

// The account that builds has no part in what the controller does, and the other way
// round.
func TestFollowIsApart(t *testing.T) {
	objs, err := FollowObjects(followed(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, right := range Rights(objs) {
		if strings.HasPrefix(right, "every namespace") || strings.HasPrefix(right, "namespace ctl") ||
			strings.HasPrefix(right, "namespace fc") && right != "namespace fc: get fleets (flightctl.io)" {
			t.Errorf("too much: %s", right)
		}
	}
	controller, err := Objects(options())
	if err != nil {
		t.Fatal(err)
	}
	for _, obj := range controller {
		if obj.GetName() == FollowName {
			t.Errorf("install makes %s %s", obj.GetKind(), obj.GetName())
		}
	}
}

func TestFollowRefuses(t *testing.T) {
	for name, change := range map[string]func(*Options, *Follow){
		"no pool":        func(_ *Options, f *Follow) { f.Pool = "" },
		"no fleet":       func(_ *Options, f *Follow) { f.Fleet = "" },
		"two namespaces": func(o *Options, _ *Follow) { o.Namespaces = []string{"a", "b"} },
		"beside itself":  func(o *Options, _ *Follow) { o.Namespaces = []string{o.Home} },
	} {
		o, f := followed(t)
		change(&o, &f)
		if _, err := FollowObjects(o, f); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
