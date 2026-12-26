#!/usr/bin/env bash
# Boots the image of the computer on a desk in a VM and looks at its screen.
# Usage: test.sh IMAGE    (needs KVM, qemu, podman through sudo, python3)
set -euo pipefail
image=$1
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; sudo rm -rf "$work"' EXIT
port=18080

fail() {
  echo "FAIL - $*" >&2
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
  mkdir -p "${SHOTS:-$work/shots}"
  monitor "screendump $work/screen.ppm"
  sleep 1
  convert "$work/screen.ppm" "${SHOTS:-$work/shots}/$1.png"
}

python3 "$here/test-server.py" "$port" >"$work/server.log" 2>&1 &

# The settings come a while after the start, as a fleet brings them. The log of the kiosk goes to the serial port.
printf 'SERVER=http://10.0.2.2:%s/\nIDLE=1\n' "$port" >"$work/corral-client.conf"
printf '[Journal]\nForwardToConsole=yes\nTTYPath=/dev/ttyS0\nMaxLevelConsole=info\n' >"$work/console.conf"
cat >"$work/fleet.service" <<UNIT
[Service]
Type=oneshot
ExecStart=/usr/bin/sleep 60
ExecStart=/usr/bin/cp /usr/share/corral-client.conf /etc/corral-client.conf
[Install]
WantedBy=graphical.target
UNIT
cat >"$work/Containerfile" <<FILE
FROM $image
COPY corral-client.conf /usr/share/corral-client.conf
COPY fleet.service /usr/lib/systemd/system/test-fleet.service
RUN systemctl enable test-fleet.service
COPY console.conf /usr/lib/systemd/journald.conf.d/console.conf
FILE
sudo podman build -q -t localhost/client-test "$work"
truncate -s 12G "$work/disk.raw"
sudo podman run --rm --privileged --pid=host --security-opt label=disable -v /dev:/dev \
  -v /var/lib/containers:/var/lib/containers -v "$work:/work" localhost/client-test \
  bootc install to-disk --via-loopback --generic-image --filesystem ext4 --wipe \
  --karg console=ttyS0 /work/disk.raw
sudo chown "$(id -u)" "$work/disk.raw"

qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 4096 -display none \
  -drive "file=$work/disk.raw,format=raw,if=virtio" -nic user,model=virtio-net-pci \
  -device virtio-vga,xres=1280,yres=800 -device virtio-keyboard-pci -device virtio-tablet-pci \
  -serial "file:$work/serial.log" -monitor "unix:$work/monitor,server,nowait" &

share() { convert "$work/screen.ppm" -fuzz 3% -fill white -opaque "$1" -fill black +opaque white -format '%[fx:mean]' info:; }
end=$((SECONDS + 120))
until [ -S "$work/monitor" ] && picture setup 2>/dev/null && awk "BEGIN {exit !($(share '#241f31') > 0.8)}"; do
  [ $SECONDS -lt $end ] || fail "without settings, the screen does not say so"
  sleep 3
done
echo "ok - without settings, the screen says so"
[ ! -s "$work/server.log" ] || fail "it opened a page that nobody named"
until_said 200 "the page opens by itself when the settings come" "page=1&person=nobody"
grep -qE "width=([0-9]+)&height=([0-9]+)&screen=\1x\2 " "$work/server.log" || fail "the page does not fill the screen"
echo "ok - it fills the screen"
sleep 5
picture page
blue=$(share '#1c71d8')
awk "BEGIN {exit !($blue > 0.99)}" || fail "only $blue of the screen is the page"
echo "ok - nothing else is on the screen"

monitor "sendkey k"
until_said 30 "a key gets to the page" "key=k"
seen=$(grep -c "page=1" "$work/server.log")
[ "$seen" = 1 ] || fail "the page opened $seen times"
# Now the page has a cookie of Ana. After a minute without a key, Ana is gone.
sleep 100
[ "$(grep -c "page=1&person=nobody" "$work/server.log")" = 2 ] || fail "the browser did not begin anew: $(grep page=1 "$work/server.log")"
echo "ok - after a minute alone, the next person finds nothing of the last one"
sleep 100
[ "$(grep -c "page=1" "$work/server.log")" = 2 ] || fail "it begins anew although nobody was there"
echo "ok - it stays as it is while nobody is there"
monitor "sendkey k" "sendkey alt-f4"
end=$((SECONDS + 40))
until [ "$(grep -c "page=1&person=nobody" "$work/server.log")" = 3 ]; do
  [ $SECONDS -lt $end ] || fail "after Alt+F4 there is no new browser"
  sleep 2
done
echo "ok - Alt+F4 signs the person out"
# For whoever cannot get the pictures.
convert "${SHOTS:-$work/shots}/setup.png" -resize 640x -quality 50 jpg:- | base64 -w 200 | sed 's/^/jpg /'
