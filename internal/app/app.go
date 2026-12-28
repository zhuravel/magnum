// Package app wires magnum's components from config.toml: the store, the
// subprocess runner (wrapped in execx.DryRun under --dry-run), the herdr,
// GitHub, MySQL and git clients, the identities, and the slots, inventory,
// agents, pipeline, cleanup and notify layers built on top of them. The daemon
// (package engine) and the CLI share one App per process.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/cleanup"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/linear"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/herdrterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// Options tune New.
type Options struct {
	// DryRun wraps the runner in execx.DryRun, puts slots in dry-run mode,
	// disables toasts and opens a private copy of the registry, so nothing
	// outside the process changes.
	DryRun bool
	// Daemon marks the process as the daemon, which owns daemon.log rotation.
	// Any other process (CLI commands) appends to daemon.log without ever
	// rotating it.
	Daemon bool
	// Logger replaces the default logger (JSON to state/logs/daemon.log,
	// rotated by size when Daemon is set, plus text to Stderr). Under DryRun
	// the default logs to Stderr only.
	Logger *slog.Logger
	// Stderr receives human-readable logs; nil means os.Stderr when it is a
	// terminal (or always under DryRun).
	Stderr io.Writer
	// LogLevel defaults to info.
	LogLevel slog.Leveler
	// Runner replaces the real subprocess runner (tests).
	Runner execx.Runner
	// MySQLDSN defaults to $MAGNUM_MYSQL_DSN, else mysqlx.DefaultDSN.
	MySQLDSN string
	// HTTPClient and Getenv are passed to App identities (tests). A nil
	// HTTPClient means the [github] transport client (see githubHTTPClient).
	HTTPClient *http.Client
	Getenv     func(string) string
	// HerdrSocket overrides the socket of the herdr session magnum's panes
	// are in (tests).
	HerdrSocket string
	// Backends opens the panes' terminal where the binding is not herdr's
	// (OpenPanesWith): tests give terminaltest fakes; nil is the adapters,
	// rexterm and hcterm.
	Backends Backends
	// Panes is a tagged App's own destination of its panes, in place of the
	// configured review panes (ReviewPanes): `magnum eval run --panes`'s
	// scratch one (herdr-core's space eval, Rex's session eval). Zero = the
	// review panes. An untagged App refuses one: the daemon and the CLI open
	// their panes where the registry's ids came from (panesBinding).
	Panes terminal.Endpoint
	// AgentTag tags the agents this App starts (agents.Deps.Tag,
	// pipeline.Runner.AgentTag) and turns its toasts off: magnum eval uses
	// "eval" with a scratch layout, so its rounds never meet the PR's own
	// agents or notify like a real review.
	AgentTag string
	// Mise is the mise executable that runs the pool's scripts: the slots
	// manager's (slots.Deps.Mise) and the readiness step's reset_db commands'
	// (pipeline.Runner.Mise). "" means "mise" on PATH.
	Mise string
	// BeforeMigrate is store.Options.BeforeMigrate for the real registry
	// (the CLI refuses to migrate it under a running daemon); a dry-run copy
	// migrates freely.
	BeforeMigrate func(from, to int) error
	// HookSocket is the socket of the daemon's hook listener, which the
	// daemon command started under the daemon lock before New
	// (engine.ClaimDaemon): the agents manager gives every pane it makes
	// the socket and the binary (agents.Deps.HookSocket). "" = no listener,
	// and no pane gets either: the CLI, a dry run, a tagged App, a daemon
	// whose socket path is too long or whose listener failed.
	HookSocket string
	// Scratch is the daemon's scratch space (scratch.New): the review
	// daemon's ("r"), set by the daemon command, or the factory's ("f") for
	// its local review rounds' App (evalrun.Deps.Scratch). The agents
	// manager gives every pane it makes its folder there as TMPDIR
	// (agents.Deps.Scratch). nil = none: the CLI, a dry run, an eval
	// replay.
	Scratch *scratch.Space
	// Docker has the agents manager end, before a scratch folder goes, the
	// Docker stacks an agent started in it (agents.Deps.Stacks: dockerx over
	// the App's runner). The daemons set it with Scratch; false: the CLI, a
	// dry run, a test, an eval replay, which never reach Docker.
	Docker bool
	// Services is the check of the machine's services (internal/services)
	// the review daemon's command makes with the real dialer: the engine
	// holds the work a down service needs (engine.Deps.Services), and the
	// slots' release asks it before it breaks a slot whose reload failed
	// (slots.Deps.ServiceDown). nil = none: the CLI, a dry run, a test, an
	// eval replay, which check nothing and hold nothing.
	Services *services.Checker
	// Work reads, for a tagged App, the Codex sessions of the work its
	// rounds review outside its own registry (an eval replay's PR: PRSessions;
	// a local round's task or PR work: the factory's), which its agents
	// manager's gate reads with its own registry's before every Codex start
	// and text (agents.Deps.Refusals, refusals.go). A tagged App without it
	// starts and types nothing on Codex. An untagged App reads its own
	// registry's sessions of the PR and the factory's, and takes none.
	Work func(ctx context.Context) ([]agents.WorkSession, error)
}

// App is the wired set of components one process uses.
type App struct {
	Config *config.Config
	Layout paths.Layout
	Store  *store.Store
	// Runner is the subprocess runner every component shares; under DryRun it
	// is DryRunner.
	Runner    execx.Runner
	DryRunner *execx.DryRun // non-nil under DryRun: the planned mutating commands
	DryRun    bool
	// AgentTag is Options.AgentTag.
	AgentTag string
	// Mise is Options.Mise.
	Mise string
	// Scratch is Options.Scratch, the agents manager's scratch space.
	Scratch *scratch.Space
	// Stacks are the machine's Docker stacks under Options.Docker (no dry
	// run), nil otherwise: the agents manager's (agents.Deps.Stacks), and
	// the memory hold's names of the stacks still up (engine.MachineProcs).
	Stacks agents.Stacks
	// Services is Options.Services, the check of the machine's services.
	Services *services.Checker
	// HookSocket is Options.HookSocket: the pane agents' managers the
	// engine makes (engine.FromApp) take it too.
	HookSocket string
	// HookFailures carries the StopFailures its agents managers' hooks
	// proved (SendHookFailure, agents.Deps.HookFailure) to the engine,
	// which handles them on a goroutine of its own; nil without a hook
	// socket.
	HookFailures chan HookFailure
	// Signal is the agents managers' (agents.Deps.Signal): the App's own and
	// the pane agents' (engine.FromApp). New sets syscall.Kill.
	Signal func(pid int, sig syscall.Signal) error

	// Panes is the stack of magnum's panes (OpenPanes) on their binding,
	// where the registry's ids came from (Panes.Binding): its Agents is the
	// one the agents, the rounds' keys, the engine and the slot guard
	// drive, bound to the App's agents manager's names (agents.Manager.Herdr).
	Panes Panes
	// Router drives the review panes of the watches whose [[watch]] panes
	// routes them apart from the daemon's binding (bridge S13), beside it:
	// Panes.Agents is then the Router, its ids of a routed destination
	// prefixed. Nil when no watch routes its panes, and on a tagged App.
	Router *Router
	// backends is Options.Backends, which BindPanes opens a place with.
	backends Backends
	// refusals is the agents manager's reader: the untagged App's
	// reviewReader, a tagged App's workReader over Options.Work (nil
	// without it: no Codex start or text).
	refusals agents.WorkReader
	// Herdr is Panes.Herdr, herdr's client of the panes' session: nil off
	// herdr, where the herdr-only features (focus, the reveal, sidebar
	// tokens, popups) skip. PaneSession is that session, the binding as
	// herdr names it; zero off herdr.
	Herdr       *herdr.Client
	PaneSession herdr.Session
	// Terminal is Panes.Terminal, the panes through the terminal seam: on
	// herdr it wraps Herdr, the same client of the same server. `magnum
	// watch` reads through it.
	Terminal terminal.Backend
	// Yours is a client of your herdr session ([herdr] socket), nil while
	// the panes are in it (Herdr is then yours): a binding comparison, so
	// panes on another backend never are.
	Yours *herdr.Client
	// Guard is the herdr the slot guard and the inventory read: the panes'
	// (Panes.Agents) and yours, its ids prefixed (herdr.GuardView), so your
	// agents and consoles in a checkout hold it wherever magnum's panes are.
	Guard herdr.GuardView
	// GitHub returns the gh client acting as the named identity (nil for an
	// unknown name). Clients are created once and shared.
	GitHub     func(identity string) *github.Client
	Identities map[string]identity.Source
	// MySQL is the local DBngin client. mysqlx.Open never connects, so it is
	// non-nil even while MySQL is down (calls then fail and consumers degrade);
	// Ping probes it. Nil only when the DSN is invalid.
	MySQL *mysqlx.Client
	Git   *gitx.Client

	Slots     *slots.Manager
	Inventory *inventory.Scanner
	Agents    *agents.Manager
	// Pipeline holds one round runner per identity name (its GitHub client
	// acts as that identity).
	Pipeline map[string]*pipeline.Runner
	Cleanup  *cleanup.Planner
	// Notify toasts in your session (Yours, else Herdr; osascript with
	// neither): the one you look at. Sidebar labels magnum's workspaces
	// (herdr's sidebar tokens) in the panes' session; nil off herdr.
	Notify  *notify.Notifier
	Sidebar *notify.Notifier

	Logger *slog.Logger
	// LogRepeats counts Logger's repeated warnings for the engine's tick;
	// nil outside the daemon and with Options.Logger.
	LogRepeats *LogRepeats

	storePath string
	closers   []func() error
	// gh is filled by New and read-only afterwards, so it needs no lock.
	gh map[string]*github.Client
}

// New builds the App: it creates the state tree, opens the store (a private
// copy under DryRun), builds every client from cfg and wires the layers.
func New(cfg *config.Config, layout paths.Layout, opts Options) (*App, error) {
	if cfg == nil {
		return nil, errors.New("app: config is required")
	}
	if !layout.Valid() {
		layout = cfg.Layout
	}
	if err := layout.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("app: state dirs: %w", err)
	}
	a := &App{Config: cfg, Layout: layout, DryRun: opts.DryRun, gh: map[string]*github.Client{}}
	ok := false
	defer func() {
		if !ok {
			_ = a.Close()
		}
	}()

	if err := a.initLogger(opts); err != nil {
		return nil, err
	}

	// Store (a scratch copy under dry-run, so decisions can be recorded
	// without touching the real registry).
	a.storePath = layout.DB()
	if opts.DryRun {
		p, cleanupCopy, err := copyStore(context.Background(), layout.DB())
		if err != nil {
			return nil, fmt.Errorf("app: dry-run store copy: %w", err)
		}
		a.storePath = p
		a.closers = append(a.closers, cleanupCopy)
	}
	sopts := store.Options{}
	if !opts.DryRun {
		sopts.BeforeMigrate = opts.BeforeMigrate
	}
	st, err := store.OpenWith(a.storePath, sopts)
	if err != nil {
		return nil, fmt.Errorf("app: %w", err)
	}
	a.Store = st
	a.closers = append(a.closers, st.Close)

	// Runner.
	base := opts.Runner
	if base == nil {
		base = &execx.Real{Log: Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "exec"}}
	}
	a.Runner = base
	if opts.DryRun {
		a.DryRunner = &execx.DryRun{Inner: base, Out: Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "dry-run"}}
		a.Runner = a.DryRunner
	} else if opts.Docker {
		a.Stacks = dockerx.New(a.Runner)
	}

	// Clients.
	binding, err := panesBinding(context.Background(), st, layout, cfg, opts.AgentTag, opts.Panes)
	if err != nil {
		return nil, fmt.Errorf("app: %w", err)
	}
	if opts.HerdrSocket != "" {
		binding.Socket = opts.HerdrSocket
	}
	herdrLog := Printf{Logger: a.Logger, Level: slog.LevelDebug, Src: "herdr"}
	a.backends = opts.Backends
	if a.Panes, err = OpenPanesWith(cfg, binding, herdrLog, opts.Backends); err != nil {
		return nil, fmt.Errorf("app: %w", err)
	}
	a.Herdr, a.Terminal = a.Panes.Herdr, a.Panes.Terminal
	if a.Herdr != nil {
		a.PaneSession = HerdrSession(binding)
	}
	if opts.AgentTag == "" {
		if err := a.route(context.Background(), herdrLog); err != nil {
			return nil, fmt.Errorf("app: %w", err)
		}
	}
	if !binding.Same(cfg.YourPanes()) {
		a.Yours = &herdr.Client{Socket: cfg.Herdr.Socket, Logger: herdrLog}
	}
	a.Git = gitx.New(a.Runner)
	a.Git.HTTPSFetch = true // fetch over HTTPS through gh, independent of the user's SSH agent
	dsn := opts.MySQLDSN
	if dsn == "" {
		dsn = os.Getenv("MAGNUM_MYSQL_DSN")
	}
	if my, err := mysqlx.Open(dsn); err != nil {
		a.Logger.Warn("mysql client unavailable", "err", err)
	} else {
		a.MySQL = my
		a.closers = append(a.closers, my.Close)
	}

	// Identities and their gh clients. A former identity gets neither: it
	// is declared for its PRs' former logins alone, and nothing mints,
	// checks or polls as it.
	a.Identities = map[string]identity.Source{}
	for _, id := range cfg.Identities {
		if id.Former {
			continue
		}
		a.Identities[id.Name], a.gh[id.Name] = newIdentity(cfg, layout, a.Runner, opts.HTTPClient, opts.Getenv, id)
	}
	a.GitHub = a.githubFor
	if cfg.GitHub.FetchAsPoll {
		a.Git.FetchAs = a.fetchAs
	}

	a.AgentTag, a.Mise, a.HookSocket, a.Scratch, a.Services = opts.AgentTag, opts.Mise, opts.HookSocket, opts.Scratch, opts.Services
	switch {
	case opts.AgentTag == "":
		a.refusals = reviewReader(a.Store, layout)
	case opts.Work != nil:
		a.refusals = workReader(a.Store, opts.Work)
	}
	if a.Services != nil { // said once, at the start: the check probes no MySQL it must not (off loopback) or cannot dial
		if _, err := services.MySQLAt(dsn); err != nil {
			a.Logger.Warn("the check of the machine's services does not probe the MySQL", "why", err.Error())
		}
	}
	if a.HookSocket != "" {
		a.HookFailures = make(chan HookFailure, hookFailureQueue)
	}
	a.wire()
	ok = true
	return a, nil
}

// NewIdentity is identity id's source and the GitHub client that acts as it
// over run, as New makes them for each [[identity]] of cfg, for a process
// that builds no App (the factory daemon): an App's mints its installation
// tokens into its gh config dir (layout's), which its client names, and
// mints again on a 401; a gh identity's is your own gh login. The App's
// REST calls go as [github] transport says, and its private key is read
// from the process's environment when private_key_env names it.
func NewIdentity(cfg *config.Config, layout paths.Layout, run execx.Runner, id config.Identity) (identity.Source, *github.Client) {
	return newIdentity(cfg, layout, run, nil, nil, id)
}

// newIdentity is NewIdentity with the App's REST client (httpClient; nil:
// githubHTTPClient's) and the read of its key (getenv; nil: os.Getenv)
// given.
func newIdentity(cfg *config.Config, layout paths.Layout, run execx.Runner, httpClient *http.Client, getenv func(string) string,
	id config.Identity) (identity.Source, *github.Client) {
	if id.Kind != "app" {
		env := map[string]string{}
		if id.GHConfigDir != "" { // its own login: the dir, the daemon's GitHub tokens blanked
			env = identity.DirEnv(id, layout)
		}
		return identity.NewGH(id, run), &github.Client{Run: run, Env: env}
	}
	httpClient = githubHTTPClient(cfg.GitHub.Transport, run, httpClient, layout, id.Name)
	app := identity.NewApp(id, layout, httpClient, getenv, nil, identity.WithRunner(run),
		identity.WithRepos(identity.WatchedRepos(cfg, id.Name)...), identity.WithFixer(identity.FixRepos(cfg, id.Name)...),
		identity.WithKeyBrokerUnits(identity.BrokerUnits(cfg)...))
	// A 401 means the installation token was revoked: mint a new one and
	// retry the call once.
	return app, &github.Client{Run: run, Reauth: app.Reauth, Env: map[string]string{
		"GH_CONFIG_DIR": app.ConfigDir(), "GH_TOKEN": "", "GITHUB_TOKEN": ""}}
}

// fetchAs is the app's gitx.Client.FetchAs under [github] fetch_as_poll:
// the env of github.com/<owner>/<repo>'s poll identity
// (config.Config.PollIdentityFor), an App's with its token fresh in its gh
// config dir, a gh identity's own dir; ok false for an owner no watch
// names, or an identity the app did not build (a former one).
func (a *App) fetchAs(ctx context.Context, owner, repo string) (map[string]string, bool, error) {
	id := a.Config.PollIdentityFor(owner, repo)
	if id == nil {
		return nil, false, nil
	}
	src := a.Identities[id.Name]
	if src == nil {
		return nil, false, nil
	}
	env, err := src.Env(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("identity %s: %w", id.Name, err)
	}
	return env, true, nil
}

// githubHTTPClient is the client App identity name uses for its own REST
// calls (JWT, installation token, installation checks). By default those
// calls run as `gh api` through run, so they get the same redacted exec log
// lines as every other gh call and pass outbound firewalls that only allow
// gh, each over a gh config dir of its own in layout's gh root (never the
// operator's ~/.config/gh, nor the App's, which its panes can write); with
// [github] transport = "direct" (nil here) identity.NewApp falls back to
// its 30 s net/http client. override (tests) wins.
func githubHTTPClient(transport string, run execx.Runner, override *http.Client, layout paths.Layout, name string) *http.Client {
	if override != nil {
		return override
	}
	if transport == "direct" {
		return nil
	}
	return identity.NewGhClient(run, layout.GhRoot(), name)
}

func (a *App) initLogger(opts Options) error {
	if opts.Logger != nil {
		a.Logger = opts.Logger
		return nil
	}
	stderr := opts.Stderr
	if stderr == nil && (opts.DryRun || Interactive(os.Stderr)) {
		stderr = os.Stderr
	}
	var file io.Writer
	if !opts.DryRun {
		lf, err := openDaemonLog(a.Layout.DaemonLog(), opts.Daemon)
		if err != nil {
			return fmt.Errorf("app: %w", err)
		}
		a.closers = append(a.closers, lf.Close)
		file = lf
	}
	a.Logger = NewLogger(file, stderr, opts.LogLevel)
	if opts.Daemon {
		a.LogRepeats = NewLogRepeats()
		a.Logger = slog.New(a.LogRepeats.Handler(a.Logger.Handler()))
	}
	return nil
}

// keyEnvs are the identities' private_key_env names: the variables of the
// daemon's environment that hold an App's private key.
func keyEnvs(ids []config.Identity) []string {
	var out []string
	for _, id := range ids {
		if id.PrivateKeyEnv != "" {
			out = append(out, id.PrivateKeyEnv)
		}
	}
	return out
}

// wire builds the layers on top of the clients.
func (a *App) wire() {
	cfg := a.Config
	var my slots.MySQL
	var invMy inventory.MySQL
	var cleanMy cleanup.MySQL
	if a.MySQL != nil {
		my, invMy, cleanMy = a.MySQL, a.MySQL, a.MySQL
	}
	// The agents manager first: the others read its agents through the
	// herdr it binds to its registry (agents.Manager.Herdr; on herdr the
	// same client).
	a.Signal = syscall.Kill
	a.Agents = agents.New(agents.Deps{
		Herdr: a.Panes.Agents, Store: a.Store, Runner: a.Runner, Config: cfg, Layout: a.Layout, Tag: a.AgentTag,
		IdentityEnv: a.identityEnv, FixerEnv: identity.FixerEnv(cfg), Log: Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "agents"},
		Toast:        a.toastAsync,
		Signal:       a.Signal, // StopShell's, for a command it proved its own
		SkipGoneDirs: true,
		HookSocket:   a.HookSocket, // the panes' MAGNUM_HOOK_SOCKET while the daemon listens
		HookFailure:  a.hookFailure(),
		Scratch:      a.Scratch,       // the panes' TMPDIR on their checkout's volume
		Stacks:       a.Stacks,        // the Docker stacks an agent started in a folder end before it goes
		HeldVolume:   HeldVolume(cfg), // a launch that timed out on Rex or herdr-core names the volume grant
		Refusals:     a.refusals,      // the work's Codex sessions, read before every Codex start and text
		// [daemon] test_workers: the test runners' worker cap in every pane.
		TestEnv: cfg.Daemon.TestWorkerEnv(),
	})
	a.Panes.Agents = a.Agents.Herdr()
	if r, ok := a.Panes.Agents.(*Router); ok {
		a.Router = r // bound to the manager's names, so an agent is found by its name
	}
	a.Guard = herdr.GuardView{Own: a.Panes.Agents}
	if a.Yours != nil {
		a.Guard.Yours = a.Yours
	}
	serviceDown := a.Services.PoolsDown(cfg) // a reload that failed while a service of the machine is down breaks no slot
	a.Slots = slots.New(slots.Deps{
		Store: a.Store, Run: a.Runner, Git: a.Git, MySQL: my,
		Snapshot: a.Guard.Snapshot, ProcessInfo: a.Guard.ProcessInfo,
		Layout: a.Layout, Log: Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "slots"},
		Repos: cfg.Repos, DryRun: a.DryRun, Mise: a.Mise, SecretEnv: keyEnvs(cfg.Identities), ServiceDown: serviceDown,
		Readiness: cfg.ReadinessFor,
	})
	var invGH inventory.GitHub
	if c := a.pollClient(); c != nil {
		invGH = c
	}
	a.Inventory = &inventory.Scanner{
		Store: a.Store, Git: a.Git, MySQL: invMy, Herdr: a.Guard, GitHub: invGH,
		Runner: a.Runner, Config: cfg,
	}
	// One Jira client and one Linear client for every identity's rounds,
	// each made when its table is on (either without the other): a token
	// file problem warns once per daemon start (WarnTokenFile).
	var tickets, linearTickets pipeline.Tickets
	if cfg.Jira.On() {
		tickets = &jira.Client{Runner: a.Runner, URL: cfg.Jira.URL, APIURL: cfg.Jira.APIURL, User: cfg.Jira.User, TokenFile: cfg.Jira.TokenFile}
	}
	if cfg.Linear.On() {
		linearTickets = &linear.Client{Runner: a.Runner, TokenFile: cfg.Linear.TokenFile}
	}
	a.Pipeline = map[string]*pipeline.Runner{}
	for name, src := range a.Identities {
		a.Pipeline[name] = &pipeline.Runner{
			Tickets: tickets, Linear: linearTickets,
			Agents: a.Agents, GitHub: a.gh[name], Git: a.Git, Exec: a.Runner, Keys: a.Panes.Agents,
			Store: a.Store, Identity: src, SelfLogin: selfLogin(cfg, name),
			Config: cfg, Layout: a.Layout, AgentTag: a.AgentTag, Mise: a.Mise,
			Logger: Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "pipeline"},
			Ended:  a.Agents.Ended, // a turn's wait ends with the observe pass that ended its run
		}
	}
	a.Cleanup = &cleanup.Planner{
		Store: a.Store, Slots: a.Slots, Inventory: a.Inventory, MySQL: cleanMy, Git: a.Git,
		Runner: a.Runner, Config: cfg, Park: a.Agents.ParkClosingPanes,
		Log: Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "cleanup"},
	}
	// Toasts show in your herdr session, else in the panes' while they are
	// in yours; with neither (panes off herdr, and no session of yours) a
	// Notifier with no herdr goes to osascript. A session of yours with no
	// socket file (no herdr server of yours, as once the panes run on
	// herdr-core) is none too: the Notifier finds that out per toast, so
	// a.Yours stays the slot guards' read of the agents herdr saved there.
	// An urgent toast also runs [herdr] urgent_push's program, if any.
	var toasts notify.HerdrClient
	switch {
	case a.Yours != nil:
		toasts = a.Yours
	case a.Herdr != nil:
		toasts = a.Herdr
	}
	notifyLog := Printf{Logger: a.Logger, Level: slog.LevelInfo, Src: "notify"}
	a.Notify = &notify.Notifier{
		Herdr: toasts, Store: a.Store, Runner: a.Runner,
		Enabled:    cfg.Herdr.Notify && !a.DryRun && a.AgentTag == "",
		Log:        notifyLog,
		UrgentPush: cfg.Herdr.UrgentPush,
		NudgeState: a.Layout.NudgeState(),
	}
	if a.Herdr != nil { // sidebar tokens are herdr's alone
		a.Sidebar = &notify.Notifier{Herdr: a.Herdr, Log: notifyLog}
	}
}

// panesBinding is where the App opens magnum's panes. A tagged App (an
// eval replay, the factory's local review) runs on a registry of its own
// and opens them in the destination it is given (Options.Panes, own:
// `magnum eval run --panes`'s scratch one, found by its label), else where
// the config puts the review panes (reviewPanesBound: by the review
// registry's ids of them). The untagged one, on the real registry (the
// daemon, the CLI), opens them where the registry's ids came from
// (RecordedPanes), your herdr session when it records none, as every build
// before the record: each server numbers its own ids, and only the daemon's
// move, which parks every session first, takes the panes where the config
// says; it refuses a destination of its own.
func panesBinding(ctx context.Context, st *store.Store, layout paths.Layout, cfg *config.Config, tag string, own terminal.Endpoint) (terminal.Endpoint, error) {
	switch {
	case tag != "" && own != (terminal.Endpoint{}):
		return own, nil
	case tag != "":
		return reviewPanesBound(ctx, layout, cfg), nil
	case own != (terminal.Endpoint{}):
		return terminal.Endpoint{}, fmt.Errorf("a destination of the panes (%s %s) is a tagged App's alone: an untagged one opens its "+
			"panes where the registry's ids came from", own.BackendName(), own.Name)
	}
	b, ok, err := RecordedPanes(ctx, st)
	if err != nil || !ok {
		return cfg.YourPanes(), err
	}
	return b, nil
}

// reviewPanesBound is where the config puts the review panes (ReviewPanes)
// with the review registry's ids of them: a record there of the same place
// (Same) lends its Scope and Instance, so a tagged App reaches the review
// daemon's Rex session by its full id and its herdr-core core by its id,
// never by a label two sessions could share. The review registry is the
// install's (layout without its Scratch: the App's own registry is a
// scratch one), read through a handle that writes nothing (no migration
// either), and never made when it is missing. A record of another place,
// none, or a registry that cannot be read leave the place unbound, found
// by its label as before.
func reviewPanesBound(ctx context.Context, layout paths.Layout, cfg *config.Config) terminal.Endpoint {
	b := cfg.ReviewPanes()
	layout.Scratch = ""
	if !fsx.Exists(layout.DB()) {
		return b
	}
	review, err := store.OpenWith(layout.DB(), store.Options{QueryOnly: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the review registry is at schema %d, this build's is %d", from, to)
	}})
	if err != nil {
		return b
	}
	defer review.Close()
	if rec, ok, err := RecordedPanes(ctx, review); err == nil && ok && rec.Same(b) {
		b.Scope, b.Instance = rec.Scope, rec.Instance
	}
	return b
}

// RecordedPanes is the binding a registry records (store.KVHerdrPanes),
// where its ids came from: the review daemon's registry, and the factory's
// agents store. False when it records none. A record that names no
// destination (no name, a socket that is not absolute) or a backend this
// build does not have is an error: the ids could be any server's.
func RecordedPanes(ctx context.Context, st *store.Store) (terminal.Endpoint, bool, error) {
	v, ok, err := st.GetKV(ctx, store.KVHerdrPanes)
	if err != nil || !ok {
		return terminal.Endpoint{}, false, err
	}
	b, err := ParsePanes(v)
	return b, err == nil, err
}

// ParsePanes reads a record of kv store.KVHerdrPanes (RecordedPanes): an
// old herdr record, {"name","socket"}, is a herdr binding. One that names no
// destination or a backend this build does not have is an error.
func ParsePanes(raw string) (terminal.Endpoint, error) {
	var b terminal.Endpoint
	if err := json.Unmarshal([]byte(raw), &b); err != nil || b.Name == "" || !filepath.IsAbs(b.Socket) {
		return terminal.Endpoint{}, fmt.Errorf("kv %s names no destination of magnum's panes (%q): the registry's ids are no "+
			"known server's", store.KVHerdrPanes, raw)
	}
	if !slices.Contains([]string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore}, b.BackendName()) {
		return terminal.Endpoint{}, fmt.Errorf("kv %s names backend %q, which this build does not have: the registry's ids "+
			"are its server's", store.KVHerdrPanes, b.Backend)
	}
	return b, nil
}

// HerdrSession is herdr's session of a herdr binding: its name and socket.
func HerdrSession(b terminal.Endpoint) herdr.Session {
	return herdr.Session{Name: b.Name, Socket: b.Socket}
}

// Panes is one daemon's stack of magnum's panes, as OpenPanes opens it on
// a binding: the review daemon's (App.Panes), the factory's, a tagged
// App's (an eval replay, the factory's local review).
type Panes struct {
	// Herdr is herdr's client of the binding's session; nil off herdr,
	// where the herdr-only features (the window a daemon opens on its
	// session, sidebar tokens, popups, the server's stop) skip, and a pane
	// is focused and its app raised through Terminal instead (Show).
	Herdr *herdr.Client
	// Terminal is the binding through the terminal seam: herdrterm over
	// Herdr on herdr, rexterm or hcterm off it.
	Terminal terminal.Backend
	// Agents is what the agents layer drives (agents.Herdr): Herdr on
	// herdr; off it the terminal bridge over Terminal (herdrshim), which
	// knows an agent's name only once an agents.Manager binds it to its
	// registry, as agents.New does (agents.Manager.Herdr: App.Panes holds
	// the App's manager's).
	Agents agents.Herdr
	// Binding is where the panes are.
	Binding terminal.Endpoint
	// Window is how you open the window of the app that shows the panes,
	// in the words Show's note gives when it cannot focus a pane: on
	// herdr-core the Herdr app window on [herdr_core] app_home, by its
	// command (HerdrWindow) at the binding's core session's own socket,
	// else the core and the home to open one on (herdrWindowNote); "" for
	// none (herdr, Rex, no app_home).
	Window string
	// yours says that your own machine shows the panes (OnYourMachine).
	yours bool
}

// Backends opens the terminal of a binding off herdr (OpenPanesWith).
type Backends func(cfg *config.Config, b terminal.Endpoint) (terminal.Backend, error)

// OpenPanes opens the stack of magnum's panes on binding b, the one place
// both daemons do (New for the review daemon, a tagged App and the CLI;
// the factory daemon for its runtime): on herdr, herdr's client of b's
// session, which the layers drive as every build did, and the same client
// through the terminal seam; on Rex or herdr-core their adapter (rexterm
// through [rex] binary, hcterm) and the terminal bridge over it. log gets
// herdr's client's calls. A binding of a backend this build does not have
// opens nothing.
func OpenPanes(cfg *config.Config, b terminal.Endpoint, log execx.Logger) (Panes, error) {
	return OpenPanesWith(cfg, b, log, nil)
}

// OpenPanesWith is OpenPanes with the terminal off herdr opened by open (nil:
// the adapters, openAdapter): tests give terminaltest fakes, so no Rex or
// herdr-core server is ever reached.
func OpenPanesWith(cfg *config.Config, b terminal.Endpoint, log execx.Logger, open Backends) (Panes, error) {
	switch b.BackendName() {
	case terminal.BackendHerdr:
		c := &herdr.Client{Socket: b.Socket, Logger: log}
		return Panes{Herdr: c, Terminal: herdrterm.New(c, HerdrSession(b)), Agents: c, Binding: b}, nil
	case terminal.BackendRex, terminal.BackendHerdrCore:
	default:
		return Panes{}, fmt.Errorf("magnum's panes are bound to backend %q, which this build does not have", b.Backend)
	}
	if open == nil {
		open = openAdapter
	}
	t, err := open(cfg, b)
	if err != nil {
		return Panes{}, fmt.Errorf("open magnum's panes in %s %s: %w", b.BackendName(), b.Name, err)
	}
	p := Panes{Terminal: t, Agents: herdrshim.New(t, herdrshim.Options{Programs: agentPrograms(cfg)}), Binding: b}
	if b.BackendName() == terminal.BackendHerdrCore {
		p.Window = herdrWindowNote(b.Socket, cfg.HerdrCore.AppHome)
	}
	return p, nil
}

// BindPanes binds place b of magnum's panes to its server's own ids of it
// (terminal.Binder), through its adapter, which open opens (nil: the
// adapters, openAdapter): Rex's session by its full id (Scope), found by
// its label or made, a label two sessions share refused, and a session the
// binding names that is gone ErrGone; herdr-core's core by its id
// (Instance). A place on herdr binds nothing, and nothing is opened for it.
// The review daemon's move records the place it gives (engine's
// Deps.BindPanes), so its ids are good only there.
func BindPanes(ctx context.Context, cfg *config.Config, b terminal.Endpoint, open Backends) (terminal.Endpoint, error) {
	if b.BackendName() == terminal.BackendHerdr {
		return b, nil
	}
	if open == nil {
		open = openAdapter
	}
	t, err := open(cfg, b)
	if err != nil {
		return terminal.Endpoint{}, fmt.Errorf("open %s to bind it: %w", b.Where(), err)
	}
	bd, ok := t.(terminal.Binder)
	if !ok {
		return terminal.Endpoint{}, fmt.Errorf("the %s adapter cannot bind %s to its server's ids", b.BackendName(), b.Where())
	}
	return bd.Bind(ctx)
}

// BindPanes is the package's BindPanes on the App's config, opening the
// place as the App opens its panes (Options.Backends).
func (a *App) BindPanes(ctx context.Context, b terminal.Endpoint) (terminal.Endpoint, error) {
	return BindPanes(ctx, a.Config, b, a.backends)
}

// herdrApp is the Herdr app by the name `open -a` takes, which
// LaunchServices finds wherever the app is (/Applications, ~/Applications).
const herdrApp = "Herdr"

// HerdrWindow is the command that opens the Herdr app window whose home is
// home (~ expanded) on herdr-core session session (`open -n -a Herdr --env
// HC_SESSION=<session> --env HERDR_APP_HOME=<home>`, each quoted for a
// shell): the window magnum's panes show in, which only you open. The app
// follows HC_SESSION alone, to the session's own socket
// (config.HerdrCoreSocket), so the command reaches a core at no other
// socket. "" with no home or no session: the app would open on its own home
// or core session, which are yours.
func HerdrWindow(session, home string) string {
	if session == "" || home == "" {
		return ""
	}
	return "open -n -a " + herdrApp + " --env HC_SESSION=" + execx.ShellQuote(session) +
		" --env HERDR_APP_HOME=" + execx.ShellQuote(paths.Expand(home))
}

// herdrWindowNote is how you open the Herdr app window, its home home,
// that shows magnum's panes on the core at socket, in the words a show
// says when it cannot focus a pane (Panes.Window): HerdrWindow's command
// when socket is its core session's own (config.HerdrCoreSocket of the
// session coreSession reads from it), the only core the app reaches by
// HC_SESSION; at any other socket (another shape, hc's runtime layout, a
// session's under another state folder) that command would open a window
// on another core, or start one, so it names the core and the home
// instead. "" with no home or no socket. Off macOS no Herdr app opens (no
// `open`, no screen of yours): it names the core and says so.
func herdrWindowNote(socket, home string) string {
	if socket == "" || home == "" {
		return ""
	}
	if !execx.OnMac() {
		return "no Herdr app window opens on this machine, which is not your Mac: the panes are on the core at " + socket
	}
	if s := coreSession(socket); s != "" && filepath.Clean(socket) == config.HerdrCoreSocket(s) {
		return "open magnum's Herdr window with: " + HerdrWindow(s, home)
	}
	return "open a Herdr app window on the core at " + socket + " with HERDR_APP_HOME=" + execx.ShellQuote(paths.Expand(home))
}

// openAdapter is the terminal of a binding off herdr: Rex's session through
// the rex CLI ([rex] binary; when empty rex on PATH, else on macOS the CLI
// in Rex for Mac's server bundle: rexterm.FindCLI, as `magnum panes up rex`
// finds it), herdr-core's space over its core's socket, which focuses its
// panes in the Herdr app window [herdr_core] app_home names, through the
// app's CLI it finds (hcterm.FindApp). Each starts its new panes at its
// table's size ([rex] size, [herdr_core] size: 200x50 by default).
func openAdapter(cfg *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
	home, _ := os.UserHomeDir() // none: the CLIs on PATH alone
	if b.BackendName() == terminal.BackendRex {
		cli, err := rexterm.FindCLI(cfg.Rex.Binary, home)
		if err != nil {
			return nil, err
		}
		rex, err := rexterm.New(cli, b)
		if err != nil {
			return nil, err
		}
		return rex.WithSize(cfg.Rex.PaneSize()), nil
	}
	hc, err := hcterm.New(b)
	if err != nil {
		return nil, err
	}
	return hc.WithApp(hcterm.App{Bin: hcterm.FindApp(home), Home: cfg.HerdrCore.AppHome}).WithSize(cfg.HerdrCore.PaneSize()), nil
}

// agentPrograms maps each agent kind the config declares, as a pane names
// its program, to itself: the bridge lists such a pane's program as an
// agent nobody named (another's, for the guard and the Codex cap).
func agentPrograms(cfg *config.Config) map[string]string {
	out := map[string]string{}
	for k := range cfg.Kinds {
		out[k] = k
	}
	return out
}

// agentToastWindow dedupes the agents' toasts by key (agents.Deps.Toast),
// and agentToastTimeout bounds one.
const (
	agentToastWindow  = 24 * time.Hour
	agentToastTimeout = time.Minute
)

// toastAsync implements agents.Deps.Toast: the toast goes out on a goroutine
// of its own (a round waits for no notification), best effort, through the
// App's notifier (a no-op when it is off: dry run, a tagged App).
func (a *App) toastAsync(ctx context.Context, key, title, body string) {
	n := a.Notify
	if n == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentToastTimeout)
		defer cancel()
		if _, err := n.Toast(ctx, key, title, body, agentToastWindow); err != nil {
			a.Logger.Warn("toast failed", "key", key, "err", err)
		}
	}()
}

// identityEnv implements agents.Deps.IdentityEnv: the GitHub env of the
// configured identity name, agents.ErrNoIdentity for an identity that is not
// declared, IdentityEnvError for one whose env cannot be made. A role's identity is a gh one, whose env needs
// no token and no network, or a dedicated fixer App (config validation
// refuses any other App for the fix role), whose env is its gh config dir:
// a path, the token kept fresh in it by the daemon's refresh.
func (a *App) identityEnv(name string) (map[string]string, error) {
	src, ok := a.Identities[name]
	if !ok {
		return nil, agents.ErrNoIdentity
	}
	env, err := src.Env(context.Background())
	if err != nil {
		a.Logger.Warn("identity env unavailable", "identity", name, "err", err)
		return nil, IdentityEnvError(name, err)
	}
	return env, nil
}

// githubFor implements App.GitHub.
func (a *App) githubFor(name string) *github.Client { return a.gh[name] }

// pollClient is the client the inventory reads with, a gh identity's
// when one is declared: the first watch's operator identity
// (config.OperatorIdentity: its poll identity when a gh identity polls),
// else the first gh identity, else the first watch's poll identity (an App).
func (a *App) pollClient() *github.Client {
	for _, w := range a.Config.Watches {
		if id := a.Config.OperatorIdentity(w); id != nil && a.gh[id.Name] != nil {
			return a.gh[id.Name]
		}
	}
	for _, id := range a.Config.Identities {
		if id.Kind == "gh" && a.gh[id.Name] != nil {
			return a.gh[id.Name]
		}
	}
	for _, w := range a.Config.Watches {
		if c := a.gh[w.PollIdentity]; c != nil {
			return c
		}
	}
	return nil
}

// selfLogin is the user's own login for an identity's rounds: the
// operator's login (config.OperatorIdentity) of a watch that posts as name,
// else the first gh identity's.
func selfLogin(cfg *config.Config, name string) string {
	for _, w := range cfg.Watches {
		if w.Identity == name {
			if l := cfg.OperatorLogin(w); l != "" {
				return l
			}
		}
	}
	for _, id := range cfg.Identities {
		if id.Kind == "gh" {
			return id.Login
		}
	}
	return ""
}

// IdentityNames lists the configured identity names in config order.
func (a *App) IdentityNames() []string {
	var out []string
	for _, id := range a.Config.Identities {
		out = append(out, id.Name)
	}
	return slices.Clip(out)
}

// Close releases everything New opened (store, MySQL, log file, the dry-run
// store copy), in reverse order.
func (a *App) Close() error {
	var errs []error
	for _, v := range slices.Backward(a.closers) {
		if err := v(); err != nil {
			errs = append(errs, err)
		}
	}
	a.closers = nil
	return errors.Join(errs...)
}

// hookFailureQueue bounds the StopFailures waiting for the engine
// (App.HookFailures): a Claude turn's failure comes once per prompt of its
// session, so a full queue means the engine is stuck, not busy.
const hookFailureQueue = 16

// HookFailure is one API error an agent's turn ended on, as the session's
// own StopFailure hook named it and its screen, read again, proved it
// (agents.Deps.HookFailure): the session's row, the class (never the
// hook's text) and the screen's verdict.
type HookFailure struct {
	Session store.Session
	Failure agents.StopFailure
	Screen  agents.Health
}

// hookFailure is agents.Deps.HookFailure for the App's managers:
// SendHookFailure while the daemon listens, nil otherwise.
func (a *App) hookFailure() func(store.Session, agents.StopFailure, agents.Health) {
	if a.HookFailures == nil {
		return nil
	}
	return a.SendHookFailure
}

// SendHookFailure implements agents.Deps.HookFailure: it queues the failure
// for the engine (HookFailures) and never waits, since it runs on the hook
// listener's goroutine or on one of Wake's; a failure the full queue has no
// room for is dropped with a debug line (the run's own end reads its screen
// again). Without a listener (no queue) it does nothing.
func (a *App) SendHookFailure(s store.Session, f agents.StopFailure, h agents.Health) {
	if a.HookFailures == nil {
		return
	}
	select {
	case a.HookFailures <- HookFailure{Session: s, Failure: f, Screen: h}:
	default:
		a.Logger.Debug("hook failure dropped: the engine has not taken the earlier ones", "role", s.Role, "session", s.ID, "failure", string(f))
	}
}
