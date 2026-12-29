package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// plug makes a device in a sysfs of files. An interface is class/protocol.
func plug(t *testing.T, sysfs, port, id, number string, interfaces ...string) {
	t.Helper()
	vendor, product, _ := strings.Cut(id, ":")
	write := func(dir string, files map[string]string) {
		if err := os.MkdirAll(filepath.Join(sysfs, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, value := range files {
			if err := os.WriteFile(filepath.Join(sysfs, dir, name), []byte(value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(port, map[string]string{"idVendor": vendor, "idProduct": product, "busnum": "1", "devnum": number, "bDeviceClass": "00"})
	for i, both := range interfaces {
		class, protocol, _ := strings.Cut(both, "/")
		write(port+":1."+string(rune('0'+i)), map[string]string{"bInterfaceClass": class, "bInterfaceProtocol": protocol})
	}
}

func policy(t *testing.T, text string) Policy {
	t.Helper()
	p, err := parsePolicy([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPolicy(t *testing.T) {
	sysfs := t.TempDir()
	plug(t, sysfs, "1-1", "0c27:3bfa", "2", "03/01")          // badge reader that types
	plug(t, sysfs, "1-2", "05e0:1200", "3", "03/01")          // scanner that types
	plug(t, sysfs, "1-3", "06a8:0043", "4", "03/00")          // signature pad
	plug(t, sysfs, "1-4", "0a5f:011c", "5", "07/02")          // printer
	plug(t, sysfs, "1-5", "1234:0001", "6", "07/02", "08/50") // printer that is a disk too
	plug(t, sysfs, "1-6", "1234:0002", "7", "03/00", "03/01") // types with its second interface
	plug(t, sysfs, "1-7", "1234:0003", "8")                   // no interface yet
	plug(t, sysfs, "1-8", "1234:0004", "0", "07/02")          // in a reset
	all, err := devices(sysfs, "/dev/bus/usb")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, policy, want string }{
		{"nothing goes without a rule", `{}`, ""},
		{"a broad rule never takes a keyboard", `{"rules":[{"class":"03","to":"desktop"},{"usb":"05e0:*","to":"desktop"}]}`, "1-3"},
		{"its exact ID does", `{"rules":[{"usb":"05e0:1200","to":"desktop"}]}`, "1-2"},
		{"the first rule that fits counts", `{"rules":[{"usb":"06a8:*","to":"pc"},{"class":"03","to":"desktop"}]}`, ""},
		{"each interface must have the class", `{"rules":[{"class":"07","to":"desktop"}]}`, "1-4"},
	} {
		p, got := policy(t, test.policy), []string{}
		for _, d := range all {
			if p.ToDesktop(d) {
				got = append(got, d.Port)
			}
		}
		if s := strings.Join(got, " "); s != test.want {
			t.Errorf("%s: %q goes, want %q", test.name, s, test.want)
		}
	}
}

func TestPolicyWithAnErrorIsRefused(t *testing.T) {
	for _, text := range []string{
		``, `{"rule":[]}`,
		`{"rules":[{"to":"desktop"}]}`,
		`{"rules":[{"usb":"06a8:0043","class":"03","to":"desktop"}]}`,
		`{"rules":[{"usb":"06A8:0043","to":"desktop"}]}`,
		`{"rules":[{"usb":"*:0043","to":"desktop"}]}`,
		`{"rules":[{"class":"7","to":"desktop"}]}`,
		`{"rules":[{"class":"07","to":"guest"}]}`,
	} {
		if _, err := parsePolicy([]byte(text)); err == nil {
			t.Errorf("%s: no error", text)
		}
	}
}

func TestSamplePolicy(t *testing.T) {
	data, err := os.ReadFile("corral-desk-usb.json")
	if err != nil {
		t.Fatal(err)
	}
	policy(t, string(data))
}

func TestOriginOf(t *testing.T) {
	for conf, want := range map[string]string{
		"SERVER=https://VDI.example.com/desk\nIDLE=30\n":   "https://vdi.example.com",
		"SERVER=http://10.0.0.5:8006/desk\nINSECURE=yes\n": "http://10.0.0.5:8006",
		"SERVER=http://10.0.0.5:8006/desk\nINSECURE=no\n":  "",
		"SERVER=\n":                         "",
		"#SERVER=https://vdi.example.com\n": "",
		"SERVER=javascript://vdi.example.com\nINSECURE=yes": "",
	} {
		if got, err := originOf(conf); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v; want %q", conf, got, err, want)
		}
	}
}

func testAgent(t *testing.T) (*agent, string) {
	t.Helper()
	a := &agent{origin: "https://vdi.example.com", sysfs: t.TempDir(), nodes: t.TempDir(), every: 5 * time.Millisecond,
		policy: policy(t, `{"rules":[{"class":"07","to":"desktop"}]}`), given: map[string]Device{}}
	server := httptest.NewServer(a.routes())
	t.Cleanup(server.Close)
	return a, "ws" + strings.TrimPrefix(server.URL, "http")
}

func TestOnlyTheServersPageMayAsk(t *testing.T) {
	_, url := testAgent(t)
	for origin, ok := range map[string]bool{
		"https://vdi.example.com": true, "http://vdi.example.com": false,
		"https://vdi.example.com.evil.test": false, "https://evil.test": false, "https://vdi.example.com:8443": false,
	} {
		for _, path := range []string{"/devices", "/device/1-1"} {
			ws, err := websocket.Dial(url+path, "", origin)
			if (err == nil) != ok {
				t.Errorf("%s from %s: %v, want ok %v", path, origin, err, ok)
			}
			if err == nil {
				ws.Close()
			}
		}
	}
}

// The page asks for a port by name, so the policy must hold there too.
func TestADeviceThatThePolicyKeepsCannotBeAskedFor(t *testing.T) {
	a, url := testAgent(t)
	plug(t, a.sysfs, "1-1", "0c27:3bfa", "2", "03/01")
	// It would open this file.
	if err := os.MkdirAll(filepath.Join(a.nodes, "001"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.nodes, "001", "002"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ws, err := websocket.Dial(url+"/device/1-1", "", a.origin)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	var data []byte
	if err := websocket.Message.Receive(ws, &data); err == nil {
		t.Errorf("the page got %q", data)
	}
	if err := a.giveDevice(nil, "1-1"); err == nil || !strings.Contains(err.Error(), "policy") {
		t.Errorf("the reason is %v", err)
	}
}

// A desktop resets a device when it starts to use it. The device then has no number,
// or another one, for a moment. That is not an unplugged device.
func TestAGivenDeviceStaysDuringAReset(t *testing.T) {
	a, _ := testAgent(t)
	plug(t, a.sysfs, "1-1", "0a5f:011c", "5", "07/02")
	serial := func() string {
		t.Helper()
		found, err := a.offered()
		if err != nil || len(found) > 1 {
			t.Fatal(found, err)
		}
		if len(found) == 0 {
			return ""
		}
		return found[0].Serial
	}
	found, err := a.offered()
	if err != nil || len(found) != 1 || !a.take(found[0]) || a.take(found[0]) {
		t.Fatal("a device must go once", found, err)
	}
	for _, number := range []string{"0", "6"} {
		plug(t, a.sysfs, "1-1", "0a5f:011c", number, "07/02")
		if got := serial(); got != "1-5" {
			t.Errorf("with number %s it is %q", number, got)
		}
	}
	a.back("1-1")
	if got := serial(); got != "1-6" {
		t.Errorf("after its session it is %q", got)
	}
}

func TestThePageHearsOfADeviceThatComes(t *testing.T) {
	a, url := testAgent(t)
	ws, err := websocket.Dial(url+"/devices", "", a.origin)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ws.SetDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck // Receive says so
	next := func() (out []Device) {
		t.Helper()
		var text string
		if err := websocket.Message.Receive(ws, &text); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := next(); len(got) != 0 {
		t.Fatal(got)
	}
	other := t.TempDir()
	plug(t, other, "1-1", "0a5f:011c", "5", "07/02")
	for _, name := range []string{"1-1:1.0", "1-1"} { // the interface first, so the device is whole
		if err := os.Rename(filepath.Join(other, name), filepath.Join(a.sysfs, name)); err != nil {
			t.Fatal(err)
		}
	}
	if got := next(); len(got) != 1 || got[0].ID != "0a5f:011c" {
		t.Error(got)
	}
}
