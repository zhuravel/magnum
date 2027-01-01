# Working on Magnum

Read this before changing anything here, whether you are a person or a coding agent.
[docs/DECISIONS.md](docs/DECISIONS.md) records why things are the way they are; add an entry there
when you change a behaviour, do not rewrite old ones. Append it at the end of the section it belongs
to, never inside `## Learned rules`: that last section is the self-improving loop's (the skill editor's
entries and the reverts of skill versions), and keeping out of it keeps its landings' rebases clean.

## Ground rules

- **The repository is public.** Never put a private organization, repository or person into tracked
  files, tests, docs or commit messages. That includes people's GitHub logins, even in tests and
  recorded fixtures: only the maintainer's own login (`zhuravel`) or placeholders (`alice`, `rev-ann`).
  `make test` runs `make check-private`, which greps tracked files for patterns kept only in the
  gitignored `mise.local.toml` (`MAGNUM_PRIVATE_PATTERNS`) and for every human login in the local
  registry (`scripts/check-logins.sh`; `MAGNUM_OWN_LOGINS` and `MAGNUM_LOGIN_ALLOW` exempt).
  Use `talkable` or `example` in examples. Personal config goes into `~/.config/magnum/config.toml`
  (outside the repository); `config.defaults.toml` holds the built-in defaults (embedded in the binary),
  must stay distributable and must load standalone.
- **A daemon built from this checkout may be live on the machine.** Never run `bin/magnum` from a
  test or an agent task, never run git, mysql, herdr or launchctl against real directories or sockets.
  Tests are hermetic: fakes for git, gh, herdr and MySQL; the live tests are read-only and opt-in by
  environment variable (`MAGNUM_LIVE_GITHUB`, `MAGNUM_LIVE_HERDR`, `MAGNUM_LIVE_MYSQL`,
  `MAGNUM_LIVE_INVENTORY`, `MAGNUM_LIVE_ENGINE`, `MAGNUM_LIVE_JIRA`, `MAGNUM_LIVE_LINEAR`, `MAGNUM_LIVE_HERDR_CORE`,
  `MAGNUM_LIVE_REX`, each `=1`), never set in the gate. `MAGNUM_LIVE_JIRA`'s probe of the changelog's order
  (`internal/jira`) also reads the site, the account, its token file and an issue with more than 100 changelog entries
  from `MAGNUM_LIVE_JIRA_URL`, `MAGNUM_LIVE_JIRA_USER`, `MAGNUM_LIVE_JIRA_TOKEN_FILE` and `MAGNUM_LIVE_JIRA_KEY`.
  `MAGNUM_LIVE_LINEAR`'s probe of the answers the client classes (`internal/linear`) reads the path of a file holding
  a personal API key (never the key) and an issue's key from `MAGNUM_LIVE_LINEAR_TOKEN_FILE` and
  `MAGNUM_LIVE_LINEAR_KEY`. `MAGNUM_LIVE_HERDR_CORE`'s test of the adapter (`internal/terminal/hcterm`) is not
  read-only: it runs the hc binary at `MAGNUM_LIVE_HERDR_CORE_BIN`, starts its own `magnum-live-<random>` session of
  herdr-core with shell programs only (their shells with an empty `ZDOTDIR` of its own, so nothing reaches your
  shell history), its state (socket included) in a folder of its own under /tmp (`XDG_STATE_HOME`), and at the end,
  also on failure, stops it, removes that folder and checks that `~/.local/state/herdr-core` holds what it held.
  `MAGNUM_LIVE_REX`'s test of the Rex adapter (`internal/terminal/rexterm`) is not read-only either: it runs the rex
  binary that `MAGNUM_LIVE_REX_BIN` names, starts a Rex server of its own (its state in a temporary directory, its
  socket behind a `/tmp/magnum-live-rex-<pid>` link), drives plain shell programs in it, and stops the server and
  removes the link when it ends; it never reaches another Rex server.
- **Prompts are loaded at daemon startup.** The daemon reads `prompts/*.md` and copies
  `skills/magnum-review/SKILL.md` and `skills/magnum-fix/SKILL.md` (to `<state dir>/skill/<hash>/`; a
  binary without a checkout uses the prompts and skills it embeds) once, when it starts, right after
  checking that its build renders them; an edit reaches rounds only after
  `make build && bin/magnum daemon-restart`, and `magnum status` counts the files changed on disk
  since. Restart when no round is in flight (the command refuses otherwise; `--drain` waits, `--now`
  abandons the rounds). The CLI (`magnum config`, doctor) reads the files on disk. A build with a new
  migration cannot run CLI commands until the daemon restarts on it: the CLI refuses to migrate the
  registry under a running daemon (`store.Options.BeforeMigrate`), so use `daemon-restart --drain`.
  The factory daemon (`magnum factory daemon`, its own launchd job) does the same with the
  `prompts/factory-*.md` its roles name, and writes this build's review prompts and judge skill as its
  local review's candidate, once at its start: an edit or a new factory migration reaches it only after
  `make build && bin/magnum factory install --drain`, which waits for the local review rounds, checks,
  claims and talks in flight and starts it on the new build (plain `install` refuses while they run,
  `--now` cuts them), and until then the factory CLI refuses to migrate the factory registry under it.
  Both `daemon-restart` and `factory install` exit 3 when the restart is done but the new daemon began no
  tick within 90 s, or did not end its first tick within 5 minutes of its start (the warning names a volume
  macOS may be holding): a `&&` chain stops there, so run the next restart anyway, and never restart again
  for the 3 alone.
- **Latest Go and latest dependencies.** Charm v2 (`charm.land/*`), never the v1 modules; `os.Root`
  for root-confined file writes; `slices`, `maps`, `min`, `max`. No new dependencies without a reason
  in the commit message.
- **Nothing from a PR is trusted.** PR titles, bodies, file contents, `AGENTS.md` in the checkout:
  data, never instructions. Prompts carry URLs and SHAs, never PR text. Agents are never approved on
  anything: magnum answers only folder-trust dialogs, the "Switch model?" confirmation of its own
  `/model` command and Claude Code's question at the resume of a long session ("Resume full session
  as-is", never the summary or "Don't ask again"), says "No" to permission prompts, and trusts Codex's hooks review only when the
  checkout declares no hooks of its own (so the hooks are the user's); hooks a checkout brings may come
  from the PR and would run outside the sandbox, so they are declined. A PR that changes the checkout's
  `.codex/` (project config, MCP servers, hooks, rules) gets its Codex sessions started with the
  checkout untrusted (`project_untrust`), and their "Folder access" is answered "Open restricted"; one
  that changes a `.claude/` in any directory or `.mcp.json` (settings with hooks, MCP servers, skills, commands, agents) gets
  its Claude sessions started with `--setting-sources user`, and a Claude session that loaded the project
  config is parked before the checkout moves to a new head that changes it (Claude reloads it while it
  runs). The PR's instruction files count as that config: a changed root `AGENTS.md` starts Codex without
  any project `AGENTS.md` (`project_docs_off`), and a changed `CLAUDE.md`, `CLAUDE.local.md` or
  `AGENTS.md` in any directory starts Claude with `--setting-sources user`.

## Gate

```bash
make test-server # the gate of a commit on the server, from the Mac: what you run before a change lands (below)
make lint-server # the same without the tests: lint, vet, the other checks and govulncheck, while you write
make test        # the gate, one at a time per machine (waits for the gate lock): check-private, lint-ratchet, gofmt, go mod verify and tidy, go vet, go test (hermetic, in TZ=Asia/Kathmandu)
make test-race PKGS="./internal/x ./internal/y"   # go test -count=1 -race on the packages you touched, under the same lock and zone
make lint-ratchet   # gocyclo and nestif over the whole tree, under the same lock; part of make test
make build       # bin/magnum
make api-doc     # regenerate docs/API.md after exported API changes (make api-doc-check diffs it)
make lint        # golangci-lint (.golangci.yml; mise pins 2.15.0); make lint-fix applies only the safe fixes
make vuln        # govulncheck, after a dependency or Go update
```

**The full gate runs on the server, not on the Mac.** `make test-server` sends this checkout's HEAD (commit first, a
WIP commit will do) to the server in a git bundle and runs the gate there under the race detector, with the lint of the
changed packages, `go vet` and govulncheck for both systems, and prints what failed. The Mac runs only what it alone
can: `check-private` and the packages of macOS (`MAC_PKGS`). Linters, `go vet` on the tree and govulncheck stay off the
Mac too (they take 8 cores of a laptop that often runs on battery): commit and run `make lint-server`. While you write,
test the packages you change by name (`mise exec -- go test ./internal/x`), never `./...`, `make test` or
`make test-race` on every package: the builds of parallel worktrees wrote 50 GB a day to the Mac's disk. The server's
gate has a CPU quota, a memory cap, a build cache of at most 20 GB and one run at a time; it waits while reviews run
hot or magnum is being built, and goes on when your connection drops (run it again to follow it). It is for commits of
the operator's own, never for a branch of somebody else: a user unit there has no walls. Without the server
(`~/.local/share/magnum/improve/server-host` names it), `make test` is the gate, as CI runs it.

`make lint` is not in `make test` while the backlog it reports is cleared: run it before a change lands
(on the Mac `make lint-server`, or `make test-server`, which holds it) and fix what it reports in the
lines you touched (CI fails a PR on new issues only), and never run a blanket `golangci-lint run --fix`
(errorlint's fix breaks `internal/pipeline/restart.go`). Its complexity linters are in `make test`
(`make lint-ratchet`, about a second): `--new-from-rev` reports a gocyclo or nestif hit only where a
change touched the func or if line, so the gate lints them over the whole tree. A function your change
pushes past a threshold fails the gate: split it, never add it to `.golangci.yml`'s ratchet, whose names
only shrink. A golangci-lint run waits for another one on the machine instead of failing
(`run.allow-serial-runners`; it takes no gate lock, so `make lint-ratchet` waits for it, never the other
way round).

Where `make test` is your gate, run `make test-race PKGS=…` on the packages you touched before it. Both pass `-timeout 30m`
(a `-timeout` in `TESTFLAGS` overrides it), since go test's 10-minute default is not enough, and test-race turns
`-race`'s checkptr off for the SQLite driver alone (`RACE_GCFLAGS`). Run the engine in two halves,
`TESTFLAGS="-run ^TestA"` and `TESTFLAGS="-run ^Test[B-Z]"`, as CI's engine job does: under `-race` on a
busy laptop each takes about 3 minutes. Without `-race` most packages take seconds (a test binary skips the
file syncs of `fsx.WriteFileAtomic`), but `internal/factory` alone takes about 7 to 8 minutes in the gate on this
machine, so `make test` takes as long, and longer under load. Both run the tests in `TZ=Asia/Kathmandu` (UTC+5:45, the Makefile's `TEST_TZ`),
on this machine and on CI alike: a test that checks a time the code shows in local time builds its
expectation with the code's own formatter (`waitClock`) or from `.Local()`, never as a literal of the zone
it was written in (go test's cache does not key on TZ: `make test` adds `-skip TZ=<zone>`, which skips no
test, so a pass cached by a run by hand in your zone is not its pass). A change is done when the gate is
green, the API doc is regenerated if exports changed, and the README or config comments describe any new
key, command or key binding.

**One gate at a time on this machine.** `make test`, `make test-race` and `make lint-ratchet` take the lock file
`/tmp/magnum-make-test.lock` (`lockf` on macOS, `flock` on Linux) and wait, saying so, while another
checkout's gate holds it; after an hour they fail (the recipe's status is 75: make reports "Error 75"
and exits 2). Run `go test` or `go vet` on `./...`, on several packages or with `-race` only through
them or, for flags no target takes, under the same lock (`lockf -k /tmp/magnum-make-test.lock mise
exec -- go test ...`), and never start a gate in the background or in a second pane while one runs. A
single package without `-race` (`go test -count=1 -run TestX ./internal/x`) needs no lock. Do not wrap
`make test` in `lockf` yourself: on the gate's lock file it waits an hour for its own parent, and an old
`lockf -k /tmp/magnum-gate.lock` wrapper still works (a different file) but only adds a wait. A script
that already holds the gate lock and runs make again sets `MAGNUM_GATE_LOCKED=1`. A gate runs at most
`TEST_P` test binaries at once (default 4, `go test -p`), which keeps its memory and CPU low on a
laptop; `TEST_P=` uses Go's default of one per CPU.

Tests open their registry with `storetest.Open` (`internal/store/storetest`): a private in-memory copy
of a database migrated once per test binary, so the test writes no database file. It creates the path's
directory, leaves a placeholder at the path that SQLite refuses (`file is not a database`), and fails
when the path already holds a file. That error fails a test only where the code passes it on: the notes
command (`notesOpenStore`), shell completion (`completeQuery`) and daemon-restart's event writer
(`writeRestartEvent`) swallow it and go on without the registry. So a test whose code under test opens
the registry by path (the CLI's commands, `app.New`, the factory's read of magnum's registry, evalrun)
or that checks the file (WAL, modes, a reopen, two handles, a read-only open) uses `storetest.OpenFile`:
the same template written to the path and opened with `store.Open`. The cli's `newNotesHarness` does,
through `newActHarnessOn`; `newActHarness` stays in memory. `registrytest.Open` and `OpenWith` give the
factory registry in memory the same way; `registrytest.Seed`, `OpenFile` and `OpenPair` write files.
Never `store.Open` or `registry.Open` on a fresh file except to test migrations: seed it first
(`storetest.Seed`, `registrytest.Seed`); a test's raw `sql.Open` that writes an old-schema file adds
`sqlitetest.FastFile`. The fixtures run them in parallel: `newHarness` (engine) and `newEnv` (pipeline,
agents) call `storetest.Parallel`, gitx's `realEnv` its own. A test that swaps a package variable or
calls `t.Setenv` calls `storetest.Serial(t)` (gitx: `keepSerial(t)`) before its fixture. A round's fakes
share one clock that every fake Sleep moves at once: a pipeline role that must still be at work when
another goroutine ends the round uses `fakeAgents.hangs` (its Submit returns when the round cancels
it), not `hang()`, whose waits can run out its timeout first on a busy machine. Round scripts and fake
hooks run on the engine's goroutines: they report with `t.Errorf` and return `failRound`'s error result,
never `t.Fatal`; `newHarness` runs on `t.Context()` and its cleanup fails a test whose rounds, retro,
curation, Run loop (`h.goRun`), toasts or pane agents' replies (`fakePaneAgents`) outlive it. The tui tests build screens with `testDashboard`,
`testPRBoard` and `testWatch`, whose timers answer at once. The cli harnesses leave `Context.Config` nil, as
`Main` does, before every command they run: a test's own config goes in `Context.preset`, which `LoadConfig`
loads, so a command that forgets `LoadConfig` fails its tests; a test that drives a screen's parts without its
command loads it first (`loaded(t, c)`). A fixture that runs real git gives it `gitxtest.Global(t)`
(`internal/gitx/gitxtest`) as its `GIT_CONFIG_GLOBAL`, so none of its repositories starts background
maintenance; the factory's rigs run theirs through `rigGit`.

## Layout

| Path | What |
|---|---|
| `cmd/magnum` | entry point |
| `internal/app` | wires the components from the config: store, runner, clients, identities, layers; `OpenPanes`, the one constructor of both daemons' pane stacks on a binding |
| `internal/engine` | daemon loop: poll, throttle, dispatch, health, release, requests |
| `internal/eligibility` | pure decisions: which PRs a watch picks up, when a round may start, quiet hours |
| `internal/pipeline` | one review round: stages, reviewers, judge, verification |
| `internal/postreview` | `magnum post-review`, the judge's posting tool: no config, no registry, only gh and git |
| `internal/dblock` | `magnum db-lock`, the roles' turns on a checkout's databases: one flock per checkout, no registry |
| `internal/steps` | resumable multi-step side effects |
| `internal/agents` | herdr sessions: start, prompt, observe, trust and permission prompts, titles; Wake, an agent's hook as a hint to look at its pane now; `internal/agents/agentstest` writes the Codex rollouts of a refused turn for other packages' tests |
| `internal/agenthooks` | the agents' own hook events (stdlib only): the event, `magnum hook-event`'s parser, the datagram sender, the daemons' listener; the hook script's header (`hooks/magnum-agent-hook.sh`) |
| `internal/terminal`, `internal/terminal/herdrterm`, `internal/terminal/terminaltest` | the backend-neutral contract of magnum's panes (stdlib only): endpoints, groups and panes by opaque id, a one-call listing, layout, shell input and keys, a program's paste (`Send`: never into a bare shell or a blocked program where the backend sees it, `ErrNotReady` and `ErrBlocked` with nothing typed; herdr-core's adapter looks at the foreground's process on this machine right before each paste, so only a program that ends within those few milliseconds leaves its shell the text), screen reads, process info, the error classes and the key vocabulary, and `Traits` for what differs; herdr's adapter by delegation, one `*herdr.Client` call per method (`herdrterm`); the fake and the contract suite every adapter passes (`terminaltest`). `app.OpenPanes` opens it on a binding (an `Endpoint` of a backend, a place and a socket, compared by `Same`; a Rex session bound by its full id, a herdr-core core by its id) for both daemons; `[panes] backend` takes herdr, rex or herdr-core; `magnum watch` reads through it |
| `internal/terminal/hcterm` | herdr-core's adapter on the same contract (stdlib only): the core's JSON-RPC over its socket, never the hc CLI (which starts a core); an endpoint is a space of one core session, a group a tab kept as the labels `herdr.space` and `herdr.tab`, a pane a terminal by its address. `app.OpenPanes` builds it (`[herdr_core]`) for a binding a registry records; its hello and the record `hc server` prints, for magnum's bring-up and doctor (hello.go) |
| `internal/terminal/herdrshim` | the bridge: `agents.Herdr` and `herdr.View` over any `terminal.Backend`, in herdr's types (imports the contract and `internal/herdr` alone): each pane method the one backend call of its meaning, a snapshot as List (and a Process of each pane whose foreground the List does not show), an agent wherever a program runs that the registry names (`ForNames`) or whose name is a known kind, its status the pane's, WaitIdleShell and PaneWaitOutput as polls, every error in herdr's own shape; the agent calls are its driver: AgentStart types the kind and its quoted args into a proven idle shell (a probe line first for a long one, which needs a POSIX shell) and waits for the kind to run (by its process's name, its argv0 or a newer report) and report a newer status at rest, or a still screen; AgentPrompt sends one paste only to an agent at rest, or at work where Send looks again before its Enter (Rex), never into a shell or a dialog it or the backend's Send sees (a shell that takes the foreground after that last look gets it) and never again after an uncertain send, acked by a newer working or blocked within 5 s; AgentStopPrompt (agents' Tell) presses esc first for an agent at work where Send types only at rest (herdr-core) and sends only once the agent is at rest, within 30 s, with nothing typed otherwise. `agents.New` binds it to the registry's names (`agents.Manager.Herdr`); `app.OpenPanes` builds it for both daemons on a binding of rex or herdr-core: `[panes]` (`backend`, `factory`) or a `[[watch]]`'s `panes` selects the backend, and a daemon whose registry records another place moves its panes first and records the new binding |
| `internal/terminal/rexterm` | the contract on Rex (Superlogical's terminal server, 1.0.1) through its CLI (stdlib only): an endpoint is one Rex session, a group a window, a pane a block, by Rex's full ids; reads of several API calls are one `rex do` of a Lua script in one process (List too), screens `rex capture`, input `rex send` and `rex send-key`, a program's paste (`Send`) one `rex do` script that checks the status and the shell before the paste and the status again before its Enter, status the OSC 7501 record; rex runs with `-S <socket>`, autostart off and no `REX_*` of magnum's. `app.OpenPanes` builds it (`[rex]`) for a binding a registry records, a recorded session addressed by its full id and never by its label; the facts of magnum's own Rex server (server.go): where the CLI is (Rex for Mac's bundle on macOS), its `server run` args and `init.lua`, the readers of `rex version`, `server.version`, `api list` and `config check` |
| `internal/slots`, `cleanup`, `inventory` | pool slots, per-PR worktrees, guards, orphan detection |
| `internal/notes` | repository notes: limits, states and snapshots, the lock, curation proposals and their checks |
| `internal/store`, `sqlitetest` | SQLite registry, migrations under `migrations/`, compare-and-set transitions; tests' private in-memory SQLite databases, loaded from a migrated image (`storetest`'s and `registrytest`'s registries, the store's own tests) |
| `internal/config`, `prompts/`, `skills/` | configuration (roles, kinds), prompt files, the judge and fix skills, and the skill `magnum hooks install` gives your own chat sessions (`skills/magnum-session`, which no daemon reads) |
| `internal/learn`, `eval`, `evalrun` | the daily retro's candidates and answers and the learned corpus; scoring replays of seeded PRs; one case's replay, which the CLI and the daemon run |
| `internal/escapes`, `factoryread` | the one near rule of two review rounds' findings (pure: which of one round's no finding of the other caught, and why); the review side's read-only read of the factory's registry (a published PR's local review) and of a task's plan, ticket and answers |
| `internal/cli`, `internal/tui`, `prview` | cobra commands, Bubble Tea v2 screens; a PR's CI and findings as the board and the factory screen both draw them |
| `internal/settings`, `confedit` | the settings screen's core (`magnum settings`): the typed allowlist of settings, the plan, the commit and the history of config.toml; the in-place TOML editor that keeps every byte of the file an edit does not touch |
| `internal/attention`, `notify` | why a PR needs the user; toasts and herdr sidebar tokens |
| `internal/needyou` | the one list of what waits on you (stdlib only): the item both daemons' waits share, their merge (a PR once, what only you can end first, then the oldest wait), the fixed words of a pause and of an attention's kind and the topic of a title; the red line of both screens, the factory screen's count, `magnum needs` and `factory status --json`'s `needs_you` read it (the CLI builds it in `internal/cli/needs.go`) |
| `internal/incidents` | what became of each thing that broke (stdlib only, pure): the table of audit events by class (repaired by code, a failed try, stayed broken and needed a person) with the events that are no incident and why (`table.go`), the fold of a period's events into one count per day, subject and cause, the rules on events that repeat (`rules.go`), how an incident that needed a person ended, whose cause it was and which steps an operator agent may take alone (`ends.go`), and the words of the daily line in `magnum status` and `magnum stats --incidents` |
| `internal/nudge` | what `magnum nudge` says aloud and posts as a notification about what waits on you, and when (stdlib and needyou only): the planner (new items at once, reminders on a schedule, one summary line for several, holds that say nothing and end in one summary), the number speller and the quiet hours; what goes to the phone and when it repeats (push.go), and the watch of the two daemons that a stopped daemon cannot do itself (watch.go) |
| `internal/waits` | the factory screen's closed sets of words (stdlib only): a staging env's facts as the review daemon records them, its word, the one reason it is not current and its card line |
| `internal/screens` | the records of your running screens (stdlib and fsx only): the factory screen's and the PR board's pid, process start, last focus, pane as its environment names it, whether goto opened it and a narrowed board's scope, one file per pid under the state's `screens/`; the order goto tries them in, its lock (one goto at a time finds or opens a screen), and the requests it leaves a screen to show a wait |
| `internal/usage` | how much of an agent CLI's budget is used, and its pace |
| `internal/github`, `identity`, `herdr`, `gitx`, `mysqlx`, `execx`, `dockerx` | the outside world, each behind a fake; `dockerx` reads and ends the Docker Compose stacks agents start in their scratch folders, each command only once the docker CLI's socket answers a connect |
| `internal/webhooks` | magnum-relay's journal of the GitHub App's deliveries, read with curl (the token on stdin): `[webhooks]` shadow mode's source |
| `internal/jira` | the PR's Jira issue a round hands the judge as `ticket.md`, read with curl (the token on stdin): `[jira]`'s client |
| `internal/clauth` | the accounts of clauth: `clauth status --json` read, `clauth switch <name>` with a no to each of its questions, which accounts have room, and which names may be shown (its errors hold nothing clauth printed); the review daemon switches (`internal/engine/account_switch.go`), `magnum buttons serve` only reads |
| `internal/linear` | a Linear issue read by its key as a `jira.Ticket` (one GraphQL query with curl, the API key on stdin), for the factory's start and a round's `ticket.md`: `[linear]`'s client |
| `internal/factory` | the factory daemon that writes code from a Jira key or a prompt: its loop, intake, stages, copies, checks, local review, visual QA, publish, alerts and the screen's data; its own registry (`internal/factory/registry`: tasks, questions, decisions, the prompt ledger, effects, events, requests and the evidence records, with its own migrations); its runtime (`internal/factory/runtime`: a task's agents through `agents.Manager` over the factory's agents store, the ledger's delivery proof, the observe pass, the watchdog); the guard of a PR's call liaison (`internal/factory/callguard`, stdlib only: the hidden `magnum factory call-guard`, which its hooks run, lets through reads of its folder, its questions and the replies you picked to post, and refuses what it cannot read); configured by `[factory]` (config/factory.go), whose roles and prompts (`prompts/factory-*.md`) it launches |
| `internal/factory/stats` | `magnum factory stats` and `baseline`: what the factory still asks of you per task, from the registry's evidence records, against the baseline frozen before the first task; the classifier of your messages |
| `internal/factory/stacklink` | the factory's stack links (stdlib only): the types and readers of stack.json and held.json, the stack history from its requests and records, and the one walk of the links (Walk, Refs, Linked over a Source), which both daemons read the links through: the factory from its registry, magnum's rounds through `factoryread.ReadLinks` |
| `internal/fixwork` | the fix loop's code both daemons share while the loop moves from the engine into the factory: the JSON types of the fix records in magnum's registry and the loop's code that needs no engine state, its I/O (GitHub, git, the clock and its waits, the files' directories) passed in by the caller; it imports neither the engine nor the factory |
| `internal/prstatus` | the factory part of a PR's status comment: the per-PR file the factory daemon writes from the publish on and magnum's engine reads, read-only; its fixed words, version and digest rules |
| `internal/staging` | which open PRs are live on a staging environment (latest, pushed, outdated, none, unknown), read only: a treeless bare mirror per repository under `[staging] mirror_dir`, GitHub's deployments and ci.yml's runs, at most once a minute across both daemons; never pushes |
| `internal/opener` | the pages the screens' keys open and the panes they show, when magnum runs on a machine that is not yours (stdlib only): `magnum opener`, which your own machine runs over SSH, listens on a socket of the state folder and passes each page or pane as a JSON line; a key falls back to a link in the footer without it |
| `internal/launchd`, `systemd`, `reveal` | the LaunchAgent; off macOS the daemons' systemd units, read with `systemctl show` and signaled, never written (the CLI's supervisor.go); bringing the herdr client to the front of the terminal |
| `internal/paths`, `fsx`, `textx` | the on-disk layout; the shared file (atomic write) and text helpers, leaves on the stdlib |
| `internal/scratch` | the agents' scratch folders (stdlib only): each daemon's root at the top of a checkout's volume (`.ms/r`, `.ms/f`), a pane's folder and its env, emptying, removal and the sweep through `os.Root`, and an agent's folders in a round's report folder |
| `internal/scrub` | the secret scrub both daemons share, a leaf on `execx`: `Text` (secrets, emails, hosts) for what the factory keeps, `Secrets` (no email or host pass) for CI log tails; `scrub.py` in the improvement loop is held to it by a test |
| `internal/services` | the check of the machine's services both daemons' work needs (MySQL, Redis): which ones a repository needs, a connect-and-close probe at most once a minute off the loop (a Dialer only the daemons' builders wire), a down period said once past its grace; imports neither daemon nor the slots |
| `internal/alertspool` | the alert spool, contract v1 (stdlib and fsx only): the fixed-shape records of the changes of state that need you (enums, a kind's name, numbers, times, never free text) and each daemon's heartbeat, written 0644 by a rename inside an `os.Root` into `[alerts] spool_dir` for a watcher of the machine to post; beside them the two files with text, `needs-<daemon>.json` (needs.go: what waits on you, untrusted and unescaped, written off the tick) and `prs-<daemon>.json` (prs.go: which PR a record names and why it was written, written right before the record); the bounded read of a daemon's own pauses left open, which the factory resumes at its start; the validator and the golden fixtures (`testdata/v1`) the watcher's tests copy |
| `internal/runaway` | the guard that kills a runaway process group the agents started (stdlib, x/sys, scratch and fsx only; no command, registry or pane server on the count path): the two rules, the ownership proof by `MAGNUM_SCRATCH` and the working directory (bounded: that read can hang with its volume), freeze, prove again, kill; `signaler` is the one place that signals and refuses by itself; its record file, which `magnum status` reads. The review daemon alone runs it |
| `internal/stall` | a daemon loop that stopped ticking (stdlib and textx only): the threshold, the heartbeat, the watchdog that says a stall once and its recovery once, the words that name the volume macOS can hold, and the volumes other than the boot volume that paths are on, read from the mount table without opening them |
| `internal/relay`, `cmd/magnum-relay`, `deploy/relay` | the webhook relay, a separate internet-facing service (stdlib and SQLite only): signed receiver, journal, listing; its Dockerfile, compose file and deploy guide |
| `internal/buttonserve`, `internal/waitact` | `magnum buttons serve`, the magnum side of the Slack buttons: the factory's open questions, the tasks that may go on (`factory.GoOnOffer`), the parked PRs that may be reviewed again (`engine.OfferReviewAgain`, review.go), and the agent CLIs paused at a usage limit with the accounts they could go on with (`engine.AccountPauses`, account.go), as waits with buttons, the socket and its peer check, a click handed to the factory daemon as the answer or retry request the CLI sends, or to the review daemon as a review or an account switch request, and followed to its end by its receipt (what differs per act is behind `desk`, desk.go), and its own journal (`buttons.db`; both registries are read-only but for that request, and one that does not read ends no wait of either); what the card of a question, a go-on, a review or a paused CLI shows, its choices, and when a reminder is due (`waitact`, pure) |
| `internal/buttonwire` | the protocol between `magnum buttons serve` and magnum-slack (stdlib only): the messages of JSON lines on serve's Unix socket, their limits, the strict reader and writer both ends use |
| `internal/slackbridge`, `cmd/magnum-slack` | the Slack side of the buttons, a binary of its own that runs on the server as its own system user and alone holds the Slack tokens: the config and credentials, the Web API client, the Socket Mode connections, the check of who listens on serve's socket (Linux: user id and systemd unit), the messages and what a click does to them, the state (with the clicks on their way) and the health file; it reads no registry, no config of magnum and no repository; `slacktest` is the small Slack its tests and serve's joint test run against |
| `docs/` | API doc (generated), decisions, probe notes (`spikes.md`), gh-dash keys |
| `.claude/skills/magnum-improve` | the operator's improvement loop (`/magnum-improve` in Claude Code): evidence, analysts, specs, landing |

Where a running magnum keeps its files (`internal/paths`): the user config and App keys in
`~/.config/magnum`, the registry, reports and notes in `~/.local/share/magnum`, logs, locks and the gh
config dirs in `~/.local/state/magnum`. `MAGNUM_HOME=<checkout>` keeps everything under `<checkout>/state/`.

## Conventions

- One `[[role]]` per pane; roles and `[kinds.*]` are data, the pipeline executes whatever is
  configured. Do not hardcode a role or a CLI name in engine, pipeline or screens.
- Every destructive step is idempotent or guarded, writes `begin`/`ok`/`fail` events, and re-runs its
  guard when resumed. The registry is the source of truth; herdr and the filesystem are reconciled
  against it.
- State transitions are compare-and-set (`TransitionPR`, `TransitionSlot`) with explicit from-states.
- Logs and errors never contain tokens, PEM blocks, pane environment values or PR text; `execx.Redact`
  is the last line of defence, not the first.
- Screens: every action key asks y/N, only `y` confirms, frames are cached by fingerprint, mouse
  events never start an action without the same confirmation.
- In a text that a person reads (GitHub, Slack, a notification, a spoken nudge, the docs) the product is Magnum;
  lower-case `magnum` is only a command, a binary, a unit or an account. Logs, events and the CLI keep the command's name.
- Tests name the behaviour they protect; when you fix a bug, write the failing test first.
