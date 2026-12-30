#!/usr/bin/env bash
# release.sh: what a release has, without its signatures. The release workflow
# runs it. It needs go and jq, and publishes nothing, so try it at any time:
#
#   scripts/release.sh v0.1.0 ghcr.io/tuna-os/bootc-vdi@sha256:... \
#     ghcr.io/tuna-os/bootc-vdi-follow@sha256:... \
#     quay.io/containerdisks/fedora@sha256:... dist
#
# corral-bootc-vdi-OS-ARCH      the plugin, which installs exactly these images
# controller.yaml               deploy/, with that image
# flightctl-role.yaml
# images.txt                    what a site without internet must copy
# marketplace-index.json        for corral marketplace add
# SHA256SUMS
set -euo pipefail

[ $# = 5 ] || { sed -n '2,15s/^# \{0,1\}//p' "$0" >&2; exit 2; }
tag=$1 image=$2 follow=$3 builder=$4 out=$5
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "the tag must be like v1.2.3, not $tag" >&2; exit 2; }
for name in "$image" "$follow" "$builder"; do
  [[ $name =~ ^[a-z0-9./-]+@sha256:[0-9a-f]{64}$ ]] || { echo "the image must have a digest, not $name" >&2; exit 2; }
done
mkdir -p "$out"
out=$(cd "$out" && pwd)
[ -z "$(ls -A "$out")" ] || { echo "$out is not empty" >&2; exit 2; }
cd "$(dirname "$0")/.."
from=https://github.com/${GITHUB_REPOSITORY:-tuna-os/bootc-vdi}

for os in linux darwin; do
  for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X main.version=${tag#v} -X main.image=$image -X main.followImage=$follow" \
      -o "$out/corral-bootc-vdi-$os-$arch" ./cmd/corral-bootc-vdi
  done
done

sed -E "s|^( *image:) bootc-vdi:dev .*|\1 $image|" deploy/controller.yaml >"$out/controller.yaml"
grep -qF "image: $image" "$out/controller.yaml" || { echo "deploy/controller.yaml has another image" >&2; exit 1; }
cp deploy/flightctl-role.yaml "$out/"

cat >"$out/images.txt" <<LIST
# The images of bootc-vdi $tag, and the flag that takes the name of your copy.
# KubeVirt, the storage, Flight Control, Corral and your desktops have their own.
$image	corral bootc-vdi install --image
$follow	corral bootc-vdi create --follow-image, and follow --in-cluster --image
$builder	corral bootc-vdi create --builder-image, and follow --in-cluster --builder-image
LIST

# The plugin says itself what it is and what it asks for.
platforms={}
for file in "$out"/corral-bootc-vdi-*; do
  name=$(basename "$file")
  platform=${name#corral-bootc-vdi-}
  platforms=$(jq -c --arg platform "${platform/-//}" --arg url "$from/releases/download/$tag/$name" \
    --arg sha "$(sha256sum "$file" | cut -d' ' -f1)" '.[$platform] = {url: $url, sha256: $sha}' <<<"$platforms")
done
go run -ldflags "-X main.version=${tag#v}" ./cmd/corral-bootc-vdi --corral-plugin-metadata |
  jq --arg from "$from" --argjson platforms "$platforms" '{
    schemaVersion: "corral.marketplace/v2",
    name: "bootc-vdi",
    publisher: {name: "tuna-os", url: "https://github.com/tuna-os"},
    plugins: [{
      name, description, version, homepage: $from, license: "Apache-2.0",
      pluginApi: .api, corral: ">=0.9.0", publisher: {name: "tuna-os", url: $from},
      capabilities, permissions, supportedBackends, ui, platforms: $platforms}]}' >"$out/marketplace-index.json"

(cd "$out" && sha256sum -- * >SHA256SUMS)
