#!/usr/bin/env bash
# land.sh [--continue] [--no-push] <branch-or-sha>
#
# Lands an agent's finished work on master in the main checkout: a
# fast-forward when master is an ancestor, else a cherry-pick of the commits
# master lacks. A conflicted docs/DECISIONS.md, where the commit only appends
# entries (above the loop's `## Learned rules` section, which ends the log), is
# resolved by keeping both sides: master's file, then the entries the commit
# appends, then master's section (none dropped, no markers). A conflict in any other file
# stops with what to do (DECISIONS.md already resolved and staged). Before
# landing it dry-runs, on copies of the live registries (the review daemon's,
# the factory's and its agents store), every migration master or the target has that they have
# not applied. The registries are server-evidence.sh's snapshots of the
# server's, on the daemon's own machine the live ones, or $MAGNUM_DB,
# $MAGNUM_FACTORY_DB and $MAGNUM_FACTORY_AGENTS_DB; without one, a migration for it that origin lacks is
# refused. Then the gate (on the server where one is named, `make test-server`) and a push. It builds and restarts nothing: the
# commit goes live when the server installs it, after its CI is green, and on
# the daemon's own machine with scripts/restart.sh (landing.md, "Install").
#
# --continue: after a conflict resolved by hand and `git cherry-pick
# --continue`, picks the rest of the range, skipping the commits whose subject
# master already has (a resolved commit no longer matches its original patch,
# so it would be picked again), then the gate and the push.
#
# --no-push: the landing and the gate as always, and no push: for a
# run whose operator has not said that master may go to origin. It says how
# many commits master is ahead of origin/master, so the push that waits for
# the operator's word is named in the output.
#
# Only on the Mac (uname Darwin): both machines pull master from origin and
# the Mac alone pushes it, so off macOS (the server) it refuses before it
# touches anything, and the branch waits for the Mac to fetch, read and land.
set -euo pipefail

usage="usage: land.sh [--continue] [--no-push] <branch-or-sha>"
resume=false
push=true
target=
for arg in "$@"; do
    case $arg in
    --continue) resume=true ;;
    --no-push) push=false ;;
    -*) echo "land: unknown flag $arg" >&2; echo "$usage" >&2; exit 2 ;;
    *) [[ -z $target ]] || { echo "$usage" >&2; exit 2; }; target=$arg ;;
    esac
done
[[ -n $target ]] || { echo "$usage" >&2; exit 2; }
if [[ $(uname -s) != Darwin ]]; then
    echo "land: landing happens on the Mac: off macOS land.sh never lands on master nor pushes it; leave $target on its" \
        "branch, for the Mac to fetch, read and land" >&2
    exit 1
fi

repo=$(cd "$(dirname "$0")/../../../.." && pwd)
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
live=$mirror
if daemon_here; then live=$HOME/.local/share/magnum; fi
db=${MAGNUM_DB:-$live/magnum.db}
if daemon_here; then live+=/factory; fi
fdb=${MAGNUM_FACTORY_DB:-$live/factory.db}
adb=${MAGNUM_FACTORY_AGENTS_DB:-$live/agents.db}
again="land.sh --continue"
$push || again+=" --no-push"
decisions=docs/DECISIONS.md
cd "$repo"

[[ $(git rev-parse --abbrev-ref HEAD) == master ]] || { echo "land: the checkout is not on master" >&2; exit 1; }
if git rev-parse -q --verify CHERRY_PICK_HEAD >/dev/null; then
    echo "land: a cherry-pick is in progress; resolve it, git add the files, git cherry-pick --continue, then $again $target" >&2
    exit 1
fi
if [[ -n $(git status --porcelain --untracked-files=no) ]]; then
    echo "land: the checkout has uncommitted changes; commit them or ask their owner first" >&2
    git status --short --untracked-files=no >&2
    exit 1
fi

# The full gate runs on the server where one is named (AGENTS.md, "Gate"). A name that cannot be used stops the landing:
# the smaller gate of this machine would pass for it.
gate_target=test
if server_host; then
    gate_target=test-server
elif [[ -n $host || -e $improve/server-host ]]; then # a file that names none is a broken setting, not a missing one
    echo "land: $host_why" >&2
    exit 1
fi

sha=$(git rev-parse --verify "$target^{commit}")
before=$(git rev-parse HEAD)
work=$(mktemp -d "${TMPDIR:-/tmp}/magnum-land.XXXXXX")
trap 'git -C "$repo" worktree remove --force "$work/src" 2>/dev/null || true; rm -rf "$work"' EXIT

# try_migrations <folder> <registry>: applies the migrations of the folder that the registry has not applied (above its
# user_version) and master or the target has, oldest first, as the landing leaves them (the target's text of one it
# changes), to a copy of the registry, and adds them to $pending. Without the registry it refuses those that origin's
# master lacks.
pending=
fork=$(git merge-base "$before" "$sha")
try_migrations() {
    local dir=$1 from=$2 schema m n at added todo=
    if [[ ! -f $from ]]; then
        git rev-parse -q --verify origin/master >/dev/null || { echo "land: this checkout has no origin/master: git fetch first" >&2; exit 1; }
        added=$({ git diff --name-only --diff-filter=AM "$fork" "$sha" -- "$dir"; git diff --name-only --diff-filter=AM origin/master "$before" -- "$dir"; } | sort -u)
        [[ -n $added ]] || return 0
        echo "land: $target or master adds $(tr '\n' ' ' <<<"$added")and there is no copy of the live registry to try it on" \
            "($from): take one with scripts/server-evidence.sh, then land it" >&2
        exit 1
    fi
    schema=$(sqlite3 -readonly "$from" 'PRAGMA user_version')
    for m in $({ git ls-tree --name-only HEAD "$dir"; git ls-tree --name-only "$sha" "$dir"; } | sort -u); do
        n=${m##*/}
        n=${n%%_*}
        if [[ $n =~ ^[0-9]+$ ]] && ((10#$n > schema)); then todo+="$m "; fi
    done
    [[ -n $todo ]] || return 0
    rm -f "$work/copy.db"
    sqlite3 -readonly "$from" ".backup '$work/copy.db'"
    for m in $todo; do
        at=HEAD
        git diff --quiet "$fork" "$sha" -- "$m" || at=$sha
        { echo "PRAGMA foreign_keys=ON; BEGIN;"; git show "$at:$m"; echo "COMMIT; PRAGMA foreign_key_check;"; } |
            sqlite3 "$work/copy.db" >"$work/out" 2>&1 || { echo "land: $m fails on a copy of ${from##*/}:" >&2; cat "$work/out" >&2; exit 1; }
        [[ ! -s $work/out ]] || { echo "land: $m leaves foreign key problems:" >&2; cat "$work/out" >&2; exit 1; }
        echo "land: $m applies cleanly to a copy of ${from##*/}"
    done
    [[ $pending == *"$todo"* ]] || pending+=$todo
}
try_registries() {
    try_migrations internal/store/migrations/ "$db"
    [[ ! -f $adb ]] || try_migrations internal/store/migrations/ "$adb" # the store package migrates it too
    try_migrations internal/factory/registry/migrations/ "$fdb"
}
try_registries

# learned_split <file> <out>: <out>.head is the file up to the self-improving
# loop's `## Learned rules` section, which ends the log, without the blank
# lines before it, and <out>.tail the section (empty without one).
learned_split() {
    awk -v head="$2.head" -v tail="$2.tail" '
        /^## Learned rules[ \t]*$/ { t = 1 }
        t { print >tail; next }
        /^[ \t]*$/ { blank = blank $0 "\n"; next }
        { printf "%s", blank >head; blank = ""; print >head }
    ' "$1"
    touch "$2.head" "$2.tail"
}

# keep_both_decisions resolves a conflicted docs/DECISIONS.md when the commit
# only appends to it, above the `## Learned rules` section when the log has
# one (its parent's file before the section is a prefix of its own, and the
# section is its parent's): master's file before the section, then the text
# the commit appends, unless master already has that text, then master's
# section. A commit that writes into the section is not merged by itself.
keep_both_decisions() {
    local size side
    git show ":1:$decisions" >"$work/base" 2>/dev/null &&
        git show ":2:$decisions" >"$work/ours" 2>/dev/null &&
        git show ":3:$decisions" >"$work/theirs" 2>/dev/null || return 1
    for side in base ours theirs; do
        learned_split "$work/$side" "$work/$side"
    done
    cmp -s "$work/base.tail" "$work/theirs.tail" || return 1
    size=$(wc -c <"$work/base.head" | tr -d ' ')
    head -c "$size" "$work/theirs.head" | cmp -s - "$work/base.head" || return 1
    tail -c +"$((size + 1))" "$work/theirs.head" >"$work/added"
    [[ -s $work/added ]] || return 1
    ! grep -qE '^(<<<<<<<|>>>>>>>)' "$work/ours" "$work/added" || return 1
    {
        cat "$work/ours.head"
        if [[ $(<"$work/ours.head") != *"$(<"$work/added")"* ]]; then
            cat "$work/added"
        fi
        if [[ -s $work/ours.tail ]]; then
            echo
            cat "$work/ours.tail"
        fi
    } >"$decisions"
}

# stop explains a cherry-pick that did not go through and exits.
stop() {
    local c=$1 conflicted=$2 short subject p
    short=$(git rev-parse --short "$c")
    if [[ -z $conflicted ]]; then
        echo "land: $short did not apply:" >&2
        cat "$work/pick.out" >&2
        echo "fix: when master already has its change (an empty pick), git cherry-pick --skip; then $again $target" >&2
        exit 2
    fi
    subject=$(git log -1 --format=%s "$c")
    ((${#subject} <= 80)) || subject="${subject:0:77}..."
    echo "land: conflict in $short ($subject):" >&2
    printf '  %s\n' $conflicted >&2
    if grep -qxF "$decisions" <<<"$conflicted"; then
        echo "  ($decisions: the commit changes more than the end of the file, or of the part above its Learned rules section, so it is not merged by itself)" >&2
    fi
    echo "resolve it ($decisions: keep both entries; the config comments: keep both sides' keys; SKILL.md: keep both" \
        "rules and raise its size cap by the minimum), git add the files, git cherry-pick --continue, then" \
        "$again $target (the rest of the range, then the gate$($push && echo " and the push"))" >&2
    for p in $(printf '%s\n' $conflicted | sed -n -E 's#^(.*)/testdata/[^/]+\.golden$#\1#p' | sort -u); do
        echo "golden files of ./$p conflict: resolve the files they are rendered from first, then regenerate them with" \
            "\`go test ./$p -update\` and git add them before git cherry-pick --continue" >&2
    done
    exit 2
}

# pick cherry-picks one commit. A conflicted docs/DECISIONS.md is resolved by
# keeping both sides (and staged); with no other conflicted file the pick goes
# on, else the landing stops with the rest to resolve by hand.
pick() {
    local c=$1 conflicted
    git cherry-pick "$c" >"$work/pick.out" 2>&1 && return 0
    conflicted=$(git diff --name-only --diff-filter=U)
    if grep -qxF "$decisions" <<<"$conflicted" && keep_both_decisions; then
        git add -- "$decisions"
        echo "land: $(git rev-parse --short "$c"): kept both sides of $decisions (master's entries, then the commit's)"
        conflicted=$(git diff --name-only --diff-filter=U)
        if [[ -z $conflicted ]]; then
            GIT_EDITOR=true git cherry-pick --continue >"$work/pick.out" 2>&1 || stop "$c" ""
            return 0
        fi
    fi
    stop "$c" "$conflicted"
}

if git merge-base --is-ancestor "$before" "$sha"; then
    git merge --ff-only --quiet "$sha"
    echo "land: fast-forwarded master to $(git rev-parse --short HEAD)"
else
    commits=$(git rev-list --reverse --cherry-pick --right-only --no-merges "$before...$sha")
    if $resume && [[ -n $commits ]]; then
        landed=$(git log --format=%s "$(git merge-base "$before" "$sha")..$before")
        rest=
        for c in $commits; do
            if grep -qxF -- "$(git log -1 --format=%s "$c")" <<<"$landed"; then
                echo "land: skipped $(git rev-parse --short "$c"): master has a commit with its subject"
            else
                rest+="$c "
            fi
        done
        commits=$rest
    fi
    if [[ -z $commits ]]; then
        $resume || { echo "land: master already has every commit of $target"; exit 0; }
        echo "land: master has every commit of $target"
    else
        n=0
        for c in $commits; do
            pick "$c"
            n=$((n + 1))
        done
        echo "land: cherry-picked $n commit(s); master is $(git rev-parse --short HEAD)"
    fi
fi
if [[ -n $pending && $(git rev-parse HEAD) != "$sha" ]]; then # a file both sides changed, or you resolved, has a text of its own now
    before=$(git rev-parse HEAD)
    sha=$before fork=$before
    try_registries
fi

gate=$(mktemp "${TMPDIR:-/tmp}/magnum-land-gate.XXXXXX")
# The gate reads a worktree of the commit: another session may commit here while it runs.
landed=$(git rev-parse HEAD)
git worktree add -q --detach "$work/src" "$landed"
if ! mise exec -- make -C "$work/src" "$gate_target" >"$gate" 2>&1; then
    echo "land: the gate failed on master; fix it before pushing (log: $gate)" >&2
    tail -20 "$gate" >&2
    exit 1
fi
rm -f "$gate"
if [[ $(git rev-parse master) != "$landed" ]]; then
    echo "land: master moved while the gate of $(git rev-parse --short "$landed") ran; nothing is pushed: run $again $target" >&2
    exit 1
fi
echo "land: gate green"

next="scripts/ci.sh $(git rev-parse --short "$landed"), then the server installs it"
if $push; then
    git push --quiet origin "$landed:refs/heads/master"
    echo "land: pushed $(git rev-parse --short "$landed")"
else
    ahead=$(git rev-list --count "origin/master..$landed" 2>/dev/null || echo "an unknown number of")
    echo "land: not pushed (--no-push): master $(git rev-parse --short "$landed") is $ahead commit(s) ahead of origin/master"
    next="the push, once the operator says so; the server installs only what is on origin"
fi

[[ -z $pending ]] || echo "land: the live registry lacks migration(s) ${pending% }: say so to whoever installs the commit"
if daemon_here; then next="scripts/restart.sh${pending:+ --migration}, which builds"; fi
echo "land: nothing was built or restarted; next: $next (landing.md, \"Install\")"
