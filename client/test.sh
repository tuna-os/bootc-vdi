#!/usr/bin/env bash
# Boots the image of the computer on a desk in a VM and looks at its screen.
# Usage: test.sh IMAGE    (needs KVM, qemu, podman through sudo, python3)
set -euo pipefail
image=$1
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; sudo rm -rf "$work"' EXIT
# shellcheck source=client/vm.sh
. "$here/vm.sh"

serve

[ "$(sudo podman run --rm "$image" systemctl is-enabled bootc-fetch-apply-updates.timer || true)" = masked ] ||
  fail "the system would update and restart by itself"
echo "ok - it does not update by itself"

# The settings come a while after the start, as a fleet brings them: first an address
# without TLS, then the same with the line that allows it.
printf 'SERVER=http://10.0.2.2:%s/\nIDLE=1\n' "$port" >"$work/insecure.conf"
{ cat "$work/insecure.conf"; echo INSECURE=yes; } >"$work/corral-client.conf"
console "$work"
cat >"$work/fleet.service" <<UNIT
[Service]
Type=oneshot
ExecStart=/usr/bin/sleep 60
ExecStart=/usr/bin/cp /usr/share/insecure.conf /etc/corral-client.conf
ExecStart=/usr/bin/sleep 40
ExecStart=/usr/bin/cp /usr/share/corral-client.conf /etc/corral-client.conf
[Install]
WantedBy=graphical.target
UNIT
cat >"$work/Containerfile" <<FILE
FROM $image
COPY insecure.conf corral-client.conf /usr/share/
COPY fleet.service /usr/lib/systemd/system/test-fleet.service
RUN systemctl enable test-fleet.service
COPY console.conf /usr/lib/systemd/journald.conf.d/console.conf
FILE
sudo podman build -q -t localhost/client-test "$work"
boot localhost/client-test 12

without_settings
end=$((SECONDS + 150))
until grep -aq "not opened: the address is not https" "$work/serial.log"; do
  [ $SECONDS -lt $end ] || fail "it does not refuse an address without TLS"
  sleep 2
done
sleep 12
picture insecure
[ ! -s "$work/server.log" ] || fail "it opened an address without TLS"
awk "BEGIN {exit !($(share '#241f31') > 0.8)}" || fail "the screen does not say why it opens no page"
echo "ok - it does not open an address without TLS"
until_said 200 "the page opens by itself when the settings come" "page=1&person=nobody"
until_said 30 "it fills the screen" "size=([0-9]+x[0-9]+)&screen=\1 "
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
convert "$SHOTS/setup.png" -resize 640x -quality 50 jpg:- | base64 -w 200 | sed 's/^/jpg /'
