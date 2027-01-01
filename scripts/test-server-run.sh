#!/usr/bin/env bash
# test-server-run: the server's half of `make test-server` (scripts/test-server.sh sends this file and calls it; you never
# do). It runs magnum's gate beside a live magnum without slowing its reviews: one gate at a time, as the transient user
# unit magnum-gate in background.slice (behind the agents' panes for CPU), with a CPU quota, a memory cap and a time
# limit. Everything it writes is below ~/gate (src, the checkout; cache; mod; home; log), and its temporary files in
# /var/tmp/magnum-gate: a test takes ~ for another machine's home, so they are not below it, and /tmp is in memory there.
#
#   seed                     makes ~/gate, prints the commits src has (the sender leaves them out of its bundle)
#   start <sha> <base> <what>
#                            starts the gate (what: all, or checks for one without tests) of a commit src has or
#                            in/<sha>.bundle holds and prints "run <id>"; the same when that very gate is at work.
#                            "busy: <why>", status 4, when another gate runs, magnum is being built, or the machine or the
#                            reviews are busy
#   poll <id>                "running <phase>", "done <status>", or "gone <why>"
#   result <id>              what failed, and the log's end
#   run <id> <sha> <base> <what> | finish <id> <sha>   the unit's own two commands
#
# The sender puts this file under the hash of its content (run/<hash>.sh), so a gate runs its own version from start to
# end, whatever another sender brings.
#
# The unit has no walls: InaccessiblePaths and the like do nothing in a user unit there, so an absolute path reaches the
# account's files. It is for commits of the operator's own, never for a pull request of somebody else.
set -euo pipefail

# No variable names another place: a gate empties these.
gate=$HOME/gate
tmp=/var/tmp/magnum-gate
self=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
live=$HOME/Projects/magnum # the checkout the daemons are built in
unit=magnum-gate
quota=800% hot_quota=300% # of one core; the second while more than hot_rounds review rounds run
hot_rounds=4
hot_load=12        # the 5-minute load a gate waits for to pass
cache_mb=20480     # what the build cache keeps after a gate, newest first
keep=20            # logs and commits kept

sha_ok() { [[ ${1-} =~ ^[0-9a-f]{40}$ ]] || { echo "test-server-run: no full commit: ${1-}" >&2; exit 2; }; }
id_ok() { [[ ${1-} =~ ^[0-9a-f]{12}-[0-9]+$ ]] || { echo "test-server-run: no gate: ${1-}" >&2; exit 2; }; }
say() { printf '%s\n' "$*"; }

# rounds: the review rounds at work; 0 when the registry does not read.
rounds() {
    sqlite3 -readonly "$HOME/.local/share/magnum/magnum.db" \
        "SELECT count(DISTINCT pr_id) FROM runs WHERE state IN ('pending', 'submitted', 'working', 'ended')" 2>/dev/null || echo 0
}

# building: magnum is built or installed from its live checkout right now.
building() {
    local p
    for p in $(pgrep -u "$(id -u)" -x 'go|make|ansible-playboo' 2>/dev/null); do
        case $(readlink "/proc/$p/cwd" 2>/dev/null) in "$live" | "$live"/*) return 0 ;; esac
    done
    return 1
}

active() {
    case $(systemctl --user show -p ActiveState --value "$unit.service") in
    active | activating | deactivating | reloading) return 0 ;;
    *) return 1 ;;
    esac
}

# tool <name> <version>: the folder of the version mise.toml pins, from mise's own installs. mise is asked from outside
# the checkout, whose mise.toml it was never told to trust.
tool() {
    local d
    d=$(cd / && mise where "$1@$2" 2>/dev/null) || { echo "test-server-run: $1 $2 is not installed on the server" >&2; exit 1; }
    if [[ -d $d/bin ]]; then d=$d/bin; else d=$(dirname "$(find "$d" -maxdepth 2 -name "$1" -type f | head -1)"); fi
    printf '%s' "$d"
}
pin() { sed -n "s/^$1 = \"\(.*\)\"\$/\1/p" "$gate/src/mise.toml"; }

phase() {
    say "== $1 ($(date +%T))"
    printf '%s\n' "$1" >"$gate/phase"
}

# cap_cache removes the entries of Go's build cache used longest ago (Go touches one it uses) until the rest fits.
cap_cache() {
    find "$gate/cache" -type f ! -name 'trim.txt' ! -name README -printf '%T@ %s %p\n' | sort -rn |
        awk -v cap="$((cache_mb * 1024 * 1024))" '{ sum += $2; if (sum > cap) { sub(/^[^ ]+ [^ ]+ /, ""); print } }' |
        xargs -d '\n' -r rm -f --
}

case ${1-} in
seed)
    mkdir -p "$gate"/{in,log,cache,mod,home,run}
    chmod 700 "$gate"
    # The live checkout's history once, so that a bundle holds new commits only. There is no remote: nothing here pushes.
    git init -q "$gate/src"
    for r in $(git -C "$gate/src" remote); do git -C "$gate/src" remote remove "$r"; done
    if ! git -C "$gate/src" rev-parse -q --verify refs/gate/0-seed >/dev/null; then
        git -C "$gate/src" fetch -q "$live" +HEAD:refs/gate/0-seed
    fi
    git -C "$gate/src" for-each-ref --format='%(objectname)' refs/gate
    ;;

start)
    sha=${2-} base=${3-} what=${4-}
    sha_ok "$sha"
    sha_ok "$base"
    [[ $what == all || $what == checks ]] || { echo "test-server-run: no kind of gate: $what" >&2; exit 2; }
    exec 9>"$gate/start.lock"
    flock 9 # two senders at once: one starts, the other reads what it started
    if active; then
        read -r now_id now_sha now_base now_what <"$gate/now" 2>/dev/null || true
        if [[ ${now_sha-} == "$sha" && ${now_base-} == "$base" && ${now_what-} == "$what" ]]; then say "run $now_id"; exit 0; fi
        say "busy: the gate of ${now_id-another commit} runs ($(cat "$gate/phase" 2>/dev/null))"
        exit 4
    fi
    if building; then say "busy: magnum is being built there"; exit 4; fi
    n=$(rounds)
    if ((n > hot_rounds)); then say "busy: $n review rounds are at work"; exit 4; fi
    read -r _ load _ </proc/loadavg
    if ((${load%.*} >= hot_load)); then say "busy: the load is $load"; exit 4; fi
    id=${sha:0:12}-$(date +%s%N) # one of its own, since starts take turns
    echo "$id $sha $base $what" >"$gate/now"
    echo "start" >"$gate/phase"
    systemd-run --user --quiet --collect --unit="$unit" --slice=background.slice \
        -p CPUQuota="$quota" -p MemoryHigh=10G -p MemoryMax=14G -p MemorySwapMax=0 -p TasksMax=4000 -p Nice=15 \
        -p RuntimeMaxSec=45min -p TimeoutStopSec=300 \
        -p "ExecStopPost=/bin/bash $self finish $id $sha" \
        /bin/bash "$self" run "$id" "$sha" "$base" "$what" 9>&- ||
        { say "busy: the gate's unit does not start"; exit 4; }
    say "run $id"
    ;;

run)
    id=$2 sha=$3 base=$4 what=$5
    log=$gate/log/$id
    exec >"$log.log" 2>&1 </dev/null
    phase checkout
    cd "$gate/src"
    if [[ -f $gate/in/$sha.bundle ]]; then git fetch -q "$gate/in/$sha.bundle" HEAD; fi
    git update-ref "refs/gate/$(date +%s)" "$sha"
    git checkout -q --force --detach "$sha"
    git clean -qffdx
    rm -rf "${tmp:?}" "${gate:?}/home"
    mkdir -m 700 "$tmp" "$gate/home"
    gobin=$(tool go "$(pin go)")
    lintbin=$(tool golangci-lint "$(pin golangci-lint)")
    # While many reviews run, or magnum is being built, the gate steps back, and takes its share again after them.
    (
        now=$quota
        while sleep 20; do
            want=$quota
            if (($(rounds) > hot_rounds)) || building; then want=$hot_quota; fi
            if [[ $want != "$now" ]]; then
                systemctl --user set-property --runtime "$unit.service" CPUQuota="$want" && now=$want
                echo "== quota $now"
            fi
        done
    ) &
    # Nothing of the account's environment, and no socket of its session, goes in. No TERM, as on a CI runner: with "dumb"
    # the settings screen's forms draw another layout than their golden frames.
    clean=(env -i HOME="$gate/home" USER="$USER" LOGNAME="$USER" SHELL=/bin/bash LANG=C.UTF-8
        PATH="$gobin:$lintbin:/usr/local/bin:/usr/bin:/bin" XDG_RUNTIME_DIR="$gate/none"
        GOCACHE="$gate/cache" GOMODCACHE="$gate/mod" GOTMPDIR="$tmp" TMPDIR="$tmp" GOTOOLCHAIN=local
        GOLANGCI_LINT_CACHE="$gate/lint" MAGNUM_GATE_LOCKED=1)
    st=0
    step() { # <name> <command>...: a step that fails lets the next ones run, so one gate names every fault
        local name=$1
        shift
        phase "$name"
        "${clean[@]}" "$@" || { st=1; say "== FAILED: $name"; }
    }
    # The lint reports changed lines only, so it reads the packages that hold them: over the whole tree it needs more
    # memory than the unit may take.
    # Each list is made first and read after it: a command that fails here ends the gate with no verdict.
    names=$(git diff --name-only --diff-filter=d "$base" HEAD -- '*.go')
    changed=()
    while read -r d; do
        [[ -z $d || $d == *testdata* ]] || changed+=("./$d")
    done <<<"$(sed -E 's|/[^/]*$||; t; s|.*|.|' <<<"$names" | sort -u)"
    [[ -n $names ]] || changed=()
    lint_for() { # <name> <GOOS>: the linter fails on a package that this system's build leaves out whole
        local dirs built
        dirs=$("${clean[@]}" GOOS="$2" go list -e -f '{{if or .GoFiles .CgoFiles .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' "${changed[@]}")
        [[ -n $dirs ]] || return 0
        mapfile -t built <<<"${dirs//"$PWD"/.}"
        step "$1" env GOOS="$2" GOGC=50 GOMEMLIMIT=8GiB golangci-lint run --new-from-rev="$base" "${built[@]}"
    }
    if ((${#changed[@]} > 0)); then
        lint_for "lint" linux
        lint_for "lint for macOS" darwin
    fi
    step "vet for macOS" env GOOS=darwin CGO_ENABLED=0 go vet ./...
    step "API doc" make --no-print-directory api-doc-check
    step "govulncheck" make --no-print-directory vuln
    if [[ -f scripts/test-server-selftest.sh ]] && ! git diff --quiet "$base" HEAD -- scripts; then
        step "selftest of this gate" scripts/test-server-selftest.sh
    fi
    if [[ $what == checks ]]; then
        step "checks" make --no-print-directory checks
    else
        # The one definition of the gate, with the race detector, and no cached pass: go keys one on the files the test itself
        # opens, not on those a command it starts reads. The engine's tests take as long as all the others, so its two halves
        # (AGENTS.md, "Gate") run beside them.
        pkgs=$("${clean[@]}" go list ./...)
        others=$(grep -v '/internal/engine$' <<<"$pkgs" | paste -sd ' ' -)
        [[ $others == *internal/factory* && $pkgs == *internal/engine* ]] || { say "== FAILED: go list names too few packages"; exit 1; }
        phase "tests"
        parts=() pids=()
        part() { # <name> <packages> <TESTFLAGS> <binaries at once>
            "${clean[@]}" GOFLAGS='-race -gcflags=modernc.org/...=-d=checkptr=0' TEST_P="$4" \
                make --no-print-directory gate TEST_PKGS="$2" TESTFLAGS="$3" >"$log.$1" 2>&1 &
            pids+=($!) parts+=("$1")
        }
        part others "$others" '-count=1' 4
        part engine-A ./internal/engine '-count=1 -run=^TestA' 1
        part engine-B-Z ./internal/engine '-count=1 -run=^Test[B-Z]' 1
        for i in "${!pids[@]}"; do
            wait "${pids[i]}" || { st=1; say "== FAILED: tests, ${parts[i]}"; }
            cat "$log.${parts[i]}"
            rm -f "$log.${parts[i]}"
        done
    fi
    phase "end"
    # The one word that makes a gate green or red. systemd's result is none: it calls a unit that somebody stops a success.
    printf 'done %s\n' "$st" >"$log.verdict"
    exit "$st"
    ;;

finish) # systemd gives $SERVICE_RESULT: timeout, oom-kill, exit-code, and success for a unit that was stopped too
    id=$2 sha=$3
    log=$gate/log/$id
    why=${SERVICE_RESULT:-unknown}
    verdict=$(cat "$log.verdict" 2>/dev/null || true)
    if [[ -z $verdict && $why == success ]]; then why='stopped'; fi
    rm -rf "${tmp:?}"
    rm -f "$gate/in/$sha.bundle"
    find "$gate/in" -type f -mmin +240 -delete # of a gate that was sent and never started
    cap_cache
    find "$gate/log" -name '*.log' -printf '%T@ %p\n' | sort -rn | tail -n +$((keep + 1)) | cut -d' ' -f2- |
        while read -r f; do rm -f -- "${f%.log}".*; done
    find "$gate/run" -name '*.sh' -mtime +30 -delete
    git -C "$gate/src" for-each-ref --sort=-refname --format='%(refname)' refs/gate | sed '/0-seed$/d' | tail -n +$((keep + 1)) |
        while read -r r; do git -C "$gate/src" update-ref -d "$r"; done
    # The answer comes last: who reads it finds the unit's work done.
    case "$verdict/$why" in
    'done 0/success' | 'done 1/exit-code') echo "$verdict" >"$log.new" ;;
    *) echo "gone $why" >"$log.new" ;;
    esac
    rm -f "$log.verdict"
    mv "$log.new" "$log.status"
    ;;

poll)
    id_ok "${2-}"
    if [[ -f $gate/log/$2.status ]]; then
        cat "$gate/log/$2.status"
    elif active && [[ $(cut -d' ' -f1 "$gate/now" 2>/dev/null) == "$2" ]]; then
        say "running $(cat "$gate/phase" 2>/dev/null)"
    elif [[ -f $gate/log/$2.status ]]; then # it ended between the two looks
        cat "$gate/log/$2.status"
    else
        say "gone without a word"
    fi
    ;;

result)
    id_ok "${2-}"
    log=$gate/log/$2.log
    grep -nE '^(== |--- FAIL|FAIL|panic:|WARNING: DATA RACE|make.*(Error|\*\*\*))|^[^ ]+\.go:[0-9]+:[0-9]+: ' "$log" | grep -v '== quota' | head -60 || true
    say "-- the log's end"
    tail -n 15 "$log"
    ;;

*)
    echo "usage: test-server-run.sh seed|start|poll|result (see its head)" >&2
    exit 2
    ;;
esac
