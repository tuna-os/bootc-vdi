package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Device is a USB device of this PC.
type Device struct {
	Port    string   `json:"port"` // where it is plugged in, such as 1-2.4
	ID      string   `json:"id"`   // vendor:product
	Name    string   `json:"name"`
	Classes []string `json:"classes"` // of its interfaces, such as 03 for HID
	// Serial counts the devices that were in this port. A device that is pulled
	// out and put back has another one, so the page connects it again.
	Serial string `json:"serial"`

	keyboard bool // it can type, whatever else it does
	node     string
}

// Rule says where a device goes. It has a USB ID or a class, not both.
type Rule struct {
	USB   string `json:"usb,omitempty"`   // 06a8:0043, or 06a8:* for all of a vendor
	Class string `json:"class,omitempty"` // 07: each interface must have it
	To    string `json:"to"`              // desktop, or pc
	Note  string `json:"note,omitempty"`  // for people
}

// Policy is a list of rules. The first one that fits counts, and a device that
// none fits stays with the PC.
type Policy struct {
	Rules []Rule `json:"rules"`
}

func hex4(s string) bool {
	_, err := strconv.ParseUint(s, 16, 16)
	return err == nil && len(s) == 4 && s == strings.ToLower(s)
}

func (r Rule) check() error {
	if r.To != "desktop" && r.To != "pc" {
		return fmt.Errorf(`"to" is %q, and must be desktop or pc`, r.To)
	}
	if (r.USB == "") == (r.Class == "") {
		return errors.New(`a rule needs either "usb" or "class"`)
	}
	if r.USB != "" {
		vendor, product, ok := strings.Cut(r.USB, ":")
		if !ok || !hex4(vendor) || (product != "*" && !hex4(product)) {
			return fmt.Errorf(`"usb" is %q, and must be like 06a8:0043 or 06a8:*, in lower case`, r.USB)
		}
		return nil
	}
	if _, err := strconv.ParseUint(r.Class, 16, 8); err != nil || len(r.Class) != 2 || r.Class != strings.ToLower(r.Class) {
		return fmt.Errorf(`"class" is %q, and must be two digits such as 07`, r.Class)
	}
	return nil
}

// parsePolicy refuses a file with an error in it. A half-understood policy
// could give a desktop the badge reader that people sign in with.
func parsePolicy(data []byte) (Policy, error) {
	var p Policy
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return Policy{}, err
	}
	for i, r := range p.Rules {
		if err := r.check(); err != nil {
			return Policy{}, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return p, nil
}

func (r Rule) fits(d Device) bool {
	if r.USB != "" {
		vendor, product, _ := strings.Cut(r.USB, ":")
		return d.ID == r.USB || (product == "*" && strings.HasPrefix(d.ID, vendor+":"))
	}
	return len(d.Classes) > 0 && !slices.ContainsFunc(d.Classes, func(c string) bool { return c != r.Class })
}

// ToDesktop says whether a device goes to the person's desktop. A device that can
// type goes only by its exact ID: its keys reach the desktop without this, and a
// broad rule would take the PC's own keyboard away.
func (p Policy) ToDesktop(d Device) bool {
	for _, r := range p.Rules {
		if !r.fits(d) {
			continue
		}
		if r.To == "desktop" && d.keyboard && r.USB != d.ID {
			return false
		}
		return r.To == "desktop"
	}
	return false
}

// devices reads what is plugged in, from sysfs. Hubs are left out.
func devices(sysfs, nodes string) ([]Device, error) {
	entries, err := os.ReadDir(sysfs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // no USB here
	}
	if err != nil {
		return nil, err
	}
	read := func(parts ...string) string {
		data, _ := os.ReadFile(filepath.Join(append([]string{sysfs}, parts...)...))
		return strings.TrimSpace(string(data))
	}
	var out []Device
	for _, e := range entries {
		name := e.Name()
		// "1-4:1.0" is an interface of 1-4, and "usb1" a bus.
		if strings.Contains(name, ":") || !strings.Contains(name, "-") || read(name, "bDeviceClass") == "09" {
			continue
		}
		vendor, product := read(name, "idVendor"), read(name, "idProduct")
		bus, err1 := strconv.Atoi(read(name, "busnum"))
		number, err2 := strconv.Atoi(read(name, "devnum"))
		if !hex4(vendor) || !hex4(product) || err1 != nil || err2 != nil || number == 0 {
			continue // It comes or goes while we look.
		}
		d := Device{Port: name, ID: vendor + ":" + product, Classes: []string{},
			Name:   strings.TrimSpace(read(name, "manufacturer") + " " + read(name, "product")),
			Serial: fmt.Sprintf("%d-%d", bus, number),
			node:   filepath.Join(nodes, fmt.Sprintf("%03d", bus), fmt.Sprintf("%03d", number))}
		interfaces, _ := filepath.Glob(filepath.Join(sysfs, name+":*"))
		for _, i := range interfaces {
			i = filepath.Base(i)
			class := read(i, "bInterfaceClass")
			if class == "" {
				continue
			}
			d.Classes = append(d.Classes, class)
			d.keyboard = d.keyboard || class == "03" && read(i, "bInterfaceProtocol") == "01"
		}
		out = append(out, d)
	}
	return out, nil
}
