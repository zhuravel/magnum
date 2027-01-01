#!/usr/bin/env bash
# test-server-selftest: `make test-server`'s two scripts against fakes of ssh, systemd, mise and make, in a throwaway
# folder. Above all: a gate is green only when its run said so itself. It needs GNU find and /proc, so Linux: CI's linux
# job runs it, and the server's gate does.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d "${TMPDIR:-/tmp}/magnum-test-server-selftest.XXXXXX")
trap 'rm -rf "$t"' EXIT
n=0
check() { # <name> <want> <got>
    n=$((n + 1))
    [[ $2 == "$3" ]] || { printf 'FAIL: %s\n  want: %s\n  got:  %s\n' "$1" "$2" "$3" >&2; exit 1; }
}
has() { # <name> <text> <needle>
    n=$((n + 1))
    [[ $2 == *"$3"* ]] || { printf 'FAIL: %s\n  no "%s" in: %s\n' "$1" "$3" "$2" >&2; exit 1; }
}

export HOME=$t/home FAKE=$t/fake there=$t/home/gate
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$HOME/Projects" "$FAKE" "$t/bin" "$t/scripts"
# The two scripts, with a temporary folder of the test's own (the real one may be in use by a gate right now) and a load
# that is not the machine's.
cp "$here/test-server.sh" "$t/scripts/"
sed "s|/var/tmp/magnum-gate|$t/scratch|; s|/proc/loadavg|$FAKE/load|" "$here/test-server-run.sh" >"$t/scripts/test-server-run.sh"
echo "1.00 1.00 1.00 1/1 1" >"$FAKE/load"
if ! grep -q "^tmp=$t/scratch$" "$t/scripts/test-server-run.sh" || grep -q '^tmp=/var/tmp/magnum-gate$' "$t/scripts/test-server-run.sh"; then
    echo "FAIL: the test would empty the gate's real folder" >&2
    exit 1
fi
fake() { cat >"$t/bin/$1"; chmod +x "$t/bin/$1"; }
fake ssh <<'F'
#!/bin/bash
# the last argument is the command; it runs "there", in the fake home
cd "$HOME" && exec bash -c "${*: -1}"
F
fake systemctl <<'F'
#!/bin/bash
case "$*" in *ActiveState*) cat "$FAKE/state" 2>/dev/null || echo inactive ;; esac
F
fake systemd-run <<'F'
#!/bin/bash
# What the unit does: the run (the commit out of the bundle, and $FAKE/verdict as its own last word, none for one that was
# stopped), then the finish.
while [[ $1 != /bin/bash ]]; do shift; done
echo "$7" >"$FAKE/what"
if [[ -f $there/in/$5.bundle ]]; then git -C "$there/src" fetch -q "$there/in/$5.bundle" HEAD; fi
git -C "$there/src" checkout -q --force --detach "$5" || exit 1
echo "the log" >"$there/log/$4.log"
[[ ! -f $FAKE/verdict ]] || cp "$FAKE/verdict" "$there/log/$4.verdict"
SERVICE_RESULT=$(cat "$FAKE/result") bash "$2" finish "$4" "$5"
F
fake sqlite3 <<'F'
#!/bin/bash
cat "$FAKE/rounds" 2>/dev/null || echo 0
F
fake make <<'F'
#!/bin/bash
echo "make $*"
F
fake pgrep <<'F'
#!/bin/bash
exit 1
F
export PATH=$t/bin:$PATH MAGNUM_SERVER=there MAC_PKGS='' TEST_SERVER_POLL=0

git init -q -b master "$HOME/Projects/magnum"
c() { git -C "$1" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m "$2"; }
c "$HOME/Projects/magnum" first
git clone -q "$HOME/Projects/magnum" "$t/work"
# The client sends the runner of the commit it tests, whatever lies beside the client itself.
cp -R "$t/scripts" "$t/work/scripts"
git -C "$t/work" add scripts
c "$t/work" second
run=$there/run/$(git hash-object "$t/scripts/test-server-run.sh").sh
echo 'echo "not the commit'"'"'s runner"; exit 9' >"$t/scripts/test-server-run.sh"
sha=$(git -C "$t/work" rev-parse HEAD)
client() { (cd "$t/work" && timeout 30 bash "$t/scripts/test-server.sh" "$@" 2>&1); }
gate() { bash "$run" "$@"; }
unit() { rm -f "$FAKE/verdict"; [[ -z $1 ]] || echo "$1" >"$FAKE/verdict"; echo "$2" >"$FAKE/result"; }

unit 'done 0' success
st=0; out=$(client) || st=$?
check "a green gate's status" 0 "$st"
check "the gate runs its tests" all "$(cat "$FAKE/what")"
has "a green gate says so" "$out" "green"
has "the private names of the commit are checked here" "$out" "/src check-private"
check "the bundle brought the commit" "$sha" "$(git -C "$there/src" rev-parse HEAD)"
check "the bundle is gone after the run" "" "$(ls "$there/in")"
check "no remote is there to push to" "" "$(git -C "$there/src" remote)"

st=0; out=$(client --checks) || st=$?
check "the checks alone" "0 checks" "$st $(cat "$FAKE/what")"

unit 'done 1' exit-code
st=0; out=$(client) || st=$?
check "a red gate's status" 1 "$st"

# systemd calls a unit that somebody stops a success.
for why in success timeout oom-kill; do
    unit '' "$why"
    st=0; out=$(client) || st=$?
    check "a gate that ended by $why has no result" 75 "$st"
    [[ $out != *green* ]] || { echo "FAIL: a gate that ended by $why is called green: $out" >&2; exit 1; }
done
check "what it says of a stopped one" "gone stopped" "$(unit '' success; out=$(gate start "$sha" "$sha" all); gate poll "${out#run }")"
check "a gate that says green and runs out of memory is not green" "gone oom-kill" "$(unit 'done 0' oom-kill; out=$(gate start "$sha" "$sha" all); gate poll "${out#run }")"

echo x >"$t/work/new" && git -C "$t/work" add new
st=0; out=$(client) || st=$?
check "changes that no commit holds are refused" 2 "$st"
git -C "$t/work" rm -q --cached new && rm "$t/work/new"

echo active >"$FAKE/state"
other=$(git -C "$HOME/Projects/magnum" rev-parse HEAD)
echo "${sha:0:12}-1 $sha $sha all" >"$there/now"
st=0; out=$(gate start "$other" "$other" all) || st=$?
check "one gate at a time" 4 "$st"
check "the gate of the same commit at work is followed" "run ${sha:0:12}-1" "$(gate start "$sha" "$sha" all)"
st=0; out=$(gate start "$sha" "$sha" checks) || st=$?
check "but not as another kind of gate" 4 "$st"
check "a gate at work is not another's" "gone without a word" "$(gate poll "${sha:0:12}-2")"
rm "$FAKE/state"
echo 5 >"$FAKE/rounds"
st=0; out=$(gate start "$sha" "$sha" all) || st=$?
check "it waits while many reviews run" "4 busy: 5 review rounds are at work" "$st $out"
rm "$FAKE/rounds"
echo "3.00 12.40 9.00 1/1 1" >"$FAKE/load"
st=0; out=$(gate start "$sha" "$sha" all) || st=$?
check "it waits while the machine is busy" "4 busy: the load is 12.40" "$st $out"
echo "1.00 1.00 1.00 1/1 1" >"$FAKE/load"

# The cache keeps what was used last.
sed 's/^cache_mb=.*/cache_mb=1/' "$run" >"$there/small.sh"
for f in old mid new; do head -c 600000 /dev/zero >"$there/cache/$f"; done
touch -d '3 hours ago' "$there/cache/old"
touch -d '2 hours ago' "$there/cache/mid"
SERVICE_RESULT=success bash "$there/small.sh" finish "${sha:0:12}-3" "$sha"
check "the cache's cap" "new" "$(ls "$there/cache")"
git -C "$HOME/gate/src" remote add origin "$HOME/Projects/magnum"
gate seed >/dev/null
check "a remote that is there goes" "" "$(git -C "$HOME/gate/src" remote)"
check "no worktree of the client stays" "1" "$(git -C "$t/work" worktree list | wc -l | tr -d ' ')"
echo "test-server-selftest: $n checks passed"
