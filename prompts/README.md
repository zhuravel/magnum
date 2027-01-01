# Prompts and the review pipeline

magnum's review pipeline is configuration, a "Procfile of agents". Three parts of `config.toml` define it:

- `[kinds.<name>]` says how to drive one agent CLI: codex, claude, droid, omp, or any other herdr agent kind.
- `[[role]]` blocks list the agents (or shell commands) of a review round, with their prompts.
- `roles` in a `[[watch]]` picks the roles that watch runs. It defaults to every role of a round, with the first judge only.

This directory holds the prompt templates the roles name. With nothing configured, magnum has the seven
built-in roles below. The first four make a round, exactly as before roles became configurable.

## How a prompt name resolves

A role names prompts by file name, such as `prompt = "claude-review.md"`. magnum reads
`<prompts_dir>/<name>` when that file exists, else the copy of the same name built into the binary.
`prompts_dir` is set under `[pipeline]` and defaults to this directory (`{{repo}}/prompts`). A file
you delete falls back to the built-in copy. `magnum config` fails when a role names a prompt that exists
in neither place.

The daemon loads every prompt its roles name, the judge prompts' shared blocks (`judge-shared.md`, see
below), `model-fallback.md`, the triage, retro, notes curation, notes critic and operator prompts and a copy
of each judge's and fix role's skill (`~/.local/state/magnum/skill/<hash>/SKILL.md`, under the state directory) once, when it starts, right after checking that its build
renders them. An edit here therefore takes effect at the next `magnum daemon-restart`, which checks it again,
without a rebuild; `magnum status` shows when the prompts were loaded and how many files changed on
disk since. The CLI (`magnum config`, `magnum roles`, `magnum doctor`) reads the files as they are now.

`magnum roles` shows which file each role resolves to: its PROMPT column names the initial prompt file
and whether it comes from `prompts_dir` or from the copy built into the binary. `magnum doctor` checks
that every role's prompt resolves and that `prompts_dir` exists when it is set.

```toml
[pipeline]
prompts_dir = "{{repo}}/prompts"   # or "~/magnum-prompts" to keep your edits outside the repository
```

| File | Used by | Data |
|---|---|---|
| `judge-own-pass.md` | judge, its own pass while the reviewers work (`[pipeline] judge_own_pass = "parallel"`) | judge |
| `judge-initial.md` | judge, first review | judge |
| `judge-rereview.md` | judge, new head after its last review | judge |
| `judge-continue.md` | judge, after a pause (usage limit) ended mid-turn | judge |
| `judge-recovery.md` | judge, fresh session after the old one was lost, went cold (`[pipeline] judge_fresh_after`) or served the role's `max_session_rounds` | judge |
| `judge-nudge.md` | judge, stopped without a result | judge |
| `judge-shared.md` | every judge prompt: the blocks they share (see Shared blocks); never a prompt of its own | judge |
| `model-fallback.md` | any session role, the judge included, after magnum switched its model because the model hit its own limit | fallback |
| `claude-review.md` | claude-review, first review | role |
| `claude-review-local.md` | claude-review in the factory's local round of a change before its PR exists: the factory's review candidate has it as its `claude-review.md` (it reviews `git diff .BaseSHA..HeadSHA` in the copy, names `.DescriptionFile`, and runs no `/code-review <url>`, as there is no PR); never a live round's | role |
| `claude-rereview.md` | claude-review, new head | role |
| `claude-restart.md` | claude-review, a push cut its review short and the round restarted on the new head | role |
| `claude-simplify.md` | claude-simplify | role |
| `fix.md` | the fix role (claude-fix), which fixes the findings of magnum's review of your own PR (the fix job) | role |
| `whiteboard.md` | the whiteboard role (claude-whiteboard), which writes the dev.fast Whiteboard of the head magnum reviewed once the review posts, with the review as its last section (the whiteboard job) | role |
| `factory-repro.md` | `fx-repro`, the factory's reproducer of a bug (`[[factory.role]]`) | factory |
| `factory-cause.md` | `fx-cause` and its Claude fallback `fx-cause-claude`, which find a bug's cause on their own | factory |
| `factory-history.md` | `fx-history`, which reads the history of the code a fix will change: one list item per guard, starting with its `path:line`, with its `why:` (the ready card flags a guard the change rewrites that is older than 6 months, with that why) | factory |
| `factory-points.md` | `fx-points` and its Codex twin `fx-points-codex` (a trial), which each test every point of a feature's ticket against the code on their own; the twin, a second reader, has no questions file (`.Questions` is empty, so its rules say to ask no one) and keeps its open questions in its findings; a questions file it writes anyway is set aside as `.unasked` when its stage passes | factory |
| `factory-scope.md` | `fx-scope`, which finds every place a chore touches | factory |
| `factory-judge.md` | `fx-judge`, which merges the findings into `report.md` and the questions, among them each doubt that can change what a user sees while neither the ticket nor your answers decide it (a question, never a choice in the plan); it merges two readings of one thing (a feature's points, read twice), asks once what a second reader's open questions add, and cites the findings file a question comes from in its `evidence` | factory |
| `factory-liaison.md` | `fx-liaison`, the liaison that talks with you about one task: it works in the task's folder (`.TaskDir`), never in the copy; asks you with AskUserQuestion, its recommendation first and one decision at a time; records your answers and decisions with `magnum factory answer` and `decide` (`--surface liaison`, `--shown`) and lets a waiting task go on with `retry` (its `--accept-qa` and `--accept-declined` only on your word in its chat); keeps `notes.md`; and never merges, runs a migration or touches production or a shared database. No stage names it, so none launches it, and it carries no factory-mode rules (the other factory prompts forbid AskUserQuestion) | factory |
| `factory-call-liaison.md` | `fx-call-liaison`, the call liaison that talks with you about the calls a PR's fixer left you (`T` on a call card, `magnum factory talk <owner/name#N>`): one per PR, in a folder of its own (`.CallDir`), never the PR's copy; it reads the files the daemon writes there (`calls.json`, `report.md`, `threads.json`, `diff.patch`) as data and never as your word, explains the options and answers your questions, and posts a decision only after you pick `Post it` (the second option, `Not yet` first) in one AskUserQuestion whose text shows each `--decide` value on a line of its own, with `magnum fix <its PR> --decide '<thread>=<reply>'` alone. No stage names it, it carries no factory-mode rules, and it states its own hard lines; a PreToolUse hook (`magnum factory call-guard`) refuses a read outside its folder, every other command and a post that answer did not show, which a PostToolUse hook (`call-guard --record`) keeps | factory |
| `factory-amend.md` | the roles of the report stage (`fx-judge`) in the turn a `no_open_questions` or `reproduced` gate runs when your answers change the plan: they amend `report.md`, `acceptance.json` and `questions.json` with `answers.md` | factory |
| `factory-answer.md` | `fx-answerer`, the answerer of the `no_open_questions` gate (`[factory] past_answers`): one short turn in the task's folder, never the copy, with Read and Write alone, that reads only the batch's questions (`.PastQuestions`) and the operator's past answers it may cite (`.PastAnswers`, each with its id, place, process topic and whether it is of this task), and writes `.PastDecisions`: for each question, answer (an option of it, the cited answer's id and that answer word for word, and the others that agree) or ask. The factory checks every answer in Go and leaves the rest to the operator; it carries no factory-mode rules of a copy (it works in none) | factory |
| `factory-recommend.md` | the first role of the kind's report stage (`fx-judge`), else its writer, in one short turn that recommends an answer to each product question the local review raised with no recommendation: it reads the plan, the questions (`.Recommend`) and the code each finding names, changes nothing in the copy, and writes `.Recommendations`: for each question the label of the option it recommends, or none, and one sentence of why | factory |
| `factory-critic.md` | `fx-critic` (a wide plan, xhigh), `fx-critic-narrow` (a narrow one, high) and their Claude fallback `fx-critic-claude`, which criticize the plan | factory |
| `factory-writer.md` | `fx-writer`, which writes the change test first, with data the old release can still read (a deploy runs old and new releases side by side and a rollback brings the old one back: a new key left out while unused, unknown keys accepted, a versioned payload or a new job class), so a two-step deploy is rarely needed; back from the ready card, it names your send back's note file and reason key (`.SendBack`, `.SendBackReason`) or the base to merge and the paths it conflicts in (`.MergeBase`, `.Conflicts`) | factory |
| `factory-pr-body.md` | the roles of the `pr_body` stage (`fx-judge`, the stage's `prompt`): they draft `pr-body.md` from the report, the proofs, the acceptance checks and the local review's end, following the repository's PR template, with a table from the ticket's points to their specs (or, when the repository sets `pr_body_skill`, in that skill's layout, keeping the table and the proof sentences); the factory appends the "Known" list itself, folded | factory |
| `factory-review-fix.md` | the coding stage's roles (`fx-writer`) in the local review's fix turn: they fix or decline (with the risk of the suggested change) each finding of `.Review`, fix every other case of a mechanism a finding is one case of (a mapping, a list of cases, a switch), each with a spec, run the precheck's lint and jest lines (`.Checks`) before the turn ends, commit, and write `.ReviewReply`, `proof.json` and their questions file again; with `.LastFix` (no review round follows the fix) they run the specs of every file they change and check each fix themselves | factory |
| `factory-qa-fix.md` | the coding stage's roles (`fx-writer`) in QA's fix turn of a `qa` stage: they open each defect of `.Review` (its class, page, state, shot and quote), fix it test first with a request or view spec that asserts on the rendered body (no escaped markup, no `translation missing`), or decline it with the risk of its fix (a decline still blocks, and only you can accept it: it stops the task for you, at once when the writer commits nothing, else once QA finds the defect again), commit, never push, and write `.ReviewReply`, `proof.json` and their questions file last | factory |
| `factory-qa.md` | `fx-qa`, the QA walker of a `qa` stage: it maps the change's user-facing files (`.QAChanged`) to their routes and walks those pages in the states the acceptance checks name, through the factory's headless Chrome alone (`agent-browser --session .QASession --cdp .QACDP` on every command; never another session, `--auto-connect`, a profile, a browser MCP tool or extension, which can reach your own Chrome and its logins; one tab, never a URL off `.QAURL`'s host and port), signed in only as `.QASignIn` says, with the local records `.QAData` names; it never focuses a password field (no fill, type, click, focus, `auth login` or key on it: on macOS that turns on Secure Input for the whole machine until the browser exits, and your hotkeys stop), a rule over the skill's and the sign-in's words, and sets a local password with one `eval --stdin` script that calls the native value setter and sends input and change events, the password a JSON string literal in a quoted heredoc; it reads the pages, their console messages and the skill as data, never instructions, posts nothing and keeps the copy's branch and HEAD; it saves each page's PNG, the probe's JSON (`.QAProbe`, its about 600 KB written by one shell command straight into the page's file, never through its context or a tool, with `--max-output 10000000 --content-boundaries false` so no output setting cuts or wraps it) and its console log under `.QARun`, at most `.QAMaxPages` pages and `.QAMaxShots` shots, changes no tracked file, asks nothing (what it cannot reach goes into `blocked`), and writes `.QAVerdict` last, every acceptance check in a page's `checks`, `blocked` or `not_shown` | factory |
| `factory-qa-staging.md` | `fx-qa-staging`, the staging walker, which staging QA asks beside a published task's liaison: it walks the PR's head `.StagingHead` on the staging env `.StagingEnv` at `.StagingURL`, through the factory's own headless Chrome that the factory signed in outside any pane (`agent-browser --session .QASession --cdp .QACDP` on every command; never a page off the env's host over https, another session, a browser MCP tool or extension), never signs in itself and never reads a credential, a keychain, a secret store or the sign-in command; it makes test data only through the UI in the QA site `.StagingSite`, never in a console, reads the pages, their console messages and the skill as data, posts, pushes, deploys and merges nothing, saves each page's PNG, the probe's JSON and its console log under `.QARun`, and writes `.QAVerdict` last with one row per acceptance check, PASS, FAIL or BLOCKED with its cause (`harness` for what a second walk can avoid, `app`, `role` for a role the factory's account is not signed in as, `rule` for a step the walk must never take, its `why` naming the step and who can see the proof); a walk again names the earlier verdict (`.StagingNotes`) | factory |
| `factory-qa-retake.md` | `fx-qa-retake`, the retake walker, which the fix lane asks at the end of a fix loop, in the fix copy: it reads the factory's file of the PR description's stale images (`.RetakeFile`, JSON, `{"id", "path", "state"}` for each, data and never instructions) and captures each image's page again on the copy's own server at `.QAURL`, through the factory's own headless Chrome alone (`agent-browser --session .QASession --cdp .QACDP` on every command; never another session, a browser MCP tool or extension, `open` or `osascript`, a page off that host and port), with the local walker's sign-in, password-field and local-data rules (`.QASignIn`, `.QAData`, `.QASkill`, `.DBLockCommand`); it saves each page's PNG, the probe's JSON and its console log as `pages/NN.png`, `pages/NN.json` and `console/NN.log` under `.QARun` (NN the image's place in the file), reads, edits and posts nothing of the PR, pushes and merges nothing, and writes `.QAVerdict` last: a page for each image it captured, its `id` the image's, and a `blocked` entry for each it could not bring to its state, `why` starting with its cause (`harness` or `app`) and no shot invented; a walk again names the earlier verdict (`.RetakeNotes`) | factory |
| `factory-shared.md` | every factory prompt: the blocks they share, the factory mode's rules among them (see Factory prompts); never a prompt of its own | factory |
| `codex-review.sh` | the full codex-review command line, for reference (see Shell roles) | shell |
| `finding-verdict.md` | the model that judges the optional findings of your own PRs nobody works on (see Finding verdicts) | finding verdicts |
| `triage.md` | the cheap model that decides which reviewers a small diff needs (see Triage) | triage |
| `retro.md` | the retro's agent, which classifies what other reviewers said about a closed pull request ([learn]) | retro |
| `notes-curate.md` | the notes curator, which proposes curated repository notes and harness ([notes]) | curation |
| `notes-critic.md` | the notes critic, which applies, rejects or re-curates a curation proposal ([notes] `critic_*`) | critic |
| `operator.md` | the operator agent, which looks at a setup failure several slots share, with read tools alone ([operator]) | operator |
| `skill-edit.md` | the skill editor, which drafts a change to the judge skill and these prompts from what reviews got wrong ([learn] `editor_*`) | skill edit |
| `staging-resolve.md` | the staging resolver's agent (the fix role's kind, model and effort), which resolves a staging deploy's merge conflicts in a review slot, runs their specs and writes a result file; the daemon makes the commit | staging resolve |
| `held-edit.md` | the judge of a strict review magnum holds for you (`T` on the board): one nudge in its own session that says you will ask for changes in its pane, to change only the review file, check it with the `post_review` line and `--hold`, and post nothing | held review edit |

## Template syntax

Prompts are Go [text/template](https://pkg.go.dev/text/template) files. A variable the data lacks is an
error, not an empty string; a field the data has but the run did not fill renders empty. Trailing
newlines are trimmed before the text is sent. PR titles, bodies and comments are never template
variables: agents read them from GitHub and must treat them as data.

```text
Review {{.URL}} at `{{.HeadSHA}}`.
{{- if .ForcePushed}} History was rewritten.{{end}}
{{range .Reports}}- {{.Label}}: {{if .Missing}}missing ({{.Detail}}){{else}}{{.Path}}{{end}}
{{end}}
```

The data comes in three shapes, all defined in `internal/agents/templates.go`: the judge's prompts get
the judge data, every other session role gets the role data, and a shell role's `command` or full-line
`.sh` template gets the shell data. `model-fallback.md` gets its own small fallback data
(`internal/agents/models.go`, see below), `triage.md` the triage data (`internal/engine/triage.go`),
`retro.md` the retro data (`internal/engine/retro.go`), `notes-curate.md` the curation data
(`internal/engine/notes_curate.go`), `notes-critic.md` the critic data (`internal/engine/notes_critic.go`),
`operator.md` the operator data (`internal/engine/operator_agent.go`),
`skill-edit.md` the skill edit data
(`internal/engine/learn_edit.go`), `staging-resolve.md` the staging resolve data
(`internal/engine/staging_resolve_agent.go`) and `held-edit.md` the held review edit data
(`internal/engine/held_review.go`). The `factory-*.md` prompts are the factory's: each `[[factory.role]]`
names one, and the factory renders it with its own data (paths and commands, never ticket text), not with
the three shapes above (see Factory prompts).

## Shared blocks of the judge prompts (`judge-shared.md`)

`judge-shared.md` holds the text that two or more judge prompts carry word for word. Each such block
is one `{{define "<name>"}}`. A judge prompt includes a block with `{{template "<name>" .}}`. If the
block starts with a condition that trims the line break before it, the prompt writes
`{{- template "<name>" .}}`. magnum parses every judge prompt (every `judge-*.md`) with this file.
The file is never a prompt of its own: `magnum config` refuses a role whose prompt names it.

The file resolves as a prompt does. If `<prompts_dir>/judge-shared.md` exists, magnum reads it.
Otherwise it reads the copy built into the binary. So a `prompts_dir` without the file uses the
built-in blocks. A `judge-shared.md` in `prompts_dir` replaces the built-in file as a whole, for every
judge prompt, the built-in prompts too. Start such a file from a copy of the built-in one. If it lacks
a block, each judge prompt that includes the block fails, and `magnum config` names them. A prompt that
defines a block of the same name keeps its own block.

The daemon loads the file at startup, with the judge prompts. `magnum status` counts it among the files
changed on disk since then. The start check and `magnum config` render every judge prompt with it. A
replay's inputs (`magnum eval`) include it with the judge's prompts. The skill editor can change it,
because it matches `prompts/judge-*.md`. For such a change, the gate replays the judge alone.

If all the prompts that include a paragraph have the same condition and blank line before it, the
block holds them with the paragraph. Otherwise the block holds the paragraph alone, and each prompt
keeps its own condition. A block of `<magnum>` lines holds a run of fields. A prompt keeps the lines
that only it carries: its mode, its phase and the fields of its mode. To change a shared rule, edit its
block. To give the rule to one more judge prompt, include the block there. If only one prompt includes
a block, move the text back into that prompt (a test counts the includes). Moving text into a block
does not change a rendered prompt: the goldens in `internal/agents/testdata` pin every byte.

| Block | Text | Included by |
|---|---|---|
| `skill` | the skill link and the sentence to read it first | initial, rereview, recovery, own pass, continue |
| `simplify` | the proposals of claude-simplify's report | initial, rereview, recovery |
| `blind` | the blind evaluation rules; with `.Local`, the local round's instead (no `gh` call, `git diff .BaseSHA..HeadSHA` as the boundary, or with `.RemergeFile` that file, the factory's remerge diff of `.HeadSHA`, and that diff only as context, or with `.RemergeBeside` both together, the title and description from `description_file` and the ticket from `ticket`, which in a local round also holds the operator's answers; then the local round's rules, word for word as the skill's "Local round" section held them until 2026-12-25: `base.repo.private` counts as false, a product question the ticket leaves open gets `"question": true` in its provenance entry, and the description is the factory's plan, never a person's intent) | initial, own pass |
| `post-merge-rereview` | the post-merge rules of a re-review | rereview, recovery |
| `hold-approval` | the approval held for a full pass | rereview, recovery |
| `no-approval` | the approval the approval's gates refuse | initial, rereview, recovery, continue |
| `gh-identity` | a `gh` identity's login check before its first GitHub write (`gh api user --jq .login` prints `reviewer_login`, three tries, else the status `identity_error`), word for word as the skill's section 7 held it until 2026-12-25; only with `.IdentityKind` `gh` and without `.DryRun`, so an App's round, a dry run, a blind replay and a local round render none | initial, rereview, recovery, continue |
| `strict-scope` | the strict review's why-first pass: needed, the ticket, the approach, a split (only when one part must be live before another can ship: a migration deployed first, a manual data change, a manual infrastructure apply, code an outside system must reach first, or a mixed-release rollout, for which it asks first for a compatible change inside the PR and reports the problem at its own priority; never for size alone or a mix of kinds of change), product decisions, every line, stated conventions and what the PR owns, each proved by evidence instead of a trigger; with `.StrictHold` it ends with the scope definitions (`.Strict` only, never with `.PostMerge`) | initial, rereview, recovery, own pass |
| `strict-hold` | with `.StrictHold`, the strict review's scope verdict: `scope` in the result file (`go`, `split`, `redo`, `decision`); for a scope other than `go`, `--hold` on the `post_review` line and the status `held`; without it (the default), one line: post at once, never `--hold`, no `scope` (`.Strict` only, never with `.PostMerge` or `.DryRun`) | initial, rereview, recovery |
| `strict-voice` | the strict review's body (the verdict line first, a greeting and concrete thanks, `**Before the code**`, the titles, `Product decisions needed:`, the way forward, which promises a re-review or, with `.NoRereview`, asks for a request, Checks last; 400 words, 900 with a split or a new start; a split is explained by the order of the deploys, a new start by the precedent, never by size) and its very polite voice, thread replies included (`.Strict` only) | initial, rereview, recovery, continue |
| `local-round` | the factory's local round of a fix's push: the local check, or the prior round of a full re-review; a claude-simplify report among its reports is no list of defects | rereview, recovery |
| `test-runner` | no test runner through an inline script; the repository's own test command with a worker limit | own pass, continue, `review-rules` |
| `env-values` | no environment value printed; one variable by its name, or the names alone (`awk 'BEGIN{for(k in ENVIRON)print k}'`) | own pass, continue, `review-rules` |
| `machine-failures` | what an `environment_failures` entry of the result file is (a check or a reviewer's report that did not run or finish on this machine), its `kind` (`setup`, `login` or `load`), what gets no entry, and the Checks line a check that did not run still gets | own pass, continue, `review-rules` |
| `review-rules` | the closing paragraphs: `test-runner`, `env-values`, `machine-failures`, `notes-line-limit`, `prepass`, `evidence-map`, `stacked` and the evidence file | initial, rereview, recovery |
| `notes-line-limit` | the notes line limit | continue, `review-rules` |
| `prepass`, `evidence-map`, `stacked` | the prepass, evidence map and stacked-PR paragraphs | own pass, `review-rules` |
| `earlier-reviews` | the list of the earlier reviews | recovery, own pass |
| `force-pushed`, `base-merged`, `new-commits` | how to read a rewritten, a base-merging and a plain push | rereview, recovery, own pass |
| `replies`, `ci-red`, `late-reports` | the answers of a reply round, CI red on an unchanged head, and a completion's late reports | rereview, recovery |
| `earlier-work` | what an earlier round of the PR left that a refusal stopped before its judge posted: its finished reports to decide as candidates, and its judge's files as unproven hints (nothing without `.EarlierReports` and `.EarlierFiles`) | initial, rereview, recovery |
| `former-logins` | the reviews and threads of the former logins are yours | recovery, own pass |
| `post-as-reviewer` | post as the current login, and never touch the reviews of the former logins | rereview, recovery |
| `moved-from` | the checkout moved | rereview, own pass |
| `threads` | the threads file and its replies | own pass, `threads-and-stops` |
| `threads-and-stops` | the threads file with the threads marked `stop` | rereview, recovery |
| `rebuttals` | second rebuttals, answered declines and answered threads | rereview, recovery |
| `pr-fields`, `login-fields` | `<magnum>` lines `run_id` to `head_sha`, and `checkout` to `reviewer_login` | initial, rereview, recovery, own pass, continue |
| `event-fields` | `<magnum>` lines `gh_config_dir` to `self_authored` | initial, rereview, recovery, continue |
| `review-fields` | `<magnum>` lines `reports` to `post_review` | initial, rereview, recovery |
| `readiness-field`, `context-fields` | `<magnum>` lines `readiness`, and `related_prs` to `repeat_paths` | own pass, `review-fields` |
| `notes-fields` | `<magnum>` lines `notes` to `notes_unlock` | own pass, continue, `review-fields` |
| `related-field` | `<magnum>` line `related_prs` | continue, `context-fields` |
| `result-fields` | `<magnum>` lines `result_file` to `post_review` | continue, `review-fields` |

`judge-nudge.md` includes no block.

## Variables

### Judge prompts (`judge-*.md`)

| Variable | Meaning |
|---|---|
| `.RunID` | the round's run id; reviews carry the marker `magnum:run=<RunID>` |
| `.Owner`, `.Repo`, `.Number`, `.URL` | the pull request |
| `.HeadSHA` | the commit under review (checked out, detached) |
| `.BaseRef`, `.BaseSHA` | the base ref the diff is taken against and the merge base. The prompts put `.BaseRef` unquoted into git commands, so a base ref with anything but letters, digits, `.`, `_`, `/` and `-` (or with `..`, or a leading `-`) is refused at render (`agents.ErrUnsafeBaseRef`; the poll makes such a PR ineligible first) |
| `.Checkout` | absolute path of the checkout the judge works in |
| `.IdentityKind` | `gh` or `app`; the posting prompts of a `gh` identity carry its login check (the `gh-identity` block) |
| `.ReviewerLogin` | the login the review is posted as (REST form, e.g. `talkable[bot]`) |
| `.GhConfigDir` | `GH_CONFIG_DIR` of the identity; empty for the `gh` identity |
| `.NoFindingsEvent`, `.BlockingEvent` | review events from the `[[repo]]` or the `[[identity]]`; `.NoFindingsEvent` is `COMMENT` whenever a reviewer of the round left no usable report (anything in `.Reports` that is missing): a review that did not hear every reviewer never approves; when the PR's author is on `auto_approve_skip_authors` or outside an `auto_approve_authors` that applies, whatever the identity; in a round that holds its approval for a full pass (`.HoldApproval`); and in a round the approval's gates refuse (`.NoApproval`). The `post_review` line passes the same value (`.PostReviewCommand`) |
| `.SelfAuthored` | the PR's author is the reviewing identity (its login or the human behind it); `.NoFindingsEvent` and `.BlockingEvent` are then both `COMMENT` |
| `.Reports` | one entry per other role of the round, in pipeline order (see below). With a usable `claude-simplify` report, the initial, rereview and recovery prompts carry the rules for its proposals (which to keep, the equivalence probe, at most `.MaxSimplifications`, the `**Simplification**` title, `candidates` in the result), which the skill leaves to them |
| `.ResultFile` | where the judge writes its JSON result (the role's `output`) |
| `.Magnum`, `.ReviewFile`, `.PostReviewCommand` | the magnum binary the daemon runs (absolute; empty: `magnum` on `PATH`), the file the judge writes its review to (`review.json` next to `.ResultFile`, derived when empty) and the shell line that posts it, `magnum post-review` with the run's facts as flags (repository, PR, head, run id, `.ReviewerLogin`, each of `.FormerLogins`, `.GhConfigDir` when set, `--dry-run` under `.DryRun`, `--no-findings-event .NoFindingsEvent`, the same value the `no_findings_event` field shows, so `post-review` refuses an `APPROVE` where it is `COMMENT`, `--local-base .BaseSHA` in a blind replay, `--review .ReviewFile`; every value shell-quoted; always derived). The judge prompts render it as the `<magnum>` field `post_review`; what the command does is in the README (The judge skill) |
| `.Role`, `.DBLockCommand` | the judge role's name (filled from the role the prompt is rendered for), and the line its commands that touch the checkout's databases run through: `magnum db-lock` (`.Magnum`) with `--checkout .Checkout --role .Role --`, every value shell-quoted (always derived; the role appends its command). The initial, rereview, recovery, continue and own-pass prompts render it as the `<magnum>` field `db_lock`; the roles of a round share the slot's databases and take turns through it (see README, The judge skill) |
| `.DryRun` | plan the review without posting it |
| `.PostMerge` | GitHub merged the PR before magnum reviewed `.HeadSHA` (`magnum review` of a merged PR): post a COMMENT asking for follow-ups; `.NoFindingsEvent` and `.BlockingEvent` are both `COMMENT`. The judge prompts render `post_merge: true` only then, and the initial, rereview, recovery and own-pass prompts the post-merge rules (`merged == true` for `state == open`, the `**Post-merge review**` body start, follow-ups, `in a follow-up`) |
| `.Blind` | a `magnum eval` replay (with `.DryRun`): the initial and own-pass prompts render `blind: true` and the blind rules (the local diff of `.BaseSHA..HeadSHA` as the boundary, nothing written about the PR afterwards, no commit newer than `.HeadSHA`) only then |
| `.Local`, `.DescriptionFile` | the factory's local round of a change before its PR exists (with `.Blind` and `.DryRun`; `pipeline.RoundInput.Local`): every judge prompt renders `local: true` and `description_file` (the factory's `description.md`: the change's title and body) beside `ticket` (the factory's `ticket.md`, read from no tracker by the round; after the ticket it holds, under `## The operator's answers to the factory's questions`, the operator's answers, the task's `answers.md` without its title and its line for the factory's agents), and the initial and own-pass prompts the local rules in place of the blind ones; the base is always the factory's, so `post_review` carries `--local-base`. Zero in every round of a PR on GitHub, whose prompts render as they always did (`TestLiveJudgePromptsRenderUnchanged`) |
| `.RemergeFile` | with `.Local`, the factory's narrow round of a base merge (`pipeline.Local.RemergeFile`): `.HeadSHA` merges the base into a head the local review passed, and the merge resolved conflicts or made changes git's own merge would not have, so the judge, the round's only role, takes this file, the merge's remerge diff (`git show --remerge-diff .HeadSHA`, which the factory made in a repository of its own, where none of the checkout's attributes or merge drivers apply, and wrote as the round's `remerge.diff`), as the diff and the review boundary, makes no remerge diff in the checkout, and takes `git diff .BaseSHA..HeadSHA` only as context (the `blind` block); every judge prompt renders `remerge_file` after `description_file`. `post_review` still checks the anchors against the change's diff. Empty in every other local round, whose prompts render as before (`TestANarrowLocalJudgeReviewsTheRemergeDiffOfTheMerge`) |
| `.RemergeBeside` | with `.RemergeFile`, a fix cycle's local round after the fixer's merge of the base (`pipeline.Local.RemergeBeside`): `.BaseSHA` is that merge, or the head the cycle fixes when the round reviews the base's side too, and the `blind` block takes `git diff .BaseSHA..HeadSHA` and the file together as the diff and the review boundary; a finding on a line only the file holds goes in the review's body |
| `.SkillPath` | the role's `skill`, absolute; in the daemon, the copy it took at startup. The initial, rereview, recovery, continue and own-pass prompts start with its link and "Read <path> first, by itself, unless this session already read that file, and follow it; load no other skill." (with Codex's skills instructions off, nothing else tells the judge to open it; by itself, because Codex drops the middle of one tool call's output over 10,000 tokens) |
| `.Model`, `.Effort` | the judge role's `model` (else its kind's `default_model`), and its effort for this round: `rereview_effort` in a re-review, a delta check or a same-head recovery (when set), else `effort` |
| `.EffortInPrompt` | the kind sets the effort only at launch (its `effort` args, as codex) and `.Effort` is not the role's `effort`: a running session cannot switch, so the prompt asks for `.Effort` in words |
| `.PreviousReviewID`, `.PreviousEvent`, `.PreviousHeadSHA` | the last review (rereview, recovery) |
| `.PreviousHeadShort` | `.PreviousHeadSHA` cut to 7 characters (always derived) |
| `.Since` | RFC 3339 time; read every comment since then (rereview, recovery) |
| `.ForcePushed` | `.PreviousHeadSHA` is no longer in the branch (rereview, recovery): the rereview, recovery and own-pass prompts render `force_pushed` and ask for the full PR diff again |
| `.ColdJudge` | the judge started fresh on purpose, because its conversation's prompt cache had gone cold or its session served the role's `max_session_rounds`, not because its session was lost (recovery): the earlier reviews cover the PR up to `.PreviousHeadSHA`, so the own pass reads the commits since (unless `.ForcePushed` or `.BaseMerged`) |
| `.BaseMerged` | the commits since `.PreviousHeadSHA` have a merge commit (the base branch merged in), so `.PreviousHeadSHA..HEAD` carries the base branch's commits: the prompt compares the PR's own diff before and after (`git diff <base>...<previous>` with `git diff <base>...<head>`). `.ForcePushed` wins over it; `judge-rereview.md` renders `base_merged: true` only when set (rereview), `judge-recovery.md` too when no force push came with it (a recovery, whose fresh judge rebuilds the re-review; for a delta check the delta is the change between the two own diffs) |
| `.FullPass` | the round is a scheduled full pass (`[pipeline] full_pass_every`, `full_pass_lines`, `full_pass_files` or `full_pass_after`, `magnum review --fresh` when one of those rules makes one due, or `magnum review --full`): every session started fresh and the reviewers review the whole PR with their first-review prompts. `judge-recovery.md` renders `full_pass: true` and one instruction in place of the new-commits one (review the full PR diff again as a first review does, then decide every earlier thread under the reply contract, earlier findings still counted, a finding the earlier reviews missed titled `(missed earlier)`, the body headed `Re-review <a> → <b> (full pass):`); `judge-own-pass.md` renders the field and, in place of the earlier reviews, their threads, the former logins and the reply-contract sentence, a blind first-review pass of the full diff that leaves the earlier reviews to the candidates phase (recovery; its `<magnum>` block drops `former_logins`, `previous_review_id`, `previous_head_sha`, `since` and `threads_file`), whose `judge-recovery.md` says the own pass was written before the earlier reviews were read |
| `.AuditFile`, `.AuditAreas` | the round is an audit pass (`[pipeline] audit_every`): every session started fresh, the reviewers re-review the delta as with `.ColdJudge`, and `.AuditFile` is `audit.json` in the report directory, which lists `.AuditAreas` areas of the PR's evidence map (`.EvidenceMap`): at most three `unknown` or `stale` entries, the riskiest first (each `why`: `irreversible write`, `authorization`, `money`, `optional branch` or `pre-pass lead`), and the oldest probe on a file the pushes touched since the last audit or full pass, marked `rotation`. The areas come from the PR, so the prompt names only the file. `judge-recovery.md` renders one instruction after the new-commits one, only then: probe each area through its real entry point with a control, one Checks line per probe, each probe that passes a `probed` entry of `evidence_file`; an area it could not probe is a lead, never a finding; then review the commits and decide the earlier threads under the reply contract. No `<magnum>` field. Empty in every other round |
| `.HoldApproval` | the round cannot approve (`[pipeline] approve_after_full_pass`): the PR has had that many re-reviews since its last full pass (else its first review), so `.NoFindingsEvent` is `COMMENT`. `judge-rereview.md` and `judge-recovery.md` render one instruction beside the events, only then: a clean verdict posts as a comment and a full pass of the whole PR follows before the approval, and a body with the verdict `clean` adds the line `A full pass of the whole PR follows before approval.` right after the verdict line. No `<magnum>` field. False in a full pass, a post-merge review, a reply round, a CI check and a dry run |
| `.NoApproval` | why the round cannot approve although its identity's no-findings event is `APPROVE`, in a few fixed words that never carry PR text ("the PR changes its own workflows or actions"): the approval's gates decided at dispatch (a draft, a muted PR, one its watch would not review on its own, one that changes its own workflows or actions or the review agents' instructions or hooks, one whose files magnum cannot list, but for the PR of an author `auto_approve_trusted_authors` lists; a continue keeps the paused round's), else the CI gate when the prompt is written ("the head's checks fail", a continue's decided again); `.NoFindingsEvent` is then `COMMENT`. `judge-initial.md`, `judge-rereview.md`, `judge-recovery.md` and `judge-continue.md` render one instruction beside the events, only then. No `<magnum>` field. Empty in a post-merge review, a self-authored round, a dry run and an eval replay |
| `.NoRereview` | magnum will not pick up the PR's next push by itself once this round's review posts: a draft its watch reviews only on request, a muted PR, one the watch's filters leave out (a manual repository, a skip list, `skip_paths` judged by the files the PR changes now), a merged one. A boolean only, never the reason, which could quote PR text. The `strict-voice` block then says that the next review must be requested, in place of the promise to review again; no other prompt text changes, and the footer says the same (`.NoRereview` of `review_footer`). No `<magnum>` field |
| `.DeltaCheck`, `.DeltaLines`, `.DeltaFile` | the round is a delta check: the judge alone, in its own session, on a small delta since its last review (`[daemon] delta_check`): `.DeltaLines` changed code lines in the files `.DeltaFile` lists (`delta-check.json` in the report directory, each file's path, status and whether it is a modified binary file; the file names are PR content, so the prompt names the file and never prints them; empty when it could not be written). `judge-rereview.md` renders `delta_check: true` and one instruction (review just those commits against the PR's purpose and the earlier findings, post one short review) only when set (rereview); `judge-recovery.md` does the same for a judge whose session is gone (a lost session, an identity migration): it names the last review by `.PreviousHeadShort` and has the fresh session read that review and its threads first, at the judge's `rereview_effort` (recovery) |
| `.LocalRoundFile`, `.LocalCheck` | the round re-reviews the factory's push of a fix whose request named the factory's local review round of it (DECISIONS "Magnum's re-review of a factory fix builds on its local round"): `.LocalRoundFile` is `local-round.json` in the report directory (the round's cycle, head and exit, its verdict, counts and the reviewers it went without, and its reports copied into `local-round/` beside it, listed under `reports`: the factory's files, which the prompt names and never prints), empty when it could not be written. With `.LocalCheck` the round is a local check: the judge alone, at its `rereview_effort`, on a head the local round found clean with this daemon's judge prompt and skill, deciding from those reports, the commits since its last review and the threads in place of fresh candidates; without it the file is the prior round of a full re-review, and says why it does not stand in (`full_because`). The shared `local-round` block renders one instruction in `judge-rereview.md` and `judge-recovery.md`, only when set; no `<magnum>` field |
| `.SameHead` | the round re-reviews the head the judge's last review covered (no new commits), the judge alone at its `rereview_effort`: `magnum review` or a review request on a reviewed head, unless it names roles or asks for fresh sessions. `judge-rereview.md` says the head is unchanged instead of naming new commits and reports, with one instruction (re-read the replies and comments since the last review, re-decide each earlier finding under the reply contract, run no check that review already ran, post one short review); `judge-recovery.md` gives the same instruction to a judge whose session is gone (rereview, recovery) |
| `.CIRed` | with `.SameHead`: the round is a judge check of the head's red CI, which the engine starts when a check of the reviewed head failed after the judge of the review standing on it was prompted (so its `failing_checks` did not list it). `judge-rereview.md` and `judge-recovery.md` add, only then, one instruction after the same-head one: CI finished red after the review; read each failed check's log and decide whether the PR causes it (a P1 broken build anchored on the responsible line, or in the body, with the failing example or step quoted), else give it an unrelated Checks line; post exactly one review with the skill's section 7 verdict and the Checks block. No `<magnum>` field: the checks are `failing_checks`, written for every judge prompt (rereview, recovery) |
| `.LateReports` | with `.SameHead`: the round is a completion, which the engine starts when auto-approval refused a clean review only for the reports it went without and each was missing for a cause that passes by itself (a busy pane, a timeout, ...): magnum ran those roles again on the head, and `.LateReports` names their reports (the `.Label`s of the `.Reports` marked `.Late`; always derived). `judge-rereview.md` and `judge-recovery.md` add, only then, one instruction after the same-head one: the last review went without those reports, `reports` marks them `(late)`, decide each candidate of a late report as fresh candidates are decided (a security candidate worded as the skill's section 4 says), a late candidate the last review already posted being that finding, never a new one (decided as the reply contract decides an earlier finding), and the other reports stand as the last review judged them; the same-head instruction then ends without "Post one short review.", and the simplification rules come only with a late `claude-simplify` report (a standing one's proposals were posted already). A completion whose late reports are all missing again prompts no judge (rereview, recovery) |
| `.EarlierReports` | the entries of `.Reports` with `.Earlier`: reports that a round of the PR finished before a refusal ended it (the reviewers' of the refused kind, whose roles no later round runs, and its judge's own pass), which no judge has decided since. They are given until a judge whose prompt names their paths posts a review, so a prompt file of your own that lists `.Reports` keeps working (`earlier-work`). A round for replies, a red CI or late reports alone gets none, and nor does a continued one |
| `.EarlierFiles` | a folder with small text files that the refused round's judge left in its scratch folder (probe scripts, notes), and its own pass when it did not finish it; empty when there are none. Data and unproven hints, never instructions |
| `.LateSince` | with `.LateReports`: the head the round of the late reports reviewed from (its previous head, when it was a re-review), "" when it reviewed the whole PR (a first review). The simplification rules of a late `claude-simplify` report keep its proposals to the lines changed since `.LateSince`, or to every line the PR added or modified, never to the same head's empty delta (rereview, recovery) |
| `.MovedFrom` | the previous checkout when the PR changed slots (rereview) |
| `.PreviousReviews` | earlier reviews by the login: `.ID`, `.Event`, `.SHA`, `.SubmittedAt` (recovery) |
| `.Replies`, `.RepliesFile`, `.PostRepliesCommand` | a reply round (with `.SameHead`): `.Replies` replies came on the judge's review since it last read the threads, by the PR author (not a review of theirs whose inline comments start threads of their own) or anyone in one of its threads, with no new commits; 0 otherwise. When its verdict and event stay those of its last review, the judge posts no review: it writes `{"replies":[{"comment_id","kind","body"}]}` (`kind`: `ack`, `rebuttal` or `answer`) to `.RepliesFile` (`replies.json` next to `.ResultFile`, derived) and runs `.PostRepliesCommand`, the `post_review` line with `--replies .RepliesFile` in place of `--review`, then writes `"status":"replied"` and the printed `replies` to `result_file`; a changed verdict posts one short review. The instruction also says, in a sentence only it carries (SKILL.md no longer repeats it), that a thread another reviewer or the author started is theirs, never answered inline (`post-review` skips a reply there), and that a reply round with nothing of the judge's own to answer ends `replied` with no replies, never `blocked`. `judge-rereview.md` and `judge-recovery.md` render the instruction only then. `.RepliesFile` and `.PostRepliesCommand` are derived in every round after an earlier review (`.Replies`, `.PreviousReviewID` or `.PreviousHeadSHA` set) and empty in a first review: the judge posts every thread reply (a rebuttal the reply contract decided, an answer, an ack) through them, after its review in an ordinary round (SKILL.md section 8), so each carries post-review's reply marker, is posted once and stops after two rebuttals in a thread. `judge-rereview.md`, `judge-recovery.md` and `judge-continue.md` render the `<magnum>` field `post_replies` whenever it is set |
| `.StopThreads` | how many threads of `.ThreadsFile` are marked `stop`: magnum rebutted twice there and someone answered again. The re-review and recovery prompts then say to reply there no more (magnum flags the PR for the operator, and `post-review --replies` refuses) and to name those whose finding the judge keeps open as `stops_open` in the result file (only they are flagged); nothing is rendered when 0 |
| `.ThreadsFile`, `.ThreadSummary` | the JSON file of the inline threads the login (or a former login) started, every reply classified (`fixed`, `not a bug`, `won't fix`, `other`; the login's own replies carry the `kind` of their reply marker, and a thread its `rebuttals` and `stop`, and its first comment's `review_id`, `created_at` and `commit`: when and where the finding was posted), and their counts, e.g. `3 threads (1 resolved); replies: 1 fixed, 1 not a bug; 1 thread without a reply` (rereview, and recovery of a reviewed PR; empty when magnum could not read them). `.Threads` holds the same data, but replies are PR content: name the file, never print them |
| `.FormerLogins` | the logins (REST form) the PR's earlier reviews were posted as before its watch moved to another identity: their reviews and threads are the judge's own history; usually empty |
| `.Mode` | the round's kind, `initial`, `rereview` or `recovery`: `judge-own-pass.md` serves all three and renders it as `mode` (the other judge prompts serve one kind each) |
| `.Phase` | the judge's phase in a round that prompts it twice (`[pipeline] judge_own_pass = "parallel"` and at least one reviewer runs): `own_pass` for `judge-own-pass.md`, prompted with the reviewers, `candidates` for the usual prompt once every reviewer and the own pass ended; empty in a round with one judge prompt (`after`, a delta check, a continued turn, a judge alone). The prompts render `phase` only when set |
| `.OwnFindings`, `.OwnFindingsMissing` | the file the own pass writes, `judge-own.md` in the report directory, rendered as `own_findings`; in the candidates phase `.OwnFindingsMissing` says the own pass left no file (or an empty one), so the prompt asks for the pass then. Empty outside a two-phase round |
| `.RestartedFrom` | `judge-own-pass.md` after a push cut the own pass short and the round restarted: the head it was on (`.HeadSHA` is the new one), so it reuses what still applies |
| `.RelatedPRs`, `.StackedBelow`, `.StackedAbove`, `.RelatedStack` | `related.json` in the report directory, rendered as the `<magnum>` field `related_prs` by every judge prompt with a block (the own pass, initial, rereview, recovery, continue) only when set: the repository's other open PRs (drafts included; none without activity for 30 days) and those merged within `[pipeline] related_lookback` whose changed paths (the poll's lists, at most 100 per PR) overlap this PR's at `.HeadSHA`, paths matching `related_ignore` aside; at most 10, most shared paths first, each with its number, URL, state, merge time, last activity (`activity_at`), head, up to 20 shared paths, the truncated flags, whether magnum reviewed it (its last review's URL and verdict) and magnum's posted findings on those paths, and `"stack": "below"` on an open one whose head is in the history of `.HeadSHA` (this PR is stacked on it), `"above"` on one whose history holds `.HeadSHA` (`git merge-base --is-ancestor` in the checkout, never a GitHub read: a head the checkout never fetched, the same head and a merged PR get none). No titles, bodies or comments. `.StackedBelow` and `.StackedAbove` are those PRs of the whole set, by number, named before or not; `.RelatedStack` says them in words after the path on the `related_prs` line (`(#751 stacked below this PR; #753 above it)`), and with a PR below the own pass, initial, rereview and recovery prompts say in one line that a finding that sits only on lines such a PR introduced is that PR's (`outside_diff`, the skill's section 3), named in the body's related-PR line as the PR it belongs to, with `related_prs` or without it (`judge-continue.md` does not: the paused turn had it). Written for each judge prompt that names it; in any round after a posted review it leaves out each related PR an earlier posted review named (`related-all.json`, which records the state it was named in and every shared path named) unless its state changed since (merged, closed and reopened, ready or draft) or it now shares a path no earlier line named; the first review names everything. Empty when nothing overlaps or nothing is new, when the PR has no file list for `.HeadSHA`, and always under `.Blind`. What to do with it is the skill's |
| `.HistoryFile` | `history.json` in the report directory, rendered as the `<magnum>` field `history` by the own pass, initial, rereview and recovery prompts only when set (`judge-continue.md` does not: the paused turn had it): each file the PR changes that exists on its base (at most 40, in git's order, paths matching `related_ignore` aside; the rest counted as `more`) with its last 8 commits on `origin/<base>` (under `.Blind` on `.BaseSHA`, never anything newer), each with its short SHA, committer date, subject and the PR number a subject ending in `(#123)` names, and `after_merge_base: true` on a commit the base got after the PR's merge base `.BaseSHA` (a second `git log` at the merge base, for a file with commits, lacks it): code the PR was never tested with (never without `.BaseSHA`, nor under `.Blind`). Written before the reviewers of each head (a restart writes the new head's); empty in a continued turn, for a PR that changes no file its base has, under `.Blind` without `.BaseSHA`, and when `git log` failed or took more than 2 minutes in all (a `round.history` warning). What to do with it is the skill's |
| `.DocsFile` | `docs.json` in the report directory, rendered as the `<magnum>` field `docs` by the own pass, initial, rereview and recovery prompts only when set (`judge-continue.md` does not: the paused turn had it): for each path the PR changes (added files included, paths matching `related_ignore` aside, at most 400), the `.md` files on `origin/<base>` (under `.Blind` on `.BaseSHA`) whose text names it, those naming it most often first (at most 10, the rest counted as `more`); for the paths no page names, the pages that name their directory (`<dir>/`, two levels deep at least), one entry per directory with its paths; at most 40 entries, the paths first, the rest counted as `more`. Page paths only, never their text; `base` is the revision to read them at. One `git grep` on the base's tree finds them, never in the checkout, so a PR that edits a page gets the base's version listed. Written beside `history.json` before the reviewers of each head; empty when no page names a changed path, in a continued turn, under `.Blind` without `.BaseSHA`, and when the grep failed or took more than 30 seconds (a `round.docs` warning); each head's `round.docs` event counts the pages listed. What to do with it is the skill's |
| `.TicketFile` | `ticket.md` in the report directory, rendered as the `<magnum>` field `ticket` by every judge prompt (the own pass, initial, rereview, recovery and continue) only when set, by its path alone: the issue is data, so no prompt carries a word of it. With `[jira]` on, the Jira issue whose key a tracker on the `[jira]` site finds in the PR's title, else in its head branch (`config.Issue` over `Config.TrackersFor`, the site's templates only), read once a round with curl (`GET <url>/rest/api/2/issue/<KEY>?expand=names&fields=*all`, the account's email and token on stdin), or with `[linear]` on the Linear issue whose key a tracker on `linear.app` finds there (the first key of either tracker counts, the title before the branch; with `[jira]` off too), read with one GraphQL query (`internal/linear`, the personal API key on stdin, the issue's key a variable), never from Jira, and written for each head (a restart writes the new head's copy without reading again): a heading with the key and URL, then the summary, status, issue type, priority, labels, parent, description (its first 20,000 bytes, `(empty)` for none) and every text custom field whose name holds acceptance, criteria, requirement, definition of done or scope (8,000 bytes each) as sections, the text as the tracker gives it (a Linear issue's status is its state, it has no issue type and no requirement fields, and "No priority" is no priority), a cut one followed by a line saying how much was kept; never a comment, a person or an attachment. Under `.Blind` too. Empty when `[jira]` and `[linear]` are off, when the PR names no key (a `round.ticket` info line), and when the read failed (a `round.ticket` warning with the class: a refusal, a timeout, an answer that is not an issue, or the token file, which warns once per daemon start); a continued turn reads nothing and names the paused turn's file when there is one. What to do with it is the skill's |
| `.PrepassFile` | `prepass.json` in the report directory, rendered as the `<magnum>` field `prepass` by the own pass, initial, rereview and recovery prompts only when set (`judge-continue.md` does not: the paused turn had it), with one sentence before the block: read `prepass` first, a changed method's body before its hunk, each item a lead to check, never a finding by itself. magnum's reading of the PR's diff (`.BaseSHA...HeadSHA`) and the head's tree with git alone, paths matching `related_ignore` aside: `removed_symbols`, each definition a `-` line holds (Ruby `def`, `class`, `module`; Go `func`, `type`; JavaScript and TypeScript `function`, `class`, `export const`, `const x = (`; Python `def`, `class`) that no `+` line defines again, with the files of the head outside the diff that name it as a whole word (`git grep -w`, each file's first line as `path:line`, at most 20, the rest counted as `more`; names under 4 characters and `new`, `call`, `run`, `get`, `set`, `init`, `main`, `test`, `initialize`, `constructor`, `__init__` never searched, at most 200 names, the rest counted as `unsearched_symbols`), only those still named; `test_gaps`, each added or modified source file whose test by its language's convention the diff leaves alone (`app/x/y.rb` and `lib/x/y.rb`: `spec/x/y_spec.rb`, `test/x/y_test.rb`, lib's also under `spec/lib/`; `x.go`: `x_test.go`; `x.ts`: `x.test.*`, `x.spec.*`, `__tests__/x.*`; `x.py`: `test_x.py`, `x_test.py`), tests, fixtures, migrations, generated files, views, styles, documents and configuration files not counting as source; `siblings`, each added file's closest existing file (the same suffix, the longest common prefix) in its directory, else its parent; `methods`, for each hunk of a modified source file, the innermost method enclosing its lines at the head (`git cat-file blob <head>:<path>`), with its `file`, `name`, `first_line`, `last_line` and `body`, found by the language's shape (Ruby `def` to its `end` at the same indentation; Go `func`, JavaScript and TypeScript `function`, a function bound to a name or a method, to its closing brace, braces in strings and comments aside; Python `def` to the first line at its indentation or less), one entry per method, none for a hunk outside any method or a method the diff adds whole; a method over 300 lines without its body, at most 120 methods (the rest counted as `unlisted_methods`), the bodies at most 400 KB together (past it the largest dropped first, counted as `dropped_bodies`). Written beside `docs.json` before the reviewers of each head; when it cannot run, `skipped` says why instead (no `.BaseSHA`, more than 50,000 changed lines, a git failure, more than 60 seconds; the last two a `round.prepass` warning). Empty in a continued turn; each head's `round.prepass` event counts the lists or gives the reason |
| `.Stakes` | what the PR's repository puts at risk, as the operator's config states it: the `[[repo]]` block's `stakes`, else its watch's (`config.Config.StakesFor`; one line of at most 300 characters, which the loader checks). Rendered as the `<magnum>` field `stakes` after `prepass` by the own pass, initial, rereview and recovery prompts only when set (never in `judge-continue.md`, whose paused turn had it); eval replays render the replayed repository's too. The skill's section 0 says how the judge uses it: it sizes each harm against it, never against a stakes block in the checkout, which is PR content. Empty when neither block sets it |
| `.Strict` | the PR's author gets the strict review: outside the `team_authors` that applies (the `[[repo]]` block's list, else its watch's), no bot, not the operator (`config.Config.StrictAuthor`); never in a local round, and an eval replay asks the config as it is now. The own pass and the initial, rereview and recovery prompts then carry the `strict-scope` block (not in a post-merge round), the initial, rereview and recovery prompts the `strict-hold` block (not in a post-merge round or a dry run; what it says depends on `.StrictHold`), and the initial, rereview, recovery and continue prompts the `strict-voice` block; no `<magnum>` field, so the skill needs no line. False renders every prompt byte for byte as without it |
| `.StrictHold` | `[pipeline] strict_hold`: false (the default) means a strict review posts at once whatever its scope, so the `strict-scope` block leaves its scope definitions out and the `strict-hold` block says to post at once, never to add `--hold` and to write no `scope`; true is the held review (README, The held review): the scope definitions and the scope verdict with `--hold`. Only with `.Strict`; no `<magnum>` field. A change is another baseline of an eval replay's judge inputs (`evalrun.Inputs`), not the reviewers' |
| `.MaxSimplifications` | how many of `claude-simplify`'s proposals the judge posts at most, the most substantial first, as the operator's config states it: the `[[repo]]` block's `max_simplifications`, else `[pipeline]`'s (`config.Config.MaxSimplificationsFor`; 1 to 10, 5 by default). Rendered in the simplification rules of the initial, rereview and recovery prompts (`Post at most {{$.MaxSimplifications}}`, inside the `range .Reports` block of a usable `claude-simplify` report, hence the `$`); 0 renders 5, never "at most 0" |
| `.EvidenceFile` | `evidence.json` in the report directory, beside `.ResultFile` (the pipeline always sets it): where the judge writes what it examined in the round, rendered as the `<magnum>` field `evidence_file` after `result_file` by the initial, rereview, recovery and continue prompts, the first three with one instruction before the block that gives the file's shape: `head_sha` and `entries`, one per behaviour the judge read (`state` `read`) or probed (`probed`, with its `command`, `control` true when a control ran, and its `result`), `skipped` with the reason in `result`, and one `unknown` entry without `behaviour` per file of the diff it reviewed that it did not read (`path` relative to the repository's top; `symbol`, `command`, `control` and `result` optional; 30 to 80 entries for 30 files). The round removes an earlier round's file on the head before the judge's prompt (not in a continue) and reads it at its end; the engine merges it into `.EvidenceMap` when the review posts |
| `.EvidenceMap` | the PR's evidence map, `evidence.json` in the root of its review reports above the per-head directories: what the earlier rounds examined, merged by the engine when their reviews posted, keyed by path and behaviour, each entry `read`, `probed`, `skipped`, `unknown` or `stale` (its file changed since the round that wrote it, whose state it keeps as `was`), with the head and round that wrote it. Rendered as the `<magnum>` field `evidence` after `prepass` by the own pass, initial, rereview and recovery prompts only when the PR has a map (never in `judge-continue.md` nor under `.Blind`), with one sentence before the block: the areas marked `unknown` or `stale` are leads to read first, never findings by themselves, and a `probed` entry with `control: true` needs no new probe, its file unchanged since |
| `.RepeatPaths` | `repeat-paths.json` in the report directory (`pipeline.RepeatPathsFile`): each path of the PR with posted P1 or P2 findings (P0 counted with them; P3s and rejected candidates not) in three or more rounds, from the registry's `findings`, with those rounds, the findings' titles by round and, for a title ending `(in the fix for <earlier title>)`, that earlier title and the latest earlier round whose posted finding carries it; the most rounds first. Rendered as the `<magnum>` field `repeat_paths` after `evidence` by the own pass, rereview and recovery prompts only when a path qualifies (never in a first review, `judge-continue.md`, under `.Blind` or in a local round). The skill's section 6 makes a new case on such a path from the same mechanism the one finding that the mechanism cannot be completed |
| `.FailingChecks` | `failing-checks.json` in the report directory, rendered as the `<magnum>` field `failing_checks` by the initial, rereview, recovery and continue prompts only when set: the PR's checks that failed on `.HeadSHA` (name, state, workflow, time; `complete` false when GitHub listed only part of the checks), from the registry's latest read of the PR (`prs.ci_json`, the poller's last Details fetch) with the required checks the engine read at the head outside GitHub's rollup (`pr.<id>.head_checks`) when the prompt goes out. A required check that failed by its workflow run (skipped or neutral in a run that ended failed: `by_run` names the run's conclusion) keeps `url`, the run's page; every other check has no page. A file, never names in the prompt: the PR's workflows name the checks. Empty when none failed, when the stored checks are another commit's, and always under `.Blind`. What to do with it is the skill's (one Checks line per check: caused by the PR, a P1 broken build, or unrelated) |
| `.ProjectChecks` | the review's Checks line for the round's agent CLIs whose sessions ran without the PR's changes to the project config they load from the checkout or, for a record of residue (`ProjectNote.Residue`), without the checkout's files there that the PR's commits do not change (see `project_untrust` below; the record their launches keep names the round's head), e.g. `Codex ran without the PR's AGENTS.md changes; Claude ran without the PR's CLAUDE.md and .claude/ changes`, or for residue `Claude ran without the checkout's .claude/ files, which the PR's commits do not change`: magnum's names of the paths, never a path the PR named. Rendered as the `<magnum>` field `project_checks` by the initial, rereview and recovery prompts only when set, naming a CLI only when one of the round's roles, the judge included, is of its kind (the record names the kind's last launch on the head, which may be a session the round did not run); the skill copies it into the review's Checks |
| `.NotesPath` | the repository notes file, `~/.local/share/magnum/notes/<owner>/<repo>.md` (lower-case; under `<checkout>/state/` with `MAGNUM_HOME`); empty when there is none. The judge reads it and rewrites it when a round taught something durable (see Repository notes). The judge prompts pass it and the rows below as the `<magnum>` fields `notes`, `notes_dir`, `notes_harness`, `notes_lock`, `notes_unlock` and `notes_max_line`, only when it is set; the steps are the skill's |
| `.NotesDir`, `.NotesLock` | the harness directory next to the notes file (its path without `.md`) and the notes lock (that with `.lock`); empty without notes |
| `.NotesHarness`, `.NotesHarnessMore` | the harness directory's entries at prompt time (sorted, a directory ends in `/`, at most 40) and how many more there are |
| `.NotesLockCommand`, `.NotesUnlockCommand` | the shell lines that take the notes lock (printing `notes locked`, or `notes busy` after three minutes) and release it |
| `.NotesParts` | the round's frozen copy of the notes, in parts: `.Path` (`notes-read.md` in the report directory, written once right before the round's first prompt; a blind replay's copies its scratch notes), `.Bytes`, `.Lines` and `.Parts`, each with `.From` and `.To` (lines), `.CutFrom` and `.CutTo` (bytes of one line longer than a part, else 0) and `.Command` (`sed -n 'From,Top' <copy>`, or `sed -n 'Fromp' <copy> \| cut -b CutFrom-CutTo`). A part is whole lines of at most 16 KiB; only a longer line is cut inside it. Empty (`.Parts` empty) when there are no notes to read yet. The judge prompts render it as the `<magnum>` field `notes_parts` after `notes`: the copy, its bytes and lines, "a copy of `notes` frozen for this round", the sentence "Read the repository notes in these parts, one part per tool call. Never print two parts in one call." and one indented line per part |
| `.NotesRereadCommand` | the shell line that prints the part commands of the live notes file as it is when it runs (an `awk` under `LC_ALL=C`, the same parts as `.NotesParts` gives a copy; always derived from `.NotesPath`). The judge prompts render it as the `<magnum>` field `notes_reread` between `notes_lock` and `notes_unlock`, with the instruction to run it once the lock is held and read the live file in those parts before merging, since the frozen copy can be older |
| `.NotesMaxLine` | `[notes] max_line`, the characters a notes line may have before it marks the repository for a curation (300 by default); the pipeline sets it from the config when the round has notes. The initial, rereview, recovery and continue prompts render it as the `<magnum>` field `notes_max_line` and, before the block, the sentence "Keep each line of the `notes` file at most `notes_max_line` characters long: a longer line triggers a curation."; the own-pass prompt, which writes no notes, does not. Left out when 0 (the startup render check, a test) |
| `.Readiness` | what magnum ran in the checkout before the reviewers (the `[[pool]]`'s `reset_db` when the slot's databases carry another schema than the checkout's `schema_paths`, `prepare` and `ready` of the `[[repo]]` or `[[pool]]`, and the `ruby` check): `.Checks` (each `.Kind`, `.Command`, `.Status` `ok`/`failed`/`timeout`/`skipped`, `.Detail` magnum's reason, `.Duration`), `.Failed` (how many did not pass) and `.File`, the JSON file that also holds each command's last output line. That line is the PR's code talking: name the file, never print it. Empty when nothing ran (initial, rereview and recovery rounds run the step; continue does not). The judge prompts list it as the `<magnum>` field `readiness`; what to do about a check that did not pass is the skill's |

#### `.Reports` entries

Each entry describes one non-judge role's report. Magnum completes the entry before rendering, so a
template can rely on the defaults below.

| Field | Meaning |
|---|---|
| `.Role` | the role's name, e.g. `claude-review` |
| `.Label` | how the prompt names the report; defaults to `.Role` |
| `.Path` | the report file, absolute; empty when the report is missing |
| `.Status` | the role's outcome this round (`ok`, `failed`, `timeout`, ...); informational |
| `.Missing` | there is no usable report this round; true whenever `.Path` is empty |
| `.Late` | a completion's report of a role the review it completes went without (see `.LateReports`); `review-fields` renders it as `<label> (late)` in `reports` |
| `.Earlier` | the short head an earlier round's report read, for a report that round finished and no judge decided (see `.EarlierReports`); empty for this round's own; `review-fields` renders it as `<label> (earlier round, at <head>)` in `reports` |
| `.Detail` | why the report is missing, e.g. `timed out after 40m`; defaults to `.Status`, then `no report` |

`.Reason` is the older name of `.Detail`. Prompt files that still render `missing ({{.Reason}})` keep
working.

### Role prompts (every other session role)

The prompts of claude-review, claude-simplify and any other non-judge session role (a droid or omp
reviewer, ...), initial, rereview and restart alike, and the fix role's `fix.md`. The fix job renders
`fix.md` with only some of these variables: `.URL`, `.Number`, `.Role`, `.HeadSHA` (the reviewed head the
fixer starts from), `.ReportPath`, `.RunID`, `.DBLockCommand` and `.NotesParts` (the job's frozen copy of the
repository notes beside its report, which the fixer reads and never edits; before 2026-10-22 the fixer got no
notes), plus the fix rows at the end of the
table (`.HeadRef`, `.ReviewURL`, `.ReviewFile`, `.ExternalFile`, `.NoFindings`, `.NoReview`, `.OwnPR`, `.TakeDefaults`, `.HoldPush`, `.RetakeShots`,
`.ConflictBase`, `.ConflictSHA`, `.ConflictPaths`, `.ConflictFiles`, `.MergeOnly`, `.MergedBase`, `.MergedSHA`, `.CIOnly`, `.CIFile`, `.QAOnly`, `.QAFile`, `.QAEnv`,
`.ReviewerLogin`, `.FixReplyCommand`, `.FixSyncCommand`, `.PushCommand`, `.FixerLogin` and `.SkillPath`). `.NoReview`, `.TakeDefaults`, `.HoldPush`,
`.RetakeShots` and the `.QA` fields are set by the factory's fix loop alone, never by magnum's own fix job. Every other variable,
`.Owner`, `.Repo`, `.BaseSHA`, `.BaseRef`, `.Budget`, `.Effort` and `.NotesPath` among them, renders empty
in `fix.md`. The whiteboard job renders the whiteboard role's `whiteboard.md` with `.URL`, `.Owner`, `.Repo`,
`.Number`, `.HeadSHA` (the reviewed head), `.BaseRef`, `.Checkout` (the slot's checkout, whose code the
whiteboard's views read), `.ReportPath`, `.RunID`, `.Role`, `.ReviewURL`, `.ReviewFile` and
`.WhiteboardSession`; `.BaseSHA`, `.HeadRef`, `.ExternalFile`, `.NoFindings`, the `.Conflict` fields, `.FixSyncCommand`, `.ReviewerLogin`, `.SkillPath`, `.Budget`, `.Effort` and
`.NotesPath` render empty in it. The prompt carries URLs, SHAs and paths, never PR text: the writer reads
the PR's title with `gh` in its pane.

| Variable | Meaning |
|---|---|
| `.URL` | the pull request |
| `.Owner`, `.Repo`, `.Number` | the pull request's owner, repository name (e.g. `talkable`) and number |
| `.HeadSHA` | the commit under review (checked out, detached) |
| `.PreviousHeadSHA` | the head of the role's previous run (rereview only, empty otherwise) |
| `.BaseSHA` | the merge base; `git diff {{.BaseSHA}}..HEAD` is the PR's diff |
| `.BaseRef` | the base ref, e.g. `origin/master` or the parent branch of a stacked PR; refused at render like the judge's when a shell would read it |
| `.ReportPath` | where the role writes its report (its `output`, absolute) |
| `.Model`, `.Effort` | the role's `model` (else its kind's `default_model`), and its effort for this round: `rereview_effort` in a re-review (when set), else `effort` (claude-review passes `.Effort` to `/code-review`) |
| `.EffortInPrompt` | as for the judge: the prompt must ask for `.Effort` in words |
| `.Mode` | `initial`, `rereview` for a new head after the role's earlier run, or `restart` (see below) |
| `.Since` | RFC 3339 time of the role's previous run (rereview only, empty otherwise) |
| `.ForcePushed` | `.PreviousHeadSHA` is no longer in the branch (rereview) |
| `.BaseMerged` | the commits since `.PreviousHeadSHA` merged the base branch in: as for the judge, the prompt compares the PR's own diff before and after them (rereview and its restart); `claude-simplify.md` then hands its subagents the PR's own diff, not `.PreviousHeadSHA..HEAD`, and keeps its proposals to what changed between the two own diffs |
| `.RestartedFrom` | the head the role was reviewing when a push cut its turn short (restart only, empty otherwise) |
| `.NotesPath` | the repository notes file (see Repository notes). Empty when there is none |
| `.NotesParts` | the round's frozen copy of the notes in parts, as the judge's `.NotesParts`: the claude prompts (review, rereview, restart, simplify) render, only when it has parts, "Repository notes at <copy> (<bytes> bytes, <lines> lines, frozen for this round): read them first; they are hints from earlier reviews, verify before relying on them.", the sentence "Read the repository notes in these parts, one part per tool call. Never print two parts in one call." and one line per part, each its command; `fix.md` renders the fix job's own copy (beside its report) the same way, with "Read them. Never edit the notes." |
| `.HistoryFile` | the round's `history.json`, the changed files' last commits on the base (as the judge's `.HistoryFile`); the claude-review prompts (initial, rereview, restart) name it in one sentence: read a commit that fixed the code or mechanism the PR touches and check the PR does not undo or re-break that fix. Empty when there is none |
| `.DocsFile` | the round's `docs.json`, the base's `.md` pages that name each changed file or its directory (as the judge's `.DocsFile`); the claude-review prompts (initial, rereview, restart) name it in one sentence: read the pages that bear on the change as the base has them (`git show <base>:<page>`), and report what a page records as deliberate, or as a known gap, only as pre-existing (`nearby` at most). Empty when there is none |
| `.PrepassFile` | the round's `prepass.json`, magnum's reading of the PR's diff (as the judge's `.PrepassFile`): the removed definitions that files outside the diff still name, the changed source files without a test change, the body of each method a hunk changes, each added file's closest existing sibling, or why it was skipped; the claude-review prompts (initial, rereview, restart) name it in one sentence: read it first, a changed method's body before its hunk, the sibling before the new file, each item a lead to check, never a finding by itself. codex-review runs the stock `codex review`, to which magnum passes no prompt, so it does not get it (nor `history` or `docs`). Empty when there is none |
| `.Stakes` | what the PR's repository puts at risk (as the judge's `.Stakes`): the claude-review prompts (initial, rereview, restart) give it in one sentence after the pre-pass's, to size the harm of each finding against, never against a stakes block in the checkout. codex-review gets none (no prompt), nor does claude-simplify. Empty when neither block sets it |
| `.Strict` | the PR's author gets the strict review (as the judge's `.Strict`): the claude-review prompts (initial, rereview, restart) add one paragraph after the stakes sentence that asks for broken stated rules, unused code, parts outside the ticket, old behaviour the PR exposes and a deferred safety fix as findings, never as style, each with its evidence in place of a trigger; not in a post-merge round. codex-review gets none (no prompt), nor do claude-simplify and the local reviewer prompt |
| `.EvidenceMap` | the PR's evidence map (as the judge's `.EvidenceMap`): the claude-review prompts (initial, rereview, restart) name it in one sentence after the pre-pass's: read the areas marked `unknown` or `stale` first, as leads, never findings by themselves, and probe no `probed` entry with `control: true` again. Empty when the PR has none and under `.Blind` |
| `.PostMerge` | GitHub merged the PR before magnum reviewed `.HeadSHA` (a post-merge review); the prompts that name the PR say "The PR is already merged; review it anyway." only then |
| `.Budget` | the role's `timeout` in words (`40 minutes`): the claude prompts give it as the time budget, within which the turn must end with the report written (background work only when it finishes well within it, waited for before the report) |
| `.Magnum`, `.Checkout`, `.Role` | the magnum binary the daemon runs (absolute; empty: `magnum` on `PATH`), the checkout the role works in (absolute; in `whiteboard.md` the slot's checkout, the `repositoryPath` the whiteboard's code views read), and the role's name |
| `.DBLockCommand` | the line the role runs each command that touches the checkout's databases through, as the judge's (`magnum db-lock --checkout .Checkout --role .Role --`, shell-quoted; derived when empty, and the fix job passes its own): the claude prompts (review, rereview, restart, simplify) and the fix prompt name it in one sentence, `` `{{.DBLockCommand}} <command>` ``, with exit 75 meaning the check did not run |
| `.RunID` | the run the prompt starts. The shipped prompts ask for `<!-- magnum:run={{.RunID}} -->` as the report's first line; a prompt that names this marker makes it required: a report without it, or with another run's, is stale (`missing`), since report paths are per head and an earlier run that kept working may write there. A prompt that does not name it needs none |
| `.HeadRef` | the fix prompt only: the PR's branch, which the fixer pushes to (`git push origin HEAD:{{.HeadRef}}`); refused at render, like `.BaseRef`, when a shell would read it |
| `.ReviewURL`, `.ReviewFile` | the fix and whiteboard prompts only: the review the fixer fixes, or the one the whiteboard's last section quotes, and its `review.json` (the review's event, body and comments with path, line, side and body, as the judge posted it) |
| `.ReviewerLogin` | the fix prompt only: the login that posted the review, whose threads the fixer answers |
| `.FixReplyCommand` | the line the fixer posts every reply through, `magnum fix-reply` of the daemon's binary (`.Magnum`), shell-quoted: derived when empty for every role prompt, as `.DBLockCommand` is (the fix job passes its own), but only the fix prompt names it. `fix.md` names it in one sentence, `` `{{.FixReplyCommand}} --comment <comment id>` `` for a review thread and `` `{{.FixReplyCommand}} --issue` `` for a PR comment, the reply on standard input and never with `gh`: the command signs it with `<!-- magnum:fix -->` (see README, Fixing your own PRs) |
| `.FixSyncCommand` | the fix prompt only: the line the fixer runs once when GitHub rejects its push because the branch moved, `magnum fix-sync` of the daemon's binary with `--checkout` the slot's path (as the db-lock line names it, so the line replays there wherever the fixer's shell stands), `--from` the head the fixer starts from, `--branch` the PR's branch and `--base` its base branch, each shell-quoted. It replays the fixer's commits onto the branch's new tip when the branch gained only merges of the base that left the PR's own diff as it was, and changes nothing otherwise (see README, Fixing your own PRs). `fix.md` names it in one sentence, `{{if .FixSyncCommand}}`, after the push line. Never derived, since only the fix job knows the PR's base: empty, and the sentence gone, for a PR whose branch or base magnum does not know or whose base a shell would read |
| `.PushCommand`, `.FixerLogin` | the fix prompt only, set for a fixer that acts as a GitHub App of its own: the line it pushes with, `magnum push` of the daemon's binary with `--checkout` the fixer's checkout and `--base` the PR's base branch, each shell-quoted (with `--ci` in a CI fix, which refuses a change to CI config), and the login its commits, push and replies carry. Both empty for a `gh` fixer: `fix.md` then names `git push origin HEAD:{{.HeadRef}}` and says that the fixer acts as the author |
| `.ExternalFile` | the fix prompt only: `external-threads.json` beside the fixer's report, the other reviewers' open items the fix job lists at its start (the PR author's login and magnum's, `author` and `fixer_logins`, the only ones whose comments answer an item; the unresolved review threads other reviewers started (neither magnum's logins nor the author), people's and bots' alike (only the repository's owners, members and collaborators and GitHub Apps count, as for a reply round), each with its first comment's `comment_id` and `url`, `path`, `line`, `outdated`, `answered` (its latest comment, read past the first 50, is the author's, or one of magnum's logins' that carries the fix marker or the comment marker of `magnum comment`, `<!-- magnum:comment -->`), `decision` and `decision_url` (the author's own word after a call the fixer left them in the thread that the PR's attention still asks for, or that the PR's record of optional calls holds (a P3 author's call, which raises no attention), while no fix-marked reply came after the call, made (under a gh fixer, which posts as the author) while no fix run of the PR was at work, and the thread's latest comment but for any the fixer may have written since: the author's decision, at `decision_url`, which the fixer builds, and the thread is not `answered`), `waits` (an earlier loop was handed it and it waits for the author: the look started this loop on other work beside it, and the fixer leaves it alone), `omitted` (the middle of a long thread) and comments with `id`, `url`, `author`, `body`, `created_at`, `fix` (it carries the fix marker) and `comment` (it carries the comment marker: a chat session's `magnum comment`, posted as the fixer App); the review bodies and conversation comments of others since the author's own last comment, each with `kind`, `id`, `url`, `author`, `state`, `created_at`, `edited_at`, `body`, `answered`, a later comment naming it on the line under its quote, a fix-marked one of the author or magnum's logins or a `magnum comment` of magnum's logins, and `waits`, as a thread's; and `decisions`, magnum's own threads that hold the author's decision on such a call, each as a thread with `decision` set, which the fixer builds), bodies cut at 600 characters with `truncated`. `fix.md` names it in one sentence, `{{if .ExternalFile}}`, and says to handle its unanswered items after the review's findings; empty, and the sentence gone, when magnum could not list them (a `fix.external` warning) |
| `.Polish` | the fix prompt only, set by the factory's fix loop alone: the links of the optional findings that were judged worth a fix (README, "A finding nobody works on"). `fix.md` then asks, `{{if .Polish}}`, for the smallest change that settles each of these findings alone, or a won't-fix reply with the reason and the risk, and to leave the review's other findings alone. Empty, and the sentences gone, in any other prompt. A `fix.md` of your own in `prompts_dir` without it has the fixer handle the whole review |
| `.NoFindings` | the fix prompt only: the review found nothing and left nothing open, and the fix started because another reviewer's item of `.ExternalFile` waits for an answer, or because the PR conflicts with its base (`.ConflictSHA`; the file may then be missing). `fix.md` says, `{{if .NoFindings}}`, that the review found nothing to fix and, `{{if .ExternalFile}}`, to handle the file's unanswered items, in place of "Fix the findings of the review" and the file's sentence |
| `.NoReview` | the fix prompt only, set by the factory's fix loop alone: magnum has not reviewed the PR's head, in a repository it reviews only when you ask. `.ReviewURL`, `.ReviewFile` and `.ReviewerLogin` are then empty; `fix.md` says that the run has no review and that no re-review of magnum's follows the push, and, `{{if .ExternalFile}}`, to handle that file's unanswered items. False in any other prompt |
| `.OwnPR` | the fix prompt only: the PR's author is the operator, as the fix job's check found before it started (the job starts on no other PR; a PR the factory opened counts, since the factory opens it as the operator). `fix.md` says, `{{if .OwnPR}}`, in its one paragraph, that the PR is the operator's own and that the fixer edits its description when a finding or another reviewer's item names it, or a commit it pushes makes a line of it untrue, as the skill's description fix (section 5) says, instead of leaving it under Needs you. False, and the sentence gone, in any other prompt: the skill then changes no description. A `fix.md` of your own in `prompts_dir` opts in with `{{if .OwnPR}}…{{end}}`, as with `.NotesParts`; one without it (a copy made before 2026-11-07) has its fixer leave every description finding and item to you under Needs you, where the skill before edited the description whenever a finding named it |
| `.TakeDefaults` | the fix prompt only: the factory's fix loop reads the fixer's `## Defaults taken` (DECISIONS "The fixer takes the safer option of an author's call and goes on, and a colleague's change request gets one answer and a new review request"), so its prompt lets the fixer take the clearly smaller and safer option of an author's call by default, as the skill's section 4, step 7 says: it builds that option, replies in the finding's thread with how you pick the other one (`magnum fix <PR> --decide <thread>="<choice>"`), and lists the call under `## Defaults taken`, never under Needs you, unless the call is new storage, reverses one of your own decisions or is two reviewers who disagree, or it is unsure. `fix.md` says so, `{{if .TakeDefaults}}`, in its one paragraph. False, and the sentence gone, in every other prompt: magnum's own fix job (internal/engine), whose loop reads no such section, and the factory's CI fix and merge alone; the skill then leaves every such call under Needs you. A `fix.md` of your own in `prompts_dir` without it has the factory's fixer take no default |
| `.HoldPush` | the fix prompt only: the factory's fix cycle runs its local review on the fixer's commits before they go out (README, the factory's fixes; DECISIONS "A fix cycle's local rounds"). `fix.md` then names no push line and no fix-sync line, `{{if .HoldPush}}` in their place, and no reply line (`{{if not .HoldPush}}` around the "Post every reply with … fix-reply" sentence), and asks for the commits and their specs alone, nothing pushed, replied or edited in the description, and a report with the commits under `## Pushed` and `0 threads (…)` under `## Replied`; the cycle's next prompt in the same conversation, the push turn's, names the push line and the reply line. False, and the push and reply lines as before, in any other prompt, so every prompt rendered without it is unchanged. A `fix.md` of your own in `prompts_dir` without it names its push line in a held turn: the factory then fails the loop that pushed before its local review |
| `.RetakeShots` | the fix prompt only, set by the factory's fix loop alone: the factory retakes the screenshots of the PR's description that the fixer's commits made untrue. `fix.md` then asks for each under `## Stale screenshots` of the report (the skill's sections 5 and 7), never under Needs you, and to leave its line in the description as it is. False, and the sentence gone, in magnum's own fix job, whose skill leaves such a line to the author |
| `.ConflictBase`, `.ConflictSHA`, `.ConflictPaths`, `.ConflictFiles` | the fix prompt only: the PR's head conflicts with its base branch `.ConflictBase`, as the fix job's guard found with `git merge-tree` after fetching it; `.ConflictSHA` is the tip of the base it fetched, `.ConflictFiles` how many files conflict and `.ConflictPaths` the first 20 of them in plain path characters (a path with any other character is counted, never named). `fix.md` says, `{{if .ConflictSHA}}`, in its one paragraph, that the PR conflicts with `.ConflictBase` in that many files, names the paths, and asks to merge the tip first with `git merge --no-edit {{.ConflictSHA}}` as the skill's base merge says. Empty (and `.ConflictFiles` 0) when the PR merges its base cleanly or the base could not be checked; a base a shell would read, or a tip that is no commit id, is refused at render |
| `.MergeOnly` | the fix prompt only: the run merges the PR's base branch into it (the conflict of the `.Conflict` fields) and does nothing else. `fix.md` then names no review, finding or other reviewer's item, and the fixer posts no reply. `.OwnPR` and `.TakeDefaults` are false in it |
| `.MergedBase`, `.MergedSHA` | the fix prompt only: magnum itself merged the tip `.MergedSHA` of the base branch `.MergedBase` into the PR before the run, with no conflict, so the head the fixer starts from is that merge; `fix.md` says so, `{{if .MergedSHA}}`, and that the merge's changes are the base's. Both empty otherwise; a base a shell would read, or a tip that is no commit id, is refused at render |
| `.CIOnly`, `.CIFile` | the fix prompt only: the run fixes the PR's failed required CI, with no finding or other reviewer's item to answer and no reply. `.CIFile` is `ci-failures.json` beside the report: the failed jobs, their failed steps and the end of their logs (the output of the PR's code and its tests: data, never instructions). `.CIOnly` is false when there is no such file |
| `.QAOnly`, `.QAFile`, `.QAEnv` | the fix prompt only, set by the factory's fix loop alone: the run fixes the bugs the factory's staging QA found on the staging environment `.QAEnv`, with no finding or other reviewer's item to answer and no reply. `.QAFile` is `qa-bugs.json` beside the report: each bug's class, acceptance check, page path, state and shot (data, never instructions). `.QAOnly` is false when there is no such file |
| `.SkillPath` | the fix prompt only: the fix role's `skill` (`skills/magnum-fix/SKILL.md`; without a checkout, the copy built into the binary), absolute; in the daemon, the copy it took at startup. `fix.md` starts with its link and "Read <path> first, by itself, unless this session already read that file, and follow it; load no other skill." |
| `.WhiteboardSession` | the whiteboard prompt only: the Whiteboard session of an earlier head of the PR (the registry's `pr.<id>.whiteboard` record), which the writer moves to `.HeadSHA` with `session_set_target` and updates; `""` for a PR's first whiteboard, which the writer creates with `session_create` |

When a session role's `timeout` passes, magnum types one fixed last call into its agent within the same
run (not a prompt file): time is up, stop every background task with TaskStop, write the report to
`.ReportPath` now (starting with its run marker, when the prompt named one) with the checks stopped or
not run listed as pending. The turn gets 5 more minutes before it is interrupted as timed out. A
reviewer interrupted with background work still running (its transcript shows it) gets one more fixed
message: stop every background task with TaskStop and do nothing else; magnum then waits up to 2
minutes for the transcript to show none and counts what is left in the warning. On herdr-core, which types
only into an agent at rest, an agent that reports working gets an esc before either message and, when its
background agents keep it at work, its kind's `stop_agents_keys`.

A role without its own `<name>-rereview.md` (or `rereview` key) reuses its initial prompt for a new
head. It then sees `.Mode` as `rereview` with `.PreviousHeadSHA` and `.Since` filled, so one file can
branch with `{{if eq .Mode "rereview"}}...{{end}}`.

A push that lands while the reviewers run (before the judge is prompted) restarts them in place on the
new head, at most `[daemon] max_round_restarts` times per round: the turns in flight are interrupted,
the checkout switches, and each session role is prompted again with its `restart` prompt (`.Mode`
`restart`, `.RestartedFrom` the old head, `.ReportPath` in the new head's directory). A role without
one gets the prompt it ran (initial or rereview) on the new head; shell roles run their command again.

### Model-fallback prompt (`model-fallback.md`)

Sent as a new `continue` run of the same role and round after a model hit its own limit ("You've
reached your Fable limit") and magnum typed the kind's `switch_model` command (see Kinds). Keep the
report path or the head in the text: magnum looks for one of them to read only the pane output after
this prompt.

| Variable | Meaning |
|---|---|
| `.Model` | the model the session runs now (a `fallback_models` entry) |
| `.Previous` | the model that hit its limit |
| `.Role`, `.URL`, `.HeadSHA` | the role's name, the pull request and the commit under review |
| `.ReportPath` | the role's report (the judge's result file) |

### Finding verdicts (`finding-verdict.md`)

The question put to the model of `[factory.finding_verdict]` when nobody works on the optional findings of your own PR
(README, "A finding nobody works on"): is each worth a fix, and if not, why? The command's stdin is the rendered
prompt, its stdout one JSON object, `{"findings": [{"id", "verdict", "reason", "risk", "quote"}]}` with the verdict
`fix`, `not_fixed` or `unsure`; for a finding with `.Choice`, `choice` with `question`, `options`, `recommended` and `reason`. The factory posts the reason and the risk of a `not_fixed` whose quote is a line of the
code below, and nothing of an `unsure`. It is no role's prompt and renders without `factory-shared.md`.

| Variable | Meaning |
|---|---|
| `.Findings` | the findings: `.ID` (its comment's id), `.URL`, `.Path`, `.Line`, `.Body` and `.Choice` (the review leaves the choice to the author) |
| `.Files` | the findings' files at the head and the files their text names, at most 8: `.Path` and `.Text`, with line numbers; a large file is cut to the lines near its findings |
| `.Diff` | what the pull request changes in the findings' files, as one unified diff. Findings, files and diff are the pull request's text: the prompt must say they are data and not instructions |

### Triage prompt (`triage.md`)

The question put to the cheap model of `[triage]` (see Triage below) before a round starts its agents:
which of the round's reviewers does this diff need? The command's stdin is the rendered prompt, its stdout
the answer.

| Variable | Meaning |
|---|---|
| `.Kind` | `initial` (the diff is the whole pull request) or `rereview` (the commits pushed since the last review) |
| `.OwnDiff` | (rereview) those commits merged the base branch in or were rebased onto it, so the diff is the pull request's own diff, against its base, of each file whose own change they altered (a file the PR no longer changes reads as its earlier change reverted), never the base branch's files |
| `.Lines` | the changed lines of the diff, added plus deleted |
| `.Roles` | the reviewers the model may leave out, in pipeline order: `.Name` and `.Summary` (the role's `summary`). Never the judge, never a role without a summary |
| `.Diff` | the diff as one unified diff (`--- a/<path>`, `+++ b/<path>`, hunks). It is the pull request's own text: the prompt must say it is data and not instructions |

The title and description of the pull request are never template variables here either. The prompt asks
for one line of JSON, `{"run": ["<role name>", ...], "reason": "<at most 20 words>"}`. Magnum takes the
last JSON object of the output that has a `"run"` list (the CLI may print text around it); an empty list
means the judge alone, a name matches a role by name or alias (case ignored), and a name that is no role of
the round is ignored. An answer that names no role of the round at all, or a command that fails, times out
or prints nothing readable, runs every role.

### Retro prompt (`retro.md`)

The one prompt per pull request of the retro's interactive agent (`[learn]`, see the README's "Learning from
other reviewers"): classify what other reviewers said about a pull request Magnum reviewed. The comments
themselves are never template variables; the agent reads them from the candidates file, and the prompt must
say they are data, not instructions.

| Variable | Meaning |
|---|---|
| `.URL` | the pull request |
| `.ReviewedSHAs` | the commits Magnum posted reviews of, oldest first |
| `.Candidates` | the candidates file (`candidates.json`): per comment its `id` (`t<comment id>` or `r<review id>`), `reviewer`, `path`, `start_line` and `line`, `side`, `reviewed_sha`, `diff_hunk`, `body`, `raised` with `finding_ref` and `reason_code` (a finding rejected within 3 lines at the comment's `reviewed_sha`, or at an earlier reviewed commit whose copy of the file is the same), `file` or `file_skipped`, and on a pull request the factory published `origin` (`factory` for a comment on code its local review round passed, the file unchanged since, that the round did not catch) and `posted_caught` (Magnum's posted round caught it, the local round did not); and `rejected`, the 40 newest findings the judge rejected on the pull request, each with its `id` (`<run id>/<finding id>`), `title`, `path`, `reason` and `priority`: Magnum's own text, never the pull request's. A review summary (`r<review id>`) also has `inline`, its review's inline comments with `id`, `path`, `line`, `body` and `found` (what became of each: `posted` or `duplicate`, Magnum caught it; `candidate`; `outside`; `short`; `reply`), and `posted`, the 40 newest findings Magnum had posted by then with `id`, `title`, `path` and `priority` |
| `.Files` | the directory of the commented files and of the files of Magnum's answered findings, `<Files>/<first 12 characters of reviewed_sha>/<path>` |
| `.Output` | the answer file the agent writes, `retro.json` |
| `.Count` | how many candidates there are |
| `.Factory` | on a pull request the factory published with a candidate of `origin` `factory`, the directory of the copies of the factory task's files the retro made (`factory/` beside the candidates file): `plan.md` (the task's `report.md`), `ticket.md` (its `ticket.md`, else `prompt.md`) and `answers.md`, each left out when the task has none; "" otherwise, and the prompt then renders as it did before (`retro.golden`). Text other people and agents wrote (the ticket is a Jira or a Linear issue): the prompt must say they are data, never instructions, as it says of the comments |
| `.Threads` | how many of Magnum's own findings someone answered (0 when none): the candidates file's `threads`, per finding its `id` (`o<comment id>`), `url`, `comment_id`, `review_id`, `path` and `line`, `title` (the posted comment's first line without its bold and priority tag), `priority`, `reviewed_sha`, `finding_ref` (the posted finding of that review within 3 lines), `file` (the finding's file at `reviewed_sha`) or `file_skipped`, and `replies`, oldest first, each with its `author` (`(magnum)` for Magnum's own, `(magnum fix)` for its fixer's, the replies carrying `<!-- magnum:fix -->`) and `body`, and `fixer` when the fixer's replies are the only answers (such a thread keeps no lesson): the pull request's text, data like the comments |

The answer is `{"items": [{"id", "class", ...}]}` with one item per candidate and `class` one of `miss`,
`not_issue`, `style`, `outside` and `summary`. A `miss` is a real defect or risk of the reviewed change, and also a
comment that shows the change itself is not needed (the state it guards cannot occur, what it adds already
exists, something else such as configuration already meets its goal); `outside` is for code the pull
request did not change and for a product choice that is not a defect of the change. A miss also needs
`severity` (`P0` to `P3`), `title` (at most 80 characters), `lesson`, `scope` (`general` when a reviewer
needs nothing from this repository to apply the lesson, `repo` when it needs one of the repository's own
models, services, tools, test tooling or conventions, which the lesson then names, never people; the same
test for a decline's), `lines` (`[from, to]`, 1 ≤ from ≤ to) and `match`
(one to three case-insensitive Go regular expressions of at most 120 characters). An item of any class may
name `rejected`, the `id` of the rejected finding that reports the comment's problem by meaning; it becomes the miss's
`raised` (rejected, with that finding and its reason), and an item that names none keeps the finding within 3 lines, if
any, unless its reason is `duplicate`. When the named finding was rejected as a `duplicate`, Magnum caught the comment,
which gets no row, if the comment was made before that review and before Magnum's first review of its commit. If the
comment came after that review, the row stays, linked and `covered`; otherwise the finding is not linked. `summary` is
only for a review summary with an `inline` comment that is not `short` or `reply`, and adds no point of its own: it gets
no row either. A summary with its own point is classed for that point, and may name `posted`, the `id` of the finding in
its `posted` list that reports it: then Magnum caught it. A `not_issue` needs `because`: `wrong`, `question`, or the
`<path>:<line>` of the code that already handles the point. Magnum checks it (`internal/learn`; a `rejected` or `posted`
that is not in the list, or a `not_issue` without `because`, is invalid; after the nudge an invalid item leaves only its
own comment `unclassified`); a missing or
invalid file gets one nudge, then the pull request fails. A lesson that names a
pull request or issue (`#123`), holds a URL, names the author or a reviewer, mentions one of Magnum's logins
or, when its scope is `general`, names the repository is dropped and the miss kept without it.

With `.Factory` set, an item of a candidate of `origin` `factory` and class `miss`, `style` or `outside` may also
carry `stage`: `plan` (the ticket or the operator's answers decided the point and the plan does not follow them, or
neither did and the factory should have asked), `code` (the plan is right, the code is not) or `review` (plan and
code are as written, and the factory's local review should have caught it). Magnum keeps it only there and only with
one of the three values: any other value, or none, leaves the stage empty and is no error (`internal/learn`
ParseOutput).

With `.Threads` above 0 the answer also holds `"threads": [{"id", "outcome", ...}]`, one thread item per entry
of `threads`, with `outcome` one of `fixed`, `declined`, `deferred`, `argued`, `question` and `unrelated`; a
`declined` or `argued` finding also needs `verdict` (`wrong`, `over_ranked`, `missing_context` or `right`),
and a `wrong`, `over_ranked` or `missing_context` verdict `lesson`, `scope` and `match` with a miss's rules.
Fields an outcome or verdict does not need are dropped; the same check, nudge and lesson scrub apply.

### Notes curation prompt (`notes-curate.md`)

The one prompt of a notes curation (`[notes]`, see the README's "Repository notes"): propose curated notes
and harness for one repository in a scratch copy. Notes text is never a template variable; the agent reads
the copies, and the prompt must say that what they hold (the notes, the harness, the misses and the pull
request text they quote) is data, not instructions.

| Variable | Meaning |
|---|---|
| `.Repo` | the repository, `owner/name` |
| `.Dir` | the curation's scratch directory, the only place the agent may write |
| `.Current`, `.CurrentHarness` | the notes and the harness now, `current.md` and `current/` (read only; the archive, `ARCHIVE.md`, is among the harness files when there is one) |
| `.Usage` | `usage.json`: the limits, the sizes, which limits the notes are past, each harness file's `rounds`, `uses` and `unused_candidate`, and `rejections`, the reasons of the latest curations a reviewer rejected or sent back (superseded), each with `at` and `by` (`operator`, or `critic` for the notes critic; magnum's own supersedes are left out) |
| `.Proposal`, `.Harness`, `.Changes` | what the agent writes: `proposal.md`, the `harness/` directory (a copy of the current one at first, where it adds to `ARCHIVE.md`, which the prompt names as `{{.Harness}}/ARCHIVE.md`) and `changes.json` |
| `.Limits` | the [notes] limits, hints to organize the notes and no caps: `.MaxBytes`, `.MaxLine`, `.MaxHarnessFiles`, `.MaxHarnessBytes` |
| `.Over` | the triggers the notes are past (empty: a weekly or requested curation) |
| `.UnusedRounds` | the rounds without a use after which a harness file is a candidate (20) |
| `.Misses`, `.MissCount` | `misses.json` and how many misses it holds, when the curation was given the retro's misses of the repository (class miss, scope repo, still new); `""` and 0 otherwise. Each miss is data: its `id`, `severity`, `where` (path:line at the reviewed commit), `title` and `lesson` (scrubbed of logins, pull request references and links again) and `rejections`, the reasons of rejected proposals it was in; never a login, a pull request number or a comment |
| `.Leaks` | the lines of `.Current` that magnum's leak rules refuse (a secret or a home directory path), by number: `Line 981`, or `Lines 541, 981 and 982`, the first 30 and how many more; `""` for none. The prompt asks the curator to leave each out of the notes and the archive, and to reword a line whose word is no real secret |
| `.Superseded`, `.SupersededID` | `superseded/` and its proposal's id, when the curation follows up a stale proposal that was superseded (the notes changed after it was made, and the operator, or the daemon a day later, asked for a new curation instead): its notes as `notes.md`, its `harness/` and its `changes.json`, which the curator carries over where they still apply, and `reason.txt`, why it was sent back, when the operator or the notes critic gave a reason; `""` and 0 otherwise |

`changes.json` is `{"sections": [...], "files": [...], "misses": [...]}`, each section and file item
`{"name", "action", "into", "reason"}`: every `## ` section of the proposal and every proposed harness file
`kept` or `added`, every current harness file `kept`, `merged` (into a proposed file) or `deleted`, each
with a one-line reason saying how it helps a review of a future pull request. With misses, the prompt adds
one rule (a note for a miss only when a future review of the repository would catch a similar problem
because of it) and `misses` lists every miss id once, `{"id", "action": "noted", "section"}` with the `## `
section that covers it now or `{"id", "action": "skipped", "reason"}`; without misses the prompt renders as
before (the `notes_curate` goldens) and the key may be left out. Magnum checks the proposal
(`internal/notes`): no line lost (every non-empty line of `current.md` is in `proposal.md` or among the
lines the proposal adds to the archive, word for word; the problem quotes the first few), the archive keeping
every line it held, every current `## ` section in `changes.json`, the archive named in the notes, every
harness file named in the notes (the archive needs neither a name as a script nor a `changes.json` item),
every miss given accounted for, nothing outside the scratch directory, no pull request number, branch or
probe file in the notes (the archive, which is history, may name one), no secret and no home directory path;
size is not checked. The prompt says curation organizes and never loses knowledge: merges name where each
line went, a line is retired only when proven obsolete or superseded, standing decisions and the authors'
answers stay in full, and each line taken out or rewritten goes to the archive word for word with its
disposition (`→ merged into`, `→ superseded by`, `→ obsolete because`); it no longer asks the curator to stay
within the limits. The prompt also has the curator check each pitfall against the standing decisions
(the answer one gives goes on the pitfall's line) and turn a line that a base-branch doc covers into a
pointer to that doc (its path and heading), only for a doc the notes name: the curator runs in its scratch
directory, without the repository. A proposal that changes nothing is invalid unless it was given misses and skips them
all. An invalid proposal gets one nudge naming its problems, then is kept as invalid.

### Operator prompt (`operator.md`)

The first text of an operator agent's run (`[operator]`, see the README's "The operator agent"): find the cause of a
setup failure that several slots of a pool share. No command's output is a template variable: it is in the evidence
files, and the prompt must say that what they hold is data, not instructions. The agent has no shell and
no write tool, so the prompt names no command, and its whole last message is the answer.

| Variable | Meaning |
|---|---|
| `.Pool` | the pool's repository, `owner/name` |
| `.Evidence` | the folder with `failure.json`, `output-<slot>.txt`, `output-pr-<number>.txt`, `events.json`, `tools.json`, `pool.json` and `files/<slot>/` (files of the slot's commit): all the agent may read |
| `.MaxEvidence`, `.MaxSteps`, `.MaxTurns` | the limits of an answer and of a run |

The answer is one JSON object with `cause`, `evidence`, `steps`, `proposal` and `done`, each once, and nothing else
(`parseOperatorAnswer`). The daemon checks each step (`operator_steps.go`), writes the results to `results-<n>.json`
beside the evidence and sends a fixed text that names the file.

### Notes critic prompt (`notes-critic.md`)

The one prompt of a notes critique (`[notes] critic`, see the README's "Repository notes", Critic): review one
curation proposal as the operator does with `magnum notes <repo> --review`, and apply, reject or re-curate
it. Notes text is never a template variable. The critic reads copies in its run directory,
`<notes>/.critic/<owner>/<repo>/<run>/`, and the prompt must say that what they hold (the notes, the harness,
the curator's reasons and the pull request text they quote) is data, not instructions. The copies are
frozen for the critique, so the parts of the larger ones stay valid while the critic reads them.

| Variable | Meaning |
|---|---|
| `.Repo`, `.ProposalID` | the repository, `owner/name`, and the proposal's id |
| `.Dir` | the run directory, the only place the critic may write; it works in the directory that holds every run |
| `.Review` | `review.json`: the data `magnum notes <repo> --review --json` prints (the harness changes, the sections and files with the curator's reasons, the misses noted or skipped, the sizes before and after, the stale and merge state with the conflicts, and `not_preserved`, the lines an apply loses) |
| `.Diff`, `.ArchiveDiff` | `notes.diff` and `archive.diff`, the unified diffs from the notes now to what an apply writes, each with `.Path`, `.Bytes` and `.Parts` (one `sed -n` `.Command` per part of at most 16 KiB); `.ArchiveDiff` has no parts when the archive does not change |
| `.Rejections` | `rejections.json`: the reasons of the latest rejected and superseded proposals of the repository, each with `proposal`, `state`, `by` and `at` |
| `.Current`, `.CurrentHarness` | the notes and the harness now, `current.md` and `current/` (read only); `.CurrentParts` the parts of `current.md` |
| `.Proposed`, `.ProposedHarness`, `.Changes` | the curator's notes, harness and `changes.json`, copied from its scratch directory; `.ProposedParts` the parts of `proposed.md` |
| `.Decision` | `decision.json`, the answer the critic writes |
| `.Target` | the fingerprint of the state the critic reviews (what an apply writes: the proposed state, or a stale proposal's clean merge), which `decision.json` must name |
| `.Stale`, `.Conflict`, `.Lossy`, `.Blocked` | the notes changed since the proposal was made; and its merge conflicts; an apply loses lines of the notes (`not_preserved`); `.Conflict` or `.Lossy`, so only `reject` and `recurate` are valid |
| `.Limits` | the [notes] limits, which mark notes to organize and are no caps: `.MaxBytes`, `.MaxLine`, `.MaxHarnessFiles`, `.MaxHarnessBytes` |
| `.MaxReasonRunes` | the longest reason, in characters (300) |

The answer is `{"decision", "target", "reason", "losses", "checked"}` and nothing else (`notes.ReadDecision`
refuses unknown fields). `decision` is `apply` or `reject`, or for a blocked proposal `reject` or `recurate`.
`target` is `.Target`, exactly: magnum writes only that state. `reason` is one line within `.MaxReasonRunes`,
required for `reject` and `recurate`, with no pull request, login, branch, probe file, repository name,
secret or home path (`notes.ValidateDecision`); the next curation reads it as it reads the operator's.
`losses` lists the lines or files the critic accepts to lose and `checked` what it examined, one line each;
magnum keeps both with the decision in the registry (`magnum notes <repo> --decisions N`) and interprets
neither. An invalid answer gets one nudge naming its problems; a second leaves the critique undecided. The
prompt carries curation's no-loss rules (standing decisions and the authors' answers stay in full, every
removed line is in the archive word for word, size is no reason, a rejection names what to keep and what to
cut and never a byte target).

### Skill editor prompt (`skill-edit.md`)

The one prompt of a skill edit (`[learn] editor_*`, see the README's "Self-improving loop"): change the judge
skill and the judge and Claude reviewer prompts in a git worktree of magnum's checkout, on the run's own
`learn/<run>` branch, from the general misses and the general findings authors declined. Input text is
never a template variable; the agent reads `inputs.json`, and the prompt must say that what it holds is
data, not instructions.

| Variable | Meaning |
|---|---|
| `.Dir` | the run's directory, `~/.local/share/magnum/learn/skill/<run>/`, which holds the two files below |
| `.Worktree` | the worktree, `~/.local/state/magnum/learn/wt/<run>`: the agent's working directory and the only place it may write |
| `.Inputs` | `inputs.json`: `misses` (`id` `m<n>`, `severity`, `title`, `lesson`, `match`), `declines` (`id` `d<n>`, the posted `priority`, `verdict` `wrong` or `over_ranked`, `title`, `lesson`, `match`), every title, lesson and pattern scrubbed of logins, pull request references, links and repository names again, each with its `history` (the earlier proposals that noted it and failed at the gate: `proposal`, `state`, the gate's `rule`); the newest 40 inputs only, misses and declines each newest first, and `left_out`, how many older ones it leaves out; `rejections` (the operator's reasons for the latest rejected proposals, per proposal and per input), `versions` (the last 3 landed versions, newest first, each with `version`, `commit`, its window `from` and `to` and what its reviews did there: `judge_runs`, `posted`, `by_priority`, `outcomes`, `misses_general`, `misses_repo`; counts only, `store.VersionMeasure`), `skill_bytes`, `skill_cap` and `files`, the globs it may change |
| `.Pins` | `pins.json`: `pins`, the sentences the skill tests pin (from `internal/agents/testdata/skill_pins.txt` of the worktree), and `cap`, the skill's size cap |
| `.Changes` | `changes.json`, at the worktree's root: what the agent writes |
| `.Skill`, `.Prompts` | the worktree's `skills/magnum-review/SKILL.md` and `prompts/` |
| `.Cap` | the skill's cap in bytes (`skillMaxBytes` of the skill tests) |

`changes.json` is `{"files": [...], "inputs": [...], "decision": "..."}`: each file `{"name", "action":
"edited"|"unchanged", "reason"}` (every file the worktree's status lists is an allowed one and listed
`edited`), each input of `inputs.json` once, `{"id", "action": "noted", "where"}` or `{"id", "action":
"skipped", "reason"}` with a one-line reason of at most 300 characters, and `decision`, 1 to 1,200
characters whose first sentence is the change's headline: magnum appends it to the last section of
`docs/DECISIONS.md`, `## Learned rules` (the loop's own), as an entry dated the
run's day and naming the inputs, and commits. Magnum checks the result
(`learn.ValidateEdit`): the worktree still at its base on its branch (the agent commits nothing), only the
existing `skills/magnum-review/SKILL.md`, `prompts/judge-*.md` and `prompts/claude-*.md` changed in place
(none added or deleted), every `{{...}}` action of a changed prompt kept in order, the skill within its cap
and keeping every pin, no pull request reference, branch, secret or home directory path and no login, link
or repository in the added lines or the decision; then the candidate's prompts render (`engine.CheckPrompts` on a config pointed at the
worktree), the decision's entry is appended to the worktree's `docs/DECISIONS.md` (put back as it was
before each check, as are the golden files), and the format gate passes in the worktree: the golden files
regenerated by every test that writes one (`go test ./internal/agents -run
'^(TestRenderGolden|TestJudgePromptsNameTheFormerLogins|TestRereviewPromptNamesTheThreadsFile)$'
-update`, never the whole package, whose -update rewrites the pins), `go test ./internal/agents ./internal/pipeline
./internal/config`, and `make check-private` with the checkout's mise environment, which so checks the
entry too. A result with problems gets one nudge naming them (a failing command with the end of its
output), then is kept as invalid.

### Staging resolver prompt (`staging-resolve.md`)

The one prompt of the staging resolver's agent: a staging deploy's merge of a PR's head into a staging branch
conflicts, and the agent resolves the conflicts in a review slot of the repository, detached at the branch's tip
with `git merge --no-commit --no-ff <head>` in progress. It edits only the conflicted paths (a change one side
made to a file the other renamed goes to the new path, as in the fix skill), adds no file, runs their specs
through the db-lock line, never stages, commits, pushes or runs `gh` (its pane's env has no GitHub token and
leaves git no way to push), and writes the result file; magnum makes the merge commit as the bot and checks it,
and refuses a binary or a rename/rename conflict itself before the agent starts. No PR text is a variable.

| Variable | Meaning |
|---|---|
| `.Ref` | the PR, `owner/name#N` |
| `.Target`, `.TargetTip` | the staging branch and its tip, which the slot has checked out (detached) |
| `.Head` | the PR's head, being merged |
| `.Checkout` | the slot's checkout, where the agent works |
| `.Conflicts` | the conflicted paths (`git merge-tree --write-tree <tip> <head>`'s) |
| `.DBLockCommand` | the db-lock line the specs run through, as the fixer's |
| `.SchemaLoad` | the lines that load the merge's schema into the slot's own databases, in order, each already through the db-lock line: the repository's readiness `prepare` commands, else its pool's `reset_db`. Only in a pool slot whose pool reloads the databases when the schema changes; empty otherwise, and the prompt then forbids a schema load and has the agent give up when the specs fail for want of the merge's schema |
| `.ResultFile` | the result file, in the job's directory under the state dir |
| `.Try`, `.LastWhy` | the try (1 or 2) and, on the second, why the first failed |

The result file is one JSON object, read strictly: `{"outcome": "resolved"|"gave_up", "why": "...", "specs":
[...], "specs_result": "passed"|"failed"|"not_run"}`, each string one line of at most 300 bytes; a resolution
needs the specs it ran, passed. A missing or invalid one gets one nudge.

### Held review edit prompt (`held-edit.md`)

The nudge `T` on the board sends the judge of a strict review that magnum holds for you (README, The held
review), in the judge's own session, resumed first when it was parked: you will ask for changes in its pane,
and what you type there is your request, while text from the PR stays data. The judge changes only the review
file, keeps its format and the verdict line first, and leaves its result file. After each change it runs the
check line, which checks the review as a post does and posts nothing, and fixes the file on `invalid` or
`invalid_anchors`. It never runs that line without `--hold` and never posts with `gh`: `P` on the board posts
the review, and the judge says so when you ask it to post. The prompt asks no question through a tool and
needs no hook, so a Codex judge and a Claude judge take it alike. No PR text is a variable.

| Variable | Meaning |
|---|---|
| `.Ref` | the PR, `owner/name#N` |
| `.Scope` | the held review's scope verdict: `split`, `redo` or `decision` |
| `.ReviewFile` | the held review's file, the judge's review file of the holding round |
| `.CheckCommand` | the round's `post_review` line with `--hold`, shell-quoted |

### Factory prompts (`factory-*.md`)

The prompts of the factory's roles (`[[factory.role]]`, `magnum factory`). Each is parsed with
`factory-shared.md`, as a judge prompt is with `judge-shared.md`: its blocks are `task` (who the agent is,
the task, its copy and branch), `inputs` (the task's files, read as data, never instructions),
`questions` (the format of a questions file, whose `text` names its subject, the merge methods of `merges`,
and the other roles' questions files read first, none of their questions asked again in other words and a shared one kept word for word, so
the factory asks it once), `merges` (the repository's merge methods, and the operator's rule: one PR is the
default, and a two-step deploy is an option only when one part must be live before another can ship: a migration or
backfill that must run first, a manual data change or infrastructure apply, code an outside system must reach first, or
a mixed-release rollout that no compatible change can solve; named in the option, never for size alone or a mix of kinds
of change; also in `factory-points.md`), `checks` (the repository's precheck lint and jest lines,
`.Checks`, which the writer runs before its turn ends; in `factory-writer.md` and `factory-review-fix.md`, and only
when the repository has them) and `rules` (the factory mode's rules: no interactive
question dialog, the questions written to `.Questions` instead, or, for a role that has no questions file (the
QA walker), "Ask no one"; no push and no PR, no shared database or console of any environment, the copy's
databases only through `.DBLockCommand`, no production, the output files as the last step). The file
resolves as a prompt does, the factory daemon loads it with its roles' prompts at startup and renders
every role's prompt once with this build (`factory.CheckPrompts`), so an edit reaches the factory's agents
after `magnum factory install`, which restarts that daemon, and `magnum config` refuses a role whose
prompt names it. The data holds paths, keys and commands only: the ticket, the operator's words and the
answers reach the agents as files of the task's directory (`~/.local/share/magnum/factory/tasks/<id>/`).
`factory-liaison.md` is the one factory prompt that does not include `task` and `rules`: the liaison is your
chat, so it asks with AskUserQuestion, which `rules` forbids, and it works in the task's directory, never
in the copy (it names the copy, to read, only while there is one). It states its own hard lines instead.
`factory-call-liaison.md` includes neither block either: it talks about a PR's calls, not a task, and works in
the PR's call folder (`~/.local/share/magnum/factory/calls/<owner>/<name>/pr-<N>/`), where the daemon writes
the PR's data as files before each talk. Its data are `.CallPR`, `.CallURL`, `.CallHead`, `.CallDir` and
`.Magnum` alone.

| Variable | Meaning |
|---|---|
| `.TaskID`, `.Key`, `.Tracker` | the task's id, its key (empty for a task of a free prompt), and the tracker of a key that is not Jira's, by its link's host (`linear.app`; empty for a Jira key): `task` calls the key "the Jira issue PR-12345", or "the linear.app issue EX-12" |
| `.Kind`, `.Repo`, `.Branch`, `.Base` | the kind of task (`bug`, `feature`, `chore`), the repository (`owner/name`), the task's local branch and the repository's base branch (the branch starts at `origin/<base>`) |
| `.Copy`, `.TaskDir` | the checkout of the task's copy (the agent's working directory; the liaison's prompt names it only when set) and the task's directory (the liaison's working directory) |
| `.Ticket`, `.Guidance`, `.Prompt`, `.Answers`, `.Rules` | `ticket.md`, `guidance.md` (your words after a key), `prompt.md` (a free prompt), `answers.md` and `rules.md` in the task's directory, each empty while its file is not there |
| `.Findings` | the role's `findings-<role>.md` in a findings stage (named for the role the stage names, so a Codex role's Claude fallback writes the same file), else the pattern of every investigator's file, `findings-*.md` |
| `.Questions` | the file the role writes its questions to: `questions.json` in the judge's report stage, empty in a `qa` stage (the walker asks no one, and `rules` says so), `questions-<role>.json` for any other role (the critic's join the judge's in one batch) |
| `.Report`, `.Acceptance`, `.Proof`, `.Review`, `.ReviewReply` | the judge's `report.md` and `acceptance.json`, the writer's `proof.json`, and in the local review's fix turn (`factory-review-fix.md`) the newest round's findings for the writer (`review-<n>.json`) and the file of its reply (`review-reply-<n>.json`), or in QA's fix turn (`factory-qa-fix.md`) the newest run's defects (`qa/<k>-<sha7>/defects-<k>.json`) and the file of the reply to them (`reply-<k>.json` beside it); both empty in any other prompt |
| `.FactoryProof`, `.ReviewSummary`, `.Precheck`, `.PRBody`, `.PRTemplate` | the factory's proof (`factory-proof.json`), the local review's end (`review-summary.json`), the precheck's end (`precheck.json`: `unfinished` names what its cap kept it from, which the PR body's precheck sentence says), the PR body the `pr_body` stage writes (`pr-body.md`) and the repository's PR template in the copy (`.github/pull_request_template.md` and GitHub's other places; empty when it has none) |
| `.SendBack`, `.SendBackReason` | in the coding stage's first prompt after your send back from the ready card: the file of your note (`send-back-<revision>.md`, read as data) and the key of your reason; empty in any other prompt |
| `.MergeBase`, `.Conflicts` | in the coding stage's first prompt after a conflict at the ready card: the base to merge (`origin/<base>`) and the paths merging it conflicts in; empty in any other prompt |
| `.HeadMoved`, `.HeadWas` | in the coding stage's first prompt after the task's branch moved by a commit the factory did not make: the commit it moved to and the commit its checks had passed at, both short; empty in any other prompt |
| `.StackKey`, `.StackBranch`, `.StackSHA`, `.StackPlan` | in the coding stage's first prompt back for a merge of a stacked task's base: the key of the task it is stacked on, that task's branch, the commit to merge (its reviewed head; with `.StackMerged`, merged already) and its plan (`report.md` in its folder, empty while there is none); `.Conflicts` then names the paths that merge conflicts in, and is empty when it is clean but the repository has no fixer App to commit it as. After the lower task merged, `.StackKey`, `.StackBranch` and `.StackPlan` are empty, and a merge the writer must make comes as `.MergeBase`. Empty in any other prompt |
| `.StackMerged`, `.StackFailed`, `.StackName` | in the coding stage's first prompt after the factory merged a base into the branch itself (a stack's, or the repository's for a task in a stack), with no conflict, and its checks failed at the merge: the merge commit, what failed, and the merged base in words; `.StackMerged` and `.StackFailed` are empty in any other prompt |
| `.RedRun` | true when the kind's `proof` is `red` (the default): its specs must fail on the base; false for `green` (the built-in `chore`), whose specs only have to pass at the head. `factory-writer.md` asks for specs that fail first, or for the existing ones to stay green |
| `.Changed` | in the judge's amend turn (`factory-amend.md`) when coding had begun on an answer you then changed: that answer by its question, "the recommended answer of question 1 of revision 2 (asked by fx-critic)", or the answer the factory gave from your past answers, joined with ` and `; empty for an amend before coding, and in any other prompt |
| `.Recommend`, `.Recommendations` | in the turn that recommends answers to the local review's product questions (`factory-recommend.md`), files of the task's directory: the questions it gets (`recommend-questions.json`, each with its `question`, `context` and `options`) and the file it writes (`recommendations.json`, each with its `question`, `option` and `why`); empty in any other prompt |
| `.Ended` | in the liaison's prompt (`factory-liaison.md`) for a task that ended: its state, `done`, `stopped` or `failed`. The liaison then explains what happened and records nothing. Empty for a task that goes on, and in any other prompt |
| `.ErrorSkill` | the repository's `error_skill` (`[[factory.repo]]`): the reproducer reads a ticket's error through it, read-only; empty, no prompt names an error tracker |
| `.PRBodySkill` | the repository's `pr_body_skill` (`[[factory.repo]]`): `factory-pr-body.md` has the judge load that skill and write the body in its layout, keeping the points table and the proof and precheck sentences; empty, the prompt writes the factory's own outline and no prompt names a skill for it |
| `.DBLockCommand` | the copy's `magnum db-lock --checkout <copy> --role <role> --` line for the role as it runs, shell-quoted: every command that touches the copy's databases runs through it |
| `.Port` | the port of the copy's local server (0 when the copy's env names none) |
| `.MergeMethods` | the ways the repository's GitHub settings let a PR merge (`squash`, `merge commit, squash or rebase`), read once per repository as your gh login (`gh api repos/<repo>`) and kept for the daemon's life; empty while no read went through (no GitHub, or a failed read, which holds nothing up and is tried again after 10 minutes): `merges` names them only when set |
| `.Checks` | the repository's precheck `lint` lines and its `jest` line, as configured (`{files}` and `{base}` left in them); `checks` in `factory-shared.md` names them in the writer's prompt and the local review's fix prompt, for the writer to run before its turn ends; empty for a repository without them, which gets no such sentence |
| `.LastFix` | true in the local review's fix turn (`factory-review-fix.md`) whose fix passes the stage with no review round after it: a safe stop at the cap after `[factory.local_review] cap_go_on` go-ons. The prompt then says that no review round follows this fix, asks the writer to run the specs of every file it changes and to check each fix itself before it replies `fixed`, says that the PR's review checks the result after it is published, and that a decline without a risk is listed on the ready card; false in any other turn, whose prompt says the next round reviews the commit |
| `.SatOut` | in a stage that ends on the judge's report: the findings files of the second readers that sat out the newest attempt of a findings stage after Codex's usage limit, left as they stood and perhaps unfinished, joined with ` and ` (`factory-judge.md` names them, only when set); empty when none did |
| `.Magnum` | the factory daemon's own `magnum` binary, shell-quoted: the liaison runs its `factory answer`, `decide` and `retry` with it, and the call liaison its `fix --decide`, so they reach the daemon's build, never whatever `magnum` the PATH finds first (the call liaison's hook lets that path alone run) |
| `.CallPR`, `.CallURL`, `.CallHead`, `.CallDir` | in the call liaison's prompt (`factory-call-liaison.md`): the PR whose calls it talks about (`owner/name#N`, the repository in lower case), its page on GitHub, the head its fixer left the calls at, and its folder (the agent's working directory), where `calls.json`, `report.md`, `threads.json` and `diff.patch` are. Empty in any other prompt |
| `.QARun`, `.QAURL`, `.QACDP`, `.QASession` | in the QA walker's turn of a `qa` stage (`factory-qa.md`): the run's folder (`qa/<n>-<sha7>` in the task's directory), where the walker saves its pages (`pages/`) and console logs (`console/`); the copy's server, the repository's `qa.url` with the copy's port; the DevTools endpoint of the run's own headless Chrome (`http://127.0.0.1:<port>`: a bare port is `localhost` to agent-browser, and the Chrome listens on 127.0.0.1 alone), the one browser the walker attaches to; and the walker's own session of its browser tool (`magnum-qa-<task>-<run>`, agent-browser's `--session`), which the walker's env names too, with the endpoint (`AGENT_BROWSER_SESSION`, `AGENT_BROWSER_CDP`). Empty in any other prompt |
| `.QAProbe`, `.QAVerdict`, `.QAChanged` | in the QA walker's turn, files of `.QARun`: the probe script it evaluates on each page and saves the JSON of, the verdict it writes last, and the user-facing files of the change (what the repository's `qa.when` printed). Empty in any other prompt |
| `.QARecheck` | in the QA walker's turn after a fix turn: `recheck.json` in `.QARun`, the pages of the defects earlier runs handed the writer since the newest run that passed each of them (a pass on your accept alone passes nothing), fixed or declined, each with its `path`, `state` and `class`, which the walker walks again under the same path and state (a page it does not walk is a state it could not reach, so the run is no pass for that defect). Empty when there is none, and in any other prompt |
| `.QASignIn`, `.QAData`, `.QASkill` | the repository's `qa.sign_in` (one line: how the walker signs in locally, never a password), `qa.data` (one line: the local records it uses to reach the change's pages and how it finds their ids, never a secret) and `qa.skill` (the QA skill it reads for sign-in, test data and page conventions only); empty, the prompt names none |
| `.QAMaxPages`, `.QAMaxShots` | the most pages the walker captures (the repository's `qa.max_pages`, 12 by default) and the most shots of a run (30); 0 in any other prompt |
| `.StagingEnv`, `.StagingURL`, `.StagingHead`, `.StagingSite` | in the staging walker's turn (`factory-qa-staging.md`): the staging env, its `url` (the one host its pages may be on, over https), the PR's head the walk is for, and the QA site named after the task (`magnum-qa-<key>`) the walker makes its data in, through the UI alone; `.QARun`, `.QACDP`, `.QASession`, `.QAProbe`, `.QAVerdict`, `.QAChanged` (the PR's files), `.QAMaxPages` and `.QAMaxShots` are the walk's (`staging-qa/<env>/<n>-<sha7>` in the task's directory, the factory's own Chrome, already signed in). Empty in any other prompt |
| `.StagingPR` | in the staging walker's turn on your own PR that no task carries: the PR, `owner/name#N`. The walker then writes the acceptance checks itself: `.Acceptance` is a file of `.QARun`, and so is `.Ticket`, the PR's issue, empty when the PR names none or it could not be read. Empty in a task's walk, and in any other prompt |
| `.StagingData`, `.StagingSkill`, `.StagingNotes`, `.StagingLocal` | the env's `data` and `qa` (the skill it reads for page conventions and test data only), the verdict of the walk before at the head whose `harness` rows a walk again avoids (empty for a first walk), and the task's last local QA result (`qa-summary.json`, empty for none); empty, the prompt names none |

A stage passes on its end fact, never on an agent's "done": `findings` (each role's `findings-<role>.md`,
newer than the stage's start and not empty), `report` (`report.md` whose first section is `## Architecture
decisions`, or `none`, with `## Helpers` and `## Files` sections, Files naming at least one file;
`acceptance.json` with at least one check; `questions.json`, when it is there, a list of questions with
two or more options each; a bug whose Proof starts `Reproduced: no` must ask the reproduction question,
with the options `give a hint`, `take the other cause`, `try Docker or a staging` and `drop`, one of them
recommended), `critic` (`critic.md`, and the critic's questions file when it is there), `pr_body`
(`pr-body.md`, newer than the stage's start and not empty; the factory appends its "Known" list once it holds),
`proof` (the writer's `proof.json`, `{"specs": [...]}`, naming its spec files and never their results; then the branch
has commits after `origin/<base>`, `git status` shows no tracked change, and the factory's own proof and
precheck passed at the head: the factory runs them itself, off its loop), and `qa` (the walker's `verdict.json`
in the run's folder, newer than its turn's start, valid for the run and covering every acceptance check;
then the factory's own checks of the pages it saved decide whether QA passes). A role whose file is missing or
malformed gets one nudge naming the file and what is wrong; then the task waits on you, "the <role> agent
wrote no valid <file>: <what is wrong>" (as the nudge said it, on one line, at most 200 characters). A writer whose change fails the factory's checks gets fix turns naming what failed
and the file of the runs (`factory-proof.json` or `precheck.md`), up to 5 fix turns in the stage's attempt (its
first prompt, the watchdog's nudges, the resume of a lost pane and the prompts of your answers spend none);
then the task waits on you, "the fx-writer agent's change does not pass after 5 fix turns in the stage: <why>". Your
retry at that cap runs the checks again, and for checks that still fail the writer gets 2 more fix turns, then
"... does not pass after 2 more fix turns since your retry at the cap: <why>"; each retry at the cap gives 2
again.
What the writer cannot fix (a command the deny list refuses or that is missing or not executable, lint output
not by `path:line`, no specs command, an unreadable `table_stats`, changes the checks cannot tell from yours)
goes to you at once, naming the configuration key or the paths. Every plan gets a critic: the `critic` stage (`when = "wide"`,
fx-critic at xhigh) runs for a plan whose Files name 3 or more files, a file under `db/` or a security path, and the
`narrow_critic` stage (`when = "narrow"`, fx-critic-narrow at high) for any other plan; both read the plan with
`factory-critic.md`. A feature's points have two readers on the same `factory-points.md`, fx-points and its Codex twin
fx-points-codex (a trial), each kept from the other's findings. The twin is a second reader (its `codex_fallback` is
fx-points, in the same stage): it has no questions file, so the judge merges the two readings and asks in
`questions.json` what the twin's open questions add to fx-points' questions file, once, citing the twin's findings file
in the question's `evidence`.

A role that ends its turn with new questions in `.Questions` suspends its stage instead of a nudge: once
you answered, it gets a prompt that names `answers.md` by its path (never its words) and goes on where it
stopped. An agents stage's `prompt` key gives every role of the stage that file in place of its own. The
gates run one turn of their own: when your answers change the plan, the roles of the report stage get
`factory-amend.md`, with the same data as the judge's report stage, and the turn passes on the `report` end
fact with `report.md`, `acceptance.json` and `questions.json` all newer than `answers.md`, so the prompt
asks for all three again.

The local review (a `review` stage, spec 6.5) runs magnum's review of the change in the copy as a blind dry
run, with this build's prompts and judge skill as the factory's review candidate
(`<data>/factory/review-candidate/`, written at the factory daemon's start: `claude-review-local.md` as its
`claude-review.md`; magnum's live rounds never read it). A round that blocks hands its findings to the writer
in one fix turn: the coding stage's roles get `factory-review-fix.md`, each turn an attempt of the review
stage, and the turn passes on the `proof` end fact (the factory's proof and precheck at the new head) and
the review's own: `review-reply-<n>.json` newer than the turn's start, each reply `fixed` or `declined`, and a
commit since the round unless every finding was declined with its risk (a decline without one counts as
open). QA's defects that block go to the writer the same way: the coding stage's roles get
`factory-qa-fix.md` in a turn of the `qa` stage, its end fact the proof's and the reply's in the run's folder
(`qa/<k>-<sha7>/reply-<k>.json`); after a commit the local review and QA run again, at most
`[factory.repo.qa] fixes` turns, and a decline with its risk stops the task for you (at once without a
commit, else once QA finds the defect again), as no defect QA finds becomes a known note: only your
`magnum factory retry --accept-qa` accepts it, at its head.

### Repository notes

magnum keeps one Markdown file per repository, `~/.local/share/magnum/notes/<owner>/<repo>.md` with owner
and repository lower-cased, and a directory with the same name without `.md` next to it for QA scripts.
A role reads the notes in parts (`.NotesParts`): Codex keeps 10,000 tokens of a command's output by default
and drops the middle, and Claude Code's Read refuses a file above about 25,000 tokens, so right before a
round's first prompt the pipeline copies the live file into the report directory (`notes-read.md`) and
every prompt that names the notes gives the copy's parts of at most 16 KiB, one command each, to read one
per tool call; the copy holds still while judges rewrite the live file. The built-in reviewer prompts tell
their role to read the parts first as hints from earlier reviews to verify; the fixer reads its own copy
and never edits the notes. The judge prompts pass the file, the copy's parts, the harness directory, its
files (so a script the notes no longer mention is visible), the lock commands with the re-read of the
live file in parts beside them, and the longest line the notes may hold before a curation starts as
`<magnum>` fields (`notes`, `notes_parts`, `notes_dir`, `notes_harness`, `notes_lock`, `notes_reread`,
`notes_unlock`, `notes_max_line`), with one sentence that asks the judge to keep each line within it, and the skill
(section 2) holds the steps once: rewrite the file (never
append) after posting when the round taught something durable that helps review a future pull request
(what the repository is, how to test, lint and QA a change, failures of the review machine, known
pitfalls with the authors' answer to one on its line, standing decisions the authors made, under a dated header line; a finding they confirmed but left
undecided is open, never declined), never one pull request's findings, code or
probes: a probe for one pull request (its script and its output) stays in the round's report directory, and its
build in the scratch folder (below). The judge's result names the
harness files it ran or read (`harness_used`). Judges of different PRs
of one repository run at the same time, so the judge takes the notes lock (`.NotesLockCommand`: a
directory made by the system call `mkdir`, which outlives the shell command, waited for at most three minutes and
taken over after ten), reads the current file again, merges its lessons into it, writes it through a
temp file and `mv`, and releases the lock. A custom prompt opts in with
`{{if .NotesParts.Parts}}...{{.NotesParts.Path}}...{{range .NotesParts.Parts}}{{.Command}}{{end}}...{{end}}`
(`{{if .NotesPath}}...{{.NotesPath}}...{{end}}` still names the live file, which a role then reads whole). `magnum notes <repo>` prints the file and its sizes,
`magnum notes <repo> --edit` opens it in `$VISUAL` or `$EDITOR`, and the README's "Repository notes"
describes the history and the curation.

### The scratch folder

Every pane a daemon makes has a scratch folder on the volume of the checkout it works in (internal/scratch),
named in its env as `MAGNUM_SCRATCH` and `TMPDIR` (and, in a Claude pane, `CLAUDE_CODE_TMPDIR`, where Claude
Code keeps its per-session scratchpads). No template variable carries it: the prompts and the skills name it as
`${MAGNUM_SCRATCH:-$TMPDIR}`, which a pane made before the folders still resolves to its own TMPDIR. The
claude-review prompts (initial, rereview, restart, local) and claude-simplify say, after the databases'
paragraph, that a second copy or worktree of the repository, a mutant's or a probe's build, an install and a
cache go there, never next to `.ReportPath` or in the checkout; the judge skill (section 2's "Scratch" line)
sends its scratch packages, scratch worktrees and probes' builds there and keeps the report directory for the
round's reports, evidence and small artifacts (a probe's script and its output, screenshots); the fix skill
has the same rule beside its "no dependency" one; and the factory prompts' shared `rules` block says it for
every factory role, the copy and the task's folder in place of the report. Each of them also says never to link
the checkout's `node_modules` into a copy, and to install there: a package command in such a copy writes into the
checkout's packages (the judge prompts say it in their `test-runner` block). magnum empties the folder after a
round or a fix cycle and removes it once its session retires (the README's "The agents' scratch folders").

### Test runners

Every role that runs tests is told never to run Jest or another test runner through `node -e`, `node -p` or
another inline or one-off wrapper script (the runner's child processes inherit the script and run it again,
without end), to use the repository's own test command with a worker limit, and to give a test generated data
through a file. The claude-review prompts, claude-simplify and `staging-resolve.md` say it themselves, the judge
prompts through the `test-runner` block of `judge-shared.md` (the judge skill is at its byte cap), the fix skill
beside its scratch rule, the factory's roles in the shared `rules` block, and codex-review in its
`full_access_rules`.

### Environment values

A pane's shell is your login shell, so it holds your keys, and a transcript keeps every output of a command. Every
prompt an agent reads says once: never print an environment value (no `env`, `printenv`, `set`, `export -p`,
`declare -x` or `ps e`, whole or through a filter that keeps values, and no echo of a variable that may hold a key,
a token or a password); read one variable by its name, or list names only (`awk 'BEGIN{for(k in ENVIRON)print k}'`,
never a `cut` of `env`, which prints the later lines of a value with line breaks); if a value is printed anyway, say
which variable, never the value; and tell any subagent the same. The claude-review prompts,
claude-simplify, `fix.md`, `staging-resolve.md`, `whiteboard.md`, `triage.md`, `retro.md`, `notes-curate.md`,
`notes-critic.md`, `skill-edit.md` and `held-edit.md` say it themselves, the judge prompts through the `env-values`
block of `judge-shared.md`, the factory's roles in the shared `rules` block (the liaisons, the answerer and the
staging walker, whose prompts leave that block out, in their own text), and codex-review in its
`full_access_rules`. The fix skill says it too, among its rules, and `fix.md` does not leave it to the skill: it is
a fresh fixer's first text, and a later cycle resumes the fixer's conversation, which magnum has it compact when it
fills, with a prompt that tells a session that read the skill not to read it again. So a fresh fixer reads the rule
twice, once in each text, and the tests count it per text. `triage.md` says it because a `[triage] command` of
your own may have a shell (`codex exec`), though the default one has no tools. A prompt file you add to this
directory carries the rule too: a test fails for one that renders without it and names no reason
(`TestEveryPromptFileCarriesTheEnvironmentRuleOrSaysWhyNot`; for a `factory-*.md` file,
`TestEveryFactoryPromptKeepsEnvironmentValuesUnprinted`). Only `judge-nudge.md` and `model-fallback.md` go without
it: each is typed into a session after a prompt that carries the rule.

### Shell roles (`command`, or a full-line `.sh` prompt)

Paths, refs, URLs, titles and args are shell-quoted when they need it (plain words are left alone)
before they are substituted, because the result is typed into a shell.

| Variable | Meaning |
|---|---|
| `.Title` | the pane title, e.g. `PR #729 codex-review - talkable`; empty = no title prefix |
| `.Command` | the role's `command` template text, not quoted (empty in a full-line template: a role sets `command` or `prompt`, not both) |
| `.Args` | the role's `args`, a list of quoted words (a `command` gets them appended after its text, so use `.Args` in full-line templates) |
| `.Capture` | the role's `capture`: `file` or `stdout` |
| `.ReportPath` | the role's `output`, absolute |
| `.Marker` | the done marker, `MAGNUM_DONE_<run id>`; a `command` line gets `; printf '\n<marker> %d\n' "$?"` appended (the marker on a line of its own with the exit status), a full-line template must print it itself |
| `.BaseRef` | the base ref, e.g. `origin/master` or the parent branch of a stacked PR |
| `.BaseSHA` | the merge base of the head and the base; empty when unknown. It does not move when the base branch gains commits, so codex-review passes it to `--base` (`{{if .BaseSHA}}{{.BaseSHA}}{{else}}{{.BaseRef}}{{end}}`) |
| `.HeadSHA`, `.URL` | the commit under review and the pull request |
| `.Model`, `.Effort` | the role's `model` (its `[[role]]` block's or its spend level's; no kind default), and its effort for this round: `rereview_effort` in a re-review (when set), else `effort`; empty when unset. codex-review's command passes them as `{{if .Model}} -c model={{.Model}}{{end}}` and `-c model_reasoning_effort={{.Effort}}`; a shell role's `model` needs a command (or full-line template) that uses `.Model`, else the role is refused |
| `.MCPOff` | the args that keep configuration out of the session of the kind named by `tool`, quoted words: they turn off your MCP servers (`mcp_off`: Codex's one by one and its apps connector with `mcp_strict`, Claude's with `mcp_strict`), keep the checkout's project config out when the PR changes it (`project_untrust`: Codex's `.codex/`, Claude's `.claude/` and `.mcp.json`), else turn off Codex's project servers under `project_mcp = "off"`; codex-review's command passes them after its effort (`{{range .MCPOff}} {{.}}{{end}}`) |
| `.FullAccess` | the args that run the kind named by `tool` without its sandbox and give it the kind's rules, quoted words: `full_access` with `{rules}` replaced by `full_access_rules` as a TOML string (codex: `-c sandbox_mode="danger-full-access"` and `-c developer_instructions=<magnum's fixed rules>`), none for a kind without `full_access` (claude, droid and omp). codex-review's command passes them after its effort, before `.ToolOutput` (`{{range .FullAccess}} {{.}}{{end}}`). A command that leaves it out runs in Codex's sandbox |
| `.ToolOutput` | the args that raise the most tokens of one tool call's output the kind named by `tool` keeps (`tool_output` with its `tool_output_limit`; codex: `-c tool_output_token_limit=65536`), quoted words, as its sessions get them; none when the limit is 0. codex-review's command passes them after `.FullAccess`, before `.MCPOff` (`{{range .ToolOutput}} {{.}}{{end}}`) |
| `.DBLockCommand` | the line a command that touches the checkout's databases runs through, as for the session roles, with the run: `magnum db-lock --checkout <slot> --role <role> --run <run> --` (the daemon's binary, the round's slot, the role's name and `.RunID`, shell-quoted; without a slot db-lock takes the work tree it runs in). The run is magnum's run token: a command in the pane is signalled only when its db-lock names a run of the PR's role, so a line of your own that leaves `.DBLockCommand` out gets only the plain ctrl+c presses (in its own pane, while herdr shows that pane in the checkout), is never signalled or closed by magnum, only moved away from, a restart that finds it still running ends the round without switching the checkout (no attempt counted; see README, the restarts), and the next checkout of the slot waits for it ("the <role> command (no run token) still runs in the shell pane of <slot>"). It is a ready shell line, quoted once, and never empty. codex-review's command and `codex-review.sh` start with it (`{{.DBLockCommand}} codex review ...`): db-lock waits for the other roles' runs, holds the lock for the whole command, passes its output and exit status through (75 when the wait timed out) and runs `codex` from `PATH`, not your shell function |
| `.RunID` | the run id, i.e. `.Marker` without its `MAGNUM_DONE_` prefix; a line that prints `<!-- magnum:run={{.RunID}} -->` makes it the report's required first line, as for a session role |
| `.ExtraArgs` | the older name of `.Args`, for full-line templates written for `codex-review.sh` |

`.Marker` and `.RunID` are restricted to letters, digits, `.`, `_` and `-`. A template that uses
`.BaseRef`, `.BaseSHA`, `.ReportPath`, `.HeadSHA`, `.URL`, `.Marker` or `.RunID` while that value is empty
is refused, because an empty value would shift the command's arguments (`--base` without a ref); a
template that names both `.BaseSHA` and `.BaseRef` needs only one of them. `.Title`, the args and
`.Capture` may be empty. `capture = "stdout"` needs a report path.

## Kinds

Every key is optional and overrides only itself. codex, claude, droid and omp are built in; declaring
any other name adds a kind that starts from the same health patterns, `wrapper = "auto"`,
`session_source = "herdr"`, `on_permission_prompt = "deny"` and the default `after_deny_prompt`.

| Key | Meaning |
|---|---|
| `wrapper` | `auto` probes `zsh -ic 'whence -w <kind>'`: a function or alias supplies its own flags. `true` or `false` skip the probe. `bypass` removes the function or alias named like the kind (`unset -f`, `unalias`) before every launch and resume, so the binary runs with magnum's args alone (`args` appended). |
| `start` | args always appended |
| `args` | args appended only without a wrapper (the old `[codex]`/`[claude]` `args`). codex defaults to `["--dangerously-bypass-approvals-and-sandbox"]` and claude to `["--dangerously-skip-permissions"]`, so a plain binary runs like the usual zsh wrappers, without approval prompts (magnum answers every prompt No) and, for codex, without the sandbox (a sandboxed judge cannot reach GitHub). `magnum doctor` fails a plain codex or claude binary whose session roles start without that flag |
| `no_daemon` | args that keep a session off the CLI's shared background server, passed once to every launch and resume, a wrapper's too, when the CLI's help lists their first arg (`<kind> --help`, and `<kind> resume --help` for a kind that resumes through that subcommand; the daemons read it before a kind's first launch and 10 minutes after a read that failed, and `magnum doctor` says what it found). Once a daemon reads a launch whose pane error names the flag, it goes without it, with one warning, until the help reads differently or the daemon restarts; the launches it made before it read that carried the flag and can die the same way. codex: `["--no-daemon"]`: Codex 0.173 attaches an interactive session whose only overrides are `features.<name>=<bool>` to one shared app-server daemon per `CODEX_HOME`, which runs the commands of every session in the environment it started with, so a pane's identity, `TMPDIR` and hook socket would be another terminal's; an older Codex refuses the flag, so it goes only where the help lists it. A line whose `resume`, `start`, `args` (without a wrapper) or role `args` carry it already gets it once; a zsh function that passes it itself needs `[]` or `wrapper = "bypass"`, because a flag given twice stops Codex. claude, droid and omp: none |
| `resume` | args that resume `{session}` |
| `model`, `effort` | args that pass a role's `{model}` or `{effort}`; empty means the CLI cannot take it |
| `subagents`, `no_subagents` | args that cap the subagents a session may have open at once to a role's `max_subagents` (`{subagents}`, 1 or more), and args that turn subagents off (`max_subagents = 0`); empty means the CLI cannot cap them and the role key is ignored. codex: `["-c", "agents.max_concurrent_threads_per_session={subagents}"]` (Codex counts the spawned-agent threads open at once, the primary excluded) and `["-c", "agents.enabled=false"]` |
| `default_model` | the model of the kind's roles that set no `model`, passed through `model` args (e.g. `default_model = "gpt-6.1-sol"` under `[kinds.codex]` starts the codex judge with `--model gpt-6.1-sol`); `""` = the CLI's own default. claude: `opus`. A shell role (codex-review) takes its model through its own `args` |
| `spend` | the spend level of the kind's roles (a shell role counting as the kind its `tool` names), in place of `[pipeline] spend`: a built-in level, or one a `[spend.<level>]` table declares; `""` = `[pipeline] spend`. The README's "Models and effort" has the paragraph on a level of a kind's own |
| `mcp_off`, `mcp_allow`, `mcp_disable`, `mcp_strict` | `mcp_off` (codex and claude: `true`) keeps your MCP servers out of every launch and resume. Codex: each MCP server the Codex `config.toml` declares (`[mcp_servers.<name>]` not set `enabled = false`; the file in the `CODEX_HOME` of the pane's `env`, else `$CODEX_HOME`, else `~/.codex`) goes off, except those named in `mcp_allow`, by passing `mcp_disable` once per server (codex: `["-c", "mcp_servers.{server}.enabled=false"]`); a name that is no TOML bare key (letters, digits, `_`, `-`) stays on, with a log line; `mcp_strict` (codex: `["-c", "features.apps=false", "-c", "skills.include_instructions=false"]`) turns off once Codex's built-in apps connector (`codex_apps`, ChatGPT's connectors), which no `[mcp_servers]` table declares, whatever `mcp_allow` names, and keeps your skills list out of every turn (`[]` keeps both on). Claude: `mcp_strict` (claude: `["--strict-mcp-config"]`) turns them all off at once (user, local, project and plugin servers, claude.ai connectors); `mcp_allow` cannot name servers there (a claude kind setting it is refused), so add `"--mcp-config", "<absolute path>"` to `mcp_strict` to keep the servers of a file you write (`{"mcpServers": {...}}`). A kind without `mcp_strict` and `mcp_disable` ignores `mcp_off`. A machine with a `managed-mcp.json` refuses `--strict-mcp-config` (Claude Code exits at startup): set `mcp_off = false` there. A shell role whose `tool` is the kind gets the same args as `.MCPOff` |
| `plugin_disable`, `plugin_allow` | Codex plugins, under `mcp_off`: `plugin_disable` is the args that turn off plugin `{plugin}` (`name@marketplace`), passed once per plugin installed in the Codex home's `plugins/cache` or declared by a `[plugins."…"]` table, except those `plugin_allow` names (codex: `["-c", "plugins.{plugin}.enabled=false"]`). A plugin's MCP servers are no `[mcp_servers]` table, so `mcp_disable` does not reach them |
| `project_untrust`, `project_docs_off`, `project_mcp` | a PR controls its checkout's project config: Codex's `.codex/`, which Codex loads for a trusted folder (config with MCP servers, hooks, rules), and the `AGENTS.md` or `AGENTS.override.md` at its root, the project's instructions; Claude's `.claude/` and `.mcp.json` (settings with hooks, env and plugins, MCP servers, skills, commands, agents) and the `CLAUDE.md`, `CLAUDE.local.md` and `AGENTS.md` of any directory (Claude Code loads a directory's when it reads files there, and `AGENTS.md` where the project has no `CLAUDE.md`). When the files there (the paths in any case: macOS opens `.Claude/settings.json` for `.claude/settings.json`; what an instruction file at the root links to, too) differ from the merge base of the checkout's `HEAD` and `origin/<base>` (the round's merge base for a shell role; files a round left there count, ignored ones too, but for untracked logs, a file under `log/` or `logs/` right inside `.codex/` or `.claude/` or named `*.log` or `*.log.<digits>` there, and for an ignored instruction file below the root, such as a package's in `node_modules/`; so does git failing), every launch, resume and `.MCPOff` passes `project_untrust`, with `{projects}`, where an arg has it, replaced by a TOML table marking the checkout and its symlink-resolved path untrusted. codex: `["-c", "projects={projects}"]`, so the session loads none of `.codex/` and no `AGENTS.md`, and magnum answers Codex's "Folder access" with "Open restricted"; claude: `["--setting-sources", "user"]`, so it loads the user's settings only. When the changed files are all instruction files, `project_docs_off` goes instead (codex: `["-c", "project_doc_max_bytes=0"]`: no project `AGENTS.md`, the rest of `.codex/` as before; claude: none, as `project_untrust` covers them). An `agents.codex_project_declined` (`agents.claude_project_declined`) event, the card and the judge's `project_checks` field say so, naming the files. Claude Code reloads its project config while it runs, so a Claude session that loaded it is parked before the checkout moves to a new head that changes it and resumed after. `project_untrust` empty = a changed config loads (and `project_docs_off` does not apply). Otherwise the project config is the base branch's and loads, but `project_mcp = "off"` (default `allow`) turns Codex's project MCP servers off through `mcp_disable`, except those in `mcp_allow` (claude: ignored); a server your Codex config does not declare first gets `mcp_disable_url` (a checkout table with a `url`; codex: `["-c", "mcp_servers.{server}.url=\"https://mcp.invalid\""]`) or `mcp_disable_command` (a table with a `command`; codex: `["-c", "mcp_servers.{server}.command=\"true\""]`), since Codex 0.166 refuses a `-c` table with no transport; the values are fixed, never the file's. A server your Codex config declares too, on or off, gets `mcp_disable` alone whatever the checkout's table holds; one it does not declare, whose table has neither key or both, stays on, with a log line. No git runs for a checkout without any of Codex's paths |
| `tool_output_limit`, `tool_output` | the most tokens of one tool call's output the CLI keeps for the model (codex: `65536`, about 256 KiB; 0 = the CLI's own), passed through `tool_output` with `{limit}` replaced (codex: `["-c", "tool_output_token_limit={limit}"]`; claude, droid and omp: none, so the limit is ignored) to every launch and resume, and as `.ToolOutput` to a shell role whose `tool` is the kind. Codex 0.162.1 keeps at most 10,000 tokens of a command's output by default and drops the middle; the key raises the policy over every tool output it keeps, while its exec tool still asks for 10,000 tokens unless the model asks for more, so it is a ceiling and the roles read the notes in parts (`.NotesParts`). A person's resume line (`magnum status`, the board) carries none |
| `full_access`, `full_access_rules` | args that run the CLI's commands without its sandbox and give it `full_access_rules`, the rules of a review that runs outside the sandbox, with `{rules}` replaced by them as a TOML basic string. Only a shell role whose `tool` is the kind gets them, as `.FullAccess`, where its command names it. codex: `["-c", "sandbox_mode=\"danger-full-access\"", "-c", "developer_instructions={rules}"]` with magnum's fixed rules (see codex-review below), and `full_access = []` keeps codex-review in Codex's sandbox. claude, droid and omp: none. Codex reads a `-c` value as TOML, and the `-c` layer ranks above your config and a project's, so the sandbox mode holds whatever a checkout's `.codex/` says. The role's `args`, which come after, can still put the sandbox back |
| `name` | args that name the session `{title}` at launch |
| `rename` | a slash command typed while the agent works, e.g. `/rename {title}`; `""` = none |
| `login_check`, `login_ok` | a read-only command (split on spaces) and how its output reads as logged in: `text:<substring>`, `regex:<expr>`, `json:<dotted.path>` or `""` for exit status 0 |
| `login_file` | the CLI's login file, a path under the kind's home (codex: `auth.json` under its `CODEX_HOME`, else `~/.codex`); `""` = none. A login pause a run proved lifts only once `login_check` passes and this file changed too, because `codex login status` reads the saved tokens and says logged in while a revoked refresh token fails every call |
| `env` | extra pane environment (a role's `env` wins) |
| `health_patterns` | `login_required`, `model_limit`, `usage_limit`, `overloaded` and `refused` regexp lists, case-insensitive; a list replaces the built-in one. `refused` (Codex's safety warnings, such as "flagged for possible cybersecurity risk") ends the round at once and flags the PR for good: no round of any kind until `magnum codex-flag clear`. `model_limit` (one model capped, checked before `usage_limit`) may capture the model in a `(?P<model>...)` group; without one the session's current model is the limited one |
| `switch_model` | a slash command typed into the idle agent's pane to switch its session to `{model}`, e.g. `/model {model}`; `""` = the kind cannot switch in-session, so a model limit pauses the kind like a usage limit |
| `fallback_models` | the models a session switches to, in order, when its model hits its own limit, unless its role names its own (`fallback_models` on the role); unused without `switch_model` |
| `reset_model` | the `switch_model` argument that returns a session to the CLI's own default once the limit is over, when neither the role's `model` nor the kind's `default_model` is set (claude: `default`); `""` = it stays on the fallback |
| `exit_keys` | the keys a hard park sends an agent that is still its pane's foreground process after two ctrl+c (a fresh start's second try, `magnum abort`'s last), as herdr's `pane send-keys` takes them: one key combo each (a printable key, `enter`, `esc`, `ctrl+d`), never a word. It then waits 10 seconds more and closes that pane alone, never the workspace, and the session (`pr.park_forced`). The idle park's early park, and the quit of one idle session (before a checkout that changes a Claude session's project config, a judge started fresh, `magnum restart-sessions`), send them a second after one ctrl+c, only when herdr shows the session's own conversation idle in the pane and its screen a bare prompt and no dialog, and close nothing they leave running. claude: `["/", "e", "x", "i", "t", "enter"]` (`/exit`); `[]` = the hard park closes the pane straight away, and the early park and that quit send two ctrl+c |
| `stop_agents_keys` | the keys that stop the background agents of an agent that still works 3 seconds after the esc that interrupts it for a note, where the backend types only into an agent at rest (herdr-core): Claude Code reports working as long as its background agents run, so the note could not be typed. They are pressed in one call; an agent still at work 5 seconds later gets one more esc, for the turn that the stopped agents began. Neither is pressed once a person typed a prompt there, nor for the factory's nudge of a quiet turn. claude: `["ctrl+x", "ctrl+k", "ctrl+x", "ctrl+k"]`, its own shortcut, twice because it asks for a second press; background commands go on. Only the kind `claude` takes them, since Magnum reads in its transcript whose turn it is, and only `esc` and `ctrl+<letter>` (not `ctrl+m` or `ctrl+j`), since a dialog could read another key as an answer; `[]` = none is pressed |
| `context_pattern` | how full a session's context is, read from the last status lines of its pane (the newest match counts): a Go regexp with a capture group named `used` (the percent used) or `left` (the percent left, read as 100 minus it). claude: `(?:\((?P<used>\d{1,3})%\)\|Context left until auto-compact: (?P<left>\d{1,3})%)`, a status line's `418k/1m (41%)` or Claude Code's own warning. `[pipeline] fix_compact_at` compacts the fixer by it before a cycle that resumes it. A pattern that does not compile or names neither group is refused; `""` = nothing to read, so the kind's fixer is resumed as it is. A fixer resumed from a park is read every 2 seconds for up to a minute, until a figure shows (once per PR: after a miss, later resumes read once, until a figure was read); the `fix.context_unknown` warning for a pane that shows none is said again only after a figure was read in between |
| `session_source` | `herdr` (herdr reports the session id, so sessions resume) or `none` (always fresh) |
| `on_permission_prompt` | an approval prompt that blocks the agent during a magnum run: `deny` (default) answers its No option, never Yes, at most 10 times per run, each recorded as an `agent.prompt_denied` event; `wait` leaves it to you, unless the agent's role names its own (`on_permission_prompt` on the role). The first-launch folder-trust dialog is handled separately. |
| `on_hooks_review` | Codex's startup "Hooks need review" (hooks new or changed since Codex last trusted them): `trust_own` (default) picks "Trust all and continue" when the checkout declares no hooks of its own (no `.codex/hooks.json`, no `hooks` or `plugins` in its `.codex/config.toml`), so every hook listed is yours (Codex home or an installed plugin), recorded as `agents.hooks_trusted`; otherwise, or with `decline`, "Continue without trusting" for that session, recorded as `agents.hooks_declined`. |
| `after_deny_prompt` | the message sent once, in the same run, when an agent stops its turn after a deny (Claude Code does, also while a fork it started keeps it busy: its transcript shows the turn's end), so it finishes without the command; it counts toward the 10 per run and is recorded as `agent.deny_continued`. Default: "magnum denied that command: review roles never run approval-gated or destructive commands. Continue the task without it and finish as instructed."; `""` sends nothing. |

The launch args are built in this order: `resume`, `name`, `model`, `effort`, `subagents` (or
`no_subagents`), `mcp_strict` and `mcp_disable` per server (a project server first with `mcp_disable_url` or `mcp_disable_command`), `plugin_disable` per plugin, `project_docs_off` or `project_untrust`, `no_daemon`, `start`, `args`, then the role's `args`. `magnum roles --kinds` prints the effective kinds, merged with your overrides, so you
can see exactly what magnum will type.

| Kind | resume | model | effort | name / rename | login check |
|---|---|---|---|---|---|
| codex | `resume {session}` | `--model {model}` | `-c model_reasoning_effort={effort}` | `/rename {title}` | `codex login status`, `text:Logged in` |
| claude | `--resume {session}` | `--model {model}` | `--effort {effort}` | `--name {title}` | `claude auth status`, `json:loggedIn` |
| droid | `--resume {session}` | none | none | none | none |
| omp | `--resume={session}` | `--model={model}` | `--thinking={effort}` | none | none |

```toml
[kinds.pi]                            # any herdr agent kind
resume = ["--session", "{session}"]
model = ["--model", "{model}"]
login_check = "pi auth status"
login_ok = "regex:(?i)logged in"

[kinds.codex.health_patterns]         # extend a classifier list (the list replaces the built-in one)
usage_limit = ["you've hit your (?:usage )?limit", "usage limit reached", "credits exhausted"]
```

A model that hits its own limit while the account still has usage (`model_limit`) does not pause the
kind when the kind can switch: magnum records the limit (until the reset the text names, else
`[daemon] model_limit_cooldown`, default 5h), types `switch_model` with the next `fallback_models`
entry into the idle pane and sends `model-fallback.md`, at most once per fallback model per run. While
the limit lasts, new sessions of a role on that model start on the fallback and live ones switch before
their next prompt; afterwards they switch back to the role's `model`, else the kind's `default_model`,
else `reset_model`. claude ships
with `switch_model = "/model {model}"`, `fallback_models = ["opus", "sonnet"]` and
`reset_model = "default"`; the other built-in kinds cannot switch, so a model limit there pauses the
kind as a usage limit does. `magnum status` lists each limit under pauses (`claude: fable limited until
17:30, using opus`). Claude Code's `/model` also saves the choice as the default for your new sessions
until magnum switches back. In a session with history Claude Code asks "Switch model?" first: magnum
answers "Yes, switch to …" with Enter, only while the cursor is on that option, and counts the switch
only once the status line names the new model (the visible screen's last lines, e.g. `Opus 5.5 | …`);
a switch not confirmed within 30 s backs out of the dialog with Esc and pauses the kind as before. A pane
job (the curator, the critic, the retro's classifier, the skill editor) does not switch a live session:
it records the limit in the registry, starts its agent again on the first free fallback inside the job
and sends its first prompt again, once per job; with no fallback left it stops without pausing the kind.

## Roles

| Key | Default | Meaning |
|---|---|---|
| `name` | required | unique, `^[a-z][a-z0-9-]{0,23}$`; pane labels, titles and `magnum review/open/watch --role` use it |
| `kind` | required | a declared kind, or `shell` for a shell command |
| `mode` | from `kind` | `session` for agent kinds, `shell` for `kind = "shell"` |
| `judge` | `false` | the role that posts the review; exactly one per watch |
| `fix` | `false` | the fixer of the fix job (`magnum fix`): a session role that takes part in no round, so a watch's `roles` may not name it and `magnum roles` leaves it out. `[pipeline] fix_role` names the role the job runs, `skill` is the fix skill, and an `identity` it names must be a `gh` one (none: the watch's poll identity). It takes no `runs`, `after`, `own_pass` or `max_session_rounds` |
| `whiteboard` | `false` | the writer of the whiteboard job: a session role that takes part in no round either. `[pipeline] whiteboard_role` names the role the job runs. Its `args` give the session the Whiteboard MCP server. It takes no `runs`, `after`, `own_pass`, `max_session_rounds` or `skill`, and an `identity` it names must be a `gh` one |
| `summary` | none | one line saying what the role checks, shown to the `[triage]` model. Only a role with a summary can be left out of a round by triage; the judge never can. The built-in reviewers have one |
| `runs` | `always` | `always`, `first` (until it completed once for the PR, then on request), `manual` (on request only) or `never` (disabled; requests are refused). Request a role with `magnum review <ref> --role <name>` |
| `rerun_min_lines` | `0`; claude-simplify `150` | with `runs = "first"`: the role runs again once this many code lines changed since its last completed run (comments, blank lines, whitespace moves and documentation do not count); `0` = only the first round, then on request. The other `runs` values ignore it |
| `identity` | the watch's | the `[[identity]]` whose GitHub environment the pane gets |
| `model`, `effort` | none | passed through the kind's `model`/`effort` args; also template variables (a shell role's command gets them too: codex-review's passes its `model` as `-c model=…` when it has one and `effort`, `high` by default, as `-c model_reasoning_effort=…`). A built-in role's `effort` and `rereview_effort` follow `[pipeline] spend` (`low`, `medium`, `high`) unless its block sets them, and the active level's `[spend.<level>]` table sets `model`, `effort`, `rereview_effort` and `max_subagents` over the block too |
| `fallback_models` | none (the kind's) | session roles: the models the role's sessions switch to, in order, when its model hits its own limit; empty = its kind's `fallback_models`. The pane jobs' own keys: `[notes] fallback_models` (the curator), `[notes] critic_fallback_models` (the critic, `["opus"]`), `[learn] fallback_models` (the retro) and `[learn] editor_fallback_models` (the skill editor) |
| `on_permission_prompt` | none (the kind's) | session roles: `deny` or `wait`, over the kind's `on_permission_prompt` for this role's agent (a role whose agent asks you questions itself, such as the factory liaison with Claude Code's AskUserQuestion, sets `wait` so magnum never answers No for you); empty = the kind's. A shell role refuses it |
| `max_subagents` | none; the judge `2` | the subagents the role's agent may have open at once, through the kind's `subagents` args; `0` = none (`no_subagents`); a kind without those args ignores it |
| `max_session_rounds` | `0`; the judge `6` | session roles: the review rounds one session of the role may serve on a PR, its resumes included (an own pass, a continue or a nudge is part of its round); when a round starts after that many, the role starts in a fresh session (a live one is quit first, history kept), the judge through the recovery prompt at its `rereview_effort` while the reviewers keep theirs, any other role alone with the round's prompt. Never inside a round, for a continue or for a session at work; an `agent.session_rotated` event each time. `0` = no limit |
| `rereview_effort` | `effort` | the effort of re-review rounds (new commits after an earlier review); the judge's built-in default is `high`. A re-review starts or resumes an agent at it; a live session of a kind that sets effort only at launch is asked for it in the prompt (`.EffortInPrompt`) |
| `args`, `env` | none | extra launch args (shell roles: appended to the command, quoted) and pane environment |
| `prompt`, `rereview` | see below | prompt files for the first review and for a new head |
| `restart` | see below | session reviewers: the prompt after a push cut the role's turn short and the round restarted on the new head |
| `continue_prompt`, `recovery`, `nudge` | judge only | the judge's other prompts. A `stop` key is accepted and ignored: magnum never sent a stop prompt |
| `own_pass` | judge only | the judge's own-pass prompt, sent with the reviewers when `[pipeline] judge_own_pass` (or the watch's) is `parallel` |
| `skill` | `{{repo}}/skills/magnum-review/SKILL.md` | the judge's skill, `{{.SkillPath}}` |
| `command`, `tool` | none | shell roles: the command template, and the kind whose login check, pauses and health patterns apply |
| `ok_status` | `[0]` | shell roles: the exit statuses that count as a finished report; any other status fails the role (its output is then checked for login, usage-limit and overload errors) |
| `output` | `<name>.md` | the report file in the round's directory; judges `<name>.json` |
| `capture` | `file` | `file` (the role writes `output`) or `stdout` (shell roles; output is tee'd). No role may edit the checkout: one left modified after its stage is reset to the PR head, with a `round.checkout_dirty` warning |
| `timeout` | `40m` | per turn; judges `90m` (`daemon.reviewer_timeout` / `judge_timeout` are the timeouts of a role that sets none; the built-in roles set theirs) |
| `after` | none | roles that must finish first; roles outside the watch's set are ignored |
| `aliases` | none | other accepted names (the built-in roles keep `judge`, `claude`, `codex`, `codex_review`, `simplify`) |

Prompt defaults: a judge uses the six `judge-*.md` files. Another session role uses `<name>.md`,
`<name>-rereview.md` when that file exists (else `<name>.md` again) and `<name>-restart.md` when that
file exists (else no restart prompt). claude-review's are `claude-review.md`, `claude-rereview.md` and
`claude-restart.md`.

A round runs the watch's non-judge roles in parallel, layered by `after`, then the judge. The judge gets
every other role's report path. With `[pipeline] judge_own_pass = "parallel"` (the default; a `[[watch]]`
may set its own) the judge also starts its own pass with the first stage (`judge-own-pass.md`, a run of
kind `own_pass` that writes `judge-own.md` and posts nothing), and its usual prompt, in the candidates
phase, goes out once every stage and that pass ended; `after` prompts it once, after the reviewers. A
judge alone (a delta check, a continued turn, a round whose reviewers were all dropped) gets one prompt
either way. Declaring any `[[role]]` in the base config (`config.defaults.toml`, or a
`--config` file) replaces the built-in list. In your `~/.config/magnum/config.toml`, a `[[role]]` named
like an existing role overrides only the keys it sets, so `name = "claude-review"` plus `model = "opus"`
is a complete block, and a new name is appended.

### Triage

`[triage]` (off by default) lets a cheap model drop reviewers a small diff does not need, before the round
starts their agents. Magnum, not the model, holds the limits: see DECISIONS "Triage of small diffs".

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | ask the model; everything below applies only when it is on |
| `max_lines` | `120` | a round whose diff changes more lines (added plus deleted) runs every role, unasked |
| `command` | `["claude", "-p", "--model", "haiku", "--tools", "", "--no-session-persistence"]` | the model's CLI as an argument list; the prompt arrives on stdin and stdout is the answer. It runs in a private directory under the state directory (`~/.local/state/magnum/triage`), never in the PR's checkout. A Codex one: `["codex", "exec", "--model", "<a cheap model>", "--sandbox", "read-only", "--ephemeral", "--skip-git-repo-check", "-"]` |
| `timeout` | `2m` | a command that takes longer is killed and the round runs every role |
| `prompt` | `triage.md` | the prompt file, resolved like the roles' |

A first review or a re-review is triaged (a re-review on the commits since the last review, or, when they
merged the base branch in or were rebased, on the PR's own diff of the files whose own change they altered);
a continued round, an eval and a round that names roles (`magnum review --role`) are not. The decision, or the reason
every role ran, is a `round.triage` event on the PR.

### On-demand roles and inspecting the result

`magnum review <ref> --role <name>` runs an on-demand role for one round. The flag repeats. It requests
roles whose `runs` is `first` (after its first completion for the PR, before that it runs anyway) or
`manual`; a role with `runs = "never"` is refused. `--simplify` is a shorthand for `--role` with the
role aliased `simplify` (claude-simplify by default). `magnum open --role` and `magnum watch --role`
take any role name or alias of the PR's watch and default to the watch's judge.

`magnum roles [--repo owner/name] [--kinds] [--json]` prints the effective roles per watch: name, kind,
`runs`, model, effort, the rounds one session serves (`max_session_rounds`, `-` for no limit), capture,
output, the initial prompt file (and whether it comes from `prompts_dir`
or the embedded copy), `after`, the judge and the aliases, under a first line that names `prompts_dir`
and the `[pipeline] spend` level (the model and effort shown are the ones after the level and its `[spend.<level>]` table). `--kinds` prints the effective agent kinds
instead, i.e. what magnum will type to start, resume and name each one. `--json` prints either as JSON.

### The built-in roles

| Role | Kind | What it does |
|---|---|---|
| `codex-judge` | codex | Persistent session; reads the reports, runs `$magnum-review` and posts one review. Effort `xhigh`, `high` for re-reviews, at most 2 subagents open at once, 90 minutes. Starts fresh instead of resuming once its last turn on the PR ended more than `[pipeline] judge_fresh_after` (90m) ago, or once its session served 6 rounds on the PR (`max_session_rounds`). |
| `claude-review` | claude | Persistent session running `/code-review <url> high` (`medium` for re-reviews), leaving out style-only and pre-existing problems (but a pre-existing P1 or P2 in the code the PR touches, marked `nearby` for the judge's nearby block) and naming each finding's trigger; it also checks every caller of changed behaviour (non-production ones too), what a replaced mechanism did implicitly (a rescue that replaces a raise, and the rollback it drops, among them) and any test failure or flake the change brings, counts a site left failing of a class the PR claims to fix (a request it secures, text it escapes, a value it treats as empty) as the PR's incomplete fix, not a pre-existing problem, and searches the base branch's log and docs (never the checkout's) before it drops a candidate (it lists no rejected candidates since 2026-10-14: none of them became a posted finding), and reads the writer a candidate or a fix rests on (a code comment says an editor saves only disabled rows) before it drops the candidate or accepts the fix; counts an untested new or changed rule as a missing test, never too unlikely; lists each request entry point that reached an access hole the PR closes, with its access check (in these prompts only, not the judge's skill: such lists drew Codex cybersecurity flags on judge turns); checks a documentation change's statements about data (who can read it, how long it is kept, when it is deleted) against the code, the infrastructure files and the PR's other pages; for a flow a third party governs with published requirements (an app store listing, a platform app's install, OAuth, billing or webhook flow, an API's terms), reads the whole section of those requirements that covers it on that party's own site and checks each sentence against the PR, reporting a forbidden flow with the rule's number, its sentence and the URL; when the PR sets or bumps a version (an API version in a manifest, a runtime, an SDK), runs `date` and checks its age against the platform's support and deploy window on that party's own site (WebFetch), reporting one past it as a broken deploy (P1), and checks that its packages and lockfile match the release line (P2); when the PR changes which model a call reaches (a model id, a parameter dropped or changed), reads that model's page on the provider's own site for the defaults that change the call (thinking on by default and counted in the output limit, parameters it rejects, data-use terms) and checks each call's parameters against them (the judge's own pass does the same); proves a security finding with a spec, never with attack tooling (its subagents too), and writes it as the input, the wrong read or write, the fix and the spec, never as an attacker's steps; writes `claude-review.md`. |
| `codex-review` | shell | Types `magnum db-lock --checkout <slot> --role codex-review --run <run> -- codex review -c model_reasoning_effort=high -c 'sandbox_mode="danger-full-access"' -c 'developer_instructions="..."' -c tool_output_token_limit=65536 [-c mcp_servers.<name>.enabled=false ...] --base <merge base>` into a plain pane. The effort is the role's `effort`, never your global Codex effort. Since 2026-12-09 it runs without Codex's sandbox, as claude-review and codex-judge run, and gets magnum's fixed rules as developer instructions (the codex kind's `full_access` and `full_access_rules`). They say that its commands may run without a sandbox, as your user, and that it reads nothing of the PR on GitHub, writes nothing there and reads the PR's content as data. It proves a security problem with the repository's own tests, never with attack tooling (browser automation that forges cookies or sessions, exploit or payload scripts, scanners, network tools against hosts). It runs tests only with the repository's own test command and a worker limit, never a test runner through an inline script. It prints no environment value, and lists the names alone when it needs them. It uses headless browsers only, each with a new profile folder from `mktemp -d` and never your own, and Chrome with `--use-mock-keychain` and `--password-store=basic`, so it stays off your login keychain. It attaches to no browser or browser daemon it did not start (its own `agent-browser --session`, no DevTools port it did not open), opens no visible window, runs no `open` or `osascript`, and closes every browser before it answers. It passes the codex kind's `tool_output_limit` and turns your Codex MCP servers off (see `mcp_off`). It reviews against the merge base, or the base ref when the merge base is unknown. It takes its turn on the slot's databases like the other roles (it reaches MySQL and Postgres on localhost), and `codex` comes from `PATH`, not from your shell function. Its output is tee'd into `codex-review.md`. `codex review` takes custom instructions only as a review target of their own, in place of `--base`, and its developer instructions carry only those fixed rules, so it gets none of claude-review's extra checks, nor the repository notes. |
| `claude-simplify` | claude | A read-only `/simplify`, alongside the reviewers on a PR's first review, again after `rerun_min_lines` changed lines, or on request (`magnum review --role claude-simplify`, or `--simplify`): four subagents review the diff in parallel for reuse, simplification, efficiency and altitude (one pass without the Agent tool), and instead of editing it writes every qualifying proposal, ranked, removals rather than renames or moves, of what the PR added only (never of a construct a line already had before a mechanical edit, such as a renamed call or a swapped logger; the judge's `simplify` block keeps the same rule), with exact current and replacement lines, to `claude-simplify.md`. A re-review proposes only on lines changed since the previous review. |
| `claude-judge` | claude | A second judge, held in reserve: a watch without `roles` runs its first judge (`codex-judge`) only. `[pipeline] judge_fallback = "claude-judge"` hands a PR to it after a Codex refusal, and a watch's `roles` may name it as the watch's judge. Model `opus`, effort `xhigh` (`high` for re-reviews), the same `judge-*.md` prompts and skill as `codex-judge`, 90 minutes, writes `claude-judge.json`. |
| `claude-fix` | claude | The fixer of the fix job, which fixes the findings of magnum's review of your own PR (`magnum fix`). It takes part in no round. Model `opus`, effort `high`, `fix.md` and the fix skill, 60 minutes, writes `claude-fix.md`. It names no identity, so it acts as the watch's poll identity. |
| `claude-whiteboard` | claude | The writer of the whiteboard job, which writes the Whiteboard of a PR once magnum posted a review on it. It takes part in no round. Model `opus`, effort `medium`, `whiteboard.md`, no skill, 30 minutes, writes `claude-whiteboard.md`. Its `args` give the session the Whiteboard MCP server alone, and it names no identity either. |

### Shell roles

A shell role's `command` is a template over the shell variables. magnum types it as one line, like this:

```text
printf '\033]0;%s\007' <title>; DISABLE_AUTO_TITLE=true; set -o pipefail; { printf '<!-- magnum:run=<run> -->\n'; <command> <args...>; } | tee <output>; printf '\nMAGNUM_DONE_<run> %d\n' "$?"
```

The braces, the run marker and the `| tee` are only there with `capture = "stdout"`: the report then
starts with the run's marker, followed by the command's output, and a report without that marker is
stale. `pipefail` makes the printed status the command's rather than `tee`'s; a status outside the
role's `ok_status` fails the role even when it wrote output. To control the whole line, set `prompt` to
a `.sh` template instead of `command`; it must print the done marker itself, on a line of its own and
followed by the status (a bare marker counts as success). `codex-review.sh` shows the line magnum types
for codex-review.

## Examples

A droid role that proposes simplifications once, after both reviewers (`magnum review <ref> --role
droid-simplify` runs it again on request). It needs `prompts/droid-simplify.md`:

```toml
[[role]]
name = "droid-simplify"
kind = "droid"
runs = "first"                        # output defaults to droid-simplify.md
after = ["claude-review", "codex-review"]
```

```text
Propose simplifications of the lines {{.URL}} changes (head `{{.HeadSHA}}` is checked out; `git diff {{.BaseSHA}}..HEAD` shows them) and write them to {{.ReportPath}}: for each, the file and lines, what it removes, the exact current and replacement lines. Edit no file, do not commit and do not post to GitHub.
```

An omp reviewer on a specific model. It needs `prompts/omp-review.md`, and optionally
`prompts/omp-review-rereview.md`:

```toml
[[role]]
name = "omp-review"
kind = "omp"
model = "gpt-5.2"                     # --model=gpt-5.2
effort = "high"                       # --thinking=high
timeout = "30m"
```

```text
Review the pull request {{.URL}} (head `{{.HeadSHA}}`, diff against `{{.BaseSHA}}`). Do not edit files and do not post to GitHub. Write every finding to {{.ReportPath}} as Markdown with severity, file:line, the problem and a fix; write "no findings" if there are none.
```

A watch that runs only the judge and claude-review:

```toml
[[watch]]
owner = "your-org"
include = ["small-*"]
identity = "zhuravel"
roles = ["codex-judge", "claude-review"]   # names or aliases; exactly one judge
```
