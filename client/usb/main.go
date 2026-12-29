// corral-desk-usb gives the USB devices of the computer on the desk to the desktop
// that its person has open. It is a proof of concept: see README.md here.
//
// It never talks to a server and knows no password. It listens on this PC only, and
// the page of Corral in the browser joins its connection to that of the desktop. So
// the server decides, with the sign-in of the person, and the devices come back when
// the page goes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/usbredir"
)

type agent struct {
	origin string // of the page that may use this, such as https://desktops.example.com
	policy Policy
	sysfs  string
	nodes  string
	every  time.Duration

	mu    sync.Mutex
	given map[string]Device // by port: what a desktop has
}

// originOf reads the server's address from corral-client.conf.
func originOf(conf string) (string, error) {
	var server, insecure string
	for line := range strings.SplitSeq(conf, "\n") {
		if v, ok := strings.CutPrefix(line, "SERVER="); ok {
			server = v
		}
		if v, ok := strings.CutPrefix(line, "INSECURE="); ok {
			insecure = v
		}
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || insecure != "yes")) {
		return "", errors.New("the settings have no SERVER with https:")
	}
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

// allow keeps other pages out: any site can try to reach a port of this PC.
func (a *agent) allow(_ *websocket.Config, r *http.Request) error {
	if got := r.Header.Get("Origin"); !strings.EqualFold(got, a.origin) {
		slog.Warn("refused a page", "origin", got)
		return fmt.Errorf("the page %q may not use the USB devices of this PC", got)
	}
	return nil
}

func (a *agent) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /devices", websocket.Server{Handshake: a.allow, Handler: a.list})
	mux.Handle("GET /device/{port}", websocket.Server{Handshake: a.allow, Handler: a.give})
	return mux
}

// offered are the devices that the policy gives to a desktop. One that a desktop has
// is there until its session ends, whatever sysfs says: each start in a desktop resets
// the device, and it looks like another one, or like none, for a moment.
func (a *agent) offered() ([]Device, error) {
	all, err := devices(a.sysfs, a.nodes)
	a.mu.Lock()
	defer a.mu.Unlock()
	all = slices.DeleteFunc(all, func(d Device) bool {
		_, given := a.given[d.Port]
		return given || !a.policy.ToDesktop(d)
	})
	for _, d := range a.given {
		all = append(all, d)
	}
	slices.SortFunc(all, func(a, b Device) int { return strings.Compare(a.Port, b.Port) })
	return all, err
}

// list tells the page which devices it may give away, each time that this changes.
func (a *agent) list(ws *websocket.Conn) {
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		io.Copy(io.Discard, ws) //nolint:errcheck // the end is all that counts
	}()
	last := ""
	for {
		found, err := a.offered()
		if err != nil {
			slog.Error("reading the USB devices", "error", err)
			return
		}
		if found == nil {
			found = []Device{}
		}
		text, err := json.Marshal(found)
		if err != nil {
			return
		}
		if string(text) != last {
			last = string(text)
			if websocket.Message.Send(ws, last) != nil {
				return
			}
		}
		select {
		case <-gone:
			return
		case <-time.After(a.every):
		}
	}
}

// take marks a device as given away, so two pages cannot have it.
func (a *agent) take(d Device) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, given := a.given[d.Port]; given {
		return false
	}
	a.given[d.Port] = d
	return true
}

func (a *agent) back(port string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.given, port)
}

// give is one device. The page passes on the bytes to the desktop and back.
func (a *agent) give(ws *websocket.Conn) {
	ws.PayloadType = websocket.BinaryFrame
	port := ws.Request().PathValue("port")
	if err := a.giveDevice(ws, port); err != nil {
		slog.Info("a device came back", "port", port, "why", err)
	}
}

func (a *agent) giveDevice(ws *websocket.Conn, port string) error {
	found, err := a.offered() // Again: the page does not decide what goes.
	if err != nil {
		return err
	}
	i := slices.IndexFunc(found, func(d Device) bool { return d.Port == port })
	if i < 0 {
		return errors.New("it is not there, or the policy keeps it here")
	}
	d := found[i]
	if !a.take(d) {
		return errors.New("a desktop has it already")
	}
	defer a.back(port)
	file, err := os.OpenFile(d.node, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	dev, err := usbredir.Open(file)
	if err != nil {
		return errors.Join(err, file.Close())
	}
	session, err := usbredir.Start(ws.Request().Context(), ws, dev)
	if err != nil {
		return err
	}
	slog.Info("a desktop has a device", "port", port, "usb", d.ID, "name", d.Name)
	if err := session.Wait(); err != nil {
		return err
	}
	return errors.New("the page went")
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:7017", "the address for the page")
	conf := flag.String("settings", "/etc/corral-client.conf", "the file with SERVER=")
	rules := flag.String("policy", "/etc/corral-desk-usb.json", "the file that says which devices go")
	list := flag.Bool("list", false, "print the devices and where each goes, and end")
	flag.Parse()

	data, err := os.ReadFile(*rules)
	if err != nil {
		return err
	}
	a := &agent{sysfs: "/sys/bus/usb/devices", nodes: "/dev/bus/usb", every: time.Second, given: map[string]Device{}}
	if a.policy, err = parsePolicy(data); err != nil {
		return fmt.Errorf("%s: %w", *rules, err)
	}
	if *list {
		all, err := devices(a.sysfs, a.nodes)
		for _, d := range all {
			to := "pc"
			if a.policy.ToDesktop(d) {
				to = "desktop"
			}
			fmt.Printf("%-8s %s  %-8s class %s  %s\n", to, d.ID, d.Port, strings.Join(d.Classes, ","), d.Name)
		}
		return err
	}
	settings, err := os.ReadFile(*conf)
	if err != nil {
		return err
	}
	if a.origin, err = originOf(string(settings)); err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	// The context of the sessions ends with the program, so each device goes back.
	server := &http.Server{Handler: a.routes(), ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	slog.Info("ready", "address", l.Addr().String(), "page", a.origin)
	go func() {
		<-ctx.Done()
		time.Sleep(500 * time.Millisecond)
		server.Close() //nolint:errcheck // it ends anyway
	}()
	if err := server.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "corral-desk-usb:", err)
		os.Exit(1)
	}
}
