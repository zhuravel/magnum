#!/usr/bin/env bash
# selftest.sh
#
# Tests the scripts here against throwaway git repositories in a temporary
# directory (under $TMPDIR), never the real repository, registry or daemon:
#   - bash -n on every script;
#   - land.sh: a conflict confined to docs/DECISIONS.md lands with both
#     entries whole and in order (above the Learned rules section when the
#     log ends with one), a commit that edits an old entry, writes into that
#     section or has another conflicted file stops, golden files name `go test ./<pkg> -update`, a
#     cherry-pick in progress is refused, --continue after a resolution by
#     hand picks the rest and skips the resolved commit, a re-pick never
#     duplicates an entry, a migration the registry lacks is dry-run and
#     not built, --no-push lands, gates and builds and leaves origin as it
#     was, and off macOS (a fake uname) it lands, pushes and builds nothing;
#   - restart.sh: its arguments and the drain it runs, and daemon-restart's exit 3 (restarted, no tick yet), after
#     which --migration still resumes;
#   - eval-at.sh: its arguments, run directory, worktree, build and log, the
#     cleanup on a failure, a failing baseline's non-zero exit, the guards
#     one case each (from $(cat <file>) in zsh and bash, or as one argument),
#     the reuse of a stored replay with the same inputs
#     and Go files (and none with other Go files, an unknown commit or
#     --fresh), and the report with the points it prints;
#   - evidence.sh: against a registry with only the columns it reads, the rejected findings of claude-review
#     alone split into those matching a finding of its report and those matching a bullet of its Rejected
#     list (the self column and table), a nudge run whose twin is listed left out of the posted reviews, the
#     test-gap class per repository (its words matched in any case, a title's "(in the fix for" part not
#     read, the latest answer of each finding, the rounds of test gaps only), and the fixer trial line (the
#     replies to a fix run's own commits, those naming "also at", and the next round's tagged findings on the
#     answered round's paths, read from the round's first run when its nudge twin is the later one; the runs split
#     at a PR's handover to the factory, the factory's read from its agents store), the misses'
#     origin, stage and posted catch, each answered thread's reply time and posting skill hash (and the count of
#     threads without them), the recovery rounds by cause and the warn and error kinds per day; against a
#     factory registry with only the columns it reads, its holds and alerts by their real kinds and phases, the time
#     per stage (after the publish left out), the waits on you by cause (a wait of several spans once), the take
#     rate of recommended answers by role, the liaison's notes (scrubbed, cut to their last lines), the factory's
#     own since (--factory-since: its tables, notes and report directories clipped to it), a since that is no time
#     refused, the report directories since a UTC since in any time zone, the scrub's patterns against the Go
#     files with a sample of each (values across a line break and past the 80-line cut too), a long dotted line and
#     600 KB of eyJ scrubbed in seconds with no word dropped and no line cut, so no part of a long secret and no
#     secret parted from its key shows, nor the secrets that go on past a word over 2,000 characters (a quote, a
#     -----BEGIN or a key in it, a key before " :" or " =", a glued authorization:Bearer), the value under a quoted
#     key ("password": "x") or an env-style name (DB_PASSWORD=), no notes read through a link, from a folder, an
#     unreadable file, a file over 1 MiB or a foreign folder, notes that start as a left-out note does scrubbed all
#     the same, lens 13's stats command with the local date of the factory's since, and a since that is no real time
#     and wrong arguments refused.
#   - evidence.sh's crashes, from synthetic crash reports: the crashes of panes, agents and magnum grouped by app, signal
#     and top frames, with the parent process (magnum's own crash with what ended it and its launchd job too) and the
#     roles at work then (the review registry, the factory's agents store, a local review
#     round, an eval replay), each with the crashes its runs cover, tied roles together, and a crash codex started
#     counted only for codex's runs, other processes, an old report, no crash and an unreadable one left out, nothing
#     shown beyond app, signal, frames and times, launchd's denials counted from a fake log show cut at a day and at
#     its time limit, and coredumpctl's core dumps on Linux, or a line without coredumpctl. No run reads the machine's
#     crash reports, core dumps, eval replays or unified log, on macOS or on Linux.
#   - BSD's and GNU's coreutils alike (macOS, and Linux with GNU's or uutils'): no script nor the skill's prose uses a
#     flag of date, touch, stat or sed that only one reads, and evidence.sh and land.sh give the same results with a
#     fake date, stat and touch of each kind first on PATH, each refusing the other kind's flags.
#   - evidence.sh's skills and subagents of the Claude agents, from synthetic transcripts: per role, the skills its
#     sessions loaded (starred where the checkout's prompts name one) and its subagent calls by model, a Codex session,
#     an old one and one without a transcript left out, no prompt, path or id printed, and a registry without the
#     columns. No run reads the machine's transcripts.
#   - evidence.sh's answered threads: a PR with a fix-cycle folder listed once, from the newest file, a reply an agent
#     tagged as an agent's, the classes of a thread's replies in order, a fix that stands when its author's last reply
#     answers another person, and a seen note as no answer.
#   - evidence.sh's environment values in transcripts, from a fake transcript with a fake variable and a fake value: the
#     variable's name and a class per role and day, and the value nowhere in the output.
# git, make and sqlite3 are real. mise, go, log, uname (it says Darwin) and bin/magnum are fakes on PATH.
# It prints one line per check and stops at the first failure.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp_root=${TMPDIR:-/tmp}
tmp=$(mktemp -d "${tmp_root%/}/magnum-selftest.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

checks=0
ok() { checks=$((checks + 1)); echo "ok    $*"; }
fail() {
    echo "FAIL  $*" >&2
    [[ ! -s $tmp/out ]] || { echo "----- output:" >&2; cat "$tmp/out" >&2; }
    exit 1
}
# run <cmd...>: runs it with its output in $tmp/out and its exit code in $rc.
run() {
    rc=0
    "$@" >"$tmp/out" 2>&1 || rc=$?
}
has() { grep -qF -- "$1" "$tmp/out"; }
count() { grep -cxF -- "$1" "$2" || true; }

for s in "$here"/*.sh; do
    bash -n "$s" || fail "bash -n $(basename "$s")"
done
ok "bash -n on every script"

# Git without the operator's configuration (hooks, signing, templates), and
# with no background maintenance in the throwaway repositories: a commit and
# the receiving side of a push would start `git maintenance run --auto
# --detach` there, which only a global config file turns off for both.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=$tmp/gitconfig
printf '[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n' >"$GIT_CONFIG_GLOBAL"
export GIT_AUTHOR_NAME=selftest GIT_AUTHOR_EMAIL=selftest@example.com
export GIT_COMMITTER_NAME=selftest GIT_COMMITTER_EMAIL=selftest@example.com

# Fakes: mise runs what follows "--", go build writes the fake magnum, which
# records its arguments and prints what a drain prints, the stored replays in
# $FAKE_BASELINE for `eval baseline`, and a run's first line and report for
# `eval run`.
mkdir -p "$tmp/bin"
cat >"$tmp/bin/mise" <<'EOF'
#!/bin/sh
while [ $# -gt 0 ] && [ "$1" != "--" ]; do shift; done
[ $# -gt 0 ] && shift
exec "$@"
EOF
cat >"$tmp/bin/go" <<'EOF'
#!/bin/sh
[ "$1" = build ] || exit 1
out=
while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done
pwd >"$FAKE_GO_PWD"
mkdir -p "$(dirname "$out")" && cp "$FAKE_MAGNUM" "$out" && chmod +x "$out"
EOF
cat >"$tmp/fake-magnum" <<'EOF'
#!/bin/sh
for a in "$@"; do printf '%s\n' "$a"; done >>"$FAKE_MAGNUM_ARGS"
case $1 in
daemon-restart)
    echo "draining (pid 1): no new rounds start; waiting for 1 round(s) in flight (at most 30m0s): example/app#1 (reviewing)"
    echo "draining: 1 round(s) in flight after 15s: example/app#1 (reviewing)"
    echo "drained after 20s: no round in flight"
    echo "restarted the daemon"
    if [ -n "${FAKE_RESTART_EXIT:-}" ]; then
        echo "magnum daemon-restart: warning: the new daemon has not ticked in 90s" >&2
        exit "$FAKE_RESTART_EXIT"
    fi ;;
eval)
    if [ "$2" = baseline ]; then
        if [ -n "${FAKE_BASELINE_EXIT:-}" ]; then
            echo 'magnum eval baseline: eval: unknown case case-x (corpus has: case-a)' >&2
            exit "$FAKE_BASELINE_EXIT"
        fi
        [ -z "${FAKE_BASELINE:-}" ] || cat "$FAKE_BASELINE"
        exit 0
    fi
    echo "fake magnum: $*"
    echo "eval run 20261008-120000: 1 case(s), corpus eval.toml, results in state"
    echo
    echo "run 20261008-120000  \"label\""
    echo "codex: +1 points (case-b +1)" ;;
esac
exit "${FAKE_MAGNUM_EXIT:-0}"
EOF
# uname -s says Darwin, so land.sh lands here on any machine, as on the Mac (5b says Linux, and land.sh refuses).
real_uname=$(command -v uname)
for os in Darwin Linux; do
    mkdir -p "$tmp/uname-$os"
    printf '#!/bin/sh\n[ "$*" = -s ] && { echo %s; exit 0; }\nexec %s "$@"\n' "$os" "$real_uname" >"$tmp/uname-$os/uname"
    chmod +x "$tmp/uname-$os/uname"
done
cp "$tmp/uname-Darwin/uname" "$tmp/bin/uname"
chmod +x "$tmp/bin/mise" "$tmp/bin/go" "$tmp/fake-magnum"
export PATH=$tmp/bin:$PATH FAKE_MAGNUM=$tmp/fake-magnum FAKE_MAGNUM_ARGS=$tmp/magnum-args FAKE_GO_PWD=$tmp/go-pwd
export MAGNUM_DB=$tmp/no-registry.db
# No review daemon is installed in this home, as on the machine a run works on; $tmp/daemon-home has one (its
# LaunchAgent, which common.sh looks for where uname says Darwin), and "at_daemon <cmd...>" runs a script there.
mkdir -p "$tmp/home" "$tmp/daemon-home/Library/LaunchAgents"
: >"$tmp/daemon-home/Library/LaunchAgents/zhuravel.magnum.plist"
export HOME=$tmp/home
unset MAGNUM_SERVER MAGNUM_IMPROVE_DIR MAGNUM_CHECKOUT
at_daemon() { HOME=$tmp/daemon-home "$@"; }
# No evidence.sh run reads the machine's crash reports, core dumps, eval replays or unified log: the crash folders and
# the eval folder are empty, and a fake log records its arguments in $FAKE_LOG_ARGS and prints $FAKE_LOG_SHOW (nothing
# when it is unset) or sleeps $FAKE_LOG_SLEEP seconds. Every run reads crashes as on macOS, on Linux too (31 says Linux
# where it means it), and the coredumpctl it would run is one that is not there (31 names its fake).
mkdir -p "$tmp/no-crashes"
export MAGNUM_CRASH_DIRS=$tmp/no-crashes MAGNUM_EVAL_DIR=$tmp/no-eval MAGNUM_CRASH_OS=Darwin \
    MAGNUM_CRASH_COREDUMPCTL=$tmp/no-coredumpctl/coredumpctl
# Nor the machine's Claude transcripts: the projects folder is empty.
mkdir -p "$tmp/no-projects"
export MAGNUM_CLAUDE_PROJECTS=$tmp/no-projects
cat >"$tmp/bin/log" <<'EOF'
#!/bin/sh
[ -z "${FAKE_LOG_ARGS:-}" ] || printf '%s\n' "$@" >"$FAKE_LOG_ARGS"
[ -z "${FAKE_LOG_SLEEP:-}" ] || exec sleep "$FAKE_LOG_SLEEP"
[ -z "${FAKE_LOG_SHOW:-}" ] || cat "$FAKE_LOG_SHOW"
EOF
chmod +x "$tmp/bin/log"

# The throwaway repository: the scripts (and scrub.py, which evidence.sh loads) at their place in the tree, a gate and
# a build that do nothing real, a DECISIONS.md, and a bare origin.
repo=$tmp/repo
scripts=$repo/.claude/skills/magnum-improve/scripts
git init -q --bare -b master "$tmp/origin.git"
git init -q -b master "$repo"
mkdir -p "$scripts" "$repo/docs" "$repo/internal/agents/testdata"
cp "$here"/*.sh "$here/scrub.py" "$scripts/"
cp "$here/../rules.txt" "$repo/.claude/skills/magnum-improve/"
printf 'test:\n\t@echo here >"$${GATE_RAN:-/dev/null}"\n\t@$${GATE_DOES:-true}\ntest-server:\n\t@echo server >"$${GATE_RAN:-/dev/null}"\nbuild:\n\t@mkdir -p bin && cp "$$FAKE_MAGNUM" bin/magnum\n' >"$repo/Makefile"
printf 'bin/\n' >"$repo/.gitignore"
cat >"$repo/docs/DECISIONS.md" <<'EOF'
# Decisions

## Runtime

- **First.** One line.
  Second line.
EOF
echo base >"$repo/x.txt"
echo golden >"$repo/internal/agents/testdata/judge.golden"
cd "$repo"
git add -A
git commit -q -m "base"
git remote add origin "$tmp/origin.git"
git push -q -u origin master
base=$(git rev-parse HEAD)

# Entries share a blank line and a last line, as real ones do: a line-based
# merge would interleave them.
master_entry='- **Master entry.** Its text.

  A second paragraph.
  No new dependencies.'
branch_entry='- **Branch entry.** Other text.

  Another paragraph.
  No new dependencies.'

# commit_on <branch-or-""> <message> <path=content>...: one commit, on a new
# branch from $base when a branch is named; content "+text" appends.
commit_on() {
    local b=$1 msg=$2 kv
    shift 2
    if [[ -n $b ]]; then git checkout -q -b "$b" "$base"; fi
    for kv in "$@"; do
        mkdir -p "$(dirname "${kv%%=*}")"
        if [[ ${kv#*=} == +* ]]; then
            printf '%s\n' "${kv#*=+}" >>"${kv%%=*}"
        else
            printf '%s\n' "${kv#*=}" >"${kv%%=*}"
        fi
    done
    git add -A
    git commit -q -m "$msg"
    if [[ -n $b ]]; then git checkout -q master; fi
}

# 1. Both sides append to DECISIONS.md: it lands with both entries whole.
commit_on b1 "branch one" "docs/DECISIONS.md=+$branch_entry" "b.txt=b"
commit_on "" "master one" "docs/DECISIONS.md=+$master_entry" "a.txt=a"
{ git show "$base:docs/DECISIONS.md"; printf '%s\n%s\n' "$master_entry" "$branch_entry"; } >"$tmp/want"
run "$scripts/land.sh" b1
[[ $rc == 0 ]] || fail "land.sh b1 exits 0 (got $rc)"
cmp -s docs/DECISIONS.md "$tmp/want" || { diff "$tmp/want" docs/DECISIONS.md >&2 || true; fail "DECISIONS.md holds master's entry, then the branch's, whole"; }
ok "a DECISIONS.md-only conflict lands with both entries whole, master's first"
! grep -qE '^(<<<<<<<|=======|>>>>>>>)' docs/DECISIONS.md || fail "no conflict markers are left"
[[ -f b.txt && -z $(git status --porcelain --untracked-files=no) ]] || fail "the commit's other file landed and the tree is clean"
has "kept both sides of docs/DECISIONS.md" || fail "land.sh says it kept both sides"
ok "no markers, the commit's other files landed, the merge is announced"
[[ $(git rev-parse origin/master) == $(git rev-parse HEAD) && ! -e bin/magnum ]] || fail "land.sh pushed and built nothing"
has "next: scripts/ci.sh $(git rev-parse --short HEAD), then the server installs it" || fail "land.sh names the CI and the server's install"
ok "the gate ran, master was pushed, nothing was built, and the CI and the server's install come next"

# 2. A commit that edits an old entry is not merged by itself.
base=$(git rev-parse HEAD)
commit_on b2 "branch two" "docs/DECISIONS.md=# Decisions, edited"
commit_on "" "master two" "docs/DECISIONS.md=+- **Another.** text"
before=$(git rev-parse HEAD)
run "$scripts/land.sh" --no-push b2
[[ $rc == 2 ]] && has "not merged by itself" && has "land.sh --continue --no-push b2" || fail "an edit of an old entry stops with exit 2"
git cherry-pick --abort
[[ $(git rev-parse HEAD) == "$before" ]] || fail "nothing landed"
ok "a commit that changes more than the end of DECISIONS.md stops"

# 3. Another conflicted file stops; a cherry-pick in progress is refused; a
#    re-pick without --continue duplicates no entry; --continue picks the rest.
base=$(git rev-parse HEAD)
git checkout -q -b b3 "$base"
printf '%s\n' theirs >x.txt
printf '%s\n' "- **Entry D1.** text" >>docs/DECISIONS.md
git add -A
git commit -q -m "branch three, part one"
printf '%s\n' "- **Entry D2.** text" >>docs/DECISIONS.md
echo y >y.txt
git add -A
git commit -q -m "branch three, part two"
git checkout -q master
commit_on "" "master three" "x.txt=ours" "docs/DECISIONS.md=+- **Entry M3.** text"
run "$scripts/land.sh" b3
[[ $rc == 2 ]] && has "x.txt" && has "land.sh --continue b3" || fail "a conflict in x.txt stops with exit 2 and names --continue"
{ git show "$base:docs/DECISIONS.md"; printf '%s\n' "- **Entry M3.** text" "- **Entry D1.** text"; } >"$tmp/want"
[[ $(git diff --name-only --diff-filter=U) == x.txt ]] || fail "only x.txt is left to resolve"
cmp -s docs/DECISIONS.md "$tmp/want" || fail "DECISIONS.md holds master's entry, then the commit's"
[[ -z $(git diff -- docs/DECISIONS.md) ]] || fail "DECISIONS.md is staged"
ok "a conflict in another file stops and says land.sh --continue, with DECISIONS.md already resolved and staged"
run "$scripts/land.sh" --continue b3
[[ $rc == 1 ]] && has "cherry-pick is in progress" || fail "land.sh refuses while a cherry-pick is in progress"
ok "a cherry-pick in progress is refused"
echo theirs >x.txt
git add x.txt
GIT_EDITOR=true git cherry-pick --continue >/dev/null
resolved=$(git rev-parse HEAD)
run "$scripts/land.sh" b3
[[ $rc == 2 && $(count "- **Entry D1.** text" docs/DECISIONS.md) == 1 ]] ||
    fail "a re-pick of the resolved commit stops and leaves its entry once"
ok "a re-pick of a resolved commit (land.sh without --continue) stops and duplicates no entry"
if git rev-parse -q --verify CHERRY_PICK_HEAD >/dev/null; then git cherry-pick --skip >/dev/null 2>&1; fi
[[ $(git rev-parse HEAD) == "$resolved" ]] || fail "the re-pick committed nothing"
run "$scripts/land.sh" --continue b3
[[ $rc == 0 ]] || fail "land.sh --continue b3 exits 0 (got $rc)"
has "skipped" || fail "--continue skips the resolved commit"
[[ $(git log --format=%s "$base..HEAD" | grep -cx "branch three, part one") == 1 ]] || fail "the resolved commit is on master once"
[[ -f y.txt && $(count "- **Entry D2.** text" docs/DECISIONS.md) == 1 && $(count "- **Entry D1.** text" docs/DECISIONS.md) == 1 ]] ||
    fail "the rest of the range landed, each entry once"
[[ $(git rev-parse origin/master) == $(git rev-parse HEAD) ]] || fail "--continue pushed"
ok "--continue skips the resolved commit by subject, picks the rest, gates and pushes"

# 4. Golden files in a conflict: the message says how to regenerate them.
base=$(git rev-parse HEAD)
commit_on b4 "branch four" "internal/agents/testdata/judge.golden=theirs"
commit_on "" "master four" "internal/agents/testdata/judge.golden=ours"
run "$scripts/land.sh" b4
[[ $rc == 2 ]] && has 'go test ./internal/agents -update' || fail "a golden conflict names go test ./internal/agents -update"
git cherry-pick --abort
ok "a conflict in golden files says to regenerate them with go test ./internal/agents -update"

# 4b. The log ends with the self-improving loop's `## Learned rules` section:
#     both sides insert their entries above it, and the landing keeps both
#     there, master's first, with the section as master has it (an entry the
#     loop added meanwhile included).
ops=$(<docs/DECISIONS.md)
section='## Learned rules

The loop appends these.'
commit_on "" "learned rules" "docs/DECISIONS.md=$ops

$section"
base=$(git rev-parse HEAD)
commit_on b6 "branch six" "docs/DECISIONS.md=$ops
- **Branch six.** text

$section" "b6.txt=b"
commit_on "" "master six" "docs/DECISIONS.md=$ops
- **Master six.** text

$section

- **A learned rule.** text"
printf '%s\n' "$ops" "- **Master six.** text" "- **Branch six.** text" "" "$section" "" "- **A learned rule.** text" >"$tmp/want"
run "$scripts/land.sh" b6
[[ $rc == 0 ]] || fail "land.sh b6 exits 0 (got $rc)"
cmp -s docs/DECISIONS.md "$tmp/want" || { diff "$tmp/want" docs/DECISIONS.md >&2 || true; fail "both entries above the Learned rules section, the section whole"; }
[[ -f b6.txt ]] && has "kept both sides of docs/DECISIONS.md" || fail "the commit landed with both sides of DECISIONS.md kept"
ok "entries both sides insert above the Learned rules section land with both kept there, master's first"
base=$(git rev-parse HEAD)
commit_on b7 "branch seven" "docs/DECISIONS.md=$(<docs/DECISIONS.md)
- **Into the section.** text"
commit_on "" "master seven" "docs/DECISIONS.md=+- **Another learned rule.** text"
before=$(git rev-parse HEAD)
run "$scripts/land.sh" b7
[[ $rc == 2 ]] && has "not merged by itself" || fail "a commit that writes into the Learned rules section stops with exit 2"
git cherry-pick --abort
[[ $(git rev-parse HEAD) == "$before" ]] || fail "nothing landed"
ok "a commit that writes into the Learned rules section is not merged by itself"

# 4c. --no-push: the landing and the gate as always, and origin's master
#     stays where it was; the output says how far ahead master is.
base=$(git rev-parse HEAD)
pushed=$(git ls-remote "$tmp/origin.git" refs/heads/master | cut -f1)
commit_on b9 "branch nine" "b9.txt=b"
MAGNUM_SERVER=example-server GATE_RAN=$tmp/gate-ran run "$scripts/land.sh" --no-push b9
[[ $rc == 0 ]] || fail "land.sh --no-push b9 exits 0 (got $rc)"
[[ $(cat "$tmp/gate-ran") == server ]] || fail "with a server named the gate is make test-server"
has "not pushed (--no-push)" && has "commit(s) ahead of origin/master" && ! has "land: pushed" && ! has "ci.sh" ||
    fail "land.sh --no-push says that it did not push and how far ahead master is, and names no CI to wait for"
[[ -f b9.txt ]] || fail "--no-push landed"
[[ $(git ls-remote "$tmp/origin.git" refs/heads/master | cut -f1) == "$pushed" ]] ||
    fail "--no-push left origin's master as it was"
ok "--no-push lands and gates, and pushes nothing"

# 4d. Only the commit the gate passed is pushed: one that master got meanwhile stays here. And a server's name that cannot
#     be used stops the landing before anything lands.
commit_on b9d "during the gate" "b9d.txt=x"
was=$(git rev-parse HEAD)
MAGNUM_SERVER=-oProxyCommand=x run "$scripts/land.sh" b9d
[[ $rc == 1 && $(git rev-parse HEAD) == "$was" ]] && has "is no SSH host" || fail "land.sh stops at a server's name it cannot use (rc $rc)"
mkdir -p "$HOME/.local/share/magnum/improve"
echo >"$HOME/.local/share/magnum/improve/server-host"
run "$scripts/land.sh" b9d
rm "$HOME/.local/share/magnum/improve/server-host"
[[ $rc == 1 && $(git rev-parse HEAD) == "$was" ]] && has "no server is named" || fail "land.sh stops at a file that names no server (rc $rc)"
printf 'git -C "$1" commit -q --allow-empty -m another-session\ngit log -1 --format=gated:%%s\nexit "$2"\n' >"$tmp/meanwhile"
GATE_DOES="sh $tmp/meanwhile $repo 1" run "$scripts/land.sh" b9d
[[ $rc == 1 ]] && has "gated:during the gate" || fail "the gate reads the landed commit, not one that came meanwhile (rc $rc)"
GATE_DOES="sh $tmp/meanwhile $repo 0" run "$scripts/land.sh" --continue b9d
[[ $rc == 1 && $(git ls-remote "$tmp/origin.git" refs/heads/master | cut -f1) == "$pushed" ]] && has "master moved while the gate" ||
    fail "land.sh pushes nothing when master moved during the gate (rc $rc)"
[[ $(git worktree list | wc -l | tr -d ' ') == 1 ]] || fail "land.sh leaves a worktree"
was=$(git rev-parse HEAD)
commit_on b9t "no temporary folder" "b9t.txt=x"
TMPDIR=$tmp/no-such-folder run "$scripts/land.sh" b9t
[[ $rc != 0 && $(git rev-parse HEAD) == "$was" && -f $repo/Makefile ]] || fail "land.sh without a temporary folder stops, and removes nothing (rc $rc)"
ok "land.sh pushes only the commit its gate passed, and takes no server's name it cannot use"

# 5. A migration the registry lacks is dry-run on a copy. The registry is server-evidence.sh's snapshot, and with none a
#    target that adds a migration is refused before it touches master; on the daemon's own machine it is the live one.
if command -v sqlite3 >/dev/null; then
    sqlite3 "$tmp/registry.db" "create table t1 (x); pragma user_version = 1;"
    git checkout -q -b b5
    commit_on "" "migration two" "internal/store/migrations/0002_two.sql=create table t2 (y);" \
        "internal/store/migrations/0001_one.sql=create table t1 (x);"
    git checkout -q master
    before=$(git rev-parse HEAD)
    MAGNUM_DB= run "$scripts/land.sh" b5
    [[ $rc == 1 && $(git rev-parse HEAD) == "$before" ]] && has "0002_two.sql" && has "no copy of the live registry" && has "server-evidence.sh" ||
        fail "a target with a migration is refused without a snapshot (rc $rc)"
    mirror=$HOME/.local/share/magnum/improve/server
    mkdir -p "$mirror"
    cp "$tmp/registry.db" "$mirror/magnum.db"
    MAGNUM_DB= run "$scripts/land.sh" b5
    [[ $rc == 0 ]] && has "0002_two.sql applies cleanly" && has "lacks migration(s) internal/store/migrations/0002_two.sql: say so" && has "then the server installs it" &&
        [[ ! -e bin/magnum ]] || fail "a new migration is dry-run on the server's snapshot (rc $rc)"
    ! has "0001_one.sql" || fail "a migration the registry has is not dry-run"
    commit_on b5f "a factory migration" "internal/factory/registry/migrations/0002_f.sql=create table f2 (y);"
    before=$(git rev-parse HEAD)
    MAGNUM_DB= run "$scripts/land.sh" b5f
    [[ $rc == 1 && $(git rev-parse HEAD) == "$before" ]] && has "0002_f.sql" && has "improve/server/factory.db" ||
        fail "a factory migration is refused without a snapshot of the factory's registry (rc $rc)"
    sqlite3 "$mirror/factory.db" "create table f1 (x); pragma user_version = 1;"
    MAGNUM_DB= run "$scripts/land.sh" --no-push b5f
    [[ $rc == 0 ]] && has "0002_f.sql applies cleanly" && has "0002_two.sql applies cleanly" || fail "a factory migration is dry-run on its registry (rc $rc)"
    cp "$tmp/registry.db" "$mirror/agents.db"
    sqlite3 "$mirror/agents.db" "create table t2 (y);"
    commit_on b5h "a note on top" "note5h.txt=n"
    MAGNUM_DB= run "$scripts/land.sh" --no-push b5h
    [[ $rc == 1 ]] && has "0002_two.sql fails on a copy of agents.db" || fail "a migration is tried on the factory's agents store too (rc $rc)"
    rm "$mirror/agents.db"
    commit_on b5i "the migration again" "internal/factory/registry/migrations/0002_f.sql=create table f1 (y);"
    MAGNUM_DB= run "$scripts/land.sh" --no-push b5i
    [[ $rc == 1 ]] && has "0002_f.sql fails on a copy of factory.db" || fail "the target's text of a migration master has is the one tried (rc $rc)"
    # Each side changes another line of one migration: only the text the pick makes of both creates one table twice.
    m=internal/factory/registry/migrations/0002_f.sql
    printf '%s\n' "create table f2 (y);" -- -- -- -- "create table f3 (y);" >"$m" && git commit -qam "a longer migration"
    git checkout -q -b b5j
    printf '%s\n' "create table f4 (y);" -- -- -- -- "create table f3 (y);" >"$m" && git commit -qam "its first table"
    git checkout -q master
    printf '%s\n' "create table f2 (y);" -- -- -- -- "create table f4 (y);" >"$m" && git commit -qam "its last table"
    MAGNUM_DB= run "$scripts/land.sh" --no-push b5j
    [[ $rc == 1 ]] && has "0002_f.sql applies cleanly" && has "cherry-picked 1 commit" && has "0002_f.sql fails on a copy of factory.db" ||
        fail "a migration that both sides changed is tried again as the pick leaves it (rc $rc)"
    # A conflict you resolved leaves nothing to pick: --continue tries what you wrote all the same.
    git checkout -q -b b5k
    printf '%s\n' "create table f5 (y);" >"$m" && git commit -qam "its one table"
    git checkout -q master
    printf '%s\n' "create table f6 (y);" >"$m" && git commit -qam "another one table"
    MAGNUM_DB= run "$scripts/land.sh" --no-push b5k
    [[ $rc == 2 ]] && has "0002_f.sql applies cleanly" || fail "a conflict in a migration stops (rc $rc)"
    printf '%s\n' "create table f1 (y);" >"$m" && git add "$m" && git -c core.editor=true cherry-pick --continue >/dev/null
    MAGNUM_DB= run "$scripts/land.sh" --continue --no-push b5k
    [[ $rc == 1 ]] && has "master has every commit" && has "0002_f.sql fails on a copy of factory.db" ||
        fail "the migration a conflict left is tried before the landing goes on (rc $rc)"
    printf '%s\n' "create table f2 (y);" >"$m" && git commit -qam "the migration as it was"
    rm "$mirror/factory.db"
    commit_on b5g "a note on top" "note5g.txt=n"
    MAGNUM_DB= run "$scripts/land.sh" b5g
    [[ $rc == 1 ]] && has "0002_f.sql" || fail "a migration master holds unpushed is refused with the next landing too (rc $rc)"
    git push -q origin master
    rm -r "$mirror"
    ok "a migration above a registry's user_version is dry-run on the server's snapshot, the factory's too; without one it is refused"
    commit_on b5n "a note" "note.txt=n"
    mkdir -p "$tmp/daemon-home/.local/share/magnum"
    cp "$tmp/registry.db" "$tmp/daemon-home/.local/share/magnum/magnum.db"
    MAGNUM_DB= at_daemon run "$scripts/land.sh" b5n
    [[ $rc == 0 ]] && has "0002_two.sql applies cleanly" && has "next: scripts/restart.sh --migration, which builds" ||
        fail "on the daemon's machine land.sh reads its registry and names restart.sh (rc $rc)"
    rm -r "$tmp/daemon-home/.local"
    ok "on the daemon's own machine land.sh reads the live registry and names restart.sh"
fi

# 5b. Landing happens on the Mac: off macOS (a fake uname that says Linux) land.sh refuses before it touches master,
#     so nothing lands, nothing is pushed and nothing is built.
commit_on b8 "branch eight" "b8.txt=b"
before=$(git rev-parse HEAD)
pushed=$(git rev-parse origin/master)
PATH=$tmp/uname-Linux:$PATH run "$scripts/land.sh" b8
[[ $rc == 1 ]] && has "landing happens on the Mac" && has "never lands on master nor pushes it" ||
    fail "land.sh off macOS refuses with exit 1 and says landing happens on the Mac (rc $rc)"
[[ $(git rev-parse HEAD) == "$before" && $(git ls-remote "$tmp/origin.git" refs/heads/master | cut -f1) == "$pushed" &&
    ! -e bin/magnum && ! -f b8.txt ]] || fail "land.sh off macOS left master, origin and bin/magnum as they were"
ok "off macOS land.sh lands nothing on master, pushes nothing and builds nothing"

# 6. restart.sh: without an installed daemon it builds and restarts nothing; its arguments and the drain.
: >"$FAKE_MAGNUM_ARGS"
for os in Darwin Linux; do # on Linux the review daemon's systemd unit is not there
    printf '#!/bin/sh\nexit 1\n' >"$tmp/uname-$os/systemctl"
    chmod +x "$tmp/uname-$os/systemctl"
    PATH=$tmp/uname-$os:$PATH run "$scripts/restart.sh"
    [[ $rc == 1 && ! -s $FAKE_MAGNUM_ARGS && ! -e bin/magnum ]] && has "no review daemon is installed on this machine" && has "after its CI is green" ||
        fail "restart.sh refuses on a machine without the daemon ($os, rc $rc)"
done
ok "restart.sh refuses on a machine without an installed daemon and builds nothing"
at_daemon run "$scripts/restart.sh" --max-wait soon
[[ $rc == 2 ]] && has "minutes or hours" || fail "restart.sh refuses --max-wait soon"
at_daemon run "$scripts/restart.sh" --now
[[ $rc == 2 ]] || fail "restart.sh refuses an unknown argument"
: >"$FAKE_MAGNUM_ARGS"
at_daemon run "$scripts/restart.sh"
[[ $rc == 0 && $(tr '\n' ' ' <"$FAKE_MAGNUM_ARGS") == "daemon-restart --drain --timeout 30m " ]] ||
    fail "restart.sh runs daemon-restart --drain --timeout 30m"
has "draining (pid 1)" && has "restarted the daemon" && ! has "draining: 1 round(s)" ||
    fail "restart.sh passes the drain's lines but its 15-second progress"
: >"$FAKE_MAGNUM_ARGS"
at_daemon run "$scripts/restart.sh" --max-wait 2h
[[ $rc == 0 && $(tr '\n' ' ' <"$FAKE_MAGNUM_ARGS") == "daemon-restart --drain --timeout 2h " ]] || fail "--max-wait 2h is the drain's timeout"
ok "restart.sh drains with --max-wait as the bound (default 30m) and refuses bad arguments"

# daemon-restart's exit 3: the daemon restarted on the build, but the new one has not ticked in 90 s. restart.sh says
# so and exits 3; with --migration it still lifts its pause (the restart is done), and only another failure is the
# older schema's.
FAKE_RESTART_EXIT=3 at_daemon run "$scripts/restart.sh"
[[ $rc == 3 ]] && has "has not ticked in 90s" && has "restart: restarted on the build, but the new daemon has not ticked" ||
    fail "restart.sh passes daemon-restart's exit 3 on and says the restart is done"
if command -v sqlite3 >/dev/null; then
    sqlite3 "$tmp/rounds.db" "create table repos (id integer, owner text, name text);
        create table prs (repo_id integer, number integer, state text);"
    : >"$FAKE_MAGNUM_ARGS"
    MAGNUM_DB=$tmp/rounds.db RESTART_SETTLE=0 FAKE_RESTART_EXIT=3 at_daemon run "$scripts/restart.sh" --migration
    args=$(tr '\n' ' ' <"$FAKE_MAGNUM_ARGS")
    [[ $rc == 3 && $args == *"daemon-restart --drain --timeout "*"resume --review --keep-drain"* ]] &&
        has "has not ticked" && ! has "older schema" ||
        fail "restart.sh --migration resumes after daemon-restart's exit 3 and exits 3"
    : >"$FAKE_MAGNUM_ARGS"
    MAGNUM_DB=$tmp/rounds.db RESTART_SETTLE=0 FAKE_RESTART_EXIT=1 at_daemon run "$scripts/restart.sh" --migration
    args=$(tr '\n' ' ' <"$FAKE_MAGNUM_ARGS")
    [[ $rc == 1 && $args != *resume* ]] && has "older schema" ||
        fail "restart.sh --migration stops on another failed restart, its pause kept"
fi
ok "restart.sh exits 3 for a restart whose new daemon has not ticked, and --migration still resumes"

# 7. eval-at.sh, on the machine the daemon is installed on (33: from another one).
run_dir=$tmp/run
mkdir -p "$run_dir"
unset MAGNUM_IMPROVE_RUN
at_daemon run "$scripts/eval-at.sh" HEAD label case-a
[[ $rc == 2 ]] && has "no run directory" || fail "eval-at.sh needs a run directory"
export MAGNUM_IMPROVE_RUN=$run_dir
at_daemon run "$scripts/eval-at.sh" HEAD label
[[ $rc == 2 ]] && has "usage:" || fail "eval-at.sh needs a case"
at_daemon run "$scripts/eval-at.sh" --cases HEAD label case-a
[[ $rc == 2 ]] && has "unknown flag" || fail "eval-at.sh refuses an unknown flag"
at_daemon run "$scripts/eval-at.sh" nosuchref label case-a
[[ $rc == 2 ]] && has "is not a commit" || fail "eval-at.sh refuses a sha that is not a commit"
at_daemon run "$scripts/eval-at.sh" --run-dir "$tmp/missing" HEAD label case-a
[[ $rc == 2 ]] && has "does not exist" || fail "eval-at.sh refuses a missing run directory"
ok "eval-at.sh refuses missing or bad arguments"

: >"$FAKE_MAGNUM_ARGS"
sha=$(git rev-parse --short HEAD~1)
at_daemon run "$scripts/eval-at.sh" "$sha" "After: miss rules (c107627)" case-a case-b
[[ $rc == 0 ]] || fail "eval-at.sh exits 0 (got $rc)"
wt=$run_dir/tmp/eval-after-miss-rules-c107627
[[ $(cat "$FAKE_GO_PWD") == "$wt" ]] || fail "the build ran in $wt (it ran in $(cat "$FAKE_GO_PWD"))"
printf '%s\n' eval baseline --case case-a --case case-b eval run --case case-a --case case-b --label "After: miss rules (c107627)" >"$tmp/want"
cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" || fail "bin/magnum eval baseline, then eval run got --case case-a --case case-b --label <label>"
grep -qF "fake magnum: eval run" "$wt.log" || fail "the eval's output is in $wt.log"
[[ ! -e $wt && $(git worktree list --porcelain | grep -c '^worktree ') == 1 ]] || fail "the worktree is removed"
ok "eval-at.sh builds in a detached worktree at the sha, runs eval run with the cases and label, logs, removes it"
has 'run 20261008-120000  "label"' && has "codex: +1 points (case-b +1)" && ! has "fake magnum: eval run" ||
    fail "eval-at.sh prints the run's report, from its header on, with the points"
ok "eval-at.sh prints the report the run ends with, the Codex points included"

: >"$FAKE_MAGNUM_ARGS"
run_dir2=$tmp/run2
mkdir -p "$run_dir2"
FAKE_MAGNUM_EXIT=3 at_daemon run "$scripts/eval-at.sh" --run-dir "$run_dir2" HEAD before case-a
[[ $rc == 3 ]] || fail "a failing eval run exits with its code (got $rc)"
[[ -f $run_dir2/tmp/eval-before.log && ! -e $run_dir2/tmp/eval-before && ! -e $run_dir/tmp/eval-before.log ]] ||
    fail "--run-dir wins over MAGNUM_IMPROVE_RUN, and the worktree is removed after a failure"
[[ $(git worktree list --porcelain | grep -c '^worktree ') == 1 ]] || fail "no worktree is left"
ok "--run-dir wins over MAGNUM_IMPROVE_RUN; a failing eval exits with its code and leaves no worktree"

# A baseline that fails (an unknown case, as when zsh passed two guards as one argument on 2026-11-12) stops the
# proof with a non-zero exit and its error: no replay, no worktree left.
: >"$FAKE_MAGNUM_ARGS"
FAKE_BASELINE_EXIT=1 at_daemon run "$scripts/eval-at.sh" HEAD baseline-fails case-a
[[ $rc != 0 ]] && has "magnum eval baseline failed" && has "unknown case case-x" ||
    fail "a failing eval baseline exits non-zero and shows its error (got $rc)"
! grep -qx run "$FAKE_MAGNUM_ARGS" || fail "no eval run after a failed baseline"
[[ ! -e $run_dir/tmp/eval-baseline-fails && $(git worktree list --porcelain | grep -c '^worktree ') == 1 ]] ||
    fail "no worktree is left after a failed baseline"
ok "a failing eval baseline exits non-zero with its error, replays nothing and leaves no worktree"

# The guards as `magnum eval guards` prints them, one per line: saved to a file and passed as $(cat <file>), which
# zsh (the operator's shell) and bash both split into words, and as one argument (zsh's unquoted $guards), which
# eval-at.sh splits itself (a case name has no space).
printf 'case-b\ncase-c\n' >"$tmp/guards.txt"
printf '%s\n' eval baseline --case case-a --case case-b --case case-c eval run --case case-a --case case-b --case case-c \
    --label guards >"$tmp/want"
for sh in bash zsh; do
    command -v "$sh" >/dev/null || continue
    : >"$FAKE_MAGNUM_ARGS"
    at_daemon run "$sh" -c '"$1" HEAD guards case-a $(cat "$2")' "$sh" "$scripts/eval-at.sh" "$tmp/guards.txt"
    [[ $rc == 0 ]] && cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" || fail "$sh passes \$(cat <guards file>) as one case per line"
done
: >"$FAKE_MAGNUM_ARGS"
at_daemon run "$scripts/eval-at.sh" HEAD guards case-a "$(cat "$tmp/guards.txt")"
[[ $rc == 0 ]] && cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" || fail "a case argument with a name per line counts as each"
ok "the guards reach eval-at.sh one case each, from \$(cat <file>) in zsh and bash and as one argument"

mkdir -p "$run_dir/tmp/eval-busy"
at_daemon run "$scripts/eval-at.sh" HEAD busy case-a
[[ $rc == 2 ]] && has "exists" || fail "eval-at.sh refuses a worktree path that exists"
ok "eval-at.sh refuses a label whose worktree exists"
rmdir "$run_dir/tmp/eval-busy"

# 8. eval-at.sh reuses a stored replay with the same inputs (`eval baseline`),
#    one whose commit has the same Go files as the sha first, says when the
#    code differs, and replays the rest; --fresh replays everything.
commit_on "" "go code" "x.go=package x"
go_a=$(git rev-parse --short HEAD)
commit_on "" "docs only" "docs/notes.md=text"
go_b=$(git rev-parse --short HEAD)
commit_on "" "go change" "x.go=package x // changed"
go_c=$(git rev-parse --short HEAD)
printf 'inputs\tabc123def456\nreuse\tcase-a\t20261007-100000\t%s\t1/2\nrun\tcase-b\n' "$go_a" >"$tmp/baseline"
export FAKE_BASELINE=$tmp/baseline
: >"$FAKE_MAGNUM_ARGS"
at_daemon run "$scripts/eval-at.sh" "$go_b" reuse-docs case-a case-b
[[ $rc == 0 ]] && has "case-a: reused run 20261007-100000 (magnum $go_a, found 1/2): same skill, prompts, roles and Go code" ||
    fail "case-a is reused at a commit with the same Go files"
printf '%s\n' eval baseline --case case-a --case case-b eval run --case case-b --label reuse-docs >"$tmp/want"
cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" || fail "only case-b is replayed"
ok "a stored replay with the same inputs is reused; a case with none is replayed"

: >"$FAKE_MAGNUM_ARGS"
at_daemon run "$scripts/eval-at.sh" "$go_c" reuse-code case-a
printf '%s\n' eval baseline --case case-a >"$tmp/want"
[[ $rc == 0 ]] && has "case-a: reused run 20261007-100000 (magnum $go_a, found 1/2): same skill, prompts and roles, but other Go code than $go_c (--fresh replays)" &&
    has "every case reused" && cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" || fail "a replay at other Go code is reused with a note"
ok "a stored replay whose commit has other Go files is reused and says so; nothing runs when every case is reused"

printf 'inputs\tabc123def456\nreuse\tcase-a\t20261008-090000\t%s\t2/2\nreuse\tcase-a\t20261007-100000\t%s\t1/2\nreuse\tcase-b\t20261007-100000\t-\t1/1\nrun\tcase-c\n' \
    "$go_c" "$go_a" >"$tmp/baseline"
at_daemon run "$scripts/eval-at.sh" "$go_b" reuse-same case-a case-b
[[ $rc == 0 ]] && has "case-a: reused run 20261007-100000 (magnum $go_a" && has "case-b: reused run 20261007-100000 (magnum -, found 1/1): same skill, prompts and roles, but other Go code" ||
    fail "the newest replay at the same Go code wins over a newer one; an unknown commit is reused with the note"
ok "a replay at the same Go code wins over a newer one at other code; an unknown commit gets the note"

: >"$FAKE_MAGNUM_ARGS"
at_daemon run "$scripts/eval-at.sh" --fresh "$go_b" fresh case-a
printf '%s\n' eval run --case case-a --label fresh >"$tmp/want"
[[ $rc == 0 ]] && cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" || fail "--fresh replays without asking for a baseline"
ok "--fresh replays every case"
unset FAKE_BASELINE

# 9. evidence.sh counts the rejected bullets of a claude-review report apart from the findings the judge
#    rejected, and leaves a nudge out of the posted reviews when the run it nudged is listed: a registry with
#    only the columns it reads, and one report.
ev=$tmp/ev
mkdir -p "$ev/reviews/example/app/1/abc123def456"
cat >"$ev/reviews/example/app/1/abc123def456/claude-review.md" <<'MD'
# Review of example/app#1

## 1. The cache key ignores the locale

- **Severity:** P2
- **Location:** `app/cache.rb:10`

A locale switch serves the page cached for the other language.

## Rejected

- The retry loop sleeps too long: no impact, the sleep is capped at one second.
- The token appears in the log: rejected, the log line holds only the id.
MD
# PR 2: a review whose two findings are test gaps (j1, with a nudge twin j1n that carries its review id and no
# findings, as a nudged round's runs do), a fix run that pushed nothing (fx0; its Needs you entry,
# written without its dash, starts with a comment id, which only the Pushed section would read as a commit) and one
# that pushed two commits (fx1), and the next round (j2), whose threads file holds the replies to fx1's commits (one
# naming "also at", one cut without the marker) and an older fix's reply.
mkdir -p "$ev/reviews/example/app/2/aaa111aaa111" "$ev/reviews/example/app/2/bbb222bbb222" "$ev/reviews/example/app/2/000000000000"
printf '%s\n' '<!-- magnum:run=fx0 -->' '## Pushed' 'nothing' '## Replied' '0 threads' '## Needs you' \
    '4100000102 P2 app/region.rb:8: not fixed. The region list is a product call.' \
    '## Other reviewers' 'none' >"$ev/reviews/example/app/2/000000000000/claude-fix.md"
printf '%s\n' '<!-- magnum:run=fx1 -->' '## Pushed' '1a2b3c4 Cover the locale guard (review comment 101)' \
    '5e6f7a8 Cover the region guard (review comment 102)' '## Replied' '2 threads (2 fixed)' '## Needs you' 'none' \
    '## Other reviewers' 'none' >"$ev/reviews/example/app/2/aaa111aaa111/claude-fix.md"
cat >"$ev/reviews/example/app/2/bbb222bbb222/review-threads.json" <<'JSON'
[
  {"id": "T1", "comment_id": 101, "url": "https://github.com/example/app/pull/2#discussion_r101", "finding": "**[P2] Regression test missing for the locale guard**",
   "location": "app/locale.rb:5", "review_id": 91, "created_at": "2026-10-11T10:00:00Z", "resolved": true, "outdated": false,
   "replies": [{"id": 201, "author": "alice", "class": "fixed", "created_at": "2026-10-11T12:00:00Z",
     "body": "Fixed in 1a2b3c4: the locale guard has an example, also at app/locale.rb:20, `rspec spec/locale_spec.rb` passed\n\n<!-- magnum:fix -->"}]},
  {"id": "T2", "comment_id": 102, "url": "https://github.com/example/app/pull/2#discussion_r102", "finding": "**[P2] Region guard lacks regression coverage**",
   "location": "app/region.rb:8", "review_id": 91, "created_at": "2026-10-11T10:00:00Z", "resolved": true, "outdated": false,
   "replies": [{"id": 202, "author": "alice", "class": "fixed", "truncated": true,
     "body": "Fixed in 5e6f7a8: the region guard has an example, `rspec spec/region_spec.rb` passed"}]},
  {"id": "T3", "comment_id": 99, "url": "https://github.com/example/app/pull/2#discussion_r99", "finding": "**[P2] Old finding**",
   "location": "app/old.rb:1", "review_id": 90, "created_at": "2026-10-09T10:00:00Z", "resolved": true, "outdated": false,
   "replies": [{"id": 203, "author": "alice", "class": "fixed",
     "body": "Fixed in 9d8c7b6: an older fix, also at app/old.rb:4\n\n<!-- magnum:fix -->"}]},
  {"id": "T4", "comment_id": 104, "url": "https://github.com/example/app/pull/2#discussion_r104", "finding": "**[P3] Count drifts**",
   "location": "app/count.rb:2", "review_id": 92, "created_at": "2026-10-11T11:00:00Z", "resolved": false, "outdated": false,
   "replies": [{"id": 205, "author": "alice", "class": "won't fix", "created_at": "2026-10-11T13:30:00Z",
     "body": "Keeping the current count."}]}
]
JSON
sqlite3 "$ev/magnum.db" <<SQL
create table repos (id integer primary key, owner text, name text);
create table prs (id integer primary key, repo_id integer, number integer, gh_state text, state text, attempts integer, last_error text);
create table runs (id text primary key, pr_id integer, round integer, role text, kind text, state text, outcome text,
  report_path text, review_id integer, review_event text, review_url text, result_json text, prompt_text text default '',
  created_at text, submitted_at text, ended_at text);
create table findings (id integer primary key, run_id text, pr_id integer, round integer, finding_id text, severity text,
  path text, line integer, sources_json text, verdict text, reason_code text, created_at text, title text);
create table misses (class text, scope text, severity text, raised text, state text, created_at text, source_url text,
  title text, lesson text, origin text, stage text, posted_caught integer not null default 0, reason_code text);
create table declines (id integer primary key, source_url text, finding_row_id integer, outcome text);
create table events (id integer primary key, level text, kind text, at text, subject text, data_json text);
create table requests (kind text, state text, created_at text);
create table kv (key text primary key, value text);
insert into repos values (1, 'example', 'app');
insert into prs values (1, 1, 1, 'OPEN', 'reviewed', 0, null), (2, 1, 2, 'OPEN', 'reviewed', 0, null),
  (3, 1, 3, 'OPEN', 'reviewed', 0, null);
insert into runs (id, pr_id, round, role, kind, state, outcome, report_path, review_id, review_event, created_at) values
  ('r1', 1, 1, 'codex-judge', 'initial', 'verified', 'posted', '$ev/reviews/example/app/1/abc123def456/codex-judge.json', 77, 'COMMENT', '2026-10-10T10:00:00Z'),
  ('r2', 1, 1, 'codex-judge', 'nudge', 'verified', 'posted', '$ev/reviews/example/app/1/abc123def456/codex-judge.json', 77, 'COMMENT', '2026-10-10T10:05:00Z'),
  ('r3', 1, 2, 'codex-judge', 'nudge', 'verified', 'posted', '$ev/reviews/example/app/1/abc123def456/codex-judge.json', 88, 'COMMENT', '2026-10-10T11:00:00Z'),
  ('fx0', 2, 1, 'claude-fix', 'fix', 'verified', 'needs_you', '$ev/reviews/example/app/2/000000000000/claude-fix.md', null, null, '2026-10-11T09:00:00Z'),
  ('j1', 2, 1, 'codex-judge', 'initial', 'verified', 'posted', '$ev/reviews/example/app/2/aaa111aaa111/codex-judge.json', 91, 'COMMENT', '2026-10-11T10:00:00Z'),
  ('j1n', 2, 1, 'codex-judge', 'nudge', 'verified', 'posted', '$ev/reviews/example/app/2/aaa111aaa111/codex-judge.json', 91, 'COMMENT', '2026-10-11T10:05:00Z'),
  ('fx1', 2, 1, 'claude-fix', 'fix', 'verified', 'pushed', '$ev/reviews/example/app/2/aaa111aaa111/claude-fix.md', null, null, '2026-10-11T10:30:00Z'),
  ('j2', 2, 2, 'codex-judge', 'rereview', 'verified', 'posted', '$ev/reviews/example/app/2/bbb222bbb222/codex-judge.json', 92, 'COMMENT', '2026-10-11T11:00:00Z');
update runs set prompt_text = 'skill_file: /state/skill/abc123def456/SKILL.md' where id = 'j1';
-- PR 3's recovery rounds, each after its round's engine.round_start: one before any (rc0), a cold judge (rc1, its
-- round.judge_fresh_cold after the round_start before), a full pass (rc2), a lost judge (rc3: the cold event is two
-- round_starts back; rc3b: a reviewer's rotation counts for nothing), a rotated judge (rc4) and an audit pass (rc5). None
-- is posted, so the tables of posted rounds stay as they are.
insert into runs (id, pr_id, round, role, kind, state, outcome, created_at) values
  ('rc0', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T08:00:00Z'),
  ('rc1', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T10:01:00Z'),
  ('rc2', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T11:01:00Z'),
  ('rc3', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T12:01:00Z'),
  ('rc3b', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T12:16:00Z'),
  ('rc4', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T12:31:00Z'),
  ('rc5', 3, 0, 'codex-judge', 'recovery', 'ended', 'head_moved', '2026-10-12T13:01:00Z');
insert into events (level, kind, at, subject, data_json) values
  ('info', 'engine.round_start', '2026-10-12T09:00:00Z', 'pr:example/app#3', '{"kind":"initial"}'),
  ('info', 'round.judge_fresh_cold', '2026-10-12T09:59:00Z', 'pr:example/app#3', '{"kind":"rereview"}'),
  ('info', 'engine.round_start', '2026-10-12T10:00:00Z', 'pr:example/app#3', '{"kind":"recovery"}'),
  ('info', 'round.judge_fresh_cold', '2026-10-12T10:59:00Z', 'pr:example/app#2', '{"kind":"rereview"}'),
  ('info', 'engine.round_start', '2026-10-12T11:00:00Z', 'pr:example/app#3', '{"kind":"recovery","full_pass":true}'),
  ('info', 'engine.round_start', '2026-10-12T12:00:00Z', 'pr:example/app#3', '{"kind":"recovery"}'),
  ('info', 'agent.session_rotated', '2026-10-12T12:10:00Z', 'pr:example/app#3', '{"role":"codex-review"}'),
  ('info', 'engine.round_start', '2026-10-12T12:15:00Z', 'pr:example/app#3', '{"kind":"recovery"}'),
  ('info', 'agent.session_rotated', '2026-10-12T12:29:00Z', 'pr:example/app#3', '{"role":"codex-judge"}'),
  ('info', 'engine.round_start', '2026-10-12T12:30:00Z', 'pr:example/app#3', '{"kind":"recovery"}'),
  ('info', 'engine.round_start', '2026-10-12T13:00:00Z', 'pr:example/app#3', '{"kind":"recovery","audit_pass":true}'),
  ('warn', 'poll.error', '2026-10-12T09:00:00Z', null, null), ('warn', 'poll.error', '2026-10-12T09:01:00Z', null, null),
  ('error', 'poll.error', '2026-10-12T09:02:00Z', null, null), ('warn', 'agent.lost', '2026-10-12T09:03:00Z', null, null),
  ('warn', 'agent.lost', '2026-10-13T09:00:00Z', null, null);
insert into findings (id, run_id, pr_id, round, finding_id, severity, path, line, sources_json, verdict, created_at, title) values
  (11, 'j1', 2, 1, 'F1', 'P2', 'app/locale.rb', 5, '["codex-review"]', 'posted', '2026-10-11T10:00:00Z', 'Regression test missing for the locale guard'),
  (12, 'j1', 2, 1, 'F2', 'P2', 'app/region.rb', 8, '["codex-review"]', 'posted', '2026-10-11T10:00:00Z', 'Region guard lacks regression coverage'),
  (13, 'j2', 2, 2, 'F1', 'P2', 'app/locale.rb', 9, '["codex-review"]', 'posted', '2026-10-11T11:00:00Z', 'Locale fallback skips the guard (missed earlier)'),
  (14, 'j2', 2, 2, 'F2', 'P1', 'app/cache.rb', 3, '["codex-review"]', 'posted', '2026-10-11T11:00:00Z', 'Cache key drops the region (in the fix for Region guard lacks regression coverage)'),
  (15, 'j2', 2, 2, 'F3', 'P3', 'app/locale.rb', 12, '["codex-review"]', 'posted', '2026-10-11T11:00:00Z', 'Fallback specs stay green without the guard');
insert into declines (id, source_url, finding_row_id, outcome) values
  (1, 'https://github.com/example/app/pull/2#discussion_r201', 11, 'fixed'),
  (2, 'https://github.com/example/app/pull/2#discussion_r202', 12, 'fixed'),
  (3, 'https://github.com/example/app/pull/2#discussion_r204', 12, 'declined');
insert into findings (run_id, pr_id, round, finding_id, severity, path, line, sources_json, verdict, reason_code, created_at, title) values
  ('r1', 1, 1, 'F1', 'P2', 'app/cache.rb', 10, '["claude-review"]', 'posted', null, '2026-10-10T10:00:00Z', 'Cache key ignores the locale'),
  ('r1', 1, 1, 'F2', 'P3', 'app/retry.rb', 4, '["claude-review"]', 'rejected', 'speculative', '2026-10-10T10:00:00Z', 'Retry loop sleeps too long'),
  ('r1', 1, 1, 'F3', 'P1', 'app/log.rb', 9, '["claude-review"]', 'rejected', 'not_reproducible', '2026-10-10T10:00:00Z', 'Token appears in the log'),
  ('r1', 1, 1, 'F4', 'P2', 'app/cache.rb', 10, '["claude-review"]', 'rejected', 'duplicate', '2026-10-10T10:00:00Z', 'Cache key ignores the locale setting'),
  ('r1', 1, 1, 'F5', 'P3', 'app/other.rb', 3, '["codex-review"]', 'rejected', 'speculative', '2026-10-10T10:00:00Z', 'Retry loop sleeps too long');
insert into misses (class, scope, severity, raised, state, created_at, source_url, title, lesson, origin, stage, posted_caught) values
  ('miss', 'general', 'P2', 'none', 'new', '2026-10-12T09:00:00Z', 'https://github.com/example/app/pull/1#discussion_r301',
   'Scope dropped', 'When X, check Y.', 'factory', 'review', 1),
  ('miss', 'general', 'P2', 'none', 'new', '2026-10-12T09:00:00Z', 'https://github.com/example/app/pull/1#discussion_r302',
   'Plain miss', 'When A, check B.', null, null, 0);
insert into misses (class, scope, severity, raised, reason_code, state, created_at, source_url) values
  ('not_issue', null, 'P3', 'rejected', 'duplicate', 'dropped', '2026-10-12T09:00:00Z', 'https://github.com/example/app/pull/1#discussion_r303'),
  ('not_issue', null, 'P3', 'rejected', 'speculative', 'dropped', '2026-10-12T09:00:00Z', 'https://github.com/example/app/pull/1#discussion_r304'),
  ('not_issue', null, 'P3', 'rejected', null, 'dropped', '2026-10-12T09:00:00Z', 'https://github.com/example/app/pull/1#discussion_r305'),
  ('not_issue', null, 'P1', 'rejected', 'covered', 'dropped', '2026-10-12T09:00:00Z', 'https://github.com/example/app/pull/1#discussion_r306');
-- The fix runs split at a PR's handover to the factory: PR 4 the factory fixes since its flip at 2026-10-12T00:00Z
-- (its owner row), so magnum's fix run before it counts (mfx4a, which pushed nothing) and the one after it does not
-- (mfx4b, which pushed); PR 5 has no owner row (the way back returned it), so magnum's run counts (mfx5).
insert into prs values (4, 1, 4, 'OPEN', 'reviewed', 0, null), (5, 1, 5, 'OPEN', 'reviewed', 0, null);
insert into runs (id, pr_id, round, role, kind, state, outcome, report_path, created_at) values
  ('mfx4a', 4, 1, 'claude-fix', 'fix', 'verified', 'needs_you', '$ev/reviews/example/app/2/000000000000/claude-fix.md', '2026-10-11T20:00:00Z'),
  ('mfx4b', 4, 2, 'claude-fix', 'fix', 'verified', 'pushed', '$ev/reviews/example/app/2/aaa111aaa111/claude-fix.md', '2026-10-12T01:00:00Z'),
  ('mfx5', 5, 1, 'claude-fix', 'fix', 'verified', 'needs_you', '$ev/reviews/example/app/2/000000000000/claude-fix.md', '2026-10-12T03:00:00Z');
insert into kv values ('pr.4.fix_owner', '{"owner":"factory","at":"2026-10-12T00:00:00Z","by":"magnum fix --handover"}');
-- PR 6 is on its way back to magnum: its owner row is returning (at its return, 2026-10-13T00:00Z), and its records
-- split at the flip it returns from (flipped, 2026-10-12T00:00Z), as for a PR the factory fixes: magnum's mfx6a
-- before the flip counts, its mfx6b after it (which pushed) does not.
insert into prs values (6, 1, 6, 'OPEN', 'reviewed', 0, null);
insert into runs (id, pr_id, round, role, kind, state, outcome, report_path, created_at) values
  ('mfx6a', 6, 1, 'claude-fix', 'fix', 'verified', 'needs_you', '$ev/reviews/example/app/2/000000000000/claude-fix.md', '2026-10-11T20:30:00Z'),
  ('mfx6b', 6, 2, 'claude-fix', 'fix', 'verified', 'pushed', '$ev/reviews/example/app/2/aaa111aaa111/claude-fix.md', '2026-10-12T06:00:00Z');
insert into kv values ('pr.6.fix_owner',
  '{"owner":"returning","at":"2026-10-13T00:00:00Z","flipped":"2026-10-12T00:00:00Z","by":"magnum fix --handover back"}');
SQL
# The factory's agents store, with only the columns evidence.sh reads: its fixers' runs on the rows of its PRs' fix work
# (factory-fix/fix, each naming its PR by its page). PR 4's run after the flip counts (ffx4, which pushed one commit and
# has no posted round after it); the one before the flip does not (ffx4old), nor the one on PR 5, which magnum fixes (ffx5).
# ffx4p is the run of ffx4's turn that its fixer's pause ended (abandoned with "paused: …"), marked continued by the
# continue that went on in ffx4: one cycle, ffx4's, though the paused run's report names the same push. ffx4h is the
# held turn of the same cycle, before its local round (DECISIONS "A fix cycle's local rounds"): it ended, and the push
# turn went on from it marked continued, so a cycle whose fixer took two turns around a local round is one fix run too.
# ffx6 is the factory's run on PR 6, which returns to magnum, after the flip it returns from: it counts. ffx4o is a run
# a crash orphaned between its making and the lane's record, whose prompt never went out (no submitted_at): no fix run.
# ffx4u is the held turn of PR 4's next cycle, whose cycle stopped before its push (an unsafe stop at its local
# review's cap): no later turn went on from it, so it is unmarked, and its report lists its commits under ## Pushed as
# the held prompt asks, though nothing went out. Its prompt held the push ("push nothing, post no reply"): a fix run
# that pushed nothing, with no row (FU1, T5a's review P3-2).
mkdir -p "$ev/factory-fix/ffx4" "$ev/factory-fix/ffx4u"
printf '%s\n' '<!-- magnum:run=ffx4 -->' '## Pushed' 'abc1234 Fix the cache key (review comment 401)' '## Replied' '1 thread (1 fixed)' \
    '## Needs you' 'none' >"$ev/factory-fix/ffx4/fix-report.md"
printf '%s\n' '<!-- magnum:run=ffx4u -->' '## Pushed' 'def5678 Fix the totals (review comment 402)' '## Replied' \
    "0 threads (0 fixed, 0 already fixed, 0 not a bug, 0 won't fix)" '## Needs you' 'none' >"$ev/factory-fix/ffx4u/fix-report.md"
sqlite3 "$ev/agents.db" <<SQL
create table repos (id integer primary key, owner text, name text);
create table prs (id integer primary key, repo_id integer, number integer, url text);
create table runs (id text primary key, pr_id integer, round integer, kind text, outcome text, report_path text, created_at text,
  submitted_at text, prompt_text text not null default '');
insert into repos values (1, 'factory-fix', 'fix');
insert into prs values (1, 1, 11, 'https://github.com/example/app/pull/4'), (2, 1, 12, 'https://github.com/example/app/pull/5'),
  (3, 1, 13, 'https://github.com/example/app/pull/6');
insert into runs (id, pr_id, round, kind, outcome, report_path, created_at, submitted_at, prompt_text) values ('ffx4u', 1, 2, 'fix', null,
  '$ev/factory-fix/ffx4u/fix-report.md', '2026-10-12T03:00:00Z', '2026-10-12T03:00:01Z',
  'Fix the findings of the review. This cycle''s push waits for the factory''s local review of your commits: commit every fix and run its specs as the skill says, but push nothing, post no reply and leave the description as it is.');
insert into runs (id, pr_id, round, kind, outcome, report_path, created_at, submitted_at) values
  ('ffx4', 1, 1, 'fix', null, '$ev/factory-fix/ffx4/fix-report.md', '2026-10-12T02:00:00Z', '2026-10-12T02:00:01Z'),
  ('ffx4p', 1, 1, 'fix', 'continued', '$ev/factory-fix/ffx4/fix-report.md', '2026-10-12T01:30:00Z', '2026-10-12T01:30:01Z'),
  ('ffx4h', 1, 1, 'fix', 'continued', '$ev/factory-fix/ffx4/fix-report.md', '2026-10-12T01:10:00Z', '2026-10-12T01:10:01Z'),
  ('ffx4o', 1, 1, 'fix', null, '$ev/factory-fix/ffx4/fix-report.md', '2026-10-12T01:00:00Z', null),
  ('ffx4old', 1, 1, 'fix', null, '$ev/factory-fix/ffx4/fix-report.md', '2026-10-11T23:00:00Z', '2026-10-11T23:00:01Z'),
  ('ffx5', 2, 1, 'fix', null, '$ev/factory-fix/ffx4/fix-report.md', '2026-10-12T04:00:00Z', '2026-10-12T04:00:01Z'),
  ('ffx6', 3, 1, 'fix', null, '$ev/factory-fix/ffx4/fix-report.md', '2026-10-12T05:00:00Z', '2026-10-12T05:00:01Z');
SQL
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$ev/none.db MAGNUM_FACTORY_AGENTS_DB=$ev/agents.db \
    run "$scripts/evidence.sh" 2026-10-01T00:00:00Z "$ev/out"
[[ $rc == 0 ]] || fail "evidence.sh runs against a registry with only the columns it reads (rc $rc)"
origin=$ev/out/claude-review-origin.txt
class_of() { awk -F'\t' -v t="$1" '$9 == t { print $2 }' "$origin"; }
[[ $(class_of "Retry loop sleeps too long") == self && $(class_of "Token appears in the log") == self ]] ||
    fail "a title that matches a bullet of the Rejected list is self"
[[ $(class_of "Cache key ignores the locale setting") == reported ]] || fail "a title that matches a finding of the report is reported"
[[ $(grep -c . "$origin") == 4 ]] || fail "only the rejected rows of claude-review alone are listed (not the posted one, not codex-review's)"
ev_md=$ev/out/evidence.md
# The tables are sqlite3's markdown mode, whose column padding differs between sqlite versions (the CI runner's
# sqlite3 pads numbers on the other side than a current one), so each row is compared with its spaces squeezed.
rows=$(tr -s ' ' <"$ev_md")
grep -Fxq '| rejected | speculative | P3 | 2 | 1 |' <<<"$rows" &&
    grep -Fxq '| rejected | not_reproducible | P1 | 1 | 1 |' <<<"$rows" &&
    grep -Fxq '| rejected | duplicate | P2 | 1 | 0 |' <<<"$rows" ||
    fail "the findings table counts the self rows apart in its self column: $(sed -n '/^## Findings/,/^## Posted findings/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
grep -Fxq '| P2 | 1 | 1 | 0 | 0 | 0 |' <<<"$rows" &&
    grep -Fxq '| P3 | 0 | 0 | 1 | 0 | 0 |' <<<"$rows" ||
    fail "the claude-review table splits posted, reported, self and unmatched: $(sed -n '/^## claude-review alone/,/^## Role minutes/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
sed -n '/^## Posted reviews/,/^## Findings/p' "$ev_md" >"$tmp/out"
[[ $(grep -c '^| 2026.* example/app#1 ' "$tmp/out") == 2 && $(grep -c '| nudge ' "$tmp/out") == 1 ]] ||
    fail "the nudge whose twin is listed has no row; the one whose review id is its own stays"
ok "evidence.sh counts a claude-review report's own Rejected bullets apart and leaves out a nudge whose twin is listed"

# A miss of the factory's local review says so, with its stage and whether magnum's posted round caught it.
grep -Fxq '| miss | general | P2 | none | new | comment | factory | review | 1 | 1 |' <<<"$rows" &&
    grep -Fxq '| miss | general | P2 | none | new | comment | - | - | 0 | 1 |' <<<"$rows" &&
    grep -Fq '| comment | factory | review | 1 | Scope dropped |' <<<"$rows" ||
    fail "the misses tables name the origin, the stage and the posted catch: $(sed -n '/^## Misses/,/^## Warn/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
ok "evidence.sh's misses say which the factory's local review missed, at which stage, and which magnum caught"
# A point the judge rejected as a duplicate, or as covered, had a thread already: covered, no wrong rejection.
grep -Fxq '| not_issue | - | P3 | covered | dropped | comment | - | - | 0 | 1 |' <<<"$rows" &&
    grep -Fxq '| not_issue | - | P1 | covered | dropped | comment | - | - | 0 | 1 |' <<<"$rows" &&
    grep -Fxq '| not_issue | - | P3 | rejected | dropped | comment | - | - | 0 | 2 |' <<<"$rows" ||
    fail "a miss rejected as a duplicate or as covered reads covered: $(sed -n '/^## Misses/,/^## Warn/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
ok "evidence.sh's misses say covered for a point rejected as a duplicate of a thread"

# PR 1's posted finding is no test gap; of PR 2's five, the two of its first review (one opening with "Regression",
# the case of many real titles, so the words match the lowered title) and the one whose specs stay green are, and
# the one whose "(in the fix for" part names a test gap is not. Of those three, one was fixed, one
# fixed and then declined (the latest answer counts) and one has no answer; j1 posted only test gaps.
grep -Fxq '| example/app | 2 | 6 | 1 | 3 | 2/3 | 1 | 1 |' <<<"$rows" ||
    fail "the test-gap row per repository: $(sed -n '/^## Recurring posted classes/,/^## Fixer trial/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
grep -Fxq '| example/app | fixed | 1 |' <<<"$rows" && grep -Fxq '| example/app | declined | 1 |' <<<"$rows" &&
    grep -Fxq '| example/app | no answer | 1 |' <<<"$rows" ||
    fail "the answers to the test gaps: $(sed -n '/^## Recurring posted classes/,/^## Fixer trial/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
ok "evidence.sh counts the test-gap class per repository, its first-review share, its answers and its rounds"
# fx0 pushed nothing; fx1's two commits have a reply each in j2's threads file (the one cut without the marker
# too), the older fix's reply is not fx1's, and of j2's three findings one is missed earlier on a path j1 named
# (j1n, the run before fx1, is j1's twin and names no path of its own) and one is in the fix for another, on a
# path j1 did not name. The runs split at PR 4's handover to the factory: magnum's mfx4a before it and the
# factory's ffx4 after it count (ffx4 pushed, with no posted round after it), magnum's mfx4b after it and the
# factory's ffx4old before it do not, and PR 5, which has no owner row, counts magnum's mfx5 and not the factory's ffx5.
# ffx4p, the run of ffx4's turn its pause ended, is marked continued: no fix run of its own and no row; nor is ffx4h,
# the held turn of ffx4's cycle before its local round. PR 6, on its way back to magnum, splits at the flip it returns
# from: magnum's mfx6a and the factory's ffx6 (pushed, with no posted round after it) count, magnum's mfx6b does not.
# ffx4o, whose prompt never went out, is no fix run and no row. ffx4u, the held turn of a cycle that stopped before
# its push, is a fix run that pushed nothing, with no row.
grep -Fxq 'Fixer trial: 8 fix runs, 3 pushed. Fixed-in replies to their commits: 2, 1 naming "also at". The next posted rounds (1): 3 findings, 1 "(missed earlier)" and 1 "(in the fix for", 1 of those on a path a finding of the answered round named. Without a posted round after them: 2.' "$ev_md" ||
    fail "the fixer trial line: $(grep '^Fixer trial' "$ev_md" || echo none)"
grep -Fxq '| example/app#2 | fx1 | 2026-10-11T10:30 | 2 | 2 | 1 | j2 (r2) | 3 | 1 | 1 | 1 |' "$ev_md" ||
    fail "the fixer trial's row of fx1: $(sed -n '/^## Fixer trial/,/^## Role minutes/p' "$ev_md" | tr '\n' ';')"
! grep -q '^| example/app#2 | fx0 ' "$ev_md" || fail "a fix run that pushed nothing has no row"
ok "evidence.sh's fixer trial counts the replies to a fix run's commits, \"also at\" and the next round's tagged findings"
grep -Fxq '| example/app#4 | ffx4 | 2026-10-12T02:00 | 1 | - | - | none yet | - | - | - | - |' "$ev_md" ||
    fail "the fixer trial's row of the factory's ffx4: $(sed -n '/^## Fixer trial/,/^## Role minutes/p' "$ev_md" | tr '\n' ';')"
! grep -Eq '^\| example/app#[45] \| (mfx4b|ffx4old|ffx5) ' "$ev_md" ||
    fail "a fix run on the other side of a PR's flip has a row: $(sed -n '/^## Fixer trial/,/^## Role minutes/p' "$ev_md" | tr '\n' ';')"
ok "evidence.sh's fixer trial splits a PR's fix runs at its handover to the factory, and counts magnum's whole without one"
grep -Fxq '| example/app#6 | ffx6 | 2026-10-12T05:00 | 1 | - | - | none yet | - | - | - | - |' "$ev_md" &&
    ! grep -q '^| example/app#6 | mfx6b ' "$ev_md" ||
    fail "a returning PR splits at the flip it returns from: $(sed -n '/^## Fixer trial/,/^## Role minutes/p' "$ev_md" | tr '\n' ';')"
ok "evidence.sh's fixer trial splits a PR on its way back to magnum at the flip it returns from"
[[ $(grep -c '^| example/app#4 | ' "$ev_md") == 1 ]] ||
    fail "the factory's cycle whose turn paused and went on, and whose held turn went on in its push, has one row: $(sed -n '/^## Fixer trial/,/^## Role minutes/p' "$ev_md" | tr '\n' ';')"
ok "evidence.sh's fixer trial counts a factory cycle as one fix run, with one row, however often its turn paused or turned around a local round, and a run whose prompt never went out as none"
! grep -q '^| example/app#4 | ffx4u ' "$ev_md" ||
    fail "the held turn of a cycle that stopped before its push has a row: $(sed -n '/^## Fixer trial/,/^## Role minutes/p' "$ev_md" | tr '\n' ';')"
ok "evidence.sh's fixer trial counts the held turn of a cycle that stopped before its push as a fix run that pushed nothing"

# Each answered thread shows when its reply was written ("-" in a file from before replies carried it) and the skill
# hash of the run that posted the finding ("-" when no run names one, or none posted it), and the summary says how
# many lack either.
grep -Fq '| fixed | fixed |  | 1/0 | fixer | 2026-10-11 10:00 | 2026-10-11 12:00 | abc123def456 | run j1, r1 initial | **[P2] Regression test missing' "$ev_md" &&
    grep -Fq '| fixed | fixed |  | 1/0 | person? | 2026-10-11 10:00 | - | abc123def456 | run j1, r1 initial | ' "$ev_md" &&
    grep -Fq "| won't fix | won't fix |  | 1/0 | person | 2026-10-11 11:00 | 2026-10-11 13:30 | - | run j2, r2 rereview | " "$ev_md" &&
    grep -Fq '| fixed | fixed |  | 1/0 | fixer | 2026-10-09 10:00 | - | - | - | **[P2] Old finding**' "$ev_md" ||
    fail "the answered threads' time and skill: $(grep -F '| 1/0 |' "$ev_md" | cut -c1-120 | tr '\n' ';')"
grep -Fxq "Of the answered threads, 2 come from a threads file written before replies carried their time (answered \`-\`); the registry's runs hold no skill hash for 1 (no run of its review names a skill copy: skill \`-\`); 1 has no run in the registry that posted its review (round and skill \`-\`)." "$ev_md" ||
    fail "the summary of what the answered threads lack: $(grep '^Of the answered' "$ev_md" || echo none)"
ok "evidence.sh shows each answered thread's reply time and posting skill, and counts the threads without them"

# A recovery names its cause from its round's engine.round_start event and the events of the PR since the one before.
for want in 'no round_start event | head_moved | 1' 'cold-cache fresh judge | head_moved | 1' \
    'scheduled full pass | head_moved | 1' 'lost or parked judge | head_moved | 2' \
    'judge session rotated | head_moved | 1' 'audit pass | head_moved | 1'; do
    grep -Fxq "| recovery: $want |" <<<"$rows" ||
        fail "the recovery rounds by cause ($want): $(sed -n '/^## Rounds by kind/,/^## Posted reviews/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
done
grep -Fxq '| initial | posted | 2 |' <<<"$rows" && grep -Fxq '| nudge | posted | 3 |' <<<"$rows" ||
    fail "the other kinds keep one row per outcome: $(sed -n '/^## Rounds by kind/,/^## Posted reviews/p' "$ev_md" | tr -s ' ' | tr '\n' ';')"
ok "evidence.sh splits the recovery rounds by cause: full pass, audit, cold judge, rotated judge, lost or parked judge"

grep -Fxq '| 2026-10-12 | 3 | 1 | poll.error 2, agent.lost 1, poll.error (error) 1 |' "$ev_md" &&
    grep -Fxq '| 2026-10-13 | 1 | 0 | agent.lost 1 |' "$ev_md" ||
    fail "the warn and error events by day: $(sed -n '/^## Warn and error events by day/,/^## Operator requests/p' "$ev_md" | tr '\n' ';')"
ok "evidence.sh prints the warn and error kinds per day"

# 10. evidence.sh reads the factory's registry and its tasks' local review rounds: the PRs the factory published
# (whose comments by people are misses of its local review) and the rounds' report directories; without a factory
# registry it writes no factory section.
fdb=$ev/factory.db
sqlite3 "$fdb" <<'SQL'
create table tasks (id integer primary key, jira_key text, repo text, kind text, state text, stage text, pr_number integer,
  created_at text, updated_at text);
create table pr_links (task_id integer, repo text, number integer, opened_head text, opened_at text);
create table review_cycles (task_id integer, n integer, exit text, head_after text, tokens integer, started_at text);
create table review_findings (task_id integer, priority text, class text, verdict text, outcome text, blocking integer,
  first_cycle integer);
create table events (id integer primary key, at text, task_id integer, kind text, phase text, text text);
create table operator_inputs (at text, kind text, surface text);
create table task_spans (id integer primary key, task_id integer, to_state text, stage text, waits_who text, waits_what text,
  on_you integer, at text);
create table questions (id integer primary key, task_id integer, raised_by text, state text, recommended integer,
  took_recommendation integer, flag text, asked_at text, answered_at text);
create table decisions (id integer primary key, task_id integer, kind text, choice text, note text default '',
  recommendation_shown integer, recommendation_followed integer, at text);
insert into tasks values (7, 'PR-12345', 'example/app', 'bug', 'published', 'publish', 4512, '2026-10-11T09:00:00Z', '2026-10-11T12:00:00Z'),
  (8, '', 'example/app', 'feature', 'needs_you', 'local_review', 0, '2026-10-11T08:00:00Z', '2026-10-11T09:45:00Z');
insert into pr_links values (7, 'example/app', 4512, 'abc123abc123abc1', '2026-10-11T11:00:00Z');
insert into review_cycles values (7, 1, 'clean', 'abc123abc123abc1', 0, '2026-10-11T10:00:00Z');
insert into review_findings values (7, 'P3', 'simplification', 'posted', 'open', 0, 1);
insert into events (at, task_id, kind, phase, text) values
  ('2026-10-11T09:30:00Z', 7, 'claim', 'fail', 'the copy is busy'),
  ('2026-10-11T09:51:00Z', null, 'hold', 'begin', 'infra: MySQL does not answer; every stage holds; tries again at 10:05'),
  ('2026-10-11T09:52:00Z', 8, 'alert', 'info', 'task 8: you: 3 questions before judge goes on'),
  ('2026-10-11T09:53:00Z', 8, 'alert_held', 'info', 'task 8 questions: held, you are on the screen'),
  ('2026-10-11T09:54:00Z', null, 'intake', 'info', 'an info event of another kind'),
  ('2026-10-11T09:55:00Z', null, 'hold', 'ok', 'infra: lifted after 4 minutes (MySQL does not answer)');
insert into operator_inputs values ('2026-10-11T09:40:00Z', 'answer', 'screen');
-- Task 7 went from intake through coding (a precheck wait, then one on you) to its ready card and the publish; task 8
-- waited on you twice at its questions (one wait in two spans), at the judge's questions, and waits on you now.
insert into task_spans (task_id, to_state, stage, waits_who, waits_what, on_you, at) values
  (7, 'active', '', '', '', 0, '2026-10-11T09:00:00Z'),
  (7, 'active', 'coding', '', '', 0, '2026-10-11T09:10:00Z'),
  (7, 'active', 'coding', 'precheck', 'precheck: specs', 0, '2026-10-11T09:30:00Z'),
  (7, 'needs_you', 'coding', 'you', 'precheck: precheck.lint `bin/lint` exited 1', 1, '2026-10-11T09:40:00Z'),
  (7, 'active', 'coding', '', '', 0, '2026-10-11T09:50:00Z'),
  (7, 'needs_you', 'ready', 'you', 'ready to push (card 1): PR-12345 a title', 1, '2026-10-11T10:00:00Z'),
  (7, 'active', 'publish', '', '', 0, '2026-10-11T10:30:00Z'),
  (7, 'published', 'publish', '', '', 0, '2026-10-11T11:00:00Z'),
  (8, 'active', '', '', '', 0, '2026-10-11T08:00:00Z'),
  (8, 'needs_you', 'questions', 'you', '2 questions before coding', 1, '2026-10-11T08:20:00Z'),
  (8, 'needs_you', 'questions', 'you', '1 question before coding', 1, '2026-10-11T08:50:00Z'),
  (8, 'active', 'judge', '', '', 0, '2026-10-11T09:00:00Z'),
  (8, 'needs_you', 'judge', 'you', '3 questions before judge goes on', 1, '2026-10-11T09:20:00Z'),
  (8, 'active', 'local_review', '', '', 0, '2026-10-11T09:35:00Z'),
  (8, 'needs_you', 'local_review', 'you', 'round 1 of the local review left 1 tracked change in the copy (Gemfile.lock)', 1,
   '2026-10-11T09:45:00Z'),
  (18, 'needs_you', 'probe', 'you', 'stuck on password="a b(c d"', 1, '2026-10-11T10:40:00Z');
insert into questions (task_id, raised_by, state, recommended, took_recommendation, flag, asked_at, answered_at) values
  (7, 'fx-judge', 'answered', 0, 1, '', '2026-10-11T09:20:00Z', '2026-10-11T09:25:00Z'),
  (7, 'fx-judge', 'answered', 1, 1, '', '2026-10-11T09:20:00Z', '2026-10-11T09:25:00Z'),
  (7, 'fx-judge', 'answered', 0, 0, '', '2026-10-11T09:20:00Z', '2026-10-11T10:05:00Z'),
  (7, 'fx-judge', 'answered', -1, 0, '', '2026-10-11T09:20:00Z', '2026-10-11T09:25:00Z'),
  (7, 'fx-judge', 'voided', 0, 0, '', '2026-10-11T09:20:00Z', null),
  (8, 'fx-points', 'answered', 2, 1, 'needless', '2026-10-11T08:20:00Z', '2026-10-11T08:40:00Z');
insert into decisions (task_id, kind, choice, recommendation_shown, recommendation_followed, at) values
  (7, 'ready_push', 'push', 0, 0, '2026-10-11T10:29:00Z');
insert into decisions (task_id, kind, choice, note, recommendation_shown, recommendation_followed, at) values
  (8, 'ready_push', 'push', 'rule', 1, 1, '2026-10-11T10:31:00Z'),
  (8, 'ready_push', 'send_back', 'rule-of-three', 1, 0, '2026-10-11T09:31:00Z');
SQL
round=$ev/factory-tasks/7/local-review/1-local-aaa/reviews/example/app/900071/abc123abc123
mkdir -p "$round" "$ev/factory-tasks/8"
TZ=UTC touch -t 202610111000 "$round"
# Task 7's liaison notes: 85 lines, the last three with a secret, a password and an email; task 8's are older.
{
    for i in $(seq 1 82); do echo "- 2026-10-11 10:05 filler note $i"; done
    echo '- 2026-10-11 10:10 the operator asked back what "precheck" means (report.md)'
    echo '- 2026-10-11 10:11 a token ghp_abcdefghijklmnopqrstuvwxyz0123456789 and password=hunter2 in precheck.md'
    echo '- 2026-10-11 10:12 mail alice@example.com about it'
} >"$ev/factory-tasks/7/notes.md"
echo '- 2026-10-11 09:00 an older note' >"$ev/factory-tasks/8/notes.md"
TZ=UTC touch -t 202610110900 "$ev/factory-tasks/8/notes.md"
# Task 9's notes hold one sample of every pattern of the factory's scrub (execx.Redact and internal/scrub, most of them
# from those files' Go tests; a key shape a scanner knows is built from two pieces), the values a key names across a
# line break (on the next line, in quotes over two lines, after a key that ends a line of 2,500 characters, and on
# the first line kept after the key's line was cut as the 81st from the end), and a dotted line of 20,000
# characters. Task 13's notes are an eyJ repeated over 600 KB. Task 10's notes.md links to a file outside, task 11
# is a linked folder, task 12's notes.md is over 1 MiB, task 6's is a folder, task 14's starts with what a left-out
# note says, task 15's cannot be read, task 16 is a file, and a folder named with a non-ASCII digit lies beside them.
mkdir -p "$ev/factory-tasks/9" "$ev/factory-tasks/10" "$ev/factory-tasks/12" "$ev/outside/11" "$ev/factory-tasks/²" \
    "$ev/factory-tasks/6/notes.md" "$ev/factory-tasks/13" "$ev/factory-tasks/14" "$ev/factory-tasks/15"
jwt="eyJhbGciOiJIUzI1NiJ9"".eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
leaks=(ghs_abcDEF123_x eyJzdWIiOiIxMjM0NTY3ODkwIn0 opaqueTOKEN123 dXNlcjpodW50ZXIy MIIEsecretbody MIIEtruncat
    AKIAABCDEFGHIJKLMNOP xoxb-123456789012-abcdefghijkl sk-abcdefghijklmnopqrstuvwxyz123456
    "sk-""ant-abcdefghijklmnopqrstuv" glpat-abcdefghij0123456789 "rk_""live_abcdefghij0123456789"
    "AI""zaSyA-abcdefghijklmnopqrstuvwxyz01234" wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY hunter3 s3cr3t-value
    bob@example.org db1.internal.example.com 10.0.4.12 CROSSLINE-SECRET QUOTED-SECOND LONGLINE-SECRET BOUNDARY-SECRET)
{
    printf '%s\n' '- boundary token:' "${leaks[22]}"
    for i in $(seq 1 64); do echo "- task 9 filler $i"; done
    echo "- token ${leaks[0]} here, and a JWT $jwt"
    echo "- Authorization: Bearer ${leaks[2]}, then Authorization: Basic ${leaks[3]}"
    echo "- ${leaks[6]} and aws_secret_access_key=${leaks[13]}"
    echo "- token ${leaks[7]} and ${leaks[8]} and ${leaks[9]} and ${leaks[10]} and ${leaks[11]} and ${leaks[12]}"
    echo "- password=${leaks[14]} client_secret: \"${leaks[15]}\""
    echo "- mail ${leaks[16]} about ${leaks[17]} and ${leaks[18]}"
    printf '%s\n' '- api_key:' "  ${leaks[19]}" '- password="QUOTED-FIRST' "${leaks[20]}\""
    printf '%s\n' "- $(head -c 2500 /dev/zero | tr '\0' 'x') password:" "${leaks[21]}"
    printf -- '- %s\n' "$(printf 'a.%.0s' $(seq 1 10000))"
    printf '%s\n' '-----BEGIN RSA PRIVATE KEY-----' "${leaks[4]}" '-----END RSA PRIVATE KEY-----' '- the cut key follows'
    printf '%s\n' '-----BEGIN EC PRIVATE KEY-----' "${leaks[5]}"
} >"$ev/factory-tasks/9/notes.md"
echo '- LINKED-FILE-NOTE' >"$ev/outside/notes.md"
ln -s "$ev/outside/notes.md" "$ev/factory-tasks/10/notes.md"
echo '- LINKED-FOLDER-NOTE' >"$ev/outside/11/notes.md"
ln -s "$ev/outside/11" "$ev/factory-tasks/11"
{ echo '- BIG-NOTE-LINE'; head -c 1100000 /dev/zero | tr '\0' 'x'; echo; } >"$ev/factory-tasks/12/notes.md"
echo '- FOREIGN-FOLDER-NOTE' >"$ev/factory-tasks/²/notes.md"
python3 -c 'print("- " + "eyJ" * 200000)' >"$ev/factory-tasks/13/notes.md"
TZ=UTC touch -t 202610110900 "$ev/factory-tasks/13/notes.md"
printf '%s\n' '(notes.md is not a plain file: left out)' '- PREFIX password=PARENSECRET' >"$ev/factory-tasks/14/notes.md"
echo '- UNREADABLE-NOTE' >"$ev/factory-tasks/15/notes.md"
chmod 000 "$ev/factory-tasks/15/notes.md"
echo 'a task folder that is a file' >"$ev/factory-tasks/16"
# Task 17's notes hold two secrets of one word each, over 2,000 characters, each with a marker where its end would
# show if a long line were cut inside the word.
mkdir -p "$ev/factory-tasks/17"
python3 -c 'print("- Authorization: Bearer " + "T" * 1500 + "BEARER-END" + "U" * 900)
print("- password: " + "P" * 1450 + "PASSWORD-END" + "Q" * 938)' >"$ev/factory-tasks/17/notes.md"
# Task 18's notes hold the secrets a cut of a long line parted from their keys: a key that ends a long line with no
# whitespace in its last 1,000 characters, its value on the next line, and four lines that start with a word of 1,100
# characters, whose last 1,000 characters start at the second character of a key (a value, a Bearer token, a quoted
# value of two words, a one-line private key).
mkdir -p "$ev/factory-tasks/18"
python3 - >"$ev/factory-tasks/18/notes.md" <<'PYX'
PRE = "- " + "H" * 1100 + " " + "mid " * 50
def build(region, k=1):
    pad = 1000 + k - len(region)
    assert pad >= 0
    return PRE + region + ("w " * (pad // 2 + 1))[:pad]
print("- note " + "a-" * 1100 + "password:")
print("NEXTLINE-SECRET-A")
print(build("password: B1-SECRET "))
print(build("Authorization: Bearer B2-SECRET "))
print(build('password: "B3a-SECRET B3b-SECRET" '))
print(build("-----BEGIN PRIVATE KEY----- B4a-SECRET B4b-SECRET -----END PRIVATE KEY-----  "))
PYX
# Task 19's notes hold R54's shapes: secrets that start inside a word over 2,000 characters, or right after one, and go
# on past it, each with a marker on the next line (the notes' lines are cut to 400 characters when shown, so a marker
# after the long word would be cut away whether masked or not). The scrub dropped such a word for speed, and the
# quote, the -----BEGIN, the key or the Authorization: in it with it.
mkdir -p "$ev/factory-tasks/19"
python3 - >"$ev/factory-tasks/19/notes.md" <<'PYX'
X = "- " + "x" * 2100
print('- password: "' + "x" * 2100 + "\nR54-QUOTE-SECRET\"")
print(X + '.password="R54-QUOTED-START\nR54-QUOTED-TAIL"')
print(X + "-----BEGIN RSA PRIVATE KEY-----\nR54-KEY-BODY\n-----END RSA PRIVATE KEY-----")
print("- -----BEGIN PRIVATE KEY-----" + "M" * 2100 + "\nR54-GLUED-BODY\n-----END PRIVATE KEY-----")
print(X + ".password :\nR54-SPACED-COLON")
print(X + ".token =\nR54-SPACED-EQUALS")
print(X + "authorization:Bearer\nR54-GLUED-BEARER")
print(X + "authorization: Bearer\nR54-NO-BOUNDARY")
print("- Authorization: Bearer \v")
PYX
# Task 22's notes hold R58's shapes, a secret's value under a quoted key (JSON, YAML, TOML) and after an env-style
# prefix (DB_PASSWORD=), each on a line of its own with a made-up value, a key that only holds a key word, and a
# minified JSON over 2,000 characters with a password.
mkdir -p "$ev/factory-tasks/22"
python3 - >"$ev/factory-tasks/22/notes.md" <<'PYX'
print('- {"password":"R58-JSON-PW","user":"alice"}')
print("- \"api_key\": \"R58-API-KEY\" and 'secret': 'R58 SECRET WORDS'")
print('- "token" = R58-TOML-TOKEN,"n":1 and {"X-Api-Key":"R58-HEADER-KEY"}')
print('- {"password_hint":"R58-HINT-KEPT","tokens_used":3}')
print(r'- {"password":"R58-ESC-A\"R58-ESC-B","user":"alice"}')
print('- DB_PASSWORD=R58-ENV-PW')
print('- export GITHUB_TOKEN: R58-ENV-TOKEN and MAX_TOKENS=4096')
print('- {"DB_PASSWORD":"R58-ENV-JSON","DB_HOST":"db"}')
print('- SECRET_KEY_BASE=R58-RAILS-A RAILS_MASTER_KEY: R58-RAILS-B {"signing_key":"R58-RAILS-C","encryption_key":"R58-RAILS-D"}')
print('- DB_PASSWORD_FILE=/run/secrets/db API_KEY_ID=key-17')
print("- " + '{"items":[' + '{"id":1,"name":"widget"},' * 100 + '{"password":"R58-LONG-PW","user":"alice"}]}')
PYX
# Task 23's notes hold R60's shapes, each with a made-up secret: a password in a URL and a Sentry DSN's key, the joined
# env names (PGPASSWORD=), an npm token, curl -u and mysql -p, then what stays (a flag, a direction, a port, a user and
# group, the verdict of a test), and a line of 60,000 curl words that is scrubbed in linear time.
mkdir -p "$ev/factory-tasks/23"
python3 - >"$ev/factory-tasks/23/notes.md" <<'PYX'
print('- DATABASE_URL=postgres://app:R60-URL-PW@db/app and redis://:R60-REDIS-PW@cache:6379')
print('- sentry https://R60DSNKEY@o1.ingest.example.com/2 and ssh://git@github.com/org/repo')
print('- PGPASSWORD=R60-PGPW psql REDISPASS: R60-REDISPASS MYSQL_PWD=R60-MYSQLPWD')
print('- BYPASS=1 COMPASS_URL=http://x OLDPWD=/home/runner --- PASS: TestX (0.00s)')
print('- published with npm_' + 'aB3' * 12)
print('- curl -sS -u admin:R60-CURL-PW https://api.example.com/x && docker run -u 1000:1000 img')
print('- mysql -u root -pR60-MYSQL-PW app; ssh -p 22 h; docker run -p 8080:80 nginx')
print('- ' + 'curl ' * 60000)
PYX
# Tasks 20 and 21's notes are a megabyte each of what made the first exact scrub search again to the text's end: a
# GitHub token around each eyJ, and a JWT that takes in each -----BEGIN of keys with no END.
mkdir -p "$ev/factory-tasks/20" "$ev/factory-tasks/21"
python3 -c 'print("- " + "ghp_aeyJ-" * 116000 + ".aaaaaaaaaaaa.aaaaaaaaaaaa")' >"$ev/factory-tasks/20/notes.md"
python3 -c 'print("- " + "eyJaaaaaaaaaaa.aaaaaaaaaaa.aaaaaaaaaaa-----BEGIN PRIVATE KEY----- " * 15800)' >"$ev/factory-tasks/21/notes.md"
started=$SECONDS
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb MAGNUM_FACTORY_TASKS=$ev/factory-tasks \
    run "$scripts/evidence.sh" 2026-10-01T00:00:00Z "$ev/fout"
run1_secs=$((SECONDS - started))
[[ $rc == 0 ]] || fail "evidence.sh runs against a factory registry with only the columns it reads (rc $rc)"
# (a here-string, not a pipe: under pipefail grep -q ends the pipe at its match, and tr dies of SIGPIPE when
# evidence.md outgrows the pipe's buffer)
grep -q '^## Factory PRs' "$ev/fout/evidence.md" && grep -q '| 7 | example/app#4512 |' <<<"$(tr -s ' ' <"$ev/fout/evidence.md")" ||
    fail "the factory section lists the PR the task published: $(sed -n '/^## Factory PRs/,/^## Factory local/p' "$ev/fout/evidence.md" | tr '\n' ';')"
[[ $(cat "$ev/fout/factory-reports.txt") == "$round" ]] || fail "factory-reports.txt lists the local review round's report directory"
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$ev/none.db MAGNUM_FACTORY_TASKS=$ev/none \
    run "$scripts/evidence.sh" 2026-10-01T00:00:00Z "$ev/nout"
[[ $rc == 0 ]] && ! grep -q '^## Factory' "$ev/nout/evidence.md" || fail "without a factory registry there is no factory section (rc $rc)"
ok "evidence.sh lists the factory's tasks, the PRs they published and their local review rounds' reports"

# 11. The factory's holds and alerts are events of kind hold and alert* (phases begin, ok, info): they show beside the
#     failures, and an info event of another kind does not.
frows=$(tr -s ' ' <"$ev/fout/evidence.md")
fsect() { sed -n "/^## $1/,/^## /p" "$2" | tr -s ' ' | tr '\n' ';'; }
grep -Fxq '| hold | begin | 1 | 2026-10-11T09:51 |' <<<"$frows" && grep -Fxq '| hold | ok | 1 | 2026-10-11T09:55 |' <<<"$frows" &&
    grep -Fxq '| alert | info | 1 | 2026-10-11T09:52 |' <<<"$frows" && grep -Fxq '| alert_held | info | 1 | 2026-10-11T09:53 |' <<<"$frows" &&
    grep -Fxq '| claim | fail | 1 | 2026-10-11T09:30 |' <<<"$frows" && ! grep -q '^| intake | info ' <<<"$frows" ||
    fail "the factory's waits and failures list its holds, alerts and failures: $(fsect 'Factory waits and failures' "$ev/fout/evidence.md")"
grep -Fxq '| 2026-10-11T09:51 | begin | infra: MySQL does not answer; every stage holds; tries again at 10:05 |' <<<"$frows" &&
    grep -Fxq '| 2026-10-11T09:55 | ok | infra: lifted after 4 minutes (MySQL does not answer) |' <<<"$frows" ||
    fail "the factory's holds are listed with their words: $(fsect 'Factory holds' "$ev/fout/evidence.md")"
ok "evidence.sh shows the factory's holds and alerts with the registry's own kinds and phases"

# 12. The time per stage: each span runs to the next span of its task, the spans after the publish are left out, and the
#     time splits into at work, on you and on others (named with their minutes).
grep -Fxq '| - | 2 | 30.0 | 30.0 | 0.0 | 0.0 | - |' <<<"$frows" &&
    grep -Fxq '| questions | 1 | 40.0 | 0.0 | 40.0 | 0.0 | - |' <<<"$frows" &&
    grep -Fxq '| judge | 1 | 35.0 | 20.0 | 15.0 | 0.0 | - |' <<<"$frows" &&
    grep -Fxq '| coding | 1 | 50.0 | 30.0 | 10.0 | 10.0 | precheck 10.0 |' <<<"$frows" &&
    grep -Fxq '| ready | 1 | 30.0 | 0.0 | 30.0 | 0.0 | - |' <<<"$frows" &&
    grep -Fxq '| publish | 1 | 30.0 | 30.0 | 0.0 | 0.0 | - |' <<<"$frows" && grep -q '^| local_review | 1 | ' <<<"$frows" ||
    fail "the factory's time per stage: $(fsect 'Factory time per stage' "$ev/fout/evidence.md")"
ok "evidence.sh sums the factory's time per stage: at work, on you and on others by who"

# 13. The waits on you by cause: one task's consecutive spans of one cause and stage are one wait, the cause is the
#     wait's words as the alerts shorten them (numbers as N), and a wait that still runs is open.
grep -Fxq '| questions | questions, judge | 2 | 1 | 55.0 | 40.0 | 0 |' <<<"$frows" &&
    grep -Fxq '| ready to push | ready | 1 | 1 | 30.0 | 30.0 | 0 |' <<<"$frows" &&
    grep -Fxq '| precheck | coding | 1 | 1 | 10.0 | 10.0 | 0 |' <<<"$frows" &&
    grep -q '^| round N of the local review left N tracked change in the copy | local_review | 1 | 1 | .* | 1 |$' <<<"$frows" ||
    fail "the factory's waits on you by cause: $(fsect 'Factory waits on you' "$ev/fout/evidence.md")"
ok "evidence.sh counts the factory's waits on you by cause, a wait of several spans once"

# 14. The take rate of recommended answers by role, of the questions asked or answered in the window, and the cards'.
grep -Fxq '| fx-judge | 5 | 4 | 3 | 2 | 67% | 1 | 0 |' <<<"$frows" &&
    grep -Fxq '| fx-points | 1 | 1 | 1 | 1 | 100% | 0 | 1 |' <<<"$frows" && grep -Fxq '| all | 6 | 5 | 4 | 3 | 75% | 1 | 1 |' <<<"$frows" ||
    fail "the take rate by role: $(fsect 'Factory questions' "$ev/fout/evidence.md")"
# The standing rule's push (a push whose note is rule) is none of yours: apart, never in the decisions' take.
grep -Fq 'Card decisions: 2 (ready_push push 1, ready_push send_back 1); a recommendation was shown on 1 and followed on 0.' \
    "$ev/fout/evidence.md" && grep -Fq 'Pushes by the standing rule (push_when_recommended, none of them yours): 1.' "$ev/fout/evidence.md" ||
    fail "the card decisions' line: $(fsect 'Factory questions' "$ev/fout/evidence.md")"
ok "evidence.sh gives the take rate of the recommended answers by the role that raised the question"

# 15. The liaison's notes of each task folder changed in the window, scrubbed as the factory scrubs what it keeps, the
#     last 80 lines of each.
f_md=$ev/fout/evidence.md
grep -Fxq '### Task 7 (PR-12345, example/app)' "$f_md" && grep -Fxq '### Task 8 (task 8, example/app)' "$f_md" &&
    grep -Fxq '> - 2026-10-11 10:10 the operator asked back what "precheck" means (report.md)' "$f_md" &&
    grep -Fxq '> - 2026-10-11 10:11 a token <redacted> and password=<redacted> in precheck.md' "$f_md" &&
    grep -Fxq '> - 2026-10-11 10:12 mail <email> about it' "$f_md" && grep -Fq '(5 earlier lines left out)' "$f_md" &&
    ! grep -Fxq '> - 2026-10-11 10:05 filler note 5' "$f_md" && grep -Fxq '> - 2026-10-11 10:05 filler note 6' "$f_md" ||
    fail "the liaison's notes: $(fsect 'Factory liaison notes' "$f_md")"
! grep -Eq 'ghp_|hunter2|alice@' "$f_md" || fail "evidence.md holds no secret, password or email of the notes"
ok "evidence.sh prints the liaison's notes, scrubbed and cut to their last lines"

# 16. The factory has a since of its own (--factory-since): its tables and factory-reports.txt read from it, clipped to
#     it, while the review's tables read from the review's since; a since that is no time is refused.
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb MAGNUM_FACTORY_TASKS=$ev/factory-tasks \
    run "$scripts/evidence.sh" --factory-since 2026-10-11T09:45:00Z 2026-11-01T00:00:00Z "$ev/f2out"
[[ $rc == 0 ]] || fail "evidence.sh --factory-since runs (rc $rc)"
f2=$ev/f2out/evidence.md
f2rows=$(tr -s ' ' <"$f2")
grep -q '^# magnum since 2026-11-01T00:00:00Z' "$f2" && grep -q '^## Factory tasks (updated since 2026-10-11T09:45:00Z)' "$f2" ||
    fail "the review's tables read from its since, the factory's from --factory-since: $(grep '^#' "$f2" | tr '\n' ';')"
[[ $(cat "$ev/f2out/factory-reports.txt") == "$round" ]] ||
    fail "factory-reports.txt reads from the factory's since"
grep -Fxq '| coding | 1 | 15.0 | 10.0 | 5.0 | 0.0 | - |' <<<"$f2rows" && grep -Fxq '| precheck | coding | 1 | 1 | 5.0 | 5.0 | 0 |' <<<"$f2rows" &&
    ! grep -q '^| questions |' <<<"$f2rows" ||
    fail "the stage times and waits are clipped to the factory's since: $(fsect 'Factory time per stage' "$f2")"
grep -Fxq '| fx-judge | 1 | 1 | 1 | 0 | 0% | 0 | 0 |' <<<"$f2rows" && grep -Fxq '| all | 1 | 1 | 1 | 0 | 0% | 0 | 0 |' <<<"$f2rows" ||
    fail "the take rate counts the questions answered since the factory's since: $(fsect 'Factory questions' "$f2")"
grep -Fxq '### Task 7 (PR-12345, example/app)' "$f2" && ! grep -q '^### Task 8 ' "$f2" ||
    fail "only the notes changed since the factory's since are listed: $(fsect 'Factory liaison notes' "$f2")"
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb MAGNUM_FACTORY_TASKS=$ev/factory-tasks \
    run "$scripts/evidence.sh" --factory-since 3d 2026-10-01T00:00:00Z "$ev/f3out"
[[ $rc == 0 ]] && grep -Eq '^## Factory tasks \(updated since [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z\)' "$ev/f3out/evidence.md" ||
    fail "--factory-since 3d is three days ago (rc $rc)"
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews run "$scripts/evidence.sh" --factory-since yesterday 2026-10-01T00:00:00Z "$ev/f4out"
[[ $rc == 2 ]] && has "is not a since" && [[ ! -e $ev/f4out ]] || fail "a factory since that is no time is refused (rc $rc)"
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews run "$scripts/evidence.sh" "2026-10-01'" "$ev/f5out"
[[ $rc == 2 ]] && has "is not a since" || fail "a since that is no time is refused (rc $rc)"
ok "evidence.sh reads the factory from a since of its own, --factory-since, and refuses a since that is no time"

# 17. A since is UTC in any time zone: on a machine nine hours east of UTC a report directory or a local review round
#     45 minutes older than the since is not listed, and one 15 minutes newer is.
early=$ev/factory-tasks/8/local-review/1-local-bbb/reviews/example/app/900081/def456def456
mkdir -p "$early"
TZ=UTC touch -t 202610110900 "$early"
for d in "$ev"/reviews/example/app/*/*; do TZ=UTC touch -t 202610110900 "$d"; done
TZ=UTC touch -t 202610111000 "$ev/reviews/example/app/2/bbb222bbb222"
TZ=Asia/Tokyo MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb MAGNUM_FACTORY_TASKS=$ev/factory-tasks \
    run "$scripts/evidence.sh" --factory-since 2026-10-11T09:45:00Z 2026-10-11T09:45:00Z "$ev/f6out"
[[ $rc == 0 && $(cat "$ev/f6out/reports.txt") == "$ev/reviews/example/app/2/bbb222bbb222" &&
    $(cat "$ev/f6out/factory-reports.txt") == "$round" ]] ||
    fail "the report directories since a UTC since, in Asia/Tokyo: $(tr '\n' ';' <"$ev/f6out/reports.txt") / $(tr '\n' ';' <"$ev/f6out/factory-reports.txt")"
ok "evidence.sh lists the report directories since its UTC since in any time zone"

# 18. The scrub of the notes is the factory's own: no sample of its patterns is left in evidence.md. That scrub.py's
#     pattern lists are the Go scrub's word for word is a Go test (TestEvidenceScrubHoldsTheGoScrubsPatterns in
#     internal/scrub, which reads execx's from its source), and the Go fuzz
#     FuzzEvidenceScrubMasksEveryByteScrubMasks there checks what they mask; only the samples pin how evidence.sh
#     applies them: on the whole text, so that a value on the next line is masked as the Go scrub masks it.
for leak in "${leaks[@]}"; do
    ! grep -Fq -- "$leak" "$ev/fout/evidence.md" || fail "the notes' sample $leak is scrubbed: $(grep -F -- "$leak" "$ev/fout/evidence.md" | cut -c1-200)"
done
grep -A2 -Fx '### Task 9 (task 9, -)' "$ev/fout/evidence.md" | grep -Fxq '(1 earlier lines left out)' &&
    ! grep -Fxq '> - boundary token:' "$ev/fout/evidence.md" && grep -Fxq '> - api_key:' "$ev/fout/evidence.md" ||
    fail "task 9's notes are listed from the value of the key cut away: $(grep -A6 -Fx '### Task 9 (task 9, -)' "$ev/fout/evidence.md" | cut -c1-120 | tr '\n' ';')"
ok "evidence.sh scrubs the notes with every pattern of the factory's scrub, and no sample of them is left"

# 19. Long texts that Python's regex engine (unlike Go's) backtracks on for minutes, or that made the first exact
#     scrub search again to the text's end, are scrubbed in seconds with no word dropped first: a dotted line of
#     20,000 characters (a run of host characters longer than a host name, masked whole), 600 KB of eyJ, a megabyte
#     of GitHub tokens around eyJ and one of JWTs that take in a -----BEGIN each. A run of non-space characters still
#     over 2,000 after the masks shows as [...].
tsect() { sed -n "/^### Task $1 /,/^### /p" "$ev/fout/evidence.md"; }
[[ $run1_secs -lt 20 ]] ||
    fail "evidence.sh with a 20,000-character dotted line, 600 KB of eyJ and two crafted 1 MB notes took ${run1_secs}s"
grep -Fxq '> - <host>' "$ev/fout/evidence.md" && ! grep -q '^> - a\.a\.' "$ev/fout/evidence.md" &&
    tsect 13 | grep -Fxq '> - [...]' && tsect 20 | grep -Fxq '> - [...]' &&
    tsect 21 | grep -q '^> - <redacted> PRIVATE KEY----- <redacted> PRIVATE KEY----- ' &&
    ! grep -Fq 'took too long to scrub' "$ev/fout/evidence.md" ||
    fail "the long texts are scrubbed: $(grep -c '^> - a\.a\.' "$ev/fout/evidence.md") $(tsect 13 | cut -c1-80 | tr '\n' ';') $(tsect 20 | cut -c1-80 | tr '\n' ';') $(tsect 21 | cut -c1-80 | tr '\n' ';')"
ok "evidence.sh scrubs a 20,000-character dotted line, 600 KB of eyJ and two crafted 1 MB notes in ${run1_secs}s"

# 20. The notes are read only from a plain notes.md of 1 MiB at most, in a task folder that is no link and is named
#     with ASCII digits.
f_md=$ev/fout/evidence.md
! grep -Eq 'LINKED-FILE-NOTE|LINKED-FOLDER-NOTE|BIG-NOTE-LINE|FOREIGN-FOLDER-NOTE' "$f_md" && ! grep -q '^### Task 11 ' "$f_md" &&
    grep -A2 -Fx '### Task 10 (task 10, -)' "$f_md" | grep -Fxq '(notes.md is not a plain file: left out)' &&
    grep -A2 -Fx '### Task 12 (task 12, -)' "$f_md" | grep -Fxq '(notes.md is over 1 MiB: left out)' &&
    grep -A2 -Fx '### Task 6 (task 6, -)' "$f_md" | grep -Fxq '(notes.md is not a plain file: left out)' &&
    grep -A2 -Fx '### Task 15 (task 15, -)' "$f_md" | grep -Fxq '(notes.md cannot be read: left out)' &&
    ! grep -q '^### Task 16 ' "$f_md" && ! grep -q 'UNREADABLE-NOTE' "$f_md" &&
    grep -Fxq '### Task 7 (PR-12345, example/app)' "$f_md" ||
    fail "the notes skip links, folders, unreadable files, files over 1 MiB and foreign folders: $(fsect 'Factory liaison notes' "$f_md" | cut -c1-600)"
grep -Fxq '> (notes.md is not a plain file: left out)' "$f_md" && grep -Fxq '> - PREFIX password=<redacted>' "$f_md" &&
    ! grep -q PARENSECRET "$f_md" || fail "notes that start as a left-out note says are scrubbed: $(grep -F PREFIX "$f_md")"
ok "evidence.sh reads no notes.md that is a link, a folder, unreadable or over 1 MiB, nor one in a linked or foreign folder"

# 21. evidence.sh prints lens 13's stats command for the factory's since, whose --since takes a date and no time: the
#     local date of the factory's since, so it starts at or before it, west of UTC too.
TZ=America/New_York MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb \
    MAGNUM_FACTORY_TASKS=$ev/factory-tasks run "$scripts/evidence.sh" --factory-since 2026-10-11T02:00:00Z 2026-10-11T02:00:00Z "$ev/f7out"
[[ $rc == 0 ]] && grep -Fq '`magnum factory stats --since 2026-10-10 --markdown`' "$ev/f7out/evidence.md" ||
    fail "the stats command names the factory since's local date: $(grep -F 'factory stats' "$ev/f7out/evidence.md" || echo none)"
ok "evidence.sh prints lens 13's stats command with the local date of the factory's since"
grep -Fq '`magnum stats --since 2026-10-10 --json`' "$ev/f7out/evidence.md" ||
    fail "the measures command names the since's local date: $(grep -F 'magnum stats' "$ev/f7out/evidence.md" || echo none)"
ok "evidence.sh names the run log's measures command with the local date of the since, so landing.md needs no date call"

# 22. A since is a real time: a month 13, an hour 99, a February 31 and a count of days past any date are refused
#     before anything is written. --factory-since counts after the other arguments too, and an unknown flag or a third
#     argument is refused.
for bad in 2026-13-01T00:00:00Z 2026-10-01T99:00:00Z 2026-02-31T00:00:00Z 99999999999d; do
    rm -rf "$ev/bad"
    MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews run "$scripts/evidence.sh" "$bad" "$ev/bad"
    [[ $rc == 2 ]] && has "is not a since" && [[ ! -e $ev/bad ]] || fail "the since $bad is refused before anything is written (rc $rc)"
    MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews run "$scripts/evidence.sh" --factory-since "$bad" 3d "$ev/bad"
    [[ $rc == 2 ]] && has "is not a since" && [[ ! -e $ev/bad ]] || fail "the factory since $bad is refused before anything is written (rc $rc)"
done
[[ ! -e $ev/f5out ]] || fail "a since with a quote is refused before anything is written"
MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb MAGNUM_FACTORY_TASKS=$ev/factory-tasks \
    run "$scripts/evidence.sh" 2026-10-01T00:00:00Z "$ev/f8out" --factory-since 2026-10-11T09:45:00Z
[[ $rc == 0 ]] && grep -q '^## Factory tasks (updated since 2026-10-11T09:45:00Z)' "$ev/f8out/evidence.md" ||
    fail "--factory-since after the other arguments counts (rc $rc)"
for args in "--factory 3d $ev/bad" "3d $ev/bad extra" "--factory-since"; do
    rm -rf "$ev/bad"
    # shellcheck disable=SC2086
    MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews run "$scripts/evidence.sh" $args
    [[ $rc != 0 ]] && has "usage: evidence.sh" && [[ ! -e $ev/bad ]] || fail "evidence.sh $args is refused with its usage (rc $rc)"
done
ok "evidence.sh refuses a since that is no real time and wrong arguments, and takes --factory-since anywhere"

# 23. A secret word over 2,000 characters is masked whole, as the Go scrub masks it: no part of it shows, and the key
#     before it stays.
grep -Fxq '> - Authorization: <redacted>' "$f_md" && grep -Fxq '> - password: <redacted>' "$f_md" &&
    ! grep -Eq 'BEARER-END|PASSWORD-END|TTTTTTTTTT|UUUUUUUUUU|PPPPPPPPPP|QQQQQQQQQQ' "$f_md" ||
    fail "a secret word over 2,000 characters shows no part: $(grep -A3 -Fx '### Task 17 (task 17, -)' "$f_md" | cut -c1-200 | tr '\n' ';')"
ok "evidence.sh masks a secret word over 2,000 characters whole, so no part of a long secret is shown"

# 24. No line is cut before the masks run, so no secret is parted from its key: a value on the line after a key that
#     ends a long line, and the value, token, quoted words or key body after a key that a 1,000-character window would
#     have split, are all masked.
! grep -Eq 'NEXTLINE-SECRET-A|B1-SECRET|B2-SECRET|B3a-SECRET|B3b-SECRET|B4a-SECRET|B4b-SECRET' "$f_md" ||
    fail "a secret near the cut of a long line shows: $(grep -Eo '.{0,40}(NEXTLINE-SECRET-A|B[1-4][ab]?-SECRET).{0,10}' "$f_md" | tr '\n' ';')"
ok "evidence.sh parts no secret from its key in a long line"

# 25. R54: a secret that starts inside a word over 2,000 characters, or right after one, and goes on past it is masked
#     as the Go scrub masks it, one check per shape: a quote or a -----BEGIN inside the word opens a value or a key
#     that goes on (also a key's header glued to a long body), a long word ends in a key whose separator follows
#     after a space, and a long word ends in authorization:Bearer glued (or Authorization: after a word character,
#     which Go's pattern takes too).
r54() { grep -Eo ".{0,60}($1).{0,10}" "$f_md" | tr '\n' ';'; }
grep -Fxq '### Task 19 (task 19, -)' "$f_md" || fail "task 19's notes are listed: $(fsect 'Factory liaison notes' "$f_md" | cut -c1-300)"
! grep -Eq 'R54-QUOTE-SECRET|R54-QUOTED-TAIL|R54-KEY-BODY|R54-GLUED-BODY' "$f_md" ||
    fail "a quote or a -----BEGIN inside a word over 2,000 characters opens a secret that is masked: $(r54 'R54-QUOTE-SECRET|R54-QUOTED-TAIL|R54-KEY-BODY|R54-GLUED-BODY')"
ok "evidence.sh masks a value or a key that a quote or a -----BEGIN inside a word over 2,000 characters opens"
! grep -Eq 'R54-SPACED-COLON|R54-SPACED-EQUALS' "$f_md" ||
    fail "the value of a key that ends a long word, its separator after a space, is masked: $(r54 'R54-SPACED-COLON|R54-SPACED-EQUALS')"
ok "evidence.sh masks the value of a key that ends a word over 2,000 characters, its separator after a space"
! grep -Eq 'R54-GLUED-BEARER|R54-NO-BOUNDARY' "$f_md" ||
    fail "the token of an authorization: that ends a long word is masked: $(r54 'R54-GLUED-BEARER|R54-NO-BOUNDARY')"
ok "evidence.sh masks the token of authorization:Bearer glued at the end of a word over 2,000 characters"
tsect 19 | grep -Fxq '> - password: <redacted>' && ! grep -Fq "(the factory's stage times" "$f_md" ||
    fail "task 19's notes are scrubbed, not left to evidence.sh's fallback line: $(tsect 19 | cut -c1-120 | tr '\n' ';')"
ok "evidence.sh scrubs task 19's notes whole, with no fallback line"

# 26. The scrub runs before anything cuts the text: a note's trailing characters that Go's \S takes (a vertical tab
#     after "Authorization: Bearer ") stay for the masks, and a wait's cause is cut at its first ( or : only after its
#     quoted value is masked.
tsect 19 | grep -Fxq '> - Authorization: <redacted>' ||
    fail "a note is scrubbed before its trailing characters are stripped: $(tsect 19 | tail -3 | tr '\n' ';')"
grep -q '^| stuck on password=<redacted> | probe | 1 | 1 | ' <<<"$frows" && ! grep -Fq 'password=<redacted> b' "$f_md" ||
    fail "a wait's cause is scrubbed before it is cut: $(fsect 'Factory waits on you' "$f_md")"
ok "evidence.sh scrubs a note before it strips it, and a wait's words before it cuts them"

# 27. Each note is scrubbed in a process of its own with a time limit (MAGNUM_SCRUB_TIMEOUT, seconds): past it, the
#     note is left out with a line that says so, and none of its text shows.
MAGNUM_SCRUB_TIMEOUT=0.001 MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb \
    MAGNUM_FACTORY_TASKS=$ev/factory-tasks run "$scripts/evidence.sh" 2026-10-01T00:00:00Z "$ev/tout"
t_md=$ev/tout/evidence.md
[[ $rc == 0 ]] && grep -A2 -Fx '### Task 7 (PR-12345, example/app)' "$t_md" | grep -Fxq '(notes.md took too long to scrub: left out)' &&
    ! grep -Eq 'filler note|R54-|^> ' "$t_md" ||
    fail "a note past the time limit is left out (rc $rc): $(fsect 'Factory liaison notes' "$t_md" | cut -c1-300)"
ok "evidence.sh leaves out a note whose scrub takes too long, and says so"

# 28. The time limit is a finite number of seconds above 0, else 30 (a typo, nan, inf, 0 or a negative number never
#     loses the notes), and a scrub whose process cannot start leaves its note out with a line that says so. The first
#     half runs evidence.sh's own scrubbed() and scrub_timeout(), cut out of it.
awk '/^SLOW, UNSCRUBBED = /{p=1} /^def notes\(/{p=0} p' "$scripts/evidence.sh" >"$tmp/scrubbed.py"
run python3 - "$tmp/scrubbed.py" "$scripts/scrub.py" <<'PY'
import math, os, subprocess, sys

code, scrub_py = sys.argv[1:3]
ns = {"math": math, "os": os, "subprocess": subprocess, "sys": sys, "scrub_py": scrub_py}
exec(open(code).read(), ns)
bad = [v for v in ("30s", "nan", "inf", "-inf", "1e400", "0", "-1", "", None) if ns["scrub_timeout"](v) != 30]
kept = ns["scrub_timeout"]("2.5")
scrubbed = ns["scrubbed"]("password=hunter4")
sys.executable = "/nonexistent/python3"
unstarted = ns["scrubbed"]("password=hunter4")
print("not 30:", bad, "2.5:", kept, "scrubbed:", scrubbed, "no interpreter:", unstarted)
sys.exit(bad or kept != 2.5 or scrubbed != ("password=<redacted>", None) or unstarted != (None, ns["UNSCRUBBED"]))
PY
[[ $rc == 0 ]] || fail "evidence.sh's time limit and a scrub that cannot start: $(tr '\n' ';' <"$tmp/out" | cut -c1-400)"
MAGNUM_SCRUB_TIMEOUT=nan MAGNUM_DB=$ev/magnum.db MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb \
    MAGNUM_FACTORY_TASKS=$ev/factory-tasks run "$scripts/evidence.sh" 2026-10-01T00:00:00Z "$ev/nanout"
[[ $rc == 0 ]] && grep -Fxq '> - 2026-10-11 10:12 mail <email> about it' "$ev/nanout/evidence.md" &&
    ! grep -Fq "(the factory's stage times" "$ev/nanout/evidence.md" ||
    fail "MAGNUM_SCRUB_TIMEOUT=nan scrubs the notes with the default limit (rc $rc): $(fsect 'Factory liaison notes' "$ev/nanout/evidence.md" | cut -c1-300)"
ok "evidence.sh takes a time limit only as a finite number above 0, and leaves out a note whose scrub cannot start"

# 29. R58: the value of a secret's key in quotes is masked as the Go scrub masks it: JSON, a single-quoted key, a TOML
#     key with an equals sign, a header name that ends in a key word, an env-style name (DB_PASSWORD=, a key word after
#     an underscore, SECRET_KEY_BASE), a JSON value with an escaped quote, and a minified JSON over 2,000 characters
#     (shown as [...] by the cap). The key and the user stay, and so does a key that only holds a key word.
! grep -Eq 'R58-JSON-PW|R58-API-KEY|R58 SECRET|R58-TOML-TOKEN|R58-HEADER-KEY|R58-LONG-PW|R58-ENV-|R58-RAILS-|R58-ESC-' "$f_md" ||
    fail "the value under a quoted key or an env-style name is masked: $(grep -Eo '.{0,60}R58[- ](JSON|API|SECRET|TOML|HEADER|LONG|ENV|RAILS|ESC).{0,20}' "$f_md" | tr '\n' ';')"
tsect 22 | grep -Fxq '> - {"password":<redacted>,"user":"alice"}' &&
    tsect 22 | grep -Fxq "> - \"api_key\": <redacted> and 'secret': <redacted>" &&
    tsect 22 | grep -Fxq '> - "token" = <redacted>,"n":1 and {"X-Api-Key":<redacted>}' &&
    [[ $(tsect 22 | grep -Fxc '> - {"password":<redacted>,"user":"alice"}') == 2 ]] ||
    fail "the keys under quotes stay and their values are masked: $(tsect 22 | cut -c1-120 | tr '\n' ';')"
tsect 22 | grep -Fxq '> - DB_PASSWORD=<redacted>' && tsect 22 | grep -Fxq '> - export GITHUB_TOKEN: <redacted> and MAX_TOKENS=4096' &&
    tsect 22 | grep -Fxq '> - {"DB_PASSWORD":<redacted>,"DB_HOST":"db"}' &&
    tsect 22 | grep -Fxq '> - SECRET_KEY_BASE=<redacted> RAILS_MASTER_KEY: <redacted> {"signing_key":<redacted>,"encryption_key":<redacted>}' &&
    tsect 22 | grep -Fxq '> - DB_PASSWORD_FILE=/run/secrets/db API_KEY_ID=key-17' ||
    fail "the env-style names stay and their values are masked, and MAX_TOKENS stays: $(tsect 22 | cut -c1-120 | tr '\n' ';')"
tsect 22 | grep -Fxq '> - {"password_hint":"R58-HINT-KEPT","tokens_used":3}' && tsect 22 | grep -Fxq '> - [...]' ||
    fail "a key that only holds a key word is kept, and a long minified JSON shows as [...]: $(tsect 22 | cut -c1-120 | tr '\n' ';')"
ok "evidence.sh masks the value under a quoted secret key and an env-style name, also in a minified JSON over 2,000 characters"

# 30. R60: the password in a URL, the user of an http URL, an all-caps name that ends in a key word, an npm token and the
#     password of curl -u and mysql -p are masked as the Go scrub masks them, and the flag, direction, port, user and
#     group, and verdict of a test stay. A line of 60,000 curl words, where Python's regex engine would search each
#     word's line to its end again, is scrubbed in the time of the run, and its note is not left out.
! grep -Eq 'R60-URL-PW|R60-REDIS-PW|R60DSNKEY|R60-PGPW|R60-REDISPASS|R60-MYSQLPWD|R60-CURL-PW|R60-MYSQL-PW|npm_aB3' "$f_md" ||
    fail "the R60 secrets are masked: $(grep -Eo '.{0,40}(R60|npm_aB3).{0,20}' "$f_md" | tr '\n' ';')"
tsect 23 | grep -Fxq '> - DATABASE_URL=postgres://app:<redacted>@db/app and redis://:<redacted>@cache:6379' &&
    tsect 23 | grep -Fxq '> - sentry https://<redacted>@<host>/2 and ssh://<email>/org/repo' ||
    fail "the password in a URL and a DSN's key are masked, and the host after them: $(tsect 23 | cut -c1-120 | tr '\n' ';')"
tsect 23 | grep -Fxq '> - PGPASSWORD=<redacted> psql REDISPASS: <redacted> MYSQL_PWD=<redacted>' &&
    tsect 23 | grep -Fxq '> - published with <redacted>' ||
    fail "the joined env names and the npm token are masked: $(tsect 23 | cut -c1-120 | tr '\n' ';')"
tsect 23 | grep -Fxq '> - curl -sS -u admin:<redacted> https://<host>/x && docker run -u 1000:1000 img' &&
    tsect 23 | grep -Fxq '> - mysql -u root -p<redacted> app; ssh -p 22 h; docker run -p 8080:80 nginx' ||
    fail "curl -u and mysql -p are masked, and the other tools' -u and -p stay: $(tsect 23 | cut -c1-120 | tr '\n' ';')"
tsect 23 | grep -Fxq '> - BYPASS=1 COMPASS_URL=http://x OLDPWD=/home/runner --- PASS: TestX (0.00s)' &&
    tsect 23 | grep -q '^> - curl curl curl ' && ! tsect 23 | grep -Fq 'took too long to scrub' ||
    fail "the names that are no secret stay, and the long line of curl words is scrubbed: $(tsect 23 | cut -c1-120 | tr '\n' ';')"
ok "evidence.sh masks a password in a URL, a joined env name, an npm token and a command line's password, in linear time"

# 31. Crashes: evidence.sh groups the crash reports since the since of a process that ran in a pane, that an agent CLI or
#     a shell started, or of magnum's own binaries. A group is one app, signal and set of top frames (the kernel's,
#     pthread's and libc's skipped), with the roles at work then from the review registry, the factory's agents store, a
#     local review round and an eval replay: each role with how many of the group's crashes its runs cover, roles with
#     the same count together and none cut, and a crash that codex started counted only for runs of codex (a session's
#     agent kind, or the CLI a shell role's line runs). A registry with no sessions table still reads. It leaves out
#     other processes, a report older than the since, one
#     that is no crash and one it cannot read. It shows nothing of a report beyond its app, signal, frames and times. It
#     counts launchd's sandbox denials by requestor from a log show cut at a day and at a time limit. On Linux it lists
#     coredumpctl's core dumps, or says it read none. Every report is synthetic: a header JSON line and a body JSON
#     line, with placeholder paths.
cr=$tmp/crash
mkdir -p "$cr/reports/Retired" "$cr/tasks/7/local-review/1-local-abc" "$cr/eval/20261207-120000/cases/miss-1"
# ips <file> <proc> <parent> <responsible> <capture time> <signal> <frames JSON>: a crash report as macOS writes it, the
# frames' images by index (0 libsystem_kernel, 1 libsystem_pthread, 2 libsystem_c, 3 HIServices, 4 an app framework),
# with a path, an argument and an environment value that must never show.
ips() {
    printf '{"app_name":"%s","timestamp":"%s","bug_type":"309","name":"%s"}\n' "$2" "$5" "$2" >"$1"
    printf '{"procName":"%s","procPath":"/Users/alice/SECRET-PATH/%s","parentProc":"%s","responsibleProc":"%s","captureTime":"%s","coalitionName":"com.example.job","termination":{"namespace":"SIGNAL","indicator":"Killed: 9","details":["SECRET-DETAIL"]},"exception":{"type":"EXC_CRASH","signal":"%s"},"asi":{"Example":["SECRET-ASI TOKEN=hunter2"]},"faultingThread":0,"threads":[{"triggered":true,"frames":%s}],"usedImages":[{"name":"libsystem_kernel.dylib","path":"/usr/lib/system/libsystem_kernel.dylib"},{"name":"libsystem_pthread.dylib"},{"name":"libsystem_c.dylib"},{"name":"HIServices"},{"name":"Example Framework","path":"/Users/alice/SECRET-PATH/Example Framework"}]}\n' \
        "$2" "$2" "$3" "$4" "$5" "$6" "$7" >>"$1"
}
abort='[{"imageIndex":0,"symbol":"__pthread_kill"},{"imageIndex":1,"symbol":"pthread_kill"},{"imageIndex":2,"symbol":"abort"},{"imageIndex":3,"symbol":"_RegisterApplication"},{"imageIndex":3,"symbol":"GetCurrentProcess"},{"imageIndex":4,"symbol":"ChromeMain"},{"imageIndex":4}]'
trap5='[{"imageIndex":4},{"imageIndex":4,"symbol":"XRE_main"}]'
# Two Chrome aborts in a codex-review run (one started by codex, one whose parent exited before the report, in a pane), a
# Firefox trap in the Retired folder in an eval replay's, a local review round's and a factory writer's runs, and
# magnum's own binary killed outside any run. Left out: a mail app no pane or agent started, a report older than the
# since, a report that is no crash (a header line alone), one that is no JSON and a .crash file.
ips "$cr/reports/Google Chrome-2026-12-07-120639.ips" 'Google Chrome' codex herdr-core '2026-12-07 12:06:39.7683 +0200' SIGABRT "$abort"
ips "$cr/reports/Google Chrome-2026-12-07-121500.ips" 'Google Chrome' 'Exited process' herdr-core '2026-12-07 12:15:00.1200 +0200' SIGABRT "$abort"
ips "$cr/reports/Retired/firefox-2026-12-07-130000.ips" firefox codex iTerm2 '2026-12-07 13:00:00.0000 +0000' SIGTRAP "$trap5"
ips "$cr/reports/magnum-2026-12-08-090000.ips" magnum launchd '' '2026-12-08 09:00:00.0000 +0000' 'SIGKILL (Code Signature Invalid)' "$trap5"
ips "$cr/reports/Mail-2026-12-07-120000.ips" Mail launchd Mail '2026-12-07 12:00:00.0000 +0000' SIGSEGV "$abort"
ips "$cr/reports/old-2026-11-01-000000.ips" 'Google Chrome' codex herdr-core '2026-11-01 00:00:00.0000 +0000' SIGABRT "$abort"
TZ=UTC touch -t 202611010000 "$cr/reports/old-2026-11-01-000000.ips"
echo '{"bug_type":"288","name":"stacks"}' >"$cr/reports/stacks-2026-12-07.ips"
echo 'not json SECRET-PATH' >"$cr/reports/broken-2026-12-07.ips"
echo 'Process: SECRET-PATH' >"$cr/reports/legacy-2026-12-07.crash"
# The registries: a copy of the review registry with a codex-review run (a shell session whose line runs codex through
# db-lock) on example/app#2 from 10:00 to 10:20, a claude-review run (a claude session) that ended before the first
# crash and one from 10:05 to 10:25 beside the codex-review run, the columns the crash section reads added. The
# factory's agents store has a writer of task 4 (a codex session) at work without an end. Then a local review round of
# task 7 with a codex-review run, and an eval replay with a claude-review run and no sessions table.
cp "$ev/magnum.db" "$cr/magnum.db"
sqlite3 "$cr/magnum.db" <<'SQL'
alter table runs add column verified_at text;
alter table runs add column session_id integer;
alter table prs add column url text;
create table sessions (id integer primary key, agent_kind text);
insert into sessions values (1, 'shell'), (2, 'claude');
insert into runs (id, pr_id, round, role, kind, state, created_at, submitted_at, ended_at, session_id, prompt_text) values
  ('cx1', 2, 3, 'codex-review', 'rereview', 'ended', '2026-12-07T09:59:50Z', '2026-12-07T10:00:00Z', '2026-12-07T10:20:00.123456789Z', 1,
   'printf ''\033]0;%s\007'' ''PR #2 codex-review - app''; set -o pipefail; { printf ''<!-- magnum:run=cx1 -->\n''; magnum db-lock --role codex-review --run cx1 -- codex review --base origin/main; } | tee /r/codex-review.md'),
  ('cl1', 2, 3, 'claude-review', 'rereview', 'ended', '2026-12-07T09:00:00Z', '2026-12-07T09:00:05Z', '2026-12-07T09:30:00Z', 2, 'Review it.'),
  ('cl2', 2, 4, 'claude-review', 'rereview', 'ended', '2026-12-07T10:04:50Z', '2026-12-07T10:05:00Z', '2026-12-07T10:25:00Z', 2, 'Run codex review.');
SQL
for f in "$cr/agents.db" "$cr/tasks/7/local-review/1-local-abc/magnum.db" "$cr/eval/20261207-120000/cases/miss-1/magnum.db"; do
    sqlite3 "$f" <<'SQL'
create table repos (id integer primary key, owner text, name text);
create table prs (id integer primary key, repo_id integer, number integer, url text);
create table runs (id text primary key, pr_id integer, round integer, role text, kind text, outcome text, report_path text,
  created_at text, submitted_at text, ended_at text, verified_at text, session_id integer, prompt_text text not null default '');
insert into repos values (1, 'factory', 'app');
insert into prs values (1, 1, 4, 'https://example.com/task/4');
SQL
done
sqlite3 "$cr/agents.db" "create table sessions (id integer primary key, agent_kind text); insert into sessions values (1, 'codex');
  insert into runs (id, pr_id, round, role, kind, created_at, submitted_at, session_id) values
  ('w4', 1, 1, 'fx-writer', 'initial', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 1);"
sqlite3 "$cr/tasks/7/local-review/1-local-abc/magnum.db" "create table sessions (id integer primary key, agent_kind text);
  insert into sessions values (1, 'shell');
  insert into runs (id, pr_id, round, role, kind, created_at, submitted_at, ended_at, session_id, prompt_text) values ('l7', 1, 1,
  'codex-review', 'initial', '2026-12-07T12:50:00Z', '2026-12-07T12:50:01Z', '2026-12-07T13:10:00Z', 1, 'set -o pipefail; codex review --base main');"
sqlite3 "$cr/eval/20261207-120000/cases/miss-1/magnum.db" "insert into runs (id, pr_id, round, role, kind, created_at, submitted_at,
  ended_at) values ('e1', 1, 1, 'claude-review', 'initial', '2026-12-07T12:55:00Z', '2026-12-07T12:55:01Z', '2026-12-07T13:05:00Z');"
cat >"$cr/log-show.txt" <<'LOG'
Timestamp               Ty Process[PID:TID]
2026-12-08 16:03:23.566 Df launchd[1:418b593] [gui/501 [100021]:] denied lookup: name = com.apple.logd, flags = 0x9, requestor = zsh[4711], error = 159: Sandbox restriction
2026-12-08 16:03:24.100 Df launchd[1:418b593] [gui/501 [100021]:] denied lookup: name = com.apple.logd, flags = 0x9, requestor = zsh[4712], error = 159: Sandbox restriction
2026-12-08 16:05:00.000 Df launchd[1:418b593] [gui/501 [100021]:] denied lookup: name = com.apple.windowserver.active, flags = 0x9, requestor = Google Chrome[4800], error = 159: Sandbox restriction
2026-12-08 16:06:00.000 Df launchd[1:418b593] [gui/501 [100021]:] service started: name = com.example.other
LOG
crash_env=(MAGNUM_DB="$cr/magnum.db" MAGNUM_REVIEWS="$ev/reviews" MAGNUM_FACTORY_DB="$cr/none.db" MAGNUM_FACTORY_AGENTS_DB="$cr/agents.db"
    MAGNUM_FACTORY_TASKS="$cr/tasks" MAGNUM_EVAL_DIR="$cr/eval" MAGNUM_CRASH_DIRS="$cr/reports:$cr/no-such-folder" MAGNUM_CRASH_OS=Darwin)
run env "${crash_env[@]}" FAKE_LOG_SHOW="$cr/log-show.txt" FAKE_LOG_ARGS="$cr/log-args" "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$cr/out"
c_md=$cr/out/evidence.md
[[ $rc == 0 ]] || fail "evidence.sh runs with crash reports (rc $rc)"
csect() { sed -n '/^## Crashes/,/^## /p' "$1"; }
csect "$c_md" | grep -Fxq '| Google Chrome | SIGABRT | _RegisterApplication < GetCurrentProcess < ChromeMain | agent, pane | Exited process 1, codex 1 | - | 2 | 2026-12-07 10:06 | 2026-12-07 10:15 | 2 | 2/2: codex-review. 1/2: claude-review |' ||
    fail "two Chrome aborts are one group: codex started the first, so only codex-review covers it, and the claude-review run beside it covers the second alone: $(csect "$c_md" | tr '\n' ';' | cut -c1-900)"
csect "$c_md" | grep -Fxq '| firefox | SIGTRAP | Example Framework < XRE_main | agent | codex 1 | - | 1 | 2026-12-07 13:00 | 2026-12-07 13:00 | 1 | 1/1: codex-review (local review), fx-writer |' ||
    fail "a crash in the Retired folder is read, two codex roles of a local review round and the factory that cover it are tied, and the eval replay's claude-review run is not counted for a crash codex started: $(csect "$c_md" | tr '\n' ';' | cut -c1-900)"
csect "$c_md" | grep -Fxq '| magnum | SIGKILL (Code Signature Invalid) | Example Framework < XRE_main | magnum | launchd 1 | Killed: 9, com.example.job 1 | 1 | 2026-12-08 09:00 | 2026-12-08 09:00 | 0 | - |' ||
    fail "magnum's own crash is kept, in no run, with its parent, what ended it and its launchd job: $(csect "$c_md" | tr '\n' ';' | cut -c1-900)"
csect "$c_md" | grep -Fxq '7 reports read: 4 kept, 1 of other processes left out, 1 no crash, 0 from before the since, 1 unreadable.' &&
    csect "$c_md" | grep -Fq 'Runs read from 4 registries: the review registry, the factory'"'"'s agents store, and the local review rounds (1) and eval replays (1) written since' &&
    ! csect "$c_md" | grep -Eq '^\| (Mail|Google Chrome .*2026-11-01)' ||
    fail "the counts say what was kept and what was left out, and the mail app and the old report are not listed: $(csect "$c_md" | tr '\n' ';' | cut -c1-900)"
! grep -Eq 'SECRET|hunter2|/Users/alice|__pthread_kill|pthread_kill|abort <' "$c_md" ||
    fail "a crash shows nothing beyond its app, signal, frames and times: $(grep -Eo '.{0,40}(SECRET|hunter2|/Users/alice|pthread_kill|abort <).{0,20}' "$c_md" | head -3 | tr '\n' ';')"
ok "evidence.sh groups the crashes of panes, agents and magnum by app, signal and top frames, with the parent process, magnum's own with what ended it and its job, the roles at work then and a crash an agent CLI started counted only for its runs"
csect "$c_md" | grep -Fxq '| zsh | com.apple.logd | 2 | 2026-12-08 16:03 |' &&
    csect "$c_md" | grep -Fxq '| Google Chrome | com.apple.windowserver.active | 1 | 2026-12-08 16:05 |' &&
    csect "$c_md" | grep -Fxq '3 denials of 2 requestor and service pairs.' && ! csect "$c_md" | grep -Fq 'com.example.other' &&
    [[ $(tr '\n' ' ' <"$cr/log-args") == "show --last 1440m --timezone UTC --style compact --predicate process == \"launchd\" AND eventMessage CONTAINS \"Sandbox restriction\" " ]] ||
    fail "launchd's sandbox denials are counted by requestor and service from a day of log show: $(tr '\n' ' ' <"$cr/log-args"); $(csect "$c_md" | tail -12 | tr '\n' ';')"
ok "evidence.sh counts launchd's sandbox denials by requestor and service, from a log show cut at a day"
start=$SECONDS
run env "${crash_env[@]}" FAKE_LOG_SLEEP=30 MAGNUM_CRASH_LOG_TIMEOUT=0.5 "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$cr/slow"
[[ $rc == 0 && $((SECONDS - start)) -lt 20 ]] && grep -Fxq '(log show took over 0.5 s: the denials are left out)' "$cr/slow/evidence.md" &&
    grep -q '^| Google Chrome | SIGABRT ' "$cr/slow/evidence.md" ||
    fail "a log show past the time limit is cut and its denials left out, the crashes kept (rc $rc, $((SECONDS - start))s): $(csect "$cr/slow/evidence.md" | tail -5 | tr '\n' ';')"
ok "evidence.sh cuts a log show past its time limit and says the denials are left out"
# Linux: coredumpctl's core dumps since the since, by program and signal, the second one in the claude-review run, and
# no log show. Without coredumpctl, a line says that no crash report was read.
mkdir -p "$cr/linux-bin"
cat >"$cr/linux-bin/coredumpctl" <<'EOF'
#!/bin/sh
printf '%s\n' "$@" >"$FAKE_COREDUMP_ARGS"
echo '[{"time":1796634000000000,"pid":101,"uid":1000,"gid":1000,"sig":11,"corefile":"present","exe":"/home/alice/SECRET-PATH/app-server","size":1},
 {"time":1796634600000000,"pid":102,"uid":1000,"gid":1000,"sig":11,"corefile":"present","exe":"/home/alice/SECRET-PATH/app-server","size":1},
 {"time":1795536000000000,"pid":103,"uid":1000,"gid":1000,"sig":6,"corefile":"none","exe":"/usr/bin/old","size":1}]'
EOF
chmod +x "$cr/linux-bin/coredumpctl"
crash_env[${#crash_env[@]} - 1]=MAGNUM_CRASH_OS=Linux
run env MAGNUM_CRASH_COREDUMPCTL="$cr/linux-bin/coredumpctl" "${crash_env[@]}" FAKE_COREDUMP_ARGS="$cr/coredump-args" \
    FAKE_LOG_ARGS="$cr/linux-log-args" "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$cr/linux"
[[ $rc == 0 ]] && csect "$cr/linux/evidence.md" | grep -Fxq '| app-server | SIGSEGV | - | core dump | - | - | 2 | 2026-12-07 09:00 | 2026-12-07 09:10 | 1 | 1/2: claude-review |' &&
    ! grep -Eq 'SECRET|/home/alice|^\| old ' "$cr/linux/evidence.md" && [[ ! -e $cr/linux-log-args ]] &&
    [[ $(tr '\n' ' ' <"$cr/coredump-args") == "--no-pager --json=short list --since 2026-12-01 00:00:00 UTC " ]] ||
    fail "on Linux the core dumps since the since are grouped by program and signal (rc $rc): $(cat "$cr/coredump-args" 2>/dev/null | tr '\n' ' '); $(csect "$cr/linux/evidence.md" | tr '\n' ';' | cut -c1-600)"
run env "${crash_env[@]}" "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$cr/linux-none"
[[ $rc == 0 ]] && grep -Fxq '(crash reports were not read: this machine runs Linux and coredumpctl is not on PATH)' "$cr/linux-none/evidence.md" ||
    fail "on Linux without coredumpctl evidence.sh says it read no crash report (rc $rc): $(csect "$cr/linux-none/evidence.md" | tr '\n' ';')"
ok "evidence.sh lists coredumpctl's core dumps on Linux, and says it read none without coredumpctl"
# 32. The scripts run on macOS and on Linux (the server move), whose coreutils are BSD's on the one and GNU's or uutils'
#     on the other: no script (selftest.sh aside, which names the flags) nor the skill's prose uses a flag of date, touch
#     or stat that only one of them reads or that they read otherwise: BSD's date -j, -v and -r and stat -f, GNU's date
#     -d and stat -c, long options and sed -i. Python reads and writes the times.
bsd='(^|[^[:alnum:]_-])(date([[:space:]]+-[[:alnum:]]+)*[[:space:]]+-[[:alnum:]]*[jvr]|touch[[:space:]]+-t|stat[[:space:]]+-f)'
gnu='(^|[^[:alnum:]_-])((date|stat|touch)([[:space:]]+-[[:alnum:]]+)*[[:space:]]+(--[[:alnum:]]|-[[:alnum:]]*[dc])|sed[[:space:]]+(-[[:alnum:]]+[[:space:]]+)*-[[:alnum:]]*i)'
skill=$here/..
for f in "$here"/*.sh "$skill"/*.md; do
    [[ $(basename "$f") != selftest.sh ]] || continue
    for flavour in bsd gnu; do
        hit=$(grep -nE "${!flavour}" "$f" | grep -vE '^[0-9]+:[[:space:]]*#' || true)
        [[ -z $hit ]] || fail "$(basename "$f") uses a flag of date, touch, stat or sed that only one coreutils reads ($flavour): $(head -3 <<<"$hit" | tr '\n' ';')"
    done
done
printf 'x=$(date -u -v-3d +%%s)\nTZ=UTC touch -t 202601010000 f\nstat -f %%m f\n' | grep -cE "$bsd" | grep -qx 3 &&
    printf 'x=$(date -u -d "3 days ago" +%%s)\nstat -c %%Y f\ndate --iso-8601\nsed -i.bak s/a/b/ f\n' | grep -cE "$gnu" | grep -qx 4 ||
    fail "the check of one coreutils' flags finds date -v, touch -t, stat -f, date -d, stat -c, a long option and sed -i"
ok "no script nor the skill's prose uses a flag of date, touch, stat or sed that only BSD's or only GNU's coreutils read"
# Then evidence.sh and land.sh run with a fake date, stat and touch of each kind first on PATH: each refuses the flags
# only the other kind reads, or that the two read otherwise (date -r, stat -f and -t), records the refusal, and runs
# the real program otherwise. Both kinds give the same evidence and the same landing.
for tool in date stat touch; do real=$(command -v "$tool") && eval "real_$tool=\$real" || fail "no $tool on PATH"; done
for flavour in bsd gnu; do
    mkdir -p "$tmp/flavour/$flavour"
    for tool in date stat touch; do
        case $flavour:$tool in
        bsd:date) refused=dIr long=refuse ;;
        bsd:stat) refused=cft long=refuse ;;
        bsd:touch) refused=d long=refuse ;;
        gnu:date) refused=jvfr long=read ;;
        gnu:stat) refused=xft long=read ;;
        gnu:touch) refused=A long=read ;;
        esac
        real_var=real_$tool
        cat >"$tmp/flavour/$flavour/$tool" <<EOF
#!/bin/sh
# $tool as $flavour's coreutils read it: a flag only the other kind reads is refused (exit 64), the rest runs $tool.
for a in "\$@"; do
    case \$a in
    --) break ;;
    --*) [ $long = read ] || { echo "$flavour $tool \$a" >>"\$FAKE_FLAVOUR_REFUSED"; exit 64; } ;;
    -[a-zA-Z]*)
        rest=\${a#-}
        while [ -n "\$rest" ]; do
            c=\${rest%"\${rest#?}"}
            rest=\${rest#?}
            case $refused in *"\$c"*) echo "$flavour $tool -\$c" >>"\$FAKE_FLAVOUR_REFUSED"; exit 64 ;; esac
        done ;;
    esac
done
exec ${!real_var} "\$@"
EOF
        chmod +x "$tmp/flavour/$flavour/$tool"
    done
    refusals=$tmp/flavour/$flavour.refused
    : >"$refusals"
    TZ=America/New_York PATH=$tmp/flavour/$flavour:$PATH FAKE_FLAVOUR_REFUSED=$refusals MAGNUM_DB=$ev/magnum.db \
        MAGNUM_REVIEWS=$ev/reviews MAGNUM_FACTORY_DB=$fdb MAGNUM_FACTORY_TASKS=$ev/factory-tasks \
        run "$scripts/evidence.sh" --factory-since 2026-10-11T02:00:00Z 2026-10-11T02:00:00Z "$ev/$flavour-out"
    [[ $rc == 0 && ! -s $refusals ]] && grep -Fq '`magnum stats --since 2026-10-10 --json`' "$ev/$flavour-out/evidence.md" &&
        grep -Fq '`magnum factory stats --since 2026-10-10 --markdown`' "$ev/$flavour-out/evidence.md" ||
        fail "evidence.sh with $flavour's date, stat and touch (rc $rc): refused $(tr '\n' ';' <"$refusals")"
    commit_on "flavour-$flavour" "branch for $flavour" "$flavour.txt=$flavour"
    PATH=$tmp/flavour/$flavour:$PATH FAKE_FLAVOUR_REFUSED=$refusals run "$scripts/land.sh" "flavour-$flavour"
    [[ $rc == 0 && ! -s $refusals && -f $flavour.txt && $(git rev-parse origin/master) == $(git rev-parse HEAD) ]] ||
        fail "land.sh with $flavour's date, stat and touch (rc $rc): refused $(tr '\n' ';' <"$refusals")"
done
for f in reports.txt factory-reports.txt; do
    [[ -s $ev/bsd-out/$f ]] && cmp -s "$ev/bsd-out/$f" "$ev/gnu-out/$f" || fail "evidence.sh's $f differs between BSD's and GNU's coreutils"
done
printf '#!/bin/sh\ndate -j -f %%s 0 +%%Y\n' >"$tmp/flavour/probe"
chmod +x "$tmp/flavour/probe"
: >"$tmp/flavour/gnu.refused"
PATH=$tmp/flavour/gnu:$PATH FAKE_FLAVOUR_REFUSED=$tmp/flavour/gnu.refused run "$tmp/flavour/probe"
[[ $rc == 64 ]] && grep -Fxq 'gnu date -j' "$tmp/flavour/gnu.refused" || fail "GNU's fake date refuses BSD's -j (rc $rc)"
ok "evidence.sh and land.sh give the same evidence and landing with BSD's date, stat and touch as with GNU's"

# 33. evidence.sh's skills and subagents of the Claude agents: per role, from the transcripts of the Claude sessions the
#     review registry and the factory's agents store started since the since, the skills they loaded (a star where
#     magnum's prompts, skills or default config name one) and their subagent calls by model; a Codex session, one
#     started before the since, one without a transcript and a registry without the columns are left out, and no
#     prompt text, path or session id is printed. A resumed session's second row reads its transcript once, and a
#     skill whose name is only a word of magnum's prose (a fix "loop") gets no star.
sk=$tmp/skills
mkdir -p "$sk/projects/-w-review1" "$sk/projects/-w-factory-1" "$sk/projects/-w-review2"
cp "$ev/magnum.db" "$sk/magnum.db"
sqlite3 "$sk/magnum.db" "create table sessions (id integer primary key, role text, agent_kind text, session_id text, cwd text,
  env_json text not null default '{}', started_at text);
  insert into sessions (role, agent_kind, session_id, cwd, started_at) values
  ('claude-simplify', 'claude', 'aaaaaaaa-0001', '/w/review1', '2026-12-08T10:00:00Z'),
  ('claude-simplify', 'claude', 'aaaaaaaa-0002', '/w/review1', '2026-12-08T11:00:00Z'),
  ('claude-simplify', 'claude', 'aaaaaaaa-0001', '/w/review1', '2026-12-08T10:30:00Z'),
  ('claude-review', 'claude', 'aaaaaaaa-0003', '/w/review2', '2026-12-08T12:00:00Z'),
  ('claude-review', 'claude', 'aaaaaaaa-0004', '/w/review2', '2026-12-08T12:30:00Z'),
  ('claude-review', 'claude', 'aaaaaaaa-0005', '/w/review2', '2026-11-01T12:00:00Z'),
  ('codex-judge', 'codex', 'aaaaaaaa-0006', '/w/review2', '2026-12-08T13:00:00Z');"
sqlite3 "$sk/agents.db" "create table sessions (id integer primary key, role text, agent_kind text, session_id text, cwd text,
  started_at text); insert into sessions (role, agent_kind, session_id, cwd, started_at) values
  ('fx-fixer', 'claude', 'bbbbbbbb-0001', '/w/factory.1', '2026-12-09T09:00:00Z');"
tool() { printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"%s","input":%s}]}}\n' "$1" "$2"; }
{
    printf '{"type":"user","message":{"role":"user","content":"SECRET-PROMPT-TEXT review this"}}\n'
    tool Skill '{"skill":"delegate-cheaply"}'
    tool Skill '{"skill":"delegate-cheaply"}'
    tool Agent '{"model":"sonnet","prompt":"SECRET-PROMPT-TEXT"}'
    tool Agent '{"model":"sonnet"}'
    tool Task '{"description":"x"}'
} >"$sk/projects/-w-review1/aaaaaaaa-0001.jsonl"
{ tool Skill '{"skill":"delegate-cheaply"}'; tool Skill '{"skill":"status-block"}'; tool Agent '{"model":"sonnet"}'; } \
    >"$sk/projects/-w-review1/aaaaaaaa-0002.jsonl"
{ tool Skill '{"skill":"loop"}'; tool Skill '{"skill":"code-review"}'; printf 'not json\n'; } >"$sk/projects/-w-review2/aaaaaaaa-0003.jsonl"
tool Skill '{"skill":"team:qa"}' >"$sk/projects/-w-factory-1/bbbbbbbb-0001.jsonl"
tool Skill '{"skill":"status-block"}' >"$sk/projects/-w-review2/aaaaaaaa-0005.jsonl"
# magnum names code-review in a prompt of the throwaway repository, which the script's checkout is; the file goes after.
mkdir -p "$repo/prompts"
printf 'Run /code-review on the diff. When the fix loop ends, stop.\n' >"$repo/prompts/claude-review.md"
skill_env=(MAGNUM_DB="$sk/magnum.db" MAGNUM_REVIEWS="$ev/reviews" MAGNUM_FACTORY_DB="$sk/none.db" MAGNUM_FACTORY_AGENTS_DB="$sk/agents.db"
    MAGNUM_FACTORY_TASKS="$sk/tasks" MAGNUM_CLAUDE_PROJECTS="$sk/projects")
ssect() { sed -n '/^## Skills and subagents of the Claude agents$/,/^## /p' "$1"; }
run env "${skill_env[@]}" "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$sk/out"
got=$(ssect "$sk/out/evidence.md")
rows_ok=1
for row in '| claude-simplify | 2 | delegate-cheaply 2, status-block 1 | sonnet 3, the session'"'"'s 1 (2) |' \
    '| claude-review | 1 | code-review* 1, loop 1 | - |' '| fx-fixer | 1 | team:qa 1 | - |'; do
    grep -Fxq -- "$row" <<<"$got" || rows_ok=0
done
[[ $rc == 0 && $rows_ok == 1 && $(grep -c '^| ' <<<"$got") == 4 ]] &&
    grep -Fxq '4 sessions read, 1 whose transcript was not found (another CLAUDE_CONFIG_DIR, or deleted).' <<<"$got" &&
    ! grep -q 'codex-judge\|SECRET-PROMPT-TEXT\|aaaaaaaa\|bbbbbbbb\|/w/' <<<"$got" ||
    fail "evidence.sh lists the Claude agents' skills and subagents per role (rc $rc): $(tr '\n' ';' <<<"$got" | cut -c1-900)"
# A registry without a sessions table and one whose sessions table lacks the columns leave the section empty but there.
sqlite3 "$sk/bare.db" "create table sessions (id integer primary key, agent_kind text); insert into sessions values (1, 'claude');"
run env "${skill_env[@]}" MAGNUM_DB="$ev/magnum.db" MAGNUM_FACTORY_AGENTS_DB="$sk/bare.db" "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$sk/bare"
[[ $rc == 0 ]] && ssect "$sk/bare/evidence.md" | grep -Fxq 'No Claude session started in the window.' ||
    fail "evidence.sh says no Claude session started when no registry has the columns (rc $rc): $(ssect "$sk/bare/evidence.md" | tr '\n' ';')"
rm "$repo/prompts/claude-review.md"
rmdir "$repo/prompts"
ok "evidence.sh lists the skills the Claude agents loaded and their subagents by model, per role, with no prompt, path or id"

# 34. The answered threads: a PR whose fix cycle keeps a copy of its threads file in a folder of its own
#     (factory-fix/fix/<n>/<sha>) is listed once, from the file written last, though the copy's folder is the newer one. A
#     reply that starts with an agent's tag is "agent" (a truncated one too), one that starts "(a)" is a person's. The
#     order column holds the classes of the replies that are not magnum's. A fix stands when its author's last reply
#     answers another person, and not when magnum rebutted it or that reply takes it back. The factory's seen note is no answer, whoever's login it has.
th=$tmp/threads
mkdir -p "$th/reviews/example/app/5/aaaaaaaaaaaa" "$th/reviews/factory-fix/fix/9/bbbbbbbbbbbb"
python3 -I - "$th/reviews" <<'PY'
import json, os, sys
root = sys.argv[1]
SEEN = "**Fix loop:** seen, not fixed yet.\n\n<!-- magnum:reply run=seen-101 kind=ack -->"
def own(kind, body="Still open."):
    return {"author": "talkable", "own": True, "kind": kind, "body": body}
def by(author, cls, body, **more):
    return {"author": author, "class": cls, "body": body, **more}
def threads(line):
    replies = {
        1: [by("alice", "fixed", "(Claude) Fixed in 1a2b3c4."), own("rebuttal"), by("alice", "won't fix", "(Claude) Won't fix the rest.")],
        2: [by("alice", "fixed", "(Codex) Fixed in 1a2b3c4.")],
        3: [by("alice", "fixed", "(Cursor) Fixed in 1a2b3c4, and more", truncated=True)],
        4: [by("alice", "fixed", "Fixed in 1a2b3c4."), by("rev-ann", "other", "Is this needed there?"), by("alice", "other", "(a) No change is necessary there.")],
        5: [by("alice", "fixed", "Fixed in 1a2b3c4."), own("rebuttal"), by("rev-ann", "other", "Is this needed there?"),
            by("alice", "other", "No change is necessary there.")],
        6: [own("ack", SEEN)],
        7: [by("alice", "other", SEEN)],
        8: [by("alice", "fixed", "Fixed in 1a2b3c4."), by("rev-ann", "other", "Does the import still run?"),
            by("alice", "other", "I took the fix out again, it broke the import.")],
    }
    return [{"id": "T%d" % n, "url": "https://github.com/example/app/pull/5#discussion_r%d" % n, "finding": "**[P2] Finding %d**" % n,
             "location": "app/a.rb:%d" % (line + n), "replies": r} for n, r in replies.items()]
for sub, line, mtime in (("example/app/5/aaaaaaaaaaaa", 40, 2000), ("factory-fix/fix/9/bbbbbbbbbbbb", 10, 1000)):
    path = os.path.join(root, sub, "review-threads.json")
    with open(path, "w") as f:
        json.dump(threads(line), f)
    base = os.stat(path).st_mtime
    os.utime(path, (base - 5000 + mtime, base - 5000 + mtime))
    os.utime(os.path.join(root, sub), (base - mtime, base - mtime))
PY
run env MAGNUM_DB="$ev/magnum.db" MAGNUM_REVIEWS="$th/reviews" MAGNUM_FACTORY_DB="$th/none.db" \
    MAGNUM_FACTORY_TASKS="$th/tasks" "$scripts/evidence.sh" 1d "$th/out"
tsect() { sed -n "/^## Replies to magnum's threads/,/^## Rules applied/p" "$th/out/evidence.md"; }
[[ $rc == 0 && $(wc -l <"$th/out/reports.txt") -eq 2 ]] && tsect | grep -q '^6 answered threads, 2 without a reply\.' &&
    [[ $(tsect | grep -c '#discussion_r1 |') == 1 ]] && tsect | grep -q '| app/a.rb:41 |' && ! tsect | grep -q '| app/a.rb:11 |' ||
    fail "a PR with a fix-cycle folder is listed once, from the newest file (rc $rc): $(tsect | grep -E 'answered threads|discussion_r' | cut -c1-200 | tr '\n' ';')"
ok "evidence.sh lists the answered threads of a PR with a fix-cycle folder once, from the file written last"
tsect | grep -Fxq '| agent | 3 |' && tsect | grep -Fxq '| person | 3 |' && [[ $(tsect | sed -n '/^| last reply by/,/^$/p' | grep -c '^| ') == 3 ]] ||
    fail "a reply with an agent's tag is an agent's: $(tsect | sed -n '/^| last reply by/,/^$/p' | tr '\n' ';')"
ok "evidence.sh tells a reply an agent tagged from a person's"
tsect | grep -Fq "| won't fix | fixed > won't fix |  | 2/1 | agent, own, agent |" &&
    tsect | grep -Fq '| fixed | fixed > other > other |  | 3/0 | person |' &&
    tsect | grep -Fq '| other | fixed > other > other |  | 3/1 | person, own, person |' &&
    tsect | grep -Fq '| other | fixed > other > other |  | 3/0 | person |' ||
    fail "the classes in order: $(tsect | grep 'discussion_r' | cut -c1-120 | tr '\n' ';')"
ok "evidence.sh shows the classes of a thread's replies in order, and a fix stands when its author's last reply answers another person"

# 35. Environment values in transcripts: a fake variable of the environment, EXAMPLE_FAKE_API_KEY, in tool results of fake
#     transcripts. Per role and day the table names it with a class, a subagent's transcript counted for its session's
#     role, a session no registry holds apart, and the fake value is nowhere in evidence.md or the output. A variable whose
#     name is no secret's, a secret-looking name this environment does not hold (a fixture's text), a result before the
#     since and the agent's own command text are left out.
en=$tmp/envvals
mkdir -p "$en/projects/-w-review1/cccccccc-0001/subagents" "$en/projects/-w-own"
cp "$ev/magnum.db" "$en/magnum.db"
sqlite3 "$en/magnum.db" "create table sessions (id integer primary key, role text, agent_kind text, session_id text, cwd text,
  env_json text not null default '{}', started_at text);
  insert into sessions (role, agent_kind, session_id, cwd, env_json, started_at) values
  ('claude-review', 'claude', 'cccccccc-0001', '/w/review1', '{\"EXAMPLE_PANE_TOKEN\":\"\"}', '2026-11-20T10:00:00Z');"
python3 -I - "$en/projects" <<'PY'
import json, os, sys
root, value = sys.argv[1], "fakevalue" + "7f3a"
def result(at, text, blocks=False):
    return {"type": "user", "timestamp": at, "message": {"role": "user", "content": [
        {"type": "tool_result", "tool_use_id": "t", "content": [{"type": "text", "text": text}] if blocks else text}]}}
def write(path, *records):
    with open(os.path.join(root, path), "w") as f:
        f.write("not json EXAMPLE_FAKE_API_KEY=%s \"tool_result\"\n" % value)
        for r in records:
            f.write(json.dumps(r) + "\n")
write("-w-review1/cccccccc-0001.jsonl",
      result("2026-12-08T10:00:00.000Z", "HOME=/w\nEXAMPLE_FAKE_API_KEY=%s\nEXAMPLE_FAKE_PLAIN=%splain\n" % (value, value)),
      result("2026-12-08T11:00:00.000Z", "export EXAMPLE_FAKE_API_KEY=\"%s\"" % value, blocks=True),
      result("2026-12-08T12:00:00.000Z", "EXAMPLE_FAKE_API_KEY=<hidden>\nEXAMPLE_PANE_TOKEN="),
      result("2026-12-09T12:00:00.000Z", "EXAMPLE_FAKE_API_KEY=\nEXAMPLE_FAKE_API_KEY=***\nOTHER_FIXTURE_TOKEN=%s" % value),
      result("2026-12-09T13:00:00.000Z", "'EXAMPLE_PANE_TOKEN=\\nHOME=/w' EXAMPLE_FAKE_API_KEY=\\\"%s\\\"" % value),
      result("2026-11-30T12:00:00.000Z", "EXAMPLE_FAKE_API_KEY=%s" % value),
      {"type": "assistant", "timestamp": "2026-12-08T10:00:00.000Z", "message": {"role": "assistant", "content": [
          {"type": "tool_use", "name": "Bash", "input": {"command": "EXAMPLE_FAKE_API_KEY=%s tool_result" % value}}]}})
write("-w-review1/cccccccc-0001/subagents/agent-1.jsonl", result("2026-12-08T10:30:00.000Z", "x:3:EXAMPLE_FAKE_API_KEY=%s" % value))
write("-w-own/dddddddd-0001.jsonl", result("2026-12-08T10:30:00.000Z", "EXAMPLE_FAKE_API_KEY='%s'" % value))
PY
run env MAGNUM_DB="$en/magnum.db" MAGNUM_REVIEWS="$en/none" MAGNUM_FACTORY_DB="$en/none.db" MAGNUM_FACTORY_TASKS="$en/tasks" \
    MAGNUM_CLAUDE_PROJECTS="$en/projects" EXAMPLE_FAKE_API_KEY=set EXAMPLE_FAKE_PLAIN=set "$scripts/evidence.sh" 2026-12-01T00:00:00Z "$en/out"
got=$(sed -n '/^## Environment values in transcripts$/,/^## /p' "$en/out/evidence.md")
rows_ok=1
for row in '| claude-review | 2026-12-08 | EXAMPLE_FAKE_API_KEY | VALUE | 3 | 1 |' '| claude-review | 2026-12-08 | EXAMPLE_FAKE_API_KEY | masked | 1 | 1 |' \
    '| claude-review | 2026-12-08 | EXAMPLE_PANE_TOKEN | empty | 1 | 1 |' '| claude-review | 2026-12-09 | EXAMPLE_FAKE_API_KEY | masked | 1 | 1 |' \
    '| claude-review | 2026-12-09 | EXAMPLE_PANE_TOKEN | empty | 1 | 1 |' '| claude-review | 2026-12-09 | EXAMPLE_FAKE_API_KEY | VALUE | 1 | 1 |' \
    '| (in no registry) | 2026-12-08 | EXAMPLE_FAKE_API_KEY | VALUE | 1 | 1 |'; do
    grep -Fxq -- "$row" <<<"$got" || rows_ok=0
done
! grep -rqi 'fakevalue' "$en/out" "$tmp/out" || { : >"$tmp/out"; fail "the environment table shows a value"; }
[[ $rc == 0 && $rows_ok == 1 && $(grep -c '^| ' <<<"$got") == 8 ]] && ! grep -q 'OTHER_FIXTURE_TOKEN\|EXAMPLE_FAKE_PLAIN\|cccccccc\|/w' <<<"$got" ||
    fail "the environment values in transcripts per role and day (rc $rc): $(tr '\n' ';' <<<"$got" | cut -c1-900)"
ok "evidence.sh counts the tool results that show a secret-looking variable of the environment, by name and class, and shows no value"

# 33. server-evidence.sh and eval-at.sh from a machine without a daemon: a fake ssh that runs the command here, in the
#     server's home, and is down when FAKE_SSH_DOWN is set; rsync is real and goes through it. The server's home has the
#     registries, reports and tasks of 9 and 21, and a checkout of the throwaway repository.
srv=$tmp/srv
sdata=$srv/.local/share/magnum
mkdir -p "$sdata/factory" "$srv/.local/state/magnum/logs" "$srv/Projects" "$srv/Library/LaunchAgents" "$srv/tmp"
: >"$srv/Library/LaunchAgents/zhuravel.magnum.plist"
git clone -q "$repo" "$srv/Projects/magnum"
cp "$ev/magnum.db" "$sdata/magnum.db"
cp "$fdb" "$sdata/factory/factory.db"
cp "$ev/agents.db" "$sdata/factory/agents.db"
cp -R "$ev/reviews" "$sdata/reviews"
mkdir -p "$sdata/factory/tasks/7/visual"
echo "notes of task 7" >"$sdata/factory/tasks/7/notes.md"
echo "proof of task 7" >"$sdata/factory/tasks/7/handoff.md"
mkdir -p "$sdata/factory/tasks/7/qa/1/pages" "$sdata/factory/tasks/7/local-review/1" "$sdata/factory/tasks/7/local-review/2"
echo "{}" >"$sdata/factory/tasks/7/qa/1/pages/page.json"
for n in 1 2; do sqlite3 "$sdata/factory/tasks/7/local-review/$n/magnum.db" "create table t (x);"; done
echo "a round at work" >"$sdata/factory/tasks/7/local-review/2/magnum.db-wal"
echo pixels >"$sdata/factory/tasks/7/visual/page.png"
report=$sdata/reviews/example/app/1/abc123def456
echo pixels >"$report/screen.png"
echo secret-config >"$report/config.toml"
python3 -c 'import sys; open(sys.argv[1], "w").write("x" * (2 << 20) + "over")' "$report/huge.md"
ln -s /etc/hosts "$report/link.txt"
echo daemon-line >"$srv/.local/state/magnum/logs/daemon.log"
echo factory-line >"$srv/.local/state/magnum/logs/factory.log"
sqlite3 "$sdata/magnum.db" "create table if not exists kv (key text primary key, value text, updated_at text);"
ticked() {
    sqlite3 "$sdata/magnum.db" "delete from kv where key = 'daemon.last_tick';
        insert into kv (key, value) values ('daemon.last_tick', strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '$1'));"
}
ticked "-1 minutes"
cat >"$tmp/bin/ssh" <<'EOF'
#!/bin/bash
while [[ $1 == -* ]]; do [[ $1 == -o ]] && shift; shift; done
echo "$1" >>"$FAKE_SSH_HOSTS"
shift
[[ -z ${FAKE_SSH_DOWN:-} ]] || { echo "ssh: connect to host: Operation timed out" >&2; exit 255; }
[[ -z ${FAKE_SSH_BREAKS:-} || "$*" != *"$FAKE_SSH_BREAKS"* ]] || { echo "ssh: connection lost" >&2; exit 255; }
if [[ "$*" == *"rsync --server"* && -e $FAKE_SSH_ONCE ]]; then rm "$FAKE_SSH_ONCE"; echo "ssh: connection lost once" >&2; exit 255; fi
cd "$FAKE_SERVER" && exec env -u MAGNUM_DB -u MAGNUM_IMPROVE_RUN HOME="$FAKE_SERVER" TMPDIR="$FAKE_SERVER/tmp" bash -c "$*"
EOF
chmod +x "$tmp/bin/ssh"
export FAKE_SERVER=$srv FAKE_SSH_HOSTS=$tmp/ssh-hosts FAKE_SSH_ONCE=$tmp/ssh-once COPY_PAUSE=0
improve=$HOME/.local/share/magnum/improve
mirror=$improve/server
mkdir -p "$improve"
no_evidence() { [[ $rc == 1 && ! -e $1/evidence.md && ! -e $mirror/SNAPSHOT && -z $(ls -A "$srv/tmp") ]] && has "STOP" && has "never read instead"; }

# A registry on this machine is from before a move: it is never read, whatever is wrong with the server.
mkdir -p "$HOME/.local/share/magnum"
cp "$ev/magnum.db" "$HOME/.local/share/magnum/magnum.db"
: >"$FAKE_SSH_HOSTS"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se0"
no_evidence "$tmp/se0" && has "no server is named" && [[ ! -s $FAKE_SSH_HOSTS ]] || fail "server-evidence.sh stops when no server is named (rc $rc)"
echo "-oProxyCommand=x" >"$improve/server-host"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se0"
no_evidence "$tmp/se0" && has "is no SSH host" && [[ ! -s $FAKE_SSH_HOSTS ]] || fail "server-evidence.sh takes no option for a host (rc $rc)"
echo example-server >"$improve/server-host"
mkdir -p "$tmp/keep"
stage=$tmp/keep fresh=$tmp/keep FAKE_SSH_DOWN=1 run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se0"
[[ -d $tmp/keep ]] || fail "a variable of the caller's environment names a folder the cleanup removes"
no_evidence "$tmp/se0" && has "Operation timed out" || fail "server-evidence.sh stops when the server does not answer (rc $rc)"
ticked "-3 hours"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se0"
no_evidence "$tmp/se0" && has "last tick 180 minutes ago" || fail "server-evidence.sh stops at a server whose daemon stands still (rc $rc)"
ticked "-1 minutes"
run "$scripts/server-evidence.sh" yesterday "$tmp/se0"
[[ $rc == 2 && ! -e $tmp/se0/evidence.md && -z $(ls -A "$srv/tmp") ]] && has "is not a since" ||
    fail "server-evidence.sh refuses what evidence.sh does (rc $rc)"
ok "server-evidence.sh stops, reads no registry of this machine and leaves nothing on the server when the server is not named, not there or not live"

: >"$FAKE_SSH_ONCE" # the first copy loses its connection, and the second try passes
run "$scripts/server-evidence.sh" --factory-since 2026-10-02T00:00:00Z 2026-10-01T00:00:00Z "$tmp/se1"
has "connection lost once" || fail "the connection was lost once"
[[ $rc == 0 && -s $tmp/se1/evidence.md && -s $mirror/SNAPSHOT && -z $(ls -A "$srv/tmp") && -z $(find "$tmp/se1" -name '.server.*') ]] ||
    fail "server-evidence.sh brings the evidence and leaves no folder behind (rc $rc)"
[[ $(sort -u "$FAKE_SSH_HOSTS") == example-server ]] || fail "it spoke to the server the file names alone"
! grep -rqF -e "$sdata" -e magnum-evidence. "$tmp/se1" || fail "a path of the server is left in the run directory"
grep -qx "$mirror/reviews/example/app/1/abc123def456" "$tmp/se1/reports.txt" || fail "reports.txt names the mirror's report folders"
while IFS= read -r dir; do [[ -d $dir ]] || fail "$dir of reports.txt is in the mirror"; done <"$tmp/se1/reports.txt"
grep -q '^## Factory tasks (updated since 2026-10-02T00:00:00Z)' "$tmp/se1/evidence.md" || fail "the factory's since reached the server"
ok "server-evidence.sh writes evidence.sh's files, their paths the mirror's, and removes its folder on the server"
got=$(cd "$mirror" && find . -type f | sort | tr '\n' ' ')
[[ $got == *"./reviews/example/app/1/abc123def456/claude-review.md "* && $got == *"./factory/tasks/7/handoff.md "* &&
    $got == *"./factory/tasks/7/local-review/1/magnum.db "* && $got == *"./logs/daemon.log "* && $got == *"./logs/factory.log "* ]] ||
    fail "the mirror holds reports, tasks and logs: $got"
[[ $got != *.png* && $got != *.toml* && $got != *huge.md* && $got != *link.txt* ]] || fail "the mirror holds only small text files: $got"
[[ $got != *notes.md* && $got != */pages/* && $got != */local-review/2/* ]] ||
    fail "the mirror holds no raw notes, no page text of a QA run and no registry of a round at work: $got"
[[ $(sqlite3 -readonly "$mirror/magnum.db" "select count(*) from kv where key = 'daemon.last_tick'") == 1 && -s $mirror/factory.db && -s $mirror/agents.db ]] ||
    fail "the mirror holds the three registries"
[[ $(python3 -c 'import os, sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o77))' "$mirror") == 0o0 ]] || fail "the mirror is its owner's alone"
ok "the mirror holds the registries, the logs and the reports' small text files, and no image, configuration, link, page, raw notes or huge file"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se1"
[[ $rc == 2 ]] && has "name a new directory" || fail "a run directory with evidence is refused, whose old evidence would pass for this run's (rc $rc)"

rm -r "$report"
FAKE_SSH_BREAKS="rsync --server" run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se2"
[[ $rc == 1 && ! -e $tmp/se2/evidence.md ]] && has "STOP" || fail "a connection that breaks off leaves no evidence (rc $rc)"
FAKE_SSH_BREAKS="magnum/logs" run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se2"
[[ $rc == 1 && ! -e $tmp/se2/evidence.md && -s $mirror/SNAPSHOT && -d $mirror/reviews/example/app/1/abc123def456 &&
    -z $(find "$improve" "$tmp/se2" -name '.server.*') && -z $(ls -A "$srv/tmp") ]] ||
    fail "a copy that breaks off at its end leaves the last run's mirror whole (rc $rc)"
rm "$sdata/factory/agents.db" "$srv/.local/state/magnum/logs/factory.log"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se2"
[[ $rc == 0 && ! -e $mirror/reviews/example/app/1/abc123def456 && ! -e $mirror/agents.db && -s $mirror/factory.db && ! -e $mirror/logs/factory.log ]] ||
    fail "a run's mirror replaces the last one's, with nothing of it left (rc $rc)"
# A stop right after evidence.md is in place: its paths name the mirror, so this run's mirror stays and not the last one's.
echo "the last run" >"$mirror/SNAPSHOT"
printf '#!/bin/bash\n/bin/mv "$@" && [[ $1 != */evidence.md ]] || kill -TERM "$PPID"\n' >"$tmp/bin/mv"
chmod +x "$tmp/bin/mv"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se3"
rm "$tmp/bin/mv"
[[ $rc == 130 && -s $tmp/se3/evidence.md && -z $(find "$improve" -name '.server.*') ]] && grep -q '^taken ' "$mirror/SNAPSHOT" ||
    fail "a stop after the evidence is in place leaves this run's mirror (rc $rc)"
# A stop right after the last run's mirror moved aside: it comes back.
echo "the last run" >"$mirror/SNAPSHOT"
printf '#!/bin/bash\n/bin/mv "$@" && [[ $1 != */server ]] || kill -TERM "$PPID"\n' >"$tmp/bin/mv"
chmod +x "$tmp/bin/mv"
run "$scripts/server-evidence.sh" 2026-10-01T00:00:00Z "$tmp/se4"
rm "$tmp/bin/mv"
[[ $rc == 130 && ! -e $tmp/se4/evidence.md && $(cat "$mirror/SNAPSHOT") == "the last run" && -z $(find "$improve" -name '.server.*') ]] ||
    fail "a stop after the last mirror moved aside brings it back (rc $rc)"
ok "a copy that breaks off leaves no evidence and the last mirror whole; the next run's data replaces all of it"

# eval-at.sh hands itself to the server: a commit origin does not have reaches it, and no ref or worktree stays.
srv_repo=$srv/Projects/magnum
commit_on "" "unpushed" "unpushed.txt=u"
sha=$(git rev-parse HEAD)
mkdir -p "$tmp/run33" "$tmp/2026-10-07T08:30"
: >"$FAKE_MAGNUM_ARGS"
run "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD "On the server" "case-a case-b"
printf '%s\n' eval run --case case-a --case case-b --label "On the server" >"$tmp/want"
[[ $rc == 0 ]] && cmp -s "$FAKE_MAGNUM_ARGS" "$tmp/want" && has "codex: +1 points (case-b +1)" ||
    fail "eval-at.sh runs on the server with its flags, label and cases (rc $rc)"
[[ $(cat "$FAKE_GO_PWD") == "$sdata/improve/run33/tmp/eval-on-the-server" && -s $tmp/run33/tmp/eval-on-the-server.log ]] ||
    fail "it built in the server's run directory ($(cat "$FAKE_GO_PWD")) and brought the log back"
git -C "$srv_repo" cat-file -e "$sha" || fail "the unpushed commit reached the server"
[[ -z $(git for-each-ref refs/improve) && -z $(git -C "$srv_repo" for-each-ref refs/improve) &&
    $(git -C "$srv_repo" worktree list --porcelain | grep -c '^worktree ') == 1 ]] || fail "no ref and no worktree is left"
[[ -z $(ls -A "$srv/tmp") ]] || fail "eval-at.sh leaves a folder on the server: $(ls "$srv/tmp")"
echo "an earlier run's log" >"$tmp/run33/tmp/eval-lost.log"
FAKE_SSH_BREAKS="eval.log" run "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD lost case-a
[[ $rc == 1 && ! -e $tmp/run33/tmp/eval-lost.log ]] && has "did not come back" || fail "a log that does not come back is no success (rc $rc)"
mkdir -p "$tmp/run 34"
: >"$FAKE_MAGNUM_ARGS"
run "$scripts/eval-at.sh" --run-dir "$tmp/run 34" --fresh HEAD spaced case-a
[[ $rc == 2 && ! -s $FAKE_MAGNUM_ARGS ]] && has "letters, digits" || fail "a run directory whose name a shell splits is refused (rc $rc)"
rm "$srv/Library/LaunchAgents/zhuravel.magnum.plist"
run "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD nodaemon case-a
[[ $rc == 1 && ! -s $FAKE_MAGNUM_ARGS ]] && has "on the server either" || fail "a server without a daemon does not hand the eval on (rc $rc)"
: >"$srv/Library/LaunchAgents/zhuravel.magnum.plist"
run "$scripts/eval-at.sh" --run-dir "$tmp/2026-10-07T08:30" --fresh HEAD colon case-a
[[ $rc == 0 && -s $tmp/2026-10-07T08:30/tmp/eval-colon.log ]] || fail "a run directory named by its time works (rc $rc)"
echo "a proof at work" >"$sdata/improve/run33/tmp/eval-early.log"
mkdir "$sdata/improve/run33/tmp/eval-early"
# The mkdir command does not refuse it: Ubuntu's (uutils 0.10.0) lets two at once both make one folder.
printf '#!/bin/bash\nexec /bin/mkdir -p "$@"\n' >"$tmp/bin/mkdir"
chmod +x "$tmp/bin/mkdir"
run "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD early case-a
[[ $rc == 2 && ! -e $tmp/run33/tmp/eval-early.log && $(cat "$sdata/improve/run33/tmp/eval-early.log") == "a proof at work" ]] && has "pick another label" ||
    fail "a second proof with the label of one at work is refused and leaves its log alone (rc $rc)"
rmdir "$sdata/improve/run33/tmp/eval-early"
echo "an earlier proof's log" >"$sdata/improve/run33/tmp/eval-early.log"
# Two at once: one gets the label.
for i in 1 2; do
    (set +e; "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD twice case-a >"$tmp/twice.$i" 2>&1; echo $? >"$tmp/twice.$i.rc") &
done
wait
[[ $(cat "$tmp/twice.1.rc" "$tmp/twice.2.rc" | sort | paste -sd ' ' -) =~ ^0\ [02]$ ]] || fail "two proofs that start at once: $(cat "$tmp"/twice.*)"
rm "$tmp/bin/mkdir"
mv "$srv_repo/.git/worktrees" "$tmp/worktrees" 2>/dev/null || true
: >"$srv_repo/.git/worktrees" # no worktree can be made, so the proof ends before its build
run "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD early case-a
rm "$srv_repo/.git/worktrees"
[[ ! -d $tmp/worktrees ]] || mv "$tmp/worktrees" "$srv_repo/.git/worktrees"
[[ $rc != 0 && ! -e $tmp/run33/tmp/eval-early.log ]] || fail "a proof that failed before its build brings no earlier log back (rc $rc)"
FAKE_MAGNUM_EXIT=3 run "$scripts/eval-at.sh" --run-dir "$tmp/run33" --fresh HEAD fails case-a
[[ $rc == 3 ]] || fail "eval-at.sh exits with the server's status (got $rc)"
: >"$FAKE_MAGNUM_ARGS"
FAKE_SSH_DOWN=1 run "$scripts/eval-at.sh" --run-dir "$tmp/run33" HEAD down case-a
[[ $rc == 1 && ! -s $FAKE_MAGNUM_ARGS ]] && has "STOP" || fail "eval-at.sh stops when the server does not answer (rc $rc)"
ok "eval-at.sh runs on the server from a machine without a daemon, an unpushed commit too, and leaves no ref or worktree"

# 34. ci.sh, with a fake gh: it waits for the three Linux jobs and Lint of the push's run alone, takes no list without
#     one of them for green, says a failure, and stops at its bound.
cat >"$tmp/bin/gh" <<'EOF'
#!/bin/sh
case "$1 $2" in
"run list") case "$*" in *"--event push --branch master"*) echo 41 ;; esac ;;
"run view") n=$(cat "$FAKE_GH_N"); echo $((n + 1)) >"$FAKE_GH_N"; [ -f "$FAKE_GH_JOBS.$n" ] || n=last; cat "$FAKE_GH_JOBS.$n" ;;
esac
EOF
chmod +x "$tmp/bin/gh"
export FAKE_GH_N=$tmp/gh-n FAKE_GH_JOBS=$tmp/gh-jobs CI_POLL=0
echo 0 >"$FAKE_GH_N"
: >"$FAKE_GH_JOBS.0"
engines='Linux engine (a): success\nLinux engine (b): success\n'
printf "Linux test: running\nLint: success\n$engines" >"$FAKE_GH_JOBS.1"
printf 'Linux test: success\n' >"$FAKE_GH_JOBS.2"
printf "Linux test: success\n$engines" >"$FAKE_GH_JOBS.3"
printf "Linux test: success\nLint: success\n$engines" >"$FAKE_GH_JOBS.last"
run "$scripts/ci.sh" HEAD
[[ $rc == 0 && $(cat "$FAKE_GH_N") == 5 ]] && has "Linux test: success" || fail "ci.sh waits for every Linux and Lint job and exits 0 (rc $rc)"
echo 0 >"$FAKE_GH_N"
printf "Linux test: failure\nLint: success\n$engines" >"$FAKE_GH_JOBS.last"
run "$scripts/ci.sh" HEAD
[[ $rc == 1 ]] && has "Linux test: failure" || fail "ci.sh exits 1 for a failed job (rc $rc)"
printf 'Lint: success\n' >"$FAKE_GH_JOBS.last"
CI_WAIT=0 run "$scripts/ci.sh" HEAD
[[ $rc == 3 ]] && has "did not end in time" || fail "ci.sh stops at its bound (rc $rc)"
ok "ci.sh waits for the Linux and Lint jobs, and tells passed, failed and not ended apart"

echo "selftest: $checks checks passed"
