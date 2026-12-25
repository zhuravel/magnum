package cli

// `magnum factory daemon`: what the factory's launchd job runs. The daemon
// builder (buildFactoryDaemon) wires the engine's collaborators; a task
// that brings one wires it here, with a test that the daemon still builds.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/linear"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
)

const factoryDaemonUsage = "daemon [--log-level LEVEL]"

func newFactoryDaemonCmd(c *Context) *cobra.Command {
	var level string
	cmd := newCommand("", factoryDaemonUsage, "run the factory daemon in the foreground (what its launchd job runs)",
		"Run the factory daemon in the foreground; the factory's launchd job runs exactly this. It ticks every "+
			"[factory] poll and on SIGUSR1, answers the factory's requests, advances its tasks and reads its panes "+
			"every [factory] observe, until SIGTERM or ctrl+c, which drain it: no new launch or effect starts and the "+
			"tick in progress ends. It loads its prompts once, at start: an edit reaches it after a restart "+
			"(`magnum factory install`). Only one factory daemon runs per home: a second one says so, naming the "+
			"first one's pid, and exits 0 before it opens a log or a store; one that finds a magnum command holding "+
			"its lock with state/ops.lock (a registry rehome) says so and exits 1, for launchd to start it again once "+
			"the command ends. It logs to logs/factory.log.",
		func(pos []string) int { return runFactoryDaemonCmd(c, level, pos) })
	cmd.Flags().StringVar(&level, "log-level", "info", "log level: debug, info, warn or error")
	_ = cmd.RegisterFlagCompletionFunc("log-level", cobra.FixedCompletions([]cobra.Completion{"debug", "info", "warn", "error"}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func runFactoryDaemonCmd(c *Context, level string, pos []string) int {
	if !daemonGroupNoArgs(c, "factory daemon", "factory "+factoryDaemonUsage, pos) {
		return 2
	}
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory daemon: --log-level %q: use debug, info, warn or error\n", level)
		return 2
	}
	if err := checkConfigAndPrompts(c); err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory daemon: refusing to start: %v\nfix: correct the file the error names (`magnum config` "+
			"checks the config file, `magnum factory daemon` in a terminal the factory's prompts), then `magnum factory install`\n", err)
		return 1
	}
	// The lock comes first: a second daemon (one run by hand, or a newer
	// build's) must not open the log or migrate a store under the running
	// one. It exits 0, as the review daemon does, so launchd (KeepAlive on a
	// failed exit only) does not start it again and again. A magnum command
	// that holds the lock with ops.lock (a registry rehome) is no daemon:
	// that exit is 1, so launchd starts the factory again once it ends.
	unlock, err := factory.Lock(c.Layout)
	if running, ok := errors.AsType[factory.ErrRunning](err); ok {
		fmt.Fprintf(c.Stderr, "magnum factory daemon: %v; exiting\n", strings.TrimPrefix(running.Error(), "factory: "))
		return 0
	}
	if errors.Is(err, factory.ErrCommandHoldsLocks) {
		fmt.Fprintf(c.Stderr, "magnum factory daemon: %s\n", strings.TrimPrefix(err.Error(), "factory: "))
		return 1
	}
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory daemon: %v\n", err)
		return 1
	}
	defer unlock()
	unmarkStopped(c, needyou.DaemonFactory)
	d, err := startFactoryDaemon(context.Background(), c, lvl)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory daemon: %v\n", err)
		return 1
	}
	defer d.Close()
	return factoryDaemonExit(c, d.Log, d.Engine.RunLocked(context.Background()))
}

// factoryDaemonExit is the factory daemon's exit status once its engine
// returned err, said on stderr and in its log: 0 for a stop, 1 for a
// failure and for a move of its panes (factory.ErrPanesMoved, also by
// hand), which is no failure but must exit non-zero: launchd's KeepAlive
// starts the daemon again on a failed exit alone, and the next daemon opens
// the panes where they moved.
func factoryDaemonExit(c *Context, log *slog.Logger, err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, factory.ErrPanesMoved): // factory/panes_move.go: no failure, and launchd starts it there
		log.Info("magnum factory daemon exits: its panes moved", "err", err)
	default:
		log.Error("magnum factory daemon stopped", "err", err)
	}
	fmt.Fprintf(c.Stderr, "magnum factory daemon: %v\n", err)
	return 1
}

// startFactoryDaemon readies the daemon's environment as the review daemon
// does (daemonEnv: a locale when launchd gave none, and the login shell's
// PATH with [daemon] shell_path) before the factory daemon is built,
// because the copies' setup, reset and precheck commands run in the
// daemon's own environment and need what only the shell's exports name
// (DBngin's redis-server) and a UTF-8 locale (rubocop). The factory log then
// says what it set and what the shell added, and the PATH it ended with is
// recorded in the agents store (recordFactoryDaemonPATH), with the shell's
// read, for `magnum doctor` and `magnum factory status`. A read that
// answered nothing in time is made again while the daemon runs, as the
// review daemon's is (shellPATHWatch.run, on the engine's work off the
// loop: factory.Deps.ShellPATHRetry), each state it reaches written to the
// same record (shellPATHRetried).
func startFactoryDaemon(ctx context.Context, c *Context, lvl slog.Level) (*factoryDaemon, error) {
	locale, shell := daemonEnv(ctx, c.Config)
	s := shell.state()
	paneServerAtStart(ctx, c, "factory daemon", c.Config.PanesFactory(), false) // panes_server.go: after a reboot
	d, err := buildFactoryDaemon(c, lvl)
	if err == nil {
		if mv := d.deps.PanesMove; mv != nil { // the move waits for the old server: after a reboot nothing else brings it up
			recordedServerAtStart(ctx, c, "factory daemon", mv.From, mv.To, false)
		}
		d.shell = shell
		locale.log(d.Log)
		if rerr := recordFactoryDaemonPATH(ctx, d.Agents, os.Getpid(), daemonSys.Getenv("PATH"), s); rerr != nil {
			// The directories stay out of the log: doctor then rebuilds the PATH.
			d.Log.Warn("the factory daemon's PATH could not be recorded for `magnum doctor`", "err", rerr)
		}
	}
	if err != nil || s == nil {
		return d, err
	}
	if s.Failed != "" {
		d.Log.Warn(s.Message())
	} else {
		d.Log.Info(s.Message())
	}
	if len(s.Added) > 0 {
		d.Log.Debug("PATH from the login shell", "shell", s.Shell, "added", execx.Redact(strings.Join(s.Added, ":")))
	}
	return d, nil
}

// shellPATHRetry reads the login shell's PATH again while the factory
// daemon runs, after its start's read answered nothing in time
// (shellPATHWatch.run, the review daemon's retry too); nothing without
// such a read. The engine runs it off its loop at its start
// (factory.Deps.ShellPATHRetry).
func (d *factoryDaemon) shellPATHRetry(ctx context.Context) {
	if d.shell.retrying() {
		d.shell.run(ctx, d.shellPATHRetried)
	}
}

// shellPATHRetried records the state a retry of the login shell's PATH
// reached: the PATH the daemon runs with now and that state, in the record
// its start wrote (recordFactoryDaemonPATH), which doctor looks redis-cli up
// in; and, when it gave the PATH, one info line, its directories at debug
// alone. A failed try writes no line.
func (d *factoryDaemon) shellPATHRetried(ctx context.Context, s engine.ShellPATH) {
	if err := recordFactoryDaemonPATH(ctx, d.Agents, os.Getpid(), d.shell.getenv("PATH"), &s); err != nil && ctx.Err() == nil {
		d.Log.Warn("the factory daemon's PATH could not be recorded for `magnum doctor`", "err", err)
	}
	if s.Failed != "" {
		return
	}
	d.Log.Info(s.Message())
	if len(s.Added) > 0 {
		d.Log.Debug("PATH from the login shell on a retry", "shell", s.Shell, "added", execx.Redact(strings.Join(s.Added, ":")))
	}
}

// factoryDaemon is the factory daemon's process: its engine and what it
// holds open, closed by Close.
type factoryDaemon struct {
	Engine   *factory.Engine
	Registry *registry.Registry
	// Agents is the factory's agent sessions store (magnum's schema, its own
	// file, owned by the factory: no migration guard), for the runtime.
	Agents *store.Store
	// Runtime drives the factory's agents in its herdr session over Agents.
	Runtime *runtime.Runtime
	// Copies are the repositories' copies the tasks work in: magnum's slot
	// code over Agents, never the review registry.
	Copies factory.Copies
	// Guard is the herdr the copies' guard sees: the factory's session and
	// yours.
	Guard herdr.GuardView
	Jira  *jira.Client
	// Linear reads the issues of Linear keys when [linear] is on (nil off).
	Linear *linear.Client
	// GitHub opens the PRs the factory publishes and reads them back: gh as
	// your gh identity (factory.NewGitHub).
	GitHub factory.GitHub
	// Notifier shows the alerts' toasts on your herdr session (osascript
	// after), deduplicated in Agents; Sidebar reports the tasks' sidebar
	// tokens on the factory's session.
	Notifier, Sidebar *notify.Notifier
	Log               *slog.Logger
	// GitRun runs the factory's git (its gitx client, the copies' slot
	// code): the guarded runner in the C locale (cLocale).
	GitRun execx.Runner
	// Staging reads where the published tasks' PRs stand on their
	// repositories' staging envs (internal/staging's read side,
	// factoryStaging): nil when no [[factory.repo]] has staging entries.
	// The engine closes it as the daemon stops.
	Staging factory.Staging

	// deps are the collaborators the engine was built with (factory.New),
	// and ids the fixer's identities behind deps.RefreshIdentity and the
	// runtime's IdentityEnv: the wiring's tests read them.
	deps factory.Deps
	ids  *fixerIdentities
	// shell is the daemon's read of the login shell's PATH (daemonEnv), set
	// by startFactoryDaemon before the engine runs; nil with the key off,
	// and for a daemon built alone (a test's).
	shell *shellPATHWatch

	closers []func() error
}

// cLocale runs every command of its runner with LC_ALL=C. The factory reads
// git's refusals from its English messages (a switch refused over your
// untracked file, a branch that already exists), and a daemon started in a
// terminal of another language with a git that ships translations would
// read them as plain failures. Only the factory's git runs in it; magnum's
// own git keeps the environment it has.
type cLocale struct{ execx.Runner }

func (r cLocale) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	env := make(map[string]string, len(c.Env)+1)
	maps.Copy(env, c.Env)
	env["LC_ALL"] = "C"
	c.Env = env
	return r.Runner.Run(ctx, c)
}

// Close closes what the daemon opened, the newest first.
func (d *factoryDaemon) Close() error {
	var errs []error
	for _, f := range slices.Backward(d.closers) {
		errs = append(errs, f())
	}
	d.closers = nil
	return errors.Join(errs...)
}

// factoryCopySlots is the slot manager of the factory daemon d's copies
// (factory.NewCopies): magnum's slot code over the factory's agents store,
// its guard on the panes d.Guard sees, its clone steps (a fix claim's of a
// watched repository with no clone, slots.TryClone) under the clone
// path's lock in l's state directory, which magnum's daemon shares, with
// the factory as its holder (factory.CloneBy): a clone step that finds it
// held says "the factory clones …", never magnum. A release whose reload of
// a copy's databases failed twice asks check, the daemon's check of the
// machine's services, before it breaks the copy, for the services the
// copy's repository needs (services.Checker.CopiesDown: its two blocks'
// union, as the review slots' manager asks PoolsDown; nil asks nothing).
func factoryCopySlots(cfg *config.Config, l paths.Layout, d *factoryDaemon, run execx.Runner, git *gitx.Client, dbs slots.MySQL,
	check *services.Checker) *slots.Manager {
	return slots.New(slots.Deps{Store: d.Agents, Run: run, Git: git, MySQL: dbs,
		Snapshot: d.Guard.Snapshot, ProcessInfo: d.Guard.ProcessInfo, Layout: l, CloneBy: factory.CloneBy,
		Log: app.Printf{Logger: d.Log, Level: slog.LevelInfo, Src: "copies"}, SecretEnv: identityKeyEnvs(cfg),
		ServiceDown: check.CopiesDown(cfg)})
}

// buildFactoryDaemon builds the factory daemon of c's config and layout: its
// own log (logs/factory.log, rotated), its prompts loaded once
// (config.SnapshotFactoryPrompts: the factory's prompts, factory.PromptNames, beside
// the review roles', with factory-shared.md, and a copy of its fixer's skill in
// factory.SkillCopyDir) and rendered once with this build
// (factory.CheckPrompts), its registry (Layout.FactoryDB, migrated by the daemon) and its
// agents store (Layout.FactoryAgentsDB), and the engine with the
// collaborators this build has: the memory and disk reads, a MySQL ping when
// a factory repository has databases, the agent runtime over the agents
// store in the factory's herdr session (Config.FactoryHerdr), whose snapshot
// is the herdr ping, the reveal of that session, and the copies (a second
// slot manager over the agents store, whose guard sees the panes of the
// factory's herdr session and of yours, herdr.GuardView, with the
// runtime's owner rows), the [jira] site's client when [jira] is on and Linear's when [linear] is on (intake's
// tickets), and the runner of the overlap line's git and gh reads and of the
// coding stage's proof and precheck, and the local review: magnum's
// registry read for its real rounds (factory.NewMagnum, never migrated) and
// the local rounds (factory.NewLocalReviewer: evalrun.RunLocal with the
// review candidate this build writes at startup, factory.WriteReviewCandidate,
// as its config's candidate), the publish's GitHub (factory.NewGitHub:
// gh as your gh identity), and the alerts' notify (toasts on your herdr
// session, deduplicated in the agents store; sidebar tokens on the
// factory's). Every command of the daemon's runner, git's and
// gh's included, goes through the deny list (factory.Guard).
// The caller holds the factory lock (factory.Lock); the registry's migration
// is still refused
// while a factory daemon's pidfile names a live factory daemon
// (refuseWhileDaemonRuns: this daemon writes its own pidfile later, in
// RunLocked).
func buildFactoryDaemon(c *Context, level slog.Level) (*factoryDaemon, error) {
	cfg, l := c.Config, c.Layout
	if err := l.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("factory: state dirs: %w", err)
	}
	// A failed build closes what it opened. The daemon is a local, not the
	// named result: `return nil, err` would set that to nil before the
	// deferred cleanup ran.
	d := &factoryDaemon{}
	built := false
	defer func() {
		if !built {
			_ = d.Close()
		}
	}()
	logf, err := app.OpenRotating(l.FactoryLog(), app.LogMaxBytes, app.LogKeep)
	if err != nil {
		return nil, fmt.Errorf("factory: log: %w", err)
	}
	d.closers = append(d.closers, logf.Close)
	var mirror io.Writer
	if c.Stderr != os.Stderr || app.Interactive(os.Stderr) {
		mirror = c.Stderr
	}
	d.Log = app.NewLogger(logf, mirror, level)

	// The prompts, and a copy of the fixer's skill (the fix skill), once at
	// the start: an edit reaches the fixer at the next start, as magnum's
	// daemon's own fix role's does.
	snap, err := cfg.SnapshotFactoryPrompts(factory.SkillCopyDir(l), time.Now(), factory.PromptNames(cfg)...)
	if err != nil {
		return nil, fmt.Errorf("factory: %w", err)
	}
	for _, w := range snap.Warnings {
		d.Log.Warn("skill not copied; the role reads the file as it is on disk", "warning", w)
	}
	if err := factory.CheckPrompts(cfg); err != nil {
		return nil, fmt.Errorf("factory: the factory roles' prompts do not render with this build (fix the file the error "+
			"below names, check it with `magnum factory daemon` in a terminal, then restart the daemon with `magnum factory install`):\n%w", err)
	}
	d.Log.Info("prompts loaded", "files", snap.Files())

	if d.Registry, err = registry.Open(l.FactoryDB(), registry.Options{BeforeMigrate: refuseWhileDaemonRuns(l)}); err != nil {
		return nil, err
	}
	d.closers = append(d.closers, d.Registry.Close)
	if d.Agents, err = store.Open(l.FactoryAgentsDB()); err != nil {
		return nil, fmt.Errorf("factory: agents store: %w", err)
	}
	d.closers = append(d.closers, d.Agents.Close)

	// Every command the factory runs goes through the deny list: no remote
	// console, kubectl exec or gh-ost, whatever wraps it (factory.Guard).
	run := factory.Guard(&execx.Real{Log: app.Printf{Logger: d.Log, Level: slog.LevelInfo, Src: "exec"}}, cfg)
	quiet := &execx.Real{} // the reads of every tick (sysctl) stay out of the log
	d.GitRun = cLocale{run}
	git := gitx.New(d.GitRun)
	git.HTTPSFetch = true
	memory := func(ctx context.Context) engine.MemorySample { return engine.ReadMemory(ctx, quiet, time.Now()) }
	// The factory's panes open where its agents store records them, through
	// the one constructor the review daemon's open through: where [panes]
	// factory says, or, while a move to there waits, where their ids were
	// numbered (moveTo is then the config's destination).
	panes, moveTo, err := factoryPanes(context.Background(), cfg, d.Agents, d.Log)
	if err != nil {
		return nil, fmt.Errorf("factory: %w", err)
	}
	// A role the runtime starts again outside a launch passes the engine's
	// holds too: the engine is built below, on this runtime.
	mayStart := func() (who, what string, ok bool) {
		if d.Engine == nil {
			return "", "", true
		}
		return d.Engine.MayLaunch()
	}
	// A drain for a reboot holds every new prompt (factory/control.go).
	mayPrompt := func() (who, what string, ok bool) {
		if d.Engine == nil {
			return "", "", true
		}
		return d.Engine.MayPrompt()
	}
	// The fixer (the one factory role with an identity) acts as its watch's
	// fix identity: its pane gets that identity's env and its git env.
	ids := newFixerIdentities(cfg, l, run, d.Log)
	d.ids = ids
	// [github] fetch_as_poll: the factory's fetches, clones and ls-remotes
	// go as each repository's poll identity, as the review daemon's do.
	if cfg.GitHub.FetchAsPoll {
		git.FetchAs = ids.fetchAs
	}
	// Magnum's registry, read only: the local review's waits on magnum's
	// rounds, and your overrule of Codex's reading (`magnum resume --tool
	// codex`), which the runtime's launch gate honors as the engine does.
	magnum := factory.NewMagnum(l, cfg)
	// A PR's base and its repository's default branch, for the agents of its
	// fix work (DECISIONS "An agent of the factory compares the project
	// config with its own repository's base").
	var prBase factory.PRBase
	if fixes, ok := magnum.(factory.MagnumFixes); ok {
		prBase = factory.PRBaseOf(fixes, d.Log)
	}
	// The factory's scratch space (root "f" on each copy's volume): its
	// panes' TMPDIR, and its local review rounds' (the same space, so its
	// sweep never takes a folder a round holds). None in a test binary.
	// The Docker stacks its agents start in their folders end before the
	// folders go (agents.Deps.Stacks), with the space.
	var sp *scratch.Space
	var stacks agents.Stacks
	if home := inspHome(); home != "" && !testing.Testing() {
		sp, stacks = scratch.New(scratch.Factory, home), dockerx.New(run)
	}
	// The alert spool ([alerts] spool_dir): the runtime's pauses, the
	// engine's blockers, stalls, waits on you and heartbeat; nil = off.
	alerts := alertspool.New(cfg.Alerts.SpoolDir, alertspool.Factory)
	if d.Runtime, err = runtime.New(runtime.Deps{Config: cfg, Layout: l, Herdr: panes.Agents, Store: d.Agents, Registry: d.Registry,
		Runner: run, Memory: memory, MayStart: mayStart, MayPrompt: mayPrompt, IdentityEnv: ids.env, FixerEnv: identity.FixerEnv(cfg),
		// The roles without an identity act as you: on a server, each owner's
		// gh identity with its own gh_config_dir (gh's default login stays
		// empty there); nil for a Mac's, whose panes keep gh's default login.
		OperatorEnv:   func(repo string) map[string]string { return factory.OperatorPaneEnv(cfg, repo) },
		CodexOverrule: magnum.CodexOverrule, PRBase: prBase, Log: d.Log, Scratch: sp, Stacks: stacks, Binding: panes.Binding, HeldVolume: app.HeldVolume(cfg),
		Alerts: alerts}); err != nil {
		return nil, fmt.Errorf("factory: runtime: %w", err)
	}
	deps := factory.Deps{
		Config: cfg, Layout: l, Registry: d.Registry, Runtime: d.Runtime, Git: git, Run: run, Log: d.Log,
		Memory: memory,
		// The memory hold names what holds the memory: two ps reads, never a kill.
		MemProcs: func(ctx context.Context) ([]factory.MemProc, error) { return factory.ReadMemProcs(ctx, quiet) },
		Disk:     inspDiskFree,
		HerdrUp:  d.Runtime.HerdrUp,
		// Where the panes are, and the move to the config's destination
		// this daemon owes (factory/panes_move.go).
		Panes: panes.Binding,
		// The controls (factory/control.go): the build work.json names, and
		// the machine's boot (control.go: machineBoot), which ends a drain
		// for a reboot.
		Build: engine.CurrentBuild(c.Version, "").Label(),
		Boot:  machineBoot(quiet),
		// The scratch space its agents managers share: the engine counts
		// each of its removals as work a restart would cut.
		Scratch: sp,
		Alerts:  alerts,
	}
	if moveTo != nil {
		deps.PanesMove = factoryPanesMove(cfg, d.Agents, panes.Binding, *moveTo, d.Log)
	}
	// The tickets of intake: the [jira] site's client, reading with curl
	// (the token on stdin, never in a pane).
	if cfg.Jira.On() {
		d.Jira = &jira.Client{Runner: run, URL: cfg.Jira.URL, APIURL: cfg.Jira.APIURL, User: cfg.Jira.User, TokenFile: cfg.Jira.TokenFile}
		deps.Jira = d.Jira
	}
	// The issues of Linear keys: Linear's client when [linear] is on, the
	// key on curl's stdin too; off, a Linear key is never read.
	if cfg.Linear.On() {
		d.Linear = &linear.Client{Runner: run, TokenFile: cfg.Linear.TokenFile}
		deps.Linear = d.Linear
	}
	var copyDBs factory.CopyDatabases
	if my := factoryMySQL(cfg, d.Log); my != nil {
		deps.MySQL, copyDBs = my.Ping, my
		d.closers = append(d.closers, my.Close)
	}
	// The check of the machine's services the copies need (MySQL at the DSN
	// above, the Redis a repository's env names; factory/services.go): a
	// connect and a close, at most once a minute each. Only the daemon wires a
	// real dialer, and a test binary dials nothing.
	if !testing.Testing() {
		deps.Services = services.New(services.Dial, os.Getenv("MAGNUM_MYSQL_DSN"), nil)
		if _, err := services.MySQLAt(os.Getenv("MAGNUM_MYSQL_DSN")); err != nil { // said once, at the start
			d.Log.Warn("the check of the machine's services does not probe the MySQL", "why", err.Error())
		}
	}
	// The guard of a copy sees the panes of the herdr sessions, the others'
	// with their ids prefixed: each session numbers its own from w1, and the
	// agents store knows only the factory's. Your server not running shows
	// the agents herdr saved, which it restores when it starts.
	// A factory in your own session (the same socket) is one session. The
	// local review's rounds open in magnum's review session, in the copies:
	// a pane you open there holds a copy too, so a review session that is
	// neither is a third view (factoryGuard).
	var yours *herdr.Client
	d.Guard, yours = factoryGuard(cfg, panes, d.Runtime.Herdr(), d.Log)
	// The alerts (spec 9.F): magnum's toasts on your session, where your
	// terminal shows them (osascript when herdr cannot, or your session has
	// no socket file), as [herdr] notify allows, each deduplicated in the
	// agents store so a restart repeats none, and pushed through [herdr]
	// urgent_push's program, if any; the tasks' sidebar tokens on the
	// factory's session, where their workspaces are, and its reveal:
	// herdr's alone, so none off herdr.
	d.Notifier = &notify.Notifier{Herdr: yours, Store: d.Agents, Runner: run, Enabled: cfg.Herdr.Notify,
		Log: app.Printf{Logger: d.Log, Level: slog.LevelInfo, Src: "notify"}, UrgentPush: cfg.Herdr.UrgentPush,
		NudgeState: c.Layout.NudgeState()}
	deps.Notifier = d.Notifier
	deps.Phone = factory.PhoneRecord{Heard: c.phoneHeard, Tried: c.recordPhone}
	if panes.Herdr != nil {
		d.Sidebar = &notify.Notifier{Herdr: panes.Herdr, Log: app.Printf{Logger: d.Log, Level: slog.LevelInfo, Src: "notify"}}
		deps.Sidebar, deps.Reveal = d.Sidebar.Sidebar, factoryRevealSession(cfg, panes.Binding.Name, run)
	}
	// The loop's watchdog names the volumes the copies are on when it says
	// a stall (factory/stall.go): read from the mount table, never opened.
	deps.Stall.Volumes = func() []string { return stall.System().Volumes(cfg.FactoryWorkPaths()) }
	d.Copies = factory.NewCopies(cfg, factoryCopySlots(cfg, l, d, run, git, copyDBs, deps.Services), d.Agents, git, run, copyDBs,
		d.Runtime.Herdr().Snapshot, d.Runtime.Owner, d.Runtime, prBase)
	deps.Copies = d.Copies
	// The publish: gh as your gh identity, the one the local review runs as.
	d.GitHub = factory.NewGitHub(cfg, run)
	deps.GitHub = d.GitHub
	// The local review: this build's prompts and judge skill as the review
	// candidate, written once at startup as the prompts are loaded.
	candidate, err := factory.WriteReviewCandidate(l)
	if err != nil {
		return nil, err
	}
	reviewCfg, err := cfg.WithCandidate(candidate)
	if err != nil {
		return nil, fmt.Errorf("factory: review candidate: %w", err)
	}
	deps.Magnum, deps.ReviewCandidate = magnum, candidate
	// The fix lane (factory/fix_lane.go): magnum's registry for the owner
	// rows, the handovers and the records it imports, read only, and the
	// fixer's identity's token kept fresh while its turn runs.
	if fixes, ok := magnum.(factory.MagnumFixes); ok {
		deps.Fixes = fixes
	}
	deps.RefreshIdentity = ids.refresh
	// Its reads of a PR's threads, reviews and conversation on GitHub, as
	// the PR's watch's poll identity (an App reads as itself, a gh identity
	// as you without an inherited token), each client keeping the rate its
	// reads showed for the floor (factory.ThreadClients). The decide posts
	// your replies with the same clients, as your gh identity
	// (factory.PRReplies; fix_decide.go).
	threads := newStagingIdentities(cfg, l, run, d.Log)
	clients := factory.NewThreadClients(threads.named, nil, d.Log)
	deps.Threads, deps.Replies = clients, clients
	// The look's answer of a person's review body whose every thread has
	// its answer, as the fixer's identity, and its review request as the
	// fixer's App, on the same clients (factory.PRSummaries; fix_summary.go).
	deps.Summaries = clients
	// Its reads of a PR's CI for a CI fix (fix_ci.go): the base's checks as
	// the watch's poll identity, the failed jobs and their logs in a batch
	// of Actions calls as [[repo]] ci_dispatch_as, else the poll identity,
	// over a token minted for the batch where that App mints one
	// (DaemonMintsActions), never in a file or a pane.
	deps.CI = factory.NewCIClients(threads.named, threads.sourceOf, cfg.DaemonMintsActions, d.Log)
	// Its merge of a PR's parent (fix_parent.go): every git call through
	// gitx, the PR's base as GitHub names it read as the watch's poll
	// identity on the same clients, and the merge pushed as the fixer App,
	// from the identities its pane acts as: the App's token, or a token of
	// the daemon's own with Workflows for a merge that brings the base's
	// workflow changes, in the push's env alone and released after it.
	deps.MergeGit, deps.Details, deps.Pushes = git, clients, ids
	// Its requests to magnum's daemon (the re-review of the fixer's push,
	// its abort, the PR's attention): the factory's one write into magnum's
	// registry, which never migrates or creates it.
	deps.MagnumRequests = factory.NewMagnumWriter(l)
	// Its rounds open their panes in magnum's review session: a round waits
	// while that does not answer, and the factory opens a named one.
	deps.ReviewHerdrUp, deps.ReviewReveal = factoryReviewSession(reviewCfg, run,
		app.Printf{Logger: d.Log, Level: slog.LevelDebug, Src: "herdr"})
	deps.Review = factory.NewLocalReviewer(evalrun.Deps{Layout: l, Config: reviewCfg, Logger: d.Log, Stderr: io.Discard, Runner: run, Scratch: sp,
		Docker: sp != nil, Warn: func(format string, args ...any) { d.Log.Warn("local review: " + fmt.Sprintf(format, args...)) }})
	// The staging status of the published tasks' PRs, when a repository
	// has staging envs: read only, no deploy.
	if d.Staging = factoryStaging(cfg, l, d.Log); d.Staging != nil {
		deps.Staging = d.Staging
	}
	// The retry of the login shell's PATH while the daemon runs, and the
	// words a claim that finds no executable waits on meanwhile: the read
	// startFactoryDaemon took (d.shell), none for a daemon built alone.
	deps.ShellPATHRetry = d.shellPATHRetry
	deps.ShellPATHPending = func() string { return d.shell.pending() }
	d.deps = deps
	d.Engine = factory.New(deps)
	built = true
	return d, nil
}

// factoryStaging is the factory daemon's staging client
// (factory.NewStaging over internal/staging), when a [[factory.repo]] has
// staging entries, nil otherwise: its git in the mirrors under [staging]
// mirror_dir, through the deny list in the C locale (staging reads git's
// English refusals), logged at debug (it runs every minute); GitHub and the
// fetch's git env as each repository's identity (factory.StagingIdentity,
// stagingIdentities). No resolver, push or commit identity: it deploys
// nothing.
func factoryStaging(cfg *config.Config, l paths.Layout, log *slog.Logger) factory.Staging {
	if !slices.ContainsFunc(cfg.Factory.Repos, func(r config.FactoryRepo) bool { return len(r.Staging) > 0 }) {
		return nil
	}
	run := cLocale{factory.Guard(&execx.Real{Log: app.Printf{Logger: log, Level: slog.LevelDebug, Src: "staging"}}, cfg)}
	ids := newStagingIdentities(cfg, l, run, log)
	return factory.NewStaging(cfg, staging.Deps{
		Git: staging.NewGit(run), GitHub: staging.NewGitHub(ids.client),
		Mirror: staging.MirrorDir(cfg.Staging.MirrorDir), MirrorRoot: staging.MirrorRoot(cfg.Staging.MirrorDir),
		Log: log,
	}, ids.gitEnv)
}

// stagingIdentityTimeout bounds the minting of an App's token for a
// staging fetch, and for the env of the fixer's pane.
const stagingIdentityTimeout = time.Minute

// fixerIdentities is the factory runtime's Deps.IdentityEnv: the GitHub env
// of a declared identity by its name (its app.NewIdentity source, made at
// its first use: an App's env mints its token into its gh config dir, as
// magnum's daemon's does for its fixer), agents.ErrNoIdentity for an
// identity not declared, and app.IdentityEnvError for one whose env cannot
// be made, which is logged. The fixer is the one factory role that carries
// an identity.
type fixerIdentities struct {
	cfg *config.Config
	l   paths.Layout
	run execx.Runner
	log *slog.Logger

	mu  sync.Mutex
	src map[string]identity.Source
}

func newFixerIdentities(cfg *config.Config, l paths.Layout, run execx.Runner, log *slog.Logger) *fixerIdentities {
	return &fixerIdentities{cfg: cfg, l: l, run: run, log: log, src: map[string]identity.Source{}}
}

// source is the identity called name's source, made at its first use;
// false for an identity not declared.
func (f *fixerIdentities) source(name string) (identity.Source, bool) {
	id := f.cfg.IdentityByName(name)
	if id == nil {
		return nil, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	src, ok := f.src[name]
	if !ok {
		src, _ = app.NewIdentity(f.cfg, f.l, f.run, *id)
		f.src[name] = src
	}
	return src, src != nil
}

// refresh keeps the token of the identity called name fresh while a fixer
// acts as it (factory.Deps.RefreshIdentity): its env made again, which for
// an App rewrites its gh config dir, where the fixer's pane reads the
// token, minting a token only when the one it has runs out within 15
// minutes (identity.App.EnsureConfigDir). A fixer's turn may run past the
// token's hour.
func (f *fixerIdentities) refresh(ctx context.Context, name string) error {
	src, ok := f.source(name)
	if !ok {
		return fmt.Errorf("identity %s is not declared", name)
	}
	ctx, cancel := context.WithTimeout(ctx, stagingIdentityTimeout)
	defer cancel()
	if _, err := src.Env(ctx); err != nil {
		return errors.New(execx.Redact(err.Error()))
	}
	return nil
}

var _ factory.FixPushes = (*fixerIdentities)(nil)

// PushEnv is the env of a push of the merge of a PR's parent as the
// fixer identity called name (factory.FixPushes): its App's token, in its
// gh config dir, as its pane's pushes go.
func (f *fixerIdentities) PushEnv(ctx context.Context, name string) (map[string]string, error) {
	src, ok := f.source(name)
	if !ok {
		return nil, fmt.Errorf("identity %s is not declared", name)
	}
	ctx, cancel := context.WithTimeout(ctx, stagingIdentityTimeout)
	defer cancel()
	env, err := src.Env(ctx)
	if err != nil {
		return nil, errors.New(execx.Redact(err.Error()))
	}
	return env, nil
}

// fetchAs is the factory's gitx.Client.FetchAs under [github]
// fetch_as_poll: the env of github.com/<owner>/<repo>'s poll identity
// (config.Config.PollIdentityFor), made as the fixer's pane's (PushEnv: an
// App's token fresh in its gh config dir, a gh identity's own dir); ok
// false for an owner no watch names, or a former identity.
func (f *fixerIdentities) fetchAs(ctx context.Context, owner, repo string) (map[string]string, bool, error) {
	id := f.cfg.PollIdentityFor(owner, repo)
	if id == nil || id.Former {
		return nil, false, nil
	}
	env, err := f.PushEnv(ctx, id.Name)
	if err != nil {
		return nil, false, err
	}
	return env, true, nil
}

// daemonPusher is an identity that mints a token of the daemon's own for
// one push (*identity.App has it).
type daemonPusher interface {
	DaemonPushEnv(ctx context.Context, workflows bool) (map[string]string, func(), error)
}

var _ daemonPusher = (*identity.App)(nil)

// WorkflowsEnv is the env of a push of a merge of a PR's parent that
// brings the base's workflow changes, as the fixer identity called name
// (factory.FixPushes): a token of the daemon's own with Workflows write,
// in the push's env alone (identity.App.DaemonPushEnv), and its release;
// identity.ErrWorkflowsNotGranted passes through, and an identity that
// mints none is factory.ErrNoWorkflowsToken.
func (f *fixerIdentities) WorkflowsEnv(ctx context.Context, name string) (map[string]string, func(), error) {
	src, ok := f.source(name)
	if !ok {
		return nil, nil, fmt.Errorf("identity %s is not declared", name)
	}
	dp, ok := src.(daemonPusher)
	if !ok {
		return nil, nil, factory.ErrNoWorkflowsToken
	}
	ctx, cancel := context.WithTimeout(ctx, stagingIdentityTimeout)
	defer cancel()
	return dp.DaemonPushEnv(ctx, true)
}

// env is the GitHub env of the identity called name (Deps.IdentityEnv).
func (f *fixerIdentities) env(name string) (map[string]string, error) {
	src, ok := f.source(name)
	if !ok {
		return nil, agents.ErrNoIdentity
	}
	ctx, cancel := context.WithTimeout(context.Background(), stagingIdentityTimeout)
	defer cancel()
	env, err := src.Env(ctx)
	if err != nil {
		f.log.Warn("the env of the fixer's identity", "identity", name, "err", execx.Redact(err.Error()))
		return nil, app.IdentityEnvError(name, err)
	}
	return env, nil
}

// stagingIdentities are the identities the staging status reads as, one
// source and GitHub client per identity (app.NewIdentity), made at their
// first use: an App reads as itself, a gh identity as you
// (factory.OperatorReadEnv: your gh config dir, no inherited GitHub token).
// A repository whose identity cannot be found, or whose env cannot be made,
// is logged once while its cause stays the same (numbers aside), again
// after an env that worked.
type stagingIdentities struct {
	cfg *config.Config
	l   paths.Layout
	run execx.Runner
	log *slog.Logger

	mu     sync.Mutex
	src    map[string]identity.Source
	gh     map[string]*github.Client
	env    map[string]map[string]string // a gh identity's env, as made once
	warned map[string]string            // by repository: the cause last logged
}

func newStagingIdentities(cfg *config.Config, l paths.Layout, run execx.Runner, log *slog.Logger) *stagingIdentities {
	return &stagingIdentities{cfg: cfg, l: l, run: run, log: log, src: map[string]identity.Source{}, gh: map[string]*github.Client{},
		env: map[string]map[string]string{}, warned: map[string]string{}}
}

// of is repo's identity's source and client, and its env when it is a gh
// identity's (nil for an App's, which its source makes); ok is false when
// the config names none for it, or a gh identity's env cannot be made.
func (s *stagingIdentities) of(repo string) (identity.Source, *github.Client, map[string]string, bool) {
	id, err := factory.StagingIdentity(s.cfg, repo)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.warnLocked(repo, "the staging status of a repository has no identity", err)
		return nil, nil, nil, false
	}
	src, c, env, err := s.madeLocked(id)
	if err != nil {
		s.warnLocked(repo, "the staging status of a repository has no git env", err)
		return nil, nil, nil, false
	}
	return src, c, env, true
}

// madeLocked is identity id's source and GitHub client, and its env when
// it is a gh identity's (nil for an App's, which its source makes), made
// at their first use and kept, for of and named alike (the review of
// T4a.3a, its P3-12: one maker of both): an App reads as itself, a gh
// identity as you (factory.OperatorReadEnv: your gh config dir, no
// inherited GitHub token), which its client's Env carries. An env that
// cannot be made makes nothing, and the next use tries again; s.mu is
// held.
func (s *stagingIdentities) madeLocked(id config.Identity) (identity.Source, *github.Client, map[string]string, error) {
	if c, ok := s.gh[id.Name]; ok {
		return s.src[id.Name], c, s.env[id.Name], nil
	}
	src, c := app.NewIdentity(s.cfg, s.l, s.run, id)
	if id.Kind != "app" {
		env, err := factory.OperatorReadEnv(context.Background(), id, s.run)
		if err != nil {
			return nil, nil, nil, err
		}
		c.Env, s.env[id.Name] = env, env
	}
	s.src[id.Name], s.gh[id.Name] = src, c
	return src, c, s.env[id.Name], nil
}

// named is the GitHub client of the identity called name, made as of
// makes it (madeLocked): the fix lane's reads of a PR's threads and its
// posts of your replies (factory.ThreadClients: a client of its own, whose
// Meter it sets).
func (s *stagingIdentities) named(name string) (*github.Client, error) {
	id := s.cfg.IdentityByName(name)
	if id == nil {
		return nil, fmt.Errorf("no [[identity]] named %s", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, c, _, err := s.madeLocked(*id)
	if err != nil {
		return nil, errors.New(execx.Redact(err.Error()))
	}
	return c, nil
}

// sourceOf is the source of the identity called name, made as named makes
// its client (madeLocked): an App's mints the CI fix's Actions token
// (factory.CIClients); false when there is none.
func (s *stagingIdentities) sourceOf(name string) (identity.Source, bool) {
	id := s.cfg.IdentityByName(name)
	if id == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src, _, _, err := s.madeLocked(*id)
	return src, err == nil && src != nil
}

// client is staging.Deps' GitHub client of repo: its identity's, nil for
// none.
func (s *stagingIdentities) client(repo string) *github.Client {
	_, c, _, _ := s.of(repo)
	return c
}

// gitEnv is factory.NewStaging's git env: the env of repo's fetch on ctx
// (its Refresh's, which the daemon's stop cancels), its identity's (an
// App's gh config dir with a fresh token, a gh identity's
// OperatorReadEnv), which gh, git's only credential helper, reads its login
// from; nil when there is none, and the fetch then reads nothing.
func (s *stagingIdentities) gitEnv(ctx context.Context, repo string) map[string]string {
	src, _, env, ok := s.of(repo)
	if !ok {
		return nil
	}
	if env == nil {
		ctx, cancel := context.WithTimeout(ctx, stagingIdentityTimeout)
		defer cancel()
		var err error
		if env, err = src.Env(ctx); err != nil {
			s.mu.Lock()
			s.warnLocked(repo, "the staging status of a repository has no git env", err)
			s.mu.Unlock()
			return nil
		}
	}
	s.mu.Lock()
	delete(s.warned, repo) // the next failure says its cause again
	s.mu.Unlock()
	return env
}

// warnLocked logs what about repo, err its cause, once while the cause
// stays the same, its numbers aside; s.mu is held.
func (s *stagingIdentities) warnLocked(repo, what string, err error) {
	msg := execx.Redact(err.Error())
	key := what + ": " + stagingNumbers.ReplaceAllString(msg, "#")
	if s.warned[repo] == key {
		return
	}
	s.warned[repo] = key
	s.log.Warn(what, "repo", repo, "err", msg)
}

// stagingNumbers are the numbers of a cause's words, which change from one
// try to the next (a timeout's seconds, a temporary file's name).
var stagingNumbers = regexp.MustCompile(`[0-9]+(?:[.,][0-9]+)*`)

// factoryRevealer opens the terminal of factoryRevealSession (reveal.Reveal):
// tests see the session it is given and open nothing.
var factoryRevealer = reveal.Reveal

// factoryReveal opens a terminal on the factory's herdr session
// (`herdr --session <herdr_session>`) through internal/reveal, in the
// configured terminal app, in a new window.
func factoryReveal(cfg *config.Config, run execx.Runner) func(ctx context.Context) error {
	return factoryRevealSession(cfg, cfg.FactoryHerdr().Name, run)
}

// factoryRevealSession is factoryReveal of herdr session session: the one
// the factory's panes are in, [factory] herdr_session's but while a move
// from another herdr session waits. nil off macOS, where no herdr client
// opens on a screen (reveal.Reveal runs nothing there).
func factoryRevealSession(cfg *config.Config, session string, run execx.Runner) func(ctx context.Context) error {
	if !execx.OnMac() {
		return nil
	}
	return func(ctx context.Context) error {
		_, err := factoryRevealer(ctx, run, cfg.Terminal, "", reveal.Options{Session: session, NewWindow: true})
		return err
	}
}

// factoryMySQL is the client of the local MySQL server the copies'
// databases live on ($MAGNUM_MYSQL_DSN, else mysqlx's default), when a
// factory repository has databases: the engine pings it, and the copies
// read and verify their databases through it. nil otherwise.
func factoryMySQL(cfg *config.Config, log *slog.Logger) *mysqlx.Client {
	if !slices.ContainsFunc(cfg.Factory.Repos, func(r config.FactoryRepo) bool { return len(r.Databases) > 0 }) {
		return nil
	}
	my, err := mysqlx.Open(os.Getenv("MAGNUM_MYSQL_DSN"))
	if err != nil {
		log.Warn("mysql client unavailable; the factory pings no database", "err", err)
		return nil
	}
	return my
}

// identityKeyEnvs are the variables of the daemon's environment that hold an
// App identity's private key ([[identity]] private_key_env): no copy's
// command inherits them.
func identityKeyEnvs(cfg *config.Config) []string {
	var out []string
	for _, id := range cfg.Identities {
		if id.PrivateKeyEnv != "" {
			out = append(out, id.PrivateKeyEnv)
		}
	}
	return out
}
