package cli

// Shared helpers of the "act" command group (review, open, watch, pin/unpin/
// release/mute/unmute, attention, pick, kick, pause/resume, ui). Every
// identifier here starts with act so the other command groups' helpers never
// collide with it.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/opener"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// actReqOpen is the request `magnum open` sends for a parked PR: claim a slot,
// resume its sessions and pin it (engine.OpenPayload). An older daemon
// completes it as an unknown kind, and open then prints the manual resume.
const actReqOpen = engine.ReqOpen

// actDaemonFix is the exact fix when no daemon runs.
const actDaemonFix = "start it with `magnum daemon` (foreground) or `magnum install` (launchd)"

// actHerdr is the part of *herdr.Client the act commands use.
type actHerdr interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
	AgentFocus(ctx context.Context, target string) error
	PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error)
	PluginPaneOpen(ctx context.Context, o herdr.PluginPaneOptions) (herdr.PluginPane, error)
}

// actGitHub is the read the review command needs for a PR the registry does
// not know yet (*github.Client).
type actGitHub interface {
	Details(ctx context.Context, owner, repo string, numbers []int) (map[int]github.PRDetails, []int, error)
}

// actDeps is everything the act commands touch. actNewDeps builds it from
// app.New; tests replace actNewDeps with fakes.
type actDeps struct {
	Cfg    *config.Config
	Layout paths.Layout
	Store  *store.Store // nil in light mode

	// Binding is where magnum's panes are (app.App's Panes.Binding: where
	// the registry's ids came from): a focus reveals a client of its herdr
	// session, herdrErr names it, and a plugin's workspace id names a PR
	// only when the plugin ran there. In light mode (ui open) it is the
	// herdr session the plugin ran in. Herdr reads and focuses its panes:
	// the client of its herdr session, or off herdr the terminal bridge
	// (actBridge), which focuses nothing.
	Herdr   actHerdr
	Binding terminal.Endpoint
	// Terminal reads Binding's panes through the terminal seam
	// (app.App.Terminal: the same client as Herdr): `magnum watch` mirrors a
	// pane through it. nil in light mode, where no command reads a pane.
	Terminal terminal.Reader
	// FactoryHerdr is a client of the factory's herdr session ([factory]
	// herdr_session on its herdr_socket, Config.FactoryHerdr), where the
	// factory's panes are: `magnum open` of a PR the factory fixes focuses
	// its fixer there (open_factory.go); nil is herdr's own client of its
	// socket.
	FactoryHerdr func(herdr.Session) actHerdr
	// GitHub is the read client of an identity; GHEnv its env overlay for
	// `gh api` calls made directly (repository lookup). PrepareIdentity
	// must run first: a GitHub App identity mints or refreshes its
	// installation token and writes its GH_CONFIG_DIR there (identity.Source.Env);
	// nil means nothing to prepare.
	GitHub          func(identity string) actGitHub
	GHEnv           func(identity string) map[string]string
	PrepareIdentity func(ctx context.Context, identity string) error
	// Run runs ordinary subprocesses (gh api, open <url>, reveal); TTY runs
	// interactive ones in the terminal's foreground process group (stty).
	Run     execx.Runner
	TTY     execx.Runner
	Reveal  func(ctx context.Context, opts reveal.Options) (reveal.Outcome, error)
	Cleanup cleanupPlanner
	// Show shows a pane of magnum's panes on binding b off herdr, where
	// herdr's focus and Reveal have nothing to reach (showPaneOn: focused in
	// its backend where it can be, its app raised once it is unless raise
	// is false): open's and attention's focus on Binding, open's of a
	// factory fixer on the factory's panes. nil (light mode) shows nothing,
	// and the result names where the panes are.
	Show func(ctx context.Context, b terminal.Endpoint, pane string, raise bool) (app.Shown, error)
	// Routes finds the destination of a pane whose id carries a routed
	// destination's prefix (app.Router.PanesOf, bridge S13): a watch whose
	// [[watch]] panes routes its review panes apart from Binding. nil when
	// no watch does, and in light mode.
	Routes actRoutes
	// hinted is set once show said a backend's hint (app.Shown.Hint): a
	// command, and a screen that keeps its deps for every o (its actions
	// run one at a time, under its lock), says it once.
	hinted bool

	Kick func() (int, error)                              // engine.KickDaemon
	Lock func() (unlock func(), who opsHolder, err error) // acquireOps(layout)
	// Running is the daemon's pid without waking it (engine.DaemonPID; 0 =
	// none); nil leaves it to the kick. Version is this binary's build,
	// compared with the daemon's (engine.SkewNote).
	Running func() (int, error)
	Version string
	// FactoryRunning is the factory daemon's pid as `magnum factory
	// install` trusts it (factoryDaemonRuns: its pidfile's process, which
	// ps shows as a factory daemon, and its work record naming it; 0 =
	// none), for a fix action on a PR the factory fixes (fix_route.go);
	// nil reads it so.
	FactoryRunning func(ctx context.Context) (int, error)
	// FactoryLinks reads the factory's stack links from its registry, read
	// only (factoryread.ReadLinks, as the daemon's Deps.FactoryLinks): `magnum
	// open` reads a PR's Codex flag as the daemon does (engine.CodexFlagNow).
	// nil reads none: the PR's own flag record alone counts.
	FactoryLinks func(ctx context.Context) (*factoryread.Links, error)

	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	Stdin     io.Reader
	StdinTTY  bool
	StdoutTTY bool
	Getenv    func(string) string

	// Poll is how often waits re-read the store (2 s); Quick bounds the wait
	// for a request the daemon completes within its tick.
	Poll  time.Duration
	Quick time.Duration

	in    *promptIn
	close func() error
	// sent hears every request the commands queue (reqClient.sent): the
	// screens follow the ones still pending.
	sent func(reqOutcome)
	// factorySent hears every request a fix action sends the factory daemon
	// (sendFactory), as last read: the screens read a plan's answer from
	// it, and follow none of them (the sender waits for the answer).
	factorySent func(factoryOutcome)
	// freg is the factory's registry, opened by the first request sent to
	// the factory daemon (factoryRegistry) and closed with d.
	freg *registry.Registry
}

// actMode selects how much actNewDeps builds.
type actMode int

const (
	actFull    actMode = iota // app.New: store, clients, layers
	actVerbose                // actFull with info logs on stderr (in-process slot work)
	actLight                  // config and herdr only (ui open)
)

// actNewDeps builds the act commands' dependencies. Tests replace it.
var actNewDeps = func(c *Context, mode actMode) (*actDeps, error) {
	if err := c.LoadConfig(); err != nil {
		return nil, fmt.Errorf("%w\nfix config.toml (`magnum config` validates it)", err)
	}
	cfg, layout := c.Config, c.Layout // config.Load sets cfg.Layout to c.Layout
	d := &actDeps{
		Cfg: cfg, Layout: layout,
		TTY:     actTTYRunner{Stdin: os.Stdin, Stderr: c.Stderr},
		Kick:    func() (int, error) { return engine.KickDaemon(layout) },
		Lock:    func() (func(), opsHolder, error) { return acquireOps(layout) },
		Running: func() (int, error) { return engine.DaemonPID(layout) },
		Version: c.Version,
		Now:     time.Now, Sleep: actSleep,
		Stdin: os.Stdin, StdinTTY: actTerminal(os.Stdin), StdoutTTY: actIsTTY(c.Stdout),
		Getenv: os.Getenv,
		Poll:   2 * time.Second, Quick: reqQuickWait,
		close: func() error { return nil },
	}
	herdrBin := os.Getenv("HERDR_BIN_PATH")
	if mode == actLight {
		// A popup opens in the session the plugin ran in (herdr sets
		// $HERDR_SOCKET_PATH in its actions), yours outside herdr.
		s := actHerdrSession(cfg, os.Getenv("HERDR_SOCKET_PATH"))
		d.Binding, d.Herdr = config.HerdrPanes(s), &herdr.Client{Socket: s.Socket}
		d.Run = &execx.Real{}
		d.Reveal = func(ctx context.Context, opts reveal.Options) (reveal.Outcome, error) {
			return reveal.Reveal(ctx, d.Run, cfg.Terminal, herdrBin, opts)
		}
		return d, nil
	}
	level := slog.LevelWarn
	if mode == actVerbose {
		level = slog.LevelInfo
	}
	a, err := app.New(cfg, layout, app.Options{Logger: app.NewLogger(nil, c.Stderr, level), BeforeMigrate: migrateGuard(layout)})
	if err != nil {
		return nil, err
	}
	d.Store, d.Herdr, d.Binding, d.Run, d.Cleanup, d.close = a.Store, actPanesHerdr(a), a.Panes.Binding, a.Runner, a.Cleanup, a.Close
	d.Terminal = a.Terminal
	if layout.Valid() {
		d.FactoryLinks = func(ctx context.Context) (*factoryread.Links, error) { return factoryread.ReadLinks(ctx, layout) }
	}
	d.GitHub = func(id string) actGitHub {
		if gc := a.GitHub(id); gc != nil {
			return gc
		}
		return nil
	}
	d.GHEnv = func(id string) map[string]string {
		if gc := a.GitHub(id); gc != nil {
			return gc.Env
		}
		return nil
	}
	d.PrepareIdentity = func(ctx context.Context, id string) error {
		src := a.Identities[id]
		if src == nil {
			return fmt.Errorf("unknown identity %q", id)
		}
		if _, err := src.Env(ctx); err != nil {
			return fmt.Errorf("prepare identity %s: %w", id, err)
		}
		return nil
	}
	d.Reveal = func(ctx context.Context, opts reveal.Options) (reveal.Outcome, error) {
		return reveal.Reveal(ctx, a.Runner, cfg.Terminal, herdrBin, opts)
	}
	d.Show = func(ctx context.Context, b terminal.Endpoint, pane string, raise bool) (app.Shown, error) {
		return showPaneOn(ctx, cfg, b, a.Runner, pane, raise)
	}
	if a.Router != nil {
		d.Routes = a.Router
	}
	return d, nil
}

// actRoutes finds the destination of a routed pane's id (app.Router).
type actRoutes interface {
	PanesOf(id string) (app.Dest, string, error)
}

// actPanesHerdr is what the act commands read and focus magnum's panes
// through: the App's herdr client on herdr; off herdr the terminal bridge
// bound to the App's names (actBridge), the App's router when a watch is
// routed; nil with neither, never a nil client in the interface. On herdr
// with a router (a watch's panes on a destination of their own, bridge
// S13) the snapshots and reads are the router's (actRouted), so `magnum
// attention` sees every destination's agents, and herdr's client keeps the
// focus and the popups of the own binding's panes.
func actPanesHerdr(a *app.App) actHerdr {
	switch {
	case a.Herdr != nil && a.Router != nil:
		return actRouted{actHerdr: a.Herdr, view: a.Router}
	case a.Herdr != nil:
		return a.Herdr
	case a.Panes.Agents != nil:
		return actBridge{a.Panes.Agents}
	}
	return nil
}

// actRouted is the act commands' herdr on herdr with a router: snapshots
// and reads through the router (every destination's, a routed one's ids
// prefixed), herdr's agent focus and popups through herdr's client (focus
// shows a routed pane through its destination before: showRouted).
type actRouted struct {
	actHerdr
	view interface {
		Snapshot(ctx context.Context) (herdr.Snapshot, error)
		PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error)
	}
}

// Snapshot is the router's, every destination's panes and agents.
func (r actRouted) Snapshot(ctx context.Context) (herdr.Snapshot, error) { return r.view.Snapshot(ctx) }

// PaneRead reads the pane where its id says it is.
func (r actRouted) PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	return r.view.PaneRead(ctx, paneID, o)
}

// readerOf is the terminal that reads pane, and its id there: the own
// binding's (Terminal) for an id with no route prefix, else the routed
// destination's its prefix names (Routes), by the id its server gave it.
// An id whose prefix no destination of the App has is an error, never the
// binding's.
func (d *actDeps) readerOf(pane string) (terminal.Reader, string, error) {
	b, _, err := terminal.Route(pane)
	switch {
	case err != nil:
		return nil, "", fmt.Errorf("read pane %s: %w", pane, err)
	case b == "":
		return d.Terminal, pane, nil
	case d.Routes == nil:
		return nil, "", fmt.Errorf("pane %s is on a destination of magnum's panes that no watch routes to: %w", pane, terminal.ErrRoute)
	}
	dest, id, err := d.Routes.PanesOf(pane)
	if err != nil {
		return nil, "", fmt.Errorf("find pane %s: %w", pane, err)
	}
	if dest.Panes.Terminal == nil {
		return nil, "", fmt.Errorf("pane %s: the panes in %s do not open: %w", pane, dest.Binding.Where(), terminal.ErrRoute)
	}
	return dest.Panes.Terminal, id, nil
}

// errHerdrOnly is a herdr feature asked of panes off herdr (actBridge):
// herdr's agent focus and its popups; a pane is shown there through its
// backend (actDeps.show).
var errHerdrOnly = errors.New("magnum's panes are not in herdr: herdr's agent focus and popups have no counterpart there " +
	"(a pane is shown through its backend)")

// actBridge is the act commands' herdr off herdr: the terminal bridge the
// App bound to its agents manager's names reads the snapshots and screens;
// herdr's agent focus and popups have no counterpart there, so they refuse
// (focus shows the pane through its backend first: show).
type actBridge struct{ agents.Herdr }

// AgentFocus refuses: there is no herdr client to focus in.
func (actBridge) AgentFocus(context.Context, string) error { return errHerdrOnly }

// PluginPaneOpen refuses: popups are herdr's plugin panes.
func (actBridge) PluginPaneOpen(context.Context, herdr.PluginPaneOptions) (herdr.PluginPane, error) {
	return herdr.PluginPane{}, errHerdrOnly
}

// actHerdrSession is the herdr session of socket: your session for ""
// (outside herdr), else the one of the config's sessions (yours, the review
// panes', the factory's) on that socket, else an unnamed one.
func actHerdrSession(cfg *config.Config, socket string) herdr.Session {
	if socket == "" {
		return cfg.YourHerdr()
	}
	for _, s := range []herdr.Session{cfg.YourHerdr(), cfg.ReviewHerdr(), cfg.FactoryHerdr()} {
		if filepath.Clean(s.Socket) == filepath.Clean(socket) {
			return s
		}
	}
	return herdr.Session{Socket: socket}
}

// actKickDaemon sends SIGUSR1 to the daemon (tests replace it).
var actKickDaemon = engine.KickDaemon

func (d *actDeps) Close() error {
	if d == nil {
		return nil
	}
	var errs []error
	if d.freg != nil {
		errs = append(errs, d.freg.Close())
		d.freg = nil
	}
	if d.close != nil {
		errs = append(errs, d.close())
	}
	return errors.Join(errs...)
}

func (d *actDeps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *actDeps) sleep(ctx context.Context, dur time.Duration) error {
	if d.Sleep != nil {
		return d.Sleep(ctx, dur)
	}
	return actSleep(ctx, dur)
}

func (d *actDeps) getenv(k string) string {
	if d.Getenv != nil {
		return d.Getenv(k)
	}
	return ""
}

func (d *actDeps) refs() app.RefParser { return app.RefParser{DefaultRepo: d.Cfg.Daemon.DefaultRepo} }

// prompt is the one reader over stdin (prompts and key presses).
func (d *actDeps) prompt() *promptIn {
	if d.in == nil {
		d.in = newPromptIn(d.Stdin)
	}
	return d.in
}

// readLine reads one trimmed line from stdin; io.EOF only when nothing was
// typed, ctx.Err() on ctrl+c.
func (d *actDeps) readLine(ctx context.Context) (string, error) { return d.prompt().line(ctx) }

// confirm asks a yes/no question on the terminal; default no.
func (d *actDeps) confirm(ctx context.Context, w io.Writer, question string) bool {
	return d.prompt().confirm(ctx, w, question)
}

func actSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func actIsTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && actTerminal(f)
}

// actTerminal reports whether f is a terminal (app.Interactive: the termios
// ioctl, so /dev/null, which background jobs and launchd hand out as stdin,
// is not one).
func actTerminal(f *os.File) bool { return app.Interactive(f) }

// --- flags and output ---

// actUsage prints a usage error of command cmd and returns exit code 2.
// usage is the command's whole usage line after "magnum " (its cobra Use,
// which starts with the command's name).
func actUsage(c *Context, cmd, msg, usage string) int {
	fmt.Fprintf(c.Stderr, "magnum %s: %s\nusage: magnum %s\n", cmd, msg, usage)
	return 2
}

func actTable(w io.Writer, header []string, rows [][]string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if len(header) > 0 {
		fmt.Fprintln(tw, strings.Join(header, "\t"))
	}
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
}

// actClean makes untrusted text (PR titles, logins) safe for one terminal
// line: control characters become spaces.
func actClean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// actAgo renders how long ago t was: 45s, 12m, 3h, 5d.
func actAgo(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func actClock(t time.Time) string { return t.Local().Format("15:04:05") }

// actShellQuote quotes s for sh.
func actShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == '=' || r == ':' || r == ',' ||
			r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// actOpenURL opens url in the default browser with run: the board's and the
// picker's b, and the factory screen's b and t. Off macOS there is no `open`
// and no browser of yours: your Mac opens url when it is connected (magnum
// opener), else nothing opens and the error says to open url on your Mac (the
// screens show it as a link: tui's openLink).
func actOpenURL(ctx context.Context, run execx.Runner, l paths.Layout, url string) error {
	if !execx.OnMac() {
		if opener.Ask(ctx, l.OpenerSocket(), url) == nil {
			return nil
		}
		return &reveal.NotOnMacError{Do: "open " + url + " in your browser", Link: url}
	}
	if _, err := run.Run(ctx, execx.Cmd{Name: "open", Args: []string{url}, Mutates: true, Timeout: 30 * time.Second}); err != nil {
		return fmt.Errorf("open %s in the browser: %w", url, err)
	}
	return nil
}

// --- PR references ---

// actLabel is the short reference users type back: name#N for the default
// owner, owner/name#N otherwise.
func (d *actDeps) actLabel(fullName string, number int) string {
	return actRefLabel(d.Cfg.Daemon.DefaultRepo, fullName, number)
}

// actRefLabel is actLabel for a default repository (daemon.default_repo).
func actRefLabel(defaultRepo, fullName string, number int) string {
	owner, name, ok := strings.Cut(fullName, "/")
	defOwner, _, _ := strings.Cut(defaultRepo, "/")
	if ok && defOwner != "" && strings.EqualFold(owner, defOwner) {
		return fmt.Sprintf("%s#%d", name, number)
	}
	return fmt.Sprintf("%s#%d", fullName, number)
}

// resolveRefRepo resolves a typed PR reference to its repository's full
// name and the PR number the way `open` does (app.LookupPR): a repo#N whose
// repository the registry knows under another watched owner keeps that
// owner; anything else keeps the default-repository coordinates. st may be
// nil (no registry: parse only).
func resolveRefRepo(ctx context.Context, st *store.Store, refs app.RefParser, ref string) (string, int, error) {
	owner, name, n, err := refs.ResolvePR(ctx, ref)
	if err != nil {
		return "", 0, err
	}
	if st != nil {
		if repo, _, _ := app.LookupPR(ctx, st, refs, ref); repo.Owner != "" {
			return repo.FullName(), n, nil
		}
	}
	return owner + "/" + name, n, nil
}

// actTarget is a resolved PR (and, for slot targets, the slot).
type actTarget struct {
	Repo store.Repo
	PR   store.PR
	Slot *store.Slot // set when the target is a slot (or the PR's slot was looked up)
	// BySlot is set when the user named the slot itself (`pin review3`):
	// requests then name the slot, so the daemon acts on whatever the slot
	// holds when it handles them, not on a PR that may have left it.
	BySlot bool
}

func (t actTarget) hasPR() bool { return t.PR.ID != 0 }

func (t actTarget) full() string { return t.Repo.FullName() }

// prTarget is the request payload naming the PR exactly.
func (t actTarget) prTarget() engine.PRTarget {
	return engine.PRTarget{Repo: t.Repo.FullName(), Number: t.PR.Number}
}

// resolve finds the PR a command names: a reference, else the herdr
// workspace it runs in (plugin context) when that is in the session of
// magnum's panes (paneWorkspace), else the directory.
func (d *actDeps) resolve(ctx context.Context, ref, workspace, cwd string) (actTarget, error) {
	if ref != "" {
		return d.resolveRef(ctx, ref)
	}
	var other string // a workspace of another herdr session: its id names none of magnum's
	if workspace != "" && !d.paneWorkspace() {
		other, workspace = workspace, ""
	}
	if workspace != "" {
		t, ok, err := d.resolveWorkspace(ctx, workspace)
		if err != nil || ok {
			return t, err
		}
	}
	if cwd != "" {
		t, ok, err := d.resolveCwd(ctx, cwd)
		if err != nil || ok {
			return t, err
		}
	}
	switch {
	case other != "" && cwd == "":
		return actTarget{}, fmt.Errorf("herdr workspace %s is in another herdr session than magnum's panes (%s): pass a PR (URL, owner/repo#N, repo#N or N)",
			other, d.Binding.Name)
	case workspace != "" && cwd != "":
		return actTarget{}, fmt.Errorf("no magnum PR in herdr workspace %s or %s: pass a PR (URL, owner/repo#N, repo#N or N)", workspace, cwd)
	case workspace != "":
		return actTarget{}, fmt.Errorf("no magnum PR in herdr workspace %s: pass a PR (URL, owner/repo#N, repo#N or N)", workspace)
	case cwd != "":
		return actTarget{}, fmt.Errorf("no magnum slot contains %s: pass a PR (URL, owner/repo#N, repo#N or N)", cwd)
	}
	return actTarget{}, errors.New("which PR? pass a URL, owner/repo#N, repo#N or N")
}

func (d *actDeps) resolveRef(ctx context.Context, ref string) (actTarget, error) {
	owner, name, number, err := d.refs().ResolvePR(ctx, ref)
	if err != nil {
		return actTarget{}, err
	}
	full := owner + "/" + name
	repo, pr, err := app.LookupPR(ctx, d.Store, d.refs(), ref)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return actTarget{}, err
		}
		// A repo#N shorthand may resolve to a registered repository under
		// another owner than the default one: that is the repository to name.
		if repo.ID != 0 || repo.Owner != "" {
			full = repo.FullName()
		}
		if d.Cfg.WatchFor(full) == nil {
			return actTarget{Repo: repo}, fmt.Errorf("%s is not watched: add it to a [[watch]] in ~/.config/magnum/config.toml (`magnum init` writes one): %w", full, store.ErrNotFound)
		}
		return actTarget{Repo: repo}, notInRegistry{label: fmt.Sprintf("%s#%d", full, number), ref: ref}
	}
	return actTarget{Repo: repo, PR: pr}, nil
}

// notInRegistry is the error for a PR of a watched repository the daemon has
// not recorded yet (it is store.ErrNotFound). Its fix depends on the verb
// (verbFix): `magnum review` adds such a PR, but only by starting a forced
// round, which is no fix for a mute or an ignore.
type notInRegistry struct{ label, ref string }

func (e notInRegistry) Error() string {
	return e.label + " is not in the registry yet (the daemon records open PRs on its next poll)"
}

func (e notInRegistry) Unwrap() error { return store.ErrNotFound }

// verbFix adds to err, when it is a notInRegistry, the step that works for
// the verb magnum ran.
func verbFix(verb string, err error) error {
	var nir notInRegistry
	if !errors.As(err, &nir) {
		return err
	}
	var fix string
	switch verb {
	case "mute", "ignore", "pin", "snooze", "star":
		fix = fmt.Sprintf("wait for the daemon's next poll to record it (`magnum kick` polls now), then run `magnum %s %s` again", verb, nir.ref)
	case "unstar":
		fix = "nothing to unstar: a PR magnum has not recorded is not starred"
	case "unmute":
		fix = "nothing to unmute: a PR magnum has not recorded is not muted"
	case "unpin":
		fix = "nothing to unpin: a PR magnum has not recorded is not pinned"
	case "release":
		fix = "nothing to release: magnum holds no slot for it"
	case "abort":
		fix = "nothing to abort: magnum has no review of it"
	case "approve", "request-changes", "fix":
		fix = fmt.Sprintf("magnum has not reviewed it: `magnum review %s` reviews it first (a forced round)", nir.ref)
	case "open", "watch":
		fix = fmt.Sprintf("magnum has no panes for it: `magnum review %s` starts a review (a forced round) that opens them", nir.ref)
	default:
		fix = "wait for the daemon's next poll to record it (`magnum kick` polls now)"
	}
	return fmt.Errorf("%w\nfix: %s", err, fix)
}

// paneWorkspace reports whether a plugin's workspace id is one of the
// session of magnum's panes: each herdr server numbers its own workspaces
// from w1, so one of your session's ids can be a magnum workspace's. herdr
// names the session a plugin runs in ($HERDR_SOCKET_PATH); unset (the flag
// typed outside herdr), or with no session known, the id is taken as the
// panes'. A binding comparison: panes off herdr are in no plugin's session.
func (d *actDeps) paneWorkspace() bool {
	env := d.getenv("HERDR_SOCKET_PATH")
	return env == "" || d.Binding.Socket == "" || d.Binding.Same(config.HerdrPanes(herdr.Session{Socket: env}))
}

// resolveWorkspace maps a herdr workspace to the PR whose session lives in it.
func (d *actDeps) resolveWorkspace(ctx context.Context, workspace string) (actTarget, bool, error) {
	var prID int64
	err := d.Store.DB().QueryRowContext(ctx,
		`SELECT pr_id FROM sessions WHERE herdr_workspace_id = ? ORDER BY CASE WHEN state IN ('starting','live') THEN 0 ELSE 1 END, id DESC LIMIT 1`,
		workspace).Scan(&prID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return actTarget{}, false, nil
		}
		return actTarget{}, false, fmt.Errorf("sessions of workspace %s: %w", workspace, err)
	}
	t, err := d.targetByPRID(ctx, prID)
	return t, err == nil, err
}

// resolveCwd maps a directory to the slot containing it (and its PR).
func (d *actDeps) resolveCwd(ctx context.Context, cwd string) (actTarget, bool, error) {
	slot, ok, err := d.slotContaining(ctx, cwd)
	if err != nil || !ok {
		return actTarget{}, false, err
	}
	if slot.PRID == nil {
		return actTarget{Slot: &slot}, true, nil
	}
	t, err := d.targetByPRID(ctx, *slot.PRID)
	t.Slot = &slot
	return t, err == nil, err
}

func (d *actDeps) slotContaining(ctx context.Context, dir string) (store.Slot, bool, error) {
	slots, err := d.Store.ListSlots(ctx, store.SlotFilter{})
	if err != nil {
		return store.Slot{}, false, err
	}
	dir = actCanon(dir)
	best, found := store.Slot{}, false
	for _, s := range slots {
		if s.State == store.SlotRemoved || s.Path == "" {
			continue
		}
		p := actCanon(s.Path)
		if (dir == p || strings.HasPrefix(dir, p+string(filepath.Separator))) && (!found || len(p) > len(actCanon(best.Path))) {
			best, found = s, true
		}
	}
	return best, found, nil
}

func actCanon(p string) string {
	p = filepath.Clean(paths.Expand(p))
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func (d *actDeps) targetByPRID(ctx context.Context, id int64) (actTarget, error) {
	pr, err := d.Store.PRByID(ctx, id)
	if err != nil {
		return actTarget{}, err
	}
	repo, err := d.Store.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return actTarget{}, err
	}
	return actTarget{Repo: repo, PR: pr}, nil
}

// actKnownRole checks a --role value before the PR is known: "" (the
// judge) or a role name or alias of any watch (config.Role.Matches).
func actKnownRole(cfg *config.Config, s string) error {
	if strings.TrimSpace(s) == "" || slices.ContainsFunc(cfg.RolesFor(nil), func(r config.Role) bool { return r.Matches(s) }) ||
		slices.ContainsFunc(cfg.FixRoles(), func(r config.Role) bool { return r.Matches(s) }) {
		return nil // the roles a round can run, and the fixer (`magnum open --role claude-fix`): a judge in reserve is never requested by name
	}
	return fmt.Errorf("unknown role %q: use %s", s, actRoleChoices(cfg.RolesFor(nil)))
}

// actRoleFor resolves a --role value for a PR of repository full: a role
// name or alias of the repository's watch, "" = its judge
// (config.Config.RoleByNameOrAlias).
func actRoleFor(cfg *config.Config, full, s string) (config.Role, error) {
	w := cfg.WatchFor(full)
	if r, ok := cfg.RoleByNameOrAlias(w, s); ok {
		return r, nil
	}
	if r, ok := cfg.FixRoleFor(w); ok && strings.TrimSpace(s) != "" && r.Matches(s) {
		return r, nil // the fixer's pane while its loop works
	}
	if strings.TrimSpace(s) == "" {
		return config.Role{}, fmt.Errorf("the watch of %s has no judge role (`magnum config` validates config.toml)", full)
	}
	return config.Role{}, fmt.Errorf("%s does not run role %q: use %s", full, s, actRoleChoices(cfg.RolesFor(w)))
}

// actRoleChoices lists roles for a message: the names, then the aliases.
func actRoleChoices(roles []config.Role) string {
	var names, aliases []string
	for _, r := range roles {
		names = append(names, r.Name)
		aliases = append(aliases, r.Aliases...)
	}
	out := actJoinOr(names)
	if len(aliases) > 0 {
		out += " (aliases " + strings.Join(aliases, ", ") + ")"
	}
	return out
}

// actJoinOr joins words as "a, b or c".
func actJoinOr(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// actJudgeFor is the judge role name of the watch covering repository full
// (store.RoleJudge when no judge is configured).
func actJudgeFor(cfg *config.Config, full string) string {
	if cfg != nil {
		if j := cfg.JudgeFor(cfg.WatchFor(full)); j.Name != "" {
			return j.Name
		}
	}
	return store.RoleJudge
}

// actIsJudge reports whether a sessions.role or runs.role value names a
// configured judge (any watch's).
func actIsJudge(cfg *config.Config, role string) bool {
	if cfg == nil {
		return role == store.RoleJudge
	}
	return slices.ContainsFunc(cfg.Judges(), func(r config.Role) bool { return r.Matches(role) })
}

// actResumeArgv is the command that resumes a session's conversation by
// hand: its agent kind (the session's, else its role's) with the kind's
// resume args (config.Kind.Resume); nil when there is no session id, or
// none a resume may pass (config.SessionArgOK: one an agent's hook planted
// could read as a flag), the role is a shell role or the kind cannot
// resume. A nil cfg means the built-in roles and kinds.
func actResumeArgv(cfg *config.Config, s store.Session) []string {
	if cfg == nil {
		cfg = config.Defaults()
	}
	id := store.Deref(s.SessionID)
	kind := store.Deref(s.AgentKind)
	if r, ok := cfg.RoleByNameOrAlias(nil, s.Role); kind == "" && ok && r.IsAgent() {
		kind = r.Kind
	}
	k, ok := cfg.KindSpec(kind)
	if !config.SessionArgOK(id) || !ok || len(k.Resume) == 0 {
		return nil
	}
	// A person resuming by hand keeps their own MCP servers and their own
	// tool output limit: the line is theirs to run, not a process magnum starts.
	// The conversation keeps its own model too: the kind's default would
	// change that of a role with another.
	k.MCPOff, k.ToolOutputLimit, k.DefaultModel = false, 0, ""
	return append([]string{kind}, k.Argv(config.LaunchArgs{Session: id, Wrapper: true})...)
}

// actRoleName is a session role as users see it (agents.Role.Label: the
// configured role name).
func actRoleName(role string) string { return agents.Role(role).Label() }

// --- requests to the daemon ---

// reqs is the request client (request_client.go) over d's registry and
// daemon.
func (d *actDeps) reqs() reqClient {
	return reqClient{st: d.Store, kick: d.Kick, running: d.Running, now: d.now, sleep: d.sleep, version: d.Version, sent: d.sent}
}

// quick is a send that waits up to Quick for an answer the daemon gives
// within its tick.
func (d *actDeps) quick() reqSend { return reqSend{Wait: d.Quick, Poll: d.quickPoll()} }

// quickPoll is the poll interval while waiting for a tick-time request.
func (d *actDeps) quickPoll() time.Duration {
	if d.Poll > 0 && d.Poll < 250*time.Millisecond {
		return d.Poll
	}
	return 250 * time.Millisecond
}

// --- herdr focus + terminal reveal ---

// actFocusResult is what open/attention did.
type actFocusResult struct {
	PR          string          `json:"pr"`
	URL         string          `json:"url,omitempty"`
	Role        string          `json:"role"`
	Agent       string          `json:"agent,omitempty"`
	PaneID      string          `json:"pane_id,omitempty"`
	WorkspaceID string          `json:"workspace_id,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Note        string          `json:"note,omitempty"`
	Reveal      *reveal.Outcome `json:"reveal,omitempty"`
	// Off herdr (focus's show): Where is where the pane is, in its
	// backend's app's words, Raised the app brought to the front ("" for
	// none), and Unfocused says the backend did not focus the pane (no
	// Focuser, or its focus failed: Note says why).
	Where     string `json:"where,omitempty"`
	Raised    string `json:"raised,omitempty"`
	Unfocused bool   `json:"unfocused,omitempty"`
	// Hint is what you do once so that the backend's app shows magnum's
	// panes (app.Shown.Hint), the first time the command shows a pane
	// alone: actFocusLine puts it on a line of its own.
	Hint string `json:"hint,omitempty"`
}

// herdrErr turns a herdr failure into an error with the fix, naming where
// the act commands drive magnum's panes (Binding, your herdr session when
// none is set) and, on herdr, the command that starts it: `herdr` for your
// default session, `herdr --session <name>` for a named one.
func (d *actDeps) herdrErr(err error) error {
	if !errors.Is(err, herdr.ErrUnavailable) {
		return err
	}
	b := d.Binding
	if b.Socket == "" {
		b = d.Cfg.YourPanes()
	}
	s := app.HerdrSession(b)
	switch {
	case b.BackendName() != terminal.BackendHerdr:
		return fmt.Errorf("%s is not running (socket %s): start it, then retry: %w", b.Where(), s.Socket, err)
	case s.Name == "" || s.Name == "default":
		return fmt.Errorf("herdr is not running (socket %s): start herdr, then retry: %w", s.Socket, err)
	}
	return fmt.Errorf("herdr session %s is not running (socket %s): start `herdr --session %s`, then retry: %w", s.Name, s.Socket, s.Name, err)
}

// focus focuses the session's agent (or pane) in herdr, then reveals a
// client of the herdr session it is in (Binding; "" names [terminal]
// session) in the configured terminal unless noReveal. Off herdr it shows
// the pane through its backend instead (show).
func (d *actDeps) focus(ctx context.Context, res *actFocusResult, sess store.Session, noReveal, newWindow bool) error {
	target := store.Deref(sess.AgentName)
	if target == "" {
		target = store.Deref(sess.HerdrPaneID)
	}
	if target == "" {
		return fmt.Errorf("the %s session of %s has no herdr pane recorded", actRoleName(sess.Role), res.PR)
	}
	res.Agent, res.PaneID, res.WorkspaceID = store.Deref(sess.AgentName), store.Deref(sess.HerdrPaneID), store.Deref(sess.HerdrWorkspaceID)
	if b, _, err := terminal.Route(res.PaneID); err != nil || b != "" {
		return d.showRouted(ctx, res, noReveal) // a watch's routed destination (bridge S13)
	}
	if offHerdr(d.Binding) {
		return d.show(ctx, res, d.Binding, res.PaneID, noReveal)
	}
	if err := d.Herdr.AgentFocus(ctx, target); err != nil {
		return fmt.Errorf("focus %s in herdr: %w", target, d.herdrErr(err))
	}
	if noReveal {
		return nil
	}
	out, err := d.Reveal(ctx, reveal.Options{Session: d.Binding.Name, NewWindow: newWindow})
	if _, denied := errors.AsType[*reveal.AutomationError](err); denied {
		return fmt.Errorf("focused %s in herdr, but %w", target, err) // its fix is a permission, not [terminal]
	}
	if err != nil {
		return fmt.Errorf("focused %s in herdr, but revealing it in %s failed: %w (fix [terminal] in config.toml, or pass --no-reveal)", target, d.Cfg.Terminal.App, err)
	}
	res.Reveal = &out
	return nil
}

// showRouted is focus of a pane whose id carries a routed destination's
// prefix: shown through that destination's backend at its place, by the id
// its server gave it (show), whatever the backend, herdr's too. An id whose
// prefix no destination of the App has is an error, never the binding's.
func (d *actDeps) showRouted(ctx context.Context, res *actFocusResult, noReveal bool) error {
	if d.Routes == nil {
		return fmt.Errorf("pane %s of %s is on a destination of magnum's panes that no watch routes to: %w", res.PaneID, res.PR, terminal.ErrRoute)
	}
	dest, pane, err := d.Routes.PanesOf(res.PaneID)
	if err != nil {
		return fmt.Errorf("find pane %s of %s: %w", res.PaneID, res.PR, err)
	}
	return d.show(ctx, res, dest.Binding, pane, noReveal)
}

// show is focus off herdr, on magnum's panes at binding b: pane shown
// through its backend (Show: focused there where it can be, the backend's
// app raised once it is, unless noReveal), and the result always names
// where it is (Where; Unfocused and Note when it was not focused or
// raised; Hint the first time these deps show a pane: hintOnce). Only a
// pane that cannot be found is an error: one the backend does not list is
// herdr's agent_not_found, so open and attention go on to another pane as
// they do on herdr, and a backend that does not answer names where the
// panes are. With no Show, or no pane recorded, the result names where the
// panes are and nothing is focused.
func (d *actDeps) show(ctx context.Context, res *actFocusResult, b terminal.Endpoint, pane string, noReveal bool) error {
	if d.Show == nil || pane == "" {
		why := "this command shows no pane there"
		if pane == "" {
			why = "the session records no pane there"
		}
		res.Unfocused, res.Note = true, actAddNote(res.Note, "magnum's panes are in "+b.Where()+"; "+why)
		return nil
	}
	s, err := d.Show(ctx, b, pane, !noReveal)
	switch {
	case errors.Is(err, terminal.ErrGone):
		return errors.Join(&herdr.Error{Method: "show", Code: herdr.CodeAgentNotFound, Message: "pane " + pane + " is gone from " + b.Where()}, err)
	case errors.Is(err, terminal.ErrUnavailable):
		return fmt.Errorf("%s is not running (socket %s): start it, then retry: %w", b.Where(), b.Socket, err)
	case err != nil:
		return fmt.Errorf("find pane %s in %s: %w", pane, b.Where(), err)
	}
	res.Where, res.Raised, res.Unfocused, res.Hint = s.Where.String(), s.Raised, !s.Focused, hintOnce(&d.hinted, s)
	res.Note = actAddNote(res.Note, s.Note)
	return nil
}

// actAddNote is note with more after it, "; " between.
func actAddNote(note, more string) string {
	switch {
	case note == "":
		return more
	case more == "":
		return note
	}
	return note + "; " + more
}

// actFocusLine is the one-line human summary of a focus: off herdr also
// where the pane is and the app raised, and the backend's hint (Hint) on a
// line of its own above it when the result holds one (withHint: a screen
// draws the last line).
func actFocusLine(r actFocusResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", r.PR, actRoleName(r.Role))
	if r.Reason != "" {
		fmt.Fprintf(&b, " (%s)", r.Reason)
	}
	who := r.Agent
	if who == "" {
		who = "pane " + r.PaneID
	}
	verb := "focused"
	if r.Unfocused {
		verb = "found"
	}
	fmt.Fprintf(&b, ": %s %s", verb, who)
	if r.Where != "" {
		fmt.Fprintf(&b, " at %s", r.Where)
	}
	if r.Raised != "" {
		fmt.Fprintf(&b, "; %s raised", r.Raised)
	}
	if r.Reveal != nil {
		fmt.Fprintf(&b, "; %s", r.Reveal.String())
	}
	if r.Note != "" {
		fmt.Fprintf(&b, " (%s)", r.Note)
	}
	return withHint(b.String(), r.Hint)
}

// --- interactive subprocesses ---

// actTTYRunner runs interactive subprocesses (stty) in the terminal's
// foreground process group. execx.Real puts every child in its own process
// group, where touching the terminal stops it with SIGTTIN/SIGTTOU. Stdin
// is Cmd.Stdin when set, else the terminal; stdout is captured; stderr goes
// to the terminal. It never runs under --dry-run (the act commands that use
// it are interactive by nature).
type actTTYRunner struct {
	Stdin  *os.File
	Stderr io.Writer
}

func (r actTTYRunner) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 || len(c.Unset) > 0 {
		cmd.Env = execx.MergeEnv(os.Environ(), c.Env, c.Unset)
	}
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	} else if r.Stdin != nil {
		cmd.Stdin = r.Stdin
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = r.Stderr
	start := time.Now()
	err := cmd.Run()
	res := execx.Result{Stdout: out.Bytes(), Duration: time.Since(start)}
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			res.Code = ee.ExitCode()
			return res, &execx.ExitError{Cmd: c, Code: res.Code}
		}
		return res, fmt.Errorf("%s: %w", c.Name, err)
	}
	return res, nil
}

// cbreak puts the terminal in single-key mode (no line buffering, no echo;
// ctrl+c still interrupts) and returns the restore function. A no-op when
// stdin is not a terminal.
func (d *actDeps) cbreak() func() {
	if !d.StdinTTY || d.TTY == nil {
		return func() {}
	}
	bg := context.Background()
	saved, err := d.TTY.Run(bg, execx.Cmd{Name: "stty", Args: []string{"-g"}, Timeout: 5 * time.Second})
	if err != nil {
		return func() {}
	}
	if _, err := d.TTY.Run(bg, execx.Cmd{Name: "stty", Args: []string{"-icanon", "-echo", "min", "1", "time", "0"}, Mutates: true, Timeout: 5 * time.Second}); err != nil {
		return func() {}
	}
	state := strings.TrimSpace(string(saved.Stdout))
	return func() {
		_, _ = d.TTY.Run(bg, execx.Cmd{Name: "stty", Args: []string{state}, Mutates: true, Timeout: 5 * time.Second})
	}
}

// termRows is the terminal height (stty size), or fallback.
func (d *actDeps) termRows(fallback int) int {
	if !d.StdinTTY || d.TTY == nil {
		return fallback
	}
	res, err := d.TTY.Run(context.Background(), execx.Cmd{Name: "stty", Args: []string{"size"}, Timeout: 5 * time.Second})
	if err != nil {
		return fallback
	}
	var rows, cols int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(res.Stdout)), "%d %d", &rows, &cols); err != nil || rows <= 0 {
		return fallback
	}
	return rows
}

// pressAnyKey waits for one key (or ctrl+c) when running in the herdr
// plugin popup, so the result stays readable before the pane closes.
func (d *actDeps) pressAnyKey(ctx context.Context, w io.Writer) {
	if d.getenv("HERDR_PLUGIN_ID") == "" || !d.StdinTTY {
		return
	}
	fmt.Fprint(w, "\npress any key to close")
	restore := d.cbreak()
	_, _ = d.prompt().key(ctx)
	restore()
	fmt.Fprintln(w)
}

// actPluginContext reads HERDR_PLUGIN_CONTEXT_JSON (plugin actions and panes).
func (d *actDeps) pluginContext() map[string]any {
	raw := d.getenv("HERDR_PLUGIN_CONTEXT_JSON")
	if raw == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

func actString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
