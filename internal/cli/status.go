package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/runaway"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/systemd"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
)

const statusUsage = "[<ref>|<slot>] [--all] [--sizes] [--json] [--watch]"

func newStatusCmd(c *Context) *cobra.Command {
	var f statusFlags
	cmd := newCommand(groupInspect, "status "+statusUsage, "daemon, slots, queue, pauses; a PR's detail card with <ref>",
		"Show the daemon, the review slots and what they hold, the queue and any pauses. With a PR reference or "+
			"a slot name, print that PR's or slot's detail card instead: folder, databases, agent sessions and the "+
			"last review. --all adds the manual worktrees (talkable.repoN, *__worktrees/*) and --sizes measures folder "+
			"sizes with du.\n\n"+
			"--watch on a terminal opens the live dashboard, refreshed every 2s: j/k select a slot or PR, enter "+
			"(or o) opens its judge pane, r reviews (R fresh, i with /simplify), K kills the PR's running or queued "+
			"review, I ignores the PR (kill, mute, free its slot), f fixes its findings as the fixer's login (F takes it out of "+
			"autofix or puts it back), c fixes your PR's failed required CI as the fixer's login (asking y/N with the daemon's plan), "+
			"P merges its base into it as the fixer App's bot (asking y/N with the daemon's plan; while magnum holds a merge "+
			"the fixer resolved for your y, it pushes that one, and e shows its held-merge.diff in the pager), "+
			"E deploys your PR to its staging envs (1-3 choose them, a all, enter asks y/N with the daemon's plan), p/u pin and unpin, x releases, M/U mute and unmute (every review, fix, kill, "+
			"ignore, release, mute and unmute key asks y/N first; only y confirms), g, "+
			"ctrl+r or F5 refreshes now, b opens the PR in the browser, a jumps to what needs you, w shows the manual "+
			"worktrees, ! shows the action log, m turns the mouse off and on (wheel, click, double click to open, "+
			"right click for the row's actions, a drag between two headings resizes a column), W resets the column "+
			"widths, tab (or t) switches to the PR board of `magnum tui` and back, `,` opens the settings screen (esc comes "+
			"back), ? lists every key and q quits. Elsewhere, or with a <ref>, --watch redraws "+
			"the text every 2s until interrupted.",
		func(pos []string) int { return runStatus(c, f, pos) })
	fs := cmd.Flags()
	fs.BoolVar(&f.all, "all", false, "also list manual worktrees (talkable.repoN, *__worktrees/*)")
	fs.BoolVar(&f.sizes, "sizes", false, "measure folder sizes with du (slow)")
	fs.BoolVar(&f.json, "json", false, "print JSON")
	fs.BoolVar(&f.watch, "watch", false, "live dashboard on a terminal (else redraw every 2s until interrupted)")
	cmd.ValidArgsFunction = completeFirst(c.completePRs, c.completeSlots)
	return cmd
}

// statusFlags are the parsed `magnum status` flags.
type statusFlags struct{ all, sizes, json, watch bool }

func runStatus(c *Context, f statusFlags, pos []string) int {
	if len(pos) > 1 {
		return inspUsage(c, "status", "at most one <ref> or <slot>", statusUsage)
	}
	if f.watch && f.json {
		return inspUsage(c, "status", "--watch redraws tables; drop --json", statusUsage)
	}
	a, err := inspOpenApp(c, false)
	if err != nil {
		return cmdFail(c, "status", err)
	}
	defer a.Close()
	ctx, cancel := signalContext()
	defer cancel()

	d := newStatusDeps(a, c.Version)
	o := statusOptions{All: f.all, Sizes: f.sizes, NoGitHub: f.watch, Shadow: true, Deliveries: true, Incidents: true}
	if len(pos) == 1 {
		o.Ref = pos[0]
	}
	if f.watch && o.Ref == "" && inspScreen(c) {
		return statusDashboard(ctx, c, d, o)
	}
	once := func() (string, error) {
		rep, err := statusGather(ctx, d, o)
		if err != nil {
			return "", err
		}
		var b bytes.Buffer
		if f.json {
			err = writeJSON(&b, rep)
		} else {
			statusRender(&b, rep)
		}
		return b.String(), err
	}
	if !f.watch {
		out, err := once()
		if err != nil {
			return cmdFail(c, "status", err)
		}
		io.WriteString(c.Stdout, out)
		return 0
	}
	for {
		out, err := once()
		if ctx.Err() != nil {
			return 0
		}
		if err != nil {
			out = "magnum status: " + err.Error() + "\n"
		}
		// Clear the screen and home the cursor, then draw.
		fmt.Fprintf(c.Stdout, "\033[H\033[2J%s\n(every 2s, %s; ctrl+c to stop)\n", out, inspNow().Format("15:04:05"))
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(statusRefresh):
		}
	}
}

// newStatusDeps reads everything status shows from a.
func newStatusDeps(a *app.App, version string) statusDeps {
	d := statusDeps{
		Store: a.Store, Config: a.Config, Layout: a.Layout, Inventory: a.Inventory, Binding: a.Panes.Binding,
		Launchd: func(ctx context.Context) (launchd.Info, error) {
			return launchd.Status(ctx, a.Runner, os.Getuid(), launchd.DefaultLabel)
		},
		DaemonPID: func() (int, error) { return engine.DaemonPID(a.Layout) },
		DiskFree:  inspDiskFree, DiskPath: inspHome(), Now: inspNow,
		Version: version, Factory: statusFactoryControl(a.Layout, a.Config), Volumes: stall.System().Volumes,
	}
	if a.Panes.Agents != nil { // never a nil client in the interface
		d.Herdr = a.Panes.Agents
	}
	if a.Yours != nil {
		d.Yours = a.Yours
	}
	if daemonSys.underSystemd() { // supervisor.go: systemd runs the daemon, not launchd
		unit := reviewUnitName(a.Config)
		d.Launchd = nil
		d.Systemd = func(ctx context.Context) (systemd.Unit, error) { return showUnit(ctx, a.Runner, unit) }
	}
	home, _ := os.UserHomeDir()
	d.Servers = statusServersOf(a.Config, a.Runner, os.Getuid(), home)
	return d
}

// statusScanner is the part of *inventory.Scanner status reads.
type statusScanner interface {
	Scan(ctx context.Context, opts inventory.Options) (inventory.Inventory, error)
}

// statusHerdr is the part of *herdr.Client status reads.
type statusHerdr interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
}

// statusDeps are the sources statusGather reads; nil ones are skipped.
type statusDeps struct {
	Store     *store.Store
	Config    *config.Config
	Layout    paths.Layout
	Inventory statusScanner
	// Herdr reads magnum's panes where they are, Binding (app.App's Panes:
	// on herdr the client of its session, off it the terminal bridge bound
	// to the App's names); Yours is your herdr session's while they are
	// elsewhere (nil = the same): the working agents of both count, as they
	// do toward max_total_working_codex.
	Herdr     statusHerdr
	Yours     statusHerdr
	Binding   terminal.Endpoint
	Launchd   func(ctx context.Context) (launchd.Info, error)
	Systemd   func(ctx context.Context) (systemd.Unit, error) // off macOS, the daemon's unit in place of Launchd (supervisor.go)
	DaemonPID func() (int, error)
	DiskFree  func(path string) (uint64, error)
	DiskPath  string
	Now       func() time.Time
	// Version is this binary's build and ModTime reads a binary's mtime
	// (nil = engine.FileModTime): the daemon's build skew.
	Version string
	ModTime func(path string) (time.Time, bool)
	// DrainerAlive reports whether a drain's drainer still runs (nil =
	// engine.DrainerAlive).
	DrainerAlive func(pid int) bool
	// Factory reads the factory daemon's line (status_daemons.go), false
	// when it is not shown; nil shows none.
	Factory func(ctx context.Context) (daemonControl, bool)
	// Volumes names the volumes other than the boot volume that paths are
	// on, which a stalled daemon's line names (stall.Detector.Volumes); nil
	// names none.
	Volumes func(paths []string) []string
	// Servers reads magnum's own pane servers (panes_status.go) when the
	// config runs panes on one ([panes] backend or factory other than herdr);
	// nil shows none.
	Servers func(ctx context.Context) []statusServer
}

type statusOptions struct {
	Ref   string
	All   bool
	Sizes bool
	// NoGitHub keeps --all from asking GitHub for manual worktree PR states
	// (--watch would otherwise spend rate budget every redraw).
	NoGitHub bool
	// Shadow gathers the shadow tally of each hint backend (statusShadowOf,
	// which reads the eval runs of the last two days): `magnum status` and
	// its --json print it, the dashboard and the board show none.
	Shadow bool
	// Deliveries gathers the delivery records (statusDeliveriesOf):
	// `magnum status` and --json alone, never a screen
	// (statusScreenOptions).
	Deliveries bool
	// Incidents folds today's events into the daily incident line
	// (statusGatherIncidents), under the same rule.
	Incidents bool
}

// statusReport is everything `magnum status` shows (and prints with --json).
type statusReport struct {
	sharedSetups []*engine.SharedSetup // the open ones: their slots get no line of their own

	GeneratedAt time.Time         `json:"generated_at"`
	Daemon      statusDaemon      `json:"daemon"`
	GitHub      statusGitHub      `json:"github"`
	Webhooks    *statusWebhooks   `json:"webhooks,omitempty"` // [webhooks] shadow mode only (status_webhooks.go)
	Codex       *statusCodexUsage `json:"codex_usage,omitempty"`
	Retro       *statusRetro      `json:"retro,omitempty"`
	Learn       *statusLearn      `json:"learn,omitempty"`
	Notes       *statusNotes      `json:"notes,omitempty"`
	// Daemons are the review daemon's and the factory daemon's lines: pid,
	// build, `magnum pause` and a drain (status_daemons.go).
	Daemons []daemonControl `json:"daemons"`
	// Servers are magnum's own pane servers, one line each, when [panes]
	// runs on one (panes_status.go).
	Servers []statusServer `json:"servers,omitempty"`
	// AutoApproved counts the approvals magnum posted as the operator
	// ([[watch]] auto_approve); nil when no watch auto-approves and none
	// stands or was posted today.
	AutoApproved *statusAutoApproved `json:"auto_approved,omitempty"`
	Incidents    *incidents.Day      `json:"incidents,omitempty"` // today's (incidents.go)
	Machine      []statusMachine     `json:"machine,omitempty"`
	Rounds       statusRounds        `json:"rounds"`
	Agents       *statusAgents       `json:"agents,omitempty"`
	CLIs         []statusCLI         `json:"clis,omitempty"`
	// ToolNotes name the newer tool versions a trial found not to work in a
	// pool, and the ones its slots stay on (slots.ToolNotes).
	ToolNotes []string      `json:"tool_notes,omitempty"`
	Pauses    []statusPause `json:"pauses"`
	Pins      []statusPin   `json:"pins,omitempty"`
	Disk      statusDisk    `json:"disk"`
	Memory    *statusMemory `json:"memory,omitempty"`
	// PhoneFailed is since when the messages to the phone fail; nil while
	// they are taken (store.KVPhoneFailed).
	PhoneFailed  *store.PhoneFailure      `json:"phone_failed,omitempty"`
	RunawayGuard string                   `json:"runaway_guard,omitempty"` // its limits in config.toml, or "guard off"
	Runaways     []runaway.Record         `json:"runaways,omitempty"`      // the last 24 hours, the oldest first
	Slots        []inventory.SlotView     `json:"slots"`
	External     []inventory.ExternalView `json:"external,omitempty"`
	Databases    bool                     `json:"databases_listed"`
	OrphanDBs    int                      `json:"orphan_dbs"`
	Queue        []statusPRLine           `json:"queue"`
	Closing      []statusPRLine           `json:"closing"`
	Attention    []statusAttention        `json:"attention"`
	Drift        []inventory.Finding      `json:"drift"`
	Warnings     []string                 `json:"warnings,omitempty"`
	Detail       *statusDetail            `json:"detail,omitempty"`

	// fixLoops and fixOffs are the PRs (by id) with a fix loop in either
	// phase and the PRs switched out of autofix, for the dashboard's K and F
	// (not printed), by who fixes each (fixOwners: the factory's loop and
	// opt-out of a PR it fixes); nil when the registry cannot say.
	fixLoops, fixOffs map[int64]bool
	// fixer is the login the fixer of PR prID of repo pushes and replies as
	// (fixerLogin; the factory's fixer for a PR it fixes, factoryFixer),
	// for the dashboard's f question; nil without a config.
	fixer func(repo string, prID int64) string
	// heldMerges are the held-merge.diff files of the merges held for your
	// y, by PR id (magnum's, heldMergeDiff; the factory's of a PR it fixes),
	// for the dashboard's e.
	heldMerges map[int64]string
	// fixOwners are who fixes each PR and the factory's loops of the PRs it
	// fixes, read once per `magnum status` (fixOwnersOf), for the marks
	// above and the card's fix line.
	fixOwners fixOwners
	// watchPanes are the watches whose review panes are routed or move
	// (panes_watches.go), for the review daemon's line.
	watchPanes []watchPanes

	// pinnedPRs are the registry's pinned PRs and repoNames the repositories'
	// full names by id, for the pins line (statusGatherPins; not printed).
	pinnedPRs []store.PR
	repoNames map[int64]string
}

// statusMachine is one command failing on the review machine in the rounds
// of one repository within engine.MachineWindow (engine.MachineGroup; the
// report's Machine lists them, most rounds first): Cmd is "" when the judge
// named none, Error is the newest round's (untrusted text), Last its time.
type statusMachine struct {
	Repo   string    `json:"repo"`
	Cmd    string    `json:"cmd,omitempty"`
	Error  string    `json:"error"`
	Rounds int       `json:"rounds"`
	Others int       `json:"others,omitempty"` // rounds with another error than Error
	Last   time.Time `json:"last"`
}

// statusAutoApproved is how many approvals magnum posted as the operator
// since local midnight (withdrawn or not) and how many stand on open PRs.
type statusAutoApproved struct {
	Today    int `json:"today"`
	Standing int `json:"standing"`
}

type statusDaemon struct {
	PID           int        `json:"pid"`
	Running       bool       `json:"running"`
	Launchd       string     `json:"launchd,omitempty"`
	LaunchdPID    int        `json:"launchd_pid,omitempty"`
	Systemd       string     `json:"systemd,omitempty"`      // off macOS in place of Launchd: the unit's state ("active (running), pid 4242"; "unknown")
	SystemdUnit   string     `json:"systemd_unit,omitempty"` // the unit ([daemon] systemd_unit)
	SystemdPID    int        `json:"systemd_pid,omitempty"`  // the unit's main process
	StartedAt     *time.Time `json:"started_at,omitempty"`
	LastTick      *time.Time `json:"last_tick,omitempty"`
	TickEnded     *time.Time `json:"tick_ended,omitempty"` // when its last tick ended (store.KVDaemonTickEnded)
	LastPoll      *time.Time `json:"last_poll,omitempty"`
	LastReconcile *time.Time `json:"last_reconcile,omitempty"`
	HerdrUp       *bool      `json:"herdr_up,omitempty"` // as the daemon last saw it
	// PollsFailing are the watches whose radar calls have failed for
	// engine.PollFailingShown or longer (store.KVWatchPoll), the oldest
	// failure first; LastPoll is the daemon's attempt whatever they did.
	PollsFailing []statusPollFailing `json:"polls_failing,omitempty"`
	// DrainingSince is when `magnum daemon-restart --drain` stopped new
	// rounds (engine.KVDaemonDraining); nil when no drain is in progress.
	// DrainerPID is the pid of the command that drains (0 = not recorded).
	DrainingSince *time.Time `json:"draining_since,omitempty"`
	DrainerPID    int        `json:"drainer_pid,omitempty"`
	// Build is what the daemon recorded running at its start
	// (engine.KVDaemonBuild); Skew says when this binary or the one on disk
	// is newer (engine.SkewNote; only while a daemon runs).
	Build *engine.Build `json:"build,omitempty"`
	Skew  string        `json:"build_skew,omitempty"`
	// PromptsLoadedAt is when the running daemon took its prompt snapshot
	// (engine.KVPromptsLoadedAt). PromptsChanged counts the prompt and skill
	// files that differ on disk since (engine.KVPromptsChanged; they take
	// effect at the next restart) and PromptsChangedFiles names them.
	PromptsLoadedAt     *time.Time `json:"prompts_loaded_at,omitempty"`
	PromptsChanged      int        `json:"prompts_changed,omitempty"`
	PromptsChangedFiles []string   `json:"prompts_changed_files,omitempty"`
	// Config is the user config while it differs from the one the running
	// daemon loaded at its start; nil otherwise.
	Config *statusConfig `json:"config_changed,omitempty"`
	// ShellPATH is what the daemon took from the login shell's PATH, at its
	// start or on a retry since ([daemon] shell_path;
	// engine.KVDaemonShellPATH): the count, or why the shell gave none and
	// when the daemon asks again; nil with the key off.
	ShellPATH *engine.ShellPATH `json:"shell_path,omitempty"`
	// Hooks is whether the daemon listens for its agents' hooks
	// (engine.KVDaemonHooks): its socket, or why it polls them alone; nil
	// before a daemon recorded it.
	Hooks *engine.DaemonHooks `json:"hooks,omitempty"`
	// HookAgreement is how often, per agent kind, the agents' own hooks'
	// state agreed with herdr's status at the observe passes of the last
	// 24 hours (agents.ReadHookAgreement); empty while no pass compared
	// them.
	HookAgreement []agents.HookAgreement `json:"hook_agreement,omitempty"`
	// Shadow is, per backend whose agents report their own status through
	// the pane (herdr-core, Rex), how often the hooks, the pane's status and
	// the transcript agreed in the last 24 hours (statusShadowOf): the
	// registry's counts and the trials' (`magnum eval run --panes`) summed;
	// empty while neither counted any.
	Shadow []statusShadow `json:"shadow,omitempty"`
	// Deliveries is what the delivery records of the last 24 hours say
	// (statusDeliveriesOf), for `magnum status` and --json alone; nil while
	// there is none and none is open.
	Deliveries *statusDeliveries `json:"deliveries,omitempty"`
}

// statusShadow is one hint backend's shadow tally (eval.Shadow: per kind and
// pair of sources) of the last 24 hours.
type statusShadow struct {
	Panes  string        `json:"panes"`
	Counts []eval.Shadow `json:"counts"`
}

// statusConfig is the user config (Path) while its bytes differ from the
// ones the running daemon loaded at its start (engine.KVDaemonConfigSum; a
// missing file counts as none): when it changed (ModTime; nil when the file
// is gone), the saved config whose idle restart waits
// (engine.KVConfigRestart), whether launchd runs the daemon, which that
// restart needs (nil when launchd could not be asked), and the daemon's
// refusal to restart on this very file (engine.KVConfigRestartRefused: it
// does not load with the build on disk). It is left out when no daemon runs
// or the daemon recorded no sum.
type statusConfig struct {
	Path       string                       `json:"path"`
	ModTime    *time.Time                   `json:"modified,omitempty"`
	Restart    *engine.ConfigRestartMark    `json:"restart,omitempty"`
	Supervised *bool                        `json:"supervised,omitempty"`
	Refused    *engine.ConfigRestartRefusal `json:"refused,omitempty"`
	// Supervisor is "systemd" when a systemd unit, not launchd, would
	// restart the daemon (supervisor.go); empty for launchd.
	Supervisor string `json:"supervisor,omitempty"`
}

// statusPollFailing is a watch whose radar calls fail: since when, the last
// failure's cause ("HTTP 502") and when one last answered (nil: not since
// it was recorded).
type statusPollFailing struct {
	Watch  string     `json:"watch"`
	Since  time.Time  `json:"since"`
	Error  string     `json:"error,omitempty"`
	LastOK *time.Time `json:"last_ok,omitempty"`
}

// statusCodexUsage is the Codex budget as the daemon last read it from Codex's
// session files, with the [usage] thresholds it is judged against. Pace is
// the share of the budget used over the share of the window elapsed (2.7 runs
// out at 37% of the window); SoftAt and HardAt are when the caps are reached
// at that average pace, left out once reached and when the reset comes first.
// Pace24h is the same ratio over the last 24 hours as the daemon last
// recorded it (engine.KVUsageCodexPace24h), which leaves out one-off spending
// days ago; nil when unknown, when the window reset within the last 24 hours,
// and whenever Pace is. OverruledAt is when `magnum resume --tool` lifted a
// budget-cap pause: the caps wait for Codex's next reading.
type statusCodexUsage struct {
	Percent       int        `json:"percent"`
	WindowMinutes int        `json:"window_minutes,omitempty"`
	ResetsAt      *time.Time `json:"resets_at,omitempty"`
	Plan          string     `json:"plan,omitempty"`
	ReportedAt    *time.Time `json:"reported_at,omitempty"`
	Soft          float64    `json:"soft"`
	Hard          float64    `json:"hard"`
	Pace          float64    `json:"pace,omitempty"`
	Pace24h       *float64   `json:"pace_24h,omitempty"`
	SoftAt        *time.Time `json:"soft_at,omitempty"`
	HardAt        *time.Time `json:"hard_at,omitempty"`
	OverruledAt   *time.Time `json:"overruled_at,omitempty"`
	// HardFallback is [usage] codex_hard_fallback: at the hard cap rounds
	// run without Codex instead of waiting.
	HardFallback bool `json:"hard_fallback"`
	// WithoutCodex are the rounds that started without Codex at the hard
	// cap since the window began (engine.EventRoundWithoutCodex), newest
	// first.
	WithoutCodex []statusWithoutCodex `json:"without_codex,omitempty"`
}

// statusWithoutCodex is one round that ran without Codex at the hard cap:
// its PR ("owner/name#N"), when it started and the event's sentence, which
// names the role that judged in the Codex judge's place and those that sat
// out.
type statusWithoutCodex struct {
	PR      string    `json:"pr"`
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

// statusRetro is the learning loop: whether [learn] schedules the daily
// retro, what the last retro did (engine.KVRetroLast), what the jobs that
// learn from it will take now (engine.LearnInputs: the skill editor's
// misses and declined findings, the notes curation's misses) and which of
// those jobs is off, so that only you can run it, and how many closed PRs
// wait for [learn] settle before a retro takes them. It is left out when
// [learn] is off and no retro ever ran.
type statusRetro struct {
	Enabled     bool                 `json:"enabled"`
	Last        *engine.RetroSummary `json:"last,omitempty"`
	Inputs      *engine.LearnInputs  `json:"inputs,omitempty"`       // nil when the registry could not be read
	EditorOff   bool                 `json:"editor_off,omitempty"`   // [learn] editor is off: only `magnum learn --propose` runs it
	CurationOff bool                 `json:"curation_off,omitempty"` // [notes] curate is empty: only `magnum notes <repo> --curate` runs one
	Settling    *int                 `json:"settling,omitempty"`     // nil when none wait (or no settle delay)
	Settle      string               `json:"settle,omitempty"`       // [learn] settle, when PRs wait for it
}

// statusLearn is the self-improving loop (`magnum learn`): its newest skill
// proposal (when the editor made it and what became of it), how many the
// gate holds for the operator, how many it passed that wait for the
// landing, how many wait for the gate, and the landed version the daemon
// still has to restart on (engine.KVLearnRestart). It is left out when no
// proposal was ever made and no restart waits.
type statusLearn struct {
	Last *statusLearnLast `json:"last,omitempty"`
	Held int              `json:"held"`
	// HeldWhy is why the gate held the oldest held proposal (its reason),
	// and HeldExpires when it expires unless decided
	// (engine.LearnProposalExpires).
	HeldWhy     string                   `json:"held_why,omitempty"`
	HeldExpires *time.Time               `json:"held_expires,omitempty"`
	Passed      int                      `json:"passed"`
	Gating      int                      `json:"gating"`
	Restart     *engine.LearnRestartMark `json:"restart,omitempty"`
}

// statusLearnLast is the newest skill proposal.
type statusLearnLast struct {
	ID      int64     `json:"id"`
	State   string    `json:"state"`
	Created time.Time `json:"created"`
}

// statusNotes is the repository notes in sum: the repositories with notes
// as `magnum notes` lists them, and the line that sums them up
// (notesSummaryLine). It is left out when no repository has notes.
type statusNotes struct {
	Line  string     `json:"line"`
	Repos []notesRow `json:"repos"`
}

type statusGitHub struct {
	Remaining       *int       `json:"remaining,omitempty"`
	Limit           *int       `json:"limit,omitempty"`
	ResetAt         *time.Time `json:"reset_at,omitempty"`
	PollPausedUntil *time.Time `json:"poll_paused_until,omitempty"`
	// Identities is the daemon's meter per identity (engine.KVGitHubCost),
	// sorted by name: the budget left, the calls of the current window by op
	// and the hours as stored. Empty before the daemon wrote a record, and
	// the text then keeps the radar's line.
	Identities []statusGitHubIdentity `json:"identities,omitempty"`
}

// statusGitHubIdentity is one identity's GitHub budget and what its calls
// cost since WindowStart (statusGitHubWindow).
type statusGitHubIdentity struct {
	Identity  string     `json:"identity"`
	Remaining *int       `json:"remaining,omitempty"`
	Limit     *int       `json:"limit,omitempty"`
	ResetAt   *time.Time `json:"reset_at,omitempty"`
	SeenAt    *time.Time `json:"seen_at,omitempty"` // when the call that told the budget returned
	// Low is the run of low budget the floor holds new work for (nil: none).
	Low             *engine.GitHubLow   `json:"low,omitempty"`
	WindowStart     time.Time           `json:"window_start"`
	WindowPoints    int                 `json:"window_points"`
	WindowCalls     int                 `json:"window_calls"`
	WindowRESTCalls int                 `json:"window_rest_calls"`
	WindowOps       []statusGitHubOp    `json:"window_ops"` // costliest first
	Hours           []engine.GitHubHour `json:"hours"`      // the stored hours, ops included
	// Windows are the GraphQL rate-limit windows the daemon's calls answered
	// in (engine.GitHubWindow), oldest reset first, those that reset
	// included.
	Windows []statusGitHubRateWindow `json:"windows"`
	// Unseen are the repositories GitHub did not show to the identity in the
	// last hour (engine.GitHubUnseen).
	Unseen []engine.GitHubUnseen `json:"unseen,omitempty"`
}

// statusGitHubRateWindow is one rate-limit window: what GitHub counted used
// of its limit, what the daemon's calls cost in it, and the rest, spent
// outside magnum's calls.
type statusGitHubRateWindow struct {
	ResetAt time.Time `json:"reset_at"`
	Limit   int       `json:"limit"`
	Used    int       `json:"used"`
	Points  int       `json:"points"`
	Outside int       `json:"outside"`
}

// statusGitHubOp is one op's cost in the window.
type statusGitHubOp struct {
	Op        string `json:"op"`
	Words     string `json:"words"` // engine.GitHubOpWords
	Points    int    `json:"points"`
	Calls     int    `json:"calls"`
	RESTCalls int    `json:"rest_calls"`
}

type statusRounds struct {
	Active int      `json:"active"`
	Max    int      `json:"max"`
	PRs    []string `json:"prs"`
}

type statusAgents struct {
	HerdrUp bool   `json:"herdr_up"`
	Error   string `json:"error,omitempty"`
	// Session is the herdr session of magnum's panes, the one HerdrUp and
	// Error are of; YoursError says why your session, whose working agents
	// count too while the panes are in another, could not be read ("" =
	// read, the same session, or no server of yours running: none works).
	Session    string `json:"session,omitempty"`
	YoursError string `json:"yours_error,omitempty"`
	// Where names the panes' place off herdr ("Rex session reviews"); ""
	// on herdr, where Session is herdr's session.
	Where         string `json:"where,omitempty"`
	WorkingCodex  int    `json:"working_codex"`
	WorkingClaude int    `json:"working_claude"`
	MaxCodex      int    `json:"max_codex"`
	// WorkingOther counts the other agent kinds the configured roles use
	// (droid, omp, any [kinds.<name>]), in [[role]] order.
	WorkingOther []statusKindCount `json:"working_other,omitempty"`
}

// statusCLI is the version of an agent kind's CLI the daemon recorded
// (engine.KVKindVersion).
type statusCLI struct {
	Kind string `json:"kind"`
	engine.KindVersion
}

// statusKindCount is the number of working panes of one agent kind.
type statusKindCount struct {
	Kind    string `json:"kind"`
	Working int    `json:"working"`
}

// statusPause is one reason automation (or part of it) is held back.
type statusPause struct {
	Scope  string     `json:"scope"` // daemon, herdr, infra, needs you (a down service of the machine past its grace, the memory hold, a setup failure several slots share), held (one within its grace), codex, claude, watch:<owner>, identity:<name>, github, github:<identity>
	Reason string     `json:"reason"`
	Detail string     `json:"detail,omitempty"`
	Until  *time.Time `json:"until,omitempty"`
	// Since is when `magnum pause` began and Held how many review requests
	// it holds (engine.KVDaemonPausedAt, KVDaemonPausedHeld; daemon scope),
	// or since when a move of magnum's panes waits (herdr scope).
	Since *time.Time `json:"since,omitempty"`
	Held  int        `json:"held,omitempty"`
	// Using is the model the kind's sessions run while a model is limited
	// (Reason "<model> limited").
	Using string `json:"using,omitempty"`
	Fix   string `json:"fix,omitempty"`
	// Notes are what the operator agent found of a setup failure several
	// slots share, one line each (engine.OperatorNote).
	Notes []string `json:"notes,omitempty"`
}

// statusPin is one pin: a slot, or a PR, that magnum keeps whatever happens
// to the PR (a pin never lapses, `magnum unpin` lets go). Repo and Number
// name the PR (empty for a slot without one), GHState is GitHub's state of
// it and ClosedAt when GitHub merged or closed it, PinnedAt when the pin was
// set by the registry's pin events (nil: they no longer remember). HeldUntil
// is when the pin ends by itself, for the hold `magnum open` set (nil: a
// lasting pin).
type statusPin struct {
	Slot      string     `json:"slot,omitempty"`
	Repo      string     `json:"repo,omitempty"`
	Number    int        `json:"number,omitempty"`
	GHState   string     `json:"gh_state,omitempty"`
	ClosedAt  *time.Time `json:"closed_at,omitempty"`
	PinnedAt  *time.Time `json:"pinned_at,omitempty"`
	HeldUntil *time.Time `json:"held_until,omitempty"`
}

type statusDisk struct {
	Path      string `json:"path"`
	FreeBytes uint64 `json:"free_bytes"`
	MinGB     int    `json:"min_gb"`
	Error     string `json:"error,omitempty"`
}

// statusMemory is the memory line: the machine's memory as the daemon last
// sampled it (engine.KVMachineMemory; the report's Memory is nil before a
// first sample), with magnum's agents from the registry's live sessions:
// AgentsLive counts them and AgentsWorking those herdr last saw working, the
// rest idle (both nil when the registry could not say).
type statusMemory struct {
	engine.MemorySample
	AgentsLive    *int `json:"agents_live,omitempty"`
	AgentsWorking *int `json:"agents_working,omitempty"`
	// Hold is the daemon's hold of new automatic rounds on lasting pressure
	// (engine.KVMemoryHold; nil when none holds).
	Hold *engine.MemoryHold `json:"hold,omitempty"`
}

// statusPRLine is one PR in the QUEUE or CLOSED-pending list.
type statusPRLine struct {
	Repo            string     `json:"repo"`
	Number          int        `json:"number"`
	Title           string     `json:"title"`
	State           string     `json:"state"`
	Next            string     `json:"next"`
	Forced          bool       `json:"forced,omitempty"`
	ReviewRequested bool       `json:"review_requested,omitempty"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`  // GitHub's updatedAt: the dispatcher's order
	ActivityAt      *time.Time `json:"activity_at,omitempty"` // the last activity, which the dashboard shows
	// SnoozedUntil is when the PR's snooze ends (magnum snooze), while it
	// holds; Open counts the earlier findings magnum's latest review left
	// open when it posted none new (the board's "3 open").
	SnoozedUntil *time.Time `json:"snoozed_until,omitempty"`
	Open         int        `json:"open,omitempty"`

	url, author string    // for the dashboard (not printed)
	rec         *store.PR // the registry row, for the dashboard's y/N question (not printed)
}

// statusAttention is one thing that needs a human.
type statusAttention struct {
	Subject string `json:"subject"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

// statusDetail is the card for one PR (or a slot without a PR).
type statusDetail struct {
	Repo       string              `json:"repo,omitempty"`
	PR         *store.PR           `json:"pr,omitempty"`
	Next       string              `json:"next,omitempty"`
	Slot       *inventory.SlotView `json:"slot,omitempty"`
	LastFolder string              `json:"last_folder,omitempty"` // latest assignment when no slot holds it
	Sessions   []statusSession     `json:"sessions"`
	Runs       []store.Run         `json:"runs"`
	Notes      bool                `json:"notes"`                // the repository has a notes file (magnum notes)
	LastRound  *tui.RoundTimings   `json:"last_round,omitempty"` // stage timings of the last round
	// Attention explains why a PR in needs_attention needs the user.
	Attention *attention.Reason `json:"attention,omitempty"`
	// Findings is what magnum's latest posted review concluded.
	Findings *store.ReviewSummary `json:"findings,omitempty"`
	// Evidence counts the PR's evidence map (engine.EvidenceMap): what its
	// rounds read and probed, and what none did; nil when it has none.
	Evidence *engine.EvidenceCounts `json:"evidence,omitempty"`
	// Snooze is the PR's snooze while it holds (magnum snooze, the board's z).
	Snooze *engine.Snooze `json:"snooze,omitempty"`
	// HeldUntil is when the hold `magnum open` set on the PR ends: its pin
	// then goes by itself (nil: not pinned, or a lasting pin).
	HeldUntil *time.Time `json:"held_until,omitempty"`
	// Fix is the PR's fix loop while it runs (magnum fix, autofix) and the
	// findings its fixer left to the author, and FixOff its opt-out of
	// autofix (magnum fix --off); nil when it has none.
	Fix    *statusFixLoop `json:"fix,omitempty"`
	FixOff *engine.FixOff `json:"fix_off,omitempty"`
	// The answer to "can I merge?" of your own open PR: merge_line and
	// look in --json (status_merge.go).
	statusMerge

	isJudge func(role string) bool // a configured judge's role name (actIsJudge)
}

// statusFixLoop is the card's fix loop: its row while it runs (nil once it
// ended), and NeedsYou, the calls of the findings its fixer left to the
// author that magnum can read (engine.FixCalls while the loop waits for the
// re-review of its push, the attention reason's once the loop ended needing
// you). --json prints NeedsYou as fix.needs_you in place of the row's
// entries, which are the fixer's own words. Factory says the factory runs
// the PR's fixes (its owner row names it): the row is then the factory's
// loop (factoryread.FixLoop.State), whose phase may be one only it has
// (local_review, pushing, a next cycle queued), and Unread says, in words,
// that the factory's loop cannot be read (factoryread.Unreadable), never
// magnum's row of the PR in its place. OnYourPrompt is the fixer role
// whose pane works with no run of its loop in flight, on a prompt of yours
// (the board's "fixing · <role>", fixer_panes.go); "" otherwise. Starts is
// when the factory's first cycle in line starts (factoryread.FixLoop.Starts:
// "when one of 2 fix loops is free (…)"), "" for any other loop.
type statusFixLoop struct {
	*engine.FixState
	NeedsYou     []attention.FixCall `json:"needs_you,omitempty"`
	Factory      bool                `json:"factory,omitempty"`
	Unread       string              `json:"unread,omitempty"`
	OnYourPrompt string              `json:"on_your_prompt,omitempty"`
	Starts       string              `json:"starts,omitempty"`
	// Defaults are the author's calls whose safer option the factory's
	// fixers took by default (factoryread.FixLoop.Defaults): information
	// with their threads, no call, whatever the loop does now.
	Defaults []attention.FixCall `json:"defaults,omitempty"`
	// What the off line adds for a loop at work, and the commits the
	// factory kept (status_fix_kept.go).
	statusFixAfter
}

type statusSession struct {
	store.Session
	Live   string `json:"live_status,omitempty"` // herdr's current agent status
	Resume string `json:"resume,omitempty"`      // copy-paste resume command
}
