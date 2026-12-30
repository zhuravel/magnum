---
name: magnum-improve
description: Runs one turn of magnum's improvement loop. It gathers evidence of what magnum did since the last run (posted reviews, findings, misses, author replies, failures, operator interventions, and the factory's tasks with their local reviews), dispatches parallel subagents to analyze it and to review and simplify the code, fixes what is wrong, builds justified improvements in isolated worktrees, lands them through the gate and hands them to the server's install. Use when the operator runs /magnum-improve or asks for an improvement pass, a review of recent magnum reviews, or "what should magnum do better".
---

# magnum improvement loop

You orchestrate. Subagents gather evidence, analyze, write code and test. You verify what they claim, decide,
review every diff and land it. One run is one turn of the loop; the run log lets the next run continue.

Read first, every run: `AGENTS.md` (binding), `docs/DECISIONS.md` (do not re-propose a rejected alternative
without new evidence), and the project memory, which holds operator decisions such as "the board stays one line per
PR" and "never a second CODEX_HOME".

## Where a run works

Magnum works on the server; a run works on the Mac, where the operator starts it.

- **From the server, read-only:** the evidence. `scripts/server-evidence.sh` brings the registries, the reports, the logs
  and what evidence.sh counted in the transcripts; the transcripts themselves are read on the server
  ([analyst-rules.md](analyst-rules.md)). The Mac's own registry and reports are from before the move: never read them.
- **On the Mac:** the analysts, the code, the tests, the landing and the run log. `~/.local/share/magnum/improve/runs.md`
  of the Mac is the one run log; a copy on the server is an old one that no run reads or writes.
- **On the server, through `magnum`:** the operator's `magnum` command on the Mac runs on the server, so `magnum status`,
  `logs`, `retro`, `misses`, `stats`, `notes` and `eval` in this skill read and act there.
- **When the server does not answer, stop and say so.** No script falls back to data of the Mac.

An operator whose daemon is installed on the machine of the checkout runs `scripts/evidence.sh` with the same arguments
instead, reads `~/.local/share/magnum` where this skill says the mirror, and installs with `scripts/restart.sh`.

## The run

1. **Preflight.** Read `~/.local/share/magnum/improve/runs.md`; the last entry gives `since` (default: 3 days ago),
   `factory since` (the factory's own cursor: the `next:` of its `factory since` line, the start of the last run whose
   lens 13 read the factory's tables; default: `since`) and the items it left pending. Make sure that the checkout is
   clean on `master` and has every commit of the server's `master`, that `magnum status` shows a running daemon, and
   that usage leaves room: Claude (`npx -y ccusage@latest blocks --active --json`) and Codex (the `codex:` line). Stop
   and say so when either window is at or above 90%.
2. **Evidence.** First run `magnum retro --lookback <days since>` and wait for `magnum logs` to show it done, so
   other reviewers' comments on recently closed PRs are classified. PRs closed less than 24 hours ago wait for the
   next run, so that late reviews can arrive. Then
   `scripts/server-evidence.sh --factory-since <factory since> <since> <run-dir>` (about 3 minutes; run it in the
   background) runs `scripts/evidence.sh` on the server and brings back its files and, into the mirror
   `~/.local/share/magnum/improve/server/`, a snapshot of the registries, the listed reports' text files and the logs.
   It stops when the server does not answer or its daemon stands still: then the run ends here, and says so.
   evidence.sh writes `evidence.md`, a list of review report directories (in the mirror), the git log since, and
   `claude-review-origin.txt` (which rejected findings of claude-review alone are bullets of its own Rejected list, a
   title match behind the `self` columns). Its last table, "Rules applied",
   counts the reports that hold each review rule's phrase (`rules.txt`, one `<rule> | <pattern>` line per rule; a
   new rule is one line); a rule at 0 for three runs is a cut candidate when the review skill is at its byte cap.
   With a factory registry it ends with the factory's tables, read from `factory since` (tasks, the PRs they
   published, their local review cycles and findings, failures, holds and alerts, operator inputs, the time per stage,
   the waits on you by cause, the take rate of the recommended answers by the role that raised the question, and each
   task's `notes.md`, the liaison's notes, scrubbed as the factory scrubs what it keeps, by `scripts/scrub.py`), and
   `factory-reports.txt` lists the local review rounds' report directories since then. A factory PR's comments by
   people are misses of its local review (lens 0), and the factory's costs are lens 13's. A run whose lens 13 did not
   run leaves `factory since` where it was, so the next run reads the factory's evidence this one left.
   Before them, the skills and subagents of the Claude agents (lens 11): per role, the skills the Claude sessions
   loaded since `since` (starred where magnum invokes them) and their subagent calls by model.
   It ends with the crashes since `since` (lens 5): crash reports of panes, agents and magnum grouped with the roles at
   work then, and launchd's sandbox denials (a `log show` of up to two minutes).
   Read the summary yourself; it is the shared input of every analyst. Lens 13 runs whenever the factory's tables
   list a task.
3. **Analysis wave.** Start the analysts in [lenses.md](lenses.md) in parallel, each with the evidence path and its
   lens; every analyst prompt names [analyst-rules.md](analyst-rules.md) (read-only work and the return format) by
   absolute path. Lenses 0 and 1 run every time: what other reviewers found and magnum did not, and what magnum
   posted that people rejected or deferred. They are how the loop learns. Up to 8 at once. A later wave of analysts
   may run beside the builders: the session runs at most 20 subagents at once, builders' helpers included.
4. **Verify.** For every item you might act on, open the cited files, rerun the cited query or read the cited
   review. Drop an item you cannot confirm. Merge duplicates across lenses.
5. **Decide.** Sort the confirmed items with the autonomy rules below. Write the plan to `<run-dir>/plan.md`; it
   lists each running builder with the files it owns, kept current as builders start and land. Ask
   the operator once, in one message, about every item that needs approval, with your recommendation and its
   evidence; do not wait for that answer before starting the items that need none. A request the operator makes
   during the run becomes a spec of the same run.
6. **Build.** One spec per item from [spec-template.md](spec-template.md), saved in `<run-dir>/specs/`. One worktree
   agent per spec (Agent tool, `isolation: "worktree"`), at most 4 at a time (up to 6 with disjoint files when the
   operator asks for a larger push), never two on the same files. Every agent prompt names `common-rules.md` and its
   spec by absolute path. A builder starts helpers only in its own worktree, or removes their worktrees before it
   reports. A finding that arrives later (a later analyst, a builder's report) in files a running builder owns goes
   to that builder by message (SendMessage, with the evidence); any other becomes a new spec.
7. **Land.** Follow [landing.md](landing.md) for each finished agent: read the diff, land, gate, push, tell the
   running agents that master moved. The landing ends with a green CI (`scripts/ci.sh <sha>`); then the session that owns
   the server's installs puts it live at a quiet moment. Nothing is built or restarted on the Mac.
8. **Close.** Append the run to `runs.md` with [the run log format](landing.md#run-log). Remove finished worktrees
   with `scripts/clean-worktrees.sh`, and the mirror with `rm -r "${MAGNUM_IMPROVE_DIR:-$HOME/.local/share/magnum/improve}/server"` (whole registries,
   which only a run needs here). Save a durable operator decision in the project memory. End with a short report:
   what landed, what is live, what waits for the operator, and what the next run should look at first.

## The evidence standard

New work must be justified. Every item states:

- the problem, with evidence: numbers from the registry or the events, a PR and round, a posted review, a thread
  reply, or a diff hunk;
- the user-visible effect of the change, for the PR author, the reviewer or the operator;
- the cost: effort, and the Codex or Claude usage it adds or saves;
- the risk, and how the next run measures whether it worked.

An item without evidence is not built. If it is plausible, build the measurement first (a stats view, an event)
and let a later run decide. Prefer removing, merging or simplifying over adding.

## Autonomy

Do without asking:

- a bug or regression, fixed test first;
- a simplification with no change of behavior;
- flaky tests, documentation that is wrong, and new measurements;
- an eval case for a real P0-P2 miss, added to the server's `~/.config/magnum/eval.toml` (the corpus is never tracked).

A skill or prompt change made for a miss counts as visible to authors: ask, and propose to prove it with
`MAGNUM_IMPROVE_RUN=<run-dir> scripts/eval-at.sh <sha> <label> <the miss's case>...` at master before and at the
builder's commit after, in the background (it hands the commit to the server, runs `magnum eval run` there from a
throwaway worktree at that sha and logs to `<run-dir>/tmp/`; each replayed case costs a review round of Codex usage). Name the cases the change targets
plus 2 guard cases, picked as the skill gate picks its guards (cases whose newest replay found a defect, the least
recently replayed first), so the proof shows what the change loses as well as what it finds: `magnum eval guards`
prints them one per line and only reads, so take them once into a file and pass the same ones before and after:
`magnum eval guards >"<run-dir>/tmp/eval-guards.txt"`, then `scripts/eval-at.sh <sha> <label> <the miss's case>...
$(cat "<run-dir>/tmp/eval-guards.txt")`, which zsh and bash both split into one case per line (zsh passes an
unquoted `$guards` as one argument, which made `magnum eval baseline` fail on 2026-11-12). Run it unpiped: it exits
non-zero when the build, the baseline or the run fails, and a pipe (`| tail`) reports its last command's status
instead; read the log it names for the report. One case replays
once at a time (a second replay of a case, the gate's included, waits for the first), so start the after once the
before ended. A case a stored run replayed with the same skill, prompts and role config (run.json's `inputs`) is
reused, not replayed, so the "before" usually costs nothing; one at a commit with other Go code is reused with a
note that says so. The inputs leave magnum's code out: to measure a code change, pass `--fresh`, which replays
every case. It prints the report with the Codex points each replayed case used (`codex: +2 points (…)`): record them in
runs.md. A report line `notes differ from <run>` means the two runs' judges read other repository notes, so the
comparison mixes a notes change with the skill change.

Ask first, in the one batched question:

- anything the PR author sees: review text, format, frequency or noise;
- board layout (show a mockup), and a new default that costs Codex or Claude usage;
- posting identity, approvals, security trade-offs, edits to the operator's config, and removing a feature.

Never:

- post or reply on GitHub, or run `bin/magnum`, herdr, mysql, launchctl or git against real directories from an agent;
- put a private organization, repository or person into a tracked file;
- re-propose something a decision or the operator rejected, without new evidence.
