#!/usr/bin/env bash
# Tries `corral bootc-vdi scan` with the real scanner. Needs docker, grype and cosign.
# Usage: scan-test.sh PLUGIN
set -euo pipefail
plugin=$1
dir=$(mktemp -d)
registry=$(docker run -d -p 127.0.0.1::5000 registry:3)
alone='' net=scan-test-$$
trap 'docker rm -f "$registry" $alone >/dev/null; docker network rm "$net" >/dev/null 2>&1 || true; rm -rf "$dir"' EXIT
desk="localhost:$(docker port "$registry" 5000 | head -1 | sed 's/.*://')/desk"

# An image with one Python package, on a system that the scanner knows.
image() { # TAG VERSION
  local at="$dir/$1/usr/lib/python3/site-packages/pillow-$2.dist-info"
  mkdir -p "$at" "$dir/$1/etc"
  printf 'NAME="CentOS Stream"\nID="centos"\nID_LIKE="rhel fedora"\nVERSION_ID="9"\n' > "$dir/$1/etc/os-release"
  printf 'Metadata-Version: 2.1\nName: pillow\nVersion: %s\n' "$2" > "$at/METADATA"
  printf 'FROM scratch\nCOPY . /\n' | docker build -q -t "$desk:$1" -f - "$dir/$1" >/dev/null
  docker push -q "$desk:$1" >/dev/null
}

passes() { # NAME ARGS...
  local name=$1; shift
  "$plugin" scan "$@" > "$dir/out" 2>&1 || { cat "$dir/out"; echo "FAIL - $name: it stopped the image"; exit 1; }
  echo "ok - $name"
}
stops() { # NAME TEXT ARGS...
  local name=$1 text=$2; shift 2
  if "$plugin" scan "$@" > "$dir/out" 2>&1; then cat "$dir/out"; echo "FAIL - $name: it let the image through"; exit 1; fi
  grep -qF -- "$text" "$dir/out" || { cat "$dir/out"; echo "FAIL - $name: no '$text'"; exit 1; }
  echo "ok - $name"
}

image old 9.0.0      # many known vulnerabilities
image good 99.0.0    # none
stops "a vulnerable package stops an image" "pillow" "$desk:old" --than "$desk:good"
passes "the next image, without it, goes through" "$desk:good" --than "$desk:old"
passes "what people have today already does not stop one" "$desk:old" --than "$desk:old"
passes "the result names the digest" "$desk:good" --report "$dir/report.json"
jq -e '.known and (.image | test("/desk@sha256:[0-9a-f]{64}$")) and .data != "" and .scanned != ""' "$dir/report.json" >/dev/null ||
  { cat "$dir/report.json"; echo "FAIL - the report"; exit 1; }

# An exception for one package lets that package through, and nothing else.
"$plugin" scan "$desk:old" --than "$desk:good" --report "$dir/old.json" >/dev/null 2>&1 || true
allow() { jq -r --arg what "$1" '.findings[] | "--allow=\(.id):\($what)=a test"' "$dir/old.json"; }
mapfile -t these < <(allow pillow@9.0.0)
mapfile -t others < <(allow pillow@9.0.1)
passes "exceptions for the version let it through" "$desk:old" --than "$desk:good" "${these[@]}"
stops "exceptions for another version do not" "pillow" "$desk:old" --than "$desk:good" "${others[@]}"

# The data, as on a machine without the internet. It is always older than an hour.
data=$(dirname "$(grype db status -o json | jq -r .path)")
passes "the data from a folder" "$desk:good" --grype-db-dir "$(dirname "$data")" --max-data-age 5d
stops "data that is too old" "max allowed age" "$desk:good" --max-data-age 1h
stops "a folder without data" "could not scan" "$desk:good" --grype-db-dir "$dir/nothing"

# Signatures. The controller's image is signed by our release, and the other one has
# a list of its packages too. Nothing is signed here, as that would end in a public log.
github=(--signer-issuer https://token.actions.githubusercontent.com)
ours=ghcr.io/tuna-os/bootc-vdi:v0.1.0
release=https://github.com/tuna-os/bootc-vdi/.github/workflows/release.yml@refs/heads/main
passes "an image that the release signed" "$ours" "${github[@]}" --signer-identity "$release" --allow "no-data=it has no system" --than "$ours"
stops "an image that somebody else signed" "no good signature" "$ours" "${github[@]}" --signer-identity "$release-not" --allow "no-data=it has no system"
stops "an image that nobody signed" "no good signature" "$desk:good" "${github[@]}" --signer-identity "$release"
stops "a signed image without the attestation" "no good spdxjson attestation" "$ours" "${github[@]}" --signer-identity "$release" --attestation spdxjson --allow "no-data=it has no system"
# Without internet: the keys come from a file, and there is nowhere to download them.
root=$(find "${TUF_ROOT:-$HOME/.sigstore/root}" -name trusted_root.json | head -1)
cp "$root" "$dir/trusted_root.json"
jq '.certificateAuthorities = []' "$root" > "$dir/other_root.json"
export TUF_ROOT="$dir/no-tuf" TUF_MIRROR=http://127.0.0.1:9
stops "the keys cannot be downloaded" "no good signature" "$ours" "${github[@]}" --signer-identity "$release" --allow "no-data=it has no system"
passes "the keys from a file" "$ours" "${github[@]}" --signer-identity "$release" --allow "no-data=it has no system" --than "$ours" --trusted-root "$dir/trusted_root.json"
stops "a file without the keys that signed it" "no good signature" "$ours" "${github[@]}" --signer-identity "$release" --allow "no-data=it has no system" --trusted-root "$dir/other_root.json"
unset TUF_ROOT TUF_MIRROR

# All of it with no way out: a copy of the image and of its signature in a registry
# inside, the data and the keys as files.
# Not with cosign copy: it leaves signatures like ours behind.
docker run --rm --network host ghcr.io/oras-project/oras:v1.3.0 cp -r --to-plain-http "$ours" "${desk%/desk}/bootc-vdi:copy" > "$dir/out" 2>&1 ||
  { cat "$dir/out"; echo "FAIL - the copy"; exit 1; }
docker network create --internal "$net" >/dev/null
alone=$(docker run -d --network "$net" --volumes-from "$registry" registry:3)
inside() { # COMMAND...
  docker run --rm --network "container:$alone" -v "$(realpath "$plugin"):/bin/plugin:ro" -v "$(command -v grype):/bin/grype:ro" \
    -v "$(command -v cosign):/bin/cosign:ro" -v "$(dirname "$data"):/data:ro" -v "$dir/trusted_root.json:/keys.json:ro" \
    -e HOME=/tmp busybox:1.37 "$@" > "$dir/out" 2>&1
}
if inside wget -q -T 5 -O /dev/null http://ghcr.io/; then echo "FAIL - there is a way out"; exit 1; fi
inside wget -q -T 5 -O /dev/null http://localhost:5000/v2/ || { cat "$dir/out"; echo "FAIL - the registry inside does not answer"; exit 1; }
closed=(--grype-db-dir /data --max-data-age 5d --trusted-root /keys.json "${github[@]}")
inside plugin scan localhost:5000/bootc-vdi:copy "${closed[@]}" --signer-identity "$release" --allow "no-data=it has no system" --than localhost:5000/bootc-vdi:copy ||
  { cat "$dir/out"; echo "FAIL - a signed image without internet"; exit 1; }
echo "ok - a signed image is scanned without internet"
if inside plugin scan localhost:5000/desk:good "${closed[@]}" --signer-identity "$release"; then echo "FAIL - an image that nobody signed, without internet"; exit 1; fi
grep -q "no good signature" "$dir/out" || { cat "$dir/out"; echo "FAIL - the reason"; exit 1; }
echo "ok - one that nobody signed is stopped there too"
theirs=cgr.dev/chainguard/static:latest
passes "a signed image with the attestation" "$theirs" "${github[@]}" --than "$theirs" --attestation spdxjson \
  --signer-identity https://github.com/chainguard-images/images/.github/workflows/release.yaml@refs/heads/main

# Real ones. Few have no vulnerability at all, so each is compared with itself.
for real in quay.io/centos-bootc/centos-bootc:stream10 quay.io/almalinuxorg/almalinux-bootc:10; do
  passes "the scanner knows $real" "$real" --than "$real"
  head -4 "$dir/out"
done
# Fedora has no list of vulnerabilities that the scanner reads for each release.
"$plugin" scan quay.io/fedora/fedora-bootc:43 --allow no-data=try --report "$dir/fedora.json" > "$dir/out" 2>&1 || true
head -8 "$dir/out"
jq -c '{system, known, ended, unfixed, types: (.findings | group_by(.type) | map({(.[0].type): length}) | add)}' "$dir/fedora.json"

# A release that nobody has data for.
mkdir -p "$dir/new/etc"
printf 'NAME="Fedora Linux"\nID="fedora"\nVERSION_ID="99"\n' > "$dir/new/etc/os-release"
printf 'FROM scratch\nCOPY . /\n' | docker build -q -t "$desk:new" -f - "$dir/new" >/dev/null
docker push -q "$desk:new" >/dev/null
stops "a system without data does not count as good" "no data for the packages of the system" "$desk:new"
passes "with a reason, it goes through" "$desk:new" --allow "no-data=a test"
