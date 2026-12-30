# shellcheck shell=bash
# vm.sh: the parts that test.sh and fleet-test.sh have in common. The one that takes
# it sets work, a folder that is its own, and here, this folder.
port=18080
: "${work:?}" "${here:?}"
mkdir -p "${SHOTS:=$work/shots}"

fail() {
  echo "FAIL - $*" >&2
  if declare -F device >/dev/null; then device >&2 || true; fi
  cat "$work/server.log" >&2 || true
  grep -aiE "gdm|gnome|kiosk|corral|chrom|desk|mutter|fail" "$work/serial.log" | cut -c1-300 | tail -n 150 >&2 || true
  picture last || true
  # Small enough for the log, for whoever cannot get the pictures.
  convert "$work/screen.ppm" -resize 640x -quality 40 jpg:- | base64 -w 200 | sed 's/^/jpg /' >&2 || true
  exit 1
}
until_said() { # SECONDS NAME PATTERN: waits until the page has said it
  local end=$((SECONDS + $1))
  until grep -qE "$3" "$work/server.log"; do
    [ $SECONDS -lt $end ] || fail "$2"
    sleep 2
  done
  echo "ok - $2"
}
monitor() { python3 - "$work/monitor" "$@" <<'PY'
import socket, sys, time
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
for line in sys.argv[2:]:
    s.sendall(line.encode() + b"\n")
    time.sleep(0.5)
PY
}
picture() { # NAME
  monitor "screendump $work/screen.ppm"
  sleep 1
  convert "$work/screen.ppm" "$SHOTS/$1.png"
}
# share COLOR: how much of the last picture has it, from 0 to 1.
share() { convert "$work/screen.ppm" -fuzz 3% -fill white -opaque "$1" -fill black +opaque white -format '%[fx:mean]' info:; }
# without_settings: the screen says that there are none.
without_settings() {
  local end=$((SECONDS + 120))
  until [ -S "$work/monitor" ] && picture setup 2>/dev/null && awk "BEGIN {exit !($(share '#241f31') > 0.8)}"; do
    [ $SECONDS -lt $end ] || fail "without settings, the screen does not say so"
    sleep 3
  done
  echo "ok - without settings, the screen says so"
  [ ! -s "$work/server.log" ] || fail "it opened a page that nobody named"
}

serve() { python3 "$here/test-server.py" "$port" >"$work/server.log" 2>&1 & }

# console FOLDER: the log of the system goes to the serial port.
console() { printf '[Journal]\nForwardToConsole=yes\nTTYPath=/dev/ttyS0\nMaxLevelConsole=info\n' >"$1/console.conf"; }

# boot IMAGE GB [NAME]: installs the image on a disk of its own and starts it in a VM.
# NAME is where the system looks for updates, if not at IMAGE. NIC adds to its network.
boot() {
  truncate -s "$2G" "$work/disk.raw"
  sudo podman run --rm --privileged --pid=host --security-opt label=disable -v /dev:/dev \
    -v /var/lib/containers:/var/lib/containers -v "$work:/work" "$1" \
    bootc install to-disk --via-loopback --generic-image --filesystem ext4 --wipe \
    --karg console=ttyS0 ${3:+--target-imgref "$3"} /work/disk.raw
  sudo chown "$(id -u)" "$work/disk.raw"
  qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 4096 -display none \
    -drive "file=$work/disk.raw,format=raw,if=virtio" -nic "user,model=virtio-net-pci${NIC:+,$NIC}" \
    -device virtio-vga,xres=1280,yres=800 -device virtio-keyboard-pci -device virtio-tablet-pci \
    -serial "file:$work/serial.log" -monitor "unix:$work/monitor,server,nowait" &
}
