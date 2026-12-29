#!/usr/bin/env bash
# wait-for-checks.sh: succeed when HEAD may be released. `test` must have passed on
# it, and `kind` on the last commit that kind.yml runs for. Fails when one failed, or
# is not done after two hours. Needs the full history, GH_TOKEN and GH_REPO.
set -euo pipefail

head=$(git rev-parse HEAD)
# The same paths as in .github/workflows/kind.yml.
code=$(git log -1 --first-parent --format=%H -- .github/workflows/kind.yml scripts/kind.sh scripts/person.js \
  scripts/desktop '*.go' go.sum Containerfile Containerfile.follow deploy)

# state COMMIT CHECK: passed, failed or waits. A skipped run says nothing.
state() {
  gh api "repos/$GH_REPO/commits/$1/check-runs?per_page=100&check_name=$2" | jq -r '
    [.check_runs[] | select(.conclusion != "skipped")] | sort_by(.started_at) | last
    | if . == null or .status != "completed" then "waits" elif .conclusion == "success" then "passed" else "failed" end'
}

for ((i = 0; i < ${TRIES:-120}; i++)); do
  [ "$i" = 0 ] || sleep "${PAUSE:-60}"
  test=$(state "$head" test) kind=$(state "$code" kind)
  case "$test $kind" in
    "passed passed") echo "test passed on $head, and kind on $code"; exit 0 ;;
    *failed*) echo "::error::No release: test $test on $head, kind $kind on $code"; exit 1 ;;
  esac
done
echo "::error::No release: the checks did not finish in time (test $test on $head, kind $kind on $code)"
exit 1
