#!/bin/sh
# check-logins: this repository is public, and the people whose pull requests
# magnum reviews never agreed to appear in it. Fail when a tracked file names
# a human GitHub login from the local registry (PR authors, assignees,
# requested reviewers), except the logins in MAGNUM_OWN_LOGINS and
# MAGNUM_LOGIN_ALLOW (comma or space separated, set in the gitignored
# mise.local.toml). Tests use placeholders (alice, bob, rev-ann). Without a
# registry (a fresh clone, CI) there is nothing to check.
#
# When the daemons run on a server, its registry alone learns new people.
# `check-logins.sh --list` prints the logins of the registry here, one per
# line. The script that installs magnum on the server runs that there and
# keeps the answer on this machine as server-logins, beside the registry.
# The check reads both.
set -eu
data="${XDG_DATA_HOME:-$HOME/.local/share}/magnum"
db="${MAGNUM_DB:-}"
if [ -z "$db" ]; then # the checkout's registry (MAGNUM_HOME), else the installed one
  for c in state/magnum.db "$data/magnum.db"; do
    if [ -f "$c" ]; then db="$c"; break; fi
  done
fi
mode="${1:-}"
theirs="$data/server-logins"
if [ "$mode" = --list ] || { [ ! -e "$theirs" ] && [ ! -L "$theirs" ]; }; then
  theirs=/dev/null
fi
have=1
if [ ! -f "$db" ] || ! command -v sqlite3 >/dev/null 2>&1; then
  have=0
  if [ "$mode" = --list ]; then
    echo "check-logins: no registry at $db (or no sqlite3)" >&2
    exit 1
  fi
  if [ "$theirs" = /dev/null ]; then
    echo "check-logins: no registry at $db (or no sqlite3): skipped"
    exit 0
  fi
fi
list="$(mktemp)"
trap 'rm -f "$list" "$list.raw" "$list.names" "$list.all"' EXIT
sql="
  SELECT author_login FROM prs WHERE author_login IS NOT NULL AND coalesce(author_type, 'User') = 'User'
  UNION SELECT value FROM prs, json_each(prs.assignees_json)
  UNION SELECT value FROM prs, json_each(prs.requested_reviewers_json) WHERE value NOT LIKE 'team:%'"
# A registry no daemon has open (its daemons run on another machine) has no
# WAL files, and a read-only open cannot make them: it is read as a file that
# does not change, but only with no WAL left over, whose rows that would miss.
# One that neither reads fails the check, never passes it.
if [ "$have" = 0 ]; then
  : > "$list.raw"
elif ! sqlite3 -readonly "$db" "$sql" > "$list.raw" 2>/dev/null &&
  { [ -s "$db-wal" ] || ! sqlite3 "file:$db?immutable=1" "$sql" > "$list.raw"; }; then
  echo "check-logins: cannot read the registry at $db" >&2
  exit 1
fi
if ! cat "$theirs" >> "$list.raw"; then
  echo "check-logins: cannot read $theirs" >&2
  exit 1
fi
# A line that is no login is left out: an empty one would match every file.
# A stray byte, NUL too, costs its own line and not the list.
LC_ALL=C tr '\000' ' ' < "$list.raw" > "$list.names"
LC_ALL=C sed -n -e 's/\[bot\]$//' -e '/^[A-Za-z0-9][A-Za-z0-9_-]*$/p' "$list.names" > "$list.raw"
LC_ALL=C sort -u "$list.raw" > "$list.all"
if [ "$mode" = --list ]; then
  cat "$list.all"
  exit 0
fi
skip="$(printf '%s %s' "${MAGNUM_OWN_LOGINS:-}" "${MAGNUM_LOGIN_ALLOW:-}" | tr ', ' '\n\n' | sed '/^$/d')"
if [ -n "$skip" ]; then
  printf '%s\n' "$skip" | /usr/bin/grep -vixF -f - "$list.all" > "$list" || true
else
  cp "$list.all" "$list"
fi
[ -s "$list" ] || exit 0
if git grep -qwiIF -f "$list" -- . ':!config.local.toml'; then
  echo "tracked files name people from the registry (use placeholders; MAGNUM_LOGIN_ALLOW exempts a login):"
  git grep -nwiIF -f "$list" -- . ':!config.local.toml' | cut -c1-200
  exit 1
fi
