# Landing and installing

You land every agent's work yourself, one commit range at a time, on `master` in the main checkout of the Mac.

Landing happens on the Mac alone: the Mac pushes master to origin, and the server fast-forwards to it. `scripts/land.sh`
refuses off macOS, before it touches master. The server commits too: the daemon's learning loop lands its learned rules on
the server's `master`. Before a landing, make sure that the server's head is on origin's master; if it is not, fetch and
merge it, never rebase it, or the server cannot fast-forward.

## Before landing

1. Read the agent's report and the diff (`git diff master <branch>`). Check the decisions it made on its own and the
   tests it names. A report is a claim: open the files behind anything important.
2. Make sure that the main checkout has no uncommitted changes. Another session may edit files there (README, for
   example): ask it to commit, or stash only its file, fast-forward, and pop, then tell it you are done.

## Land

`scripts/land.sh <branch-or-sha>` fast-forwards master when it can, and otherwise cherry-picks the commits. It
dry-runs every migration the server's two registries lack on the run's snapshots of them (it refuses a new migration
when there is none), runs the gate and pushes. It builds nothing. Both sides append to `docs/DECISIONS.md`, above its last section, `## Learned
rules` (the self-improving loop's), so it conflicts there nearly every time: when the commit only appends there,
land.sh keeps both sides by itself (master's file, then the commit's entries, then master's Learned rules; read
them in the diff). A commit that writes into the Learned rules section is not merged by itself: move its entry
above the section. Any other conflict stops, with DECISIONS.md already resolved and staged: resolve the rest (the
config comments: keep both sides' keys; SKILL.md: keep both rules and raise its size cap by the minimum; golden
files: resolve the files they render first, then `go test ./internal/agents -update`), `git add` it, run
`git cherry-pick --continue`, then `scripts/land.sh --continue <branch>`: it picks the rest of the range, skipping
the commits whose subject master already has (a resolved commit no longer matches its patch), then gates and pushes.

When the operator has not said that master may go to origin in this run, land with `scripts/land.sh --no-push
<branch-or-sha>` (and `--continue --no-push`): the landing and the gate as always, and no push. Its last
lines say how many commits master is ahead of origin/master: name that push in the run log's `waiting for the
operator:` line.

`scripts/selftest.sh` tests the scripts here (all but `clean-worktrees.sh`) against throwaway repositories with fakes; run it after changing a script. `scripts/scrub.py`, evidence.sh's port of the factory's scrub, must mask every
byte the Go scrub masks: after changing it or the Go scrub, also fuzz it for a few minutes,
`go test -run '^$' -fuzz FuzzEvidenceScrubMasksEveryByteScrubMasks ./internal/scrub` (its seeds run in
`make test`).

After landing, tell every running agent that master moved: the new sha, the files the landed work touched, and the
migration numbers now taken.

## Install

1. Wait for the CI of the pushed commit: `scripts/ci.sh <sha>`, in the background. The Linux and Lint jobs count; a
   failure is fixed on master first.
2. Give the session that owns the server's installs the commit, what in it needs a restart (prompts, skills, engine,
   agents, pipeline, factory) and any migration, and ask for the install at a quiet moment. One install per wave, not
   one per landing: a drain holds every new round until the rounds in flight end. Push nothing while an install runs.
3. It is live when that session says so and `magnum status` shows the commit. Then read the warn and error lines of the
   server's logs since the restart.

Never install, build or restart on the Mac: `scripts/restart.sh` refuses on a machine without an installed daemon.

## Restart, on a machine with the daemon

This section is for an operator whose daemon runs on the machine of the checkout, and for what the server's install does.

The daemon reads prompts and the review skill when it starts, so landed work is live only after a restart.
Restart once per wave, not once per landing: a drain holds every new round until the rounds in flight end (22 drains
in the 2026-10-14 run held new rounds for 482 minutes, 11% of the window, and stopped the skill gate and the
whiteboards each time). Land the wave, restart when its last daemon-side commit is in, and restart again only for a
later landing the daemon loads (prompts, skills, engine, agents, pipeline); a docs-only or CLI-only landing needs none.

- No new migration: `scripts/restart.sh` builds and runs `magnum daemon-restart --drain`: no new round starts
  (requested ones included), the rounds in flight end, and the daemon restarts. Waiting for an idle moment without
  holding new rounds once took more than 30 minutes while rounds kept starting.
- A new migration: `scripts/restart.sh --migration` pauses automatic reviews with the running binary and waits for
  the rounds in flight, builds, then restarts with the new binary's drain (which also waits for a round a request
  started meanwhile) and resumes. A binary with a newer schema cannot run CLI commands (the board included) until
  the daemon restarts on it, so the build happens only right before the restart.

Both wait at most `--max-wait` (default `30m`; after it nothing is restarted) and print the rounds they wait for
every 5 minutes. Run either in the background and check its output when it finishes. Then make sure that `magnum status` shows no
pauses and no build mismatch, and read the warn and error lines of the daemon log since the restart.

Exit status 3, from `restart.sh` as from `magnum daemon-restart` and `magnum factory install`, means that the restart is
done but the new daemon began no tick within 90 s, or its first tick did not end within 5 minutes of its start (the
warning says which). `restart.sh --migration` still resumes automatic reviews then. Read
the warning above it: when it names a volume, macOS may be waiting for an answer to its access prompt, and `magnum
doctor`'s signature row says why. Do not restart again for it. In a chain, `&&` stops at a 3, so run `magnum factory
install --drain` after a `daemon-restart` that exited 3 anyway.

The factory daemon is a second daemon with its own job. It loads its prompts (`prompts/factory-*.md`) and
writes this build's review skill as its local review's candidate when it starts. So a landing in `internal/factory`,
in a factory prompt, or in the review skill or prompts that the local review uses is live there only after
`magnum factory install --drain`, which waits for the work in flight and starts the daemon on the build (plain
`install` refuses while work runs). A factory migration needs the same command
before the factory CLI works again. Then make sure that `magnum factory status` shows the daemon running, and read
the warnings of `~/.local/state/magnum/logs/factory.log` since the restart.

## Run log

Append one entry to `~/.local/share/magnum/improve/runs.md` on the Mac per run, the one run log (never to a copy on the
server):

```md
## <run id, e.g. 2026-10-07T08:30>

- since: <the since this run used, an RFC 3339 UTC time such as 2026-10-07T06:30:00Z, which evidence.sh takes>
- factory since: <the factory since this run used, in the same form>; next: <this run's start when its lens 13 read the factory's tables, else the same>
- evidence: <rounds, posted reviews, misses, warn/error kinds: the headline numbers>
- measures: <PASS@1, 5+, the missed-earlier share and MAGNUM ONLY over the run's window, and the last run's>
- landed: <sha: one line each>
- live since: <the server's restart time, or "pushed, not installed yet">
- waiting for the operator: <item: the question>
- parked: <item: why, and what would justify it>
- next run: <what to look at first, and the measurements to read>
```

The `measures` line comes from `magnum stats --since <date> --json`, so every run reads one definition
(DECISIONS "`magnum stats` counts the reviewed heads to a pass and the merges on magnum's approval alone"),
never its own SQL: PASS@1 and 5+ of the others' PRs in total, the missed-earlier share of the re-reviews'
P0-P2 (full passes apart) and MAGNUM ONLY of AUTO-APPROVED per repository. `--since` takes a date (local
midnight) or a duration (7d, 36h), not an RFC 3339 time, so pass the local date of the run's since, which starts
at or before it (the window may add the rounds of that day before the since). evidence.md's first lines name that
date in the command, so no `date` call is needed, whose flags differ between macOS and Linux:

```bash
day=<the date in evidence.md's "magnum stats --since <date> --json">
magnum stats --since "$day" --json | jq -r '(.convergence.rows[] | select(.repo == null and .authors == "others")) as $c
  | "PASS@1 \($c.pass_at_1)/\($c.prs), 5+ \($c.five_plus)/\($c.prs), missed earlier \(.convergence.rereview_findings.missed_earlier_share * 100 | round)% of \(.convergence.rereview_findings | .new + .missed_earlier + .fallout) re-review P0-P2, MAGNUM ONLY \([.approvals[] | "\(.repo) \(.magnum_only)/\(.auto_approved)"] | join(", "))"'
```

Compare them with the last run's `measures` line; they are a trend to read next to the misses, never a target.

Keep the run directory (`~/.local/share/magnum/improve/<run id>/`: evidence, plan, specs). It stays on this machine;
never copy it into the repository. The mirror (`~/.local/share/magnum/improve/server/`) holds the last run's data alone, and
the run's close removes it: it is the server's whole registries. Quote in a spec what it needs from a report.
