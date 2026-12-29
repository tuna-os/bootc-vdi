#!/usr/bin/env bash
# record.sh: records the showcase clip. A desk PC (the real client image, in a VM)
# uses a real Corral, KubeVirt and Flight Control in kind. A person signs in, gets a
# desktop, walks away, and comes back after the desktop was updated.
# Usage: record.sh IMAGE    (needs what scripts/kind.sh needs, and qemu, nginx,
# ffmpeg, imagemagick and KVM)
#
# Two parts stand in for what a company has of its own: a sign-in page that asks
# for a name only, and a desktop image without a graphical system. The browser of
# the desk PC also gets a debugging port, so that the script can press buttons.
set -euo pipefail
client=$1
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=scripts/kind.sh
. "$here/../../scripts/kind.sh"
ROOT=$(cd "$here/../.." && pwd) # kind.sh takes it from the script that runs
work=$(mktemp -d)
out=${OUT:-$work/out}
mkdir -p "$out/frames"
port=18080

up
image
pool
# Not on 127.0.0.1: corral web then takes requests only for that name, and they
# come through the sign-in under the name that the desk PC uses.
DASHBOARD=0.0.0.0:18006
dashboard

say "Sign-in in front of Corral"
mkdir -p "$work/www"
cp "$here/signin.html" "$work/www/signin.html"
chmod 755 "$work" "$work/www"
chmod 644 "$work/www/signin.html"
sed -e "s|@WWW@|$work/www|g" -e "s|@PORT@|$port|g" -e "s|@DASHBOARD@|127.0.0.1:${DASHBOARD##*:}|g" \
  -e "s|@WORK@|$work|g" "$here/nginx.conf" >"$work/nginx.conf"
sudo nginx -c "$work/nginx.conf"
until_ok 30 "the sign-in page answers" curl -fsS -o /dev/null "http://127.0.0.1:$port/signin"

say "The desk PC"
cp "$here/forward.py" "$here/forward.service" "$work/"
printf 'SERVER=http://10.0.2.2:%s/desk\nIDLE=1\nINSECURE=yes\n' "$port" >"$work/corral-client.conf"
cat >"$work/Containerfile" <<FILE
FROM $client
COPY corral-client.conf /etc/corral-client.conf
COPY forward.py /usr/libexec/forward.py
COPY forward.service /usr/lib/systemd/system/forward.service
RUN systemctl enable forward.service && \\
    sed -i 's/--kiosk --incognito/--remote-debugging-port=9222 --kiosk --incognito/' /usr/bin/corral-client && \\
    sed -i '/DeveloperToolsAvailability/d' /etc/chromium/policies/managed/corral-client.json
FILE
sudo podman build -q -t localhost/client-showcase "$work"
truncate -s 14G "$work/disk.raw"
sudo podman run --rm --privileged --pid=host --security-opt label=disable -v /dev:/dev \
  -v /var/lib/containers:/var/lib/containers -v "$work:/work" localhost/client-showcase \
  bootc install to-disk --via-loopback --generic-image --filesystem ext4 --wipe /work/disk.raw
sudo chown "$(id -u)" "$work/disk.raw"
qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 3072 -display none \
  -drive "file=$work/disk.raw,format=raw,if=virtio" \
  -nic "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:9222-:9223" \
  -device virtio-vga,xres=1280,yres=800 -device virtio-keyboard-pci -device virtio-tablet-pci \
  -monitor "unix:$work/screen.sock,server,nowait" -monitor "unix:$work/keys.sock,server,nowait" &
qemu=$!
trap 'kill $qemu 2>/dev/null || true; sudo nginx -c "$work/nginx.conf" -s stop 2>/dev/null || true' EXIT

# The screen of the desk PC, every two seconds.
(
  until [ -S "$work/screen.sock" ]; do sleep 1; done
  n=0
  while kill -0 "$qemu" 2>/dev/null; do
    printf -v name '%05d' "$n"
    python3 "$here/monitor.py" "$work/screen.sock" "screendump $work/$name.ppm"
    sleep 1
    if [ -s "$work/$name.ppm" ]; then
      convert "$work/$name.ppm" "$out/frames/$name.png" 2>/dev/null || true
      rm -f "$work/$name.ppm"
    fi
    n=$((n + 1))
    sleep 1
  done
) &

say "A person at the desk"
export NS IMAGE FLEET POOL out
export KEYS=$work/keys.sock MONITOR=$here/monitor.py
export NODE_PATH=$WORK/node/node_modules
# The script asks for the fleet's next version with this.
export -f fleet
bash -c 'exec node "$1"' _ "$here/person.js"
desks status | tee "$out/status.txt"
touch "$out/done"
