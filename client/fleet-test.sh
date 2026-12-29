#!/usr/bin/env bash
# The computer on the desk in a fleet: it joins a Flight Control in kind, gets its
# settings, and updates at the hours that the fleet allows.
# Usage: fleet-test.sh IMAGE    (needs what test.sh needs, and docker, kind, kubectl, helm)
set -euo pipefail
image=$1
here=$(cd "$(dirname "$0")" && pwd)
export WORK=${WORK:-${XDG_CACHE_HOME:-$HOME/.cache}/corral-client-kind}
CLUSTER=${CLUSTER:-corral-client}
IMAGE=ghcr.io/tuna-os/corral-client-test # everywhere the name of the image; it does not exist there
# shellcheck source=scripts/kind.sh
. "$here/../scripts/kind.sh"
work=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; sudo rm -rf "$work"; down' EXIT
# shellcheck source=client/vm.sh
. "$here/vm.sh"

cluster
say "Flight Control"
flight_control
get_cli
until_ok 120 "sign-in to Flight Control" sign_in

say "The image, for this Flight Control"
flightctl certificate request --expiration=1d --output-dir "$work" >"$work/agent.yaml"
printf 'spec-fetch-interval: 0m5s\nstatus-update-interval: 0m5s\n' >>"$work/agent.yaml"
name=$(registry)/${IMAGE#*/}
cat >"$work/registry.conf" <<CONF
[[registry]]
prefix = "$IMAGE"
location = "$IMAGE"
[[registry.mirror]]
location = "$name"
insecure = true
CONF
console "$work"
printf 'f+ /etc/hosts - - - - 127.0.0.1 localhost\\n%s agent-api.%s\\n\n' "$(node_ip)" "$DOMAIN" >"$work/hosts.conf"
cat >"$work/Containerfile" <<FILE
FROM $image
COPY agent.yaml /etc/flightctl/config.yaml
COPY registry.conf /etc/containers/registries.conf.d/50-corral-test.conf
COPY hosts.conf /usr/lib/tmpfiles.d/corral-test-hosts.conf
COPY console.conf /usr/lib/systemd/journald.conf.d/console.conf
FILE
sudo podman build -q -t "$name:v1" "$work"
printf 'FROM %s:v1\nRUN echo 2 >/usr/share/corral-version\n' "$name" | sudo podman build -q -t "$name:v2" --pull=never -
sudo podman push -q --tls-verify=false "$name:v1"
sudo podman push -q --tls-verify=false "$name:v2"

# fleet TAG HOUR: the version for the computers, from this hour on, for two hours.
fleet() {
  jq -n --arg image "$IMAGE:$1" --arg at "0 $2 * * *" --arg conf "SERVER=http://10.0.2.2:$port/
IDLE=0
INSECURE=yes
" '{
    apiVersion: "flightctl.io/v1beta1", kind: "Fleet", metadata: {name: "desks"},
    spec: {
      selector: {matchLabels: {place: "desk"}},
      template: {spec: {
        os: {image: $image},
        config: [{name: "server", inline: [{path: "/etc/corral-client.conf", content: $conf}]}],
        updatePolicy: {updateSchedule: {at: $at, timeZone: "UTC", startGraceDuration: "2h"}}}}}}' |
    flightctl apply -f -
}
hour() { date -u -d "$1 hours" +%-H; } # the hour in so many hours
device() { flightctl get devices -o json | jq -e '.items[0].status'; }
request() { flightctl get enrollmentrequests -o json | jq -er '.items[0].metadata.name'; }
runs() { device | jq -e --arg image "$IMAGE:$1" '.os.image == $image and .updated.status == "UpToDate"'; }
waits() { grep -aq "update policy not ready" "$work/serial.log"; } # the agent says so
boot_id() { device | jq -r .systemInfo.bootID; }
opened() { grep -c "page=1" "$work/server.log" || true; }
again() { [ "$(opened)" -gt "$1" ]; }

say "A new computer"
fleet v1 "$(hour 0)"
serve
boot "$name:v1" 20 "$IMAGE:v1"
without_settings
until_ok 300 "it asks to join" request
flightctl approve -l place=desk "enrollmentrequest/$(request)"
until_said 300 "the fleet brings the address, and the page opens" "page=1&person=nobody"
until_ok 300 "it runs the fleet's version" runs v1
sleep 45
[ "$(opened)" = 1 ] || fail "it restarted although it has the version of the fleet"
ok "it did not need a restart for that"

say "An update"
boot=$(boot_id)
seen=$(opened)
fleet v2 "$(hour 12)"
until_ok 600 "the update waits for the hours of the fleet" waits
sleep 150
[ "$(boot_id)" = "$boot" ] || fail "it restarted outside the hours of the fleet"
[ "$(opened)" = "$seen" ] || fail "the page began anew outside the hours of the fleet"
runs v2 >/dev/null && fail "it has the new version outside the hours of the fleet"
ok "the person can work on meanwhile"
fleet v2 "$(hour 0)"
until_ok 900 "in its hour, it runs the new version" runs v2
[ "$(boot_id)" != "$boot" ] || fail "it did not restart"
until_ok 180 "the page opens again by itself" again "$seen"
sleep 5
picture updated
awk "BEGIN {exit !($(share '#1c71d8') > 0.99)}" || fail "the page does not fill the screen"
ok "it fills the screen"
