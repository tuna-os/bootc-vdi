#!/usr/bin/env bash
# build.sh [OUT]: the showcase page as static files in OUT (default:
# showcase/dist), with Corral's browser demo in OUT/demo. It publishes nothing by
# itself; the pages workflow does that.
# Serve OUT from localhost or HTTPS: the demo needs a service worker.
# CORRAL_DIR is a checkout of Corral; without it, CORRAL_REF is cloned.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/dist}
ref=${CORRAL_REF:-main}
rm -rf "$out"
mkdir -p "$out"
cp -r "$here/index.html" "$here/media" "$out/"
if [ -z "${CORRAL_DIR:-}" ]; then
  CORRAL_DIR=$(mktemp -d)
  trap 'rm -rf "$CORRAL_DIR"' EXIT
  git clone -q --depth 1 --branch "$ref" https://github.com/tuna-os/corral "$CORRAL_DIR"
fi
"$CORRAL_DIR/scripts/build-web-demo.sh" "$out/demo"
