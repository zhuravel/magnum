#!/bin/sh
# check-logins: this repository is public, and the people whose pull requests
# magnum reviews never agreed to appear in it. Fail when a tracked file names
# a human GitHub login from the local registry (PR authors, assignees,
# requested reviewers), except the logins in MAGNUM_OWN_LOGINS and
# MAGNUM_LOGIN_ALLOW (comma or space separated, set in the gitignored
# mise.local.toml). Tests use placeholders (alice, bob, rev-ann). Without a
# registry (a fresh clone, CI) there is nothing to check.
set -eu
db="${MAGNUM_DB:-}"
if [ -z "$db" ]; then # the checkout's registry (MAGNUM_HOME), else the installed one
  for c in state/magnum.db "${XDG_DATA_HOME:-$HOME/.local/share}/magnum/magnum.db"; do
    if [ -f "$c" ]; then db="$c"; break; fi
  done
fi
if [ ! -f "$db" ] || ! command -v sqlite3 >/dev/null 2>&1; then
  echo "check-logins: no registry at $db (or no sqlite3): skipped"
  exit 0
fi
list="$(mktemp)"
trap 'rm -f "$list" "$list.raw" "$list.all"' EXIT
sql="
  SELECT author_login FROM prs WHERE author_login IS NOT NULL AND coalesce(author_type, 'User') = 'User'
  UNION SELECT value FROM prs, json_each(prs.assignees_json)
  UNION SELECT value FROM prs, json_each(prs.requested_reviewers_json) WHERE value NOT LIKE 'team:%'"
# A registry no daemon has open (its daemons run on another machine) has no
# WAL files, and a read-only open cannot make them: it is read as a file that
# does not change, but only with no WAL left over, whose rows that would miss.
# One that neither reads fails the check, never passes it.
if ! sqlite3 -readonly "$db" "$sql" > "$list.raw" 2>/dev/null &&
  { [ -s "$db-wal" ] || ! sqlite3 "file:$db?immutable=1" "$sql" > "$list.raw"; }; then
  echo "check-logins: cannot read the registry at $db"
  exit 1
fi
sed -e 's/\[bot\]$//' -e '/^$/d' "$list.raw" | sort -u > "$list.all"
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
