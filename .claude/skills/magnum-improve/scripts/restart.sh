#!/usr/bin/env bash
# restart.sh [--migration] [--max-wait D]
#
# Only on a machine that has the review daemon installed, and it refuses on any other: a run on the Mac ends with a push,
# and the server's own deploy installs it there (landing.md, "Install").
#
# Puts the daemon on master's build without cutting a round short, and
# without new rounds starting while it waits for the ones in flight.
#   no flag       build bin/magnum, then `daemon-restart --drain`: the daemon
#                 starts no new round (requested ones included), the rounds in
#                 flight end, and it restarts on the build.
#   --migration   the build adds a migration, so a new binary cannot run CLI
#                 commands (the board included) until the daemon restarts on
#                 it: the running binary pauses automatic reviews and the
#                 script waits for the rounds in flight while the board still
#                 works; then it builds, and the new binary's `daemon-restart
#                 --drain` (which runs under the older daemon) holds every
#                 round, waits for one a request started meanwhile, restarts;
#                 then resume.
#   --max-wait D  how long to wait for the rounds in flight, in minutes or
#                 hours (default 30m); after it nothing is restarted.
# While it waits it prints the rounds in flight every 5 minutes. Run it in the
# background. It exits 3, as daemon-restart does, when the daemon restarted on
# the build but the new daemon has not ticked within 90 s (daemon-restart's
# warning says why); --migration still resumes then, since the restart is done.
set -euo pipefail

usage="usage: restart.sh [--migration] [--max-wait D]"
migration=false
max_wait=30m
while (($#)); do
    case $1 in
    --migration) migration=true; shift ;;
    --max-wait) [[ $# -ge 2 ]] || { echo "$usage" >&2; exit 2; }; max_wait=$2; shift 2 ;;
    --max-wait=*) max_wait=${1#*=}; shift ;;
    *) echo "restart: unknown argument $1" >&2; echo "$usage" >&2; exit 2 ;;
    esac
done
if [[ $max_wait =~ ^([0-9]+)m$ ]]; then
    max_secs=$((10#${BASH_REMATCH[1]} * 60))
elif [[ $max_wait =~ ^([0-9]+)h$ ]]; then
    max_secs=$((10#${BASH_REMATCH[1]} * 3600))
else
    max_secs=0
fi
((max_secs > 0)) || { echo "restart: --max-wait takes minutes or hours, as 30m or 2h" >&2; exit 2; }

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
if ! daemon_here; then
    echo "restart: no review daemon is installed on this machine, so there is nothing to build or restart: the server" \
        "installs a pushed commit after its CI is green (landing.md, \"Install\")" >&2
    exit 1
fi

repo=$(cd "$(dirname "$0")/../../../.." && pwd)
db=${MAGNUM_DB:-$HOME/.local/share/magnum/magnum.db}
cd "$repo"

# inflight lists the rounds in flight, "owner/repo#N (state), ...".
inflight() {
    sqlite3 -readonly "$db" "select coalesce(group_concat(x, ', '), '') from (select r.owner || '/' || r.name || '#' ||
        p.number || ' (' || p.state || ')' as x from prs p join repos r on r.id = p.repo_id
        where p.state in ('claiming', 'reviewing', 'verifying') order by x)"
}

# every5m passes the drain's output through, its progress lines (one every
# 15 s, each naming the rounds) once per 5 minutes.
every5m() {
    local line last=$SECONDS
    while IFS= read -r line; do
        if [[ $line == "draining: "* ]]; then
            ((SECONDS - last >= 300)) || continue
            last=$SECONDS
        fi
        printf '%s\n' "$line"
    done
}

# drain_restart restarts the daemon on bin/magnum once no round is in flight,
# holding new rounds meanwhile, for at most $1. Its status is daemon-restart's:
# 0, 3 (restarted, but the new daemon has not ticked yet), or another for no
# restart.
drain_restart() {
    bin/magnum daemon-restart --drain --timeout "$1" 2>&1 | every5m
}

# no_tick says what daemon-restart's exit 3 means.
no_tick() {
    echo "restart: restarted on the build, but the new daemon has not ticked in 90s (the warning above says why);" \
        "check bin/magnum status, and answer macOS's prompt if it asks for access to a volume" >&2
}

rc=0
if ! $migration; then
    make build >/dev/null
    drain_restart "$max_wait" || rc=$?
    ((rc != 3)) || no_tick
    exit "$rc"
fi

# The running binary pauses; a config key only the new build knows can make it
# refuse, and then the wait below still holds the build until rounds end. It
# pauses the review daemon alone (--review, on a binary that knows it): the
# factory and its pause are no part of this restart. The help is captured, not
# piped into grep, which pipefail would fail when grep stops reading early;
# the empty array expands so that bash 3.2's set -u takes it.
scope=()
pause_help=$(bin/magnum pause --help 2>/dev/null || true)
if [[ $pause_help == *--review* ]]; then
    scope=(--review)
fi
bin/magnum pause ${scope[@]+"${scope[@]}"} --for "$((max_secs / 60 + 30))m" --reason "restart onto a build with a migration" 2>&1 | tail -1 || true
start=$SECONDS
next=$((SECONDS + 300))
while :; do
    rounds=$(inflight) || rounds="(the registry is busy)"
    [[ -z $rounds ]] && break
    if ((SECONDS - start >= max_secs)); then
        echo "restart: rounds still in flight after $max_wait: $rounds; nothing built or restarted (magnum resume --review --keep-drain lifts the pause)" >&2
        exit 1
    fi
    if ((SECONDS >= next)); then
        echo "restart: waiting $(((SECONDS - start) / 60))m for $rounds"
        next=$((SECONDS + 300))
    fi
    sleep 30
done
make build >/dev/null
left=$((max_secs - (SECONDS - start)))
((left >= 300)) || left=300
drain_restart "${left}s" || rc=$?
if ((rc != 0 && rc != 3)); then
    echo "restart: the daemon still runs the older schema, so bin/magnum refuses other commands until it restarts:" \
        "run bin/magnum daemon-restart --drain, then bin/magnum resume --review --keep-drain" >&2
    exit 1
fi
# The new daemon settles before resume (RESTART_SETTLE seconds: the selftest's 0).
sleep "${RESTART_SETTLE:-20}"
# The new build lifts the review daemon's pause alone: never the factory's
# pause nor a drain for a reboot (`magnum drain`) the operator holds.
bin/magnum resume --review --keep-drain 2>&1 | tail -1
bin/magnum status 2>&1 | sed -n '1,2p;/^build/p;/pauses/,/^$/p'
((rc != 3)) || no_tick
exit "$rc"
