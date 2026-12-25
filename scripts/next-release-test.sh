#!/usr/bin/env bash
# next-release-test.sh: next-release.sh in a repository of its own.
set -euo pipefail

next=$(cd "$(dirname "$0")" && pwd)/next-release.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init -q
mkdir -p cmd docs/releases

change() { echo "$RANDOM$RANDOM" >>"$1"; git add -A; git commit -qm "$1"; }
# want VERSION DAYS WHY: what is due so many days from now.
want() {
  local got
  got=$(NOW=$(($(date +%s) + $2 * 24 * 3600)) "$next" 2>/dev/null)
  [ "$got" = "$1" ] || { echo "$3: got '$got', want '$1'" >&2; exit 1; }
}

change cmd/main.go
want "" 30 "no release yet, and no notes"
change docs/releases/v0.1.0.md
want v0.1.0 0 "the first notes"
git tag -a v0.1.0 -m v0.1.0
want "" 30 "nothing changed"
change README.md
change cmd/main_test.go
want "" 30 "nothing that a release has"
change cmd/main.go
want "" 6 "too early"
want v0.1.1 8 "a week later"
git tag -a v0.1.1 -m v0.1.1
want "" 30 "a release without notes is not followed by older notes"
change docs/releases/v0.10.0.md
change docs/releases/v0.2.0.md
want v0.2.0 0 "the next notes, in the order of versions"
echo "next-release.sh: ok"
