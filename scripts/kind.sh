#!/usr/bin/env bash
# kind.sh: Flight Control, KubeVirt and Corral together in one kind cluster, to
# try this plugin on one machine. docs/design.md says what it is for.
#
#   scripts/kind.sh up      # cluster, KubeVirt, Flight Control, a registry
#   scripts/kind.sh image   # a bootc desktop image with the agent
#   scripts/kind.sh pool    # Corral makes a pool from the image, and it joins
#   scripts/kind.sh test    # people come and go while the image changes
#   scripts/kind.sh closed  # a new cluster that never had internet, after up
#   scripts/kind.sh disk    # a pool from a finished disk in our registry, after closed
#   scripts/kind.sh fresh   # a pool with a new desktop for each session
#   scripts/kind.sh desktop # the same with a real desktop: GNOME, accounts and
#                           # home disks. It makes its own image
#   scripts/kind.sh down    # delete the cluster and the registry
#
# test needs pool. fresh and desktop need up only, and fresh needs image.
#
# Needs Linux with KVM, docker, kubectl, kind, helm, jq, git, go, node, and podman
# through sudo. `up` adds one line to /etc/hosts for the API's name. About 12 GB
# of memory and 60 GB of disk.
# This is for tests only: the registry has no TLS and no sign-in.
set -euo pipefail

CLUSTER=${CLUSTER:-bootc-vdi}
KUBEVIRT_VERSION=${KUBEVIRT_VERSION:-v1.8.2}
FLIGHTCTL_VERSION=${FLIGHTCTL_VERSION:-1.4.2}
CSI_VERSION=${CSI_VERSION:-v1.18.0}
CDI_VERSION=${CDI_VERSION:-v1.62.0}
SNAPSHOTTER_VERSION=${SNAPSHOTTER_VERSION:-v8.7.1}
GRYPE_VERSION=${GRYPE_VERSION:-0.124.0}
BASE_IMAGE=${BASE_IMAGE:-quay.io/centos-bootc/centos-bootc:stream9}
WORK=${WORK:-${XDG_CACHE_HOME:-$HOME/.cache}/bootc-vdi-kind}
DOMAIN=fc.test
API=https://api.$DOMAIN:30443
REGISTRY=$CLUSTER-registry
NS=desks
POOL=office
FLEET=office
SIZE=2
PLAYWRIGHT_VERSION=${PLAYWRIGHT_VERSION:-1.63.0}
DASHBOARD=127.0.0.1:18006
# The image has this name everywhere, and the VMs get it from the registry here
# through a mirror setting. It does not exist on ghcr.io.
IMAGE=ghcr.io/tuna-os/bootc-vdi-test
GNOME_IMAGE=ghcr.io/tuna-os/bootc-vdi-gnome-test
ROOT=$(cd "$(dirname "$0")/.." && pwd)
# The Corral of the release.
CORRAL_COMMIT=${CORRAL_COMMIT:-$(sed -n 's/^ARG CORRAL_COMMIT=//p' "$ROOT/Containerfile.follow")}

export KUBECONFIG=$WORK/kubeconfig
export XDG_CONFIG_HOME=$WORK/config # keeps this sign-in apart from your own
export CORRAL_PLUGIN_DIR=$WORK/plugins
PATH=$WORK/bin:$PATH
mkdir -p "$WORK/bin" "$XDG_CONFIG_HOME" "$CORRAL_PLUGIN_DIR"
# closed leaves this: the name of our copy, and the CA of our registry.
CLOSED=()
if [ -f "$WORK/builder" ]; then
  CORRAL_BOOTC_BUILDER_IMAGE=$(<"$WORK/builder")
  export CORRAL_BOOTC_BUILDER_IMAGE CORRAL_BOOTC_CA_FILE=$WORK/site/ca.crt
  CLOSED=(--builder-image "$CORRAL_BOOTC_BUILDER_IMAGE" --registry-ca "$CORRAL_BOOTC_CA_FILE")
fi

say() { printf '\n== %s (%ss)\n' "$*" "$SECONDS"; }
ok() { echo "ok - $*"; }
fail() { echo "FAIL - $*" >&2; exit 1; }

# until_ok SECONDS WHAT COMMAND...: runs COMMAND until it succeeds.
until_ok() {
  local end=$((SECONDS + $1)) what=$2
  shift 2
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$end" ] || fail "$what did not happen in time"
    sleep 5
  done
  ok "$what"
}

ip_of() { docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$1"; }
node_ip() { ip_of "$CLUSTER-control-plane"; }
registry() { echo "$(ip_of "$REGISTRY"):5000"; }
# mirror: where the builds get ghcr.io. After closed, it has a certificate of our own CA.
mirror() { if [ -f "$WORK/builder" ]; then echo "$(ip_of "$REGISTRY-tls"):5000"; else registry; fi; }

kubevirt() {
  local from=https://github.com/kubevirt/kubevirt/releases/download/$KUBEVIRT_VERSION
  kubectl apply -f "$from/kubevirt-operator.yaml" >/dev/null
  kubectl apply -f "$from/kubevirt-cr.yaml"
  # With this set, KubeVirt does not use /dev/kvm even where there is one.
  local emulate=true
  [ ! -e /dev/kvm ] || emulate=false
  # Corral's clones are KubeVirt snapshots.
  kubectl -n kubevirt patch kubevirt kubevirt --type merge \
    -p '{"spec":{"configuration":{"developerConfiguration":{"useEmulation":'$emulate',"featureGates":["Snapshot"]}}}}'
}

# kind's own storage has no snapshots. This is the CSI project's test driver.
storage() {
  local dir
  dir=$(mktemp -d "$WORK/csi.XXXX")
  # Not with kubectl's own download: it ends after 27 seconds, and has no second try.
  curl -fsSL --retry 5 --retry-all-errors -o "$dir/snapshotter.tar.gz" \
    "https://github.com/kubernetes-csi/external-snapshotter/archive/refs/tags/$SNAPSHOTTER_VERSION.tar.gz"
  mkdir "$dir/snapshotter"
  tar -xzf "$dir/snapshotter.tar.gz" -C "$dir/snapshotter" --strip-components=1
  kubectl apply -k "$dir/snapshotter/client/config/crd" >/dev/null
  kubectl apply -k "$dir/snapshotter/deploy/kubernetes/snapshot-controller" >/dev/null
  git clone -q --depth 1 --branch "$CSI_VERSION" https://github.com/kubernetes-csi/csi-driver-host-path "$dir/driver"
  "$dir/driver/deploy/kubernetes-latest/deploy.sh" >"$WORK/csi.log" 2>&1 || { tail -40 "$WORK/csi.log"; fail "the storage driver"; }
  # It packs whole disks and compresses them. For the disk of a real desktop that takes
  # longer than the five minutes that KubeVirt gives a snapshot, and than the minute
  # after which two of its helpers give up. So its tar leaves out the empty parts, and
  # does not compress.
  cat >"$dir/tar" <<'TAR'
#!/bin/sh
PATH=/usr/sbin:/usr/bin:/sbin:/bin
case $1 in
  czf) shift; exec tar -cSf "$@" ;;
  zxvf) shift; exec tar -xvf "$@" ;;
esac
exec tar "$@"
TAR
  kubectl create configmap csi-hostpath-tar --from-file="$dir/tar"
  kubectl get statefulset csi-hostpathplugin -o json | jq '
    .spec.template.spec |= (
      .volumes += [{name: "tar", configMap: {name: "csi-hostpath-tar", defaultMode: 493}}] |
      (.containers[] | select(.name == "hostpath").volumeMounts) += [{name: "tar", mountPath: "/usr/local/bin/tar", subPath: "tar"}] |
      (.containers[] | select(.name == "csi-snapshotter" or .name == "csi-provisioner").args) += ["--timeout=15m"])' |
    kubectl replace -f -
  kubectl rollout status statefulset/csi-hostpathplugin --timeout=5m
  kubectl apply -f "$dir/driver/examples/csi-storageclass.yaml"
  rm -rf "$dir"
}

# The names of this test, for the VMs too.
dns() {
  local names file=$WORK/Corefile
  names="$(node_ip) agent-api.$DOMAIN"
  kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}' >"$file"
  grep -q "agent-api" "$file" ||
    sed -i "s/^ *kubernetes .*/    hosts {\n        $names\n        fallthrough\n    }\n&/" "$file"
  kubectl -n kube-system create configmap coredns --from-file=Corefile="$file" --dry-run=client -o yaml |
    kubectl replace -f -
  kubectl -n kube-system rollout restart deployment coredns
}

# Corral from its source, and this plugin.
corral_tools() {
  local dir=$WORK/corral
  [ -d "$dir" ] || git clone -q --filter=blob:none https://github.com/tuna-os/corral "$dir"
  git -C "$dir" checkout -q "$CORRAL_COMMIT"
  (cd "$dir" && export GOTOOLCHAIN=auto && go build -o "$WORK/bin/corral" . &&
    go build -tags bootc -o "$CORRAL_PLUGIN_DIR/" ./cmd/corral-bootc ./cmd/corral-vdi)
  (cd "$ROOT" && CGO_ENABLED=0 go build -o "$CORRAL_PLUGIN_DIR/" ./cmd/corral-bootc-vdi)
  # Corral starts and stops VMs with it.
  curl -fsSL -o "$WORK/bin/virtctl" \
    "https://github.com/kubevirt/kubevirt/releases/download/$KUBEVIRT_VERSION/virtctl-$KUBEVIRT_VERSION-linux-amd64"
  chmod +x "$WORK/bin/virtctl"
  corral context add test --backend kubevirt --context "kind-$CLUSTER"
  corral context use test
}

flight_control() {
  # The chart's own NodePort mode: no gateway and no certificate manager.
  cat >"$WORK/values.yaml" <<YAML
global:
  baseDomain: $DOMAIN
  auth: {type: k8s}
ui: {enabled: false}
cliArtifacts: {enabled: false}
imageBuilderApi: {enabled: false}
imageBuilderWorker: {enabled: false}
alertmanager: {enabled: false}
alertmanagerProxy: {enabled: false}
alertExporter: {enabled: false}
remoteAccess: {enabled: false}
dev:
  exposeServicesMethod: nodePort
  nodePorts: {api: 30443, agent: 30444, ui: 30445, cliArtifacts: 30446, imagebuilderApi: 30447}
YAML
  helm upgrade --install flightctl oci://quay.io/flightctl/charts/flightctl \
    --version "$FLIGHTCTL_VERSION" -n flightctl --create-namespace \
    -f "$WORK/values.yaml" --wait --timeout 12m >/dev/null
}

get_cli() {
  [ -x "$WORK/bin/flightctl" ] && return
  local from=https://github.com/flightctl/flightctl/releases/download/v$FLIGHTCTL_VERSION
  curl -fsSL -o "$WORK/bin/flightctl.new" "$from/flightctl-linux-amd64"
  curl -fsSL -o "$WORK/flightctl.sha256" "$from/flightctl-linux-amd64-sha256.txt"
  echo "$(grep -oE '[0-9a-f]{64}' "$WORK/flightctl.sha256" | head -1)  $WORK/bin/flightctl.new" | sha256sum -c -
  chmod +x "$WORK/bin/flightctl.new"
  mv "$WORK/bin/flightctl.new" "$WORK/bin/flightctl"
}

get_grype() {
  [ -x "$WORK/bin/grype" ] && return
  local from=https://github.com/anchore/grype/releases/download/v$GRYPE_VERSION file=grype_${GRYPE_VERSION}_linux_amd64.tar.gz
  curl -fsSL -o "$WORK/$file" "$from/$file"
  curl -fsSL "$from/grype_${GRYPE_VERSION}_checksums.txt" | grep " $file\$" | (cd "$WORK" && sha256sum -c -)
  tar -xzf "$WORK/$file" -C "$WORK/bin" grype
}

sign_in() {
  local token org
  kubectl -n flightctl get secret flightctl-ca-bundle -o jsonpath='{.data.ca-bundle\.crt}' | base64 -d >"$WORK/ca.crt"
  token=$(kubectl -n flightctl create token flightctl-admin --duration=8h)
  flightctl login "$API" --certificate-authority "$WORK/ca.crt" --token "$token"
  org=$(flightctl get organizations -o json | jq -r '.items[0].metadata.name')
  flightctl config set-organization "$org"
}

cluster() {
  say "Cluster and registry"
  grep -qx "$CLUSTER" <<<"$(kind get clusters 2>/dev/null)" || kind create cluster --name "$CLUSTER" --wait 120s --config - <<YAML
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
# closed says there that our registry has no TLS.
containerdConfigPatches:
  - |-
    [plugins."io.containerd.grpc.v1.cri".registry]
      config_path = "/etc/containerd/certs.d"
YAML
  docker inspect "$REGISTRY" >/dev/null 2>&1 ||
    docker run -d --name "$REGISTRY" --network kind docker.io/library/registry:2 >/dev/null
  sudo sed -i "/ api\.$DOMAIN$/d" /etc/hosts
  echo "$(node_ip) api.$DOMAIN" | sudo tee -a /etc/hosts
}

up() {
  cluster
  say "Corral and the plugin"
  corral_tools
  parts
}
parts() {
  say "KubeVirt, storage and Flight Control"
  dns
  kubevirt
  storage
  flight_control
  kubectl -n kubevirt wait kv/kubevirt --for condition=Available --timeout=10m
  get_cli
  get_grype
  until_ok 120 "sign-in to Flight Control" sign_in
}

image() {
  local reg dir
  reg=$(registry)
  dir=$(mktemp -d "$WORK/image.XXXX")
  say "Image with the agent"
  cat >"$dir/registry.conf" <<CONF
[[registry]]
prefix = "$IMAGE"
location = "$IMAGE"
[[registry.mirror]]
location = "$reg/${IMAGE#*/}"
insecure = true
CONF
  # A version that brings /etc/corral-bad fails, and the agent goes back.
  echo '- run: /usr/bin/test ! -e /etc/corral-bad' >"$dir/bad.yaml"
  # The agent must have the service's version. Their repository has release
  # candidates too, and a 1.4 service refuses a 1.5 agent.
  cat >"$dir/Containerfile" <<FILE
FROM $BASE_IMAGE
RUN dnf -y config-manager --add-repo https://rpm.flightctl.io/flightctl-epel.repo && \\
    dnf -y install flightctl-agent-$FLIGHTCTL_VERSION flightctl-greenboot-$FLIGHTCTL_VERSION cloud-init qemu-guest-agent && dnf -y clean all && \\
    systemctl enable flightctl-agent.service && \\
    ln -s ../cloud-init.target /usr/lib/systemd/system/default.target.wants
COPY registry.conf /etc/containers/registries.conf.d/50-corral-test.conf
COPY bad.yaml /usr/lib/flightctl/hooks.d/afterupdating/90-corral.yaml
FILE
  local name=$reg/${IMAGE#*/}
  sudo podman build -q -t "$name:v1" "$dir"
  printf 'FROM %s:v1\nRUN echo 2 >/usr/share/corral-version\n' "$name" |
    sudo podman build -q -t "$name:v2" --pull=never -
  # A version that builds and does not start: it has no init.
  printf 'FROM %s:v2\nRUN rm /usr/lib/systemd/systemd\n' "$name" |
    sudo podman build -q -t "$name:broken" --pull=never -
  sudo podman push -q --tls-verify=false "$name:broken"
  # A version with an old Python package that has known vulnerabilities.
  printf 'Metadata-Version: 2.1\nName: pillow\nVersion: 9.0.0\n' >"$dir/METADATA"
  printf 'FROM %s:v2\nCOPY METADATA /usr/lib/python3.9/site-packages/pillow-9.0.0.dist-info/METADATA\n' "$name" >"$dir/Containerfile.holes"
  sudo podman build -q -t "$name:holes" --pull=never -f "$dir/Containerfile.holes" "$dir"
  sudo podman push -q --tls-verify=false "$name:holes"
  sudo podman push -q --tls-verify=false "$name:v1"
  sudo podman push -q --tls-verify=false "$name:v2"
  rm -r "$dir"
}

# fleet IMAGE [FILE]: the version that the desktops should have. With SCHEDULE, a line
# of cron, they may begin to update only in the minute after it.
fleet() {
  jq -n --arg name "$FLEET" --arg pool "$POOL" --arg image "$IMAGE:$1" --arg file "${2:-}" --arg at "${SCHEDULE:-}" '{
    apiVersion: "flightctl.io/v1beta1", kind: "Fleet", metadata: {name: $name},
    spec: {
      selector: {matchLabels: {"corral.dev/pool": $pool, "corral.dev/updates": "on"}},
      template: {spec: ({os: {image: $image}} +
        (if $file == "" then {} else {config: [{name: "files", inline: [{path: $file, content: "1"}]}]} end) +
        if $at == "" then {} else {updatePolicy: {updateSchedule: {at: $at, timeZone: "UTC", startGraceDuration: "1m"}}} end)}}}' |
    flightctl apply -f -
}

vdi() { corral vdi -n "$NS" "$@"; }
desks() { corral bootc-vdi -n "$NS" "$@"; }
state() { desks status --json | jq -r --arg vm "$1" '.desktops[] | select(.vm == $vm) | .state'; }
image_of() { desks status --json | jq -r --arg vm "$1" '.desktops[] | select(.vm == $vm) | .image'; }
is() { [ "$(state "$1")" = "$2" ]; }
good() { is "$1" "up to date" && [ "$(image_of "$1")" = "$IMAGE:$2" ]; }
holder() { kubectl -n "$NS" get lease "corral-vdi-$1" --ignore-not-found -o jsonpath='{.spec.holderIdentity}'; }
free() { [ -z "$(holder "$1")" ] && [ "$(kubectl -n "$NS" get vm "$1" -o jsonpath='{.status.printableStatus}')" = Stopped ]; }
desktop_of() { kubectl -n "$NS" get leases -o json | jq -r --arg who "$1" '.items[] | select(.spec.holderIdentity == $who) | .metadata.name | ltrimstr("corral-vdi-")'; }
held_by() { [ "$(holder "$1")" = "$2" ]; }
device() { flightctl get devices -l "corral.dev/vm=$1" -o json | jq -e '.items[0]'; }
boot_of() { device "$1" | jq -r .status.systemInfo.bootID; }
# online VM OLDBOOT: the desktop has started since, and its agent has said so.
online() { [ -n "$2" ] && [ "$(boot_of "$1")" != "$2" ]; }
off() { [ "$(kubectl -n "$NS" get vm "$1" -o jsonpath='{.status.printableStatus}')" = Stopped ]; }
mark_of() { kubectl -n "$NS" get lease "corral-vdi-$1" -o jsonpath='{.metadata.annotations.corral\.dev/vdi-release}'; }
borrowed() { grep -q " bootc-vdi " <<<"$(mark_of "$1")"; }
running() { [ "$(kubectl -n "$NS" get vm "$1" -o jsonpath='{.status.printableStatus}')" = Running ]; }
unmarked() { [ -z "$(mark_of "$1")" ]; }
theirs() { [ -z "$(mark_of "$1")" ] && off "$1"; }
# checked IMAGE THAN: gives the fleet an image if it is not worse than the other one,
# as a check in Git would. The registry here has no TLS.
checked() {
  local reg
  reg=$(registry)/${IMAGE#*/}
  GRYPE_REGISTRY_INSECURE_USE_HTTP=true desks scan "$reg:$1" --than "$reg:$2" --save --as "$IMAGE:$1" >"$WORK/scan.txt" 2>&1 || return 1
  fleet "$1"
}

# Hours and a schedule that are closed now and for the next hours.
closed_hours() { echo "daily $(date -u -d '+6 hours' +%H:00)-$(date -u -d '+7 hours' +%H:00) UTC"; }
closed_cron() { echo "0 $(date -u -d '+6 hours' +%-H) * * *"; }
# says_why VM TEXT: status says why the desktop does not update.
says_why() { desks status --json | jq -e --arg vm "$1" --arg text "$2" '.desktops[] | select(.vm == $vm) | tostring | contains($text)'; }

# start_code WHO VM: how Corral answers when a person starts the desktop now.
start_code() {
  curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Tailscale-User-Login: $1" "http://$DASHBOARD/api/vdi/desktops/vm/$NS/$2/start"
}
members() { kubectl -n "$NS" get vm -l "corral.dev/vdi-pool=$POOL" -o name | cut -d/ -f2; }
one_failed() { desks status --json | jq -e '.desktops | any(.state == "failed")'; }

# Ana and Ben use Corral's dashboard, each in a browser of their own.
dashboard() {
  local node=$WORK/node
  [ -d "$node/node_modules/playwright" ] ||
    npm install --silent --no-fund --no-audit --prefix "$node" "playwright@$PLAYWRIGHT_VERSION"
  "$node/node_modules/.bin/playwright" install --with-deps chromium
  mkdir -p "$WORK/shots"
  # A session ends soon after its last screen closes, and never without one.
  CORRAL_VDI_BROKER=1 CORRAL_VDI_NAMESPACES=$NS CORRAL_VDI_DISCONNECT_GRACE=${GRACE:-5s} CORRAL_ADMINS=admin \
    corral web --addr "$DASHBOARD" >"$WORK/dashboard.log" 2>&1 &
  # shellcheck disable=SC2064 # this process, and not a later one
  trap "kill $! 2>/dev/null || true" EXIT
  until_ok 60 "the dashboard answers" curl -fsS -o /dev/null "http://$DASHBOARD/api/capabilities"
}
# person WHO get|full|asked|update|updating|look|screen|start|leave NAME: see person.js.
person() { NODE_PATH=$WORK/node/node_modules SHOTS=$WORK/shots node "$ROOT/scripts/person.js" "http://$DASHBOARD" "$@"; }

# answering N: how many copies of Flight Control's service run. With 0, nobody gets an answer.
answering() {
  local pods
  pods=$(kubectl -n flightctl get deployment/flightctl-api -o json | jq -r '.spec.selector.matchLabels | to_entries | map("\(.key)=\(.value)") | join(",")')
  kubectl -n flightctl scale deployment/flightctl-api --replicas="$1"
  if [ "$1" = 0 ]; then
    kubectl -n flightctl delete pod -l "$pods" --grace-period=1 # no slow goodbye
    until_ok 120 "Flight Control does not answer" away
  else
    kubectl -n flightctl rollout status deployment/flightctl-api --timeout=180s
    until_ok 120 "Flight Control answers again" flightctl get fleets
  fi
}
away() { ! flightctl get fleets >/dev/null 2>&1; }

# started_again VM OLD: the desktop runs, and not as the same machine as before.
start_of() { kubectl -n "$NS" get vmi "$1" -o jsonpath='{.metadata.uid}'; }
started_again() { running "$1" && [ "$(start_of "$1")" != "$2" ]; }

controller() {
  docker build -q -t bootc-vdi:dev -f "$ROOT/Containerfile" "$ROOT"
  local name
  name=$(ours bootc-vdi:dev)
  # It finds Flight Control and its CA, and waits until the controller works.
  desks install --image "$name" --yes -- --every=5s --parallel=1
}

# credential DAYS: a new credential for the pool, and the pool joins with it.
credential() {
  flightctl certificate request --expiration="$1d" --output-dir "$WORK" >"$WORK/agent.yaml"
  printf 'spec-fetch-interval: 0m5s\nstatus-update-interval: 0m5s\n' >>"$WORK/agent.yaml"
  desks join "$POOL" --fleet "$FLEET" --agent-config "$WORK/agent.yaml"
  rm -f "$WORK/agent.yaml" "$WORK"/*.key
}
# leader: the Pod of the controller that works. The other one waits.
leader() {
  local id
  id=$(kubectl -n bootc-vdi get lease bootc-vdi -o jsonpath='{.spec.holderIdentity}')
  [ -n "$id" ] && echo "${id%_*}"
}
new_leader() { local now; now=$(leader) && [ "$now" != "$1" ] && [ "$now" = "$2" ]; }
# crash POD: its controller ends without a goodbye, so its Lease has to run out.
crash() {
  docker exec "$CLUSTER-control-plane" sh -euc '
    pod=$(crictl pods -q --namespace bootc-vdi --name "$1")
    kill -KILL "$(crictl inspect --output go-template --template "{{.info.pid}}" "$(crictl ps -q --pod "$pod")")"' sh "$1"
}
# waiting: the Pods of the controllers that wait.
waiting() { kubectl -n bootc-vdi get pod -l app.kubernetes.io/name=bootc-vdi -o name | sed 's,^pod/,,' | grep -vxF "$(leader)"; }
# metrics LINE [POD]: the controller says so to Prometheus.
metrics() {
  local pod=${2:-}
  [ -n "$pod" ] || pod=$(leader)
  grep -qxF "$1" <<<"$(kubectl get --raw "/api/v1/namespaces/bootc-vdi/pods/$pod:9090/proxy/metrics")"
}
# lasts DAYS: the controller knows that the credential is good for so long.
lasts() { desks status --json | jq -e --argjson days "$1" '.credentials[0].ends | fromdate > now + $days * 86400'; }
# waits_until VM FROM TO: its person sees a last day that is so many days away. With
# none, there is no date.
waits_until() {
  kubectl -n "$NS" get lease "corral-vdi-$1" -o json | jq -e --arg from "$2" --arg to "${3:-}" '
    .metadata.annotations["corral.dev/vdi-update-by"] as $by |
    if $from == "none" then $by == null
    elif $by == null then false
    else ((($by | fromdate) - now) / 86400) as $left | $left > ($from | tonumber) and $left <= ($to | tonumber) end'
}
# left_over DEVICE: status says that its desktop was deleted. gone: it does not.
left_over() { desks status --json | jq -e --arg d "$1" '.gone // [] | any(.device == $d)'; }
none_left() { desks status --json | jq -e '.gone // [] | length == 0'; }

# can VERB GROUP|- RESOURCE[/SUBRESOURCE] NAMESPACE [NAME]: whether the controller's
# account, or ACCOUNT, may do it. kubectl auth can-i cannot say: it drops the group of a
# resource that this cluster does not serve, and Flight Control's are such.
can() {
  jq -n --arg verb "$1" --arg group "${2#-}" --arg what "$3" --arg ns "$4" --arg name "${5:-}" \
    --arg account "${ACCOUNT:-bootc-vdi}" '
    {apiVersion: "authorization.k8s.io/v1", kind: "SubjectAccessReview", spec: {
      user: "system:serviceaccount:bootc-vdi:\($account)",
      groups: ["system:serviceaccounts", "system:serviceaccounts:bootc-vdi", "system:authenticated"],
      resourceAttributes: {verb: $verb, group: $group, namespace: $ns, name: $name,
        resource: ($what / "/")[0], subresource: (($what / "/")[1] // "")}}}' |
    kubectl create -f - -o jsonpath='{.status.allowed}'
}
# may WHO: reads lines with true or false, and what can takes.
may() {
  local x may
  while read -r may x; do
    # shellcheck disable=SC2086 # a list of words
    [ "$(can $x)" = "$may" ] || fail "may $1 $x? It should be $may"
  done
  ok "$1 has the rights that it needs, and no others"
}
rights() {
  may "the controller" <<RIGHTS
true list kubevirt.io virtualmachines $NS
true patch flightctl.io devices flightctl
true update flightctl.io enrollmentrequests/approval flightctl
true patch - configmaps bootc-vdi bootc-vdi-status
true update coordination.k8s.io leases bootc-vdi bootc-vdi
false create coordination.k8s.io leases bootc-vdi
false get - secrets $NS
false get - configmaps $NS
false patch - configmaps bootc-vdi flightctl-ca
false create - pods $NS
false create - pods bootc-vdi
false patch kubevirt.io virtualmachines $NS
false delete kubevirt.io virtualmachines $NS
false update flightctl.io fleets flightctl
false patch flightctl.io fleets flightctl
false delete flightctl.io devices flightctl
false get flightctl.io devices/console flightctl
false create flightctl.io certificatesigningrequests flightctl
RIGHTS
}

# desks_space: the namespace of the desktops, and a key for the images.
desks_space() {
  kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -
  [ -f "$WORK/ssh.pub" ] || ssh-keygen -q -t ed25519 -N '' -f "$WORK/ssh"
}
# new_pool NAME IMAGE SIZE FLAG...
new_pool() {
  local name=$1 image=$2 size=$3
  shift 3
  CORRAL_REGISTRY_MIRROR=$(mirror) vdi pool create "$name" --image "$image" --size "$size" --everybody \
    --storage-class csi-hostpath-sc --ssh-key "$(cat "$WORK/ssh.pub")" "$@"
}

check_pool() { desks check --storage-class csi-hostpath-sc; }
# The network rules of deploy/optional, and one more: here, the registry and Flight
# Control are in the private network of docker.
network() {
  kubectl -n "$NS" apply -f "$ROOT/deploy/optional/desktops-network.yaml"
  kubectl -n "$NS" apply -f - <<YAML
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: test-registry}
spec:
  podSelector: {matchLabels: {kubevirt.io: virt-launcher}}
  policyTypes: [Egress]
  egress:
    - to:
        - ipBlock: {cidr: $(node_ip)/32}
        - ipBlock: {cidr: $(ip_of "$REGISTRY")/32}
        - ipBlock: {cidr: $(mirror | cut -d: -f1)/32}
YAML
}
# ssh_from NAMESPACE VM: whether a Pod in that namespace gets an answer of the VM's port 22.
ssh_from() {
  local to
  to=$(kubectl -n "$NS" get vmi "$2" -o jsonpath='{.status.interfaces[0].ipAddress}')
  kubectl -n "$1" run "try-$RANDOM" --rm -i --quiet --restart=Never --image=docker.io/library/busybox:1.37 -- \
    sh -c "if sleep 4 | nc -w 8 $to 22 | grep -q SSH; then echo open; else echo closed; fi"
}
through() { # VM: as Corral does it.
  local hello
  hello=$(sleep 5 | timeout 20 virtctl port-forward -n "$NS" --stdio "vm/$1" 22 2>"$WORK/through.txt" | tr -d '\0' || true)
  grep -q SSH <<<"$hello"
}
apart() { # VM
  # Its agent can answer before its SSH server does.
  (until_ok 120 "Corral reaches the desktop through KubeVirt" through "$1") || { cat "$WORK/through.txt"; exit 1; }
  [ "$(ssh_from kubevirt "$1")" = open ] || fail "a Pod of KubeVirt does not reach the desktop"
  [ "$(ssh_from default "$1")" = closed ] || fail "a Pod of another namespace reaches the desktop"
  [ "$(ssh_from "$NS" "$1")" = closed ] || fail "a Pod beside the desktops reaches one"
  ok "only KubeVirt reaches a desktop"
}

# create_pool: with NO_CREDENTIAL, flightctl gives none. The agents look more often here
# than the minute that they have from flightctl.
create_pool() {
  local real
  real=$(command -v flightctl)
  mkdir -p "$WORK/quick"
  cat >"$WORK/quick/flightctl" <<SH
#!/bin/sh
[ -z "\$NO_CREDENTIAL" ] || exit 1
"$real" "\$@" && printf 'spec-fetch-interval: 0m5s\nstatus-update-interval: 0m5s\n'
SH
  chmod +x "$WORK/quick/flightctl"
  PATH=$WORK/quick:$PATH desks create "$POOL" --fleet "$FLEET" --image "$IMAGE:v1" --size 1 --everybody --expiration 1d \
    --disk 10Gi --mem 2G --storage-class csi-hostpath-sc --ssh-key "$(cat "$WORK/ssh.pub")" --registry-mirror "$(mirror)" "${CLOSED[@]}"
}

pool() {
  local vm boot
  desks_space

  say "The controller"
  network
  if check_pool >"$WORK/check.txt" 2>&1; then cat "$WORK/check.txt"; fail "the check misses nothing without a controller"; fi
  [ "$(grep '^missing' "$WORK/check.txt" | tr -s ' ' | cut -d' ' -f2-3)" = "The controller" ] ||
    { cat "$WORK/check.txt"; fail "the check does not name the controller alone"; }
  ok "the check says that only the controller is missing"
  controller
  check_pool || fail "the check still misses something"
  rights

  say "One command makes the pool"
  # It stops at the last step, because nobody can get a credential.
  if NO_CREDENTIAL=1 create_pool; then fail "the pool joined without a credential"; fi
  [ "$(members | wc -l)" = 1 ] || fail "the pool does not have one desktop"
  boot=$(kubectl -n "$NS" get vm "$(members)" -o jsonpath='{.metadata.uid}')
  create_pool
  ok "a second run goes on where the first one stopped"
  [ "$(kubectl -n "$NS" get vm "$(members)" -o jsonpath='{.metadata.uid}')" = "$boot" ] || fail "the desktop was made twice"
  grep -q "All desktops have a credential" <<<"$(NO_CREDENTIAL=1 create_pool)" || fail "a third run did something"
  ok "a third run changes nothing"
  desks check "$POOL" --fleet "$FLEET" --storage-class csi-hostpath-sc
  vdi pool scale "$POOL" --size "$SIZE" # the new desktop joins like the first one
  [ "$(members | wc -l)" = "$SIZE" ] || fail "the pool does not have $SIZE desktops"
  for vm in $(members); do
    until_ok 900 "$vm joined by itself and runs the fleet's version" good "$vm" v1
    until_ok 180 "$vm is off and free again" free "$vm"
  done
  [ "$(flightctl get devices -o json | jq '[.items[].metadata.name] | unique | length')" = "$SIZE" ] ||
    fail "the desktops do not have an identity each"
  desks status
  until_ok 60 "Prometheus could count the desktops" metrics "bootc_vdi_desktops{namespace=\"$NS\",pool=\"$POOL\",state=\"up to date\"} $SIZE"

  grep -q '"msg":"audit".*"action":"approve"' <<<"$(kubectl -n bootc-vdi logs "$(leader)")" || fail "the controller did not log whom it let in"
  ok "the log of the controller says what it changed"

  say "A new credential"
  grep -q "the credential of pool $POOL ends on" <<<"$(desks status 2>&1 >/dev/null)" || fail "no warning that the credential ends in a day"
  ok "status warns that the credential ends"
  grep -q ": a credential to join fleet $FLEET" <<<"$(kubectl -n "$NS" get events --field-selector reason=CredentialSet -o json | jq -r '.items[].message')" || fail "no Event says who gave the credential"
  ok "an Event says who gave it"
  credential 365
  until_ok 60 "the new credential replaces it" lasts 300
  [ -z "$(desks status 2>&1 >/dev/null)" ] || fail "status still warns"
}

test_all() {
  local ana other boot machine broken

  say "The dashboard"
  dashboard

  say "The image changes while Ana works"
  person ana get "$POOL"
  ana=$(desktop_of ana)
  [ -n "$ana" ] || fail "Ana did not get a desktop"
  other=$(members | grep -vx "$ana")
  until_ok 300 "Ana's desktop is on" online "$ana" "$(boot_of "$ana")"
  boot=$(boot_of "$ana")
  apart "$ana"
  if checked holes v1; then cat "$WORK/scan.txt"; fail "an image with known vulnerabilities got through"; fi
  grep -q "pillow" "$WORK/scan.txt" || { cat "$WORK/scan.txt"; fail "the scan stopped for another reason"; }
  [ "$(flightctl get fleet "$FLEET" -o json | jq -r .spec.template.spec.os.image)" = "$IMAGE:v1" ] || fail "the fleet has another image"
  ok "an image with known vulnerabilities does not reach the fleet"
  desks hours "$POOL" "$(closed_hours)"
  checked v2 v1 || { cat "$WORK/scan.txt"; fail "the scan stopped a good image"; }
  ok "the next image, without them, does"
  until_ok 60 "the new image waits for the update hours of the pool" says_why "$other" "update hours of the pool"
  SCHEDULE=$(closed_cron) fleet v2
  desks hours "$POOL" any
  until_ok 60 "the new image waits for the updateSchedule of the fleet" says_why "$other" "updateSchedule of fleet"
  sleep 15 # three looks of the controller
  off "$other" || fail "a desktop runs for an update at the wrong time"
  [ -z "$(holder "$other")" ] || fail "a desktop is reserved at the wrong time"
  fleet v2
  until_ok 60 "the free desktop is reserved for its update" held_by "$other" bootc-vdi
  if vdi assign "$POOL" ben; then fail "Ben got a desktop that is about to restart"; fi
  person ben full "$POOL"
  ok "Ben does not get the desktop that updates, and the page offers none"
  until_ok 300 "the free desktop runs for its update" running "$other"
  machine=$(start_of "$other")
  kubectl -n "$NS" delete pod -l "vm.kubevirt.io/name=$other" --wait=false
  until_ok 300 "its machine goes away, and it starts again" started_again "$other" "$machine"
  until_ok 900 "the free desktop runs the new image" good "$other" v2
  until_ok 180 "the free desktop is free again" free "$other"
  is "$ana" "update waits" || fail "Ana's desktop: $(state "$ana")"
  [ "$(image_of "$ana")" = "$IMAGE:v1" ] || fail "Ana's desktop changed while in use"
  [ "$(boot_of "$ana")" = "$boot" ] || fail "Ana's desktop restarted while in use"
  held_by "$ana" ana || fail "Ana lost the desktop"
  ok "Ana's desktop kept its image and did not restart"
  person ben get "$POOL"
  held_by "$other" ben || fail "Ben did not get the free desktop"
  ok "Ben gets the other desktop now"
  vdi unassign "$ana" # it has Ana's files, so only an admin can take it back
  until_ok 900 "Ana's desktop updated after Ana left" good "$ana" v2
  until_ok 180 "Ana's desktop is free again" free "$ana"
  vdi unassign "$other"
  until_ok 180 "Ben's desktop is free again" free "$other"
  desks status | grep "$IMAGE:v2: .*serious vulnerabilities with a fix.*(scanned " || fail "status does not know the scan: $(desks status)"
  ok "status shows the last scan of the image"

  say "A version that fails"
  fleet v2 /etc/corral-bad
  until_ok 900 "one desktop says that the version failed" one_failed
  broken=$(desks status --json | jq -r '.desktops[] | select(.state == "failed").vm')
  [ "$(wc -w <<<"$broken")" = 1 ] || fail "more than one desktop tried the version"
  other=$(members | grep -vx "$broken")
  desks status
  person ana get "$POOL"
  held_by "$other" ana || fail "Ana did not get the good desktop"
  ok "Ana gets the good desktop and not the failed one"
  until_ok 300 "Ana's desktop is on" online "$other" "$(boot_of "$other")"
  fleet v2 /etc/corral-good
  until_ok 900 "the next version repairs the failed desktop" good "$broken" v2
  is "$other" "update waits" || fail "Ana's desktop: $(state "$other")"
  until_ok 60 "the page tells Ana that an update waits" person ana asked "$other"
  person ana update "$other"
  until_ok 600 "Ana's desktop updates when Ana says so" good "$other" v2
  held_by "$other" ana || fail "Ana lost the desktop"
  desks status
  desks ui pools | jq -e '.kind == "rows" and .rows[0].state == "ok"' >/dev/null || fail "Corral's widget: $(desks ui pools)"
  desks ui desktops | jq -e --argjson n "$SIZE" '.kind == "table" and (.rows | length) == $n' >/dev/null || fail "Corral's page: $(desks ui desktops)"
  ok "the plugin gives Corral its widget and its page"

  say "The image changes while Ana is away"
  until_ok 180 "the repaired desktop is free" free "$broken"
  person ana look "$other"
  until_ok 180 "Ana's desktop goes off after Ana closed the browser" off "$other"
  held_by "$other" ana || fail "Ana lost the desktop at the end of the session"
  fleet v2 /etc/corral-away
  until_ok 1200 "the controller borrows Ana's desktop" borrowed "$other"

  # A start that Corral had begun before the mark comes after it. The controller
  # waits 30 seconds for that, so this comes first.
  "$WORK/bin/virtctl" -n "$NS" start "$other"
  until_ok 120 "the controller lets go of a desktop that Ana started" unmarked "$other"
  until_ok 180 "it runs for Ana" running "$other"
  sleep 30
  running "$other" || fail "the controller stopped the desktop that Ana started"
  unmarked "$other" || fail "the controller took the desktop from Ana again"
  good "$broken" v2 || fail "Ana's desktop did not wait for the free one: $(state "$broken")"
  "$WORK/bin/virtctl" -n "$NS" stop "$other"

  until_ok 300 "the controller borrows it again" borrowed "$other"
  answering 0
  until_ok 60 "Ana can have it while Flight Control is away" theirs "$other"
  answering 1
  until_ok 300 "the controller borrows it when Flight Control is back" borrowed "$other"
  [ "$(start_code ana "$other")" = 409 ] || fail "Ana can start a desktop that updates"
  until_ok 300 "it runs for the update" running "$other"
  person ana updating "$other"
  local old next
  old=$(leader)
  next=$(waiting)
  metrics 'bootc_vdi_leader 0' "$next" || fail "two controllers work"
  # Like a machine that dies: this one does not come back, and a new one finds no
  # place. Else the new one may be faster than the one that waited.
  kubectl cordon "$CLUSTER-control-plane"
  crash "$old"
  kubectl -n bootc-vdi delete pod "$old" --force --grace-period=0
  until_ok 90 "the controller that waited takes over" new_leader "$old" "$next"
  metrics 'bootc_vdi_leader 1' "$next" || fail "it does not say that it works"
  kubectl uncordon "$CLUSTER-control-plane"
  answering 0
  sleep 60
  held_by "$other" ana || fail "Ana lost the desktop while Flight Control was away"
  answering 1
  until_ok 900 "Ana's desktop updated while Ana was away, also with a new controller" good "$other" v2
  until_ok 180 "it is off, and Ana can have it again" theirs "$other"
  held_by "$other" ana || fail "Ana lost the desktop"
  boot=$(boot_of "$other")
  person ana start "$other"
  until_ok 300 "Ana starts it again" online "$other" "$boot"
  good "$other" v2 || fail "Ana's desktop: $(state "$other")"

  say "The last day of an update"
  desks limit "$POOL" 7d
  boot=$(boot_of "$other")
  fleet v1 # another image needs a restart; a file alone does not
  until_ok 60 "Ana gets seven days" waits_until "$other" 6.9 7
  until_ok 900 "the free desktop updates first" good "$broken" v1
  waits_until "$other" 6.9 7 || fail "Ana's date moved"
  [ "$(boot_of "$other")" = "$boot" ] || fail "Ana's desktop restarted before its last day"
  kubectl -n "$NS" annotate --overwrite lease "corral-vdi-$other" "corral.dev/vdi-update-by=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  until_ok 900 "after them, Ana's desktop updates without a yes" good "$other" v1
  [ "$(boot_of "$other")" != "$boot" ] || fail "Ana's desktop did not restart"
  held_by "$other" ana || fail "Ana lost the desktop"
  until_ok 60 "no date is left" waits_until "$other" none

  say "A desktop is deleted"
  local gone kept
  gone=$(device "$broken" | jq -r .metadata.name)
  kept=$(device "$other" | jq -r .metadata.name)
  kubectl -n "$NS" delete vm "$broken" --timeout=120s
  until_ok 60 "status names the device of the deleted desktop" left_over "$gone"
  if left_over "$kept" >/dev/null; then fail "status calls Ana's desktop deleted"; fi
  [ "$(device "$other" | jq -r '.metadata.labels["corral.dev/cluster"]')" = "$(kubectl get namespace kube-system -o jsonpath='{.metadata.uid}')" ] ||
    fail "the device of Ana's desktop does not name this cluster"
  desks clean --yes
  [ "$(flightctl get devices -o json | jq -r '.items[].metadata.name')" = "$kept" ] || fail "Flight Control does not have Ana's device alone"
  until_ok 60 "only the device of the deleted desktop is gone" none_left

  say "Uninstall"
  desks uninstall --yes --wait 15m
  [ "$(can list kubevirt.io virtualmachines "$NS")" = false ] || fail "the controller still has rights in $NS"
  [ "$(can patch flightctl.io devices flightctl)" = false ] || fail "the controller still has rights in Flight Control"
  [ -z "$(kubectl -n bootc-vdi get deployments,pods -o name)" ] || fail "the controller still runs"
  held_by "$other" ana || fail "Ana lost the desktop"
  device "$other" >/dev/null || fail "Ana's device is gone"
  ok "the controller and its rights are gone, and Ana still works"
}

# made_from VM: the template that the desktop's disk came from.
made_from() { kubectl -n "$NS" get vm "$1" -o jsonpath='{.metadata.annotations.corral\.dev/vdi-made-from}'; }
is_from() { [ "$(made_from "$1")" = "$2" ]; }
template_image() { kubectl -n "$NS" get vm "$1" -o jsonpath='{.metadata.annotations.corral\.bootc/image}'; }
is_not_from() { [ -n "$(made_from "$1")" ] && ! is_from "$1" "$2"; }
follow() { CORRAL_REGISTRY_MIRROR=$(mirror) desks follow "$POOL" --fleet "$FLEET" "$@"; }

# follower: the same, in the cluster and by itself.
follower() {
  docker build -q -t bootc-vdi-follow:dev -f "$ROOT/Containerfile.follow" --build-arg "CORRAL_COMMIT=$CORRAL_COMMIT" "$ROOT"
  FOLLOWER=$(ours bootc-vdi-follow:dev)
  desks follow "$POOL" --fleet "$FLEET" --in-cluster --image "$FOLLOWER" --every 1m --try 10m \
    --registry-mirror "$(mirror)" "${CLOSED[@]}" --yes
}
in_log() { grep -qF "$1" <<<"$(kubectl -n bootc-vdi logs "deployment/bootc-vdi-follow-$NS-$POOL")"; }
follower_rights() {
  ACCOUNT=bootc-vdi-follow may "the follower" <<RIGHTS
true create kubevirt.io virtualmachines $NS
true get flightctl.io fleets flightctl
false list flightctl.io fleets flightctl
false patch flightctl.io devices flightctl
false update flightctl.io fleets flightctl
false update flightctl.io enrollmentrequests/approval flightctl
false create - pods/exec $NS
false create rbac.authorization.k8s.io rolebindings $NS
false create kubevirt.io virtualmachines default
false get - secrets default
false get - secrets flightctl
false get - secrets bootc-vdi
false get - secrets kube-system
false create - pods bootc-vdi
RIGHTS
}

# widget STATE TEXT: what Corral's widget says of the only pool.
widget() {
  jq -e --arg state "$1" --arg text "$2" '.rows | length == 1 and .[0].state == $state and (.[0].value | contains($text))' >/dev/null <<<"$(desks ui pools)" ||
    fail "Corral's widget: $(desks ui pools)"
}

# A pool that makes a new desktop for each session has no agent and no controller.
fresh() {
  local POOL=fresh FLEET=fresh used free uid new
  say "A pool with a new desktop for each session"
  desks_space
  fleet v1
  new_pool "$POOL" "$IMAGE:v1" 2 --ephemeral --disk 10Gi --mem 2G
  follow
  is_from fresh-1 fresh-golden || fail "a desktop is from $(made_from fresh-1)"
  vdi assign "$POOL" cleo
  used=$(kubectl -n "$NS" get vm -l "corral.dev/vdi-pool=$POOL" -o json | jq -r '.items[] | select(.metadata.annotations["corral.dev/vdi-assigned-to"] == "cleo").metadata.name')
  [ -n "$used" ] || fail "Cleo did not get a desktop"
  free=$(members | grep -vx "$used")
  uid=$(kubectl -n "$NS" get vm "$used" -o jsonpath='{.metadata.uid}')

  fleet no-such-version
  if follow; then fail "an image that does not exist was built"; fi
  is_from "$free" fresh-golden || fail "the pool changed after a build that failed"
  grep -q "no-such-version" <<<"$(desks status 2>&1 >/dev/null)" || fail "status does not say that the build failed"
  ok "a build that fails changes nothing, and status says so"
  widget bad "the new image failed"
  jq -e '.rows[0][2] == "no new image" and (.rows | length) == 3' >/dev/null <<<"$(desks ui desktops)" || fail "Corral's page: $(desks ui desktops)"
  ok "Corral's screens show it too, without a controller"

  fleet broken
  if follow --try 5m; then fail "an image that does not start was used"; fi
  is_from "$free" fresh-golden || fail "the pool changed after an image that does not start"
  grep -q "did not come up" <<<"$(desks status 2>&1 >/dev/null)" || fail "status does not say that the image does not start: $(desks status 2>&1 >/dev/null)"
  [ -z "$(kubectl -n "$NS" get vm -l corral.dev/vdi-try -o name)" ] || fail "the VM of the try is left"
  ok "an image that builds and does not start reaches nobody"

  say "The cluster follows the fleet by itself"
  follower
  follower_rights
  fleet v2
  until_ok 1500 "the free desktop is made again" is_not_from "$free" fresh-golden
  until_ok 300 "the follower has finished" in_log "Pool $POOL has $IMAGE:v2"
  new=$(kubectl -n "$NS" get vm "$free" -o jsonpath='{.metadata.annotations.corral\.dev/vdi-golden}')
  [ "$(template_image "$new")" = "$IMAGE:v2" ] || fail "the template $new has $(template_image "$new")"
  is_from "$free" "$new" || fail "the free desktop is from $(made_from "$free")"
  [ "$(kubectl -n "$NS" get vm "$used" -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail "Cleo's desktop was made again while in use"
  if grep -q "no-such-version" <<<"$(desks status 2>&1 >/dev/null)"; then fail "status still says that a build failed"; fi
  ok "the free desktop has the new image, and Cleo's stays as it is"
  # A release waits two minutes for the copy of the disk. This storage can need more.
  # Then the next one goes on with the same copy.
  until_ok 900 "Cleo leaves" vdi unassign "$used"
  is_from "$used" "$new" || fail "Cleo's desktop is from $(made_from "$used")"
  ok "Cleo's desktop has the new image for the next session"
  [ "$(state "$used")" = free ] && [ "$(image_of "$used")" = "$IMAGE:v2" ] || fail "status does not show the image of $used: $(desks status)"
  widget ok "2 of 2 up to date"
  ok "status and Corral's screens show these desktops without a controller"
  uid=$(kubectl -n "$NS" get vm "$free" -o jsonpath='{.metadata.uid}')
  follow
  [ "$(kubectl -n "$NS" get vm "$free" -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail "the desktop was made again for nothing"
  ok "nothing happens until the fleet changes again"

  desks create "$POOL" --size 2 --ephemeral --everybody --storage-class csi-hostpath-sc \
    --follow-image "$FOLLOWER" --registry-mirror "$(mirror)" "${CLOSED[@]}" --yes
  [ "$(kubectl -n "$NS" get vm "$free" -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail "create made a desktop again that was there"
  ok "create finds a pool that is complete, and changes no desktop"

  say "Uninstall"
  desks uninstall --yes
  if grep follow <<<"$(kubectl -n bootc-vdi get deployments,serviceaccounts -o name)"; then fail "the follower still runs"; fi
  [ "$(ACCOUNT=bootc-vdi-follow can create kubevirt.io virtualmachines "$NS")" = false ] || fail "the follower still has rights in $NS"
  [ "$(ACCOUNT=bootc-vdi-follow can get flightctl.io fleets flightctl)" = false ] || fail "the follower still has rights in Flight Control"
  ok "the follower and its rights are gone"
  from_the_page
}

# from_the_page: an admin gives the pool a new image in Corral's dashboard, which builds
# it. The dashboard has the rights of the file that Corral ships, and no others.
from_the_page() {
  local url=http://$DASHBOARD/api/vdi/pools dir=$WORK/corral old new vm
  say "A new image from the dashboard"
  (cd "$dir" && GOTOOLCHAIN=auto go build -tags bootc -o "$WORK/corral-web" .)
  kubectl create --dry-run=client -o json -f "$dir/deploy/corral-web.yaml" |
    jq '(.items // [.])[] | select(.kind == "ClusterRole" or .kind == "ClusterRoleBinding")' | kubectl apply -f -
  (umask 077 && kubectl config view --raw -o json |
    jq '.users[].user.as = "system:serviceaccount:corral:corral-web"' >"$WORK/page-kubeconfig")
  KUBECONFIG=$WORK/page-kubeconfig CORRAL_REGISTRY_MIRROR=$(mirror) CORRAL_VDI_BROKER=1 CORRAL_VDI_NAMESPACES=$NS CORRAL_ADMINS=admin \
    "$WORK/corral-web" web --addr "$DASHBOARD" >"$WORK/dashboard.log" 2>&1 &
  # shellcheck disable=SC2064 # this process, and not a later one
  trap "kill $! 2>/dev/null || true" EXIT
  until_ok 60 "the dashboard answers" curl -fsS -o /dev/null "http://$DASHBOARD/api/capabilities"
  old=$(as_admin "$url/vm/$NS/$POOL/image" | jq -r 'select(.canBuild).template')
  [ -n "$old" ] || fail "the form: $(as_admin "$url/vm/$NS/$POOL/image")"
  as_admin -X POST -d "{\"image\":\"$IMAGE:v1\",\"from\":\"\",\"try\":true}" "$url/vm/$NS/$POOL/image"
  until_ok 2400 "the dashboard has built and tried the image" page_is_done "$url"
  [ -z "$(new_image "$url" .error)" ] || fail "the new image stopped: $(new_image "$url" .error)"
  new=$(as_admin "$url/vm/$NS/$POOL/image" | jq -r .template)
  [ "$new" != "$old" ] && [ "$(template_image "$new")" = "$IMAGE:v1" ] || fail "the template $new has $(template_image "$new")"
  for vm in $(members); do is_from "$vm" "$new" || fail "$vm is from $(made_from "$vm")"; done
  ok "each desktop has the image that the admin chose"
}
as_admin() { curl -fsS -H "Tailscale-User-Login: admin" "$@"; }
# new_image URL FIELD: what the list of pools says about the image that the pool gets.
new_image() { as_admin "$1" | jq -r --arg pool "$POOL" ".[] | select(.name == \$pool) | .newImage$2 // empty"; }
page_is_done() {
  local now
  now=$(new_image "$1" "") || return 1
  [ -z "$now" ] || jq -e .error <<<"$now"
}

# desktop: what a company would have. People with a real GNOME desktop, an account and
# a home disk, whose image changes while they work.
gnome_image() {
  local reg dir ref
  reg=$(registry)/${GNOME_IMAGE#*/}
  dir=$(mktemp -d "$WORK/gnome.XXXX")
  say "GNOME image"
  ref=$(sed -n 's/^FROM //p' "$ROOT/scripts/desktop/Containerfile")
  cp "$ROOT"/scripts/desktop/* "$WORK/corral/scripts/e2e-desktop/probe.sh" "$dir/"
  sudo podman build -q -t "$reg:v1" "$dir"
  # The numbers of the users and groups of the system can be others in a new image.
  printf 'FROM %s:v1\nRUN groupadd --system bootc-vdi-newer && echo 2 >/usr/share/corral-e2e-version\n' "$reg" |
    sudo podman build -q -t "$reg:v2" --pull=never -
  sudo podman push -q --tls-verify=false "$reg:v1"
  sudo podman push -q --tls-verify=false "$reg:v2"
  sudo podman rmi -f "$reg:v1" "$reg:v2" "$ref" >/dev/null # the disks need the room
  rm -r "$dir"
  df -h /
}

# What the desktop says about itself on its serial console: probe.sh.
serial() { kubectl -n "$NS" logs -l "vm.kubevirt.io/name=$1" -c guest-console-log --tail=-1 2>/dev/null | tr -d '\r'; }
has_answered() { grep -q 'corral| CORRAL-END' <<<"$(serial "$1")"; }
# session STEP WHO: this person gets a desktop on the page, and GNOME runs for them.
# The input has more checks of what it answers. Corral's own test of such a desktop has
# these functions, and "person" there is all that must be true of the account and the
# home disk.
session() {
  local checks
  checks=$(cat)
  person "$2" get "$POOL"
  desk=$(desktop_of "$2")
  [ -n "$desk" ] || fail "$2 did not get a desktop"
  until_ok 900 "the desktop of $2 answers" has_answered "$desk"
  serial "$desk" >"$OUT/$1.serial.log"
  sed -n 's/.*corral| //p' "$OUT/$1.serial.log" >"$OUT/$1.txt"
  sed '/^# journal$/,$d' "$OUT/$1.txt"
  person "$2" screen "$desk"
  mv "$WORK/shots/$2-screen.png" "$OUT/$1.png"
  # shellcheck disable=SC2016 # for the other shell
  { echo '. "$CHECKS"; person "$WHO"'; echo "$checks"; echo 'exit $failed'; } |
    CHECKS=$WORK/corral/scripts/e2e-desktop/checks.sh OUT=$OUT STEP=$1 WHO=$2 bash ||
    fail "the desktop of $2 is not as it should be. $OUT has what it said"
}
made_again() { [ "$(kubectl -n "$NS" get vm "$1" -o jsonpath='{.metadata.uid}')" != "$2" ] && [ -z "$(holder "$1")" ]; }
leaves() { # WHO: gives the desktop back on the page, and it is made again.
  local uid
  uid=$(kubectl -n "$NS" get vm "$desk" -o jsonpath='{.metadata.uid}')
  person "$1" leave "$desk"
  until_ok 1200 "the desktop is new for the next person" made_again "$desk" "$uid"
}

# from_docs BLOCK: runs the commands of docs/backup.md that begin with this comment.
from_docs() {
  local commands
  commands=$(sed -n "/^# $1\$/,/^\`\`\`\$/{/^\`\`\`\$/d;p}" "$ROOT/docs/backup.md")
  [ -n "$commands" ] || fail "docs/backup.md has no commands to $1"
  (cd "$OUT" && NS=$NS DISK=$2 CLASS=csi-hostpath-snapclass bash -euo pipefail -c "$commands") || fail "$1"
}
disk_of() { kubectl -n "$NS" get pvc -l "corral.dev/vdi-home-pool=$POOL" -o json |
  jq -r --arg who "$1" '.items[] | select(.metadata.annotations["corral.dev/vdi-home-owner"] == $who) | .metadata.name'; }

desktop() {
  local disk
  local POOL=gnome FLEET=gnome IMAGE=$GNOME_IMAGE desk boot OUT=$WORK/desktop
  mkdir -p "$OUT"
  gnome_image
  # The next image is built beside a desktop that somebody uses, and a runner has 16 GB.
  # VMs then reserve less than they may use.
  kubectl -n kubevirt patch kubevirt kubevirt --type merge \
    -p '{"spec":{"configuration":{"developerConfiguration":{"memoryOvercommit":150}}}}'
  desks_space
  GRACE=8h dashboard

  say "A pool of GNOME desktops"
  fleet v1
  new_pool "$POOL" "$IMAGE:v1" 1 --ephemeral --accounts --home-size 2Gi --home-storage-class csi-hostpath-sc --disk 20Gi --mem 4G --cpu 3
  follower

  say "Ana and Ben work"
  session ana-first ana <<'CHECKS'
has '^note $' "the home disk is new"
has '^image-version 1$' "the desktop has the first image"
CHECKS
  leaves ana
  disk=$(disk_of ana)
  from_docs save "$disk"
  ok "Ana's home disk is saved"
  session ben-first ben <<'CHECKS'
has '^note $' "Ben does not get the file of Ana"
hasnt '^person ana$' "Ana has no account on the desktop of Ben"
CHECKS
  leaves ben
  vdi home delete "$disk" -y
  kubectl -n "$NS" wait "pvc/$disk" --for=delete --timeout=2m
  from_docs "give back" "$disk"
  ok "Ana's home disk was lost, and is made again from what was saved"
  session ana-again ana <<'CHECKS'
has '^note the desktop of ana$' "Ana's file is there on a new desktop, from the saved disk"
CHECKS

  say "The image changes while Ana works"
  boot=$(start_of "$desk")
  fleet v2
  until_ok 1800 "the pool has the new image" in_log "Pool $POOL has $IMAGE:v2"
  held_by "$desk" ana || fail "Ana lost the desktop"
  [ "$(start_of "$desk")" = "$boot" ] || fail "Ana's desktop restarted while in use"
  ok "Ana's desktop stayed as it was"
  leaves ana
  session ana-newer ana <<'CHECKS'
has '^image-version 2$' "the next desktop has the new image"
has '^note the desktop of ana$' "Ana's file is there with the new image"
CHECKS
}

# ours NAME: brings an image of this computer to the cluster, and prints the name that the
# cluster knows it by. Without internet that is a name in our registry, by digest.
skopeo_to() { sudo skopeo copy -q --retry-times 5 --dest-tls-verify=false --digestfile "$WORK/digest" "$1" "docker://$2"; }
ours() {
  if [ ! -f "$WORK/builder" ]; then
    kind load docker-image "$1" --name "$CLUSTER" >&2
    echo "$1"
    return
  fi
  local name
  name=$(registry)/ours/${1%:*}
  docker save -o "$WORK/ours.tar" "$1"
  skopeo_to "docker-archive:$WORK/ours.tar" "$name:dev" >&2
  sudo rm "$WORK/ours.tar"
  echo "$name@$(<"$WORK/digest")"
}

# site_registry: the same images once more, with TLS and a certificate of our own CA.
site_registry() {
  local dir=$WORK/site name=$REGISTRY-tls ip
  rm -rf "$dir"
  mkdir "$dir"
  docker rm -f "$name" >/dev/null 2>&1 || true
  # Its address is part of the certificate, and it has one only when it runs. So it waits.
  docker run -d --name "$name" --network kind --volumes-from "$REGISTRY" \
    -e REGISTRY_HTTP_TLS_CERTIFICATE=/tls.crt -e REGISTRY_HTTP_TLS_KEY=/tls.key --entrypoint sh docker.io/library/registry:2 \
    -c 'until [ -s /ready ]; do sleep 1; done; exec registry serve /etc/docker/registry/config.yml' >/dev/null
  ip=$(ip_of "$name")
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=Site CA" -keyout "$dir/ca.key" -out "$dir/ca.crt" 2>/dev/null
  openssl req -newkey rsa:2048 -nodes -subj "/CN=registry" -keyout "$dir/tls.key" -out "$dir/tls.csr" 2>/dev/null
  openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -CAcreateserial -days 2 \
    -extfile <(echo "subjectAltName=IP:$ip") -out "$dir/tls.crt" 2>/dev/null
  docker cp -q "$dir/tls.crt" "$name:/tls.crt"
  docker cp -q "$dir/tls.key" "$name:/tls.key"
  docker cp -q "$dir/tls.crt" "$name:/ready"
  until_ok 60 "a registry has a certificate of our own CA" curl -fsS --noproxy '*' --cacert "$dir/ca.crt" -o /dev/null "https://$ip:5000/v2/"
  if curl -fsS --noproxy '*' -o /dev/null "https://$ip:5000/v2/" 2>/dev/null; then fail "everybody trusts our CA"; fi
}

# closed: a new cluster that never had internet. The first one says which images it
# needs, and they go to our registry. Then all is installed again from there. What this
# computer does, such as helm and kubectl, still has internet.
reaches() { docker exec "$CLUSTER-control-plane" curl -sS -m 10 -o /dev/null "$1"; }
kind_net() { docker network inspect kind | jq -r '.[0].IPAM.Config[].Subnet | select(contains(":") | not)'; }
closed() {
  local reg net image host node=$CLUSTER-control-plane builder=quay.io/containerdisks/fedora:42
  say "All images in our registry"
  reg=$(registry)
  # Those of kind itself have no digest: they are in its node.
  docker exec "$node" crictl images -o json |
    jq -r '.images[] | select((.repoDigests | length) > 0) | .repoTags[]? | select(startswith("docker.io/kindest/") | not)' | sort >"$WORK/images"
  cat "$WORK/images"
  # The last one is only for this test: it knocks at the desktops.
  for image in $(<"$WORK/images") "$builder" docker.io/library/busybox:1.37; do
    skopeo_to "docker://$image" "$reg/$image"
  done
  echo "$reg/$builder" >"$WORK/builder"
  export CORRAL_BOOTC_BUILDER_IMAGE=$reg/$builder
  kind delete cluster --name "$CLUSTER"
  cluster
  site_registry

  say "No internet"
  [ "$(registry)" = "$reg" ] || fail "our registry has another address now"
  for host in "$reg" docker.io quay.io registry.k8s.io; do
    docker exec "$node" mkdir -p "/etc/containerd/certs.d/$host"
    if [ "$host" = "$reg" ]; then
      printf 'server = "http://%s"\n' "$reg"
    else
      printf 'server = "https://%s"\n[host."http://%s/v2/%s"]\n  capabilities = ["pull", "resolve"]\n  override_path = true\n' "$host" "$reg" "$host"
    fi | docker exec -i "$node" cp /dev/stdin "/etc/containerd/certs.d/$host/hosts.toml"
  done
  reaches https://quay.io/v2/ || fail "the cluster has no internet before"
  net=$(kind_net)
  sudo iptables -I DOCKER-USER -s "$net" ! -d "$net" -j REJECT
  if reaches https://quay.io/v2/; then fail "the cluster still has internet"; fi
  reaches "http://$reg/v2/" || fail "the cluster does not reach the registry"
  ok "the cluster reaches our registry, and not the internet"
  docker exec "$node" crictl pull "$reg/$builder" || fail "the cluster cannot get our copy of the builder"
  parts
  ok "all is installed without internet"
}

# disk: a template from a finished disk in our registry, as Windows needs it. This disk is
# a small Linux. The importer of KubeVirt puts it on a volume, and it comes from our
# registry too.
imported() { [ "$(kubectl -n "$NS" get datavolume "$1" -o jsonpath='{.status.phase}')" = Succeeded ]; }
takes_vms() {
  kubectl -n "$NS" create --dry-run=server -f - <<YAML
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: dry-run}
spec: {runStrategy: Halted, template: {spec: {domain: {devices: {}, memory: {guest: 128Mi}}}}}
YAML
}
is_up() { grep -q 'login:' <<<"$(serial "$1")"; }
disk() {
  local POOL=disk from=https://github.com/kubevirt/containerized-data-importer/releases/download/$CDI_VERSION
  local reg image name
  say "A pool from a finished disk in our registry"
  [ -f "$WORK/builder" ] || fail "disk needs closed"
  desks_space
  reg=$(registry)
  curl -fsSL --retry 5 --retry-all-errors -o "$WORK/cdi.yaml" "$from/cdi-operator.yaml"
  while read -r image; do
    skopeo_to "docker://$image" "$reg/$image"
  done < <(grep -oE 'quay\.io/kubevirt/cdi-[a-z]+:v[0-9.]+' "$WORK/cdi.yaml" | sort -u)
  kubectl create -f "$WORK/cdi.yaml" >/dev/null
  kubectl create -f "$from/cdi-cr.yaml"
  kubectl wait cdi/cdi --for condition=Available --timeout=10m
  # KubeVirt's API starts again when it sees the importer.
  until_ok 300 "KubeVirt works with the importer" takes_vms
  skopeo_to docker://quay.io/kubevirt/cirros-container-disk-demo:latest "$reg/disks/small:1"
  name=$reg/disks/small@$(<"$WORK/digest")

  corral create disk-template --kubevirt -n "$NS" --import "docker://$name" --disk 1Gi --mem 256M --cpu 1 \
    --storage-class csi-hostpath-sc
  until_ok 600 "the disk came from our registry, by digest" imported disk-template-disk
  vdi pool create "$POOL" --from disk-template --size 1 --ephemeral --everybody
  virtctl start disk-1 -n "$NS"
  until_ok 600 "a desktop made from it is up" is_up disk-1
  is_from disk-1 disk-template || fail "the desktop is from $(made_from disk-1)"
  vdi pool delete "$POOL"
  kubectl -n "$NS" delete vm disk-template
  kubectl -n "$NS" delete datavolume disk-template-disk
}

down() {
  local net
  net=$(kind_net 2>/dev/null) && sudo iptables -D DOCKER-USER -s "$net" ! -d "$net" -j REJECT 2>/dev/null || true
  rm -f "$WORK/builder"
  kind delete cluster --name "$CLUSTER"
  docker rm -f "$REGISTRY-tls" "$REGISTRY" >/dev/null 2>&1 || true
  sudo sed -i "/ api\.$DOMAIN$/d" /etc/hosts
}

# client/fleet-test.sh takes the functions only.
[ "${BASH_SOURCE[0]}" = "$0" ] || return 0

case ${1:-} in
  up) up ;;
  image) image ;;
  pool) pool ;;
  test) test_all ;;
  closed) closed ;;
  disk) disk ;;
  fresh) fresh ;;
  desktop) desktop ;;
  down) down ;;
  *) sed -n '2,21s/^# \{0,1\}//p' "$0"; exit 2 ;;
esac
