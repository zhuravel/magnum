// Package engine is magnum's daemon: one tick loop that polls GitHub,
// observes herdr, applies health pauses, consumes CLI requests, dispatches
// review rounds into slots (each round in its own goroutine), releases closed
// PRs after their grace and reconciles the registry with disk, MySQL and herdr.
// Between the ticks an observe clock ([daemon] observe_interval) reads herdr
// for the turns of the runs in flight, so a turn's end is seen within seconds.
// Slow slot work (provisioning, eviction, cleanup, reconcile) runs one job at a
// time on a background heavy worker that reports only through store rows.
//
// The engine owns the PR state machine on top of the store's compare-and-set
// transitions; eligibility.Throttle is the single source of truth for
// re-review timing (prs.next_eligible_at, prs.pending_since), and
// store.Candidates only backstops it.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/cleanup"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/usage"
)

// GitHub is the part of *github.Client the engine uses (one client per
// identity): the poller's reads, and the dismissal of an App approval the
// head left behind (followApproval), made as the App identity.
type GitHub interface {
	Radar(ctx context.Context, org string) ([]github.RepoRadar, github.RateLimit, error)
	// CIStates reads the head rollups (state and counts by state) of the
	// watched repositories' open PRs on every poll (readCI, poll.go); the
	// radar carries none.
	CIStates(ctx context.Context, prs []github.PRRadar) (map[string]github.CIState, github.RateLimit, error)
	Details(ctx context.Context, owner, repo string, numbers []int) (map[int]github.PRDetails, []int, error)
	// ReviewAnswers reads what the inline comments of reviews answer, by
	// node id: the reviews since magnum's latest review that Details left
	// unresolved (resolveAnswers, poll.go).
	ReviewAnswers(ctx context.Context, ids []string) (map[string]github.ReviewAnswer, error)
	// LastReviews reads the last ten reviews of the PRs whose last two are
	// magnum's own (readPastOwn, replies.go).
	LastReviews(ctx context.Context, owner, repo string, numbers []int) (map[int]github.ReviewWindow, error)
	ConfirmStates(ctx context.Context, owner, repo string, numbers []int) (map[int]github.PRState, []int, error)
	Compare(ctx context.Context, owner, repo, base, head string) (github.CompareStats, error)
	// CompareFiles reads base...head's changed files with their patches
	// (the PR's own diff against its base, base_merge.go; triage; reruns).
	CompareFiles(ctx context.Context, owner, repo, base, head string) ([]github.FileDelta, error)
	// ComparePush is CompareFiles with GitHub's status and whether the
	// range has a merge commit (the trivial-delta check, delta.go).
	ComparePush(ctx context.Context, owner, repo, base, head string) (github.PushComparison, error)
	// ReviewsWithMarker with an empty marker lists a PR's last 30 reviews:
	// the since_review fallback when Details' latestReviews was truncated.
	ReviewsWithMarker(ctx context.Context, owner, repo string, number int, marker string) ([]github.Review, error)
	// AllReviews lists every review of a PR and whether the list is
	// complete: what a former identity left standing (dismissFormer).
	AllReviews(ctx context.Context, owner, repo string, number int) ([]github.Review, bool, error)
	DismissReview(ctx context.Context, owner, repo string, number int, reviewID int64, message string) error
	// CreateReview posts a manual verdict (verdict.go).
	CreateReview(ctx context.Context, owner, repo string, number int, commitID, event, body string) (github.RESTReview, error)
	// RequiredChecks reads the checks a branch requires (required.go).
	RequiredChecks(ctx context.Context, owner, repo, branch string) ([]string, bool, error)
	// CommitChecks reads a commit's checks: auto-approval's read of a
	// PR's base tip, whose failing checks do not hold the approval of a
	// head that fails them too (autoapprove_ci_base.go).
	CommitChecks(ctx context.Context, owner, repo, sha string) ([]github.Check, error)
	// CreateIssueComment and EditIssueComment post and edit a PR's review
	// status comment as its posting identity (status_comment.go).
	CreateIssueComment(ctx context.Context, owner, repo string, number int, body string) (github.IssueComment, error)
	EditIssueComment(ctx context.Context, owner, repo string, commentID int64, body string) (github.IssueComment, error)
}

// Herdr is the part of *herdr.Client the tick reads: one snapshot per tick
// (agent statuses for completion, the working-Codex gate, liveness), and
// one per pass of the observe clock while a run is in flight
// (observe_clock.go).
type Herdr interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
}

// Agents is the part of *agents.Manager the engine drives.
type Agents interface {
	ObserveSnapshotAt(ctx context.Context, snap herdr.Snapshot, capturedAt time.Time) ([]agents.Observation, error)
	// ObserveRunsAt is ObserveSnapshotAt for the sessions with a run
	// submitted or at work alone: the observe clock's pass.
	ObserveRunsAt(ctx context.Context, snap herdr.Snapshot, capturedAt time.Time) ([]agents.Observation, error)
	EnsureWorkspace(ctx context.Context, pr store.PR, slotPath string, env map[string]string, label string, roles []config.Role) (agents.Workspace, error)
	EnsurePane(ctx context.Context, pr store.PR, ws agents.Workspace, slotPath string, env map[string]string, role config.Role) (agents.Workspace, error)
	StartAgent(ctx context.Context, pr store.PR, role config.Role, paneID, resume string) error
	ResumeID(ctx context.Context, prID int64, role agents.Role) (string, error)
	Preflight(ctx context.Context, kind string) error
	// LoginStamp fingerprints the kind's login file ("" = none): a login
	// pause a run proved holds until it changes (health).
	LoginStamp(kind string) string
	// LoggedOut reports whether a session's agent sits on its login error,
	// which is no dialog (login_wait.go); it presses nothing.
	LoggedOut(ctx context.Context, s store.Session) (bool, error)
	// LoginStuck proves a session stuck on a lost login from its CLI's own
	// record, or says what is missing; ReplaceLoggedOut proves it again,
	// asks recheck right before it acts, and ends its process by one
	// signal, with no key (login_repair.go).
	LoginStuck(ctx context.Context, s store.Session) (agents.LoginEnd, agents.LoginHold, error)
	ReplaceLoggedOut(ctx context.Context, s store.Session, end agents.LoginEnd, recheck func(context.Context) error) error
	Park(ctx context.Context, pr store.PR) error
	// ParkHard is Park for an agent that will not quit: one still its
	// pane's foreground process after ctrl+c and its kind's exit keys has
	// that pane closed alone and its session closed (a fresh start's second
	// try, parkFresh; a stop's last, parkForStop).
	ParkHard(ctx context.Context, pr store.PR) error
	// ParkSessions parks the PR's live sessions ids names and only them,
	// with Park's guards, each once its quit reached an idle shell and its
	// own pane was closed: the idle park's early park of the agents past
	// their threshold while another agent of the PR stays (parkEarly). It
	// never parks hard, and returns the sessions it parked beside the
	// failures of the others.
	ParkSessions(ctx context.Context, pr store.PR, ids []int64) ([]store.Session, error)
	// PaneEnv is the env a pane of role gets from env: the fix job compares
	// it with the env of a live fixer pane, made for another identity
	// (fixRenewPane).
	PaneEnv(env map[string]string, role config.Role) (map[string]string, error)
	// CloseRetiredPanes closes the idle panes of the PR's parked, closed
	// and lost sessions that no starting or live session of the PR or of
	// another PR records, after every park that worked and a session
	// marked lost (closeRetiredPanes, closePanesJob).
	CloseRetiredPanes(ctx context.Context, pr store.PR) error
	// CloseRetiredPanesIn is CloseRetiredPanes over a snapshot the
	// reconcile took once for every PR with a pane (closeLeftoverPanes).
	CloseRetiredPanesIn(ctx context.Context, pr store.PR, snap herdr.Snapshot) error
	// TidyScratch empties the scratch folders of the PR's idle panes and
	// removes those no live session owns, at the end of a round or a fix
	// cycle (tidyScratch); SweepScratch removes the orphan folders of the
	// scratch roots of checkouts and of the live sessions' folders, at the
	// reconcile after the start and daily (sweepScratch).
	TidyScratch(ctx context.Context, pr store.PR) error
	SweepScratch(ctx context.Context, checkouts []string) error
	// KeepScratch copies what session id's agent wrote by hand since since in
	// its scratch folder to the new folder name of report folder reports, for
	// the fallback judge of a round that was refused (keepRefused).
	KeepScratch(ctx context.Context, id int64, since time.Time, reports, name string) (scratch.Kept, error)
	// ClearShellPanes makes sure, before a round's checkout switches the
	// slot at checkout, that no command runs in the PR's shell panes there:
	// an own leftover is stopped, anything else holds the round
	// (agents.ErrHumanActive, the PR's cooldown started; prepare).
	ClearShellPanes(ctx context.Context, pr store.PR, checkout string) error
	// Quit stops one session's agent and parks its conversation (a cold
	// judge, coldJudge; a session that served its max_session_rounds,
	// rotateSessions; a session parkReloading takes out of the checkout's
	// way).
	Quit(ctx context.Context, s store.Session) error
	// QuitHard quits one session's agent the way ParkHard quits each of a
	// PR's (ctrl+c, the exit keys, then the pane closed), alone, whatever
	// its agent shows: the idle park's quit of an agent stuck on a dialog
	// after a command of magnum's own (park_stuck.go).
	QuitHard(ctx context.Context, s store.Session) error
	// QuitOrForce quits one session as Quit does and, when that fails and
	// decide lets it, the way ParkHard quits each agent (ctrl+c, the exit
	// keys, then the pane closed), holding the session's turn throughout
	// and looking at its pane again right before the hard quit's first key;
	// out says whether the hard quit ran and names the file the composer's
	// text the terms allowed was saved to before it was cleared (a session
	// parkReloading takes out of the checkout's way, reload_quit.go).
	QuitOrForce(ctx context.Context, s store.Session, decide func(error) (agents.ForceTerms, bool)) (out agents.ForceOutcome, err error)
	// ReloadsProject reports whether a session's agent reloads the
	// checkout's project config it loaded while it runs (parkReloading).
	ReloadsProject(ctx context.Context, s store.Session) bool
	// TookNoPrompt reports whether a live Codex session never took a
	// prompt: no id and no rollout longer than agents.RecoverIDAfter after
	// its last prompt (coldJudge).
	TookNoPrompt(ctx context.Context, s store.Session) bool
	// SessionRefusal is the cybersecurity refusal Codex recorded anywhere
	// in Codex session s, in its own rollouts or a helper's at any depth
	// (found false: none, or a session of another kind): read before a
	// Codex role of a PR starts and before a Codex session is renewed
	// (prRefusal).
	SessionRefusal(s store.Session) (agents.TurnError, bool, error)
	// WorkRefusal is the agents manager's gate read of PR prID's work,
	// which starts and types nothing (agents.Manager.WorkRefusal: an
	// *agents.RefusedError, an error of agents.ErrRefusalUnknown, or nil):
	// a clear by hand reads it once after its write, so its answer says
	// when the gate still keeps Codex off the PR (requestCodexFlag).
	WorkRefusal(ctx context.Context, prID int64) error
	// ClearDeadLaunch closes the pane of a launch that never came up which
	// herdr lists under the agent name of session s over an idle shell,
	// replacing s's pane when it is that one, and reports whether the name
	// is gone and the role keeps a pane (quitAgentGone).
	ClearDeadLaunch(ctx context.Context, s store.Session) (bool, error)
	Recover(ctx context.Context, pr store.PR) ([]agents.Recovered, error)
	// Wake takes an agent's hook event as a hint to look at its pane now
	// (agents.Manager.Wake: ctx bounds its later looks, so it is the
	// daemon's), and WaitWakes waits for those looks once the listener
	// stopped (hooks.go).
	Wake(ctx context.Context, ev agenthooks.Event)
	WaitWakes()
	// NewRun, FixPrompt and Submit start the fix job's run (fix.go).
	NewRun(ctx context.Context, pr store.PR, role agents.Role, kind string, round int) (store.Run, error)
	FixPrompt(pr store.PR, role agents.Role, run store.Run, in agents.FixPromptInput) (string, error)
	// WhiteboardPrompt renders the whiteboard job's prompt (whiteboard.go),
	// whose run NewRun and Submit start as the fix job's.
	WhiteboardPrompt(pr store.PR, role agents.Role, run store.Run, in agents.WhiteboardPromptInput) (string, error)
	Submit(ctx context.Context, run store.Run, text string) error
	// Tell gives a fixer whose time ran out its last call within the run,
	// and a finished round's agent still at work the round's stop note
	// (busy_stale.go), whose BackgroundTasks counts the background work
	// its transcript shows still running (ok false: it cannot be read).
	Tell(ctx context.Context, run store.Run, text string) error
	BackgroundTasks(ctx context.Context, run store.Run) (int, bool)
	// EndLeftovers ends the processes the agent of run's session left
	// running in its pane (the shells its own process started and what runs
	// under them, never the agent), and says how many it signalled: a
	// finished round's agent that still works after its stop key and note
	// (busy_stale.go).
	EndLeftovers(ctx context.Context, run store.Run) (int, error)
	// Retell is Tell for a run whose turn ended: the run goes back to
	// work until the agent ends the turn the text starts (a fixer's
	// rewrite of a report that does not fit the skill's format).
	Retell(ctx context.Context, run store.Run, text string) error
	// ContextUsed reads how full a session's context is from its pane's
	// status lines (ok false: no figure), and Compact has its agent compact
	// its conversation and waits for that turn to end: the fix job's
	// compaction before a cycle that resumes the fixer (fix_compact.go).
	ContextUsed(ctx context.Context, s store.Session) (int, bool)
	Compact(ctx context.Context, s store.Session) error
	// TypedDuringRun reports whether someone typed into the pane of run's
	// session while run was in flight, as a claude agent's transcript shows
	// it (false for any other kind): the fix job's settle says so.
	TypedDuringRun(ctx context.Context, run store.Run) bool
}

// Rounds runs one review round (*pipeline.Runner, one per identity) and
// edits the reviews its identity posted.
type Rounds interface {
	RunRound(ctx context.Context, in pipeline.RoundInput) (pipeline.RoundResult, error)
	// AppendToReview adds a last paragraph to a review the identity posted.
	AppendToReview(ctx context.Context, owner, repo string, number int, reviewID int64, text string) error
}

// Slots is the part of *slots.Manager the engine drives.
type Slots interface {
	// Claim hands a free slot of pool to pr, none of those with the ids not.
	Claim(ctx context.Context, pr store.PR, pool config.Pool, not ...int64) (store.Slot, error)
	Checkout(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, targetSHA string) error
	// Fetch and CheckoutFetched split Checkout around its fetch, for a
	// round that reads the head before the checkout moves (parkReloading).
	Fetch(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool) (string, error)
	CheckoutFetched(ctx context.Context, slot store.Slot, pr store.PR, pool config.Pool, targetSHA, fetched string) error
	CreatePRWorktree(ctx context.Context, watch config.Watch, repo string, pr store.PR, targetSHA string) (store.Slot, error)
	Release(ctx context.Context, slot store.Slot, pool config.Pool, reason string) error
	ProvisionPool(ctx context.Context, pool config.Pool, n int) error
	NextSlotNumber(ctx context.Context, pool config.Pool) (int, error)
	Pin(ctx context.Context, slot store.Slot) error
	Unpin(ctx context.Context, slot store.Slot) error
	// ClearPin and Guard serve a review request of a pinned PR
	// (review_unpin.go): the pin goes, the guard's holds stay and are named.
	ClearPin(ctx context.Context, slot store.Slot) error
	Guard(ctx context.Context, slot store.Slot) error
	// Resync puts the slot back in order after the fix job's fixer committed
	// in it: detached at sha (the pushed head, or the old one), recorded as
	// checked out.
	Resync(ctx context.Context, slot store.Slot, sha string) error
	// Reserve, Repair and Adopt serve the open, repair and adopt requests.
	Reserve(ctx context.Context, pr store.PR, pool config.Pool) (store.Slot, error)
	Repair(ctx context.Context, slot store.Slot, pool config.Pool) error
	Adopt(ctx context.Context, pool config.Pool, path string) (store.Slot, error)
	// CheckSchema, ForgetSchema and RecordSchema decide and record a round's
	// schema reload (readinessPlan), ResetFailed counts a reload that failed
	// (RecordSchema clears the count); EnsureSchema reloads for magnum open.
	CheckSchema(ctx context.Context, slot store.Slot, pool config.Pool) (slots.SchemaCheck, error)
	ForgetSchema(ctx context.Context, slot store.Slot) error
	RecordSchema(ctx context.Context, slot store.Slot, c slots.SchemaCheck) error
	ResetFailed(ctx context.Context, slot store.Slot, cause string) (int, error)
	EnsureSchema(ctx context.Context, slot store.Slot, pool config.Pool) (string, error)
	// ProveSchema has the slot's next repair run reset_db too, before it
	// frees the slot: the try of one whose reset_db failed (shared_setup.go).
	ProveSchema(ctx context.Context, slot store.Slot) error
	// RecreateDatabases empties the slot's databases when MySQL refused the
	// round's reload with 3730 (the readiness plan's Recreate);
	// EmptyDatabases empties them the same way before a load magnum does
	// not run itself, its event saying why (the staging resolver's agent's
	// reset_db: emptyDatabases).
	RecreateDatabases(ctx context.Context, slot store.Slot, pool config.Pool) error
	EmptyDatabases(ctx context.Context, slot store.Slot, pool config.Pool, why string) error
	// InstallGems adds the gems the tree the slot holds now locks, with the
	// pool's own commands (the staging resolver's tip: installGems).
	InstallGems(ctx context.Context, slot store.Slot, pool config.Pool) error
	// PinTools gives the slots in use that still name a selector the versions
	// their pool adopted; ToolCandidate and TryTool move a pool to a newer tool version once it
	// passed a trial in one free slot (tool_trials.go).
	PinTools(ctx context.Context, pool config.Pool) error
	ToolCandidate(ctx context.Context, pool config.Pool) (slots.ToolCandidate, bool, error)
	WorthTrying(ctx context.Context, pool config.Pool, c slots.ToolCandidate, paths []string) (bool, error)
	TryTool(ctx context.Context, slot store.Slot, pool config.Pool, c slots.ToolCandidate) (cause string, err error)
}

// Git is the part of *gitx.Client the engine reads (round context, clone
// discovery for repos.clone_path).
type Git interface {
	MergeBase(ctx context.Context, dir, a, b string) (string, error)
	FindClone(ctx context.Context, cloneRoot, owner, name string) (string, error)
	// RevParse and FetchCommit find the first parent of a merged PR's merge
	// commit, the base a post-merge round reviews from (postMergeBase).
	RevParse(ctx context.Context, dir, ref string) (string, error)
	FetchCommit(ctx context.Context, mainClone, sha string, number int) error
	// ChangedNames tells whether a head changes the project config a
	// running agent reloads (parkReloading): every file it changes, which
	// the engine matches itself (git's pathspec folds ASCII case only).
	ChangedNames(ctx context.Context, dir, base, head string) ([]string, error)
	// DiffStat measures the PR's size at a full pass's baseline, in the
	// round's checkout (prSize, fullpass.go).
	DiffStat(ctx context.Context, dir, base, head string) ([]gitx.FileStat, error)
	// ChangedBetween names the files that differ between two heads: the
	// PR's evidence map marks what they held stale (evidence.go).
	ChangedBetween(ctx context.Context, dir, from, to string) ([]string, error)
	// FetchBranch and MergeConflicts tell the fix job whether the head its
	// fixer starts from conflicts with the PR's base (baseConflict): the
	// base branch fetched into the slot's main clone, then `git merge-tree`
	// of the head and that tip.
	FetchBranch(ctx context.Context, mainClone, base string) error
	MergeConflicts(ctx context.Context, dir, head, base string) ([]string, error)
	// IsAncestor tells the fix job's settle whether the head the fixer
	// pushed descends from the PR row's head, a push the poller saw during
	// the run (the base merge `magnum fix-sync` replayed onto: recordFixPush).
	IsAncestor(ctx context.Context, dir, ancestor, rev string) (bool, error)
	// Tree and Blobs read a head's tree: its links, which the files gate,
	// the reload check and the trivial-delta check follow to what they lead
	// to, and the instruction files whose @path imports they follow too
	// (config_links.go).
	Tree(ctx context.Context, dir, rev string, keep func(path string) bool) (gitx.Tree, error)
	Blobs(ctx context.Context, dir, rev string, paths []string) (map[string]string, error)
	// FetchPR brings the head of a trivial push that settles without a
	// round into the PR's clone (refs/pull/N/head, as a round's checkout
	// fetches it), so the gates read its tree (fetchTrivialHead).
	FetchPR(ctx context.Context, mainClone string, number int) (string, error)
}

// Cleaner plans and applies storage cleanup (*cleanup.Planner). PlanFrom
// plans over an inventory the reconcile already scanned.
type Cleaner interface {
	Plan(ctx context.Context, opts cleanup.Options) (cleanup.Plan, error)
	PlanFrom(ctx context.Context, opts cleanup.Options, inv inventory.Inventory) (cleanup.Plan, error)
	Apply(ctx context.Context, plan cleanup.Plan, confirmed bool) (cleanup.Report, error)
}

// Inventory is the reconcile scanner (*inventory.Scanner).
type Inventory interface {
	Scan(ctx context.Context, opts inventory.Options) (inventory.Inventory, error)
	UpsertSlotDatabases(ctx context.Context, inv inventory.Inventory) (inventory.SyncResult, error)
}

// Compile-time checks that the real components satisfy the ports.
var (
	_ GitHub             = (*github.Client)(nil)
	_ Herdr              = (*herdr.Client)(nil)
	_ Agents             = (*agents.Manager)(nil)
	_ deliveryReconciler = (*agents.Manager)(nil)
	_ Rounds             = (*pipeline.Runner)(nil)
	_ Slots              = (*slots.Manager)(nil)
	_ Git                = (*gitx.Client)(nil)
	_ Cleaner            = (*cleanup.Planner)(nil)
	_ Inventory          = (*inventory.Scanner)(nil)
)

// Deps are the engine's collaborators. Config, Store and Logger are
// required; a nil port disables the steps that need it.
type Deps struct {
	Config *config.Config
	Layout paths.Layout
	Store  *store.Store
	Logger *slog.Logger
	// LogRepeats takes the log warnings that repeated (log_repeats.go; nil =
	// not counted). FromApp sets the App's counter.
	LogRepeats func() []app.LogRepeat
	// Now is the clock (nil = time.Now); Sleep waits honouring ctx (nil = a
	// timer). Tests replace both.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	// ObserveSleep is the observe clock's wait between its passes
	// (observe_clock.go; nil = a timer honouring ctx). Tests step it.
	ObserveSleep func(ctx context.Context, d time.Duration) error
	// DryRun: every decision is made (against the store the caller passes,
	// which app.New makes a private copy) but nothing outside the store is
	// changed: no herdr calls besides the snapshot, no agents, no rounds, no
	// slot or cleanup side effects, no toasts. See Recorder.
	DryRun bool

	GitHub func(identity string) GitHub // poll client per identity (nil = none)
	// GitHubEnv is identity's client over env, a token of the daemon's own
	// for one batch of Actions calls (ci_actions.go; FromApp:
	// github.Client.WithEnv); nil = none.
	GitHubEnv  func(identity string, env map[string]string) GitHub
	Herdr      Herdr
	Agents     Agents
	Rounds     func(identity string) Rounds // round runner per identity (nil = none)
	Slots      Slots
	Git        Git
	Inventory  Inventory
	Cleanup    Cleaner
	Notifier   *notify.Notifier
	Identities map[string]identity.Source
	// Runner runs the triage command ([triage]); nil = a round that would
	// triage runs every role.
	Runner execx.Runner
	// LookPath finds an agent kind's CLI on the daemon's PATH (exec.LookPath,
	// which FromApp sets for the daemon), whose version Runner reads at the
	// start and at each health check (cli_version.go); nil = no version is
	// read.
	LookPath func(file string) (string, error)
	// MemoryRunner runs the memory probe's two sysctl commands at the health
	// checks (memory.go; on Linux the probe reads files and runs nothing, but
	// samples only with a runner too); FromApp sets the App's runner, which
	// Runner is too. A port of its own keeps the probe out of the commands a
	// test scripts for Runner. nil = no memory sample.
	MemoryRunner execx.Runner
	// Boot reads the Mac's boot at the start, which ends a drain for a
	// reboot begun on another boot (reboot_drain.go); nil reads it through
	// MemoryRunner, the sysctl runner (ReadBoot), and no runner leaves it
	// unknown.
	Boot func(ctx context.Context) (BootID, error)
	// MachineProcs read and stop the machine's processes for the stray
	// sweep and name the largest for the memory hold's notice (strays.go,
	// memory_hold.go); FromApp sets them for the daemon's own engine. The
	// zero value sweeps nothing and names no process.
	MachineProcs MachineProcs
	// Classifier sets up the retro's classifier for one retro run ([learn],
	// retro.go); nil = the candidates are stored unclassified.
	Classifier func(ctx context.Context, run RetroRun) (Classifier, error)
	// Curator sets up the notes curator for one curation ([notes],
	// notes_curate.go); nil = no curation runs.
	Curator func(ctx context.Context, run CurateRun) (Curator, error)
	// operatorAgents makes the operator agent of one run ([operator],
	// operator_agent.go); nil = none runs. toolReport reads what is known of a
	// pool's tools, for its evidence.
	operatorAgents func(job operatorJob) (operatorAnswerer, error)
	toolReport     func(ctx context.Context, pool config.Pool, sls []store.Slot) map[string]slots.ToolReport
	// Critic sets up the notes critic for one critique ([notes] critic,
	// notes_critic.go); nil = no critique runs.
	Critic func(ctx context.Context, run CriticRun) (Critic, error)
	// Editor sets up the skill editor for one run ([learn] editor_*,
	// learn_edit.go); nil = no edit runs. It works on Checkout, magnum's own
	// checkout (Layout.Home; "" for an installed binary: no edit), through
	// LearnGit, and GoTest runs the format gate's commands there: go or
	// make (args[0]) on dir with the checkout's mise environment.
	Editor   func(ctx context.Context, run EditRun) (Editor, error)
	Checkout string
	LearnGit LearnGit
	GoTest   func(ctx context.Context, dir string, args ...string) (string, error)
	// The gate of a skill proposal (learn_gate.go) replays eval cases
	// in-process; the daemon's wiring sets these to internal/evalrun's (the
	// engine cannot import it: evalrun runs the engine). EvalCase replays
	// one case (evalrun.RunCase), EvalInputs hashes what the review reads
	// with candidate's prompts and skill (evalrun.Inputs and ReviewerInputs
	// of evalrun.WithCandidate; "" = the config itself), EvalRuns lists the
	// stored runs, oldest first (eval.ListRuns of Layout.Eval), and
	// EvalCorpus reads the corpora `magnum eval run` reads by default, with
	// the operator's file ("" = none). Any of them nil: no gate runs and a
	// proposal stays gating.
	EvalCase   func(ctx context.Context, c eval.Case, o EvalGateOptions) eval.CaseRun
	EvalInputs func(candidate string) (inputs, reviewerInputs string, err error)
	EvalRuns   func() ([]eval.Run, error)
	EvalCorpus func() (corpus *eval.Corpus, path string, err error)
	// EvalLocalCorpus reads the local cases' corpus, rounds of the
	// factory's local review (paths.Layout.LearnLocalCorpus; nil, nil when
	// there is none), EvalLocalInputs hashes what a local round reads with
	// candidate's prompts and skill (evalrun.LocalReviewInputs of
	// evalrun.WithCandidate), and EvalRefused says why a case is not
	// replayed ("" = it may be: evalrun.Refused, which names a local case of
	// a task Codex must not see again). The gate takes a local case only as
	// a guard (learn.Guards.Local), and none when either of the first two is
	// nil; a nil EvalRefused leaves the refusal to the replay.
	EvalLocalCorpus func() (*eval.Corpus, error)
	EvalLocalInputs func(candidate string) (string, error)
	EvalRefused     func(ctx context.Context, c eval.Case) string

	// Usage reads Codex's rate-limit snapshot (usage.Codex, which FromApp
	// sets); nil = no budget gauge and no caps.
	Usage func(ctx context.Context, codexHome string, now time.Time) (usage.Snapshot, error)
	// UsageAt reads Codex's rate-limit snapshot at or before a past time
	// (usage.CodexAt, which FromApp sets); nil = no last-day pace next to
	// the window's average.
	UsageAt func(ctx context.Context, codexHome string, at time.Time) (usage.Snapshot, error)
	// CodexLogin reads the login of Codex's auth.json under a CODEX_HOME
	// (usage.CodexLogin, which FromApp sets: a fingerprint of its account,
	// never a token); nil = no restart of the Codex sessions when it
	// changes (codex_login.go).
	CodexLogin func(codexHome string) (usage.Login, error)
	// ClaudeLogin reads the account of Claude Code's login (usage.ClaudeLogin,
	// which FromApp sets: a fingerprint of the account and organization ids
	// in .claude.json, never a token); nil = no restart of the Claude
	// sessions and no lift of a Claude usage-limit pause when it changes
	// (claude_login.go).
	ClaudeLogin func() (usage.Login, error)
	// Clauth reads and switches the clauth accounts for a click in Slack
	// (account_switch.go), which FromApp sets off a dry run; nil = none.
	Clauth clauth.Client
	// Alerts is the alert spool ([alerts] spool_dir, alerts.go), which
	// FromApp sets off a dry run; nil = off.
	Alerts *alertspool.Spool
	// ReviewNeeds are the items of `magnum needs` that come from the
	// review daemon, their number and the first of them for the spool's
	// needs-review.json (its time is the engine's): the CLI's own read of that list (the registries and
	// local files only), which the daemon's wiring sets, since the engine
	// imports neither the CLI nor the screens; an error when magnum's
	// registry or your own PRs were not read. Read once a tick, only while the spool is on and
	// within reviewNeedsTimeout, for the review_needs_you record and the file
	// (review_needs.go). nil = no record.
	ReviewNeeds func(ctx context.Context) (alertspool.Needs, error)
	// CodexHome is the Codex home a session of a role reads
	// (agents.Manager.CodexHome, which FromApp sets); nil = herdr's Codex
	// session hook is not watched (codex_session_hook.go).
	CodexHome func(role config.Role) string
	// Probe checks that a clone's origin answers (`git ls-remote` with the
	// environment gitx gives git); it lifts an infrastructure pause. nil =
	// no probe: the pause lifts when its backoff ends.
	Probe func(ctx context.Context, dir string) error
	// Services checks the machine's services the pools' slots need, the
	// MySQL and the Redis (services.go, internal/services; app.App.Services,
	// which FromApp sets): a service that is down holds the rounds and the
	// slot work of the pools that need it, and the daemon says it once. nil
	// checks none and holds nothing; only the daemon's builder wires a real
	// dialer.
	Services *services.Checker

	// Focus focuses a herdr agent or pane ((*herdr.Client).AgentFocus) and
	// Reveal brings the herdr client to the front of the terminal
	// (reveal.Reveal). With [terminal] reveal_on_attention both run when a
	// PR needs attention or an agent is blocked; nil skips them.
	Focus  func(ctx context.Context, target string) error
	Reveal func(ctx context.Context) error
	// Show shows a pane of magnum's off herdr to a person by its id
	// (app.Panes.ShowRunning: focused in its backend where it can be, the
	// app its panes show in brought to the front when it already runs,
	// never launched), which reveal_on_attention runs
	// in place of Focus and Reveal; FromApp sets it off herdr alone, and
	// Focus wins where both are set. nil skips it.
	Show func(ctx context.Context, pane string) (app.Shown, error)
	// ShowRouted is Show for a pane whose id carries a watch's routed
	// destination's prefix (bridge S13): shown through that destination's
	// stack by the id its server gave (app.Router.PanesOf, then its
	// Panes.ShowRunning), whatever the binding's backend. FromApp sets it
	// with a router; nil skips such a pane.
	ShowRouted func(ctx context.Context, pane string) (app.Shown, error)
	// Stall is the loop watchdog's clock, its wait between looks and the
	// volumes the slots are on (stall.go); its zero value is the real clock
	// and timer, with no volume named.
	Stall stall.Seams
	// Sidebar reports display-only tokens for one of magnum's workspaces
	// (notify.Notifier.Sidebar on the client of the panes' herdr session,
	// which FromApp sets from app.App.Sidebar: the workspace ids are that
	// server's, while the Notifier toasts in yours); nil = no tokens.
	Sidebar func(ctx context.Context, workspaceID string, tokens map[string]string) error
	// Yours is your herdr session ([herdr] socket) when magnum's panes are
	// in another (app.App.Yours, which FromApp sets for an untagged App
	// only); nil = they are in yours, which Herdr reads, or the engine is
	// tagged and never dispatches. Its working Codex agents count toward
	// max_total_working_codex beside the panes'.
	Yours Herdr
	// Binding is where Herdr and Agents drive magnum's panes, whose server
	// numbered the registry's ids (app.App's Panes.Binding, which FromApp
	// sets for an untagged App only: a tagged one runs on a scratch registry
	// where the config puts the review panes). The start records it
	// (store.KVHerdrPanes) when nothing does, and while the config puts the
	// review panes elsewhere (config.Config.ReviewPanes: on herdr, [herdr]
	// review_session) the daemon moves them there (pane_move.go), compared
	// as bindings (terminal.Endpoint.Same); zero = nothing is recorded or
	// moved.
	Binding terminal.Endpoint
	// BindPanes binds a place of magnum's panes to its server's own ids of
	// it (app.BindPanes: Rex's session by its full id, found by its label
	// or made, refused when two sessions share the label; herdr-core's core
	// by its id; herdr's as it is): the move records the place it binds, and
	// the daemon asks whether the place the registry's ids belong to is
	// still there (checkBound). FromApp sets it (App.BindPanes); nil
	// records the config's place as it is and asks nothing.
	BindPanes func(ctx context.Context, b terminal.Endpoint) (terminal.Endpoint, error)
	// Routes is the router of the watches whose [[watch]] panes routes
	// their review panes apart from the daemon's binding (app.Router,
	// bridge S13; watch_move.go): nil when no watch does. FromApp sets it.
	Routes Routes
	// OpenHerdr opens a client of the panes' herdr session (`herdr
	// --session <name>`, which starts its server) in a new terminal window,
	// which the daemon does while that session does not answer (openHerdr).
	// FromApp sets it for the daemon's App whose panes are in a session
	// other than yours; nil = never: your own session is never opened.
	OpenHerdr func(ctx context.Context) error

	// Webhooks reads magnum-relay's events in [webhooks] shadow mode
	// (webhooks.go, which FromApp sets); nil = no consumer.
	Webhooks WebhookSource
	// HookFailures are the StopFailures the agents' hooks proved
	// (app.App.HookFailures, which FromApp sets), handled while the daemon
	// listens (onHookFailure); nil = none.
	HookFailures <-chan app.HookFailure

	// FixLeaseOf reads the factory's lease of a PR's fixes, the PR Number
	// of repo ("owner/name"), from the factory's registry, read only
	// (factoryread.LeaseOf, which FromApp sets for the daemon;
	// fix_lease.go). nil = no reader: the review side reads no lease and
	// holds nothing, as before the factory fixed PRs, and `magnum fix
	// --handover back` refuses, since magnum cannot tell whether the
	// factory worked the PR.
	FixLeaseOf func(ctx context.Context, repo string, number int) (FixLease, error)
	// FactoryCIOf reads the factory's own CI records of a PR, the PR Number
	// of repo ("owner/name"), from the factory's registry and its push
	// record, read only (factoryread.CIIn, which FromApp sets for the
	// daemon; fix_open_ci.go's factoryCIWaits): for a PR the factory fixes,
	// the poll reads its checks on every poll while the factory's start of
	// its CI workflow, or its re-run of a run that started no job, waits, as
	// it does for magnum's own, and reads none of its runs; magnum's own
	// staging deploy waits for the start the factory's push owes and for
	// its run (staging_auto_ci.go). nil = no reader: the poll reads
	// magnum's own records of every PR, as before.
	FactoryCIOf func(ctx context.Context, repo string, number int) (factoryread.CIRecords, error)
	// FactoryCycleOf reads a round of the factory's local review by its
	// cycle's id (review_cycles.id) from the factory's registry, read only
	// (factoryread.CycleOf, which FromApp sets for the daemon;
	// local_check.go): the round a forced re-review of the factory's push
	// builds on, which its request names. nil = no reader: such a
	// re-review runs as a plain forced one, as before it was read.
	FactoryCycleOf func(ctx context.Context, id int64) (factoryread.ReviewCycle, error)
	// FactoryLinks reads the factory's stack links from its registry,
	// read only (factoryread.ReadLinks, which FromApp sets for the daemon;
	// codex_links.go): a PR whose linked PR is flagged, or whose linked or
	// own task is marked never for Codex, is flagged at once, and its Codex
	// work waits while they cannot be read. factoryread.ErrNoRegistry: no
	// factory, no links. nil = no reader: a PR's own flag alone counts, as
	// before the links were read.
	FactoryLinks func(ctx context.Context) (*factoryread.Links, error)

	// Staging reads where each open PR of a repository with staging envs
	// stands on them (internal/staging's read side, staging_status.go);
	// FromApp makes one when a watched repository has [[factory.repo.staging]]
	// entries. nil = none: nothing of staging runs.
	Staging Staging
	// Merges checks a base merge with git's own merge in the repository's
	// mirror under [staging] mirror_dir (default <state dir>/staging),
	// off the tick (base_merge_git.go): the staging client, or, with no
	// staging env, one of its own, which FromApp makes for the daemon.
	// nil = none (a dry run, a tagged App): the PR's own diff decides
	// every base merge, as before.
	Merges BaseMerges
	// mergesOwned: FromApp made Merges for the checks alone, so the stop
	// closes it (closeMerges).
	mergesOwned bool

	// agentHooks is the router of the agents' hook events the engine
	// serves (hooks.go), which FromApp makes before the pane agents'
	// deps that register in it; nil = New makes one.
	agentHooks *hookRouter
	// stagingResolver is the staging client's Resolver (staging_resolve.go),
	// which New binds to the engine; nil without a staging client.
	// stagingAgents makes a resolver job's agent (the pane agent: nil
	// without herdr, and a job then fails).
	stagingResolver *stagingResolver
	stagingAgents   func(stagingAgentJob) (stagingAgent, error)
	// paneEnds ends the learn jobs' agents no job owns (pane_leftovers.go);
	// zero without herdr, which sweeps nothing.
	paneEnds paneEnds
	// whiteboardReserved runs right after a whiteboard job reserved its PR,
	// before its drain's re-check (startWhiteboard); nil but in tests,
	// which answer requests on that reservation there.
	whiteboardReserved func(prID int64)
}

// Options tune Run.
type Options struct {
	// Once runs startup and a single tick, then keeps observing herdr only
	// until the rounds that tick launched are finished and the heavy jobs
	// queued meanwhile are done (the heavy worker runs alongside, as in the
	// daemon, so rounds are observed while heavy work runs), and returns.
	Once bool
	// NoSignals skips installing SIGTERM/SIGINT (stop) and SIGUSR1 (tick now)
	// handlers.
	NoSignals bool
	// Build is this daemon's build (CurrentBuild), recorded at startup as
	// KVDaemonBuild.
	Build Build
	// CheckBuild checks a binary found on disk before the daemon restarts on
	// it ([daemon] restart_on_new_build): it returns the binary's version, or
	// why the binary refuses the configuration. nil = no restart for a new
	// build.
	CheckBuild func(ctx context.Context, path string) (version string, err error)
	// Supervised: launchd runs this daemon and starts it again when it exits
	// non-zero, so it may exit for a new build.
	Supervised bool
	// ShellPATH is what the daemon command took from the login shell's PATH
	// before the engine was built ([daemon] shell_path), recorded at startup
	// (KVDaemonShellPATH, event daemon.shell_path); nil with the key off.
	ShellPATH *ShellPATH
	// ShellPATHRetry reads the login shell's PATH again while the daemon
	// runs, once ShellPATH's read at the start timed out (ShellPATH.Next is
	// set): the engine calls it once, right after it recorded ShellPATH, on
	// a goroutine of its own that its stop ends and waits for, never with
	// Once, and record writes each state a retry reaches through the
	// start's writer (KVDaemonShellPATH; one info event when a retry gives
	// the PATH, none for a failed try). It returns once a retry gave the
	// PATH or failed in a way no retry cures, or ctx ended. nil: no retry.
	ShellPATHRetry func(ctx context.Context, record func(context.Context, ShellPATH))
	// Claim is the daemon lock and hook listener the daemon command took
	// before it built the App (ClaimDaemon): Run holds that lock instead of
	// taking its own, serves the listener once startup is done, and
	// releases both when it returns. nil: Run takes the lock itself and
	// listens for no hooks (the panes then get no hook env either). A dry
	// run takes no claim.
	Claim *Claim
}

// Engine is the daemon. Create it with New or FromApp.
type Engine struct {
	d   Deps
	cfg *config.Config
	st  *store.Store
	log *slog.Logger
	rec *Recorder

	setups *setupWatch // shared_setup.go: around d.Slots

	mu     sync.Mutex
	rounds map[int64]*roundHandle // PRs reserved by a round or an open (reserve)
	// privateRepos are the repositories the last poll found private (repoPrivate).
	privateRepos map[int64]bool
	evicting     map[int64]string // PRs under slot work (an eviction, a park) and why (reserveSlotWork)
	// restartLost are the sessions a restart of the pane server ended that
	// wait to resume in their panes, by PR, until they resume or a park of
	// the PR leaves them to its next round (dropRestartLost), and
	// restartsSaid the restarts said so far (panes_restart.go).
	restartLost  map[int64][]int64
	restartsSaid int
	// workEndedAt is when each PR's last round, fix job or whiteboard job
	// ended in this daemon (workEnded, kvPRWorkEnded's copy): a park planned
	// before it never takes the PR (reserveParkWork, park.go).
	workEndedAt map[int64]time.Time
	// autofixNoRole are the PRs autofix found no fix role for, logged once
	// each (fix_loop.go).
	autofixNoRole map[int64]bool
	// openReads are the reads of GitHub the look of autofix = "open" made in
	// this tick, by PR (the tick's goroutine only), and openFetches its
	// fetches of a base into a clone (openFetchKey) with their errors,
	// guarded by mu: a start in the same tick hands the read to prepareFix,
	// whose look at the base fetches no second time (fix_open.go). Both are
	// nil outside the look.
	openReads   map[int64]externalRead
	openFetches map[string]error
	// openSlotStarts counts, by pool repository, the loops the look started
	// in this tick on PRs without a slot (the tick's goroutine only; nil
	// outside the look): their claims run on their own goroutines, so the
	// pool's free slots do not count them yet (openStart).
	openSlotStarts map[string]int
	// openLoops are the PRs whose fix loop ran since the look last read
	// their events, and openCaught those whose events the look read since
	// the daemon started (fix_open.go), guarded by mu: a loop starts on a
	// round's goroutine too.
	openLoops, openCaught map[int64]bool
	// drainHeld are the PRs whose fix loop a drain held before its next
	// cycle, or whose `magnum fix` it held (holdFix), guarded by mu: a drain
	// that ends without a restart continues them (continueAfterDrain), as
	// the restart's recovery would.
	drainHeld map[int64]bool
	// budgetHeld are the PRs whose fix loop's next cycle, `magnum fix` or
	// autofix a GitHub budget below the floor held (githubBudgetError),
	// guarded by mu: the tick that finds the budget recovered goes on with
	// them (continueBudgetHeld, github_floor.go). budgetWhiteboards are the
	// identities whose low budget left a whiteboard pending (guarded by mu).
	budgetHeld        map[int64]bool
	budgetWhiteboards map[string]bool
	// pauseHeld are the PRs whose held fix waits for its fixer's paused
	// agent kind (heldPause), guarded by mu: the tick that finds the kind no
	// longer paused starts it (continuePauseHeld, fix_held.go).
	pauseHeld map[int64]bool
	// yieldCarry is, by request id, what a request read before a whiteboard
	// job yielded the PR to it (whiteboardHeld.carry), handed to the request
	// when it is answered after the yield (answerYielding), guarded by mu.
	yieldCarry map[int64]any
	// drainWhiteboards is set (guarded by mu) when a drain skipped a
	// whiteboard after a posted review and remembered it
	// (kvPRWhiteboardPending): a drain that ends without a restart makes the
	// pending whiteboards (continueAfterDrain), as the restart's start would.
	drainWhiteboards bool
	// slowWhiteboards is set (guarded by mu) when a status check of
	// Whiteboard that timed out, or its wait, skipped a whiteboard after a
	// posted review and remembered it: the tick that finds the wait over
	// makes the pending whiteboards (continueSlowWhiteboards).
	slowWhiteboards bool
	// pendingWhiteboardsMu keeps two passes over the pending whiteboards
	// (startPendingWhiteboards) from taking the same entry.
	pendingWhiteboardsMu sync.Mutex
	// inflight are the requests answered asynchronously, which handleRequests
	// skips until they complete: those handed to the heavy worker
	// (heavyRequest), an open's (open.go) and an abort's or an ignore's
	// (abort.go).
	inflight map[int64]bool
	roundWG  sync.WaitGroup
	// roundTails counts the round goroutines that have not ended: from
	// before a round drops its reservation until its post-round fix cycle
	// and whiteboard have reserved the PR (or found nothing to do), so an
	// idle restart never falls into the gap between the two (restartBusy).
	roundTails atomic.Int32
	// reboot is the drain for a reboot as the health checks tend it
	// (reboot_drain.go): the tick's own.
	reboot rebootState

	heavy     chan heavyJob
	heavyMu   sync.Mutex
	heavyKeys map[string]bool
	// releasing counts the releases of each pool slot this process runs now
	// (releaseSlot), by slot id, under heavyMu.
	releasing map[int64]int

	// work is the work in flight no registry row shows (work.go:
	// beginWork), by its sequence number, under workMu.
	workMu  sync.Mutex
	workSeq int64
	work    map[int64]WorkItem
	// writeGrace is how long a stop lets a GitHub write as the operator
	// that started finish (operatorWriteGrace; autoapprove_pending.go).
	writeGrace time.Duration

	kick          chan struct{}
	batch         *notify.Batcher
	lastReconcile time.Time
	lastSweep     time.Time // the reconcile's last scratch sweep (scratch.go; the heavy worker only)
	midPoll       bool      // requestsMidPoll is answering requests (the tick's goroutine only)
	herdrUp       *bool
	starts        starter
	dryRounds     int // rounds a dry run planned this tick
	lastSeen      map[string]string
	switchTrouble string              // account_switch.go: the last failed look, the heavy worker's alone
	cleanupTried  map[int64]time.Time // close-grace cleanup attempts per PR
	// deltaLooked is, by PR, the head whose small delta dispatch (or, for a
	// draft that was left out, measureMissedPush) measured
	// again in this run (settleSmallDelta, delta.go). Tick goroutine only.
	deltaLooked map[int64]string
	// wholeRetry are the whole file lists of PRs past the Details' first
	// 100 files whose read failed or did not fit the poll's file reads, by
	// PR, which the poll reads again with a backoff (whole_files.go). Tick
	// goroutine only; a restart empties it, and the first poll of each
	// repository fills it again from the registry (seedWholeRetry), whose
	// repositories wholeSeeded names.
	wholeRetry  map[wholeKey]*wholeRetry
	wholeSeeded map[int64]bool
	// mergeUnreadAt is, by PR, when the poll last asked again for the
	// Details of a PR whose merge state GitHub was still computing
	// (withMergeUnread, merge_facts.go). Tick goroutine only; a restart
	// empties it, which costs each such PR one read.
	mergeUnreadAt map[int64]time.Time
	// logged: when each repeating error was last logged (logOnce, util.go).
	logged map[string]time.Time
	// compares are this tick's GitHub comparisons (compare.go).
	compares compareMemo
	// merges are git's answers to base merges, and a tick's failures and
	// time (base_merge_git.go).
	merges gitMerges
	// links is this tick's read of the factory's stack links
	// (codex_links.go).
	stackLinks stackLinkCache
	// ghMeter is the GitHub cost meter: what every identity's calls cost,
	// and each identity's rate limit (its lowest live reading), which the
	// floor reads (github_cost.go).
	ghMeter githubMeter

	// Urgent toasts run in their own goroutines on toastCtx (surface.go).
	toastMu      sync.Mutex
	toastsClosed bool
	toastWG      sync.WaitGroup
	phoneMu      sync.Mutex             // phone.go: the rows of the phone's alerts
	phoneBusy    map[string]bool        // the keys whose message is on its way
	phoneTimers  map[string]func() bool // the stops of the looks phoneLater planned, by the row's key
	phoneCtx     context.Context        // a stall's message waits on it
	phoneStop    context.CancelFunc
	phoneAfter   func(time.Duration, func()) (stop func() bool) // time.AfterFunc's timer; a test's own
	toastCtx     context.Context
	toastStop    context.CancelFunc
	toastWait    time.Duration // how long shutdown waits for them (0 = toastDrain)
	lastTabBar   string
	// held and pauseToasted are the tick's memory of what it told the
	// operator (operator.go): requested rounds held by them, and the
	// review requests the running pause holds that were toasted.
	held         map[int64]heldWait
	pauseToasted map[string]bool
	// pinWaits are the PRs whose round waits on their pinned slot, since
	// when and whether that was toasted (notePinWaits, operator.go).
	pinWaits map[int64]pinWaitSeen
	// needsMe are the toast keys of the PRs that need the operator offered
	// to the batcher in this run (needs_me.go).
	needsMe map[string]bool
	// pollToasted is the toast key of each watch owner's (lower case)
	// failure streak offered to the batcher in this run (poll_health.go).
	pollToasted map[string]string
	// loopBeat is the loop's heartbeat, which Run and each tick beat and
	// the watchdog reads from its own goroutine (stall.go).
	loopBeat stall.Heartbeat
	// tickEnded is when the last tick ended, by the wall clock, and
	// afterSleep says that the wait since lasted long enough for a sleep of
	// the Mac (poll_health.go). Tick goroutine only.
	tickEnded  time.Time
	afterSleep bool
	// tickStart is when this tick began, and servicesSince when the one
	// before it did: the answers of the machine's services that tick asked
	// for are trusted however old (services.go, services.State.Trusted).
	// tickStart is the tick goroutine's; a step on the heavy worker reads the
	// other one too (answersSince).
	tickStart     time.Time
	servicesSince atomic.Pointer[time.Time]
	// machineLast is the newest round.environment event noteMachine read,
	// and machineToasted the groups it offered to the batcher in this run
	// and when (environment.go). Tick goroutine only.
	machineLast    int64
	machineToasted map[string]time.Time
	// cliRead is, by agent kind, the binary whose version this run read or
	// found recorded (cli_version.go): the version command runs again only
	// once the binary changed, or at every check while mise's shim stands
	// for it because `mise which` is slow; cliFails, by agent kind, the reads that
	// failed and left no stamp, tried again at every health check; cliWhich,
	// by agent kind, the backoff of its `mise which` (probe_backoff.go). Tick
	// goroutine only (startup and health).
	cliRead  map[string]cliStamp
	cliFails map[string]*cliReadFailures
	cliWhich map[string]*probeBackoff
	// wbStatus is the backoff of Whiteboard's status check
	// (whiteboardReady), which round and request goroutines share.
	wbStatus probeBackoff
	// mem is the machine's memory as the health checks sampled it
	// (memory.go), tick goroutine only; memWG waits for the sample in
	// flight, which runs on a goroutine of its own.
	mem   memoryWatch
	memWG sync.WaitGroup
	// sweeping says a scratch sweep runs off the reconcile (scratch.go), on
	// a goroutine of its own that sweepWG waits for, as the stop does
	// (waitScratchSweep); sweepAgain that a drain held one back, so the next
	// reconcile without a drain sweeps again whenever the last began;
	// scratchSeen is a test's look at each step of the engine's own removals
	// of scratch, as it is sent (nil outside tests).
	sweeping    atomic.Bool
	sweepWG     sync.WaitGroup
	sweepAgain  atomic.Bool
	scratchSeen func(scratch.Step)
	// sweepWaiting and sweepWaited, a test's seams (nil in a daemon), hear
	// that the stop begins and ends its wait for the sweep (waitScratchSweep).
	sweepWaiting, sweepWaited func()
	// autoSeen and autoFollow remember, by PR and by automatic approval,
	// what auto-approval last read GitHub's reviews for (autoapprove.go): a
	// PR whose latest round and updatedAt did not move since is not asked
	// again; autoRefused, by PR, the refusal it last recorded for the card
	// (KVPRAutoApproveRefused; "" = none). autoMu guards them and
	// serializes auto-approval, which the tick and a round's goroutine at
	// its end (autoApproveRound) both run. baseChecks are the base tips'
	// checks the gates read, by repository and commit, for baseChecksTTL
	// (autoapprove_ci_base.go), under baseMu: a round's judge gate reads
	// them too (approval_gates.go), and must not wait behind the writes
	// auto-approval makes under autoMu. autoRetry is, by PR, when a read
	// GitHub refused for its rate limit may be made again, autoHeld, by
	// identity, the end of the budget hold last logged, and autoPollPaused
	// the poll's rate-limit pause the pass found (autoapprove_budget.go),
	// under budgetMu, for the same reason: the base tip's read asks them.
	autoMu                            sync.Mutex
	autoSeen, autoFollow, autoRefused map[int64]string
	baseMu                            sync.Mutex
	baseChecks                        map[baseTip]baseTipRead
	// views are, by PR, the required checks of its head read outside
	// GitHub's rollup and when a read that failed may be made again
	// (ci_view.go), under viewMu: the tick's gates and look and a round's
	// judge gate read them.
	viewMu sync.Mutex
	views  map[int64]ciViewState
	// links are, by head, where the links of its tree that steer the
	// review agents lead (config_links.go), under their own mutex: a
	// round's dispatch gates, auto-approval and the needs-you words read
	// them.
	links headLinks
	// ciFixMu guards the read-modify-write of a PR's CI fixes (kvPRCIFix,
	// ci_fix.go): the look, a request and a loop's end write it.
	ciFixMu        sync.Mutex
	budgetMu       sync.Mutex
	autoRetry      map[int64]time.Time
	autoHeld       map[string]time.Time
	autoPollPaused time.Time

	infraMu  sync.Mutex // infrastructure failures (infra.go)
	depsFail depsFailure

	// alertMu guards lowDisk, the repositories whose last slot provision
	// met a disk below its floor (spoolLowDisk, alerts.go).
	alertMu sync.Mutex
	lowDisk map[string]bool
	// needsSpooled is the count of the last review_needs_you record this
	// engine wrote (spoolNeeds, review_needs.go), nil before the first, and
	// needsSpooledAt that record's time;
	// needsReading is set while a read of the count runs, which can outlive
	// its tick past its timeout. needsRead and needsWrite are the warnings
	// of the count's read and write, beatFailing the heartbeat's
	// (spoolBeat, alerts.go): once while they keep failing.
	needsSpooled                       *int
	needsSpooledAt                     time.Time
	needsReading                       atomic.Bool
	needsRead, needsWrite, beatFailing alertspool.Failing

	// unwritten are the Codex flags a refused round could not write, by PR:
	// they count as written and are written again every tick until the
	// write takes (codex_flag.go); releaseFailed, when the release of a
	// flagged PR's slot last failed (park.go). flagMu guards them: a
	// round's goroutine and the heavy worker add to them, the tick reads.
	flagMu        sync.Mutex
	unwritten     map[int64]CodexFlag
	releaseFailed map[int64]time.Time
	// refusalFault, a test's seam (nil in a daemon; flagMu guards it), is the
	// store error of a read of a PR's Codex sessions for a refusal
	// (prRefusal: "sessions", "cleared").
	refusalFault func(read string) error

	// parkFails are the PRs whose last park failed, with the backoff of
	// their next try (park.go). parkMu guards them: the heavy worker writes,
	// the tick reads.
	parkMu    sync.Mutex
	parkFails map[int64]parkBackoff

	// netRuns are the identity checks and token refreshes that could not
	// reach GitHub, retried with backoff (identity_net.go).
	netMu   sync.Mutex
	netRuns map[string]netRun

	// build is this daemon's build, checkBuild and supervised come from
	// Options, and builds tracks new builds on disk (build.go).
	build      Build
	checkBuild func(ctx context.Context, path string) (string, error)
	supervised bool
	builds     buildWatch
	// movingBegun: this daemon announced the move of magnum's panes
	// (pane_move.go; the tick's goroutine only).
	movingBegun bool
	// rebind is the mark that the bound place the registry's ids belong
	// to is gone, so they name no pane any more: why, and when (nil while
	// it is there: rebindWhy, read by panesMoving from any goroutine), and
	// boundChecked when the daemon last asked (checkBound, which the tick,
	// the round's and the jobs' layouts call: under boundMu, which also
	// keeps one ask at a time).
	rebind       atomic.Pointer[goneMark]
	boundMu      sync.Mutex
	boundChecked time.Time
	// routes is the state of the watches' moves of their panes
	// (watch_move.go): the PRs and destinations they hold, the routed
	// places that are gone, and the routed restarts said.
	routes routeState
	// tickSeq counts the ticks begun: a place marked gone, the daemon's
	// own or a watch's routed one, acts no earlier than a tick begun after
	// its mark, and no sooner than goneAskAfter after it (markTooNew).
	tickSeq atomic.Int64
	// herdrOpened is when the daemon last opened the panes' herdr session
	// (openHerdr; the tick's goroutine only).
	herdrOpened time.Time
	// dialogSaid holds the sessions whose dialog the log named
	// (onObservation, under the observe lock), until their agent is no
	// longer blocked.
	dialogSaid map[int64]bool
	// restartRefused is the user config on disk and binary an idle restart
	// was last refused on (restartSafe's key; zero for none) and when, so
	// later ticks check them again only after restartRefuseRetry and never
	// say so again (config_restart.go).
	restartRefused restartRefusal
	// shellPATH is Options.ShellPATH and shellRetry Options.ShellPATHRetry
	// (shell_path.go); the retry runs on a goroutine shellWG waits for, and
	// shellStop, set once it started, ends it.
	shellPATH  *ShellPATH
	shellRetry func(ctx context.Context, record func(context.Context, ShellPATH))
	shellMu    sync.Mutex
	shellStop  context.CancelFunc
	shellWG    sync.WaitGroup
	// shellWaiting and shellWaited, a test's seams (nil in a daemon), hear
	// that the stop begins and ends its wait for the retry
	// (waitShellPATHRetry).
	shellWaiting, shellWaited func()
	// run is what this daemon runs (its build, config and prompts), taken
	// once, at its first use: the start (retry_parked.go).
	runOnce sync.Once
	run     runFingerprint

	once         bool       // Run with Options.Once: no daily retro (retro.go)
	retroMu      sync.Mutex // the running retro (retro.go)
	retroCancel  context.CancelFunc
	retroStarted time.Time
	retroRetry   time.Time // the daily retro GitHub stopped starts again then
	retroWG      sync.WaitGroup

	curateMu      sync.Mutex // the running notes curation (notes_curate.go)
	curateCancel  context.CancelFunc
	curateStarted time.Time
	curateRepo    string
	curateWG      sync.WaitGroup
	curateTried   map[int64]time.Time // repositories whose last curation stored nothing, and when
	curateChecked time.Time           // the last scan for a curation due (the tick's goroutine only)

	operatorMu       sync.Mutex // the running look of the operator agent (operator_agent.go)
	operatorCancel   context.CancelCauseFunc
	operatorStarted  time.Time
	operatorDeadline time.Time
	operatorWG       sync.WaitGroup

	criticMu       sync.Mutex // the running notes critique (notes_critic.go)
	criticCancel   context.CancelFunc
	criticStarted  time.Time
	criticRepo     string
	criticProposal int64
	criticWG       sync.WaitGroup
	criticTried    map[int64]time.Time // proposals whose last critique stopped short, and when

	editMu       sync.Mutex // the running skill edit (learn_edit.go)
	editCancel   context.CancelFunc
	editStarted  time.Time
	editWhat     string // what runs: the skill edit, or the revert of a version (learnRunning)
	editWG       sync.WaitGroup
	gateMu       sync.Mutex // the running gate of a skill proposal (learn_gate.go)
	gateCancel   context.CancelFunc
	gateStarted  time.Time
	gateProposal int64         // the proposal the running gate decides
	gateDone     chan struct{} // closed when the running gate ended (stopGateOf)
	gateRetry    time.Time     // a gate that stopped short starts again after it
	gateWG       sync.WaitGroup
	// learnMu serializes the starts of the learn jobs (the retro, a notes
	// curation, a skill edit, a gate; learn_schedule.go): a start holds it
	// while it checks that no other runs and marks its own running. It is
	// taken before a job's own mutex, never after.
	learnMu      sync.Mutex
	learnChecked time.Time  // the loop's last scan (maybeLearnScan; the tick's goroutine only)
	landRetry    time.Time  // a landing that failed short of a hold tries again after it (the tick's goroutine only)
	corpusMu     sync.Mutex // one rewrite of the learned corpus at a time (learn_corpus.go)

	// leftoverChecked is the last sweep of the learn jobs' leftover agents
	// (sweepLearnPanes), and leftoverSaid what it recorded of those it found
	// (the tick's goroutine only).
	leftoverChecked time.Time
	// leftoversSwept says that a sweep of this daemon looked at all of them: no
	// run of the operator agent starts before (operatorWaits).
	leftoversSwept bool
	leftoverSaid   map[leftoverKey]bool

	usageMu   sync.Mutex // the Codex budget (budget.go)
	usageRead time.Time
	usageSnap *usage.Snapshot
	// usageRecorded is what recordBudget last wrote to kv.
	usageRecorded string
	// usageOverruled is when the operator lifted a budget-cap pause
	// (overruleBudget): the caps wait for a snapshot stamped after it.
	usageOverruled time.Time
	usagePastRead  time.Time
	usagePast      *usage.Snapshot // Codex's reading from recentSpan ago (readPast)
	// usagePaceRecorded is what recordRecentPace last wrote to kv ("none":
	// deleted).
	usagePaceRecorded string

	// codexLoginRead is when the tick last read Codex's login
	// (codex_login.go; the tick's goroutine only).
	codexLoginRead time.Time
	// claudeLoginRead is when the tick last read Claude's login
	// (checkClaudeLogin, once a minute).
	claudeLoginRead time.Time
	// codexHookRead is when the tick last checked the Codex sessions' ids
	// and herdr's Codex session hook, and codexHooksSeen the modification
	// time of each Codex home's hooks.json it saw then (zero: none), by home
	// (codex_session_hook.go; the tick's goroutine only).
	codexHookRead  time.Time
	codexHooksSeen map[string]time.Time
	// restarts are the sessions marked to park once idle, so that their
	// next prompt resumes them in new processes, by session id, loaded from
	// kv on first use (session_restart.go). restartMu guards them: the
	// tick, a round's settle and the heavy worker change them.
	restartMu sync.Mutex
	restarts  map[int64]restartMark

	// hooks is the webhooks consumer's memory in shadow mode (webhooks.go).
	hooks webhookState

	// observeMu serializes the observe passes, the tick's (observe) and the
	// observe clock's (observeRuns): lockObserve. observeSlowAt is when a
	// slow pass of the clock last warned, under observeMu.
	observeMu     sync.Mutex
	observeSlowAt time.Time

	agentHooks *hookRouter

	// The staging status (staging_status.go): the repositories whose
	// Refresh runs now and those whose Refresh returned once in this
	// daemon, by lower-case name, and the cause of each one's failed
	// Refresh last logged, under stagingMu; stagingWG waits for the
	// Refreshes in flight, which stagingStop ends (the stop, before the
	// tick's context ends under Options.Once). stagingPanics counts each
	// repository's Refreshes in a row that panicked, and stagingRetryAt is
	// when its next may start.
	stagingMu      sync.Mutex
	stagingBusy    map[string]bool
	stagingRead    map[string]bool
	stagingLogged  map[string]string
	stagingPanics  map[string]int
	stagingRetryAt map[string]time.Time
	stagingWG      sync.WaitGroup
	stagingCtx     context.Context
	stagingStop    context.CancelFunc
	// stagingStepLogged is the cause of the failed staging Step last
	// logged (staging_deploy.go), under stagingMu; stagingEventMu keeps a
	// deploy's events one at a time (staging_events.go: its record keeps
	// the newest).
	stagingStepLogged string
	stagingEventMu    sync.Mutex
	// The merge facts (merge_facts.go): the repositories whose reads run
	// now, by lower-case name, and the cause last logged of each one's
	// failed rules read (by that name) and of each PR's failed merge-past
	// read (by its record's key), under mergeMu; mergeWG waits for the reads in
	// flight, which run on the tick's context.
	mergeMu     sync.Mutex
	mergeBusy   map[string]bool
	mergeLogged map[string]string
	mergeWG     sync.WaitGroup
	// stagingTendLogged is the cause of the failed Tend of the staging
	// resolutions last logged, and stagingMerges the merge commits of the
	// merged PRs a record names, by stagingMergeKey (staging_cleanup.go),
	// both under stagingMu.
	stagingTendLogged string
	stagingMerges     map[string]string
	// The automatic staging deploys (staging_auto.go), under stagingMu, by
	// lower-case repository name: the job that runs now, when the
	// repository's deploys may start again after waiting for its default
	// branch's CI (with that wait's words), and why its journals could not
	// be read, last logged.
	stagingAutoBusy   map[string]stagingAutoJob
	stagingAutoNext   map[string]stagingMasterWait
	stagingAutoLogged map[string]string
	// stagingRuns is the automatic deploys' read of the runs at each PR's
	// head (staging_auto_ci.go), by PR id, under stagingMu.
	stagingRuns map[int64]stagingRunsRead
}

// New returns an engine over d.
func New(d Deps) *Engine {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepCtx
	}
	e := &Engine{
		d: d, cfg: d.Config, st: d.Store, log: d.Logger,
		rounds:            map[int64]*roundHandle{},
		privateRepos:      map[int64]bool{},
		evicting:          map[int64]string{},
		restartLost:       map[int64][]int64{},
		workEndedAt:       map[int64]time.Time{},
		autofixNoRole:     map[int64]bool{},
		openLoops:         map[int64]bool{},
		openCaught:        map[int64]bool{},
		drainHeld:         map[int64]bool{},
		budgetHeld:        map[int64]bool{},
		budgetWhiteboards: map[string]bool{},
		pauseHeld:         map[int64]bool{},
		yieldCarry:        map[int64]any{},
		heavy:             make(chan heavyJob, 64),
		heavyKeys:         map[string]bool{},
		work:              map[int64]WorkItem{},
		writeGrace:        operatorWriteGrace,
		inflight:          map[int64]bool{},
		lastSeen:          map[string]string{},
		logged:            map[string]time.Time{},
		cleanupTried:      map[int64]time.Time{},
		deltaLooked:       map[int64]string{},
		curateTried:       map[int64]time.Time{},
		criticTried:       map[int64]time.Time{},
		netRuns:           map[string]netRun{},
		cliRead:           map[string]cliStamp{},
		cliFails:          map[string]*cliReadFailures{},
		cliWhich:          map[string]*probeBackoff{},
		kick:              make(chan struct{}, 1),
		starts:            starter{codex: make(chan struct{}, maxCodexStarts)},
		agentHooks:        d.agentHooks,
		stagingBusy:       map[string]bool{},
		stagingRead:       map[string]bool{},
		stagingLogged:     map[string]string{},
		stagingPanics:     map[string]int{},
		stagingRetryAt:    map[string]time.Time{},
		stagingMerges:     map[string]string{},
		stagingAutoBusy:   map[string]stagingAutoJob{},
		stagingAutoNext:   map[string]stagingMasterWait{},
		stagingAutoLogged: map[string]string{},
		mergeBusy:         map[string]bool{},
		mergeLogged:       map[string]string{},
	}
	e.watchSetups() // shared_setup.go: every step of a slot's setup is seen
	if e.agentHooks == nil {
		e.agentHooks = &hookRouter{}
	}
	e.rec = &Recorder{log: d.Logger, st: d.Store, now: d.Now}
	e.toastCtx, e.toastStop = context.WithCancel(context.Background())
	e.phoneCtx, e.phoneStop = context.WithCancel(context.Background())
	e.stagingCtx, e.stagingStop = context.WithCancel(context.Background())
	if d.Notifier != nil && !d.DryRun {
		// Informational toasts (reviews posted, new repositories) share one
		// batch; its summary title counts each kind.
		e.batch = &notify.Batcher{Notifier: d.Notifier, Key: "info", Now: d.Now}
	}
	if d.stagingResolver != nil {
		d.stagingResolver.bind(e)
	}
	return e
}

// appAgentsHerdr is the herdr the App's agents drive (app.App's
// Panes.Agents: on herdr its client, off it the terminal bridge bound to the
// App's manager's names), or its herdr client where an App holds no stack
// of panes (an App a test builds); nil with neither, never a nil client in
// the interface.
func appAgentsHerdr(a *app.App) agents.Herdr {
	switch {
	case a.Panes.Agents != nil:
		return a.Panes.Agents
	case a.Herdr != nil:
		return a.Herdr
	}
	return nil
}

// appHerdr is appAgentsHerdr as the tick reads it (Deps.Herdr).
func appHerdr(a *app.App) Herdr {
	if h := appAgentsHerdr(a); h != nil {
		return h
	}
	return nil
}

// untaggedDeps wires what only the daemon's own engine (an untagged App's)
// uses: your panes, the binding the registry's ids belong to and its
// move, the watches' routed destinations (watch_move.go), and the volumes
// the slots are on, which a stall names (stall.go).
func untaggedDeps(d *Deps, a *app.App) {
	if a.Yours != nil {
		d.Yours = a.Yours
	}
	d.Binding = a.Panes.Binding
	d.BindPanes = a.BindPanes // asked only with a config (panesMoveDue, checkBound)
	if r, run := a.Router, a.Runner; r != nil {
		d.Routes = r
		d.ShowRouted = func(ctx context.Context, pane string) (app.Shown, error) {
			dest, id, err := r.PanesOf(pane)
			if err != nil {
				return app.Shown{}, err
			}
			return dest.Panes.ShowRunning(ctx, run, id)
		}
	}
	if cfg := a.Config; cfg != nil {
		d.Stall.Volumes = func() []string { return stall.System().Volumes(cfg.ReviewWorkPaths()) }
	}
	if a.Scratch != nil && a.Runner != nil && !a.DryRun {
		d.MachineProcs = systemProcs(a.Runner, a.Scratch, appAgentsHerdr(a), a.Stacks) // strays.go
	}
}

// FromApp wires an engine to the App's real components; mods then change
// its Deps (the daemon's wiring sets the gate's eval seams there).
func FromApp(a *app.App, mods ...func(*Deps)) *Engine {
	d := Deps{
		Config: a.Config, Layout: a.Layout, Store: a.Store, Logger: a.Logger, DryRun: a.DryRun,
		Herdr: appHerdr(a), Agents: a.Agents, Slots: a.Slots, Git: a.Git, Inventory: a.Inventory,
		Cleanup: a.Cleanup, Notifier: a.Notify, Identities: a.Identities, Usage: usage.Codex, UsageAt: usage.CodexAt, Runner: a.Runner,
		MemoryRunner: a.Runner, CodexLogin: usage.CodexLogin, ClaudeLogin: usage.ClaudeLogin,
		agentHooks: &hookRouter{}, // the pane agents below register in the engine's
	}
	if a.LogRepeats != nil {
		d.LogRepeats = a.LogRepeats.Take
	}
	if a.Agents != nil {
		d.CodexHome = a.Agents.CodexHome
	}
	if !a.DryRun {
		d.Clauth = clauth.New()
	}
	if a.Config != nil && !a.DryRun {
		d.Alerts = alertspool.New(a.Config.Alerts.SpoolDir, alertspool.Review)
	}
	d.GitHub = func(id string) GitHub {
		if c := a.GitHub(id); c != nil {
			return c
		}
		return nil
	}
	d.GitHubEnv = func(id string, env map[string]string) GitHub {
		if c := a.GitHub(id); c != nil {
			return c.WithEnv(env)
		}
		return nil
	}
	d.Rounds = func(id string) Rounds {
		if r := a.Pipeline[id]; r != nil {
			return r
		}
		return nil
	}
	if a.Herdr != nil {
		d.Focus = a.Herdr.AgentFocus
	} else if p, run := a.Panes, a.Runner; p.Terminal != nil && run != nil {
		// Off herdr: the pane focused through its backend and its app
		// raised (health.go's showAttention), only an app that already
		// runs: the daemon launches none.
		d.Show = func(ctx context.Context, pane string) (app.Shown, error) { return p.ShowRunning(ctx, run, pane) }
	}
	if a.AgentTag == "" {
		// A tagged engine (a replay, the factory's local review) never
		// dispatches: nothing reads its Codex count. Its registry is a
		// scratch one, in the configured session: nothing to record or move.
		untaggedDeps(&d, a)
	}
	if a.Sidebar != nil {
		d.Sidebar = a.Sidebar.Sidebar
	}
	if h := appAgentsHerdr(a); h != nil && !a.DryRun && a.AgentTag == "" && a.Config != nil {
		// The retro's agent (retro_pane.go): an agents manager of its own,
		// over a scratch registry, tagged apart from the PRs' agents; the
		// live registry shares the per-model limits with the rounds. Off
		// herdr each job reads its agents through its own manager's view
		// (paneAgent.open).
		pd := paneDeps{
			Config: a.Config, Layout: a.Layout, Logger: a.Logger, Herdr: h, Keys: h.AgentSendKeys, CloseWorkspace: h.WorkspaceClose,
			Store: a.Store, Hooks: d.agentHooks, Agents: learnAgents(h, a), // hooks.go
		}
		d.Classifier = paneClassifiers(pd)
		// The notes curator (notes_curate.go) and the skill editor
		// (learn_edit.go) are the same kind of agent.
		d.Curator = paneCurators(pd)
		d.Critic = paneCritics(pd)
		d.operatorAgents = paneOperators(pd) // operator_pane.go
		if a.Store != nil && a.Runner != nil {
			d.toolReport = slots.ToolSource{Get: a.Store.GetKV, Run: a.Runner, Mise: a.Mise}.Report
		}
		d.Editor = paneEditors(pd)
		d.stagingAgents = paneStagingAgents(pd) // staging_resolve_agent.go: the staging resolver's agent
		// pane_leftovers.go: the agents of the learn jobs no job owns.
		d.paneEnds = paneEnds{Keys: pd.Keys, CloseWorkspace: pd.CloseWorkspace}
	}
	if a.Layout.Home != "" && !a.DryRun && a.AgentTag == "" && a.Git != nil && a.Runner != nil && a.Config != nil {
		// The skill editor works on the checkout the daemon runs from.
		d.Checkout, d.LearnGit = a.Layout.Home, a.Git
		var keys []string
		for _, id := range a.Config.Identities {
			if id.PrivateKeyEnv != "" {
				keys = append(keys, id.PrivateKeyEnv)
			}
		}
		d.GoTest = goTestRunner(a.Runner, a.Mise, a.Layout.Home, a.Layout.DB(), keys)
	}
	if a.Git != nil {
		d.Probe = gitProbe(a.Git)
	}
	d.Services = a.Services // services.go: the daemon's App alone has one
	d.Webhooks = webhookSource(a)
	if a.AgentTag == "" && a.Layout.Valid() {
		// fix_lease.go: the factory's lease of the PRs it fixes, from its
		// registry, read only; a replay or a local review reviews no PR the
		// factory fixes.
		d.FixLeaseOf = factoryLeaseReader(a.Layout, time.Now)
		// fix_open_ci.go: the factory's start of a PR's CI workflow and its
		// re-run, which the poll waits for as for magnum's own, read only.
		d.FactoryCIOf = factoryCIReader(a.Layout)
		// local_check.go: the local round a re-review of the factory's
		// push builds on, by its cycle's id, read only.
		d.FactoryCycleOf = factoryCycleReader(a.Layout.FactoryDB())
		// codex_links.go: the factory's stack links, which flag a stacked
		// task's PR at once, read only.
		layout := a.Layout
		d.FactoryLinks = func(ctx context.Context) (*factoryread.Links, error) { return factoryread.ReadLinks(ctx, layout) }
	}
	if a.HookFailures != nil {
		d.HookFailures = a.HookFailures // hooks.go
	}
	if !a.DryRun && a.AgentTag == "" {
		d.LookPath = exec.LookPath // the daemon's own agent CLIs (cli_version.go)
	}
	// staging_status.go: only with a watched repository's staging envs;
	// staging_deploy.go: the client's engine parts, bound once the engine
	// exists.
	bound := &stagingBound{}
	if s := stagingFromApp(a, bound); s != nil {
		d.Staging = s
		d.stagingResolver = bound.resolver // staging_resolve.go
	}
	d.Merges, d.mergesOwned = mergesFromApp(a, d.Staging, bound) // base_merge_git.go
	if a.Runner != nil && a.Config != nil && a.Herdr != nil {
		// The session revealed is the panes': it shows the PR's agents.
		// Off herdr there is no herdr client to reveal: Show raises the
		// backend's app.
		term, herdrBin, session := a.Config.Terminal, os.Getenv("HERDR_BIN_PATH"), a.PaneSession.Name
		d.Reveal = func(ctx context.Context) error {
			_, err := reveal.Reveal(ctx, a.Runner, term, herdrBin, reveal.Options{Session: session})
			return err
		}
		if a.AgentTag == "" && !a.DryRun && execx.OnMac() && !a.Panes.Binding.Same(a.Config.YourPanes()) {
			// The daemon opens a named session of its panes that does not
			// answer (openHerdr), never yours, and only on macOS: no
			// herdr client opens on a screen off it (reveal.Reveal runs
			// nothing there).
			d.OpenHerdr = func(ctx context.Context) error {
				_, err := reveal.Reveal(ctx, a.Runner, term, herdrBin, reveal.Options{Session: session, NewWindow: true})
				return err
			}
		}
	}
	for _, m := range mods {
		m(&d)
	}
	e := New(d)
	bound.bind(e)
	hookApp(a, e)
	return e
}

// hookApp sets the App's hooks that call the engine FromApp built: the
// slots' save alert, the scratch sweep's work in flight, the GitHub clients'
// meters and the rounds' pause of a logged-out kind.
func hookApp(a *app.App, e *Engine) {
	if a.Slots != nil && a.AgentTag == "" && !a.DryRun {
		a.Slots.SetSaveAlert(e.toastSaveFailed) // slot_saves.go: a review slot whose save keeps failing
	}
	if a.Scratch != nil && a.AgentTag == "" && !a.DryRun {
		// scratch.go: its agents manager's removals are the daemon's work
		// in flight, and its sweep waits out a drain. A tagged App's space
		// is the factory's, whose own engine holds the hook.
		a.Scratch.SetWork(e.spaceWork)
	}
	if a.Config != nil && a.GitHub != nil {
		for _, id := range a.Config.Identities {
			if c := a.GitHub(id.Name); c != nil {
				c.Meter = e.meterGitHub(id.Name) // github_cost.go: before the clients' first call
			}
		}
	}
	for _, r := range a.Pipeline {
		if r != nil {
			r.OnPause = e.PauseTool       // a run that proves a kind logged out pauses it before the round ends
			r.LoginPaused = e.LoginPaused // login_wait.go: an agent's failure meanwhile is a wait
		}
	}
}

// Planned returns what a dry run would have done (empty otherwise).
func (e *Engine) Planned() []PlannedOp { return e.rec.Ops() }

// Kick asks the running loop for a tick now (what SIGUSR1 does).
func (e *Engine) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// ErrSchemaChanged is what Tick and Run return once another magnum binary
// migrated the registry under the running daemon (store.SchemaChanged): this
// binary's queries target the old schema, so the daemon exits non-zero and
// launchd starts it again from the new binary.
var ErrSchemaChanged = errors.New("schema migrated under the daemon; exiting for launchd to restart")

// ErrOpsLockHeld is what Run returns when the daemon lock is held by a magnum
// command running slot work in-process (it holds layout.OpsLock() too): the
// daemon exits non-zero so launchd starts it again once that work is done.
var ErrOpsLockHeld = errors.New("a magnum command holds state/ops.lock for in-process slot work; exiting so launchd starts the daemon again")

// Run is the daemon: lock, pidfile, startup, then a tick every
// daemon.poll_interval (or on Kick/SIGUSR1) until ctx ends or SIGTERM. It
// returns nil when another daemon holds the lock ("already running"), so
// launchd does not restart it in a loop, but ErrOpsLockHeld when a magnum
// command holds it for in-process slot work, and ErrSchemaChanged when the
// registry was migrated under it, so launchd starts it again. A dry run
// takes neither the lock nor the pidfile (it changes nothing a real daemon
// could see).
func (e *Engine) Run(ctx context.Context, opts Options) error {
	if !e.d.DryRun {
		unlock, held, err := e.lockDaemon(opts.Claim)
		if err != nil {
			return fmt.Errorf("engine: lock: %w", err)
		}
		if held {
			return e.lockHeld()
		}
		defer unlock()
		if err := writePid(e.d.Layout.Pid()); err != nil {
			return fmt.Errorf("engine: pidfile: %w", err)
		}
		defer os.Remove(e.d.Layout.Pid())
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !opts.NoSignals {
		sigs := make(chan os.Signal, 4)
		signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGUSR1)
		defer signal.Stop(sigs)
		// A signal handler that panicked would leave SIGTERM caught and
		// unanswered: the daemon stops instead.
		go e.safely(ctx, "signal handler", "", func() {
			for {
				select {
				case <-ctx.Done():
					return
				case s := <-sigs:
					if s == syscall.SIGUSR1 {
						e.Kick()
						continue
					}
					e.log.Info("stopping", "signal", s.String())
					cancel()
					return
				}
			}
		}, func(context.Context, string) { cancel() })
	}
	defer e.shutdown()

	e.once = opts.Once
	e.build, e.checkBuild, e.supervised = opts.Build, opts.CheckBuild, opts.Supervised
	e.shellPATH, e.shellRetry = opts.ShellPATH, opts.ShellPATHRetry
	e.log.Info("magnum daemon starting", "pid", os.Getpid(), "dry_run", e.d.DryRun, "once", opts.Once)
	// stall.go: the watchdog looks from here on, a startup stuck before the
	// first tick included; it stops before the shutdown.
	e.beat()
	defer e.goStallWatch(ctx)()
	if err := e.loadPrompts(ctx); err != nil {
		e.log.Error("magnum daemon refusing to start", "err", err)
		return err
	}
	e.startup(ctx)
	// hooks.go: Serve returns, then the Wakes' later looks are waited for,
	// before the shutdown and before the caller closes the registry.
	defer e.startHooks(ctx, cancel, opts.Claim)()
	if opts.Once {
		idle := make(chan struct{})
		worker := make(chan struct{})
		go func() {
			defer close(worker)
			e.heavyWorkerUntil(ctx, idle)
		}()
		if err := e.Tick(ctx); errors.Is(err, ErrSchemaChanged) {
			cancel()
			close(idle)
			<-worker
			return err
		} else if err != nil {
			e.warnTick(err)
		}
		e.observeUntilIdle(ctx)
		close(idle)
		<-worker
		return nil
	}

	worker := make(chan struct{})
	go func() {
		defer close(worker)
		e.heavyWorker(ctx)
	}()
	hooks := e.goWebhooks(ctx)         // webhooks.go: shadow mode's consumer
	observing := e.goObserveClock(ctx) // observe_clock.go: the turns in flight, between the ticks
	// staging_deploy.go: the live deploys' steps, ended before the
	// shutdown closes the staging client.
	stepping := e.goStagingSteps(ctx, stagingStepEvery)
	defer func() { cancel(); <-worker; <-hooks; <-observing; <-stepping }()

	interval := e.cfg.Daemon.PollInterval.Duration // Config.Validate keeps it positive
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		case <-e.kick:
			timer.Stop()
		}
		if err := e.Tick(ctx); errors.Is(err, ErrSchemaChanged) || errors.Is(err, ErrRestartForBuild) || errors.Is(err, ErrRestartForLearn) ||
			errors.Is(err, ErrRestartForConfig) || errors.Is(err, ErrRestartForPanes) {
			return err
		} else if err != nil && ctx.Err() == nil {
			e.warnTick(err)
		}
		timer.Reset(interval)
	}
}

// lockHeld decides Run's answer when the daemon lock is taken: by another
// daemon (nil, "already running"), or by a magnum command running slot work
// in-process, which holds ops.lock while it holds the daemon lock
// (ErrOpsLockHeld). Probing ops.lock takes it for an instant.
func (e *Engine) lockHeld() error {
	ops := e.d.Layout.OpsLock()
	unlock, held, err := AcquireLock(ops)
	switch {
	case err != nil:
		e.log.Warn("magnum daemon already running (ops.lock unreadable); exiting", "lock", e.d.Layout.Lock(), "ops_lock", ops, "err", err)
		return nil
	case held:
		e.log.Info(ErrOpsLockHeld.Error(), "ops_lock", ops)
		return ErrOpsLockHeld
	}
	unlock()
	e.log.Info("magnum daemon already running; exiting", "lock", e.d.Layout.Lock())
	return nil
}

// shutdownWait is how long a daemon stop waits for its rounds, the retro,
// the notes curation, the skill edit and gate, a memory sample, a scratch
// sweep and a retry of the login shell's PATH to stop.
const shutdownWait = 30 * time.Second

// shutdown stops rounds (their runs stay observed, never re-sent), a
// running retro, notes curation, skill edit and gate, and a retry of the
// login shell's PATH, waits for them, a memory sample and a scratch sweep
// in flight (which Run's context ends, or their timeouts) briefly, drops
// the heavy jobs still queued, flushes
// pending toasts and gives urgent toasts still retrying a bounded time
// before cancelling them.
// A GitHub write as the operator a round's goroutine started finishes within
// that wait (shutdownWait): its grace (writeContext) is no longer than it.
func (e *Engine) shutdown() {
	defer e.d.Alerts.FlushNeeds(needsFlush) // review_needs.go: the last state of what waits on you
	e.mu.Lock()
	for _, h := range e.rounds {
		h.cancel()
	}
	e.mu.Unlock()
	e.stopRetro()
	e.stopCurate()
	e.stopCritic()
	e.stopOperator()
	e.stopEdit()
	e.stopGate()
	e.stopShellPATHRetry() // shell_path.go
	done := make(chan struct{})
	go func() {
		e.roundWG.Wait()
		e.retroWG.Wait()
		e.curateWG.Wait()
		e.criticWG.Wait()
		e.operatorWG.Wait()
		e.editWG.Wait()
		e.gateWG.Wait()
		e.memWG.Wait()
		e.mergeWG.Wait()       // merge_facts.go
		e.waitScratchSweep()   // scratch.go
		e.waitShellPATHRetry() // shell_path.go
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownWait):
		e.log.Warn("rounds, the retro, the notes curation, the skill edit, the skill gate, the memory sample, the merge facts' reads, the scratch sweep or the retry of the login shell's PATH did not stop within 30s")
	}
	e.noteRetroRunning(context.Background()) // a retro that stopped no longer holds the CLI
	e.dropHeavy()                            // Run's worker stopped before the shutdown: what it left queued
	e.flushGitHubCost(context.Background(), true)
	if e.batch != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := e.batch.Flush(ctx); err != nil {
			e.log.Warn("flush toasts", "err", err)
		}
	}
	e.stopToasts()
	e.stopStaging(10 * time.Second) // staging_status.go: its Refreshes saw the stop; then its clones
	e.log.Info("magnum daemon stopped")
}

// observeUntilIdle keeps observing herdr every poll interval while rounds
// launched by a --once tick are running (polling is their completion
// signal); the heavy worker runs alongside.
func (e *Engine) observeUntilIdle(ctx context.Context) {
	interval := e.cfg.Daemon.PollInterval.Duration // Config.Validate keeps it positive
	for e.activeRounds() > 0 {
		if err := e.d.Sleep(ctx, interval); err != nil {
			return
		}
		e.observe(ctx)
		e.loopBeat.End(e.stallNow()) // stall.go: a --once daemon's loop is these passes now
	}
	e.roundWG.Wait()
}

// Tick runs one iteration of the daemon loop. Steps log their own failures;
// the returned error joins them for the caller's information. A registry
// migrated by another binary stops the tick before any step
// (ErrSchemaChanged), and so does an idle restart (restartForBuild): on a
// new build (ErrRestartForBuild, restart_on_new_build), a landed skill
// version (ErrRestartForLearn), a saved config (ErrRestartForConfig) or a
// move of magnum's panes to another herdr session (ErrRestartForPanes).
func (e *Engine) Tick(ctx context.Context) error {
	e.beat() // stall.go: the loop is alive
	e.tickSeq.Add(1)
	if changed, err := e.st.SchemaChanged(ctx); err != nil {
		e.warnUnlessStopped(ctx, err, "read schema version")
	} else if changed {
		e.log.Error(ErrSchemaChanged.Error())
		return ErrSchemaChanged
	}
	if err := e.restartForBuild(ctx); err != nil {
		return err
	}
	now := e.now()
	e.afterSleep = e.sleptBefore(now)
	e.beginAnswers(now)
	defer func() { e.tickEnded = e.now().Round(0) }()
	var errs []error
	e.compares.reset()   // a comparison serves the tick that made it
	e.stackLinks.reset() // codex_links.go: and so does a read of the factory's links
	e.setKV(ctx, store.KVDaemonLastTick, store.FormatTime(now))
	defer e.endTick(ctx) // stall.go: the tick that began here ends (one that stopped above began none)
	e.heartbeat()
	// Requests come first: the GitHub poll takes seconds (about 12 with
	// several watches), and a CLI or screen waiting for an answer gave up
	// before it came. The requests that arrive during the poll are handled
	// between its GitHub calls (requestsMidPoll, poll.go).
	e.handleRequests(ctx)
	e.refreshIdentities(ctx)
	e.retryIdentities(ctx)
	if err := e.poll(ctx); err != nil {
		errs = append(errs, err)
	}
	e.capPushes(ctx) // fix_confirm.go: a fix whose push GitHub did not confirm in time fails, the poll failed or not
	ts := e.observe(ctx)
	e.health(ctx)
	e.handleRequests(ctx)
	e.closeGrace(ctx)
	e.stagings(ctx) // staging_status.go: the open PRs' staging status; each Refresh runs off the tick
	// agent_fault_retry.go: a failed round's agent fault gets one more
	// round 30 minutes after its park, before dispatch.
	e.retryAgentFaults(ctx, false)
	// github_floor.go: the work the GitHub budget held, once it recovered,
	// before dispatch gives the PR to another round.
	e.continueBudgetHeld(ctx)
	e.continuePauseHeld(ctx)   // fix_held.go: the held fixes the fixer's pause held, once it ended
	e.endOpenHolds(ctx)        // open_hold.go: a PR whose hold ended goes on in this dispatch
	e.ciAfterPushes(ctx)       // ci_dispatch.go: the CI of magnum's own pushes, before the look reads their starts
	e.endSessionOffs(ctx)      // fix_off.go: before the handover and the look read them
	e.handOvers(ctx)           // fix_handover.go: a PR whose fix work ended flips to the factory before the look could start a loop
	e.sweepLeaseUnreads(ctx)   // fix_lease.go: a failed read of the factory's lease lasts only while it does
	_ = e.autofixOpen(ctx)     // fix_open.go: a loop it starts reserves its PR before dispatch can claim it
	e.tendLogins(ctx, ts)      // login_repair.go: the agents stuck on a lost login, once it is back
	e.requeueMovedLogin(ctx)   // login_repair.go: a round a login paused never goes on at a head a push replaced
	e.restartSessions(ctx, ts) // session_restart.go: a PR whose marked sessions park now waits in dispatch
	e.checkServices(ctx)       // services.go: the machine's services the pools need, said once; their probes run off the tick
	e.moveWatches(ctx)         // watch_move.go: a watch's move of its panes holds its PRs in this dispatch
	e.dispatch(ctx, ts)
	e.noteWaits(ctx, ts)
	e.noteStatusComments(ctx) // status_comment.go: after the waits it names
	e.parkIdle(ctx, ts)
	e.tendStaleBusy(ctx, ts) // busy_stale.go: a finished round's agent still at work, after the park looked
	e.flagTick(ctx, ts)      // codex_flag.go
	e.maybeReconcile(ctx)
	e.autoRepairSlots(ctx) // slot_auto_repair.go: one broken pool slot at a time, once the heavy worker is idle
	e.trySharedSetups(ctx) // shared_setup.go: one slot of a setup failure several slots share, and its end
	e.maybeOperator(ctx)   // operator_agent.go: a look at a shared setup failure code did not repair
	// pane_leftovers.go: the learn jobs' agents no job owns, before a job starts its own.
	e.sweepLearnPanes(ctx, ts)
	e.maybeRetro(ctx)
	e.noteRetroRunning(ctx) // inflight.go
	e.maybeCurate(ctx)
	e.maybeCritic(ctx)    // notes_critic.go: after a curation could start, which goes first
	e.maybeLearnScan(ctx) // learn_schedule.go: the scheduled editor
	e.maybeGate(ctx)      // learn_gate.go
	e.maybeLearnLand(ctx) // learn_land.go
	e.autoApprove(ctx)    // before noteNeedsMe: a PR approved as the operator no longer needs them
	// approval_gates.go: the needs-you words follow the files gate.
	e.reviseNoApprovalReasons(ctx)
	e.noteNeedsMe(ctx)
	e.spoolNeeds(ctx) // review_needs.go: after the attentions, waits and approvals the tick decided
	e.noteMachine(ctx)
	e.noteGitHubBudget(ctx)  // github_cost.go: a run of low budget begins or ends
	e.noteGitHubOutside(ctx) // github_cost.go: a window's spend outside magnum reached a fifth
	e.noteGitHubUnseen(ctx)  // github_unseen.go: an identity asks for a repository its token cannot see
	e.flushGitHubCost(ctx, false)
	e.noteLogRepeats(ctx)  // log_repeats.go
	e.tendRebootDrain(ctx) // reboot_drain.go: its acknowledgement, once every start path of the tick ran
	e.surface(ctx)
	return errors.Join(errs...)
}

// startup runs once before the first tick: identity warm-up, crash recovery,
// a retry of the PRs failed rounds parked under another build, config or
// prompts, a re-classification of ineligible PRs under the config just
// loaded and an inventory reconcile (queued on the heavy worker).
// deliveryReconciler is an Agents that settles the delivery records the
// agents' prompts write (agents.Manager.ReconcileDeliveries).
type deliveryReconciler interface {
	ReconcileDeliveries(ctx context.Context) error
}

// reconcileDeliveries settles, at the start, the delivery records an
// earlier daemon left open: from the transcripts, with their sessions and
// runs, else unknown (a stop that cut a typing short proves nothing). The
// observe passes do it from then on. A dry run changes nothing.
func (e *Engine) reconcileDeliveries(ctx context.Context) {
	r, ok := e.d.Agents.(deliveryReconciler)
	if !ok || e.d.DryRun {
		return
	}
	if err := r.ReconcileDeliveries(ctx); err != nil {
		e.warnUnlessStopped(ctx, err, "settle the delivery records at the start")
	}
}

func (e *Engine) startup(ctx context.Context) {
	// The previous daemon's last tick, before this one writes its own:
	// requests queued after it were never seen by a daemon (expireRequests).
	lastTick, _ := e.kvTime(ctx, store.KVDaemonLastTick)
	e.setKV(ctx, store.KVDaemonStartedAt, store.FormatTime(e.now()))
	e.writeWorkMark() // work.go: a crashed daemon's mark goes before this one queues any
	if !e.d.DryRun {
		e.setKV(ctx, store.KVDaemonPid, strconv.Itoa(os.Getpid()))
		e.recordControls(ctx) // reboot_drain.go: beside the pid, so the CLI never reads the pid without them
	}
	e.recordBuild(ctx)
	e.recordConfig(ctx)       // config_restart.go: the user config this start runs; a saved config's restart is done
	e.recordPanes(ctx)        // pane_move.go: the herdr session the registry's ids belong to
	e.checkBound(ctx, false)  // pane_move.go: whether that place, bound to its server's ids, is still there
	e.recordShellPATH(ctx)    // shell_path.go
	e.checkCLIVersions(ctx)   // cli_version.go: on the PATH just recorded
	e.loadBudgetOverrule(ctx) // budget.go: a resume the CLI recorded while no daemon ran
	e.loadGitHubCost(ctx)     // github_cost.go: the hours and rate limits an earlier daemon metered
	e.takeOverMemoryHold(ctx) // memory_hold.go: a hold that was on when the daemon stopped, before anything starts a round
	e.noteLearnRestarted(ctx) // learn_land.go: this start runs the landed skill version
	e.expireRequests(ctx, lastTick)
	// A drain (daemon-restart --drain) ends with the restart: this daemon
	// is the one that was waited for.
	if v, ok := e.getKV(ctx, KVDaemonDraining); ok && v != "" {
		e.delKV(ctx, KVDaemonDraining)
		e.event(ctx, "info", "", "daemon.drain_ended", "drain ended: the daemon restarted", nil)
	}
	e.startRebootDrain(ctx) // reboot_drain.go: a drain for a reboot ends at the first start on another boot
	e.noteRequestsSince(ctx)
	e.noteRepliesSince(ctx)
	e.warmIdentities(ctx, true)
	e.recoverRows(ctx)
	e.reconcileDeliveries(ctx) // the delivery records an earlier daemon left open (agents.Manager.ReconcileDeliveries)
	// open_hold.go: a lasting pin of an earlier open becomes a hold.
	e.convertOpenPins(ctx)
	e.recoverFixes(ctx)           // fix.go: a fixer at work never survives a restart
	e.sweepHeldOrphans(ctx)       // fix_held_merge.go: a hold a crash cut before its row
	e.recoverStagingResolves(ctx) // staging_resolve.go: a resolver's job holds its PR again before any round
	e.startHeldFixes(ctx)         // fix_held.go: the `magnum fix` requests a drain held for this start
	e.retryParked(ctx)            // retry_parked.go: what failed rounds parked under another build, config or prompts
	e.retryAgentFaults(ctx, true) // agent_fault_retry.go: a failed round's agent fault gets one more round after a restart
	e.reclassifyIneligible(ctx)
	e.healTrivialSkips(ctx) // delta_open.go: the pushes an earlier build let stand on a review with something to fix
	e.dateStalemates(ctx)   // stalemate.go: the flags an earlier build wrote without their time
	e.recoverWhiteboards(ctx)
	// whiteboard_pending.go: the whiteboards the drain this start ended skipped.
	e.startPendingWhiteboards(ctx, "after the restart")
	e.recoverNotesApplies(ctx) // notes_apply.go: an apply a crash cut short, before the notes are imported
	e.syncNotes(ctx, true)     // notes_record.go: the first start imports every repository's notes
	// No curation, retro, skill edit or gate runs yet: a mark left behind
	// is a crashed daemon's (a gating proposal keeps its state and its gate
	// starts again at a tick, maybeGate), and so is the gate's worktree of
	// the base (learn_gate.go).
	e.delKV(ctx, KVNotesCurating, KVNotesCritic, KVRetroRunning, KVLearnEditing, KVLearnGating)
	// notes_critic.go: a critique a stop cut short is retried, uncounted.
	if _, err := e.st.StopOpenCritiques(ctx, "the daemon stopped during the critique", e.now()); err != nil {
		e.warnUnlessStopped(ctx, err, "notes critic: end the critiques a stop cut short")
	}
	e.dropStaleGateBase(ctx)
	if e.rebootDraining(ctx) { // reboot_drain.go: no slot work under it; the first tick after its lift reconciles
		return
	}
	e.lastReconcile = e.now()
	e.enqueueHeavy("reconcile", e.reconcile)
}

func (e *Engine) now() time.Time { return e.d.Now() }

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
