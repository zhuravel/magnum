// Package agents runs magnum's review agents inside herdr: one workspace per
// PR with a pane per configured role (config.Role: the judge plus reviewers
// such as claude-review, the codex-review shell and claude-simplify), agent
// start (fresh or resumed) on any configured kind (config.Kind: codex, claude,
// droid, omp, ...), prompts, per-tick completion tracking, pane-output health
// classification, login preflight, quit, park and crash recovery.
//
// Durable state lives in the store's sessions and runs rows; herdr is only
// observed. Prompts are rendered from the configured prompt files (see
// RenderPrompt and Manager.RolePrompt); PR titles and bodies are never
// interpolated into them.
//
// Agent CLIs are often launched through the user's zsh wrapper functions
// (herdr types the agent command into the pane's shell), so magnum passes
// only the args Kind.Argv builds; a kind's args are appended only when it is
// not a wrapper (see Manager.Wrapper).
package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// Role is a review role's configured name (config.Role.Name), the value
// stored in sessions.role and runs.role. Resolve what users type with
// config.Config.RoleByNameOrAlias; the role's definition (kind, prompts,
// output, ...) is the config.Role of that name.
type Role string

// The built-in roles (config.DefaultRoles), for defaults and tests.
const (
	RoleJudge       Role = config.RoleCodexJudge     // codex-judge: persistent Codex session that posts the review
	RoleClaude      Role = config.RoleClaudeReview   // claude-review: persistent Claude session running /code-review
	RoleCodexReview Role = config.RoleCodexReview    // codex-review: shell pane running `codex review` under db-lock
	RoleSimplify    Role = config.RoleClaudeSimplify // claude-simplify: on-demand Claude session running /simplify
)

// Agent kinds (herdr agent.start --kind, sessions.agent_kind) of the
// built-in kinds; any [kinds.<name>] is a kind too.
const (
	KindCodex  = config.KindCodex
	KindClaude = config.KindClaude
	KindDroid  = config.KindDroid
	KindOMP    = config.KindOMP
	KindShell  = config.KindShell // sessions.agent_kind of a shell role's pane
)

// Timeouts used against herdr and the CLIs.
const (
	AgentStartTimeout   = 120 * time.Second // agent.start timeout_ms
	PromptAckTimeout    = 60 * time.Second  // agent.prompt --wait --until working|blocked
	IdleShellTimeout    = 60 * time.Second  // a fresh pane's shell (oh-my-zsh + mise) must be idle by then
	QuitIdleTimeout     = 10 * time.Second  // after a quit's keys (two ctrl+c, or one and the exit keys; again after a hard quit's exit keys) the pane must be a shell again
	PreflightTimeout    = 30 * time.Second
	WrapperProbeTimeout = 20 * time.Second
)

// CompletionIdleTicks is how many consecutive idle|done observations end a turn.
// The pipeline ends a judge's turn sooner, once its result file holds a
// final status; the agent's work after that is still the run's (turnTail).
const CompletionIdleTicks = 2

// CompletionGap is how long after the first idle|done reading of a streak
// the reading that ends the turn may come at the earliest: the review
// daemon observes every few seconds (its observe clock), and two readings
// a second apart would let a status that flickers idle for a moment end
// the turn. Readings farther apart (the tick's, the factory's at 10 s) meet
// it on the second, as before.
const CompletionGap = 3 * time.Second

// denyContinueGap is CompletionGap while a deny during the run still awaits
// its continuation (continueAfterDeny): the continuation waits for a screen
// it may type into, which may lag herdr's idle or fail to read for a
// moment, so the run ends only this long after the streak's first idle
// reading, which gives it a few more looks on the observe clock. Readings
// 10 s apart (the factory's clock) meet it on the second, as before.
const denyContinueGap = 10 * time.Second

// tailWait bounds how long Submit holds a prompt to a judge still finishing
// the turn of its last run (turnTail) before it refuses with ErrBusy;
// tailPoll is how often it asks herdr whether the agent stopped working.
const (
	tailWait = 2 * time.Minute
	tailPoll = 5 * time.Second
)

// humanGrace keeps a session from being flagged as human-driven right after
// magnum started or prompted it (startup output and acks can read as working).
const humanGrace = 2 * time.Minute

// Sentinel errors; match with errors.Is.
var (
	// ErrBlocked: the agent waits on an approval/trust dialog (herdr
	// agent_blocked, or the prompt ack came back blocked). The CLIs'
	// first-launch folder-trust dialogs are answered Yes (EnsureTrust
	// prevents them; AnswerTrustDialog is the fallback); a permission prompt
	// during a run is answered No by the observer when the role's, else the
	// kind's, on_permission_prompt is "deny"; nothing is ever approved otherwise.
	ErrBlocked = errors.New("agent blocked")
	// ErrStalled: herdr accepted the text but the agent never started working
	// (agent_prompt_stalled). The run is left submitted, never re-sent.
	ErrStalled = errors.New("agent prompt stalled")
	// ErrNotTaken: a Codex session never took its first prompt: a startup
	// dialog (the hooks review, the folder access) ate it, and again after
	// magnum answered the dialog and sent the prompt once more (Submit,
	// codexRetry). The run is failed: "Codex did not take the prompt (a
	// startup dialog ate it)".
	ErrNotTaken = errors.New("a startup dialog ate it")
	// ErrTimeout: herdr's own timeout or a client deadline.
	ErrTimeout = errors.New("agent timed out")
	// ErrLoginRequired: Preflight found the CLI logged out, or a prompt was
	// refused because its agent sits on its login error (Submit; beside
	// ErrBlocked).
	ErrLoginRequired = errors.New("agent login required")
	// ErrBusy: an agent is working/blocked, a shell runs a command, or a run is
	// in flight, so the requested change (park, quit, move, shell command) waits.
	ErrBusy = errors.New("agent busy")
	// ErrHumanActive: a human typed into the session within daemon.human_cooldown.
	ErrHumanActive = errors.New("human active in agent pane")
	// ErrNoSession: the role has no live session (EnsureWorkspace/StartAgent first).
	ErrNoSession = errors.New("no live agent session")
	// ErrNotAgent: the role is a shell role (kind "shell", e.g. codex-review),
	// whose pane has no agent.
	ErrNotAgent = errors.New("role has no agent")
	// ErrUnknownTemplate: a prompt name exists neither in pipeline.prompts_dir
	// nor among the embedded defaults (the same sentinel as
	// config.ErrPromptNotFound).
	ErrUnknownTemplate = config.ErrPromptNotFound
)

// Herdr is the subset of *herdr.Client this package uses.
type Herdr interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
	WorkspaceCreate(ctx context.Context, o herdr.WorkspaceCreateOptions) (herdr.WorkspaceCreated, error)
	WorkspaceClose(ctx context.Context, workspaceID string) error
	PaneSplit(ctx context.Context, paneID string, o herdr.SplitOptions) (herdr.Pane, error)
	PaneRename(ctx context.Context, paneID, label string) error
	PaneRun(ctx context.Context, paneID, command string) error
	PaneWaitOutput(ctx context.Context, paneID string, o herdr.WaitOutputOptions) (herdr.OutputMatch, error)
	PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error)
	PaneGet(ctx context.Context, paneID string) (herdr.Pane, error)
	PaneSendKeys(ctx context.Context, paneID string, keys ...string) error
	PaneClose(ctx context.Context, paneID string) error
	PaneProcessInfo(ctx context.Context, paneID string) (herdr.ProcessInfo, error)
	WaitIdleShell(ctx context.Context, paneID string, timeout time.Duration) (herdr.ProcessInfo, error)
	AgentStart(ctx context.Context, o herdr.AgentStartOptions) (herdr.AgentStarted, error)
	AgentPrompt(ctx context.Context, target, text string, wait *herdr.PromptWait) (herdr.AgentInfo, error)
	AgentRead(ctx context.Context, target string, o herdr.ReadOptions) (herdr.ReadResult, error)
	AgentRename(ctx context.Context, target, name string) error
	AgentSendKeys(ctx context.Context, target string, keys ...string) error
}

var _ Herdr = (*herdr.Client)(nil)

// namedHerdr is a Herdr that holds no agent names of its own and takes them
// from a registry: the terminal bridge (herdrshim.Shim), whose agents' names
// are the rows that started them. New hands it the Manager's (agentNames).
type namedHerdr interface {
	ForNames(herdrshim.Names) *herdrshim.Shim
}

// Deps are the Manager's collaborators.
type Deps struct {
	Herdr  Herdr
	Store  *store.Store
	Runner execx.Runner // wrapper probe and preflight (read-only commands)
	Config *config.Config
	Layout paths.Layout
	Clock  func() time.Time // nil = time.Now
	// Sleep waits between polls (quit, trust-dialog readiness); nil = a
	// timer honouring ctx.
	Sleep func(ctx context.Context, d time.Duration) error

	// CodexConfig and ClaudeConfig are the CLI config files EnsureTrust
	// edits; "" = the CLIs' defaults ($CODEX_HOME/config.toml or
	// ~/.codex/config.toml; $CLAUDE_CONFIG_DIR/.claude.json or
	// ~/.claude.json). A test binary never falls back to the defaults.
	CodexConfig  string
	ClaudeConfig string
	// ClaudeSettings is the Claude Code settings file whose default model
	// SwitchModel restores after a /model switch; "" = the CLI's default
	// ($CLAUDE_CONFIG_DIR/settings.json or ~/.claude/settings.json). A test
	// binary never falls back to the defaults.
	ClaudeSettings string
	// ClaudeDir is Claude Code's config directory, whose projects/ holds
	// the session transcripts the observer reads for background work (see
	// backgroundWait); "" = $CLAUDE_CONFIG_DIR, else ~/.claude. A session
	// whose pane env sets CLAUDE_CONFIG_DIR uses that. A test binary never
	// falls back to the defaults.
	ClaudeDir string
	// CodexHome is the Codex home whose sessions/ holds the rollouts
	// TurnError reads a turn's error from; "" = $CODEX_HOME, else ~/.codex.
	// A session whose pane env sets CODEX_HOME uses that. A test binary
	// never falls back to the defaults.
	CodexHome string
	// SkipGoneDirs has ResumeID pass over a conversation whose recorded
	// working directory no longer exists (dirGone), so the role starts fresh
	// instead of reading the old paths its conversation names. The daemons
	// set it; tests that record made-up directories leave it off.
	SkipGoneDirs bool
	// Log receives one line per trust entry added and per trust dialog
	// answered (optional).
	Log execx.Logger
	// Tag marks agents started outside the PR's own rounds ("eval" for
	// magnum eval): it joins their names' hash (TaggedAgentName) and leads
	// their titles and pane labels (TaggedTitle). "" = the PR's own agents.
	Tag string
	// OwnerName names the owner of a stored PR row in the titles and pane
	// labels of its agents ("PR #729" by default, "PR-12345" or "task 12" for
	// a factory's task): the title "<tag> <owner> <role> - <repo>" a claude
	// agent gets by --name and a codex agent by /rename, and the pane label
	// "<tag> <owner> <role>". nil, or a "" answer, keeps "PR #<number>". The
	// agent's herdr name (AgentName) always keeps the row's number.
	OwnerName func(store.PR) string
	// DefaultBranch is the default branch of the repository a stored PR row
	// stands for, where the row's repository row cannot say it (the
	// factory's rows of many repositories share one): what a session's start
	// takes the team's project config from (ProjectBase). nil, or a ""
	// answer, keeps the repository row's.
	DefaultBranch func(ctx context.Context, pr store.PR) string
	// IdentityEnv is the GitHub env (identity.Source.Env) of the configured
	// identity name: ErrNoIdentity when it is not declared, an error that
	// wraps ErrIdentityUnavailable when its env cannot be made now (GitHub
	// does not answer), and any other error when no later try makes it.
	// A pane of a role with an identity (config.Role.Identity) gets that env
	// in place of the posting identity's (see paneEnv); nil = no identities,
	// so such a pane keeps the env it was given.
	IdentityEnv func(name string) (env map[string]string, err error)
	// FixerEnv is the git environment a fix role's pane gets beside its
	// identity's (identity.FixerGitEnv, laid over by paneEnv): for a
	// dedicated fixer App, its bot as the commits' author and committer,
	// commits unsigned and a plain `git push` to github.com refused, all as
	// process env and never as a git config write; nil for a gh identity,
	// whose pane keeps the operator's git setup. nil = none.
	FixerEnv func(identity string) map[string]string
	// TestEnv is the env that caps the test runners' workers in every pane
	// (config.Daemon.TestWorkerEnv; DECISIONS "Review panes cap the test
	// runners' workers"), laid under the pane's env by paneEnv: a value the
	// pool, kind or role env sets wins. nil = no cap.
	TestEnv map[string]string
	// Toast shows the operator a toast (key dedupes it, title and body say
	// it): Codex did not save the hook trust magnum answered
	// (EventHooksTrustUnsaved). It must not block; nil = none.
	Toast func(ctx context.Context, key, title, body string)
	// The callbacks below the collaborators (OwnerName, DefaultBranch,
	// IdentityEnv, FixerEnv, Toast, Signal, Log) may run under the Manager's
	// observe lock, on an observe pass or a look of Wake's: none may wait for a
	// pass, and a lock one of them takes must never be held around a pass
	// or a Wake call (the factory's OwnerName takes Runtime.mu).
	//
	// HookSocket is the socket of the daemon's hook listener
	// (agenthooks.Listen at paths.Layout.HookSocket or FactoryHookSocket):
	// every pane the Manager makes (EnsureWorkspace, EnsurePane, a dead
	// launch's replacement) gets it as MAGNUM_HOOK_SOCKET and the binary
	// (HookBin) as MAGNUM_HOOK_BIN, so the agents' hooks there send their
	// events to it (Wake). "" = no hooks (no listener, a socket path too
	// long, a listener that failed): no pane gets either, and the passes
	// alone see the agents, as before. A pane keeps the env it was made with.
	// Manager.SetHookSocket changes it later, under the Manager's lock.
	HookSocket string
	// HookBin is the magnum binary the panes' hooks run; "" = the layout's
	// (Layout.Binary). Without either, no pane gets the hook env.
	HookBin string
	// Scratch is the daemon's scratch space (scratch.New: the review
	// daemon's root "r", the factory's "f"): every pane the Manager makes
	// (EnsureWorkspace, EnsurePane) gets its checkout's and role's folder in
	// it as TMPDIR, and a Claude pane as CLAUDE_CODE_TMPDIR too
	// (withScratch); TidyScratch, a retire and SweepScratch empty and remove
	// them. nil = no scratch folders (a CLI process, a test): the panes keep
	// the TMPDIR they inherit.
	Scratch *scratch.Space
	// Stacks are the machine's Docker Compose stacks (dockerx.New over the
	// daemon's runner): before a scratch folder is emptied or removed, the
	// stacks an agent started in it end, and the sweep ends those of the
	// folders that went or that it removes (scratch_stacks.go). nil = none:
	// the CLI, a dry run, a test.
	Stacks Stacks
	// HookFailure receives the class of API error a Claude turn ended on,
	// as the session's own StopFailure hook names it and its screen, read
	// again (at once, and a second later when it did not show it yet),
	// shows it (Wake): the session's row, the class (never the hook's text)
	// and the screen's verdict (its ResetAt for a limit; its Detail is the
	// screen's line, as the engine's own health check reads it), so the
	// engine feeds its usage, login and overload handling at once. It comes
	// once per failure (a class per prompt of the session), on the goroutine
	// that called Wake (the listener's) or on the one that read the screen
	// again, so it must not block, and Wake's caller must hold no lock it
	// takes; nil = none.
	HookFailure func(session store.Session, failure StopFailure, screen Health)
	// Signal sends sig to process pid, or to the process group -pid when
	// pid is negative (the daemon passes syscall.Kill). StopShell signals
	// processes of a command it proved an own run of magnum (ownShell,
	// captureJob), EndLeftovers what an agent left running, and
	// ReplaceLoggedOut the one process of an agent it proved stuck on a lost
	// login, and StartAgent the one it launched that never reported its status.
	// nil = nothing is ever signalled, so a
	// Manager built without it (a test's) cannot reach a real process.
	Signal func(pid int, sig syscall.Signal) error
	// HeldVolume answers, for the folder dir of a pane on a hint backend
	// (rex, herdr-core) whose fresh shell timed out at a launch, the volume
	// other than the boot volume dir is on and the program macOS asks to
	// allow for that backend's server ("Rex Server"); ok is false for a
	// folder on the boot volume, and wherever macOS's grants do not exist.
	// It must never read the volume itself (stall.Detector reads the mount
	// table). nil = no hint.
	HeldVolume func(backend, dir string) (volume, program string, ok bool)
	// Refusals is the gate's reader (gate.go): every Codex session that ever
	// ran on the work of a row of Store, in every registry that holds one,
	// which the Manager reads before every start of a Codex session and
	// every text into one. Each builder of a Manager gives its own: the
	// daemons' read their own registry and the other daemon's for the same
	// PR or task, a scratch job's its scratch registry and the live PR's.
	// nil = no reader: every Codex start and text is refused with
	// ErrRefusalUnknown.
	Refusals WorkReader
	// NoDaemonDeaths are the launches that died on a kind's no_daemon flag,
	// shared by the Managers of one daemon (the review daemon's and its learn
	// agents': Manager.NoDaemonDeaths), so a death one of them reads turns
	// the flag off for the others that read the same help. nil = the
	// Manager's own.
	NoDaemonDeaths *NoDaemonDeaths
}

// Manager drives agent sessions. Safe for concurrent use: the daemon tick
// (Observe) and per-round goroutines (Prompt, RunShell) share it.
type Manager struct {
	d     Deps
	sleep func(ctx context.Context, d time.Duration) error

	mu      sync.Mutex
	wrapper map[string]bool // kind -> wrapper function detected (auto mode cache)
	// noDaemon is each kind's answer to whether its CLI takes its
	// no_daemon args (NoDaemon), and noDaemonSaid the last one logged;
	// deaths are the launches that died on the flag (Deps.NoDaemonDeaths).
	noDaemon     map[string]noDaemonAnswer
	noDaemonSaid map[string]string
	deaths       *NoDaemonDeaths
	// health holds each kind's compiled classifier rules ("" = the defaults).
	health map[string][]healthRule
	// tick counts ObserveSnapshot calls; titles is the namer's state per
	// session row (see nameAgent), denies the permission-prompt policy's
	// (see answerPermission).
	tick   uint64
	titles map[int64]*titleState
	denies map[int64]*denyState
	// idleFrom is when the first reading of each session's streak of idle
	// readings was taken (idleStreak, CompletionGap).
	idleFrom map[int64]time.Time
	// liveAt is when this Manager marked each session live (markStarted, a
	// rebind in Submit): an observe tick never judges a session lost from a
	// snapshot taken before that (see LostGrace).
	liveAt map[int64]time.Time
	// switching marks the sessions SwitchModel is switching right now.
	switching map[int64]bool
	// telling marks the sessions Tell tells right now, their agents stopped
	// first (setTelling); turns are the sessions' turns at their panes that
	// a note or a quit has or waits for (turnAt).
	telling map[int64]bool
	turns   map[int64]*paneTurn
	// compacting marks the sessions Compact is compacting right now.
	compacting map[int64]bool
	// sidMissing marks the kinds sessionIDMissing has warned about, and
	// rolloutWarned the sessions TurnError found no rollout for (logged
	// once per session).
	sidMissing    map[string]bool
	rolloutWarned map[int64]bool
	// recovered is the Codex session id each session got from its rollout
	// (recoverSessionID), until herdr reports one, and recoverLogged the
	// sessions whose recovery found no single rollout (logged once).
	recovered     map[int64]string
	recoverLogged map[int64]bool
	// rolloutHeld marks the runs whose Codex rollout kept their turn going
	// while herdr reported the agent idle (codexTurnGoing; logged once).
	rolloutHeld map[string]bool
	// bg is what each claude session's transcript says about the
	// background work of its run in flight (see backgroundWait).
	bg map[int64]*bgWatch
	// settingsLock (capacity 1) serializes the Claude switches, which share
	// one settings file (see holdDefaultModel).
	settingsLock chan struct{}
	// replaced maps a pane magnum closed to clear a launch that never came
	// up to the pane that took its place (see replacement).
	replaced map[string]string
	// answered holds the proofs of the panes whose shell answered magnum
	// (noteAnswered), on a hint backend: the bypass wrapper's echo came back
	// there, the shim's probe before a long launch line did, or an agent this
	// Manager launched there came up. Such a shell is past its startup files,
	// and its server reads its folder, so a later wait there that times out
	// names no volume grant (volumeHint). A proof is of the shell that
	// answered: a restart of the pane's server counted since or another
	// shell's pid drops it (shellAnswered), and StartAgent forgets the panes
	// its look no longer lists (forgetGoneAnswers).
	answered map[string]shellProof
	// launched marks the shell runs whose line RunShell typed, or tried to
	// (ShellLaunched), until their command ended or its stop was proven:
	// only their commands are keyed or stopped. Its value says whether the
	// line carried the run's token (a built-in role's line does; a custom
	// role's without the db-lock line does not). jobs is the job captured
	// for a shell run (at its interrupt, or at a stop that did not finish),
	// until every process of it is proven gone (remember, forget). stopSaid
	// holds, per shell run, the begin event and the failed events' causes
	// its stops recorded (saysStop), until shellDone: a later look at the
	// run (StopShellAgain) records none of them twice.
	launched map[string]bool
	jobs     map[string]ownedShell
	stopSaid map[string]map[string]bool
	// endCh is the channel Ended hands out until an observe pass ends a
	// run or loses a session and closes it (nil: none handed out since);
	// endMu guards it.
	endMu sync.Mutex
	endCh chan struct{}
	// hooksTrustMu serializes the check that tells the operator once per
	// hooks.json that Codex did not save a hook trust (hooksTrustSaved).
	hooksTrustMu sync.Mutex
	// obsMu is the observe lock: an observe pass (observeAt) and each of
	// Wake's looks hold it, so one snapshot is applied at a time. Under it:
	// lookedAt, when the snapshot of each session's last look came back (a
	// pass that started before leaves the session alone, staleFor);
	// woken, the looks' observations the next pass returns (keepWoken);
	// hookIDs, the SessionStart events whose transcript or rollout was not
	// written yet (adoptHookID).
	obsMu    sync.Mutex
	lookedAt map[int64]time.Time
	woken    map[int64]*woken
	hookIDs  map[int64]agenthooks.Event
	// looks is each session's look merge state, failing its StopFailure
	// reads', failed the failure HookFailure was last given, relooks its
	// later looks under way (all under mu); wakes counts the goroutines of
	// the later looks and reads (WaitWakes).
	looks   map[int64]*lookMark
	failing map[int64]*lookMark
	failed  map[int64]failKey
	relooks map[int64]*relook
	// hooksAnswered is when magnum last answered (trusted or declined) a
	// Codex hooks review of each agent (paneRef.String()): a session whose
	// review magnum answered proves nothing about the stale trust records of
	// its home (forgetStaleTrustOf).
	hooksAnswered map[string]time.Time
	// launches is when this Manager launched each session's agent (by row
	// id; markStarted): only those can vouch for their home's hooks
	// (forgetStaleTrustOf).
	launches map[int64]time.Time
	wakes    sync.WaitGroup
	// hookStates is what each session's hooks said, in shadow beside
	// herdr's status (noteHookEvent, shadowHookState), hookTallies the
	// passes' readings of both not yet in the registry, and hookFlushed
	// when they last went there (flushHookTally); all under mu.
	hookStates  map[int64]*hookShadow
	hookTallies map[hookTallyKey]HookAgreement
	hookFlushed time.Time
	// started is when the Manager was made: a delivery record left in
	// intent or sent from before it was cut short by an earlier daemon's
	// end (reconcileDelivery).
	started time.Time
	// proofReads is how far each open delivery record's proof read each
	// file (record id -> path -> past its last complete line read), so the
	// next look reads only what the file gained (proofIn); under mu.
	proofReads map[int64]map[string]int64
	// misses is when and how the proof of a miss of each open record first
	// looked (missProven), until a look finds otherwise; under mu.
	misses map[int64]missMark
	// decidedDiffs are the disagreements under way between the decided
	// state of a session's agent and its pane's status on a hint backend
	// (compareDecided); under mu.
	decidedDiffs map[int64]*decidedShadow
	// typing is when this Manager began typing each session's last text
	// that is no command (typeText), which the pane's reports after it
	// answer (typingSince); under mu.
	typing map[int64]time.Time
	// paneWork is the stamp of the newest report of each session's pane
	// that said its agent works, as the observe passes saw it on a hint
	// backend (notePaneWork), which shows a text was taken (taken); under
	// mu.
	paneWork map[int64]time.Time
	// conversations are the sessions with a record of their pane's
	// conversation off herdr in the registry (conversation_proof.go): those
	// this Manager wrote, and, once conversationsLoaded, those the registry
	// held at its first observe pass; under mu.
	conversations       map[int64]bool
	conversationsLoaded bool
	// refusals is the incremental read of Codex sessions' refusals
	// (refusal_read.go).
	refusals refusalReads
}

// New returns a Manager.
func New(d Deps) *Manager {
	sleep := sleepCtx
	if d.Sleep != nil {
		sleep = d.Sleep
	}
	deaths := d.NoDaemonDeaths
	if deaths == nil {
		deaths = &NoDaemonDeaths{}
	}
	m := &Manager{d: d, sleep: sleep, wrapper: map[string]bool{}, noDaemon: map[string]noDaemonAnswer{}, noDaemonSaid: map[string]string{},
		deaths: deaths, health: map[string][]healthRule{},
		titles: map[int64]*titleState{}, denies: map[int64]*denyState{}, liveAt: map[int64]time.Time{}, idleFrom: map[int64]time.Time{},
		switching: map[int64]bool{}, telling: map[int64]bool{}, turns: map[int64]*paneTurn{}, compacting: map[int64]bool{}, sidMissing: map[string]bool{}, rolloutWarned: map[int64]bool{},
		recovered: map[int64]string{}, recoverLogged: map[int64]bool{}, rolloutHeld: map[string]bool{},
		bg: map[int64]*bgWatch{}, settingsLock: make(chan struct{}, 1), replaced: map[string]string{}, answered: map[string]shellProof{}, launched: map[string]bool{},
		jobs: map[string]ownedShell{}, lookedAt: map[int64]time.Time{}, woken: map[int64]*woken{},
		hookIDs: map[int64]agenthooks.Event{}, looks: map[int64]*lookMark{}, failing: map[int64]*lookMark{}, failed: map[int64]failKey{},
		relooks: map[int64]*relook{}, hooksAnswered: map[string]time.Time{}, launches: map[int64]time.Time{},
		hookStates: map[int64]*hookShadow{}, hookTallies: map[hookTallyKey]HookAgreement{}, proofReads: map[int64]map[string]int64{},
		misses: map[int64]missMark{}, decidedDiffs: map[int64]*decidedShadow{}, typing: map[int64]time.Time{}, paneWork: map[int64]time.Time{},
		conversations: map[int64]bool{}}
	m.started = m.now()
	if n, ok := m.d.Herdr.(namedHerdr); ok {
		m.d.Herdr = n.ForNames(m.agentNames)
	} else if r, ok := m.d.Herdr.(NamedRouter); ok { // routes.go: the review daemon's router
		m.d.Herdr = r.ForAgentNames(m.agentNames)
	}
	return m
}

// Herdr is the herdr the Manager drives: Deps.Herdr, or, where it takes its
// names from a registry (the terminal bridge), its copy bound to this
// Manager's (agentNames). A caller that reads the Manager's agents
// elsewhere (the engine's snapshots, a round's keys, the slot guard's own
// side) reads them through it, so an agent this Manager started is listed
// and found by its name off herdr too.
func (m *Manager) Herdr() Herdr { return m.d.Herdr }

// agentNames are the agents the Manager's registry names, for a Herdr that
// holds none (namedHerdr): each starting or live row with an agent name and
// a pane, its kind, and whether it is still starting.
func (m *Manager) agentNames(ctx context.Context) ([]herdrshim.Named, error) {
	rows, err := m.d.Store.LiveSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]herdrshim.Named, 0, len(rows))
	for _, s := range rows {
		name, pane := store.Deref(s.AgentName), store.Deref(s.HerdrPaneID)
		if name == "" || pane == "" {
			continue
		}
		out = append(out, herdrshim.Named{Name: name, Kind: m.sessionKind(s), Pane: pane, Starting: s.State == store.SessionStarting})
	}
	return out, nil
}

// markedLive records that session id became live at t (see liveAt).
func (m *Manager) markedLive(id int64, t time.Time) {
	m.mu.Lock()
	m.liveAt[id] = t
	m.mu.Unlock()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (m *Manager) now() time.Time {
	if m.d.Clock != nil {
		return m.d.Clock()
	}
	return time.Now()
}

// Label is the role's user-visible name: the role name itself (pane labels,
// titles, agent names and CLI output use it).
func (r Role) Label() string { return string(r) }

// TaggedPaneLabel is the herdr pane name for a role under a tag (Deps.Tag):
// "PR #N <role>", e.g. "PR #729 codex-judge" (TaggedTitle without a repo).
func TaggedPaneLabel(tag string, number int, r Role) string { return TaggedTitle(tag, "", number, r) }

const agentNameMax = 32 // herdr: [a-z][a-z0-9_-]{0,31}

// agentHashLen is the length of AgentName's repository hash (hex digits).
const agentHashLen = 6

var nameJunk = regexp.MustCompile(`[^a-z0-9_-]+`)
var nameDashes = regexp.MustCompile(`-{2,}`)

// sanitizeName lowercases s, replaces every run of characters outside
// [a-z0-9_-] with "-", collapses dashes and trims "-" and "_" at both ends.
func sanitizeName(s string) string {
	s = nameJunk.ReplaceAllString(strings.ToLower(s), "-")
	return strings.Trim(nameDashes.ReplaceAllString(s, "-"), "-_")
}

// AgentName is the herdr agent name of a PR role: "mg-<N>-<role>-<hash>"
// (e.g. mg-11920-codex-judge-1a2b3c), where repo is "owner/name" and hash is
// the first 6 hex digits of the SHA-256 of its lower-cased form. herdr agent
// names are global, so the hash keeps the same PR number of two repositories
// apart. The role is sanitized (lowercase, other characters than
// [a-z0-9_-] become "-") and trimmed when the name would exceed 32
// characters; the hash of a trimmed role covers the role's full name too, so
// the name stays unique per (owner, repo, number, role) and always matches
// herdr's ^[a-z][a-z0-9_-]{0,31}$.
func AgentName(repo string, number int, role Role) string {
	return TaggedAgentName("", repo, number, role)
}

// TaggedAgentName is AgentName for agents started under a tag (Deps.Tag,
// "eval" for magnum eval): the tag joins the hashed key, so a replay of a PR
// never shares, adopts or collides with the agents of the PR's own rounds.
// An empty tag is AgentName.
func TaggedAgentName(tag string, repo string, number int, role Role) string {
	label := sanitizeName(string(role))
	if label == "" {
		label = "role"
	}
	key := strings.ToLower(repo)
	if tag != "" {
		key += "\x00tag:" + tag
	}
	prefix := "mg-" + strconv.Itoa(number) + "-"
	if budget := agentNameMax - len(prefix) - 1 - agentHashLen; len(label) > budget {
		label = strings.TrimRight(label[:max(budget, 0)], "-_")
		key += "\x00" + string(role)
	}
	sum := sha256.Sum256([]byte(key))
	hash := hex.EncodeToString(sum[:])[:agentHashLen]
	if label == "" {
		return prefix + hash
	}
	return prefix + label + "-" + hash
}

// roleSpec is the configured role named r (or aliased r); false when the
// configuration has no such role.
func (m *Manager) roleSpec(r Role) (config.Role, bool) {
	if strings.TrimSpace(string(r)) == "" || m.d.Config == nil {
		return config.Role{}, false
	}
	return m.d.Config.RoleByNameOrAlias(nil, string(r))
}

// shellRole reports whether r is a configured shell role.
func (m *Manager) shellRole(r Role) bool {
	spec, ok := m.roleSpec(r)
	return ok && spec.IsShell()
}

// kindSpec is the merged [kinds.<name>] spec.
func (m *Manager) kindSpec(kind string) (config.Kind, bool) {
	if kind == "" || kind == KindShell || m.d.Config == nil {
		return config.Kind{}, false
	}
	return m.d.Config.KindSpec(kind)
}

// sessionKind is a session row's kind: its agent_kind ("shell" for a shell
// role's pane), else the configured role's kind, else "".
func (m *Manager) sessionKind(s store.Session) string {
	if k := store.Deref(s.AgentKind); k != "" {
		return k
	}
	if spec, ok := m.roleSpec(Role(s.Role)); ok {
		return spec.Kind
	}
	if store.Deref(s.AgentName) != "" {
		return "" // an agent of an unknown kind
	}
	return KindShell
}

// isAgentSession reports whether a session row runs an agent (not a shell
// role's pane).
func (m *Manager) isAgentSession(s store.Session) bool {
	return m.sessionKind(s) != KindShell
}

// healthKind is the kind whose health patterns classify a session's pane:
// the agent kind, or the Tool of a shell role ("" = the defaults).
func (m *Manager) healthKind(s store.Session) string {
	if k := m.sessionKind(s); k != KindShell {
		return k
	}
	if spec, ok := m.roleSpec(Role(s.Role)); ok {
		return spec.AgentKind()
	}
	return ""
}

// resumable reports whether a session's conversation can be resumed: an
// agent session with a recorded session id whose kind reports ids
// (session_source "herdr").
func (m *Manager) resumable(s store.Session) bool {
	if !m.isAgentSession(s) || store.Deref(s.SessionID) == "" {
		return false
	}
	if k, ok := m.kindSpec(m.sessionKind(s)); ok && k.SessionSource == config.SessionNone {
		return false
	}
	return true
}

// agentName is AgentName for a stored PR.
func (m *Manager) agentName(ctx context.Context, pr store.PR, role Role) (string, error) {
	repo, err := m.d.Store.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return "", fmt.Errorf("agents: repo of pr %d: %w", pr.Number, err)
	}
	return TaggedAgentName(m.d.Tag, repo.Owner+"/"+repo.Name, pr.Number, role), nil
}

// repoName is the name part of a stored PR's repository.
func (m *Manager) repoName(ctx context.Context, pr store.PR) (string, error) {
	repo, err := m.d.Store.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return "", fmt.Errorf("agents: repo of pr %d: %w", pr.Number, err)
	}
	return repo.Name, nil
}

// reportedID is the session id herdr reports for an agent
// (agent_session.value): "" when there is none, or when it is no id a row
// may hold (config.SessionArgOK). An agent can make herdr report anything
// (pane.report_agent_session), and a row's id names files and resumes.
func reportedID(as *herdr.AgentSession) string {
	if as == nil || !config.SessionArgOK(as.Value) {
		return ""
	}
	return as.Value
}

// target is how herdr addresses a session's agent: its name, else its pane.
func target(s store.Session) string {
	if n := store.Deref(s.AgentName); n != "" {
		return n
	}
	return store.Deref(s.HerdrPaneID)
}

// mapHerdr turns herdr's prompt/wait error codes into this package's sentinels,
// keeping the original error in the chain.
func mapHerdr(err error) error {
	switch {
	case err == nil:
		return nil
	case herdr.IsCode(err, herdr.CodeAgentBlocked):
		return fmt.Errorf("%w: %w", ErrBlocked, err)
	case herdr.IsCode(err, herdr.CodeAgentPromptStalled):
		return fmt.Errorf("%w: %w", ErrStalled, err)
	case herdr.IsTimeout(err):
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	return err
}

func isGone(err error) bool {
	return herdr.IsCode(err, herdr.CodePaneNotFound) || herdr.IsCode(err, herdr.CodeAgentNotFound) ||
		herdr.IsCode(err, herdr.CodeWorkspaceNotFound)
}

// findAgent locates a session's agent in a snapshot: by name, then by pane.
// An agent whose pane works outside the session's checkout is not the
// session's and is skipped (a name from before AgentName carried the
// repository hash may belong to another PR's agent).
func findAgent(snap herdr.Snapshot, s store.Session) (herdr.AgentInfo, bool) {
	if n := store.Deref(s.AgentName); n != "" {
		if a, ok := snap.AgentByName(n); ok && !elsewhere(snap, a, store.Deref(s.Cwd)) {
			return a, true
		}
	}
	if p := store.Deref(s.HerdrPaneID); p != "" {
		for _, a := range snap.Agents {
			if a.PaneID == p && !elsewhere(snap, a, store.Deref(s.Cwd)) {
				return a, true
			}
		}
	}
	return herdr.AgentInfo{}, false
}

// elsewhere reports whether agent a's pane is known to work outside
// checkout (both directories known and a's not inside checkout).
func elsewhere(snap herdr.Snapshot, a herdr.AgentInfo, checkout string) bool {
	if checkout == "" {
		return false
	}
	p, ok := paneIndex(snap)[a.PaneID]
	return ok && p.Cwd != "" && !sameTree(p.Cwd, checkout)
}

// sameTree reports whether dir is checkout or below it, lexically or after
// resolving symlinks (a pane reports its process's resolved cwd).
func sameTree(dir, checkout string) bool {
	if withinDir(dir, checkout) {
		return true
	}
	rd, err1 := filepath.EvalSymlinks(dir)
	rc, err2 := filepath.EvalSymlinks(checkout)
	return err1 == nil && err2 == nil && withinDir(rd, rc)
}

// withinDir reports whether path is dir or below it (lexically).
func withinDir(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func paneIndex(snap herdr.Snapshot) map[string]herdr.Pane {
	out := make(map[string]herdr.Pane, len(snap.Panes))
	for _, p := range snap.Panes {
		out[p.ID] = p
	}
	return out
}

func hasWorkspace(snap herdr.Snapshot, id string) bool {
	for _, w := range snap.Workspaces {
		if w.ID == id {
			return true
		}
	}
	return false
}

func isLive(s store.Session) bool {
	return s.State == store.SessionStarting || s.State == store.SessionLive
}

var liveStates = []string{store.SessionStarting, store.SessionLive}

// CountWorking counts agents of kind (codex, claude, ...) whose status is
// working, magnum's or not (daemon.max_total_working_codex gate).
func CountWorking(agents []herdr.AgentInfo, kind string) int {
	n := 0
	for _, a := range agents {
		if a.Agent == kind && a.AgentStatus == herdr.StatusWorking {
			n++
		}
	}
	return n
}
