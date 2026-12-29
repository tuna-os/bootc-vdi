// microphone is a USB microphone in software, for a VM's USB port on a socket. It has
// the shape of a dictation microphone: sound in over isochronous transfers, and buttons.
// Linux's own dummy USB controller cannot do isochronous, so this one skips the PC's
// kernel and speaks to the VM through the same usbredir code.
//
// Usage: microphone SOCKET [MILLISECONDS]   the second is how much the sound is held up,
// at random, as on a network.
package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/usbredir"
)

const rate = 16000 // one channel of 16 bits: 32 bytes each millisecond

func descriptors() []byte {
	control := slices.Concat(
		[]byte{9, 0x24, 1, 0, 1, 30, 0, 1, 1},
		[]byte{12, 0x24, 2, 1, 1, 2, 0, 1, 0, 0, 0, 0}, // a microphone
		[]byte{9, 0x24, 3, 2, 1, 1, 0, 1, 0})           // to USB
	body := slices.Concat(
		[]byte{9, 4, 0, 0, 0, 1, 1, 0, 0}, control,
		[]byte{9, 4, 1, 0, 0, 1, 2, 0, 0},
		[]byte{9, 4, 1, 1, 1, 1, 2, 0, 0},
		[]byte{7, 0x24, 1, 2, 1, 1, 0},
		[]byte{11, 0x24, 2, 1, 1, 2, 16, 1, rate & 0xff, rate >> 8, 0},
		[]byte{9, 5, 0x81, 5, 32, 0, 1, 0, 0}, []byte{7, 0x25, 1, 0, 0, 0, 0},
		[]byte{9, 4, 2, 0, 1, 3, 0, 0, 0}, []byte{9, 0x21, 0x11, 1, 0, 1, 0x22, byte(len(report)), 0},
		[]byte{7, 5, 0x82, 3, 8, 0, 10})
	config := []byte{9, 2, 0, 0, 3, 1, 0, 0x80, 50}
	binary.LittleEndian.PutUint16(config[2:], uint16(len(config)+len(body)))
	return slices.Concat([]byte{18, 1, 0, 2, 0, 0, 0, 64, 0x54, 0x05, 0x01, 0x10, 0, 1, 0, 0, 0, 1}, config, body)
}

// report is a maker's own page with 8 bytes, as for buttons.
var report = []byte{0x06, 0, 0xff, 9, 1, 0xa1, 1, 0x15, 0, 0x26, 0xff, 0, 0x75, 8, 0x95, 8, 9, 1, 0x81, 2, 0xc0}

type microphone struct {
	mu     sync.Mutex
	sounds chan *usbredir.Transfer
	gone   chan struct{}
	closed chan struct{}
	at     int // samples so far
}

func (m *microphone) Descriptors() []byte             { return descriptors() }
func (m *microphone) Speed() uint8                    { return 1 } // full
func (m *microphone) Configuration() (uint8, error)   { return 1, nil }
func (m *microphone) SetConfiguration(uint8) error    { return nil }
func (m *microphone) SetInterface(uint8, uint8) error { return nil }
func (m *microphone) ClearHalt(uint8) error           { return nil }
func (m *microphone) Reset() error                    { return nil }
func (m *microphone) Gone() <-chan struct{}           { return m.gone }
func (m *microphone) Close() error                    { close(m.closed); return nil }
func (m *microphone) Cancel(*usbredir.Transfer)       {}

func (m *microphone) Submit(t *usbredir.Transfer) error {
	switch t.Kind {
	case 0:
		go func() { m.control(t); t.Done(t) }()
	case 1:
		m.sounds <- t
	} // The buttons stay quiet.
	return nil
}

// control answers for the default control endpoint. The first 8 bytes are the question.
func (m *microphone) control(t *usbredir.Transfer) {
	ask, answer := t.Buffer[:8], t.Buffer[8:]
	var data []byte
	all := descriptors()
	switch {
	case ask[1] == 6 && ask[3] == 1:
		data = all[:18]
	case ask[1] == 6 && ask[3] == 2:
		data = all[18:]
	case ask[1] == 6 && ask[3] == 0x22:
		data = report
	case ask[0]&0x80 != 0 && ask[1]&0x80 != 0:
		data = []byte{rate & 0xff, rate >> 8, 0} // the rate of the sound
	case ask[0]&0x80 != 0:
		data = make([]byte, 2)
	}
	t.Status, t.Actual = usbredir.StatusSuccess, copy(answer, data)
}

// play fills each transfer in the time that its sound takes: a tone of 440 Hz.
func (m *microphone) play(late time.Duration) {
	next := time.Now()
	for {
		var t *usbredir.Transfer
		select {
		case t = <-m.sounds:
		case <-m.closed:
			return
		}
		if time.Since(next) > 200*time.Millisecond {
			next = time.Now()
		}
		at := 0
		for i := range t.Packets {
			n := min(t.Packets[i].Length, 32)
			for s := 0; s < n; s += 2 {
				binary.LittleEndian.PutUint16(t.Buffer[at+s:], uint16(int16(12000*math.Sin(2*math.Pi*440*float64(m.at)/rate))))
				m.at++
			}
			t.Packets[i].Actual, t.Packets[i].Status = n, usbredir.StatusSuccess
			at += t.Packets[i].Length
			next = next.Add(time.Millisecond)
		}
		time.Sleep(time.Until(next))
		t.Status, t.Actual = usbredir.StatusSuccess, at
		if late > 0 {
			time.Sleep(rand.N(late))
		}
		t.Done(t)
	}
}

func main() {
	conn, err := net.Dial("unix", os.Args[1])
	if err != nil {
		panic(err)
	}
	var late time.Duration
	if len(os.Args) > 2 {
		n, _ := strconv.Atoi(os.Args[2])
		late = time.Duration(n) * time.Millisecond
	}
	m := &microphone{sounds: make(chan *usbredir.Transfer, 256), gone: make(chan struct{}), closed: make(chan struct{})}
	session, err := usbredir.Start(context.Background(), conn, m)
	if err != nil {
		panic(err)
	}
	fmt.Println("plugged in")
	go m.play(late)
	fmt.Println(session.Wait())
}
