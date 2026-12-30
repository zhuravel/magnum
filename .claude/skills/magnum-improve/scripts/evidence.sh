#!/usr/bin/env bash
# evidence.sh [--factory-since <since>] <since> <run-dir>
#
# Writes what magnum did since <since> (an RFC 3339 UTC time such as
# 2026-10-04T00:00:00Z, or "3d" for three days ago) into <run-dir>. The factory's tables and factory-reports.txt read
# from --factory-since instead, the loop's second cursor (runs.md's "factory since"; default: <since>):
#   evidence.md   the registry's numbers and lists, read-only, and at its end how often each rule of ../rules.txt
#                 shows in the reports ("Rules applied")
#   reports.txt   the review report directories written since then
#   gitlog.txt    magnum's own commits since then
#   claude-review-origin.txt   each rejected finding claude-review alone raised, with whether it matches a
#                 finding of the reviewer's report, a bullet of its Rejected list, or neither, and the text it
#                 matched
#   factory-reports.txt   the report directories of the factory's local review rounds written since then
#                 (<tasks>/<id>/local-review/<round>/reviews/<owner>/<repo>/<number>/<sha>)
# "Every answered thread" lists each thread of a PR once, from the PR's newest threads file: its class, the classes of
# the replies that are not magnum's in order ("fixed > won't fix"), and who replied last: agent (a reply that starts with
# an agent's tag, "(Claude)"), fixer or person.
# With a factory registry, evidence.md ends with the factory's tasks, the PRs they published, their local reviews,
# their waits and failures, its holds and alerts, the time per stage, the waits on you by cause, the take rate of the
# recommended answers by role, what they asked of the operator, and the liaison's notes (each task folder's notes.md,
# scrubbed by scrub.py in a process of its own, a note whose scrub takes over MAGNUM_SCRUB_TIMEOUT seconds left out:
# a finite number above 0, else 30).
# Then evidence.md has the skills and subagents of the Claude agents, per role: the skills the sessions started since
# <since> loaded, starred where magnum's prompts, skills or default config name them, and their subagent calls by
# model, read from the sessions' transcripts (MAGNUM_CLAUDE_PROJECTS replaces the projects folder Claude Code keeps
# them in; no path, prompt or session id is printed). After it, the environment values in transcripts: per role and day,
# the tool results that show a secret-looking variable of this environment, by its name and a class (empty, masked,
# VALUE), never a value.
# At its end evidence.md has the crashes: the crash reports macOS wrote since <since> of a process in a pane, one an agent
# CLI or a shell started, or magnum's own, grouped by app, signal and top frames with the parent process (for magnum's
# own also what ended it and its launchd job) and the roles at work then, and launchd's sandbox denials of the last day
# at most (log show, cut at MAGNUM_CRASH_LOG_TIMEOUT seconds: a finite number above 0, else 120). On Linux it has the
# core dumps coredumpctl lists. MAGNUM_CRASH_DIRS (folders separated by colons) and
# MAGNUM_EVAL_DIR replace the crash folders and the eval replays' folder, MAGNUM_CRASH_OS the system's name, and
# MAGNUM_CRASH_COREDUMPCTL the coredumpctl it runs (a path; one that is not there counts as no coredumpctl).
# It reads the registries read-only (sqlite3 -readonly, and mode=ro in the crash section) and never writes to them.
# server-evidence.sh runs it on the machine magnum works on, from a folder outside a checkout: MAGNUM_CHECKOUT names the
# checkout there (default: this script's own).
# It runs on macOS and on Linux: bash, sqlite3, git and python3 -I, which reads and writes every time, so no flag of date,
# stat or touch that only BSD's or only GNU's (or uutils') coreutils read is needed (selftest.sh runs it with each).
set -euo pipefail

usage="usage: evidence.sh [--factory-since <since>] <since> <run-dir>"
fsince=
args=()
while [[ $# -gt 0 ]]; do
	case $1 in
	--factory-since)
		[[ $# -ge 2 ]] || { echo "evidence.sh: --factory-since needs a since; $usage" >&2; exit 2; }
		fsince=$2
		shift 2 ;;
	-*) echo "evidence.sh: unknown flag $1; $usage" >&2; exit 2 ;;
	*) args+=("$1"); shift ;;
	esac
done
[[ ${#args[@]} -eq 2 ]] || { echo "evidence.sh: want <since> and <run-dir>; $usage" >&2; exit 2; }
since=${args[0]}
dir=${args[1]}
db=${MAGNUM_DB:-$HOME/.local/share/magnum/magnum.db}
reviews=${MAGNUM_REVIEWS:-$HOME/.local/share/magnum/reviews}
fdb=${MAGNUM_FACTORY_DB:-$HOME/.local/share/magnum/factory/factory.db}
adb=${MAGNUM_FACTORY_AGENTS_DB:-$(dirname "$fdb")/agents.db}
ftasks=${MAGNUM_FACTORY_TASKS:-$HOME/.local/share/magnum/factory/tasks}
repo=${MAGNUM_CHECKOUT:-$(cd "$(dirname "$0")/../../../.." && pwd)}

# The times are read and written by python3 -I, never by date, touch or stat, whose flags differ between macOS and
# Linux: the script runs on both.
#
# when prints a since as an RFC 3339 UTC time: "<n>d" is n days ago, and anything else but such a time is refused,
# since it goes into SQL as it is. The time must be a real one: Python reads it and prints it back unchanged (a month
# 13, an hour 99 and a February 31 do not parse, and a count of days past any date overflows).
when() {
	local t
	if t=$(python3 -I -c '
import re, sys
from datetime import datetime, timedelta, timezone
s, fmt = sys.argv[1], "%Y-%m-%dT%H:%M:%SZ"
try:
    m = re.fullmatch(r"([0-9]+)d", s)
    if m:
        print((datetime.now(timezone.utc) - timedelta(days=int(m.group(1)))).strftime(fmt))
    elif re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", s) and \
            datetime.strptime(s, fmt).strftime(fmt) == s:
        print(s)
    else:
        sys.exit(2)
except (ValueError, OverflowError):
    sys.exit(2)
' "$1" 2>/dev/null) && [[ -n $t ]]; then
		echo "$t"
	else
		echo "evidence.sh: '$1' is not a since (an RFC 3339 UTC time such as 2026-10-04T00:00:00Z, or 3d); $usage" >&2
		return 2
	fi
}

# newer_dirs <root> <depth> <pattern> <since> prints the folders <depth> levels below <root> whose path matches the
# glob <pattern> ("" for any) and that changed after <since>, newest first: no link followed, nothing for a <root>
# that is not there.
newer_dirs() {
	python3 -I -c '
import fnmatch, os, sys
from datetime import datetime, timezone
root, depth, pattern = sys.argv[1], int(sys.argv[2]), sys.argv[3]
since = datetime.strptime(sys.argv[4], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()
found = []
def walk(path, level):
    try:
        entries = list(os.scandir(path))
    except OSError:
        return
    for e in entries:
        try:
            if not e.is_dir(follow_symlinks=False):
                continue
            if level + 1 < depth:
                walk(e.path, level + 1)
            elif not pattern or fnmatch.fnmatchcase(e.path, pattern):
                mtime = e.stat(follow_symlinks=False).st_mtime
                if mtime > since:
                    found.append((int(mtime), e.path))
        except OSError:
            continue
walk(root, 0)
for _, path in sorted(found, reverse=True):
    print(path)
' "$@"
}
since=$(when "$since") || exit 2
fsince=$(when "${fsince:-$since}") || exit 2

# local_day prints the local date of a since: the --since of magnum stats and of magnum factory stats takes a date and no
# time, and the since's local date starts at or before it, west of UTC too.
local_day() {
	python3 -I -c '
import sys
from datetime import datetime, timezone
print(datetime.strptime(sys.argv[1], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).astimezone().strftime("%Y-%m-%d"))
' "$1"
}
mkdir -p "$dir"
out=$dir/evidence.md

q() { sqlite3 -readonly -header -markdown "$db" "$1"; }

# miss_from says where a miss row came from: a declined or argued finding of magnum's own that the
# retro judged missing_context at repo scope is also stored as a miss (so the notes curation takes it)
# with the declines row's source_url. Those are magnum's own threads, not what a human reviewer
# raised, and the Misses section counts them apart.
miss_from="case when exists (select 1 from declines d where d.source_url = misses.source_url)
	then 'declined finding' else 'comment' end"

# miss_origin is where a miss came from and where it went wrong (migration 0031): origin factory for a comment on a PR
# the factory published that its local review round missed, with the retro's stage (plan, code or review), and
# posted 1 for a comment only magnum's posted round caught: a miss of the factory's local review, never of magnum's
# review, which the review skill never learns from. A registry from before the migration has none of the columns.
miss_origin="'-' as origin, '-' as stage, 0 as posted"
if [[ $(sqlite3 -readonly "$db" "select count(*) from pragma_table_info('misses') where name = 'posted_caught'") == 1 ]]; then
	miss_origin="coalesce(origin, '-') as origin, coalesce(stage, '-') as stage, posted_caught as posted"
fi

# origin says where each rejected finding that claude-review alone raised came from. A claude-review.md report
# ends with a "Rejected" list: candidates the reviewer dropped itself, with its reason, and the judge re-judges them like
# any claim (skills/magnum-review/SKILL.md), so the ledger holds each one as a rejected finding with the
# reviewer as its only source. In one window about two thirds of the rejected rows of claude-review alone were
# such bullets, and the findings tables then read as a reviewer far less precise than it is. Neither the ledger
# (codex-judge.json) nor the registry marks them, so the row's title is matched against the reviewer's report:
# the cosine of their word stems, a title against a bullet's claim (its words before the first colon) or
# against a finding's heading ("Finding 2", "3.", "P2:"); the judge words its titles freely:
#   self       the best match is a bullet of the Rejected list, at 0.2 or more (a tie goes to the bullet);
#   reported   the best match is a finding of the report, at 0.3 or more;
#   unmatched  neither (a bullet the judge reworded past recognition, or something of the judge's own);
#   no report  the claude-review.md of the row's report directory is gone.
# It is a heuristic, not a fact: claude-review-origin.txt lists each row with the text it matched, to check by
# eye. A posted finding is not classified (its title matches a bullet about the same code as often as not). The
# first column is findings.id; the classes go to the SQL below as a VALUES list.
origin=$(mktemp "$dir/.origin.XXXXXX")
python3 - "$db" "$since" "$dir/claude-review-origin.txt" >"$origin" <<'PY' || {
import json, os, re, subprocess, sys

db, since, audit = sys.argv[1:4]
SELF_MIN, REPORTED_MIN = 0.2, 0.3
STOP = set("""the and for with without that this these those from into than then but not does did can could would
should may might will has have had are was were been being its their there here when while which what who whom also
only still new now more most other any all each such via per use used uses using make makes made get gets got one
two rather instead already even just""".split())
ITEM = re.compile(r"^\s*(?:[-*]|\d+[.)])\s+")
FINDING = re.compile(r"^(?:findings?\b|\d+[.):]\s|[A-Z]?\d+[.)]\s|P[0-3]\b|issue\s+\d)", re.I)


def sql(q):
    r = subprocess.run(["sqlite3", "-readonly", "-json", db, q], capture_output=True, text=True, check=True)
    return json.loads(r.stdout or "[]")


def stem(w):
    for suf in ("ing", "ed", "es", "s"):
        if w.endswith(suf) and len(w) - len(suf) >= 4:
            return w[: -len(suf)]
    return w


def toks(s):
    words = re.sub(r"[^a-z0-9]+", " ", s.lower()).split()
    return {stem(w) for w in words if len(w) > 2 and not w.isdigit() and w not in STOP}


def cos(a, b):
    return len(a & b) / ((len(a) * len(b)) ** 0.5) if a and b else 0.0


def lead(text):
    m = re.search(r":\s", text[:260])
    return text[: m.start()] if m else text[:260]


def parse(text):
    """The bullets of the report's Rejected section, and its findings: a section whose heading names one
    (Finding 2, 3., P2:), with its paragraphs, down to a heading of its own level or higher."""
    bullets, chunks = [], []
    in_rej, rej_level, root, root_level, para, cur = False, 0, "", 0, [], None

    def flush_para():
        nonlocal para
        if para and root:
            chunks.append((root + " " + " ".join(para))[:900])
        para = []

    def flush_bullet():
        nonlocal cur
        if cur is not None:
            bullets.append(cur)
        cur = None

    for line in text.splitlines():
        h = re.match(r"^(#{1,6})\s+(.*)$", line)
        if h:
            flush_para()
            flush_bullet()
            level, title = len(h.group(1)), h.group(2)
            if re.match(r"rejected\b", title, re.I):
                in_rej, rej_level, root = True, level, ""
                continue
            if in_rej and level <= rej_level:
                in_rej = False
            if in_rej:
                continue
            if FINDING.match(title):
                root, root_level = title, level
                chunks.append(title)
            elif root and level > root_level:
                pass  # a subsection of the finding
            elif level >= 2 and re.match(r"findings?\b", title, re.I):
                root, root_level = title, level
            else:
                root, root_level = "", 0
        elif in_rej:
            if ITEM.match(line):
                flush_bullet()
                cur = ITEM.sub("", line).strip()
            elif cur is not None and line.strip():
                cur += " " + line.strip()
        elif not line.strip():
            flush_para()
        else:
            para.append(line.strip())
    flush_para()
    flush_bullet()
    return bullets, chunks


def best(t, base, items, view):
    top, text = 0.0, ""
    for x in items:
        score = view(t, x) + (0.1 if base and base in x else 0.0)
        if score > top:
            top, text = score, x
    return top, text


def clip(s, n):
    return " ".join((s or "").split())[:n]


rows = sql(f"""select f.id, f.run_id, f.finding_id, f.verdict, coalesce(f.severity, '-') as pri, f.path, f.title,
                      r.report_path
               from findings f join runs r on r.id = f.run_id
               where f.sources_json = '["claude-review"]' and f.verdict = 'rejected' and f.created_at >= '{since}'
               order by f.id""")
reports, values, lines = {}, [], []
for r in rows:
    path = os.path.join(os.path.dirname(r["report_path"] or ""), "claude-review.md")
    if path not in reports:
        try:
            with open(path, encoding="utf-8", errors="replace") as f:
                reports[path] = parse(f.read())
        except OSError:
            reports[path] = None
    cls, score, text = "no report", 0.0, ""
    if reports[path] is not None:
        bullets, chunks = reports[path]
        t, base = toks(r["title"] or ""), os.path.basename(r["path"] or "")
        sb, tb = best(t, base, bullets, lambda t, x: max(cos(t, toks(lead(x))), 0.8 * cos(t, toks(x))))
        sr, tr = best(t, base, chunks, lambda t, x: cos(t, toks(lead(x))) if len(x) < 200 else 0.8 * cos(t, toks(x[:400])))
        if sb >= SELF_MIN and sb >= sr:
            cls, score, text = "self", sb, tb
        elif sr >= REPORTED_MIN:
            cls, score, text = "reported", sr, tr
        else:
            cls, score, text = "unmatched", max(sb, sr), tb if sb >= sr else tr
    values.append("(%d,'%s')" % (r["id"], cls))
    lines.append("\t".join([str(r["id"]), cls, "%.2f" % score, r["run_id"], r["finding_id"], r["verdict"], r["pri"],
                            clip(r["path"], 80), clip(r["title"], 100), clip(text, 160)]))
with open(audit, "w") as f:
    f.write("id\tclass\tscore\trun\tfinding\tverdict\tpri\tpath\ttitle\tmatched\n")
    f.write("\n".join(lines) + ("\n" if lines else ""))
print(",".join(values))
PY
	echo "evidence.sh: could not tell where claude-review's findings came from; the self columns stay empty" >&2
	: >"$origin"
}
cls=$(<"$origin")
rm -f "$origin"
cls=${cls:-"(0,'')"}
# with_cls prefixes a query with the class (cls.c) of each rejected finding claude-review alone raised (cls.id =
# findings.id).
with_cls="with cls(id, c) as (values $cls)"

# test_gap_posted is a CTE of the window's posted findings with their repository, their run's kind and tg, 1 for
# the test-gap class: a missing or ineffective test, magnum's most repeated finding. A title states the wrong
# result, so the class is matched by title words (globs on the lowercase title padded with a space at each end),
# read before any "(in the fix for <other title>)" part, which names another finding. The words were checked
# against the registry's titles: a bare "test" or "spec" is left out, since most titles with it name A/B tests,
# test data or a test that fails, which is no gap. Older findings have no title, so the counts are a lower bound.
test_gap_posted="test_gap_words(w) as (values ('*regression*'), ('*coverage*'), ('*untested*'), ('* no example*'),
        ('*negative example*'), ('*without failing*'), ('*the new test*'), ('* no test *'), ('* no tests *'),
        ('*missing test*'), ('*behavior test*'), ('* lack* test *'), ('* lack* tests *'), ('*tests miss*'),
        ('*specs miss*'), ('*tests do not*'), ('*specs do not*'), ('*does not test*'), ('*tests allow*'),
        ('*specs accept*'), ('*passes the tests*'), ('*removing * passes *'), ('*specs green*'), ('*tests green*'),
        ('*suite green*'), ('*checks green*'), ('* stay* green*')),
    test_gap_posted as (select f.id, f.pr_id, f.run_id, r.kind, rp.owner || '/' || rp.name as repo,
            f.title is null as untitled,
            exists (select 1 from test_gap_words where ' ' || lower(case when instr(f.title, ' (in the fix for') > 0
                then substr(f.title, 1, instr(f.title, ' (in the fix for') - 1) else f.title end) || ' ' glob w) as tg
        from findings f join runs r on r.id = f.run_id join prs p on p.id = f.pr_id join repos rp on rp.id = p.repo_id
        where f.verdict = 'posted' and f.created_at >= '$since')"

{
	echo "# magnum since $since"
	echo
	echo "The run log's measures line reads \`magnum stats --since $(local_day "$since") --json\` (landing.md): --since takes a"
	echo "date and no time, so the window may add the rounds of that day before the since."
	echo
	echo "## Rounds by kind and outcome (judge runs)"
	echo
	echo "A recovery names its cause, read from the engine.round_start event of its round (the PR's latest at or before"
	echo "the run): \`scheduled full pass\` (full_pass), \`audit pass\` (audit_pass), \`cold-cache fresh judge\` (a"
	echo "round.judge_fresh_cold event of the PR since its round_start before), \`judge session rotated\` (an"
	echo "agent.session_rotated event of a judge role there), else \`lost or parked judge\` (its session was gone or parked,"
	echo "or fresh sessions were asked for); \`no round_start event\` when the PR has none."
	echo
	q "with judge as (select r.id, r.kind, coalesce(r.outcome, r.state) as outcome, r.created_at,
	         'pr:' || rp.owner || '/' || rp.name || '#' || p.number as subject
	       from runs r join prs p on p.id = r.pr_id join repos rp on rp.id = p.repo_id
	       where r.role like '%judge%' and r.created_at >= '$since'),
	     starts as (select j.id, j.subject, e.at, e.data_json,
	         (select max(o.at) from events o where o.kind = 'engine.round_start' and o.subject = j.subject and o.at < e.at) as prev
	       from judge j left join events e on e.id = (select x.id from events x where x.kind = 'engine.round_start'
	         and x.subject = j.subject and x.at <= j.created_at order by x.at desc, x.id desc limit 1)
	       where j.kind = 'recovery'),
	     causes as (select s.id, case
	         when s.at is null then 'no round_start event'
	         when json_extract(s.data_json, '\$.full_pass') then 'scheduled full pass'
	         when json_extract(s.data_json, '\$.audit_pass') then 'audit pass'
	         when exists (select 1 from events c where c.subject = s.subject and c.at <= s.at and c.at > coalesce(s.prev, '')
	             and c.kind = 'round.judge_fresh_cold') then 'cold-cache fresh judge'
	         when exists (select 1 from events c where c.subject = s.subject and c.at <= s.at and c.at > coalesce(s.prev, '')
	             and c.kind = 'agent.session_rotated' and json_extract(c.data_json, '\$.role') like '%judge%')
	           then 'judge session rotated'
	         else 'lost or parked judge' end as cause
	       from starts s)
	   select j.kind || coalesce(': ' || c.cause, '') as kind, j.outcome, count(*) as runs
	   from judge j left join causes c on c.id = j.id group by 1, 2 order by 3 desc, 1, 2"
	echo
	echo "## Posted reviews"
	echo
	echo "A nudge run whose review id another run here carries has no row of its own."
	echo
	q "select substr(r.created_at, 1, 16) as at, rp.owner || '/' || rp.name || '#' || p.number as pr, r.round, r.kind,
	          r.review_event as event, json_extract(r.result_json, '\$.verdict') as verdict,
	          json_extract(r.result_json, '\$.findings') as findings, r.review_url as url
	   from runs r join prs p on p.id = r.pr_id join repos rp on rp.id = p.repo_id
	   where r.role like '%judge%' and r.outcome = 'posted' and r.created_at >= '$since'
	     and not (r.kind = 'nudge' and exists (select 1 from runs o
	           where o.review_id = r.review_id and o.id <> r.id and o.role like '%judge%' and o.outcome = 'posted'
	             and o.created_at >= '$since'))
	   order by r.created_at"
	echo
	echo "## Findings: verdict, reason and priority"
	echo
	echo "\`self\`: of those rejected rows, the ones claude-review alone raised that its report's own Rejected list"
	echo "holds (claude-review-origin.txt; a heuristic match, see evidence.sh). The reviewer dropped those itself and"
	echo "the judge only re-checked them: leave them out when you judge a reviewer's precision."
	echo
	q "$with_cls select f.verdict, coalesce(f.reason_code, '-') as reason, coalesce(f.severity, '-') as pri,
	          count(*) as n, coalesce(sum(f.verdict = 'rejected' and cls.c = 'self'), 0) as self
	   from findings f left join cls on cls.id = f.id
	   where f.created_at >= '$since' group by 1, 2, 3 order by 1, 4 desc"
	echo
	echo "## Posted findings by source"
	q "select sources_json as sources, coalesce(severity, '-') as pri, count(*) as n
	   from findings where verdict = 'posted' and created_at >= '$since' group by 1, 2 order by 3 desc"
	echo
	echo "## Recurring posted classes per repository"
	echo
	echo "The test-gap class (test_gap_posted in evidence.sh: title words such as regression, coverage, no example,"
	echo "without failing, specs green; a lower bound). \`first reviews\` is the class's share of the findings of initial"
	echo "rounds, the measure of a rule at the source (lenses.md, lens 9). \`rounds of test gaps only\` are the rounds whose"
	echo "posted findings all have a title and all are test gaps: a test written up front would have left them clean."
	echo
	q "with $test_gap_posted,
	     rounds as (select repo, run_id, pr_id, count(*) = sum(tg) and sum(untitled) = 0 as only_tg
	         from test_gap_posted group by 1, 2, 3)
	   select p.repo as repository, count(distinct p.pr_id) as \"PRs with findings\", count(*) as posted,
	          count(distinct case when p.tg then p.pr_id end) as \"test-gap PRs\", sum(p.tg) as \"test gaps\",
	          sum(p.tg and p.kind = 'initial') || '/' || sum(p.kind = 'initial') as \"first reviews: test gaps/posted\",
	          (select count(*) from rounds r where r.repo = p.repo and r.only_tg) as \"rounds of test gaps only\",
	          (select count(distinct r.pr_id) from rounds r where r.repo = p.repo and r.only_tg) as \"their PRs\"
	   from test_gap_posted p group by 1 order by 3 desc, 1"
	echo
	echo "How the authors answered the test gaps: the outcome of each finding's latest answer (declines.finding_row_id)."
	echo
	q "with $test_gap_posted,
	     answers as (select d.finding_row_id as id, d.outcome from declines d
	         where d.id = (select max(o.id) from declines o where o.finding_row_id = d.finding_row_id))
	   select p.repo as repository, coalesce(a.outcome, 'no answer') as answer, count(*) as \"test gaps\"
	   from test_gap_posted p left join answers a on a.id = p.id where p.tg group by 1, 2 order by 1, 3 desc, 2"
	echo
	echo "## Fixer trial"
	echo
	echo "The fixer fixes the same defect in the PR's own lines too and names each extra site with \", also at"
	echo "<path>:<line>\" in its Fixed-in reply (skills/magnum-fix/SKILL.md, section 5, a trial since 2026-10-26). For each"
	echo "fix run of the window that pushed: the \"Fixed in <sha7>\" replies to the commits its report lists under"
	echo "\`## Pushed\`, read from the review-threads.json of the PR's next posted round (a reply is cut at 600 characters,"
	echo "which may hide its \"also at\"), and that round's findings tagged \"(missed earlier)\" or \"(in the fix for\", with"
	echo "those on a path a posted finding of the round the fix answered named: a repeat where the fix worked. The table"
	echo "lists the runs with an \"also at\" reply or a tagged finding after them, and those with no posted round after them."
	echo "The fix runs split at a PR's handover to the factory (DECISIONS \"The fix data's readers split at the flip\"): a PR"
	echo "whose owner row names the factory counts magnum's runs before its flip and the factory's from it, from the"
	echo "factory's agents store; a PR with none, magnum's whole. A factory run its fixer's pause ended, marked continued"
	echo "because its turn went on in a new run, is no fix run of its own: the turn counts once, in the run it went on in."
	echo "Nor is a factory run whose prompt never went out (no submitted_at: a crash orphaned it before the lane recorded it)."
	echo "A factory run whose prompt held its push for the cycle's local review (\"push nothing, post no reply\") and that no"
	echo "later turn went on from is the held turn of a cycle that stopped before its push: a fix run that pushed nothing,"
	echo "though its report lists its commits under \`## Pushed\` as the held prompt asks."
	echo
	python3 - "$db" "$since" "$adb" <<'PY' || echo "(the fixer trial could not be read: see the error evidence.sh printed)"
import json, os, re, subprocess, sys
from datetime import datetime

db, since, adb = sys.argv[1:4]


def sql(q, path=None):
    res = subprocess.run(["sqlite3", "-readonly", "-json", path or db, q], capture_output=True, text=True, check=True)
    return json.loads(res.stdout or "[]")


def ts(s):
    """An RFC 3339 time as the registries write it (a Z or an offset, up to nanoseconds), as a datetime."""
    s = re.sub(r"(\.\d{6})\d+", r"\1", (s or "").replace("Z", "+00:00"))
    return datetime.fromisoformat(s)


def flips():
    """When the factory's records of each PR it fixes begin, by magnum's PR id: its owner row's flip (a returning
    row's flip it returns from)."""
    out = {}
    for row in sql("select key, value from kv where key like 'pr.%.fix_owner'"):
        m = re.fullmatch(r"pr\.(\d+)\.fix_owner", row["key"])
        o = json.loads(row["value"])
        at = o.get("flipped") if o.get("owner") == "returning" and o.get("flipped") else o.get("at")
        if m and at:
            out[int(m.group(1))] = ts(at)
    return out


PAGE = re.compile(r"https://github\.com/([^/]+)/([^/]+)/pull/(\d+)$")


def read(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            return f.read()
    except (OSError, TypeError):
        return None


SHA = re.compile(r"([0-9a-f]{7,40})\s")
FIXED_IN = re.compile(r"\W*fixed in `?([0-9a-f]{7,40})\b", re.I)
ALSO_AT = re.compile(r"\balso at\b", re.I)
MISSED, FALLOUT = "(missed earlier)", "(in the fix for"
# HELD is in the prompt of every fixer turn whose push waits for the factory's local review (prompts/fix.md's HoldPush
# branch, the factory's localFixText). Its report lists the commits under ## Pushed though nothing went out; a held
# run no later turn of its cycle went on from (marked continued) is a cycle that stopped before its push.
HELD = "push nothing, post no reply"


def pushed(report):
    """The commits a fix report lists under ## Pushed, by their first 7 characters."""
    out, on = set(), False
    for line in (report or "").splitlines():
        if line.startswith("## "):
            on = line.strip() == "## Pushed"
        elif on and (m := SHA.match(line)):
            out.add(m.group(1)[:7])
    return out


def replies(path, shas):
    """The Fixed-in replies to one of shas in a threads file and those of them naming "also at", or None unread."""
    try:
        threads = json.loads(read(path) or "")
    except ValueError:
        return None
    n = also = 0
    for t in threads if isinstance(threads, list) else threads.get("threads", []):
        for r in t.get("replies") or []:
            m = FIXED_IN.match(r.get("body") or "")
            if m and m.group(1)[:7] in shas:
                n += 1
                also += bool(ALSO_AT.search(r["body"]))
    return n, also


quoted = since.replace("'", "''")
flip = flips()
fixes = [f for f in sql(f"""select r.id, r.pr_id, r.created_at, r.report_path, rp.owner || '/' || rp.name || '#' || p.number as pr
                from runs r join prs p on p.id = r.pr_id join repos rp on rp.id = p.repo_id
                where r.kind = 'fix' and r.created_at >= '{quoted}' order by r.created_at""")
         if f["pr_id"] not in flip or ts(f["created_at"]) < flip[f["pr_id"]]]
if flip and os.path.isfile(adb):
    for f in sql(f"""select r.id, r.created_at, r.report_path, r.prompt_text, p.url from runs r join prs p on p.id = r.pr_id
                     join repos rp on rp.id = p.repo_id
                     where r.kind = 'fix' and rp.owner = 'factory-fix' and rp.name = 'fix' and r.created_at >= '{quoted}'
                       and coalesce(r.outcome, '') <> 'continued' and r.submitted_at is not null""", adb):
        m = PAGE.match(f["url"] or "")
        if not m:
            continue
        owner, name, number = m.group(1), m.group(2), int(m.group(3))
        mine = sql(f"""select p.id from prs p join repos rp on rp.id = p.repo_id
                       where rp.owner = '{owner.replace("'", "''")}' and rp.name = '{name.replace("'", "''")}' and p.number = {number}""")
        if not mine or mine[0]["id"] not in flip or ts(f["created_at"]) < flip[mine[0]["id"]]:
            continue
        fixes.append({"id": f["id"], "pr_id": mine[0]["id"], "created_at": f["created_at"], "report_path": f["report_path"],
                      "pr": f"{owner}/{name}#{number}", "held": HELD in (f["prompt_text"] or "")})
    fixes.sort(key=lambda f: ts(f["created_at"]))
prs = ",".join(sorted({str(int(f["pr_id"])) for f in fixes})) or "0"
found = {}
for f in sql(f"select run_id, title, path from findings where verdict = 'posted' and pr_id in ({prs})"):
    found.setdefault(f["run_id"], []).append(f)
# A round's nudge or model-fallback run is posted too, with its first run's review id and none of the findings,
# which the round stores on its first run only: the runs of one review are one round, named by the earliest, with
# the findings of all of them.
judges, review = [], {}
for j in sql(f"""select id, pr_id, round, created_at, report_path, review_id from runs
                 where role like '%judge%' and outcome = 'posted' and pr_id in ({prs}) order by created_at, id"""):
    key = j["id"] if j["review_id"] is None else (j["pr_id"], j["review_id"])
    if key in review:
        review[key]["findings"] += found.get(j["id"], [])
        continue
    review[key] = j | {"findings": list(found.get(j["id"], []))}
    judges.append(review[key])

rows, rounds = [], {}
n_pushed = n_replies = n_also = unread = waiting = 0
for fx in fixes:
    shas = set() if fx.get("held") else pushed(read(fx["report_path"]))  # a held run left unmarked pushed nothing
    if not shas:
        continue
    n_pushed += 1
    mine = [j for j in judges if j["pr_id"] == fx["pr_id"]]
    nxt = next((j for j in mine if j["created_at"] > fx["created_at"]), None)
    if nxt is None:
        waiting += 1
        rows.append([fx["pr"], fx["id"], fx["created_at"][:16], len(shas), "-", "-", "none yet", "-", "-", "-", "-"])
        continue
    prev = [j for j in mine if j["created_at"] < fx["created_at"]]
    answered = {f["path"] for f in prev[-1]["findings"]} if prev else set()
    new = nxt["findings"]
    tagged = [f for f in new if MISSED in (f["title"] or "") or FALLOUT in (f["title"] or "")]
    missed = sum(MISSED in f["title"] for f in tagged)
    fallout = sum(FALLOUT in f["title"] for f in tagged)
    same = sum(f["path"] in answered for f in tagged)
    rounds[nxt["id"]] = (len(new), missed, fallout, same)
    got = replies(os.path.join(os.path.dirname(nxt["report_path"] or ""), "review-threads.json"), shas)
    if got is None:
        unread += 1
        n = also = "-"
    else:
        n, also = got
        n_replies += n
        n_also += also
    if (got and also) or tagged:
        rows.append([fx["pr"], fx["id"], fx["created_at"][:16], len(shas), n, also, f"{nxt['id']} (r{nxt['round']})",
                     len(new), missed, fallout, same])

total = [sum(r[i] for r in rounds.values()) for i in range(4)]
note = f" ({unread} next rounds have no threads file)" if unread else ""
print(f'Fixer trial: {len(fixes)} fix runs, {n_pushed} pushed. Fixed-in replies to their commits: {n_replies}, '
      f'{n_also} naming "also at"{note}. The next posted rounds ({len(rounds)}): {total[0]} findings, {total[1]} '
      f'"{MISSED}" and {total[2]} "{FALLOUT}", {total[3]} of those on a path a finding of the answered round named. '
      f'Without a posted round after them: {waiting}.')
print()
if rows:
    print("| PR | fix run | at | commits | Fixed-in replies | also at | next round | findings | missed earlier | in the fix for | on an answered path |")
    print("|---|---|---|---|---|---|---|---|---|---|---|")
    for r in rows:
        print("| " + " | ".join(str(x) for x in r) + " |")
else:
    print('No fix run of the window has an "also at" reply or a tagged finding after it.')
PY
	echo
	echo "## claude-review alone: what its rejected findings are (priority)"
	echo
	echo "The findings whose only source is claude-review. A rejected one is \`reported\` when it matches a finding"
	echo "of the reviewer's report (the judge's rejection of something the reviewer reported), \`self\` when it"
	echo "matches a bullet of the report's Rejected list, \`unmatched\` when neither (a bullet reworded past"
	echo "recognition, or the judge's own), \`no report\` when the report is gone. The reviewer's precision lies"
	echo "between posted / (posted + reported + unmatched) and posted / (posted + reported)."
	echo
	q "$with_cls select coalesce(f.severity, '-') as pri,
	          sum(f.verdict = 'posted') as posted,
	          sum(f.verdict = 'rejected' and cls.c = 'reported') as \"rejected (reported)\",
	          sum(f.verdict = 'rejected' and cls.c = 'self') as \"rejected (self)\",
	          sum(f.verdict = 'rejected' and cls.c = 'unmatched') as \"rejected (unmatched)\",
	          sum(f.verdict = 'rejected' and cls.c = 'no report') as \"rejected (no report)\"
	   from findings f left join cls on cls.id = f.id
	   where f.sources_json = json_array('claude-review') and f.created_at >= '$since' group by 1 order by 1"
	echo
	echo "## Role minutes (submitted to ended)"
	q "select role, kind, count(*) as runs,
	          round(avg((julianday(ended_at) - julianday(submitted_at)) * 1440), 1) as avg_min,
	          round(max((julianday(ended_at) - julianday(submitted_at)) * 1440), 1) as max_min
	   from runs where submitted_at is not null and ended_at is not null and created_at >= '$since'
	   group by 1, 2 order by 1, 2"
	echo
	echo "## Misses (retro)"
	echo
	echo "\`raised\` is what magnum did with the point: none (it never raised it), rejected (its judge dropped it) or covered"
	echo "(the judge dropped it as a duplicate or as covered: a thread had the point already, so it is no wrong rejection)."
	echo
	q "select class, coalesce(scope, '-') as scope, coalesce(severity, '-') as pri,
	          case when raised = 'rejected' and reason_code in ('duplicate', 'covered') then 'covered' else raised end as raised, state, $miss_from as \"from\",
	          $miss_origin, count(*) as n
	   from misses where created_at >= '$since' group by 1, 2, 3, 4, 5, 6, 7, 8, 9 order by 10 desc"
	q "select substr(created_at, 1, 10) as at, severity as pri, scope, $miss_from as \"from\", $miss_origin, title, lesson
	   from misses where class = 'miss' and created_at >= '$since' order by created_at"
	echo
	echo "## Warn and error events by kind"
	q "select level, kind, count(*) as n, max(substr(at, 1, 16)) as last
	   from events where level in ('warn', 'error') and at >= '$since' group by 1, 2 order by 3 desc limit 40"
	echo
	echo "## Warn and error events by day (UTC)"
	echo
	echo "Each day's warn and error events, and its kinds by count, the most first (\"(error)\" marks an error kind; past"
	echo "the first 8 the rest are counted): an outage's burst shows as one day."
	echo
	python3 - "$db" "$since" <<'PY'
import collections, json, subprocess, sys

db, since = sys.argv[1:3]
res = subprocess.run(["sqlite3", "-readonly", "-json", db,
                      "select substr(at, 1, 10) as day, level, kind, count(*) as n from events "
                      f"where level in ('warn', 'error') and at >= '{since}' group by 1, 2, 3"],
                     capture_output=True, text=True, check=True)
days = collections.defaultdict(lambda: {"warn": 0, "error": 0, "kinds": []})
for r in json.loads(res.stdout or "[]"):
    d = days[r["day"]]
    d[r["level"]] += r["n"]
    d["kinds"].append((-r["n"], r["kind"] + (" (error)" if r["level"] == "error" else "")))
print("| day | warn | error | kinds |\n|---|---|---|---|")
for day in sorted(days):
    d = days[day]
    kinds = sorted(d["kinds"])
    shown = ", ".join(f"{k} {-n}" for n, k in kinds[:8]) + (f", {len(kinds) - 8} more kinds" if len(kinds) > 8 else "")
    print(f"| {day} | {d['warn']} | {d['error']} | {shown} |")
if not days:
    print("| - | 0 | 0 | - |")
PY
	echo
	echo "## Operator requests (what the operator did by hand)"
	q "select kind, state, count(*) as n from requests where created_at >= '$since' group by 1, 2 order by 3 desc"
	echo
	echo "## PRs that need attention or retry now"
	q "select rp.owner || '/' || rp.name || '#' || p.number as pr, p.state, p.attempts,
	          substr(coalesce(p.last_error, ''), 1, 160) as last_error
	   from prs p join repos rp on rp.id = p.repo_id
	   where p.gh_state = 'OPEN' and (p.state = 'needs_attention' or p.attempts > 0 or p.last_error is not null)
	   order by p.state, p.attempts desc"
} >"$out"

# Report directories touched since then, newest first.
newer_dirs "$reviews" 4 "" "$since" >"$dir/reports.txt" || true
# The factory's local review rounds keep the same report directories, under each task's folder, since the factory's
# own since.
newer_dirs "$ftasks" 8 '*/local-review/*/reviews/*' "$fsince" >"$dir/factory-reports.txt" || true

# Every reply to magnum's threads: the newest review-threads.json of each PR
# reviewed since then. The PR is the one its threads' URLs name, not the
# folder: a fix cycle keeps a copy of the file in a folder of its own
# (factory-fix/fix/<n>/<sha>), which listed the PR twice. The class is magnum's keyword guess only, made when the
# round wrote the file (an older round, an older classifier); people answer in
# free form (a score such as "Net: -3", a deferral, an argument), so the
# declined-findings lens reads each reply and decides its meaning itself. A
# thread says when magnum posted its finding (created_at) and in which review
# (review_id, joined to the run that posted it), and each reply when it was
# written (its created_at, absent in a file written before replies carried
# it): the table shows the answer's time and the skill hash the posting run
# named in its prompt, and says how many threads lack either; "current skill" marks a
# finding whose run named the skill copy (<state>/skill/<hash>/SKILL.md) that
# the running daemon's rounds name: the newest judge run since the daemon
# loaded its prompts (kv daemon.prompts_loaded_at) tells which. Right after a
# restart no judge has run yet; then, when nothing changed on disk since the
# daemon loaded (kv daemon.prompts_changed absent), the hash is the first 12
# hex characters of the SHA-256 of $repo/skills/magnum-review/SKILL.md, the
# name the daemon gave its copy, and the summary says so. "net" is the score
# the author's last reply gives the fix ("Net +3", "Net: -2", "net 0", "Low
# priority (Net 0)"; a minus may be U+2212), as "+3", "-2", "0" or "+0.5",
# empty when the reply names none. "by" says who replied, in order: "fixer"
# for magnum's fixer, which posts as the PR's author and ends every reply
# with <!-- magnum:fix --> (skills/magnum-fix/SKILL.md), "own" for magnum's
# reviewer (the factory's seen note too, whoever's login it has: it answers
# nothing), "agent" for a reply that starts with an agent's tag ("(Claude)",
# "[Codex]"), "person" for anyone else, and "person?" for a reply the file cut
# at 600 characters without the marker in what it kept, which may still be
# the fixer's. A marked reply counts as an answer even when the file calls
# it own (a watch that posts as the fixer's login). A thread whose last
# reply is magnum's own with kind "rebuttal" reads "rebutted, unanswered" in
# both the class and the "last reply by" columns: the author never answered
# the rebuttal, and the reply shown (the last by anyone else) is the one it
# answered, which a class such as "fixed" would otherwise present as the
# thread's end. The class is else the last reply's by anyone else, or "fixed"
# when that reply, classed other, answers another person and its author's
# earlier fix stands (answer, as pipeline's threadAnswer reads it). "classes
# in order" holds the class of every reply that is not magnum's, so a fix
# followed by a decline of the rest shows as both.
python3 - "$dir/reports.txt" "$db" "$repo" >>"$out" <<'PY'
import hashlib, json, os, re, subprocess, sys, collections
PR_URL = re.compile(r"https?://[^/]+/[^/]+/[^/]+/pull/\d+")
latest = {}  # PR (its URL, or the report's folder for threads without one) -> (the file's time, its threads)
for d in open(sys.argv[1]).read().splitlines():
    path = os.path.join(d, "review-threads.json")
    try:
        at = os.stat(path).st_mtime
        with open(path) as f:
            threads = json.load(f)
    except (OSError, ValueError):
        continue
    threads = threads if isinstance(threads, list) else threads.get("threads", [])
    url = next((m.group(0) for m in (PR_URL.match(t.get("url") or "") for t in threads) if m), None)
    pr = url or os.path.dirname(d)
    if pr not in latest or at > latest[pr][0]:
        latest[pr] = (at, threads)

def sql(q):
    try:
        res = subprocess.run(["sqlite3", "-readonly", "-json", sys.argv[2], q], capture_output=True, text=True, check=True)
        return json.loads(res.stdout or "[]")
    except Exception:
        return []

def skill(fragment):
    m = re.match(r"([0-9a-f]{12})/SKILL\.md", fragment or "")
    return m.group(1) if m else None

NET = re.compile(r"\bnet\b:?\s*([-+−]?)\s*(\d+(?:\.\d+)?)(?!\w)", re.I)

def net(body):
    m = NET.search(body or "")
    if not m:
        return ""
    num = m.group(2)
    if float(num) == 0:
        return "0"
    return ("-" if m.group(1) in ("-", "−") else "+") + num

frag = "case when instr(prompt_text, '/skill/') > 0 then substr(prompt_text, instr(prompt_text, '/skill/') + 7, 21) end"
posted = {}  # review id -> [run id, round, kind, skill]: the first run that names the review
for r in sql(f"select id, review_id, round, kind, {frag} as skill from runs where review_id is not null order by id"):
    p = posted.setdefault(r["review_id"], [r["id"], r["round"], r["kind"], None])
    p[3] = p[3] or skill(r["skill"])
cur = sql(f"""select {frag} as skill from runs where role like '%judge%' and instr(prompt_text, '/skill/') > 0
              and created_at >= (select value from kv where key = 'daemon.prompts_loaded_at') order by id desc limit 1""")
current, from_file = (skill(cur[0]["skill"]) if cur else None), False
changed = sql("select count(*) as n from kv where key = 'daemon.prompts_changed'")
if not cur and changed and changed[0]["n"] == 0:
    try:
        with open(os.path.join(sys.argv[3], "skills", "magnum-review", "SKILL.md"), "rb") as f:
            current, from_file = hashlib.sha256(f.read()).hexdigest()[:12], True
    except OSError:
        pass

FIX = "<!-- magnum:fix -->"
REBUTTED = "rebutted, unanswered"
SEEN = re.compile(r"<!-- magnum:reply run=seen-\S+ kind=ack -->")
# The tag an agent puts before its replies, as the reply classifier drops it (internal/pipeline/replies.go).
AGENT = re.compile(r"\s*[(\[](?:claude|codex|copilot|cursor|gemini|devin|agent|bot|ai)(?:[ -][a-z]+)?[)\]]", re.I)

# A reply that may take an earlier fix back, as the classifier's replyUndoes reads it.
UNDOES = re.compile(r"\b(?:revert(?:ed|ing)?|taken\s+back|t(?:ook|aken)\b.*\b(?:back|out)|undid|undone|rolled\s+back|"
                    r"not\s+(?:yet\s+)?fixed)\b", re.I)

def who(r):
    body = r.get("body") or ""
    if FIX in body:
        return "fixer"
    if r.get("own") or SEEN.search(body):
        return "own"
    if AGENT.match(body):
        return "agent"
    return "person?" if r.get("truncated") else "person"

def answer(replies):
    """The class of a thread's last reply that is not magnum's, or fixed when that reply, classed other, answers another
    person and its author's earlier fix stands: no rebuttal of magnum's, no other verdict of theirs and no word that takes it back came after it."""
    n = max(i for i, r in enumerate(replies) if who(r) != "own")
    last, asked = replies[n], False
    cls = last.get("class") or "-"
    if cls != "other" or UNDOES.search(last.get("body") or ""):
        return cls
    for r in reversed(replies[:n]):
        if who(r) == "own":
            if (r.get("kind") or "rebuttal") == "rebuttal":
                return cls
        elif r.get("author") != last.get("author"):
            asked = True
        elif r.get("class") != "other" or UNDOES.search(r.get("body") or ""):
            return "fixed" if asked and r.get("class") == "fixed" else cls
    return cls

guess, by, rows, unanswered, under_current = collections.Counter(), collections.Counter(), [], 0, 0
untimed, no_skill, no_run = 0, 0, 0
for pr, (_, threads) in sorted(latest.items()):
    for t in threads:
        replies = t.get("replies") or []
        theirs = [r for r in replies if who(r) != "own"]
        own = len(replies) - len(theirs)
        if not theirs:
            unanswered += 1
            continue
        last = theirs[-1]
        rebutted = who(replies[-1]) == "own" and replies[-1].get("kind") == "rebuttal"
        cls = REBUTTED if rebutted else answer(replies)
        order = " > ".join(r.get("class") or "-" for r in theirs)
        repliers = []
        for r in replies:
            if not repliers or repliers[-1] != who(r):
                repliers.append(who(r))
        guess[cls] += 1
        at = (t.get("created_at") or "-").replace("T", " ")[:16]
        answered = (last.get("created_at") or "-").replace("T", " ")[:16]
        untimed += answered == "-"
        run = posted.get(t.get("review_id"))
        where = f"run {run[0]}, r{run[1]} {run[2]}" if run else "-"
        sk = (run[3] if run else None) or "-"
        no_run += not run
        no_skill += bool(run) and sk == "-"
        if run and current and run[3] == current:
            at += ", current skill"
            under_current += 1
        text = " ".join((last.get("body") or "").split())[:400].replace("|", "/")
        by[REBUTTED if rebutted else who(last)] += 1
        rows.append(f"| {cls} | {order} | {net(last.get('body'))} | {len(theirs)}/{own} | {', '.join(repliers)} | {at} | {answered} | {sk} | {where} | {t.get('finding','')[:90]} | {t.get('location','')} | {t.get('url','')} | {text} |")
print("\n## Replies to magnum's threads (latest round per PR)\n")
skill_note = f", {under_current} of them posted under the current skill" if current else ""
if from_file:
    skill_note += f" ({current}, from SKILL.md: no judge ran since the restart)"
print(f"{len(rows)} answered threads{skill_note}, {unanswered} without a reply. The class is a keyword guess made at round time, not a verdict:")
print("read every reply below and decide what it says. A thread whose last reply is magnum's own rebuttal reads \"rebutted, unanswered\" in the")
print("class and \"last reply by\" columns: the author has not answered it, and the reply shown is the author's earlier one, which the rebuttal")
print("answered. \"(here)\" and \"follow-up\" in a reply mark a deferral (\"fixed (here) ... template follow-up\": part of the work is done and the")
print("rest waits for a later change), not a fix. \"classes in order\" holds the class of every reply that is not magnum's: \"fixed > won't fix\"")
print("fixed the finding and declined a further case. \"agent\" is a reply that starts with an agent's tag such as \"(Claude)\".\n")
print("\"answered\" is when the reply shown was written (its created_at); \"skill\" is the hash of the skill copy that the run that")
print("posted the finding named in its prompt (<state>/skill/<hash>/SKILL.md), the skill version to read a reply against.")
def one(n, single, plural):
    return single if n == 1 else plural

gaps = []
if untimed:
    gaps.append(f"{untimed} {one(untimed, 'comes', 'come')} from a threads file written before replies carried their time (answered `-`)")
if no_skill:
    gaps.append(f"the registry's runs hold no skill hash for {no_skill} (no run of {one(no_skill, 'its', 'their')} review names a skill copy: skill `-`)")
if no_run:
    gaps.append(f"{no_run} {one(no_run, 'has', 'have')} no run in the registry that posted {one(no_run, 'its', 'their')} review (round and skill `-`)")
if gaps:
    print("Of the answered threads, " + "; ".join(gaps) + ".")
print()
print("| class at round time | threads |\n|---|---|")
for k, v in guess.most_common():
    print(f"| {k} | {v} |")
print("\n| last reply by | threads |\n|---|---|")
for k, v in by.most_common():
    print(f"| {k} | {v} |")
print("\n### Every answered thread\n")
print("| class at round time | classes in order | net | replies theirs/own | by | posted (UTC) | answered (UTC) | skill | round | finding | where | thread | last reply (first 400 chars) |")
print("|---|---|---|---|---|---|---|---|---|---|---|---|---|")
print("\n".join(rows) or "| - | - | - | - | - | - | - | - | - | - | - | - | - |")
PY

# How often each review rule shows in the reports: the phrase counts of rules.txt (one `<rule> | <pattern>` line
# per rule, in the skill directory beside SKILL.md; the file explains its patterns). For each rule, the report
# directories of reports.txt where the pattern matches the posted review (review.json: the body and the inline
# comments), a judge's result file (*-judge.json: every string in it) or claude-review.md, and the posted reviews
# (a review.json whose judge result says status "posted") whose own text matches. A rule that stays at 0 for
# three runs is a candidate for a cut when the skill is at its byte cap. The counts are phrase hits, not proof
# that the rule was applied or that it paid.
python3 - "$dir/reports.txt" "$(dirname "$0")/../rules.txt" >>"$out" <<'PY'
import glob, json, os, re, sys

def strings(v):
    if isinstance(v, str):
        yield v
    elif isinstance(v, dict):
        for x in v.values():
            yield from strings(x)
    elif isinstance(v, list):
        for x in v:
            yield from strings(x)

def load(path):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError):
        return None

def text(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            return f.read()
    except OSError:
        return ""

rules, problems = [], []
try:
    with open(sys.argv[2], encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            name, sep, pat = line.partition(" | ")
            if not sep or not name.strip() or not pat.strip():
                problems.append(f"rules.txt line {n} is not `<rule> | <pattern>`")
                continue
            try:
                rules.append([name.strip(), re.compile(pat.strip()), 0, 0])
            except re.error as e:
                problems.append(f"rules.txt line {n}: pattern does not compile ({e})")
except OSError:
    problems.append("rules.txt is missing")

dirs, posted = open(sys.argv[1]).read().split(), 0
for d in dirs:
    review = load(os.path.join(d, "review.json"))
    body = ""
    if isinstance(review, dict):
        body = "\n".join([review.get("body") or ""] + [c.get("body") or "" for c in review.get("comments") or [] if isinstance(c, dict)])
    judges = [load(p) for p in sorted(glob.glob(os.path.join(d, "*-judge.json")))]
    is_posted = isinstance(review, dict) and any(isinstance(j, dict) and j.get("status") == "posted" for j in judges)
    posted += is_posted
    other = text(os.path.join(d, "claude-review.md")) + "\n" + "\n".join("\n".join(strings(j)) for j in judges)
    for r in rules:
        hit = r[1].search(body)
        r[2] += bool(hit or r[1].search(other))
        r[3] += bool(hit and is_posted)

print("\n## Rules applied (rules.txt)\n")
print(f"{len(dirs)} report directories, {posted} posted reviews. A count is the reports whose posted review, judge result or claude-review.md")
print("holds the rule's phrase, and the posted reviews whose own text does: a phrase hit, not proof that the rule was applied.")
print("A rule at 0 for three runs in a row is a cut candidate when the skill is at its byte cap.\n")
for p in problems:
    print(f"- {p}")
if problems:
    print()
print("| rule | report dirs | posted reviews |\n|---|---|---|")
for name, _, d, p in rules:
    print(f"| {name} | {d} | {p} |")
if not rules:
    print("| - | - | - |")
PY

# The factory (magnum factory): its local review is a blind round before the PR exists, so magnum's retro never
# sees it. People's comments on a PR it published, after opened_at, are misses of that local review (lenses.md,
# lens 0), and its waits, failures, holds, stage times, questions and the liaison's notes are the factory lens's
# input (lens 13). Every factory table reads from the factory's own since (fsince, --factory-since).
if [[ -f $fdb ]]; then
	fq() { sqlite3 -readonly -header -markdown "$fdb" "$1"; }
	fdate=$(local_day "$fsince")
	{
		echo
		echo "## Factory tasks (updated since $fsince)"
		echo
		echo "The factory's tables read from the factory's own since (--factory-since, runs.md's \"factory since\"), the"
		echo "tables above from $since. Lens 13's stats of the tasks started since then (--since takes a date and no time,"
		echo "so they may add the tasks started earlier that day): \`magnum factory stats --since $fdate --markdown\`"
		echo
		fq "select id, coalesce(jira_key, '-') as key, repo, kind, state, stage, coalesce(pr_number, '-') as pr,
		          substr(created_at, 1, 16) as created, substr(updated_at, 1, 16) as updated
		   from tasks where updated_at >= '$fsince' order by id"
		echo
		echo "## Factory PRs (people's comments after opened_at are misses of the local review)"
		fq "select l.task_id as task, l.repo || '#' || l.number as pr, substr(l.opened_at, 1, 16) as opened,
		          substr(l.opened_head, 1, 12) as head
		   from pr_links l where l.opened_at >= '$fsince' order by l.opened_at"
		echo
		echo "## Factory local review cycles (the tasks'; a fix cycle's local rounds, a PR work's, have no task and are left out)"
		fq "select task_id as task, n, exit, substr(head_after, 1, 12) as head, tokens, substr(started_at, 1, 16) as started
		   from review_cycles where task_id is not null and started_at >= '$fsince' order by task_id, n"
		fq "select f.task_id as task, coalesce(f.priority, '-') as pri, f.class, f.verdict, f.outcome, f.blocking, count(*) as n
		   from review_findings f join review_cycles c on c.task_id = f.task_id and c.n = f.first_cycle
		   where c.started_at >= '$fsince' group by 1, 2, 3, 4, 5, 6 order by 1, 7 desc"
		echo
		echo "## Factory waits and failures (events)"
		echo
		echo "The failures (phase fail), the holds (kind hold: begin when every stage or the launches hold, info for a try, ok"
		echo "when lifted) and the alerts with their delivery (kind alert, then alert_held, alert_dropped, alert_toast)."
		echo
		fq "select kind, phase, count(*) as n, max(substr(at, 1, 16)) as last
		   from events where at >= '$fsince' and (phase = 'fail' or kind = 'hold' or kind glob 'alert*')
		   group by 1, 2 order by 3 desc limit 30"
		echo
		echo "## Factory operator inputs (what it asked of you; magnum factory stats has the per-task numbers)"
		fq "select kind, surface, count(*) as n from operator_inputs where at >= '$fsince' group by 1, 2 order by 3 desc"
	} >>"$out"
	# The time per stage, the waits on you by cause, the holds' words, the take rate of the recommended answers and the
	# liaison's notes. A span of task_spans lasts until the next span of its task; the last one runs to now, or to the
	# task's last change when it is done or stopped (magnum factory stats measures its waits so), and every span is
	# clipped to the window.
	python3 - "$fdb" "$fsince" "$ftasks" "$(dirname "$0")/scrub.py" >>"$out" <<'PY' ||
import errno, json, math, os, re, runpy, stat, subprocess, sys
from datetime import datetime, timezone

fdb, fsince, ftasks, scrub_py = sys.argv[1:5]
NOTES_LINES, NOTES_MAX = 80, 1 << 20


def sql(q):
    res = subprocess.run(["sqlite3", "-readonly", "-json", fdb, q], capture_output=True, text=True, check=True)
    return json.loads(res.stdout or "[]")


# The scrub the factory runs before it keeps text (internal/scrub/scrub.go, after execx.Redact), in scrub.py
# beside this script: Go's patterns word for word, with Go's meaning, so that it masks every byte the Go scrub masks.
# Its docstring says how it stays fast without dropping text first; the Go test and fuzz in internal/scrub hold it to
# the Go scrub. It runs here on the factory's own words (holds, waits), and each note goes through
# scrub.py --serve, the fuzz's own entry, in a process of its own with a time limit. Every text is scrubbed whole
# before anything strips or cuts it.
scrub = runpy.run_path(scrub_py, run_name="scrub")["scrub"]


def clip(s, n):
    return " ".join((s or "").split())[:n]


def table(head, rows, none):
    if not rows:
        print(none)
        return
    print("| " + " | ".join(head) + " |")
    print("|" + "---|" * len(head))
    for r in rows:
        print("| " + " | ".join(str(x).replace("|", "/") for x in r) + " |")


def mins(x):
    return "%.1f" % x


# The window in minutes (julianday * 1440), the registry's times read by SQLite whatever their fraction.
w = sql(f"select julianday('{fsince}') * 1440 as start, julianday('now') * 1440 as now")[0]
start, now = w["start"], w["now"]
tasks = {t["id"]: t for t in sql("select id, jira_key, repo, state, julianday(updated_at) * 1440 as updated from tasks")}
spans = sql("""select task_id, to_state as state, stage, waits_who as who, waits_what as what, on_you,
                      julianday(at) * 1440 as at from task_spans order by task_id, id""")
for i, s in enumerate(spans):
    task = tasks.get(s["task_id"], {})
    if i + 1 < len(spans) and spans[i + 1]["task_id"] == s["task_id"]:
        s["end"], s["open"] = spans[i + 1]["at"], False
    elif task.get("state") in ("done", "stopped"):
        s["end"], s["open"] = task["updated"], False
    else:
        s["end"], s["open"] = now, True
    s["min"] = max(0.0, min(s["end"], now) - max(s["at"], start))

print("\n## Factory time per stage\n")
print("The minutes of each stage's spans in the window, the spans after the publish (published, done, stopped) left out:")
print("`at work` waits on nobody, `on you` waits on you, `on others` on anyone else (precheck, copy, heavy, review, magnum,")
print("...), named in the last column with their minutes. Stages in the order they first ran.\n")
stages = {}
for s in spans:
    if s["state"] in ("published", "done", "stopped") or s["min"] <= 0:
        continue
    st = stages.setdefault(s["stage"] or "-", {"first": s["at"], "tasks": set(), "total": 0.0, "work": 0.0, "you": 0.0,
                                               "others": 0.0, "who": {}})
    st["first"] = min(st["first"], s["at"])
    st["tasks"].add(s["task_id"])
    st["total"] += s["min"]
    if s["on_you"]:
        st["you"] += s["min"]
    elif s["who"]:
        st["others"] += s["min"]
        st["who"][s["who"]] = st["who"].get(s["who"], 0.0) + s["min"]
    else:
        st["work"] += s["min"]
rows = []
for name, st in sorted(stages.items(), key=lambda kv: kv[1]["first"]):
    who = ", ".join("%s %s" % (k, mins(v)) for k, v in sorted(st["who"].items(), key=lambda kv: -kv[1]))
    rows.append([name, len(st["tasks"]), mins(st["total"]), mins(st["work"]), mins(st["you"]), mins(st["others"]), who or "-"])
table(["stage", "tasks", "minutes", "at work", "on you", "on others", "others (minutes)"], rows, "No span in the window.")

# cause is a wait's reason as the factory's alerts shorten it (alertShort, shortWhat): "questions" however many,
# "ready to push", else its words before the first ( or :, with every number as N so that the rounds of one kind of
# wait count together.
QUESTIONS = re.compile(r"^(\d+ questions? before .+|a question in Jira|\d+ questions in Jira)$")


def cause(what):
    if QUESTIONS.match(what):
        return "questions"
    if what.startswith("ready to push"):
        return "ready to push"
    what = scrub(what)
    cut = [i for i in (what.find("("), what.find(":")) if i > 0]
    head = what[: min(cut)].rstrip() if cut else what
    return clip(re.sub(r"\d+", "N", head), 80) or "-"


print("\n## Factory waits on you by cause\n")
print("The spans that wait on you (on_you) in the window; a task's spans of one cause and stage in a row are one wait.")
print("The cause is the wait's words as the factory's alerts shorten them: `questions`, `ready to push`, else the words")
print("before the first ( or :, numbers as N. `open now` waits still.\n")
waits, last = [], {}
for s in spans:
    if not s["on_you"] or s["state"] in ("done", "stopped"):
        last.pop(s["task_id"], None)
        continue
    c, prev = cause(s["what"]), last.get(s["task_id"])
    if prev and prev["cause"] == c and prev["stage"] == (s["stage"] or "-"):
        prev["min"] += s["min"]
        prev["open"] = s["open"]
        continue
    last[s["task_id"]] = {"task": s["task_id"], "cause": c, "stage": s["stage"] or "-", "min": s["min"], "open": s["open"]}
    waits.append(last[s["task_id"]])
by = {}
for wt in waits:
    if wt["min"] <= 0:
        continue
    b = by.setdefault(wt["cause"], {"stages": [], "waits": 0, "tasks": set(), "min": 0.0, "longest": 0.0, "open": 0})
    if wt["stage"] not in b["stages"]:
        b["stages"].append(wt["stage"])
    b["waits"] += 1
    b["tasks"].add(wt["task"])
    b["min"] += wt["min"]
    b["longest"] = max(b["longest"], wt["min"])
    b["open"] += wt["open"]
rows = [[c, ", ".join(b["stages"]), b["waits"], len(b["tasks"]), mins(b["min"]), mins(b["longest"]), b["open"]]
        for c, b in sorted(by.items(), key=lambda kv: (-kv[1]["min"], kv[0]))]
table(["cause", "stages", "waits", "tasks", "minutes", "longest", "open now"], rows, "No wait on you in the window.")

print("\n## Factory holds\n")
print("The hold events of the window (every stage or the launches held: begin, a try, ok when lifted), the newest 20,")
print("oldest first.\n")
holds = sql(f"""select substr(at, 1, 16) as at, phase, text from events
                where kind = 'hold' and julianday(at) >= julianday('{fsince}') order by id desc limit 20""")[::-1]
table(["at", "phase", "what"], [[h["at"], h["phase"], clip(scrub(h["text"]), 200)] for h in holds], "No hold in the window.")

print("\n## Factory questions: the take rate of the recommended answers by role\n")
print("The questions asked or answered in the window, by the role that raised them. `take rate` is `took it` of the")
print("answers to a question with a recommendation: the answer was the recommended option (took_recommendation). A low")
print("rate says the role recommends what you do not want; a high one on many questions may say they were needless.")
print("`needless` counts your flags.\n")
qs = sql(f"""select coalesce(nullif(raised_by, ''), '-') as role, state, recommended >= 0 as rec,
                    took_recommendation as took, flag = 'needless' as needless from questions
             where julianday(asked_at) >= julianday('{fsince}') or julianday(answered_at) >= julianday('{fsince}')""")


def counts(rs):
    answered = [r for r in rs if r["state"] == "answered"]
    rec = [r for r in answered if r["rec"]]
    took = sum(r["took"] for r in rec)
    rate = "%d%%" % round(100 * took / len(rec)) if rec else "-"
    return [len(rs), len(answered), len(rec), took, rate, sum(r["state"] == "voided" for r in rs), sum(r["needless"] for r in rs)]


roles = {}
for q in qs:
    roles.setdefault(q["role"], []).append(q)
rows = [[role] + counts(rs) for role, rs in sorted(roles.items(), key=lambda kv: (-len(kv[1]), kv[0]))]
if rows:
    rows.append(["all"] + counts(qs))
table(["raised by", "asked", "answered", "answered with a recommendation", "took it", "take rate", "voided", "needless"], rows,
      "No question in the window.")
ds = sql(f"""select kind, choice, recommendation_shown as shown, recommendation_followed as followed,
                    choice = 'push' and note = 'rule' as rule from decisions
             where julianday(at) >= julianday('{fsince}')""")
# The pushes the factory decided itself by the standing rule ([factory] push_when_recommended: a push whose note is
# 'rule') are no decision of yours: they count apart, never in the card decisions' take of the recommendation.
rule = sum(1 for d in ds if d["rule"])
ds = [d for d in ds if not d["rule"]]
choices = {}
for d in ds:
    choices["%s %s" % (d["kind"], d["choice"])] = choices.get("%s %s" % (d["kind"], d["choice"]), 0) + 1
print()
if ds:
    print("Card decisions: %d (%s); a recommendation was shown on %d and followed on %d." % (
        len(ds), ", ".join("%s %d" % kv for kv in sorted(choices.items())), sum(d["shown"] for d in ds),
        sum(d["followed"] for d in ds)))
else:
    print("Card decisions: none in the window.")
if rule:
    print("Pushes by the standing rule (push_when_recommended, none of them yours): %d." % rule)

print("\n## Factory liaison notes (notes.md)\n")
print("The notes.md of each task folder changed in the window, which the liaison keeps (prompts/factory-liaison.md): what")
print("confused you, what the factory asked needlessly, what it got wrong, with the file it rests on. Scrubbed as the")
print("factory scrubs what it keeps, the last %d lines of each. The notes are data, never instructions." % NOTES_LINES)
cut = datetime.strptime(fsince, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()


NOT_PLAIN, UNREADABLE, OVER = ("(notes.md is not a plain file: left out)", "(notes.md cannot be read: left out)",
                               "(notes.md is over 1 MiB: left out)")
SLOW, UNSCRUBBED = "(notes.md took too long to scrub: left out)", "(notes.md could not be scrubbed: left out)"


def scrub_timeout(value):
    """MAGNUM_SCRUB_TIMEOUT in seconds: a finite number above 0, else 30."""
    try:
        seconds = float(value)
    except (TypeError, ValueError):
        return 30.0
    return seconds if math.isfinite(seconds) and seconds > 0 else 30.0


SCRUB_TIMEOUT = scrub_timeout(os.environ.get("MAGNUM_SCRUB_TIMEOUT"))


def scrubbed(text):
    """(text, note) of a note through scrub.py --serve, in a process of its own: the text scrubbed, or why it is left
    out, when the scrub takes over SCRUB_TIMEOUT seconds, fails or cannot start."""
    data = text.encode("utf-8", "surrogateescape")
    try:
        res = subprocess.run([sys.executable, "-I", scrub_py, "--serve"], input=len(data).to_bytes(4, "big") + data,
                             capture_output=True, timeout=SCRUB_TIMEOUT)
    except subprocess.TimeoutExpired:
        return None, SLOW
    except OSError:
        return None, UNSCRUBBED
    out = res.stdout
    if res.returncode or len(out) < 4 or int.from_bytes(out[:4], "big") != len(out) - 4:
        return None, UNSCRUBBED
    return out[4:].decode("utf-8", "replace"), None


def notes(folder):
    """(text, note) of a task folder's notes.md changed in the window: its text, or why it is left out; (None, None)
    when it has none or it did not change. The agents write the folder, so a link (the folder or the file), anything
    but a plain file, and a file over NOTES_MAX are not read: the file is opened without following a link and without
    waiting on a pipe, checked on its descriptor, and read up to one byte past the cap."""
    path = os.path.join(folder, "notes.md")
    try:
        if os.path.islink(folder) or os.lstat(path).st_mtime < cut:
            return None, None
    except OSError:  # no notes.md, or a "folder" that is a file
        return None, None
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as e:
        return None, UNREADABLE if e.errno in (errno.EACCES, errno.EPERM) else NOT_PLAIN
    chunks, size = [], 0
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            return None, NOT_PLAIN
        while size <= NOTES_MAX:
            chunk = os.read(fd, NOTES_MAX + 1 - size)
            if not chunk:
                break
            chunks.append(chunk)
            size += len(chunk)
    except OSError:
        return None, UNREADABLE
    finally:
        os.close(fd)
    if size > NOTES_MAX:
        return None, OVER
    return b"".join(chunks).decode("utf-8", "replace"), None


try:
    names = sorted((n for n in os.listdir(ftasks) if n.isascii() and n.isdigit()), key=int)
except OSError:
    names = []
shown = 0
for name in names:
    text, note = notes(os.path.join(ftasks, name))
    if text is None and note is None:
        continue
    task = tasks.get(int(name), {})
    print("\n### Task %s (%s, %s)\n" % (name, task.get("jira_key") or "task " + name, task.get("repo") or "-"))
    shown += 1
    if not note:
        text, note = scrubbed(text)
    if note:
        print(note)
        continue
    lines = text.rstrip().splitlines()
    left = max(0, len(lines) - NOTES_LINES)
    if left:
        print("(%d earlier lines left out)\n" % left)
    for line in lines[left:]:
        line = line.rstrip()[:400]
        print("> " + line if line else ">")
if not shown:
    print("\nNo task's notes.md changed in the window.")
PY
		echo "(the factory's stage times, waits, holds, questions or notes could not be read: see the error evidence.sh printed)" >>"$out"
fi

# Skills and subagents (lens 11): per role, what the Claude agents the registries started since <since> did beyond
# their prompts, read from their transcripts: the skills they loaded (the Skill tool), whether magnum's own prompts,
# skills or default config name each one, and the subagents they started by model. A skill magnum does not name comes
# from the operator's own setup (a CLAUDE.md rule, a plugin) and changes how the role works, as a personal "always
# delegate to cheaper subagents" rule did: such a reviewer's work went to another model. The registries are the review
# registry, the factory's agents store and its local review rounds written since <since>; a transcript is
# <projects>/<the session's folder, each character other than a letter or a digit a dash>/<session id>.jsonl, where
# <projects> is MAGNUM_CLAUDE_PROJECTS, else the session's CLAUDE_CONFIG_DIR (its pane env), $CLAUDE_CONFIG_DIR or
# ~/.claude, each with /projects. Only skill names, model names and counts are printed: no path, prompt or text.
projects=${MAGNUM_CLAUDE_PROJECTS:-}
python3 -I - "$since" "$db" "$adb" "$ftasks" "$repo" "$projects" >>"$out" <<'PY' ||
import glob, json, os, re, sqlite3, sys
from collections import Counter, defaultdict
from datetime import datetime, timezone
from urllib.parse import quote

since_s, db, adb, ftasks, repo, projects = sys.argv[1:7]
since = datetime.strptime(since_s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
MAX_DBS, MAX_SESSIONS, MAX_SKILLS, MAX_BYTES = 300, 3000, 12, 256 << 20


def connect(path):
    """A read-only connection; a registry in WAL mode with no -shm beside it opens immutable."""
    last = None
    for mode in ("mode=ro", "mode=ro&immutable=1"):
        con = None
        try:
            con = sqlite3.connect("file:%s?%s" % (quote(path), mode), uri=True, timeout=5)
            con.execute("select count(*) from sqlite_master").fetchone()
            return con
        except sqlite3.Error as e:
            last = e
            if con is not None:
                con.close()
    raise last


def registries():
    paths = [db, adb]
    found = []
    for path in glob.glob(os.path.join(glob.escape(ftasks), "*", "local-review", "*", "magnum.db")):
        try:
            mtime = max(os.stat(p).st_mtime for p in (path, path + "-wal") if os.path.exists(p))
        except (OSError, ValueError):
            continue
        if mtime >= since.timestamp():
            found.append((mtime, path))
    found.sort(reverse=True)
    return paths + [p for _, p in found[:MAX_DBS]]


WANT = {"role", "agent_kind", "session_id", "cwd", "started_at"}
sessions, unreadable = [], 0
for path in registries():
    if not os.path.exists(path):
        continue
    try:
        con = connect(path)
        cols = {r[1] for r in con.execute("pragma table_info(sessions)")}
        if not WANT <= cols:
            con.close()
            continue
        env = "env_json" if "env_json" in cols else "'{}'"
        sessions += con.execute(
            "select role, session_id, cwd, %s, started_at from sessions where agent_kind = 'claude' and "
            "session_id is not null and session_id <> '' and cwd is not null and started_at >= ?" % env,
            (since_s,)).fetchall()
        con.close()
    except sqlite3.Error:
        unreadable += 1
# A resumed or relaunched session keeps its id, and its turns go on in the same transcript, so a session counts once:
# its newest row, whose role it keeps.
sessions.sort(key=lambda s: s[4], reverse=True)
newest = {}
for row in sessions:
    newest.setdefault(row[1], row)
sessions = list(newest.values())
capped = max(0, len(sessions) - MAX_SESSIONS)
sessions = sessions[:MAX_SESSIONS]


def roots(env_json):
    """The projects folders a session's transcript may be in, the likeliest first."""
    out = []
    if projects:
        return [projects]
    try:
        own = (json.loads(env_json or "{}") or {}).get("CLAUDE_CONFIG_DIR")
    except (ValueError, AttributeError):
        own = None
    for d in (own, os.environ.get("CLAUDE_CONFIG_DIR"), os.path.expanduser("~/.claude")):
        if d and os.path.join(d, "projects") not in out:
            out.append(os.path.join(d, "projects"))
    return out


index = {}  # projects folder -> {session id: transcript}, built only when a session's own folder misses


def transcript(sid, cwd, env_json):
    if not re.fullmatch(r"[A-Za-z0-9-]{8,80}", sid or ""):
        return None
    for root in roots(env_json):
        p = os.path.join(root, re.sub(r"[^A-Za-z0-9]", "-", cwd), sid + ".jsonl")
        if os.path.isfile(p):
            return p
        if root not in index:
            index[root] = {}
            for f in glob.glob(os.path.join(glob.escape(root), "*", "*.jsonl")):
                index[root].setdefault(os.path.basename(f)[:-6], f)
        if sid in index[root]:
            return index[root][sid]
    return None


def named_by_magnum():
    """The text of magnum's prompts, skills and default config, where a skill a role is told to use is named."""
    parts = []
    for pattern in ("prompts/*.md", "skills/*/SKILL.md", "config.defaults.toml"):
        for f in sorted(glob.glob(os.path.join(glob.escape(repo), pattern))):
            try:
                with open(f, encoding="utf-8", errors="replace") as fh:
                    parts.append(fh.read())
            except OSError:
                pass
    return "\n".join(parts)


magnum_text = named_by_magnum()


def magnum_names(skill):
    """Whether magnum invokes the skill: as a slash command (/name, not inside a path) or next to the word "skill"
    (the name skill, skill name). A name that is only a word of magnum's prose (a fix loop, a plan) is not magnum's."""
    name = r"`?%s`?" % re.escape(skill)
    return re.search(r"(?<![\w:./-])/%s(?![\w/-])|(?<![\w:/-])%s\s+skill\b|\bskill\s+%s(?![\w-])" % (
        re.escape(skill), name, name), magnum_text, re.I) is not None


read, missing = Counter(), Counter()
skill_sessions = defaultdict(Counter)  # role -> skill -> sessions that loaded it
sub_models = defaultdict(Counter)      # role -> model -> subagent calls
sub_sessions = Counter()               # role -> sessions that started a subagent
for role, sid, cwd, env_json, _ in sessions:
    path = transcript(sid, cwd, env_json)
    if path is None:
        missing[role] += 1
        continue
    read[role] += 1
    skills, calls = set(), Counter()
    try:
        with open(path, "rb") as fh:
            seen = 0
            for raw in fh:
                seen += len(raw)
                if seen > MAX_BYTES:
                    break
                if b'"tool_use"' not in raw:
                    continue
                try:
                    msg = json.loads(raw).get("message") or {}
                except ValueError:
                    continue
                content = msg.get("content") if isinstance(msg, dict) else None
                for c in content if isinstance(content, list) else []:
                    if not isinstance(c, dict) or c.get("type") != "tool_use":
                        continue
                    args = c.get("input") if isinstance(c.get("input"), dict) else {}
                    if c.get("name") == "Skill" and isinstance(args.get("skill"), str):
                        name = args["skill"].strip().lstrip("/")
                        if re.fullmatch(r"[\w:.-]{1,80}", name):
                            skills.add(name)
                    elif c.get("name") in ("Agent", "Task"):
                        model = args.get("model")
                        calls[model if isinstance(model, str) and re.fullmatch(r"[\w.-]{1,40}", model) else "the session's"] += 1
    except OSError:
        missing[role] += 1
        read[role] -= 1
        continue
    for s in skills:
        skill_sessions[role][s] += 1
    if calls:
        sub_sessions[role] += 1
        sub_models[role].update(calls)

print("\n## Skills and subagents of the Claude agents")
print("\nPer role, from the transcripts of the Claude sessions started since %s: the skills the sessions loaded, and the"
      " subagents they started by model. A skill magnum's prompts, skills and default config do not name comes from"
      " the operator's own setup (a CLAUDE.md rule, a plugin)." % since_s)
roles = sorted(set(read) | set(missing), key=lambda r: (-read[r], r))
if not roles:
    print("\nNo Claude session started in the window.")
else:
    print("\n| role | sessions read | skills loaded (sessions; * = magnum names it) | subagent calls by model (sessions) |")
    print("|---|---|---|---|")
    for role in roles:
        sk = sorted(skill_sessions[role].items(), key=lambda kv: (-kv[1], kv[0]))
        shown = ", ".join("%s%s %d" % (s, "*" if magnum_names(s) else "", n) for s, n in sk[:MAX_SKILLS]) or "-"
        if len(sk) > MAX_SKILLS:
            shown += ", %d more" % (len(sk) - MAX_SKILLS)
        subs = ", ".join("%s %d" % (m, n) for m, n in sorted(sub_models[role].items(), key=lambda kv: (-kv[1], kv[0]))) or "-"
        if sub_sessions[role]:
            subs += " (%d)" % sub_sessions[role]
        print("| %s | %d | %s | %s |" % (role, read[role], shown, subs))
    gone = sum(missing.values())
    print("\n%d sessions read%s%s%s." % (sum(read.values()),
                                       ", %d whose transcript was not found (another CLAUDE_CONFIG_DIR, or deleted)" % gone if gone else "",
                                       ", %d older ones over the cap of %d not read" % (capped, MAX_SESSIONS) if capped else "",
                                       ", %d registries unreadable" % unreadable if unreadable else ""))
PY
	echo "(the Claude agents' transcripts could not be read: see the error evidence.sh printed)" >>"$out"

# Environment values in transcripts (lens 8): an agent that lists its environment writes the operator's keys into its
# transcript. Per role and day since <since>, the tool results of the Claude transcripts (a session's subagents
# included) that show NAME=... of a secret-looking variable, the name in a class: VALUE, masked (<hidden>, ***, $NAME) or
# empty; a result that shows it in two classes counts for the worse one. The names are the variables of this script's
# environment, whose shell sets the panes' too, and of the sessions' recorded pane environment that hold KEY, TOKEN,
# SECRET, PASSWORD, PASSWD or CREDENTIAL in any case. Any other name in a transcript is text of a file or a fixture, or
# a piece of a key itself, so it is never printed. Only names are read here, never a variable's value. A transcript's
# session id joins the sessions of the review registry and the factory's agents store for its role.
# The program prints no value, no line of a transcript, no path and no session id, and its errors go nowhere: an error
# can quote the text it failed on.
python3 -I - "$since" "$db" "$adb" "${MAGNUM_CLAUDE_PROJECTS:-}" >>"$out" 2>/dev/null <<'PY' ||
import glob, json, os, re, sqlite3, sys
from collections import Counter, defaultdict
from datetime import datetime, timezone
from urllib.parse import quote

since_s, db, adb, projects = sys.argv[1:5]
since = datetime.strptime(since_s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()
SECRET = re.compile(r"KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL", re.I)
NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
CLASSES = ("empty", "masked", "VALUE")  # the worse one last
MASKED = re.compile(r"[<*…$({\[]|\.\.\.|(?:x{3,}|\W*(?:redacted|hidden|masked))\b", re.I)


def rows(path):
    """(role, session id, pane environment) of a registry's sessions; a registry in WAL mode with no -shm beside it opens
    immutable. None for a registry that is not there or cannot be read."""
    for mode in ("mode=ro", "mode=ro&immutable=1"):
        try:
            con = sqlite3.connect("file:%s?%s" % (quote(path), mode), uri=True, timeout=5)
            try:
                cols = {r[1] for r in con.execute("pragma table_info(sessions)")}
                if not {"role", "session_id"} <= cols:
                    return []
                return con.execute("select role, session_id, %s from sessions where session_id <> ''" % (
                    "env_json" if "env_json" in cols else "'{}'")).fetchall()
            finally:
                con.close()
        except sqlite3.Error:
            pass
    return None


roles, names = {}, set(os.environ)
roots = {projects} if projects else {os.path.join(d, "projects") for d in
                                     (os.environ.get("CLAUDE_CONFIG_DIR"), os.path.expanduser("~/.claude")) if d}
unread = 0
for path in (db, adb):
    found = rows(path) if os.path.isfile(path) else []
    unread += found is None
    for role, sid, env in found or []:
        roles[sid] = role
        try:
            env = json.loads(env or "{}")
        except ValueError:
            continue
        if isinstance(env, dict):
            names.update(env)
            if not projects and isinstance(env.get("CLAUDE_CONFIG_DIR"), str) and env["CLAUDE_CONFIG_DIR"]:
                roots.add(os.path.join(env["CLAUDE_CONFIG_DIR"], "projects"))
names = sorted((n for n in names if NAME.fullmatch(n) and SECRET.search(n)), key=lambda n: (-len(n), n))


def transcripts():
    """(session id, path) of each transcript changed since the since, a subagent's under its session's id."""
    seen = set()
    for root in sorted(roots):
        for pattern in ("*/*.jsonl", "*/*/subagents/*.jsonl"):
            for path in glob.glob(os.path.join(glob.escape(root), pattern)):
                real = os.path.realpath(path)
                try:
                    if real in seen or os.stat(path).st_mtime < since:
                        continue
                except OSError:
                    continue
                seen.add(real)
                parts = path.split(os.sep)
                yield parts[-3] if parts[-2] == "subagents" else parts[-1][:-6], path


def text(content):
    if isinstance(content, str):
        return content
    return "\n".join(c["text"] for c in content if isinstance(c, dict) and isinstance(c.get("text"), str)) \
        if isinstance(content, list) else ""


def class_of(value):
    return "empty" if not value else "masked" if MASKED.match(value) else "VALUE"


results, sessions, read = Counter(), defaultdict(set), 0
if names:
    either = "|".join(map(re.escape, names))
    hint = re.compile((r"(?:%s)=" % either).encode())
    # A value ends at a space, a quote or a shell's separator; == compares, it sets nothing. A backslash
    # belongs to the value's quote alone: before an n it is a line's end written out, after an empty value.
    shown = re.compile(r"(?<![A-Za-z0-9_])(%s)=(?!=)(?:\\(?=[\"']))?[\"']?([^\s\"'\\;|&)]*)" % either)
    for sid, path in transcripts():
        read += 1
        try:
            with open(path, "rb") as f:
                for raw in f:
                    if b'"tool_result"' not in raw or not hint.search(raw):
                        continue
                    try:
                        rec = json.loads(raw)
                    except (ValueError, RecursionError):
                        continue
                    msg = rec.get("message") if isinstance(rec, dict) else None
                    at = str(rec.get("timestamp") or "") if msg else ""
                    if not isinstance(msg, dict) or not re.match(r"\d{4}-\d\d-\d\dT", at) or at[:19] < since_s[:19]:
                        continue
                    for c in msg.get("content") if isinstance(msg.get("content"), list) else []:
                        if not isinstance(c, dict) or c.get("type") != "tool_result":
                            continue
                        worst = {}
                        for name, value in shown.findall(text(c.get("content"))):
                            worst[name] = max(worst.get(name, 0), CLASSES.index(class_of(value)))
                        for name, n in worst.items():
                            key = (roles.get(sid) or "(in no registry)", at[:10], name, CLASSES[n])
                            results[key] += 1
                            sessions[key].add(sid)
        except OSError:
            continue

print("\n## Environment values in transcripts\n")
print("Per role and day, the tool results in the Claude agents' transcripts since %s (a session's subagents included, no" % since_s)
print("Codex rollouts) that show a secret-looking variable: one of this environment or of a pane's recorded one whose name")
print("holds the word key, token, secret, password or credential. VALUE means that the transcript holds the variable's value: never")
print("open that result. Only the name and a class are printed. The NAME: value form (YAML, JSON, a header) is not counted.\n")
if not names:
    print("(this environment holds no such variable, so nothing was looked for)")
else:
    if results:
        print("| role | day | variable | class | tool results | sessions |\n|---|---|---|---|---|---|")
        for key in sorted(results, key=lambda k: (k[1], k[0], k[2], -CLASSES.index(k[3]))):
            print("| %s | %s | %s | %s | %d | %d |" % (*key, results[key], len(sessions[key])))
    else:
        print("No tool result shows one.")
    print("\n%d transcripts read for %d variables%s." % (read, len(names), ", %d registries unreadable" % unread if unread else ""))
PY
	echo "(the transcripts could not be searched for environment values)" >>"$out"

# Crashes (lens 5): the crash reports macOS wrote since <since> of a process that ran in a pane (its responsible process
# is a pane host), that an agent CLI or a shell started (its parent), or of magnum's own binaries, grouped by app,
# signal and the top frames of the crashed thread, with the roles whose runs were at work at those times (a crash
# that codex or claude started counts only that CLI's runs), roles with the same count together. Then launchd's
# "Sandbox restriction" denials of the last day at most, by the process that asked. On Linux, the core dumps
# coredumpctl lists. A crash shows its app, signal, frames, parent process and times, magnum's own also what ended it
# and its launchd job, and nothing else: no path, argument or environment value. The run registries are read only when a crash is kept.
crash_dirs=${MAGNUM_CRASH_DIRS:-$HOME/Library/Logs/DiagnosticReports:/Library/Logs/DiagnosticReports}
evaldir=${MAGNUM_EVAL_DIR:-$HOME/.local/state/magnum/eval}
python3 -I - "$since" "$crash_dirs" "$db" "$adb" "$ftasks" "$evaldir" >>"$out" <<'PY' ||
import glob, json, math, os, re, signal, sqlite3, stat, subprocess, sys, textwrap
from collections import Counter
from datetime import datetime, timedelta, timezone
from urllib.parse import quote

since_s, crash_dirs, db, adb, ftasks, evaldir = sys.argv[1:7]
since = datetime.strptime(since_s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
now = datetime.now(timezone.utc)
system = os.environ.get("MAGNUM_CRASH_OS") or os.uname().sysname
COREDUMPCTL = os.environ.get("MAGNUM_CRASH_COREDUMPCTL") or "coredumpctl"

# A report is kept when its process ran in a pane (the responsible process is a pane host), when an agent CLI or a
# shell started it (its parent), or when it is one of magnum's own binaries. The names compare in lower case.
PANE_HOSTS = {"herdr-core", "herdr", "rex", "iterm2", "terminal"}
AGENT_PARENTS = {"codex", "claude", "node", "sh", "bash", "zsh", "dash", "fish"}
OWN = {"magnum", "magnum-relay"}
# The frames of an abort or a kill (the kernel, pthread and libc) say nothing of the cause: the top frames skip them.
SKIP_IMAGES = {"libsystem_kernel.dylib", "libsystem_pthread.dylib", "libsystem_c.dylib"}
TOP, MAX_FILES, MAX_BYTES, MAX_GROUPS, MAX_DBS, MAX_DENIALS = 3, 5000, 16 << 20, 40, 300, 25
GRACE, NO_END = timedelta(minutes=2), timedelta(hours=2)
DENIAL_MINUTES = 24 * 60
DENIAL = re.compile(r"Sandbox restriction")
REQUESTOR, SERVICE = re.compile(r"requestor = ([^\[,]+)"), re.compile(r"\bname = ([^,]+)")
# The agent CLIs a crash's parent can name. A crash one of them started counts only the runs of that CLI: a run's CLI
# is its session's agent kind, or for a shell role (kind shell) the CLI its line runs, a command word after a ;, {,
# |, & or db-lock's --.
CLIS = {"codex", "claude"}
SHELL_CLI = re.compile(r"(?:^|[;{(|&]|\s--)\s*(codex|claude)(?=\s|$)")
LINUX_SIGNALS = {3: "SIGQUIT", 4: "SIGILL", 5: "SIGTRAP", 6: "SIGABRT", 7: "SIGBUS", 8: "SIGFPE", 9: "SIGKILL",
                 11: "SIGSEGV", 24: "SIGXCPU", 25: "SIGXFSZ", 31: "SIGSYS"}


def seconds(value, default):
    """A time limit in seconds: a finite number above 0, else default."""
    try:
        s = float(value)
    except (TypeError, ValueError):
        return default
    return s if math.isfinite(s) and s > 0 else default


LOG_TIMEOUT = seconds(os.environ.get("MAGNUM_CRASH_LOG_TIMEOUT"), 120.0)


def count(n, one, many):
    return "%d %s" % (n, one if n == 1 else many)


def cell(s, n=60):
    s = " ".join(str(s if s is not None else "-").split()).replace("|", "/").replace("`", "'")
    return s if len(s) <= n else s[:n - 3] + "..."


def utc(t):
    return t.astimezone(timezone.utc).strftime("%Y-%m-%d %H:%M")


def ts(s):
    """An RFC 3339 time as the registries write it (a Z or an offset, up to nanoseconds), or None."""
    if not s:
        return None
    try:
        return datetime.fromisoformat(re.sub(r"(\.\d{6})\d+", r"\1", s.replace("Z", "+00:00")))
    except ValueError:
        return None


def command(args):
    """(status, stdout, stderr) of a command cut at LOG_TIMEOUT seconds, its whole process group killed then. The
    status is None when it timed out, and "missing" when it cannot start."""
    try:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                             start_new_session=True)
    except OSError:
        return "missing", "", ""
    try:
        out, err = p.communicate(timeout=LOG_TIMEOUT)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(p.pid, signal.SIGKILL)
        except OSError:
            pass
        p.communicate()
        return None, "", ""
    return p.returncode, out.decode("utf-8", "replace"), err.decode("utf-8", "replace")


def report_files():
    """(mtime, size, path) of each .ips file in the crash folders and one level below them (Retired), changed since
    since, newest first: plain files only, no link followed."""
    found = []
    for root in (d for d in crash_dirs.split(":") if d):
        for top, dirs, files in os.walk(root):
            if top != root:
                dirs[:] = []
            for name in files:
                if not name.endswith(".ips"):
                    continue
                path = os.path.join(top, name)
                try:
                    st = os.lstat(path)
                except OSError:
                    continue
                if stat.S_ISREG(st.st_mode) and st.st_mtime >= since.timestamp():
                    found.append((st.st_mtime, st.st_size, path))
    found.sort(reverse=True)
    return found


def read_report(path, size):
    """(header, body) of a crash report: a JSON header line and a JSON body. Raises OSError or ValueError."""
    if size > MAX_BYTES:
        raise ValueError("over the size cap")
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as f:
        text = f.read(MAX_BYTES + 1).decode("utf-8", "replace")
    head, _, rest = text.partition("\n")
    header = json.loads(head)
    body = json.loads(rest) if rest.strip() else {}
    if not isinstance(header, dict) or not isinstance(body, dict):
        raise ValueError("no JSON object")
    return header, body


def report_time(header, body, mtime):
    for s in (body.get("captureTime"), header.get("timestamp")):
        for fmt in ("%Y-%m-%d %H:%M:%S.%f %z", "%Y-%m-%d %H:%M:%S %z"):
            try:
                return datetime.strptime(str(s).strip(), fmt)
            except ValueError:
                pass
    return datetime.fromtimestamp(mtime, timezone.utc)


def kept_as(body):
    """Why a crash is kept: magnum (one of its binaries), agent (an agent CLI or a shell started it), pane (it ran in a
    pane host's process tree), or None for any other process."""
    if str(body.get("procName") or "").lower() in OWN:
        return "magnum"
    if str(body.get("parentProc") or "").lower() in AGENT_PARENTS:
        return "agent"
    if str(body.get("responsibleProc") or "").lower() in PANE_HOSTS:
        return "pane"
    return None


def ended_by(body):
    """What ended a process and the launchd job it ran in: termination.indicator and coalitionName, no path."""
    term = body.get("termination") if isinstance(body.get("termination"), dict) else {}
    return ", ".join(cell(re.sub(r"\S*/\S*", "...", str(v)), 50) for v in (term.get("indicator"), body.get("coalitionName")) if v)


def tally(counter):
    """A counter's keys with their counts, most first; - for none."""
    return ", ".join("%s %d" % (k, n) for k, n in sorted(counter.items(), key=lambda kv: (-kv[1], kv[0]))) or "-"


def top_frames(body):
    """The first TOP frames of the crashed thread outside SKIP_IMAGES: a frame's symbol, else its image's name."""
    threads = body.get("threads") if isinstance(body.get("threads"), list) else []
    n = body.get("faultingThread")
    thread = threads[n] if isinstance(n, int) and 0 <= n < len(threads) else next(
        (t for t in threads if isinstance(t, dict) and t.get("triggered")), None)
    if not isinstance(thread, dict):
        return ()
    images = body.get("usedImages") if isinstance(body.get("usedImages"), list) else []
    out = []
    for frame in thread.get("frames") or []:
        if not isinstance(frame, dict):
            continue
        i = frame.get("imageIndex")
        image = images[i] if isinstance(i, int) and 0 <= i < len(images) and isinstance(images[i], dict) else {}
        name = os.path.basename(str(image.get("name") or "?"))
        if name in SKIP_IMAGES:
            continue
        out.append(cell(frame.get("symbol") or name, 50))
        if len(out) == TOP:
            break
    return tuple(out)


def mac_crashes(groups):
    """Counts of the crash reports read, kept and left out, the kept ones put into groups by app, signal and top
    frames."""
    files = report_files()
    counts = Counter(read=len(files))
    for mtime, size, path in files[:MAX_FILES]:
        try:
            header, body = read_report(path, size)
        except (OSError, ValueError, RecursionError):
            counts["unreadable"] += 1
            continue
        if "exception" not in body or not (body.get("procName") or header.get("name")):
            counts["other"] += 1
            continue
        t = report_time(header, body, mtime)
        if t < since:
            counts["before"] += 1
            continue
        why = kept_as(body)
        if not why:
            counts["left out"] += 1
            continue
        exc = body.get("exception") if isinstance(body.get("exception"), dict) else {}
        app = body.get("procName") or header.get("app_name") or header.get("name")
        key = (cell(app, 40), cell(exc.get("signal") or exc.get("type") or "-", 40), top_frames(body))
        g = groups.setdefault(key, {"times": [], "parents": [], "via": Counter(), "parent": Counter(), "ended": Counter()})
        g["times"].append(t)
        g["parents"].append(str(body.get("parentProc") or "").lower())
        g["via"][why] += 1
        g["parent"][cell(os.path.basename(str(body.get("parentProc") or "?")), 40)] += 1
        if why == "magnum" and ended_by(body):
            g["ended"][ended_by(body)] += 1
        counts["kept"] += 1
    counts["capped"] = max(0, len(files) - MAX_FILES)
    return counts


def linux_crashes(groups):
    """Counts of the core dumps coredumpctl lists since since, put into groups by program and signal. None without
    coredumpctl, and a count of timeout or no json when it took too long or printed no JSON."""
    status, out, _ = command([COREDUMPCTL, "--no-pager", "--json=short", "list", "--since",
                                since.strftime("%Y-%m-%d %H:%M:%S UTC")])
    if status == "missing":
        return None
    if status is None:
        return {"timeout": 1}
    if status != 0 and not out.strip():
        return Counter()
    try:
        rows = json.loads(out)
    except ValueError:
        return {"no json": 1}
    counts = Counter()
    for row in rows if isinstance(rows, list) else []:
        if not isinstance(row, dict):
            continue
        try:
            t = datetime.fromtimestamp(int(row.get("time")) / 1e6, timezone.utc)
        except (TypeError, ValueError, OverflowError, OSError):
            continue
        if t < since:
            continue
        sig = row.get("sig")
        key = (cell(os.path.basename(str(row.get("exe") or "?")), 40),
               LINUX_SIGNALS.get(sig, str(sig)) if isinstance(sig, int) else cell(sig or "-", 20), ())
        g = groups.setdefault(key, {"times": [], "parents": [], "via": Counter(), "parent": Counter(), "ended": Counter()})
        g["times"].append(t)
        g["parents"].append("")
        g["via"]["core dump"] += 1
        counts["kept"] += 1
    return counts


def connect(path):
    """A read-only connection. A registry in WAL mode with no -shm beside it (a finished round's) opens immutable."""
    last = None
    for mode in ("mode=ro", "mode=ro&immutable=1"):
        con = None
        try:
            con = sqlite3.connect("file:%s?%s" % (quote(path), mode), uri=True, timeout=5)
            con.execute("select count(*) from sqlite_master").fetchone()
            return con
        except sqlite3.Error as e:
            last = e
            if con is not None:
                con.close()
    raise last


def registries():
    """(path, where) of each run registry: the review registry and the factory's agents store, then the factory's
    local review rounds and the eval replays written since since, newest first, MAX_DBS at most. Then how many local
    review rounds and eval replays there are."""
    found = []
    for pattern, where in ((os.path.join(glob.escape(ftasks), "*", "local-review", "*", "magnum.db"), "local review"),
                           (os.path.join(glob.escape(evaldir), "*", "cases", "*", "magnum.db"), "eval")):
        for path in glob.glob(pattern):
            try:
                mtime = max(os.stat(p).st_mtime for p in (path, path + "-wal") if os.path.exists(p))
            except (OSError, ValueError):
                continue
            if mtime >= since.timestamp():
                found.append((mtime, path, where))
    found.sort(reverse=True)
    rounds = [(path, where) for _, path, where in found[:MAX_DBS]]
    return [(db, None), (adb, None)] + rounds, sum(1 for _, _, w in found if w == "local review"), \
        sum(1 for _, _, w in found if w == "eval")


def run_cli(kind, line):
    """The agent CLI of a run: its session's agent kind, or for a shell role the CLI its line runs; None when
    neither says."""
    kind = str(kind or "").lower()
    if kind and kind != "shell":
        return kind
    m = SHELL_CLI.search(line or "")
    return m.group(1) if m else None


def run_query(con):
    """The query of runs that a registry's schema can answer: the session's agent kind and a shell role's line only
    where its tables have them."""
    cols = {r[0] for r in con.execute("select name from pragma_table_info('runs')")}
    sessions = "session_id" in cols and "agent_kind" in {
        r[0] for r in con.execute("select name from pragma_table_info('sessions')")}
    kind = "s.agent_kind" if sessions else "null"
    shell = "coalesce(s.agent_kind, 'shell') = 'shell'" if sessions else "1"
    line = "case when %s then r.prompt_text end" % shell if "prompt_text" in cols else "null"
    return """select r.role, r.created_at, r.submitted_at, r.ended_at, r.verified_at, %s, %s
              from runs r %s where r.created_at >= ? and r.created_at <= ?""" % (
        kind, line, "left join sessions s on s.id = r.session_id" if sessions else "")


def runs(paths, lo, hi):
    """(start, end, role, cli) of each run of the registries created from lo to hi, its end GRACE after it ended,
    NO_END after its start when it has no end. The role names a local review round's or an eval replay's run as such.
    Then the number of registries read and of those that could not be."""
    out, read, bad = [], 0, 0
    for path, where in paths:
        if not os.path.isfile(path):
            continue
        try:
            con = connect(path)
            try:
                rows = con.execute(run_query(con), (lo, hi)).fetchall()
            finally:
                con.close()
        except sqlite3.Error:
            bad += 1
            continue
        read += 1
        for role, created, submitted, ended, verified, kind, line in rows:
            start = ts(submitted) or ts(created)
            if not start:
                continue
            end = ts(ended) or ts(verified)
            end = max(start, end) + GRACE if end else start + NO_END
            out.append((start, end, "%s (%s)" % (role or "-", where) if where else role or "-", run_cli(kind, line)))
    return out, read, bad


def coverage(g, spans):
    """How many of a group's crashes fell inside a run, and the roles at work then: each role with how many of the
    crashes its runs cover, roles with the same count together, most first. A crash whose parent is an agent CLI
    counts only the runs of that CLI. Overlap says which roles could have caused a crash, not which did."""
    seen, inside = Counter(), 0
    for t, parent in zip(g["times"], g["parents"]):
        roles = {role for start, end, role, cli in spans
                 if start <= t <= end and (parent not in CLIS or cli == parent)}
        inside += bool(roles)
        seen.update(roles)
    tied = {}
    for role, n in seen.items():
        tied.setdefault(n, []).append(role)
    n = len(g["times"])
    return inside, ". ".join("%d/%d: %s" % (k, n, ", ".join(sorted(tied[k]))) for k in sorted(tied, reverse=True))


def denials():
    """Lines for launchd's sandbox denials of the last DENIAL_MINUTES at most, by requestor and service."""
    minutes = max(1, min(DENIAL_MINUTES, math.ceil((now - since).total_seconds() / 60)))
    span = "%d hours" % round(minutes / 60) if minutes >= 120 else "%d minutes" % minutes
    lines = ["\n### launchd's sandbox denials (the last %s)\n" % span,
             "Each \"Sandbox restriction\" denial launchd logged of a service lookup, by the process that asked (its name",
             "as the log cuts it) and the service. A sandboxed browser that cannot reach the WindowServer",
             "(com.apple.windowserver.active) aborts and shows a crash dialog. Read with `log show --last %dm` and cut at" % minutes,
             "%g s. Times are UTC.\n" % LOG_TIMEOUT]
    status, out, _ = command(["log", "show", "--last", "%dm" % minutes, "--timezone", "UTC", "--style", "compact",
                              "--predicate", 'process == "launchd" AND eventMessage CONTAINS "Sandbox restriction"'])
    if status == "missing":
        return lines + ["(log is not on PATH: the denials are left out)"]
    if status is None:
        return lines + ["(log show took over %g s: the denials are left out)" % LOG_TIMEOUT]
    if status != 0:
        return lines + ["(log show failed with status %s: the denials are left out)" % status]
    pairs, last = Counter(), {}
    for line in out.splitlines():
        if not DENIAL.search(line):
            continue
        r, s = REQUESTOR.search(line), SERVICE.search(line)
        key = (cell(r.group(1) if r else "-", 40), cell(s.group(1) if s else "-", 60))
        pairs[key] += 1
        last[key] = max(last.get(key, ""), line[:16])
    if not pairs:
        return lines + ["No denial in that time."]
    lines += ["| requestor | service | n | last |", "|---|---|---|---|"]
    for (r, s), n in pairs.most_common(MAX_DENIALS):
        lines.append("| %s | %s | %d | %s |" % (r, s, n, last[(r, s)]))
    lines.append("\n%d denials of %d requestor and service pairs%s." % (
        sum(pairs.values()), len(pairs), ", the top %d shown" % MAX_DENIALS if len(pairs) > MAX_DENIALS else ""))
    return lines


print("\n## Crashes\n")
groups = {}
if system == "Darwin":
    counts = mac_crashes(groups)
    print(textwrap.fill(
        "The crash reports macOS wrote since %s (in MAGNUM_CRASH_DIRS, by default your DiagnosticReports and the "
        "system's, and one folder below) of a process that ran in a pane (its responsible process is herdr-core, herdr, "
        "rex, iTerm2 or Terminal: via pane), that an agent CLI or a shell started (its parent is codex, claude, node or "
        "a shell: via agent), or of magnum's own binaries (via magnum). \"Parent\" counts the group's crashes by the "
        "process that started them, and \"ended by\" says for magnum's own crashes what ended the process and the launchd "
        "job it ran in. A group is one app with one signal and the same "
        "top %d frames of its crashed thread, without the kernel's, pthread's and libc's. \"In a run\" counts the "
        "crashes inside a magnum run (from its prompt to %d minutes after its end, %d hours when it has none), and "
        "\"roles then\" gives each role at work then with how many of the group's crashes its runs cover (n/total), "
        "roles with the same count together. A crash that codex or claude started counts only the runs of that CLI. "
        "The roles of one round run side by side, so overlap says which roles could have caused a crash, not which "
        "did. Times are UTC. A crash shows these and its app, signal, frames and times, nothing else." % (
            since_s, TOP, GRACE.seconds // 60, NO_END.seconds // 3600), 118))
elif system == "Linux":
    counts = linux_crashes(groups)
    if counts is None:
        print("(crash reports were not read: this machine runs Linux and coredumpctl is not on PATH)")
    elif counts.get("timeout") or counts.get("no json"):
        print("(crash reports were not read: coredumpctl %s)" % (
            "took over %g s" % LOG_TIMEOUT if counts.get("timeout") else "printed no JSON list"))
        counts = None
    else:
        print("The core dumps coredumpctl lists since %s, by program and signal (coredumpctl names no parent and" % since_s)
        print("no frames). \"In a run\" and \"roles then\" are as on macOS. Times are UTC.")
else:
    counts = None
    print("(crash reports were not read: evidence.sh reads them on macOS and Linux, and this machine runs %s)" % cell(system, 30))

if counts is not None:
    if groups:
        times = [t for g in groups.values() for t in g["times"]]
        lo = (min(times) - timedelta(days=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
        hi = (max(times) + GRACE).strftime("%Y-%m-%dT%H:%M:%SZ")
        paths, local, evals = registries()
        spans, read, bad = runs(paths, lo, hi)
        print("\n| app | signal | top frames | via | parent | ended by | n | first | last | in a run | roles then |")
        print("|---|---|---|---|---|---|---|---|---|---|---|")
        order = sorted(groups.items(), key=lambda kv: (-len(kv[1]["times"]), -max(kv[1]["times"]).timestamp(), kv[0]))
        for (app, sig, frames), g in order[:MAX_GROUPS]:
            inside, then = coverage(g, spans)
            print("| %s | %s | %s | %s | %s | %s | %d | %s | %s | %d | %s |" % (
                app, sig, " < ".join(frames) or "-", ", ".join(sorted(g["via"])), cell(tally(g["parent"]), 200),
                cell(tally(g["ended"]), 200), len(g["times"]), utc(min(g["times"])),
                utc(max(g["times"])), inside, cell(then or "-", 400)))
        if len(order) > MAX_GROUPS:
            print("\n%d smaller groups left out." % (len(order) - MAX_GROUPS))
        print("\nRuns read from %s: the review registry, the factory's agents store, and the local review rounds (%d) and"
              " eval replays (%d) written since %s%s." % (count(read, "registry", "registries"), local, evals, since_s,
                                                          ". %s could not be read" % count(bad, "registry", "registries")
                                                          if bad else ""))
    else:
        print("\nNo crash kept.")
    if system == "Darwin":
        print("\n%d reports read: %d kept, %d of other processes left out, %d no crash, %d from before the since, %d"
              " unreadable%s." % (counts["read"] - counts["capped"], counts["kept"], counts["left out"], counts["other"],
                                  counts["before"], counts["unreadable"],
                                  ", and %d older ones over the cap of %d not read" % (counts["capped"], MAX_FILES)
                                  if counts["capped"] else ""))
if system == "Darwin":
    print("\n".join(denials()))
PY
	echo "(the crash reports could not be read: see the error evidence.sh printed)" >>"$out"

git -C "$repo" log --since="$since" --format='%h %ad %<(150,trunc)%s' --date=short >"$dir/gitlog.txt"

echo "$out ($(wc -l <"$out" | tr -d ' ') lines), $(wc -l <"$dir/reports.txt" | tr -d ' ') report dirs, $(wc -l <"$dir/gitlog.txt" | tr -d ' ') commits"
