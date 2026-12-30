#!/usr/bin/env bash
# ci.sh <sha>
#
# Waits for the CI of a commit pushed to master and says how the jobs that count for the server ended: the three Linux
# ones and Lint (the macOS jobs are slow to start and gate no install). It reads the push's run alone (a scheduled one or
# one started by hand skips the linters), prints each failed job as it ends, then every one of them, and exits 0 when all
# four passed, 1 when one did not, 3 when they did not end within $CI_WAIT minutes (default 120). Run it
# in the background; it asks GitHub once every $CI_POLL seconds (default 45).
set -euo pipefail

[[ $# -eq 1 ]] || { echo "usage: ci.sh <sha>" >&2; exit 2; }
cd "$(dirname "$0")/../../../.."
sha=$(git rev-parse --verify --quiet "$1^{commit}") || { echo "ci: $1 is not a commit of this checkout" >&2; exit 2; }
until=$((SECONDS + ${CI_WAIT:-120} * 60))
run=
seen=
while true; do
    [[ -n $run ]] || run=$(gh run list --workflow CI --event push --branch master --commit "$sha" --limit 1 --json databaseId --jq '.[0].databaseId // empty' 2>/dev/null) || run=
    jobs=
    [[ -z $run ]] || jobs=$(gh run view "$run" --json jobs --jq '.jobs[] | select(.name | test("^(Linux|Lint)")) | "\(.name): \(if .status == "completed" then .conclusion else "running" end)"' 2>/dev/null) || jobs=
    bad=$(grep -vE ': (success|running)$' <<<"$jobs" || true)
    if [[ -n $bad && $bad != "$seen" ]]; then
        echo "$bad"
        seen=$bad
    fi
    if (($(grep -c '^Linux' <<<"$jobs") >= 3 && $(grep -c '^Lint' <<<"$jobs") >= 1)) && ! grep -q ': running$' <<<"$jobs"; then
        echo "ci: ${sha:0:9}: the Linux and Lint jobs ended (run $run)"
        sort <<<"$jobs"
        [[ -z $bad ]]
        exit
    fi
    ((SECONDS < until)) || { echo "ci: ${sha:0:9}: the Linux and Lint jobs did not end in time (run ${run:-not started})" >&2; exit 3; }
    sleep "${CI_POLL:-45}"
done
