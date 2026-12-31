#!/usr/bin/env bash
# eval-at.sh [--run-dir DIR] [--fresh] <sha> <label> <case>...
#
# Measures the review skill and prompts of one commit with `magnum eval run`,
# the before/after proof of a skill or prompt change: a detached worktree of
# this repository at <sha> under <run-dir>/tmp/eval-<label-slug>, bin/magnum
# built there (a binary reads the prompts and the skill of its own checkout),
# and only the cases given, the ones the change targets. A case that a stored
# run already replayed with the same inputs is reused, not replayed:
# `bin/magnum eval baseline` names the stored replays of each case at the head
# the corpus pins whose skill, prompts and role config hash (run.json's
# inputs) match; the newest whose magnum commit has the same Go files as <sha>
# stands for this one (0 points), else the newest, with a note that magnum's
# code differs. The inputs leave the code out: measure a code change with
# --fresh, which replays every case. The rest
# run with `bin/magnum eval run --case <case>... --label <label>`, output in
# <run-dir>/tmp/eval-<label-slug>.log; the report it ends with is printed,
# with the Codex points each case used. The worktree is removed at the end,
# also on a failure or an interrupt. The run directory is --run-dir, else
# $MAGNUM_IMPROVE_RUN. The results stay where `magnum eval list` finds them.
# A case argument may hold several names apart by spaces or line breaks (the
# lines of `magnum eval guards`, which zsh passes as one argument). It exits
# non-zero when the build, `magnum eval baseline` or the run fails: run it
# unpiped (a pipe's status is its last command's) and read the log it names.
# Each replayed case costs a review round of Codex usage; run it in the
# background.
#
# The replays need the machine magnum works on: its corpus, checkouts and
# sessions. On a machine with no review daemon installed (the Mac) it hands
# itself over to the server (common.sh's server_host): it sends a <sha> the
# server lacks into a ref of its own in the checkout there, runs there with a
# run directory of the same name, prints what that run prints, brings its log
# back (exit 1 when the log does not come) and removes the ref. It stops when
# the server does not answer.
set -euo pipefail

usage="usage: eval-at.sh [--run-dir DIR] [--fresh] <sha> <label> <case>..."
run_dir=${MAGNUM_IMPROVE_RUN:-}
fresh=0
sha=
label=
names=()
while (($#)); do
    case $1 in
    --run-dir) [[ $# -ge 2 ]] || { echo "$usage" >&2; exit 2; }; run_dir=$2; shift 2 ;;
    --run-dir=*) run_dir=${1#*=}; shift ;;
    --fresh) fresh=1; shift ;;
    -h | --help) echo "$usage"; exit 0 ;;
    -*) echo "eval-at: unknown flag $1" >&2; echo "$usage" >&2; exit 2 ;;
    *)
        if [[ -z $sha ]]; then
            sha=$1
        elif [[ -z $label ]]; then
            label=$1
        else
            # A case name has no space, so an argument with several names (zsh passes an unquoted
            # guards=$(magnum eval guards) as one, a name per line) counts as each.
            read -r -d '' -a split <<<"$1" || true
            names+=(${split[@]+"${split[@]}"})
        fi
        shift
        ;;
    esac
done
((${#names[@]} > 0)) || { echo "$usage" >&2; exit 2; }
[[ -n $run_dir ]] || { echo "eval-at: no run directory: pass --run-dir DIR or set MAGNUM_IMPROVE_RUN" >&2; exit 2; }
[[ -d $run_dir ]] || { echo "eval-at: the run directory $run_dir does not exist" >&2; exit 2; }
slug=$(printf '%s' "$label" | tr 'A-Z' 'a-z' | tr -cs 'a-z0-9' '-' | sed -e 's/^-*//' -e 's/-*$//')
[[ -n $slug ]] || { echo "eval-at: the label needs a letter or a digit" >&2; exit 2; }

repo=${MAGNUM_CHECKOUT:-$(cd "$(dirname "$0")/../../../.." && pwd)}
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
commit=$(git -C "$repo" rev-parse -q --verify "$sha^{commit}") || { echo "eval-at: $sha is not a commit of $repo" >&2; exit 2; }
run_dir=$(cd "$run_dir" && pwd)
wt=$run_dir/tmp/eval-$slug
log=$run_dir/tmp/eval-$slug.log
mkdir -p "$run_dir/tmp"

# on_server runs this eval on the server and exits with its status. Everything it leaves on either machine meanwhile has a
# name of this one run: two proofs with one label, of two run directories, touch nothing of each other's.
away= ref= far=
leave_server() {
    [[ -z $ref ]] || git -C "$repo" update-ref -d "$ref"
    [[ -z $away ]] || rm -rf "$away"
    [[ -z $far ]] || remote "$far" <<<'rm -rf -- "$1"' || true
}
on_server() {
    local run head has rc=0 facts
    run=$(basename "$run_dir")
    [[ -z ${MAGNUM_EVAL_HANDED:-} ]] ||
        { echo "eval-at: STOP: no review daemon is installed on the server either (common.sh's daemon_here)" >&2; exit 1; }
    server_host || { echo "eval-at: STOP: $host_why" >&2; exit 1; }
    plain "$run" || { echo "eval-at: STOP: the run directory's name goes to the server: letters, digits, dots, colons, - and _ only" >&2; exit 2; }
    trap leave_server EXIT
    trap 'exit 130' INT TERM HUP
    facts=$(remote "$commit" <<'SH'
set -eu
cd "$HOME/Projects/magnum"
git rev-parse HEAD
if git cat-file -e "$1^{commit}" 2>/dev/null; then echo yes; else echo no; fi
umask 077
tmp=${TMPDIR:-/var/tmp}
find "$tmp" -maxdepth 1 -type d -name 'magnum-eval.*' -user "$(id -un)" -mtime +1 -exec rm -rf {} + || true # a cut connection's
mktemp -d "$tmp/magnum-eval.XXXXXX"
SH
    ) || { echo "eval-at: STOP: the server does not answer" >&2; exit 1; }
    { read -r head && read -r has && read -r far; } <<<"$facts"
    [[ $far == /*/magnum-eval.* ]] && plain "$far" || { far= && echo "eval-at: STOP: the server gave no working folder" >&2; exit 1; }
    away=$(mktemp -d "${TMPDIR:-/tmp}/magnum-eval.XXXXXX")
    if [[ $has != yes ]]; then
        git -C "$repo" cat-file -e "$head^{commit}" 2>/dev/null ||
            { echo "eval-at: STOP: this checkout lacks the server's commit ${head:0:9}: git fetch first" >&2; exit 1; }
        ref=refs/improve/${far##*/}
        git -C "$repo" update-ref "$ref" "$commit"
        git -C "$repo" bundle create --quiet "$away/commit.bundle" "$ref" --not "$head"
    fi
    cp "$(dirname "$0")/eval-at.sh" "$(dirname "$0")/common.sh" "$away/"
    copy "$away/" "$host:$far/" || { echo "eval-at: STOP: the commit did not reach the server" >&2; exit 1; }
    echo "eval-at: runs on the server"
    remote "$far" "$run" "$commit" "$label" "$fresh" "${names[@]}" <<'SH' || rc=$?
set -eu
far=$1 run=$HOME/.local/share/magnum/improve/$2 commit=$3 label=$4 fresh=$5
shift 5
export MAGNUM_CHECKOUT="$HOME/Projects/magnum" MAGNUM_EVAL_HANDED="$far"
ref=refs/improve/${far##*/}
trap 'git -C "$MAGNUM_CHECKOUT" update-ref -d "$ref"' EXIT
if [ -f "$far/commit.bundle" ]; then git -C "$MAGNUM_CHECKOUT" fetch --quiet --no-write-fetch-head "$far/commit.bundle" "$ref:$ref"; fi
mkdir -p "$run"
flags=(--run-dir "$run")
[ "$fresh" = 0 ] || flags+=(--fresh)
bash "$far/eval-at.sh" "${flags[@]}" "$commit" "$label" "$@"
SH
    [[ $rc != 75 ]] || exit 2 # nothing ran, so no log is this one's
    rm -f "$log" # an earlier run's, which would pass for this one's
    if copy "$host:$far/eval.log" "$log.part"; then
        mv "$log.part" "$log"
    else
        echo "eval-at: the log stays on the server: improve/$run/tmp/eval-$slug.log did not come back" >&2
        ((rc != 0)) || rc=1
    fi
    exit "$rc"
}
if ! daemon_here; then
    on_server
fi

# The folder is the label's claim: of two proofs that start at once, the system call gives it to one. The mkdir command
# does not: Ubuntu's (uutils 0.10.0) lets both succeed. Only then does the log of an earlier proof go, which would pass
# for this one's when it ends before its build.
if ! python3 -I -c 'import os, sys
try:
    os.mkdir(sys.argv[1])
except OSError as e:
    sys.exit(f"eval-at: {e}")' "$wt"; then
    echo "eval-at: an eval with this label runs${MAGNUM_EVAL_HANDED:+ on the server} or was cut short; pick another label, or remove $wt${MAGNUM_EVAL_HANDED:+ there} with git worktree remove --force" >&2
    [[ -z ${MAGNUM_EVAL_HANDED:-} ]] || exit 75
    exit 2
fi
rm -f "$log"

cleanup() {
    # For the machine that handed this over: once the label is free, the log may be another proof's.
    [[ -z ${MAGNUM_EVAL_HANDED:-} || ! -f $log ]] || cp "$log" "$MAGNUM_EVAL_HANDED/eval.log" || true
    git -C "$repo" worktree remove --force "$wt" >/dev/null 2>&1 || rm -rf "$wt"
    git -C "$repo" worktree prune
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP
git -C "$repo" worktree add --quiet --detach "$wt" "$commit"
short=$(git -C "$wt" rev-parse --short HEAD)
echo "eval-at: \"$label\" at $short, ${#names[@]} case(s) (log: $log)"

# The checkout's mise configuration names the Go version; the worktree's copy
# of it is the repository's own, trusted for this build only.
if ! (cd "$wt" && MISE_TRUSTED_CONFIG_PATHS="$wt${MISE_TRUSTED_CONFIG_PATHS:+:$MISE_TRUSTED_CONFIG_PATHS}" \
    mise exec -- go build -o bin/magnum ./cmd/magnum) >"$log" 2>&1; then
    echo "eval-at: the build failed at $short:" >&2
    tail -20 "$log" >&2
    exit 1
fi

# same_code <commit>: magnum at <commit> has the Go files of <sha>, so a
# replay it made with the same inputs reviewed as <sha> would ("-": unknown).
same_code() {
    [[ $1 != - ]] && git -C "$repo" rev-parse -q --verify "$1^{commit}" >/dev/null &&
        git -C "$repo" diff --quiet "$1" "$commit" -- '*.go' go.mod go.sum
}

todo=()
if ((fresh)); then
    todo=("${names[@]}")
else
    baseline_args=()
    for name in "${names[@]}"; do baseline_args+=(--case "$name"); done
    if ! baseline=$(cd "$wt" && bin/magnum eval baseline "${baseline_args[@]}" 2>>"$log"); then
        echo "eval-at: magnum eval baseline failed; the end of $log:" >&2
        tail -n 20 "$log" >&2
        exit 1
    fi
    for name in "${names[@]}"; do
        reused=
        while IFS=$'\t' read -r kind case_name run_id run_commit score; do
            [[ $kind == reuse && $case_name == "$name" ]] || continue
            if same_code "$run_commit"; then
                reused="run $run_id (magnum $run_commit, found $score): same skill, prompts, roles and Go code"
                break
            fi
            [[ -n $reused ]] || reused="run $run_id (magnum $run_commit, found $score): same skill, prompts and roles, but other Go code than $short (--fresh replays)"
        done <<<"$baseline"
        if [[ -n $reused ]]; then
            echo "eval-at: $name: reused $reused; not replayed, 0 points"
        else
            todo+=("$name")
        fi
    done
fi
if ((${#todo[@]} == 0)); then
    echo "eval-at: every case reused; nothing replayed"
    exit 0
fi

run_args=()
for name in "${todo[@]}"; do run_args+=(--case "$name"); done
if (cd "$wt" && bin/magnum eval run "${run_args[@]}" --label "$label") >>"$log" 2>&1; then
    # The report the run ends with: from its header ("run <id> ...") on.
    id=$(sed -n 's/^eval run \([0-9][0-9-]*\): .*/\1/p' "$log" | tail -n 1)
    if [[ -n $id ]] && grep -q "^run $id" "$log"; then
        sed -n "/^run $id/,\$p" "$log"
    else
        tail -n 15 "$log"
    fi
else
    status=$?
    echo "eval-at: magnum eval run failed (exit $status); the end of $log:" >&2
    tail -n 20 "$log" >&2
    exit "$status"
fi
