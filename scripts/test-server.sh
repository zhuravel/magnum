#!/usr/bin/env bash
# test-server: magnum's gate for this checkout's HEAD on the server, for `make test-server`, so that the machine you
# write code on compiles and tests nothing but what only it can test. It sends the commit in a git bundle, waits until
# the server has room (scripts/test-server-run.sh says what it waits for), follows the gate, and prints what failed.
# Beside it, here: the private-name check, whose lists are on this machine alone, and on macOS the packages that only
# macOS builds or runs in full (MAC_PKGS).
#
#   scripts/test-server.sh           the gate of HEAD
#   scripts/test-server.sh --checks  the gate of HEAD without its tests (`make lint-server`): lint, vet and the like
#   scripts/test-server.sh --stop    ends the gate at work on the server
#
# The server is the SSH host in $MAGNUM_SERVER, or in ~/.local/share/magnum/improve/server-host (one line). The gate
# goes on there when the connection drops or this command is killed; run it again to follow it.
#
# Exit status: 0 green. 1 something failed. 2 usage, no server, or changes that no commit holds. 75 no room for an hour,
# or a gate that ended with no result (stopped, out of time or memory).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
# The packages whose programs only a Mac has. Those with a file that Linux leaves out, or no other, and those with a
# test that skips itself off macOS, are added below.
MAC_PKGS=${MAC_PKGS-./internal/app ./internal/launchd ./internal/nudge ./internal/opener ./internal/reveal ./internal/terminal/rexterm}
poll=${TEST_SERVER_POLL:-10} # seconds between two looks

die() { echo "test-server: $*" >&2; exit 2; }
host=${MAGNUM_SERVER:-}
file=${MAGNUM_IMPROVE_DIR:-$HOME/.local/share/magnum/improve}/server-host
if [[ -z $host && -f $file ]]; then read -r host <"$file" || true; fi
[[ $host =~ ^[A-Za-z0-9][A-Za-z0-9._@-]*$ ]] || die "no server is named: write its SSH host into $file"
ssh_opts=(-o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=4)
# shellcheck disable=SC2029 # every word is one of this script's own, or a commit's hash
on() { ssh "${ssh_opts[@]}" "$host" "$*"; }

what=all
case ${1-} in
'') ;;
--checks) what=checks ;;
--stop) on 'systemctl --user stop magnum-gate.service'; exit 0 ;;
*) die "usage: test-server.sh [--checks | --stop]" ;;
esac

[[ -z $(git status --porcelain --untracked-files=no) ]] || die "commit your changes first (a WIP commit will do): the server gets commits only"
new=$(git ls-files --others --exclude-standard | head -3)
[[ -z $new ]] || echo "test-server: not sent, no commit holds them: $(echo "$new" | paste -sd ' ' -)"
sha=$(git rev-parse HEAD)
base=$(git merge-base HEAD origin/master)

tmp=$(mktemp -d "${TMPDIR:-/tmp}/magnum-test-server.XXXXXX")
trap 'git worktree remove --force "$tmp/src" 2>/dev/null || true; rm -rf "$tmp"' EXIT

# From here on everything is the commit's: this checkout may move on, or hold a file that no commit does.
git worktree add -q --detach "$tmp/src" "$sha"
runner=$tmp/src/scripts/test-server-run.sh
make --no-print-directory -C "$tmp/src" check-private

# What the server has already stays out of the bundle; a commit it has whole needs none.
mine=$(git hash-object "$runner").$$
run=gate/run/${mine%.*}.sh
on "mkdir -p gate/run && cat >gate/run/$mine && mv gate/run/$mine $run" <"$runner"
not=()
has=$(on "bash $run seed")
while read -r have; do
    if [[ $have =~ ^[0-9a-f]{40}$ ]] && git cat-file -e "$have^{commit}" 2>/dev/null; then not+=("^$have"); fi
done <<<"$has"
if (($(git rev-list --count "$sha" ${not[@]+"${not[@]}"}) > 0)); then
    git -C "$tmp/src" bundle create -q "$tmp/bundle" HEAD ${not[@]+"${not[@]}"}
    on "cat >gate/in/$sha.$$ && mv gate/in/$sha.$$ gate/in/$sha.bundle" <"$tmp/bundle"
fi

mac=''
if [[ $what == all && $(uname -s) == Darwin && -n $MAC_PKGS ]]; then
    (
        cd "$tmp/src" || exit 1
        st=0
        own=$(GOOS=linux ${GO:-go} list -f '{{if .IgnoredGoFiles}}{{.ImportPath}}{{end}}' ./...) || st=1
        # One whose every file Linux leaves out is not in its list at all.
        only=$(comm -23 <(${GO:-go} list ./... | sort) <(GOOS=linux ${GO:-go} list ./... | sort)) || st=1
        skips=$(git grep -lE 'GOOS != "darwin" \{' -- '*_test.go' | sed 's|^|./|; s|/[^/]*$||') || true
        # shellcheck disable=SC2086 # lists of packages
        all=$(${GO:-go} list $MAC_PKGS $own $only $skips | sort -u) || st=1
        # shellcheck disable=SC2086
        ${GO:-go} test -count=1 -timeout 10m -p 2 $all || st=1
        echo "$st" >"$tmp/mac.st"
    ) >"$tmp/mac.log" 2>&1 &
    mac=$!
fi

echo "test-server: $(git log -1 --format='%h %s' "$sha")"
said='' st='' id='' tries=$((3600 / 20))
while :; do # the wait for room; this very gate at work already is followed, not started again
    if out=$(on "bash $run start $sha $base $what"); then id=${out#run }; break; fi
    if [[ -n $out && $out != "$said" ]]; then echo "test-server: waits: ${out#busy: }"; said=$out; fi
    ((tries-- > 0)) || { echo "test-server: no room on the server for an hour"; exit 75; }
    sleep 20
done

began=$SECONDS lost=0 said=''
while :; do
    sleep "$poll"
    # A network that drops for some minutes ends nothing: the gate goes on there.
    if ! out=$(on "bash $run poll $id" 2>/dev/null); then
        ((++lost <= 40)) || { echo "test-server: the server does not answer; run this again to follow the gate"; exit 75; }
        continue
    fi
    lost=0
    case $out in
    running*)
        if [[ $out != "$said" ]]; then echo "test-server: ${out#running } ($((SECONDS - began)) s)"; said=$out; fi
        ;;
    'done '[0-9]*) st=${out#done }; break ;;
    *) echo "test-server: the gate ended with no result: ${out#gone }"; st=75; break ;;
    esac
done
if [[ $st != 0 ]]; then
    on "bash $run result $id" || true
    echo "test-server: the whole log: ssh $host cat gate/log/$id.log"
fi

if [[ -n $mac ]]; then
    wait "$mac" || true
    if [[ $(cat "$tmp/mac.st" 2>/dev/null) == 0 ]]; then
        echo "test-server: the packages of macOS pass here"
    else
        echo "test-server: FAILED here, a package of macOS:"
        grep -vE '^ok ' "$tmp/mac.log" | tail -n 40 || true
        [[ $st != 0 ]] || st=1
    fi
fi
if [[ $st == 0 ]]; then echo "test-server: green, $((SECONDS - began)) s"; fi
exit "$st"
