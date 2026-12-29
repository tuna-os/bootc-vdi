# USB devices of the desk PC in the desktop: a proof of concept

A person at a [client](../README.md) opens their desktop in the browser. This gives that
desktop the USB devices of the PC, such as a scanner, a signature pad or a label printer,
with no command and no key on the PC. **The client image does not contain it.** It has run
with made-up devices in VMs, never with a real device, a real PC, a KubeVirt cluster or
Windows.

## How it works

```
device - corral-desk-usb (this PC, 127.0.0.1) - page in the browser - Corral /api/usb - KubeVirt - desktop
         policy: which devices may go           sign-in of the person    may they use it?
```

- `corral-desk-usb` runs on the PC. It reads which devices are there and speaks the
  usbredir protocol for them, with Corral's own `pkg/usbredir`. It knows no password and
  connects to nothing. Only the page of the server in `/etc/corral-client.conf` may use it.
- `extension/` joins the two connections in the browser. The person's sign-in is all
  that the server sees, so its rules for USB hold. When the page goes, the devices
  come back.
- `corral-desk-usb.json` is a sample of the policy. The first rule that fits counts, and
  a device without a rule stays with the PC. A device that types, such as most badge
  readers and scanners, goes only by its exact ID. It needs no USB: its keys reach the
  desktop as those of any keyboard do.

Nothing in Corral had to change. The server needs `CORRAL_USB=1`, the pool's rules must
allow USB, and the desktop needs its USB ports (`corral usb on`, then a restart).

## What the client needs before this can work there

- **`corral-client` must not start Chromium with `--incognito`.** The extension does not
  run in such a window. The script already makes a new profile for each person and deletes it.
- **A Chromium policy**: `LocalNetworkAccessAllowedForUrls` with the server's address.
  Without it Chromium refuses the connection to 127.0.0.1 if the server has a public address.
- A service for the program, with the right to open `/dev/bus/usb`, and the extension
  in the image (`--load-extension`).

Both Chromium points were tried by hand with Chromium 159 on Ubuntu, not with the package in the image.

## Limits

- KubeVirt gives a VM four USB ports. A fifth device waits until one is free.
- A device goes as a whole and has one owner. A badge reader cannot sign people in at the
  PC and be used in the desktop. A dictation microphone cannot send its sound one way and its buttons another.
- Smart card readers fail over a slow network: with 50 ms each way, the driver in the
  desktop gave up. 35 ms worked. A channel for smart cards (PC/SC) is the usual answer.
- A scanner in keyboard mode loses the end of long codes. QEMU's screen server lets a key change
  every 10 ms and keeps about 170 characters waiting. 160 digits arrived; of 300, up to half were lost.
  Serial mode does not have this limit, or set the scanner to pause between characters.
- Microphones were tested without the PC's part, straight into the desktop. `pkg/usbredir`
  was not tested with a real one.
- The page says "in the desktop" up to a second before the desktop has recognised the device.

## Tests

```
go test ./...                                        # the policy, and who may ask
test/prepare.sh WORK path/to/corral                  # once: a kernel, a USB controller in software, programs
test/run.py WORK devices                             # about 40 seconds
test/run.py WORK sound
test/run.py WORK keys
```

`run.py` needs QEMU, Playwright with Chromium, pcscd and opensc; it does not need KVM. Settings are
in the environment: `DELAY=0.02` (seconds each way, for `devices`), `LATE=20` (milliseconds, for `sound`),
`KEYBOARD=ps2|usb|virtio`, `DIGITS=160` and `VNC=,key-delay-ms=0` (for `keys`).

`devices` starts a PC and a desktop as VMs. The PC has made-up USB devices with the IDs of real ones,
and Corral, Chromium, the extension and this program between them are the real programs. Not real: the
devices, `kubectl` and `virtctl` (small scripts that copy KubeVirt's four ports) and the sign-in.

| Checked | Result, 2026-12-29 |
| --- | --- |
| Person who has the desktop / somebody else / another site | allowed / refused / refused (by Chromium; `go test` checks the program itself) |
| Scanner in serial mode | GS1 code with its control character, and an answer back |
| Signature pad (HID) | 400 reports, 5 ms apart, none lost |
| Label printer | 19 KB of ZPL, whole |
| Smart card reader | the card's ATR, read by pcscd |
| Fingerprint reader | 147 KB from a bulk endpoint, whole. **Only the transport**: no driver, no finger |
| Unplug, plug in, leave the page | the port goes to the next device; it comes back; all return to the PC |
| `DELAY=0.02`, `0.035`, `0.05` | pass, pass, smart card fails |
| Microphone (USB audio) | 5 s without a gap; with `LATE` 20/35/45: 1/0/0 gaps; with 60 the recording failed |
| Scanner in keyboard mode, 26 digits | 150 codes over three kinds of keyboard, 0 digits lost |
