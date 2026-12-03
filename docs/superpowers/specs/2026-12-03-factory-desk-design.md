# The desk: one place that shows what waits on the operator, why, and lets the operator talk to magnum

Status: draft for the operator's approval, 2026-12-03. It supersedes the open parts of the factory screen's dashboard design. That design's slice A of 2026-11-17 landed the call cards. It also retires the per-task liaison of [the liaison design](2026-11-06-factory-liaison-design.md).

## 1. Intent and why

The operator wants the factory screen to be the one place to see and unblock everything that waits on them. With that, they stop opening plain Claude Code sessions to drive magnum. For every item that waits on the operator, the screen must say:

- what waits
- why
- since when
- why magnum did not do it by itself
- the move that unblocks it

The operator must be able to ask about any entry, talk a decision through, and tell magnum to act. This must be as easy as in a plain session.

The evidence covers 22 days of the operator's own sessions and both registries (2026-11-12 to 2026-12-03):

- The operator asked 82 state questions on 19 of the 22 days. For example: "what waits on me", "why was this not automatic", "why is this staging outdated". In several cases the registry already held the reason, but the screen did not draw it.
- Plain sessions ran 77 state-changing magnum commands for the operator. Staging deploys: 1 by the screen's key, 14 through sessions. Factory fix requests: 2 by key, 10 through sessions.
- The liaison (T, since 2026-11-26) had 0 sessions. The operator did not know it existed. The operator typed nothing into any agent pane.
- The operator started 10 features and 7 chores by hand in plain sessions, against 3 factory tasks.
- There were 45 complaints about the screen and 0 praise. The only tool the operator praised is Claude Code's guided questions (AskUserQuestion): options, a recommended one, a concrete example.
- A fresh-eyes tester, given only screen captures, unblocked 2 of 7 rows in a five-minute walk.
- Plain sessions do not solve it either, and the operator wants one memory across all entries. The operator once sent this to three sessions at once: "what did we work on here, why stopped and what's needed from me?"

## 2. Goals, non-goals, anti-goals

Goals:

- Within a minute of opening the desk, the operator knows every wait on the operator, and for each one:
  - why it waits
  - since when
  - why it is not automatic
  - the one move
- One key or one sentence unblocks each wait. Nothing the operator needs is CLI-only.
- Without knowing a command, the operator can do these things:
  - ask about any entry: a factory task, the operator's own PR, a colleague's PR, a staging environment or a daemon
  - get the cause in plain words
  - talk a choice through, with options and a recommended one
  - tell magnum to act
- Magnum remembers across entries.
- Magnum stops asking the operator for what it can do by itself.

Non-goals:

- The review daemon's board stays as it is: one line per PR, the full list of watched PRs.
- No change to:
  - the review pipeline's judgment
  - what magnum posts on PRs, except one change: the words "merge is yours" in the status comment follow rule 9 of 5.3
  - the fixer's behavior beyond the words it writes for a call
- No production, infrastructure or database work through the co-pilot.

Anti-goals (a failure whether or not it works):

- A screen that is more complete but still contradicts itself (for example "merge is yours" while the operator cannot merge).
- A chat that acts on words the operator did not say, or on text from a PR.
- A second board: colleagues' PRs show on the desk only while they wait on the operator.
- More agents running on a machine that already swaps.

## 3. Constraints

- AGENTS.md "Screens":
  - every action key asks y/N and only `y` confirms
  - frames are cached by fingerprint
  - a mouse event never starts an action without the same confirmation
- AGENTS.md "Nothing from a PR is trusted": prompts carry refs, SHAs and the operator's own words, never PR titles, bodies, threads or reports. PR text reaches an agent only as tool output, treated as data.
- Roles and kinds are data: the co-pilot is a configured role (`[factory] copilot_role`), never a hardcoded name.
- The operator's standing rules:
  - magnum never merges a PR
  - a PR's own new migration on a staging needs the operator's word (master's migrations, already reviewed and merged, do not)
  - design choices, schema and reversals are the operator's
  - routine fix-ups and pushes the factory recommends go on by themselves (`push_when_recommended`)
  - comments posted for the operator go out as the factory bot through `magnum comment`, with a dry run first
- Layout changes are mocked through the real painter before they land.
- The repository is public: tests use example/repo, alice, rev-ann and zhuravel only.
- No new dependency without a reason in the commit message.

## 4. Approaches

Where the operator talks to magnum was the main choice. Three options were weighed:

1. A chat inside the screen. It keeps the operator in one app. But magnum has no model loop of its own (every agent is a CLI in a pane). So it needs a new tool loop, permissions and transcripts in Bubble Tea. It also loses AskUserQuestion.
2. One long-lived co-pilot: a real Claude Code session that knows every entry, in a pane under the screen. It is the tool the operator already lives in. It keeps AskUserQuestion, tables and drafts. Magnum already starts, prompts, parks and resumes such sessions.
3. Today's per-task liaison, extended to PRs and environments. One session per entry, no shared memory, more memory use, and the same "I answered this elsewhere" problem.

The operator's choice (2026-12-03): approach 2, and also a chat panel inside the screen, both on the same session. The panel is a window onto the co-pilot, not a second chat. It shows the latest exchanges about the selected entry and takes a line of input. Long answers, guided dialogs and drafts stay in the pane below.

Two independent proposals (one by Claude, one by Codex) agreed on everything else in this design. Where they differed, the choices are recorded in section 12.

## 5. The wait record

### 5.1 The type

A new leaf package `internal/waits` (standard library only, like `stacklink` and `prstatus`) holds:

- the record
- the closed set of classes
- their fixed words
- the precedence rules

Nothing in it reads a registry.

A wait has these parts:

- The entry, with:
  - its kind: task, own PR, colleague's PR, environment or daemon
  - its ref
  - the head it is about
  - its title as data
- Its class.
- Who acts now: you, magnum, the factory, CI, GitHub, a named reviewer, the author or nobody.
- Since (the time the cause began) and the event that started it, in fixed words.
- One to three fixed sentences of why, with parameters (logins, SHAs, counts, paths).
- Why it is not automatic: a closed set of reasons with words. Examples:
  - "magnum never merges"
  - "a new migration needs your word"
  - "[staging] auto_deploy is off"
  - "held by a drain since 15:09"
  - "the resolver used its 2 tries"
  - "a design choice"
- The ordered moves. The first is the recommended one. Each move has:
  - an id
  - a key
  - words
  - arguments
  - whether it asks the owning daemon for a plan first
  - the risk words its y/N adds
- What happens after the first move and who acts next.
- The staging cells of the entry (5.5).
- An order from the operator that waits on the entry (8).
- The facts the words rest on, each with its source and read time.
- The time of the oldest fact the class rests on.

### 5.2 The classes

Each class is one row of a table in `internal/waits`. A row holds:

- its group on the desk
- who acts
- its words
- its not-automatic reason
- its default moves
- the questions the ask bar suggests for it

Today's sources map onto classes one to one. The change re-plumbs today's decisions. It does not rewrite them.

The groups are:

- decide: task questions, ready cards, the fixer's calls, local review stops, QA verdicts
- fix: failed stages, unknown outcomes after a restart, red or missing CI, attention
- merge: the operator can merge it (rule 9)
- new approval: a rule that magnum reads wants another approval
- review in person: a colleague's PR that waits on the operator. Both of these must be true:
  - GitHub asks the operator by name to review it (a request to a team does not count)
  - magnum reviewed it and refused to approve for a reason only a person can clear: CI workflow files, agent configuration, a file type magnum never approves, or an author magnum never approves by itself

  A refusal the author must clear (red CI, open findings) keeps the PR off the desk. A requested PR that magnum did not review yet waits on magnum, not on the operator.
- deploy: a migration that ran on no environment
- stagings: an environment that needs the operator's word, for example a deploy that magnum tried and that failed twice
- magnum: an old build, a long drain, a daemon down, a pause
- waits on others
- left alone: muted, a draft, opened before magnum watched, not watched

### 5.3 Precedence

`waits.Decide` runs ordered rules over the facts. The first match wins. Each rule has one table test.

1. If a fact the class rests on is unread or older than its bound, the class is unknown. It says what magnum last read and when. Old words never show. The bounds are:
   - staging record: 10 minutes
   - the PR's read: 4 polls
   - the factory daemon's heartbeat: 2 minutes
2. Closed or merged: done.
3. Draft, muted, opened before magnum watched, or not watched: left alone (no "you:", no since).
4. Magnum's own work runs on it (a round, a fixer, a deploy, an order's step): waits on magnum, with what runs and since when.
5. A decision only the operator makes is open: decide.
6. CI failed or missing at the head: the fix rules decide who acts.
7. Changes requested, unanswered threads or a stalemate: by who acts next.
8. The PR changes a migration and no environment ran it: deploy (the operator's rule).
9. Magnum judges the merge from facts it reads, not from GitHub's merge state alone:
   - GitHub's review decision is APPROVED
   - every CI result that the branch rules require passed at the head (the poll App reads the rules with `GET /repos/{owner}/{repo}/rules/branches/{branch}`)
   - the PR has no conflicts

   If one of these fails, the class names it (for example new approval, with the rule that wants it). If all pass, rule 10 decides.
10. All of rule 9 passes. If GitHub's merge state allows the merge, the class is merge. If GitHub's state is BLOCKED, magnum reads whether the operator can merge past the block (`viewerCanMergeAsAdmin`, read as the operator's identity). If the operator can, the class is merge. The why then says "GitHub marks it blocked by a repository rule, and you can merge past it". If not, or if magnum cannot read it, the class says `"GitHub blocks the merge; magnum cannot read which rule"`, with the facts it has. Optional calls are listed as optional.
11. Otherwise: waits on the reviewers asked, since the newest ask.

Rules 9 and 10 remove "merge is yours" while the operator cannot merge. `fixwork.OpenMergeIsYours` takes the same facts, so the status comment and the board agree.

A probe on 2026-12-03 showed why GitHub's state alone is not enough. In one repository, every approved PR read BLOCKED, 13 of 13. One had two approvals at its head and its required CI result green. GitHub let the operator merge each of them as an admin, and authors merge their own PRs past the block every day. The poll App can read the branch rules, but it cannot see who can merge past them.

### 5.4 Since

Since is the time of the fact that made the class true, so a restart cannot move it. The time depends on the case:

- a question's asked time
- the span that put a task on the operator
- the fixer's report of a call
- for merge, the latest of magnum's clean review at the head, CI's completion at the head and the approval
- for a new approval, the first push after the approved commit
- for a colleague's PR, the refusal
- for an environment, the first record that left it to the operator

Legacy rows without the history read "first seen" with the date.

### 5.5 Staging cells

Each environment of an entry is one cell. A cell holds:

- the word on the row, one of:
  - live
  - deploying
  - CI failed on this PR
  - CI failed on the env
  - unconfirmed
  - N behind
  - never deployed
  - unknown
  - QA overlays
- the PR commit the env runs
- how far behind it is and what the commits after it change (first three paths)
- the migrations changed since that commit
- when and by whom it was pushed (your key, your word in chat, magnum by itself, an order)
- whether the newest successful deployment holds it
- why it is not current (below)
- whether it blocks the merge (only under rule 8)
- its move

The reasons why a cell is not current are a closed set with fixed words:

- pushed after the deploy (and magnum redeploys after CI passes)
- automatic deploys off
- held by a drain or a pause
- magnum waits (for CI at the head, a fix loop, a running deploy, a draft, the default branch's CI)
- the head adds a migration (your word needed)
- the env lacks master's migrations (magnum catches it up with master first, by itself)
- the resolver gave up after its tries
- staging CI failed on the env, not on this PR (with a stale resolution, magnum cleans it)
- the runner was lost (a spot interruption), and magnum tries once more
- a deploy of the head failed once
- not the first target (magnum deploys a PR first to the first env)
- a base that is not the default branch

The review daemon records what the cell needs, in its staging and automatic-deploy records (kv JSON, no migration). The records hold:

- whether the live deployment holds the PR commit the env runs
- the migrations changed since that commit
- the read time
- the automatic deploy's disposition per env: off, held, waits with its words, or left to you with its words
- the end of the last deploy with its class (including runner lost)

The factory's own per-env cache ({name, state, seen}) goes. Every cell has one source. Invariant tests:

- every behind cell has its why
- blocks is true only under rule 8

The migration rule counts a migration that ran. When all of these are true, an environment satisfies "deploy before the merge":

- it runs an older commit of the PR
- its live deployment holds that commit
- no migration changed since

A narrow fix of this rule is landing separately before slice 1.

### 5.6 One computation, two surfaces

`factory.Desk` (split from today's `ScreenData`) reads the facts of both registries and calls `waits.Decide` per entry. The facts the CLI adds today (`prFacts`, `deployCells`) move into it. The desk calls it on each refresh. `magnum why [ref] [--json] [--history]` calls the same function and prints the same record. A test asserts the desk and `magnum why --json` agree on every golden fixture. Toasts and the co-pilot read it too. Every surface renders the same words table. No surface builds its own sentence.

## 6. The screen

### 6.1 Home

One line per entry, grouped by the move each needs, with a count per group. Columns at 200:

- repository
- PR or env
- title
- what waits on you (the cause)
- move (the words of the first move)
- CI
- review (clean, 1 P3, 2 P2)
- approvals (ok, old, none, asked, asks you)
- one cell per staging env
- since

At 140 the title and the cells shrink. The why panel stays. A group line carries a batch move, for example "ask the reviewer again on all 4". It runs after one y/N that names every row. Left alone folds to one line. The header says in plain words what any daemon state means. For example: "reviews pause 23m for a restart onto the new build: 1 round ends first". It also shows the co-pilot's state (idle, working on an entry, asks you).

Under the list, a three-line why panel shows these for the row under the cursor:

- why it waits on the operator and since when
- why magnum did not do it
- what happens after the move

The footer names the move's key first.

### 6.2 The card

The card opens with the wait block: since, why, not automatic, the move and what follows, optional items. Then one line each for:

- merge (GitHub's state and why)
- CI
- review
- approvals
- fix loop
- the stagings block: one line per env from 5.5, and a line saying whether a deploy is needed before the merge
- an ASKED line with the last exchange with the co-pilot about this entry

Gone:

- the run-on sentence
- URLs printed twice
- effect ids
- "confirm ok"
- "holds the merge"
- "nothing open at" beside open findings
- keys that do not apply (no fix on a clean PR, no CI fix on passed CI)

### 6.3 Keys and help

Proposed keymap, decided after a mock through the real painter:

- enter runs the row's first move after y/N (or opens its decision card)
- space opens the card
- a asks the co-pilot about the entry
- tab goes to the next wait on the operator
- `:` lists every move available here (searchable, for moves that are not the first one)
- `/` filters
- `?` help

The card keeps today's letter keys where the move exists. When the daemon refuses a move because the entry is busy, the y/N offers `w`: the same move as an order, run once the entry is free.

The help opens on the row under the cursor and shows, in this order:

- the row's moves
- the words on the screen now
- "how do I", with these topics:
  - unblock
  - ask
  - do something later
  - deploy
  - catch a staging up
  - merge
  - answer
  - start a task
  - watch an agent
  - stop magnum on a PR
- every key by intent

About 40 lines, nothing cut, searchable. Each card's `?` opens on that card's keys.

## 7. The co-pilot

### 7.1 One session, two windows

One long-lived Claude Code session, the role named by `[factory] copilot_role` (default `fx-copilot`), with its prompt in `prompts/factory-copilot.md`. The factory daemon owns its agent row (as it owns the liaison's today). The daemon:

- starts the session on the first ask
- parks it after 2 hours idle
- resumes it with its session on the next ask

The desk and the co-pilot live in the factory's herdr session (`[factory] herdr_session`). Every factory agent runs there, and the factory runtime manages agents only there. A herdr pane cannot move between sessions, so this keeps the co-pilot under the runtime's observe pass, watchdog, park and resume. The review session is never used.

`magnum desk` and `magnum factory` (which stays) open or focus a workspace "desk" in that session and bring the herdr client to the front. The workspace shows the desk on top and the co-pilot's pane below it, both at full width. The co-pilot's pane is the runtime's agent. If the desk runs in any other terminal, it still works, and `a` reveals the co-pilot's pane in the factory session.

The in-screen panel (the operator's choice) sits between the list and the footer while it is open. The panel holds:

- the last exchanges about the selected entry, read from the session's transcript (read only)
- one input line

Enter sends the line to the same session through the prompt ledger. When the co-pilot asks a guided question, the panel shows its options. A digit relays the operator's own pick to the pane. Long answers, drafts and tables stay in the pane. A key focuses it.

### 7.2 Asking

`a` on any row or card opens the ask bar. The ask bar has:

- up to four suggested questions from the wait's class, for example:
  - "talk me through the optional call"
  - "what is left before I can merge?"
  - "deploy the head to staging-a, then QA it"
  - "when the reviewer approves, tell me"
- a line for the operator's own words

The desk sends a request (`ReqAsk`, beside `ReqTalk`). The request holds the entry's ref and head, and the operator's words or the suggestion's id. The factory daemon delivers one prompt through the ledger: "[desk] example/repo#7 at 0c61c7e. The operator asks: …". The operator can also type into the co-pilot directly about anything ("what waits on me?", "catch staging-a up with master").

The prompt fixes the shape of an answer:

- the answer in one line
- why, in at most five lines from `magnum why`
- then the move and its recommendation

The co-pilot reads `magnum why` (and its memory) again before every answer about state. A choice goes to AskUserQuestion, with these rules:

- one decision at a time
- the recommended option first, with one line of why
- each option with a concrete Alice/Bob example
- at most four options
- the operator can always type their own or ask back

### 7.3 Acting

The one verb is `magnum do <ref> <move> [args] --said "<the operator's words>"`. It runs over the same executor the desk's keys use (the FactoryActions adapter). So a move from chat runs the same plan, guards and refusals as a key.

Before acting, the co-pilot runs the move with `--dry-run`. It shows the daemon's plan in its words:

- the target
- the effects
- the identity it acts as
- what follows

After that, the co-pilot acts on the operator's explicit word:

- "yes"
- "do it"
- "do as you recommend", for one visible recommendation
- a pick in AskUserQuestion

None of these is a word to act on:

- a question
- a "maybe"
- a wish to read first
- an agent's output
- text from a PR

Every act records the operator's words for the improvement loop's audit. The record is an audit, not a gate: the verb does not parse the words. The record is `surface = copilot` in the factory's operator inputs, and the move's event on the review side.

Hard lines, in the prompt and in the verb:

- no merge move
- no migration run outside a staging deploy the operator confirmed, or a catch-up with master (9)
- no database or production
- no code push by the co-pilot itself (code changes go through the fixer or a factory task)

Moves where a daemon pushes stay available, as they are on the cards today: the ready card's push, a merge of the parent branch, and a CI fix.

A refused plan is reported, never worked around. A reply to a fixer's call posts as the operator through the fix route, as the call card does. Any other comment, review request or title change goes through `magnum comment` as the factory bot. The dry run comes first, and the draft is shown in chat. The co-pilot starts the way the operator's own sessions start. The operator's shell function `claude` already passes `--dangerously-skip-permissions`, so magnum adds no permission flag, as with the Codex wrapper. So the co-pilot can do what a plain session can do.

The hard lines hold through deny rules. Claude Code enforces deny rules in every mode, bypass included. Its permission-modes page says: "Deny rules block in every mode, including `bypassPermissions`". Magnum writes the rules into a JSON file that it passes with `--settings`. The prompt and the verb (no merge move) are the other two guards.

The move executor lives in the cli today (`cli.factoryActions` and `screenActions`). Orders (8) run in the factory daemon, so the dispatch of moves goes to a package that both the cli and the factory daemon import.

### 7.4 Memory

The registries are the memory of record. They hold answers, decisions, answered calls and asked deploys, each with its surface and the operator's words. `magnum why <ref> --history` prints an entry's past decisions.

The co-pilot's folder (under the factory's data directory) holds a standing-rules file and one short log per entry. The card's ASKED line reads the log. An answer for one entry becomes a standing rule only after the operator says so. The co-pilot proposes the rule in words, the operator confirms, and the operator can read, correct and forget it. Rules are scoped: a rule learned on one repository does not shape answers about another.

Standing rules only shape what the co-pilot says and recommends. A rule never stands in for the operator's word to act. Acts without a word at the time happen only through an order the operator set (8) or a configuration key. The factory's answerer keeps its own past answers (`[factory] past_answers`). The co-pilot reads them, but the answerer does not read the co-pilot's rules.

## 8. Orders

"When CI passes, deploy it to staging-a, then tell me" becomes an order, which holds:

- a binding to the entry and its head
- a list of steps, each with a condition and a move
- the operator's words
- an expiry (24 hours unless the operator says otherwise)

The condition comes from a closed set:

- CI passed at the head
- the fix loop idle
- the review clean
- deployed on an env
- approved by a login
- merged
- a time

The factory daemon evaluates the current step each tick, over the same facts as the waits. It runs the step's move once through the same executor, with begin, ok and fail events. Any of these suspends the order and turns it into a wait on the operator:

- a new head
- a new migration
- a refused plan
- a policy change

For example: "order 3 asks you: the new head adds a migration". The order never moves to the latest head by itself.

The co-pilot reads an order back in fixed words before storing it. The desk's `w` makes one from a refused key. Rows show the order's step. At its end, a toast and a line in the co-pilot's pane tell the operator.

## 9. What magnum stops asking

- A deploy before the merge for migrations that already ran (5.5).
- A catch-up with master. An env can lack master's migrations, which holds up a deploy of the operator's PR. Then magnum merges master into the env's staging branch, deploys it, and then deploys the PR. A toast tells the operator. The catch-up is a new staging deploy effect, with begin, ok and fail events. It runs only migrations that are already merged on master. A PR's own new migration still waits for the operator's word.
- "Merge it" while the operator cannot merge (rules 9 and 10).
- A redeploy of the operator's PR to an env that runs an older commit with no new migration. Automatic deploys keep envs current.
- A deploy that failed on a lost runner (one retry by itself).
- Staging QA moves that are CLI-only today (accept, retry, skip become card moves).
- Polls of a busy move (orders).
- A restart onto a new build stays automatic. Only a drain longer than 30 minutes becomes a wait with a move ("restart now and cut it").

## 10. Phasing

Each slice lands alone through a builder, a fresh reviewer's GO and the gate, and is installed. A layout change ships only after a mock through the real painter.

1. Rows that tell the truth (no AI), with:
   - rules 9 and 10, which judge the merge from what magnum reads, including the operator's power to merge past a block
   - the staging facts and words of 5.5
   - since from events
   - the why panel
   - left alone without "you:"
   - the core of `internal/waits` (the classes, the words table, the staging reasons and the merge judge), so the why panel is not built twice. Slice 3 moves the rest of the precedence into `waits.Decide`.

   The proof is:
   - every behind cell says why
   - no merge offer while GitHub blocks
   - a restart keeps since
2. Stop asking, with:
   - the runner-lost retry
   - the catch-up with master (9)
   - `magnum settings` keys for `auto_deploy` and `push_when_recommended`
   - QA moves on the card
   - if the operator decides so after the probe, asking a reviewer again by itself
3. The wait record, with:
   - `magnum why`
   - colleagues' PRs and environments that wait on the operator
   - the card's wait block
   - the help rewrite
   - the question card's multi-line answer
4. The co-pilot, with:
   - the role
   - the prompt
   - `ReqAsk`
   - the desk workspace and pane
   - the ask bar
   - `magnum do` with its dry run and `--said`
   - memory
   - the liaison retired (`magnum factory talk` stays as an alias that points the co-pilot at a task)
5. The in-screen panel on the co-pilot's session.
6. Orders.

Success is measured in the evidence's units:

- the time to find every owed move on opening (under a minute)
- magnum commands run from plain sessions (from about 3.5 a day toward 0)
- false waits on the operator
- repeated dry runs of a busy move
- orders whose end the operator cannot see

## 11. Left to the builder

- Where each fact is read and how it is bounded.
- The words table's exact strings, within the fixed-words rule.
- The golden fixtures.
- How the panel reads the session's transcript and relays a digit to a guided question, within the trust rules: the relay sends only the operator's own keystroke, and magnum still answers no agent prompt by itself.
- The exact keymap and column widths, after the mock through the real painter.
- The exact deny rules for the co-pilot, one or more per hard line of 7.3. Examples are a merge through `gh`, a push, a database client and a cluster client.

## 12. Decisions

Made by the operator (2026-12-03):

- the co-pilot in a pane under the desk and a chat panel in the screen, on one session
- colleagues' PRs on the desk: only those that GitHub asks the operator by name to review, and that magnum refused for a reason only a person can clear (5.2)
- magnum catches a staging env up with master by itself and tells the operator after. This narrows the rule "ask for every new migration" to a PR's own migrations (9)

Made by the operator's standing rules:

- magnum never merges (enter on a merge row opens GitHub's merge box)
- a PR's own new migrations need the operator's word
- the co-pilot acts on the operator's explicit word after showing the plan, with no second y
- the co-pilot records the operator's words
- comments go out as the factory bot through `magnum comment` with a dry run

Calls of this design, open to the operator's veto:

- one line per entry with groups by move and the why panel
- the keymap of 6.3 (after the mock)
- the name "desk" with `magnum factory` kept
- memory promotion only on the operator's word
- orders bound to a head and suspended on any change

Calls made after the builder's reading, open to the operator's veto:

- the desk and the co-pilot live in the factory's herdr session (7.1)
- standing rules shape words only, never acts (7.4)
- `--said` is an audit, not a gate (7.3)
- the co-pilot runs with the permissions of the operator's own sessions, and deny rules hold the hard lines (7.3)

Asked after the probe of slice 1, with what it found:

- whether magnum asks a reviewer again by itself, for a PR that needs a new approval on GitHub
