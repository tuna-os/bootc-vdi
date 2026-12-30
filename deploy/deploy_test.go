package deploy

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const pem = "-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"

func options() Options {
	return Options{Home: homeNamespace, Namespaces: []string{poolNamespace}, Fleets: fleetNamespace, CA: pem, Image: "bootc-vdi:dev"}
}

// With the namespaces of the files, install makes what the files say, and only
// the CA more.
func TestSameAsTheFiles(t *testing.T) {
	want, err := read()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Objects(options())
	if err != nil {
		t.Fatal(err)
	}
	got = slices.DeleteFunc(got, func(o *unstructured.Unstructured) bool { return o.GetName() == CAName })
	if len(got) != len(want) || len(want) != 11 {
		t.Fatalf("%d objects, the files have %d", len(got), len(want))
	}
	for i := range want {
		if want[i].GetKind() == "Deployment" {
			unstructured.RemoveNestedField(got[i].Object, "spec", "template", "metadata", "annotations")
		}
		if !reflect.DeepEqual(got[i].Object, want[i].Object) {
			t.Errorf("%s %s:\n%v\n%v", want[i].GetKind(), want[i].GetName(), got[i].Object, want[i].Object)
		}
	}
}

func TestOtherNamespaces(t *testing.T) {
	o := options()
	o.Home, o.Namespaces, o.Fleets, o.Image, o.Args = "ctl", []string{"desks", "labs"}, "fc", "r/x@sha256:1", []string{"--parallel=5"}
	o.Cluster = "id-1"
	objs, err := Objects(o)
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
		if obj.GetKind() == "RoleBinding" && !strings.Contains(string(text), `"kind":"ServiceAccount","name":"bootc-vdi","namespace":"ctl"`) {
			t.Errorf("%s", text)
		}
		if obj.GetKind() == "Deployment" {
			for _, want := range []string{
				`"args":["run","--namespace=desks,labs","--controller-namespace=ctl","--cluster=id-1","--parallel=5"]`,
				`"image":"r/x@sha256:1"`, `https://flightctl-api.fc.svc.cluster.local:3443`,
			} {
				if !strings.Contains(string(text), want) {
					t.Errorf("no %s in %s", want, text)
				}
			}
		}
		if strings.Contains(string(text), poolNamespace) || obj.GetNamespace() == fleetNamespace || obj.GetNamespace() == homeNamespace {
			t.Errorf("an old namespace: %s", text)
		}
	}
	for _, want := range []string{"Namespace /ctl", "Role desks/bootc-vdi", "RoleBinding labs/bootc-vdi", "Role fc/bootc-vdi", "ConfigMap ctl/flightctl-ca"} {
		if !slices.Contains(where, want) {
			t.Errorf("no %s in %q", want, where)
		}
	}
}

func TestRefuses(t *testing.T) {
	for name, change := range map[string]func(*Options){
		"pools beside the controller":    func(o *Options) { o.Namespaces = append(o.Namespaces, o.Home) },
		"pools beside Flight Control":    func(o *Options) { o.Namespaces = []string{o.Fleets} },
		"controller in Flight Control":   func(o *Options) { o.Home = o.Fleets },
		"no pools":                       func(o *Options) { o.Namespaces = nil },
		"no image":                       func(o *Options) { o.Image = "" },
		"something else instead of a CA": func(o *Options) { o.CA = "404 page not found" },
	} {
		o := options()
		change(&o)
		if _, err := Objects(o); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRights(t *testing.T) {
	objs, err := Objects(options())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"namespace corral-vms: list virtualmachines, virtualmachineinstances (kubevirt.io)",
		"namespace corral-vms: update virtualmachines/start, virtualmachines/stop (subresources.kubevirt.io)",
		"namespace corral-vms: list, create, update, patch, delete leases (coordination.k8s.io)",
		"namespace bootc-vdi: patch configmaps, only bootc-vdi-status",
		"namespace bootc-vdi: get, update leases (coordination.k8s.io), only bootc-vdi",
		"namespace flightctl: list enrollmentrequests (flightctl.io)",
		"namespace flightctl: update enrollmentrequests/approval (flightctl.io)",
		"namespace flightctl: list, patch devices (flightctl.io)",
		"namespace flightctl: get fleets (flightctl.io)",
	}
	if got := Rights(objs); !slices.Equal(got, want) {
		t.Errorf("%s", strings.Join(got, "\n"))
	}
}
