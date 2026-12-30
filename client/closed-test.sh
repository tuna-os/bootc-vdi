#!/usr/bin/env bash
# The computer on the desk at a site without internet, where the server has a
# certificate of the site's own CA.
# Usage: closed-test.sh IMAGE    (needs what test.sh needs, and openssl and nc)
set -euo pipefail
image=$1
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; sudo rm -rf "$work"' EXIT
# shellcheck source=client/vm.sh
. "$here/vm.sh"
at=10.0.2.100 # the only thing that the VM reaches

# certificate NAME: a CA, and a certificate of it for that address.
certificate() {
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=$1 CA" -keyout "$work/$1-ca.key" -out "$work/$1-ca.crt" 2>/dev/null
  openssl req -newkey rsa:2048 -nodes -subj "/CN=$1" -keyout "$work/$1.key" -out "$work/$1.csr" 2>/dev/null
  openssl x509 -req -in "$work/$1.csr" -CA "$work/$1-ca.crt" -CAkey "$work/$1-ca.key" -CAcreateserial -days 2 \
    -extfile <(printf 'subjectAltName=IP:%s\nextendedKeyUsage=serverAuth\n' "$at") -out "$work/$1.crt" 2>/dev/null
}
certificate site
certificate stranger
python3 "$here/test-server.py" "$port" "$work/site.crt" "$work/site.key" >"$work/server.log" 2>&1 &
python3 "$here/test-server.py" "$((port + 1))" "$work/stranger.crt" "$work/stranger.key" >"$work/stranger.log" 2>&1 &

# First a server whose CA nobody told it, then the one of the site.
echo "SERVER=https://$at:8444/" >"$work/stranger.conf"
echo "SERVER=https://$at:8443/" >"$work/site.conf"
console "$work"
cat >"$work/closed.sh" <<SCRIPT
#!/usr/bin/bash
sleep 30
curl -sS -m 10 -o /dev/null https://quay.io/ 2>/dev/null && echo "closed-test: a way out" || echo "closed-test: no way out"
cp /usr/share/stranger.conf /etc/corral-client.conf
sleep 60
echo "closed-test: now the site"
cp /usr/share/site.conf /etc/corral-client.conf
SCRIPT
cat >"$work/closed.service" <<UNIT
[Service]
Type=oneshot
ExecStart=/usr/bin/bash /usr/share/closed.sh
[Install]
WantedBy=graphical.target
UNIT
cat >"$work/Containerfile" <<FILE
FROM $image
COPY site-ca.crt /etc/pki/ca-trust/source/anchors/site.pem
RUN update-ca-trust
COPY stranger.conf site.conf closed.sh /usr/share/
COPY closed.service /usr/lib/systemd/system/closed-test.service
RUN systemctl enable closed-test.service
COPY console.conf /usr/lib/systemd/journald.conf.d/console.conf
FILE
sudo podman build -q -t localhost/client-closed-test "$work"
NIC="restrict=on,guestfwd=tcp:$at:8443-cmd:nc 127.0.0.1 $port,guestfwd=tcp:$at:8444-cmd:nc 127.0.0.1 $((port + 1))" \
  boot localhost/client-closed-test 12

without_settings
end=$((SECONDS + 240))
until grep -aq "closed-test: now the site" "$work/serial.log"; do
  [ $SECONDS -lt $end ] || fail "the settings do not come"
  sleep 1
done
grep -aq "closed-test: no way out" "$work/serial.log" || fail "the VM has internet"
echo "ok - it has no internet"
[ -s "$work/stranger.log" ] || fail "it did not try the first server"
if grep -q "page=1" "$work/stranger.log"; then fail "it opened a server whose CA it does not know"; fi
echo "ok - it does not trust a server whose CA it does not know"
until_said 120 "it trusts the CA of the site, and the page opens" "page=1&person=nobody"
sleep 5
picture closed
awk "BEGIN {exit !($(share '#1c71d8') > 0.99)}" || fail "something else is on the screen"
echo "ok - nothing else is on the screen"
