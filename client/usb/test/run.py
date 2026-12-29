#!/usr/bin/env python3
"""Devices of a hospital's desk, made in software, go to a desktop.

    prepare.sh WORK /path/to/corral
    run.py WORK devices     # scanner, signature pad, printer, fingerprint, smart card
    run.py WORK sound       # a dictation microphone
    run.py WORK keys        # a scanner in keyboard mode, through the browser only

"pc" is a VM that plays the computer on the desk: Linux gadgets on a USB controller in
software (dummy_hcd), and a smart card reader that QEMU makes. corral-desk-usb runs in it.
"desk" plays the KubeVirt VM: four usb-redir ports, as KubeVirt gives. Between them are
the real `corral web` with its broker, and a real Chromium with the extension. Not real:
the devices, kubectl, virtctl and the sign-in in front of Corral.
"""
import glob
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
BOTH = "xhci-pci usbhid hid-generic evdev psmouse "
MODULES = {
    "pc": BOTH + "libcomposite dummy_hcd usb_f_acm usb_f_hid usb_f_printer usb_f_ss_lb virtio_net",
    "desk": BOTH + "cdc-acm usblp snd-usb-audio virtio_input virtio_net",
}
KEYBOARD = ("05010906a101050719e029e71500250175019508810295017508810395057501050819012905910295017503910395067508"
            "15002565050719002965810 0c0").replace(" ", "")
PAD = "0600ff0901a101150026ff0075089508090181020902910 2c0".replace(" ", "")

INIT = """#!/bin/sh
export PATH=/bin:/usr/bin:/usr/sbin HOME=/root
mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t devtmpfs dev /dev; mkdir -p /run
exec >/dev/ttyS0 2>&1 </dev/ttyS0
for m in %s; do modprobe $m $([ $m = dummy_hcd ] && echo num=7); done
ifconfig lo 127.0.0.1 up
ifconfig eth0 10.0.2.15 netmask 255.255.255.0 up 2>/dev/null
[ -x /gadgets ] && /gadgets
stty -echo
echo "=== ready"
sh
"""

# Real vendor and product IDs, and the shape of the real device where that is public.
# What is inside of the transfers is ours.
GADGETS = f"""#!/bin/sh
mount -t configfs none /sys/kernel/config
cd /sys/kernel/config/usb_gadget
n=0
gadget() {{ # NAME VENDOR PRODUCT MAKER MODEL FUNCTION
  mkdir $1 && cd $1; echo $2 >idVendor; echo $3 >idProduct
  mkdir strings/0x409 configs/c.1 functions/$6
  echo "$4" >strings/0x409/manufacturer; echo "$5" >strings/0x409/product
}}
plug() {{ ln -s functions/$1 configs/c.1/; echo dummy_udc.$n >UDC; n=$((n+1)); cd ..; }}
hid() {{ echo $2 >functions/$1/protocol; echo $2 >functions/$1/subclass; echo 8 >functions/$1/report_length
  echo $3 | xxd -r -p >functions/$1/report_desc; }}
gadget scanner 0x05e0 0x1701 Zebra "Scanner in serial mode" acm.0; plug acm.0
gadget pad 0x06a8 0x0043 Topaz "Signature pad" hid.0; hid hid.0 0 {PAD}; plug hid.0
gadget printer 0x0a5f 0x011c Zebra "Label printer" printer.0; plug printer.0
gadget finger 0x05ba 0x000a DigitalPersona "Fingerprint reader" SourceSink.0; echo 1 >functions/SourceSink.0/pattern; plug SourceSink.0
gadget badge 0x0c27 0x3bfa "rf IDEAS" "Badge reader in keyboard mode" hid.1; hid hid.1 1 {KEYBOARD}; plug hid.1
gadget wedge 0x05e0 0x1200 Zebra "Scanner in keyboard mode" hid.2; hid hid.2 1 {KEYBOARD}; plug hid.2
"""

POLICY = {"rules": [
    {"usb": "0c27:*", "to": "pc", "note": "people sign in with it"},
    {"usb": "05e0:1701", "to": "desktop"},
    {"usb": "06a8:*", "to": "desktop"},
    {"usb": "05ba:000a", "to": "desktop"},
    {"class": "07", "to": "desktop", "note": "label printers"},
    {"class": "0b", "to": "desktop", "note": "smart cards"},
    {"class": "03", "to": "desktop", "note": "too broad: keyboards must stay all the same"},
]}

KUBECTL = r"""#!/usr/bin/env python3
import json, sys, time
a = sys.argv[1:]
line = " ".join(a)
now = time.strftime("%Y-%m-%dT%H:%M:%S.000000Z", time.gmtime())
def vm(kind):
    spec = {"domain": {"devices": {"clientPassthrough": {}}}}
    m = {"name": "desk", "namespace": "vms", "labels": {"corral.dev/vdi-pool": "ward"}}
    if kind == "vmi":
        return {"kind": "VirtualMachineInstance", "metadata": m, "spec": spec, "status": {"phase": "Running"}}
    return {"kind": "VirtualMachine", "metadata": m, "spec": {"template": {"spec": spec}},
            "status": {"ready": True, "created": True, "printableStatus": "Running"}}
lease = {"metadata": {"name": "corral-vdi-desk", "resourceVersion": "1",
                      "labels": {"corral.dev/vdi-pool": "ward", "corral.dev/vdi-member": "desk"}},
         "spec": {"holderIdentity": "ana@example.com", "acquireTime": now, "renewTime": now, "leaseDurationSeconds": 3600}}
if "current-context" in line:
    print("prod")
what = a[a.index("get") + 1] if "get" in a else ""
name = a[a.index("get") + 2] if "get" in a and len(a) > a.index("get") + 2 else ""
if "jsonpath" in line or "-o name" in line or not what:
    sys.exit()
one = {"lease": lease, "vm": vm("vm"), "vmi": vm("vmi")}
if name in ("desk", "corral-vdi-desk"):
    print(json.dumps(one.get(what.rstrip("s"), {})))
elif "ignore-not-found" in line:
    pass
elif "vdi-ct-pool" in line or "reserved" in line:
    print('{"items":[]}')
else:
    print(json.dumps({"items": [one[k] for k in (w.rstrip("s") for w in what.split(",")) if k in one]}))
"""

# KubeVirt has four ports, and each connection takes a free one. DELAY is the time each
# way to a data centre further away.
VIRTCTL = r"""#!/usr/bin/env python3
import fcntl, os, queue, socket, sys, threading, time
work, delay = WORK, float(os.environ.get("DELAY", "0"))
vm, held = socket.socket(socket.AF_UNIX), None
if "usbredir" in sys.argv:
    for n in range(4):
        held = open(f"{work}/port{n}.lock", "w")
        try:
            fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            continue
        vm.connect(f"{work}/usb{n}.sock")
        break
    else:
        sys.exit("all USB ports of the VM are in use")
    listener = socket.create_server(("127.0.0.1", 0))
    print("User can connect usbredir client at: 127.0.0.1:%d" % listener.getsockname()[1], file=sys.stderr, flush=True)
else:
    vm.connect(f"{work}/vnc.sock")
    listener = socket.create_server(("127.0.0.1", int(sys.argv[sys.argv.index("--port") + 1])))
client, _ = listener.accept()
client.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
def copy(a, b):
    q = queue.Queue()
    def write():
        while item := q.get():
            time.sleep(max(0, item[0] - time.monotonic()))
            try:
                b.sendall(item[1])
            except OSError:
                break
        os._exit(0)
    threading.Thread(target=write, daemon=True).start()
    try:
        while data := a.recv(65536):
            q.put((time.monotonic() + delay, data))
    except OSError:
        pass
    q.put(None)
threading.Thread(target=copy, args=(client, vm), daemon=True).start()
copy(vm, client)
time.sleep(5)
"""


def check(what, ok, found=""):
    if not ok:
        raise SystemExit(f"FAIL - {what}\n{found}")
    print(f"ok - {what}", flush=True)


def fill(work, tree, version, role, programs):
    """A system in memory: busybox, some modules, and programs of this computer."""
    root = f"{work}/{role}"
    for d in ("bin", "proc", "sys", "dev", "tmp", "root", "etc", "run"):
        os.makedirs(f"{root}/{d}")
    busybox = shutil.which("busybox")
    shutil.copy(busybox, f"{root}/bin/busybox")
    for applet in subprocess.check_output([busybox, "--list"], text=True).split():
        if applet != "busybox":
            os.symlink("busybox", f"{root}/bin/{applet}")
    for p in programs:
        target = f"{root}/bin/{os.path.basename(p)}"
        if os.path.lexists(target):
            os.remove(target)
        shutil.copy(p, target)
        libraries = subprocess.run(["ldd", p], capture_output=True, text=True).stdout
        for library in re.findall(r"(/\S+) \(0x", libraries):
            os.makedirs(os.path.dirname(root + library), exist_ok=True)
            shutil.copy(library, root + library)
    for m in MODULES[role].split():
        shown = subprocess.run(["modprobe", "-d", tree, "-S", version, "--show-depends", m], capture_output=True, text=True)
        for line in shown.stdout.splitlines():
            if not line.startswith("insmod"):
                continue
            source = line.split()[1]
            target = root + re.sub(r"\.zst$", "", "/lib/modules" + source.split("/lib/modules", 1)[1])
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with open(target, "wb") as out:
                subprocess.run(["zstd", "-dc", source] if source.endswith(".zst") else ["cat", source], check=True, stdout=out)
    for index in ("order", "builtin", "builtin.modinfo"):
        shutil.copy(f"{tree}/lib/modules/{version}/modules.{index}", f"{root}/lib/modules/{version}/")
    subprocess.run(["depmod", "-b", root, version], check=True, stderr=subprocess.DEVNULL)
    # As the real one writes it, without the hubs.
    write(f"{root}/bin/lsusb", """#!/bin/sh
for d in /sys/bus/usb/devices/*; do
  [ -f $d/idVendor ] && [ "$(cat $d/idVendor)" != 1d6b ] && echo "ID $(cat $d/idVendor):$(cat $d/idProduct)"
done
true
""", 0o755)
    write(f"{root}/init", INIT % MODULES[role], 0o755)
    return root


def write(path, text, mode=0o644):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(text)
    os.chmod(path, mode)


def pack(root):
    subprocess.run(f"find . | cpio -o -H newc --quiet | gzip -1 >{root}.gz", shell=True, check=True, cwd=root)


class VM:
    def __init__(self, name, kernel, initrd, args):
        self.name, self.text, self.count = name, "", 0
        kvm = ["-accel", "kvm", "-cpu", "host"] if os.access("/dev/kvm", os.W_OK) else ["-accel", "tcg", "-cpu", "max"]
        self.process = subprocess.Popen(
            ["qemu-system-x86_64", *kvm, "-machine", "q35", "-m", "768", "-no-reboot", "-serial", "stdio", "-kernel", kernel,
             "-initrd", initrd, "-append", "console=ttyS0 loglevel=1 panic=1", "-device", "qemu-xhci,id=xhci,p2=8,p3=8", *args],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        threading.Thread(target=self.read, daemon=True).start()

    def read(self):
        while data := os.read(self.process.stdout.fileno(), 65536):
            self.text += data.decode("latin1").replace("\r", "")

    def wait(self, pattern, seconds, start=0):
        end = time.time() + seconds
        while time.time() < end:
            if match := re.search(pattern, self.text[start:], re.S):
                return match
            if self.process.poll() is not None:
                break
            time.sleep(0.05)
        raise SystemExit(f"FAIL - {self.name}: no {pattern!r} after\n{self.text[-3000:]}")

    def run(self, command, seconds=60):
        self.count += 1
        start, n = len(self.text), self.count
        self.process.stdin.write(f"echo A''A{n}; {command}; echo Z''Z{n}\n".encode())
        self.process.stdin.flush()
        return self.wait(rf"AA{n}\n(.*?)ZZ{n}\n", seconds, start)[1]

    def until(self, command, pattern, seconds=30, quiet=False):
        end = time.time() + seconds
        while not re.search(pattern, found := self.run(command)):
            if time.time() > end:
                if quiet:
                    return found
                raise SystemExit(f"FAIL - {self.name}: {command} never shows {pattern!r}, but\n{found}")
            time.sleep(0.5)
        return found

    def last(self):
        try:
            return f"{self.name}:\n" + self.run("dmesg | grep -vE \"reset|Using\" | tail -n 30; cat /tmp/log /tmp/pen", 10)
        except (OSError, SystemExit):
            return f"{self.name} does not answer"


class Browser:
    def __init__(self, extension):
        modules = subprocess.check_output(["npm", "root", "-g"], text=True).strip()
        self.process = subprocess.Popen(["node", f"{HERE}/browser.js", extension], text=True,
                                        env=dict(os.environ, NODE_PATH=modules), stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        json.loads(self.process.stdout.readline())

    def __call__(self, step, **rest):
        self.process.stdin.write(json.dumps({"step": step, **rest}) + "\n")
        self.process.stdin.flush()
        answer = json.loads(self.process.stdout.readline())
        if "error" in answer:
            raise SystemExit(f"FAIL - browser: {step}: {answer['error']}")
        return answer["ok"]

    def usb(self, test, seconds=30):
        """Waits until the page says what is expected of the devices, by USB ID."""
        end = time.time() + seconds
        while True:
            states = {d["usb"]: d["state"] for d in self("usb") or []}
            if test(states):
                return states
            if time.time() > end:
                raise SystemExit(f"FAIL - the page says {states}\n{self('logs')}\n{self('text')}")
            time.sleep(0.3)


def gateway(port, target):
    """Stands for the sign-in in front of Corral: a cookie says who the person is."""
    def one(client):
        head = b""
        while b"\r\n\r\n" not in head:
            if not (more := client.recv(65536)):
                return
            head += more
        head, rest = head.split(b"\r\n\r\n", 1)
        person = re.search(rb"person=([a-z]+)", head)
        lines = [l for l in head.split(b"\r\n") if not l.lower().startswith(b"tailscale-")]
        if b"upgrade: websocket" not in head.lower():
            lines = [l for l in lines if not l.lower().startswith(b"connection:")] + [b"Connection: close"]
        if person:
            lines.append(b"Tailscale-User-Login: " + person[1] + b"@example.com")
        try:
            server = socket.create_connection(("127.0.0.1", target))
        except OSError:
            client.close()
            return
        for s in (server, client):
            s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        server.sendall(b"\r\n".join(lines) + b"\r\n\r\n" + rest)

        def copy(a, b):
            try:
                while data := a.recv(65536):
                    b.sendall(data)
            except OSError:
                pass
            for s in (a, b):
                try:
                    s.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass
        threading.Thread(target=copy, args=(client, server), daemon=True).start()
        copy(server, client)

    listener = socket.create_server(("127.0.0.1", port), backlog=64)

    def loop():
        while True:
            threading.Thread(target=one, args=(listener.accept()[0],), daemon=True).start()
    threading.Thread(target=loop, daemon=True).start()


def free_port():
    with socket.create_server(("127.0.0.1", 0)) as s:
        return s.getsockname()[1]


class Bench:
    def __init__(self, base, work):
        self.base, self.work, self.stop, self.vms = base, work, [], []
        with open(f"{base}/version") as f:
            self.version = f.read().strip()
        self.kernel = f"{base}/tree/boot/vmlinuz-{self.version}"

    def corral(self, delay=0):
        fakes = f"{self.work}/fakes"
        write(f"{fakes}/kubectl", KUBECTL, 0o755)
        write(f"{fakes}/virtctl", VIRTCTL.replace("WORK", repr(self.work), 1), 0o755)
        inner, self.port = free_port(), free_port()
        env = dict(os.environ, HOME=f"{self.work}/home", PATH=f"{fakes}:{os.environ['PATH']}", DELAY=str(delay),
                   CORRAL_USB="1", CORRAL_AUTH_REQUIRED="1", CORRAL_ADMINS="root@example.com",
                   CORRAL_VDI_BROKER="1", CORRAL_VDI_NAMESPACES="vms")
        os.makedirs(env["HOME"], exist_ok=True)
        subprocess.run([f"{self.base}/bin/corral", "context", "add", "prod", "--backend", "kubevirt", "--context", "prod"],
                       env=env, check=True, stdout=subprocess.DEVNULL)
        log = open(f"{self.work}/corral.log", "w")
        self.stop.append(subprocess.Popen([f"{self.base}/bin/corral", "web", "--addr", f"127.0.0.1:{inner}",
                                           "--allowed-host", f"127.0.0.1:{self.port}"], env=env, stdout=log, stderr=log))
        gateway(self.port, inner)
        self.url = f"http://127.0.0.1:{self.port}"

    def vm(self, role, programs, args, extra=None):
        root = fill(self.work, f"{self.base}/tree", self.version, role, programs)
        if extra:
            extra(root)
        pack(root)
        v = VM(role, self.kernel, f"{root}.gz", args)
        self.stop.append(v.process)
        self.vms.append(v)
        return v

    def desk(self, programs=(), keyboard=(), extra=None):
        ports = []
        for n in range(4):
            ports += ["-chardev", f"socket,id=u{n},path={self.work}/usb{n}.sock,server=on,wait=off",
                      "-device", f"usb-redir,chardev=u{n}"]
        return self.vm("desk", [f"{self.base}/bin/probe", *programs],
                       [*ports, "-nic", "none", "-vnc", f"unix:{self.work}/vnc.sock" + os.environ.get("VNC", ""), *keyboard], extra)

    def browser(self, extension=f"{HERE}/../extension"):
        b = Browser(extension)
        self.stop.append(b.process)
        return b

    def close(self):
        for p in reversed(self.stop):
            p.kill()
            p.wait()


def devices(b):
    delay = float(os.environ.get("DELAY", "0"))
    b.corral(delay)
    agent = free_port()

    def pc_files(root):
        write(f"{root}/gadgets", GADGETS, 0o755)
        write(f"{root}/etc/corral-client.conf", f"SERVER={b.url}/desk\nINSECURE=yes\n")
        write(f"{root}/etc/corral-desk-usb.json", json.dumps(POLICY))

    def desk_files(root):
        shutil.copytree("/usr/lib/pcsc/drivers", f"{root}/usr/lib/pcsc/drivers", symlinks=False)
        for library in glob.glob("/usr/lib/x86_64-linux-gnu/libpcsclite*.so.1"):  # loaded by name, so ldd misses it
            os.makedirs(os.path.dirname(root + library), exist_ok=True)
            shutil.copy(library, root + library)
        write(f"{root}/etc/libccid_Info.plist", open("/etc/libccid_Info.plist").read())

    pc = b.vm("pc", [f"{b.base}/bin/probe", f"{b.base}/bin/corral-desk-usb"],
              ["-nic", f"user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:{agent}-:7017", "-display", "none",
               "-device", "usb-ccid,id=ccid", "-device",
               f"ccid-card-emulated,backend=certificates,cert1=badge1,cert2=badge2,cert3=badge3,db=sql:{b.base}/cards"], pc_files)
    libccid = subprocess.check_output("find /usr/lib/pcsc/drivers -name libccid.so*", shell=True, text=True).split()[0]
    desk = b.desk(["/usr/sbin/pcscd", "/usr/bin/opensc-tool", libccid], extra=desk_files)
    # The extension has the port of a real PC.
    with open(f"{HERE}/../extension/bridge.js") as f:
        js = f.read()
    write(f"{b.work}/extension/bridge.js", js.replace(":7017", f":{agent}"))
    shutil.copy(f"{HERE}/../extension/manifest.json", f"{b.work}/extension/")
    browser = b.browser(f"{b.work}/extension")

    pc.wait("=== ready", 150)
    desk.wait("=== ready", 150)
    print(pc.until("corral-desk-usb --list", r"(?s)(.*\n){7}"))
    found = pc.run("corral-desk-usb --list")
    check("the policy keeps the badge reader and both keyboards on the PC",
          re.search(r"pc +0c27:3bfa", found) and re.search(r"pc +05e0:1200", found), found)
    pc.run("(corral-desk-usb --listen 0.0.0.0:7017 >/tmp/log 2>&1 &)")
    pc.until("cat /tmp/log", "ready")

    # Somebody else first. Ana has the desktop.
    browser("person", name="bob", url=b.url)
    browser("open", url=f"{b.url}/desk")
    refused = browser("socket", path="/api/usb/vms/desk")
    browser("person", name="ana", url=b.url)
    browser("open", url=f"{b.url}/desk")
    opened = browser("socket", path="/api/usb/vms/desk")
    check("Corral opens the USB port of the desktop for Ana, who has it, and not for Bob",
          (refused, opened) == ("refused", "open"), (refused, opened))
    other = browser("socket", path=f"ws://127.0.0.1:{agent}/devices", page="data:text/html,another site")
    check("another site in the same browser cannot reach the devices of the PC", other == "refused", other)

    browser("open", url=f"{b.url}/desk")
    browser("click", selector="[data-vdi-open]")
    states = browser.usb(lambda s: list(s.values()).count("in the desktop") == 4)
    print("   the page says:", states)
    left = [usb for usb, state in states.items() if state != "in the desktop"]
    check("Ana's desktop gets four devices by itself, and a fifth finds no port", len(left) == 1, states)

    # The fifth gets a port when another device goes. Take one out that is not under test.
    done = set()

    def test(usb):
        if usb in done or states.get(usb) != "in the desktop":
            return
        done.add(usb)
        TESTS[usb](pc, desk)

    TESTS = {"05e0:1701": scanner, "06a8:0043": pad, "0a5f:011c": printer, "05ba:000a": finger, "08e6:4433": card}
    for usb in TESTS:
        test(usb)
    kept = pc.run("ls /sys/bus/usb/drivers/usbhid /sys/bus/usb/drivers/usblp /sys/bus/usb/drivers/cdc_acm 2>/dev/null | grep ':1[.]' | cut -d: -f1 | sort -u | wc -l").strip()
    check("the PC's own drivers have only the badge reader and the keyboard meanwhile",
          kept == str(2 + (left[0] in ("05e0:1701", "06a8:0043", "0a5f:011c"))), kept)

    name, usb = next((n, u) for n, u in (("scanner", "05e0:1701"), ("pad", "06a8:0043"), ("printer", "0a5f:011c")) if u in done)
    udc = pc.run(f"cat /sys/kernel/config/usb_gadget/{name}/UDC").strip()
    pc.run(f"echo '' >/sys/kernel/config/usb_gadget/{name}/UDC")
    states = browser.usb(lambda s: usb not in s and s.get(left[0]) == "in the desktop")
    check(f"a device that is pulled out leaves, and the one that waited ({left[0]}) gets its port", usb not in desk.run("lsusb"))
    test(left[0])
    check("all five kinds worked", len(done) == 5, done)
    # Free a port, then put the first one back.
    pc.run("echo '' >/sys/kernel/config/usb_gadget/finger/UDC")
    browser.usb(lambda s: "05ba:000a" not in s)
    pc.run(f"echo {udc} >/sys/kernel/config/usb_gadget/{name}/UDC")
    states = browser.usb(lambda s: s.get(usb) == "in the desktop")
    check("a device that is put in again goes to the desktop by itself", usb in desk.until("lsusb", usb))

    browser("open", url=f"{b.url}/desk")
    desk.until("lsusb; echo end", "^end\n", 20)
    pc.until("ls /sys/bus/usb/drivers/usbhid | grep -c :", "3")
    check("when Ana leaves the screen, the desktop has none and the PC has them back", True)
    print(pc.run("cat /tmp/log"))


def scanner(pc, desk):
    desk.until("ls /dev/ttyACM0", "^/dev/ttyACM0\n")
    desk.run("stty -F /dev/ttyACM0 raw -echo; (cat /dev/ttyACM0 >/tmp/scan &)")
    time.sleep(1)  # until the program really has the port open, which takes longer over a slow network
    code = "010030067890123410LOT42\x1d17271231"
    pc.run("stty -F /dev/ttyGS0 raw -echo")
    pc.run(f"printf '{code.replace(chr(29), chr(92) + '035')}\\r' >/dev/ttyGS0")
    found = desk.until("xxd -p /tmp/scan | tr -d '\\n'", (code + "\r").encode().hex())
    check("scanner in serial mode: a GS1 code arrives, with its control character", True, found)
    pc.run("(cat /dev/ttyGS0 >/tmp/beep &)")
    desk.run("printf 'BEEP\\r' >/dev/ttyACM0")
    pc.until("cat /tmp/beep", "BEEP")
    check("scanner in serial mode: the desktop can answer it", True)


def pad(pc, desk):
    desk.until("ls /dev/hidraw0", "^/dev/hidraw0\n")
    raw = "/dev/hidraw0"  # the only one there
    gadget = "hidg0"  # the first of GADGETS
    desk.run(f"(probe pen-read {raw} 400 >/tmp/pen 2>&1 &)")
    time.sleep(1)
    pc.run(f"timeout 20 probe pen-send /dev/{gadget} 400 5")
    found = desk.until("cat /tmp/pen", "reports 400")
    check("signature pad: 400 pen reports, 5 ms apart, none lost or out of order", "lost 0" in found, found)


def printer(pc, desk):
    lp = desk.until("ls /dev/usb/lp*", "^/dev/usb/lp[0-9]\n").strip()
    pc.run("(cat /dev/g_printer0 >/tmp/label &)")
    desk.run(f"(echo '^XA^FO50,50^BCN,100^FD0030067890^FS'; seq 1 4000; echo '^XZ') >/tmp/zpl; cat /tmp/zpl >{lp}", 60)
    want = desk.run("md5sum </tmp/zpl")
    try:
        pc.until("md5sum </tmp/label", want.split()[0])
    except SystemExit:
        check("label printer", False, want + pc.run("ls -l /tmp/label") + desk.run("ls -l /tmp/zpl"))
    check("label printer: a ZPL label of 19 KB arrives whole", True)


def finger(pc, desk):
    desk.until("lsusb", "05ba:000a")  # the page says so a second before the desktop has read its descriptors
    found = desk.run("probe image 05ba:000a 140000", 60)
    check(f"fingerprint reader: {found.strip()}", "right" in found, found)


def card(pc, desk):
    desk.run("mkdir -p /run/pcscd; (pcscd -f --info --disable-polkit >/tmp/pcscd 2>&1 &)")
    found = desk.until("opensc-tool -a 2>&1", "(?i)3b(:[0-9a-f]{2}){5}", 30, quiet=True)
    if "3b:" not in found:
        check("smart card", False, found + desk.run("cat /tmp/pcscd"))
    check(f"smart card: pcscd in the desktop reads its ATR, {found.strip().splitlines()[-1]}", True)


def main():
    base, name = os.path.abspath(sys.argv[1]), sys.argv[2]
    with tempfile.TemporaryDirectory(prefix="desk-usb-") as work:
        b = Bench(base, work)
        try:
            begin = time.time()
            {"devices": devices, "sound": sound, "keys": keys}[name](b)
            print(f"done in {time.time() - begin:.0f} seconds")
        except BaseException:
            print("\n".join(v.last() for v in b.vms))
            if os.path.exists(f"{work}/corral.log"):
                print(open(f"{work}/corral.log").read()[-3000:])
            raise
        finally:
            b.close()


def sound(b):
    late = os.environ.get("LATE", "0")
    conf = "/usr/share/alsa"
    desk = b.desk(["/usr/bin/arecord"], extra=lambda root: shutil.copytree(conf, root + conf, symlinks=False, ignore_dangling_symlinks=True))
    desk.wait("=== ready", 150)
    mic = subprocess.Popen([f"{b.base}/bin/microphone", f"{b.work}/usb0.sock", late], stdout=subprocess.PIPE, text=True)
    b.stop.append(mic)
    desk.until("cat /proc/asound/cards; lsusb", "USB-Audio")
    found = desk.run("arecord -q -D hw:0,0 -f S16_LE -r 16000 -c 1 -d 5 /tmp/a.wav 2>&1; ls -l /tmp/a.wav | wc -c", 60)
    data = bytes.fromhex(desk.run("tail -c +45 /tmp/a.wav | xxd -p | tr -d '\\n'", 60).strip())
    samples = [int.from_bytes(data[i:i + 2], "little", signed=True) for i in range(0, len(data) - 1, 2)]
    # The tone follows x[n+1] = 2 cos(w) x[n] - x[n-1]. A gap breaks that.
    import math
    k = 2 * math.cos(2 * math.pi * 440 / 16000)
    broken = [i for i in range(1, len(samples) - 1) if abs(k * samples[i] - samples[i - 1] - samples[i + 1]) > 6]
    gaps = sum(1 for i, at in enumerate(broken) if not i or at - broken[i - 1] > 16)
    print(f"   {len(samples) / 16000:.1f} s of sound, {gaps} gaps, loudest {max(map(abs, samples), default=0)}, held up to {late} ms", found)
    check("dictation microphone: Linux records its tone", len(samples) == 80000 and max(samples) > 11000, found)


def keys(b):
    kind = os.environ.get("KEYBOARD", "ps2")
    args = {"ps2": [], "usb": ["-device", "usb-kbd"], "virtio": ["-device", "virtio-keyboard-pci"]}[kind]
    b.corral()
    desk = b.desk(keyboard=args)
    browser = b.browser()
    desk.wait("=== ready", 150)
    name = {"ps2": "AT Translated", "usb": "QEMU USB Keyboard", "virtio": "QEMU Virtio Keyboard"}[kind]
    event = desk.until(f"grep -A5 '{name}' /proc/bus/input/devices", r"event\d+")
    event = re.search(r"event\d+", event)[0]
    browser("person", name="ana", url=b.url)
    browser("open", url=f"{b.url}/desk")
    browser("click", selector="[data-vdi-open]")
    browser("ready")
    time.sleep(3)
    digits = int(os.environ.get("DIGITS", "26"))
    text = ("01003006789012341726123110" * 20)[:digits]
    bad = 0
    want = [11 if c == "0" else int(c) + 1 for c in text]
    for pause in (10, 2, 0) if digits > 50 else (10, 4, 2, 1, 0):
        right, count = 0, 5 if digits > 50 else 10
        lost = 0
        for _ in range(count):
            desk.run(f"rm -f /tmp/keys; (probe keys /dev/input/{event} >/tmp/keys 2>&1 &)")
            desk.until("ls -l /proc/[0-9]*/fd 2>/dev/null | grep -c input/event", "[1-9]")
            browser("type", text=text, pause=pause)
            desk.until("cat /tmp/keys | wc -w", f"^{len(want)}\n", 8, quiet=True)
            got = [int(x) for x in desk.run("cat /tmp/keys; killall probe").split() if x.isdigit()]
            right += got == want
            lost += len(want) - len(got)
            if got != want and os.environ.get("SHOW"):
                print("   wanted", want, "\n   got   ", got)
        print(f"   {kind}: {pause} ms between changes of a key: {right} of {count} codes right, {lost} of {count * len(want)} digits lost", flush=True)
        bad += count - right
    check(f"scanner in keyboard mode, through the browser to a {kind} keyboard: each code of {digits} digits arrives", bad == 0, bad)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))
    main()
