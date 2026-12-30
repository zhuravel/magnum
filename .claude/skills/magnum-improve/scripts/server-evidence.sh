#!/usr/bin/env bash
# server-evidence.sh [--factory-since <since>] <since> <run-dir>
#
# The evidence of a run whose magnum works on another machine (the server): runs this checkout's evidence.sh there and
# brings back what the analysts read. It takes evidence.sh's arguments.
#   <run-dir>       evidence.sh's files, their report paths rewritten to the mirror below; evidence.md comes last, so a
#                   run directory without it has no evidence, and one that has it is refused: one evidence per run
#   the mirror      ~/.local/share/magnum/improve/server/, one for all runs (one run at a time), put in place whole once
#                   every file of it arrived; a run that fails leaves the last one's as it was
#                     magnum.db, factory.db, agents.db   snapshots of the registries (sqlite3 .backup of a read-only one),
#                                                        the ones evidence.sh's numbers are from
#                     reviews/, factory/tasks/           the text files of the reports and tasks evidence.sh lists
#                     logs/                              the two daemons' logs
#                     SNAPSHOT                           when they were taken, and the server's commit
# The server is the SSH host in ~/.local/share/magnum/improve/server-host (one line) or in $MAGNUM_SERVER.
#
# It only reads there: the registries through sqlite3 -readonly, and files. What it writes there is one temporary folder,
# which it removes at its end; one that a cut connection left goes with the next run, 6 hours later at the earliest.
# It copies no transcript, configuration, token, screenshot or page (the page texts of a QA run neither), and no task's
# notes.md, which evidence.md has scrubbed: only text files (.md .json .txt .diff .patch), a local review's own small
# registry unless its round is at work, and none over 2 MB. The registries are whole: the analysts query them, as they
# did on the machine that held them.
#
# It STOPS (exit 1) when no server is named, when the server does not answer, or when its review daemon began no tick in
# the last hour: this machine's own registry may be one from before a move, so it is never read instead.
set -euo pipefail

usage="usage: server-evidence.sh [--factory-since <since>] <since> <run-dir>"
fsince=
args=()
while (($#)); do
    case $1 in
    --factory-since)
        [[ $# -ge 2 ]] || { echo "$usage" >&2; exit 2; }
        fsince=$2
        shift 2
        ;;
    -*) echo "server-evidence: unknown flag $1; $usage" >&2; exit 2 ;;
    *) args+=("$1"); shift ;;
    esac
done
[[ ${#args[@]} -eq 2 ]] || { echo "$usage" >&2; exit 2; }
since=${args[0]}
run_dir=${args[1]}

skill=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=common.sh
. "$skill/scripts/common.sh"

stop() {
    echo "server-evidence: STOP: $*" >&2
    echo "server-evidence: there is no evidence for this run. This machine's own registry is never read instead." >&2
    exit 1
}

[[ ! -e $run_dir/evidence.md ]] || { echo "server-evidence: $run_dir has the evidence of a run; name a new directory" >&2; exit 2; }
server_host || stop "$host_why"

work= stage= fresh= last=
cleanup() {
    if [[ -n $last && -e $run_dir/evidence.md ]]; then # this run's evidence is in place, so its mirror stays
        rm -rf "$last"
    elif [[ -n $last && -d $last ]]; then
        rm -rf "$mirror" && mv "$last" "$mirror"
    fi
    [[ -z $work ]] || remote "$work" <<<'rm -rf -- "$1"' ||
        echo "server-evidence: the server may still hold $work; the next run removes it" >&2
    [[ -z $stage ]] || rm -rf "$stage"
    [[ -z $fresh ]] || rm -rf "$fresh"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

# The server answers, has a registry, and its daemon works: its own clock compares.
facts=$(remote <<'SH'
set -eu
db=$HOME/.local/share/magnum/magnum.db
[ -f "$db" ] || { echo "it has no registry at $db" >&2; exit 1; }
age=$(sqlite3 -readonly "$db" "select cast((julianday('now') - julianday(value)) * 1440 as integer) from kv where key = 'daemon.last_tick'")
[ -n "$age" ] || { echo "its registry names no tick of the review daemon" >&2; exit 1; }
[ "$age" -le 60 ] || { echo "its review daemon began its last tick $age minutes ago" >&2; exit 1; }
umask 077
tmp=${TMPDIR:-/var/tmp} # on the disk: /tmp can be memory, and the registry is a gigabyte
find "$tmp" -maxdepth 1 -type d -name 'magnum-evidence.*' -user "$(id -un)" -mmin +360 -exec rm -rf {} + || true
mktemp -d "$tmp/magnum-evidence.XXXXXX"
echo "$HOME"
SH
) || stop "the server does not answer, or its data is not live (the line above says which)"
{ read -r folder && read -r remote_home; } <<<"$facts"
[[ $folder == /*/magnum-evidence.* && $remote_home == /* ]] && plain "$folder" || stop "the server gave no working folder"
work=$folder

umask 077
mkdir -p "$improve" "$run_dir"
stage=$(mktemp -d "$run_dir/.server.XXXXXX")
fresh=$(mktemp -d "$improve/.server.XXXXXX")

echo "server-evidence: the server reads its registries (some minutes)"
copy "$skill/rules.txt" "$skill/scripts/evidence.sh" "$skill/scripts/scrub.py" "$host:$work/" || stop "the scripts did not reach the server"
rc=0
remote "$work" "${fsince:-$since}" "$since" >"$stage/head" <<'SH' || rc=$?
set -eu
work=$1 fsince=$2 since=$3
data=$HOME/.local/share/magnum
umask 077
mkdir -p "$work/skill/scripts" "$work/out" "$work/db"
mv "$work/rules.txt" "$work/skill/"
mv "$work/evidence.sh" "$work/scrub.py" "$work/skill/scripts/"
# The snapshots come first, and evidence.sh reads them: what an analyst queries is what the numbers were counted from.
sqlite3 -readonly "$data/magnum.db" ".backup '$work/db/magnum.db'"
for name in factory agents; do
    [ ! -f "$data/factory/$name.db" ] || sqlite3 -readonly "$data/factory/$name.db" ".backup '$work/db/$name.db'"
done
export MAGNUM_CHECKOUT="$HOME/Projects/magnum" MAGNUM_DB="$work/db/magnum.db" MAGNUM_FACTORY_DB="$work/db/factory.db"
export MAGNUM_FACTORY_AGENTS_DB="$work/db/agents.db"
bash "$work/skill/scripts/evidence.sh" --factory-since "$fsince" "$since" "$work/out" >&2
# The text files of the listed reports, and of the factory's tasks, relative to $data.
python3 -I - "$data" "$work/out/reports.txt" "$work/out/factory-reports.txt" >"$work/files" <<'PY'
import os, sys
data, lists = sys.argv[1], sys.argv[2:]
KEEP, MOST = (".md", ".json", ".txt", ".diff", ".patch"), 2 << 20
def files(root, keep):
    for path, dirs, names in os.walk(root):
        dirs[:] = [d for d in dirs if d != "pages" and not os.path.islink(os.path.join(path, d))]  # a QA run's page texts
        for name in names:
            full = os.path.join(path, name)
            if name == "notes.md" or name == "magnum.db" and os.path.exists(full + "-wal") and os.path.getsize(full + "-wal"):
                continue  # evidence.md has the notes scrubbed; a round at work still writes that registry
            if name.endswith(keep) and "\n" not in full and os.path.isfile(full) and not os.path.islink(full) and os.path.getsize(full) <= MOST:
                yield os.path.relpath(full, data)
roots = []
for path in lists:
    with open(path, encoding="utf-8", errors="surrogateescape") as f:
        roots += [line.rstrip("\n") for line in f if line.startswith(data + "/")]
seen = {name for root in roots for name in files(root, KEEP)}
seen |= set(files(os.path.join(data, "factory", "tasks"), KEEP + ("magnum.db",)))
sys.stdout.reconfigure(errors="surrogateescape")
for name in sorted(seen):
    print(name)
PY
git -C "$MAGNUM_CHECKOUT" rev-parse HEAD 2>/dev/null || echo unknown
SH
((rc != 2)) || exit 2 # a since evidence.sh refused, in its words
((rc == 0)) || stop "the evidence could not be read on the server"

echo "server-evidence: copying the registries, reports and logs"
copy "$host:$work/out/" "$stage/out/" && copy "$host:$work/files" "$stage/files" &&
    copy "$host:$work/db/" "$fresh/" &&
    copy --files-from="$stage/files" "$host:.local/share/magnum/" "$fresh/" &&
    copy --include=daemon.log --include=factory.log --exclude='*' "$host:.local/state/magnum/logs/" "$fresh/logs/" &&
    [[ -f $fresh/magnum.db && -f $fresh/logs/daemon.log ]] || # a machine without the factory has no factory.log
    stop "the copy from the server broke off"

# The server's paths become the mirror's, then the files take their places, evidence.md last.
python3 -I - "$stage/out" "$remote_home/.local/share/magnum/" "$mirror/" <<'PY'
import os, sys
out, old, new = sys.argv[1], *(a.encode() for a in sys.argv[2:])
for name in os.listdir(out):
    path = os.path.join(out, name)
    if os.path.isfile(path):
        with open(path, "rb") as f:
            text = f.read()
        with open(path, "wb") as f:
            f.write(text.replace(old, new))
PY
echo "taken $(date -u +%Y-%m-%dT%H:%M:%SZ) since $since, the server's checkout at $(tail -n 1 "$stage/head")" >"$fresh/SNAPSHOT"
if [[ -d $mirror ]]; then # the last run's stays until this run's evidence is in place
    last=$fresh.last # named first: a stop right after the move finds it
    mv "$mirror" "$last"
fi
mv "$fresh" "$mirror"
fresh=
for f in "$stage"/out/*; do
    [[ ${f##*/} == evidence.md ]] || mv "$f" "$run_dir/"
done
mv "$stage/out/evidence.md" "$run_dir/" # from here on this run's mirror counts (cleanup)
[[ -z $last ]] || rm -rf "$last"
last=
echo "server-evidence: $run_dir/evidence.md; $(cat "$mirror/SNAPSHOT")"
