#!/usr/bin/env bash
# next-release.sh: print the version that HEAD should be released as, or nothing
# when no release is due. The reason goes to stderr.
#
# 1. docs/releases/VERSION.md newer than the last release: that version, now.
# 2. Otherwise the next patch version, once the last release is a week old and
#    something that it ships has changed since.
#
# Needs the full history and the tags. NOW (epoch seconds) is for the test.
set -euo pipefail

now=${NOW:-$(date +%s)}
say() { echo "next-release: $*" >&2; }
versions() { grep -xE 'v[0-9]+\.[0-9]+\.[0-9]+' || true; }

last=$(git tag --merged HEAD --list 'v*' | versions | sort -V | tail -n1)
planned=
while read -r v; do
  [ "$v" != "$last" ] && [ "$(printf '%s\n' "$last" "$v" | sort -V | tail -n1)" = "$v" ] || continue
  planned=$v
  break
done < <(find docs/releases -name 'v*.md' -exec basename {} .md \; 2>/dev/null | versions | sort -V)
if [ -n "$planned" ]; then
  say "$planned has release notes and no release"
  echo "$planned"
  exit 0
fi
[ -n "$last" ] || { say "there is no release yet, and no notes for one"; exit 0; }

if git diff --quiet "$last" HEAD -- cmd internal deploy go.mod go.sum Containerfile Containerfile.follow ':!*_test.go'; then
  say "nothing to release since $last"
  exit 0
fi
if [ $((now - $(git for-each-ref --format='%(creatordate:unix)' "refs/tags/$last"))) -lt $((7 * 24 * 3600)) ]; then
  say "$last is less than a week old"
  exit 0
fi
IFS=. read -r major minor patch <<<"${last#v}"
echo "v$major.$minor.$((patch + 1))"
