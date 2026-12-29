// probe plays a device, or the program that uses one, in the VMs of run.py.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func must(err error) {
	if err != nil {
		fmt.Println("probe:", err)
		os.Exit(1)
	}
}

func number(s string) int {
	n, err := strconv.Atoi(s)
	must(err)
	return n
}

// find returns the device file of a USB device, by its ID.
func find(id string) string {
	read := func(p, f string) string {
		b, _ := os.ReadFile(filepath.Join(p, f))
		return strings.TrimSpace(string(b))
	}
	all, _ := filepath.Glob("/sys/bus/usb/devices/*")
	for _, p := range all {
		if read(p, "idVendor")+":"+read(p, "idProduct") == id {
			return fmt.Sprintf("/dev/bus/usb/%03d/%03d", number(read(p, "busnum")), number(read(p, "devnum")))
		}
	}
	must(fmt.Errorf("no device %s", id))
	return ""
}

func main() {
	a := os.Args[1:]
	switch a[0] {
	case "pen-send": // FILE COUNT MILLISECONDS: a signature pad's reports, with a count in each
		f, err := os.OpenFile(a[1], os.O_WRONLY, 0)
		must(err)
		for i := range number(a[2]) {
			r := make([]byte, 8)
			r[0] = 0x81 // the pen is down
			binary.LittleEndian.PutUint16(r[1:], uint16(i))
			_, err := f.Write(r)
			must(err)
			time.Sleep(time.Duration(number(a[3])) * time.Millisecond)
		}
	case "pen-read": // FILE COUNT: says which reports came
		f, err := os.Open(a[1])
		must(err)
		next, bad := 0, 0
		for next < number(a[2]) {
			r := make([]byte, 64)
			n, err := f.Read(r)
			must(err)
			if got := int(binary.LittleEndian.Uint16(r[1:])); n != 8 || got != next {
				bad++
				next = got
			}
			next++
		}
		fmt.Println("reports", next, "out of order or lost", bad)
	case "image": // ID BYTES: reads that much from the first bulk endpoint, as a fingerprint driver does
		f, err := os.OpenFile(find(a[1]), os.O_RDWR, 0)
		must(err)
		var iface uint32
		_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), 0x8004550f, uintptr(unsafe.Pointer(&iface)))
		if e != 0 {
			must(e)
		}
		want, got := number(a[2]), 0
		begin := time.Now()
		for got < want {
			buf := make([]byte, 16384)
			bulk := struct {
				ep, length, timeout uint32
				_                   uint32
				data                unsafe.Pointer
			}{ep: 0x81, length: uint32(len(buf)), timeout: 10000, data: unsafe.Pointer(&buf[0])}
			n, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), 0xc0185502, uintptr(unsafe.Pointer(&bulk)))
			if e != 0 {
				must(e)
			}
			// The gadget sends 0, 1 ... 62, 0 in each packet of 512.
			for i, b := range buf[:n] {
				if int(b) != i%512%63 {
					must(fmt.Errorf("byte %d is %d", got+i, b))
				}
			}
			got += int(n)
		}
		fmt.Printf("image %d bytes right in %d ms\n", got, time.Since(begin).Milliseconds())
	case "keys": // FILE: prints the codes of the keys that go down, until it is killed
		f, err := os.Open(a[1])
		must(err)
		buf := make([]byte, 24)
		for {
			if _, err := f.Read(buf); err != nil {
				return
			}
			if binary.LittleEndian.Uint16(buf[16:]) == 1 && buf[20] == 1 {
				fmt.Print(binary.LittleEndian.Uint16(buf[18:]), " ")
			}
		}
	case "digits": // FILE TEXT MILLISECONDS: a keyboard gadget that types digits
		f, err := os.OpenFile(a[1], os.O_WRONLY, 0)
		must(err)
		for _, c := range []byte(a[2]) {
			code := byte(0x1e + (c-'1')%10)
			if c == '0' {
				code = 0x27
			}
			for _, r := range [][]byte{{0, 0, code, 0, 0, 0, 0, 0}, bytes.Repeat([]byte{0}, 8)} {
				_, err := f.Write(r)
				must(err)
				time.Sleep(time.Duration(number(a[3])) * time.Millisecond)
			}
		}
	}
}
