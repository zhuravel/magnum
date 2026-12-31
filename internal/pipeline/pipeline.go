// Package pipeline runs one review round for a PR inside its herdr workspace:
// a readiness step in the checkout (the repository's prepare commands and
// ready probes and a Ruby check, readiness.go; failures only inform the
// judge), then the round's configured roles (config.Role: agent sessions on any configured
// kind, or shell commands) in stages (config.Config.Stages: the roles of a
// stage in parallel, then a check that they left HEAD and the tree as they
// found them, restoring both when not: no role may edit the checkout), then
// the judge, then verification on GitHub (the oracle for "review posted") and
// the optional dismissal of the identity's own stale CHANGES_REQUESTED.
// RolesToRun says which roles a round runs; with the built-in roles that is
// claude-review, codex-review and claude-simplify (its first round, or when
// requested) in parallel, then codex-judge.
//
// RunRound blocks until the round ends and is meant to run in its own
// goroutine. It records every transition on the round's run rows and appends
// audit events (subject "pr:<owner>/<name>#<N>"), but never changes the PR's
// state: the engine maps RoundResult.Outcome onto the PR state machine.
//
// Completion of an agent turn is read from the store: the engine's observe
// pass (agents.ObserveSnapshotAt) moves a run to ended after two idle
// readings, and this package polls the run rows (every PollInterval) until
// then, or until the role's timeout; the pass's run-ended broadcast
// (Runner.Ended) cuts a poll's sleep short. The judge's turn also ends as soon as its result file holds a
// final status (its last step; the agent may still print its final message,
// which agents counts as the run's), and when a file with another status has
// been present for ResultSettle.
package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Round kinds (the run kinds of the round's run rows).
const (
	KindInitial  = store.RunInitial  // first review of the PR
	KindRereview = store.RunRereview // new head after an earlier review by the same judge session
	KindContinue = store.RunContinue // a pause (usage limit) ended: the judge finishes its turn; the other roles do not run
	KindRecovery = store.RunRecovery // a fresh judge session after the old one was lost
)

// Round outcomes (RoundResult.Outcome and the judge run's outcome column).
const (
	OutcomePosted         = "posted"          // review verified on GitHub (marker, login, commit)
	OutcomeReplied        = "replied"         // a reply round answered in its threads, no new review: verified by its replies on GitHub
	OutcomeDryRun         = "dry_run"         // dry run: the judge wrote planned_review, nothing posted
	OutcomeHeld           = "held"            // a strict round's review waits for the operator: nothing posted (RoundResult.Held)
	OutcomeBlocked        = "blocked"         // the judge reported a blocker, or waits on a dialog
	OutcomeIdentityError  = "identity_error"  // the judge's identity check failed; nothing posted
	OutcomeIdentityLeak   = "identity_leak"   // a review carrying the run's marker was posted by another login
	OutcomeClosed         = "closed"          // the judge found the PR closed
	OutcomeStopped        = "stopped"         // the judge was told to stop, or ctx was cancelled
	OutcomeUsageLimit     = "usage_limit"     // judge stopped on a usage limit: Pause
	OutcomeLoginRequired  = "login_required"  // the judge's agent kind is logged out: Pause
	OutcomeOverloaded     = "overloaded"      // API overloaded/rate limited: Pause (backoff)
	OutcomeTimeout        = "timeout"         // judge_timeout passed without a result
	OutcomeNeedsAttention = "needs_attention" // nothing posted after one nudge, or an inconsistent result
	OutcomeError          = "error"           // the round could not run or be evaluated (RunRound's error is set)
	// OutcomeUnheard: a completion (RoundInput.Complete) whose late roles
	// all left no usable report again: its judge was not prompted, and
	// nothing posted.
	OutcomeUnheard = "unheard"
	// OutcomeRefused: a role's turn (the judge's own pass, candidates,
	// nudge or continue, a reviewer, a shell command's tool) ended on its
	// provider's safety warning (health kind refused: Codex's
	// "flagged for possible cybersecurity risk"): the round ended at once,
	// with no nudge or retry, the other roles stopped (RoundResult.Refusal).
	OutcomeRefused = "refused"
)

// Role report statuses (RoleReport.Status and the non-judge runs' outcome
// column). Besides these, a status can be a health kind found in the pane:
// "refused", "login_required", "usage_limit", "overloaded", "stalled",
// "blocked", "trust_dialog".
const (
	ReportOK          = "ok"           // report written (non-empty)
	ReportMissing     = "missing"      // finished without writing the report
	ReportTimeout     = "timeout"      // the role's timeout passed; the agent or command was interrupted
	ReportFailed      = "failed"       // the prompt or command failed (a shell command's exit status outside ok_status)
	ReportLost        = "lost"         // the session's pane or agent disappeared
	ReportNoSession   = "no_session"   // the role has no live session
	ReportBusy        = "busy"         // a shell role's pane was not an idle shell
	ReportHumanActive = "human_active" // a human typed into the PR's panes recently
	ReportCancelled   = "cancelled"    // ctx was cancelled
	ReportHeadMoved   = "head_moved"   // a push cut the turn short; the round restarted on the new head (run outcome only)
	// ReportRefusalUnknown: whether Codex refused in the role's session is
	// unknown (its rollouts cannot be read, agents.ErrRefusalUnknown): the
	// round ends with an error, and nothing more of it goes to Codex.
	ReportRefusalUnknown = "refusal_unknown"
)

// Timing.
const (
	DefaultPollInterval = 10 * time.Second
	// ResultSettle is how long a judge's result file whose status is not a
	// final one (finalStatus; a final one ends the turn at once) must be
	// present before it ends the turn when the agent has not gone idle.
	ResultSettle = 2 * time.Minute
	// InterruptWait bounds the wait for an interrupted agent (a timed-out
	// judge, a reviewer a push cut short) to be seen idle; the engine's
	// Observe records agent statuses every tick.
	InterruptWait = 60 * time.Second
	// TimeUpGrace is how long a reviewer whose time ran out has, once asked
	// for its report (round.timeUp), to write it and end its turn before it
	// is interrupted as timed out.
	TimeUpGrace = 5 * time.Minute
	// StopGrace bounds the wait for an interrupted reviewer, told to stop
	// the background tasks it left running (round.stopBackground), until its
	// transcript shows none.
	StopGrace = 2 * time.Minute
	// cutGrace is how long an agent a cut interrupted has to be seen idle
	// before it is told to stop the background work it left running
	// (round.settle): such work keeps a claude agent at work after the
	// interrupt, and the message is what ends it. The wait for idle goes on
	// to InterruptWait after the interrupt.
	cutGrace = 10 * time.Second
	// shellStopWait bounds the wait for a cut shell role's pane to be an
	// idle shell after each ctrl+c, and shellStopPresses is how many ctrl+c
	// its command gets at most, the interrupt's included (round.stopShell).
	shellStopWait    = 10 * time.Second
	shellStopPresses = 3
)

// ErrInvalid marks a RoundInput or Runner that cannot run a round.
var ErrInvalid = errors.New("pipeline: invalid round")

// Agents is the subset of *agents.Manager a round uses. The caller must have
// started the sessions of the roles that run (RolesToRun: EnsureWorkspace,
// EnsurePane, StartAgent) before RunRound; a role without a live session is
// reported as no_session.
type Agents interface {
	NewRun(ctx context.Context, pr store.PR, role agents.Role, kind string, round int) (store.Run, error)
	Submit(ctx context.Context, run store.Run, text string) error
	RunShell(ctx context.Context, pr store.PR, role config.Role, paneID, line, marker string, timeout time.Duration) (int, error)
	// StopShell stops the command a cut shell role's run left running in
	// its pane after its last ctrl+c (round.stopShell), when it is proven
	// magnum's own run (agents.ErrNotOwn otherwise, nothing sent); nil once
	// the pane is an idle shell, or a new one took its place, and the
	// command's processes are gone. InterruptShell is a shell role's ctrl+c,
	// sent only to a pane whose foreground carries the run's own token; and
	// ShellLaunched says whether RunShell typed the run's line at all (a
	// run whose line was never typed gets no key and needs no stop).
	StopShell(ctx context.Context, run store.Run) error
	InterruptShell(ctx context.Context, run store.Run) error
	// StopShellAgain is StopShell for a later look at a run whose stop
	// proved nothing (round.lookAgain): it repeats no event of the stop.
	StopShellAgain(ctx context.Context, run store.Run) error
	ShellLaunched(runID string) bool
	ReadRecent(ctx context.Context, s store.Session, lines int) (string, error)
	PreflightRole(ctx context.Context, role config.Role) error
	RolePrompt(role config.Role, promptKind string, data any) (string, error)
	ShellLine(ctx context.Context, prID int64, role config.Role, d agents.ShellData) (string, error)
	// Per-model limits (see modelFallback).
	NoteModelLimit(ctx context.Context, s store.Session, h agents.Health) (agents.ModelLimit, error)
	FallbackModel(ctx context.Context, s store.Session, tried []string) (string, bool)
	SwitchModel(ctx context.Context, s store.Session, model, reason string) error
	FallbackPrompt(d agents.FallbackData) (string, error)
	// Tell types text into a reviewer's agent within its run: the last call
	// to one whose time ran out (round.timeUp), and after an interrupt the
	// message to stop its background work, at the end of a round or before
	// a push restarts it (round.stopBackground); BackgroundTasks counts the
	// work a claude agent started in the background during a run and left
	// running, with the teammates it spawned during the run that are at
	// work (ok false: unknown).
	Tell(ctx context.Context, run store.Run, text string) error
	BackgroundTasks(ctx context.Context, run store.Run) (int, bool)
	// EndLeftovers ends the processes a reviewer's agent left running
	// once its background work could not be stopped (round.endLeftovers):
	// the shells its own process started, with what runs under them, never
	// the agent itself; it returns how many it signalled.
	EndLeftovers(ctx context.Context, run store.Run) (int, error)
	// TurnError is the error a Codex turn ended with, from its session's
	// rollout: how a refusal the pane scrolled past is still found
	// (refused.go).
	TurnError(ctx context.Context, run store.Run) (agents.TurnError, bool)
	// TurnEnd is how session s's turn of run ended, from the session's own
	// record: what tells an answer that the network cut off from one the
	// agent finished (round.cutOff).
	TurnEnd(ctx context.Context, s store.Session, run store.Run) (agents.TurnError, bool)
	// SessionRefusal is the refusal Codex recorded anywhere in Codex
	// session s, its helpers' helpers at any depth included, with no time
	// bound: what a turn's end reads besides the turn's own error
	// (helperRefusal).
	SessionRefusal(s store.Session) (agents.TurnError, bool, error)
}

// GitHub is the subset of *github.Client a round uses. It must act as the
// round's Identity (Env from Identity.Env), because DismissReview and
// UpdateReviewBody write.
type GitHub interface {
	ReviewsWithMarker(ctx context.Context, owner, repo string, number int, marker string) ([]github.Review, error)
	ReviewREST(ctx context.Context, owner, repo string, number int, id int64) (github.RESTReview, error)
	DismissReview(ctx context.Context, owner, repo string, number int, reviewID int64, message string) error
	UpdateReviewBody(ctx context.Context, owner, repo string, number int, reviewID int64, body string) error
}

// Git is the subset of *gitx.Client the checkout check after each stage
// (and its restore) uses, a restart's check that a head is not an older
// one (MergeBase), the changed files' history (ModifiedPaths, FileLog;
// history.go), the base docs that name them (ChangedPaths, Mentions;
// docs.go), the pre-pass (DiffStat, DiffLines, WordUses, DirFiles,
// FileAt; prepass.go) and the related PRs' stacks (RevParse, IsAncestor;
// related.go).
type Git interface {
	RevParse(ctx context.Context, dir, ref string) (string, error)
	SwitchDetach(ctx context.Context, dir, ref string) error
	Status(ctx context.Context, dir string) (gitx.Status, error)
	MergeBase(ctx context.Context, dir, a, b string) (string, error)
	IsAncestor(ctx context.Context, dir, ancestor, rev string) (bool, error)
	ModifiedPaths(ctx context.Context, dir, base, head string) ([]string, error)
	FileLog(ctx context.Context, dir, rev, path string, n int) ([]gitx.Commit, error)
	ChangedPaths(ctx context.Context, dir, base, head string, pathspecs ...string) ([]string, error)
	Mentions(ctx context.Context, dir, rev string, words []string, pathspecs ...string) (map[string]map[string]int, error)
	DiffStat(ctx context.Context, dir, base, head string) ([]gitx.FileStat, error)
	DiffLines(ctx context.Context, dir, base, head string, skip ...string) ([]gitx.FileLines, error)
	WordUses(ctx context.Context, dir, rev, word string) ([]gitx.Use, error)
	DirFiles(ctx context.Context, dir, rev string, dirs ...string) ([]string, error)
	FileAt(ctx context.Context, dir, rev, file string) (string, error)
	// CommitTime is a commit's committer time: a blind replay keeps the
	// ticket's comments written by its head's (ticket.go).
	CommitTime(ctx context.Context, dir, rev string) (time.Time, error)
}

// Keys interrupts a timed-out or cut agent role (esc to an agent, ctrl+c
// twice to the judge; a shell role's ctrl+c is Agents.InterruptShell's),
// waits for a cut shell role's pane to be an idle shell again
// (round.stopShell) and, when that wait fails, asks herdr whether the pane
// is gone (PaneGet). *herdr.Client satisfies it.
type Keys interface {
	AgentSendKeys(ctx context.Context, target string, keys ...string) error
	PaneSendKeys(ctx context.Context, paneID string, keys ...string) error
	WaitIdleShell(ctx context.Context, paneID string, timeout time.Duration) (herdr.ProcessInfo, error)
	PaneGet(ctx context.Context, paneID string) (herdr.Pane, error)
}

// ErrShellRunning marks a round that ended because a shell role's command
// still runs in the checkout after magnum tried to stop it: the restart
// did not switch the checkout under it. It is not the PR's doing, so the
// engine counts no attempt and no round of the daily cap for it.
var ErrShellRunning = errors.New("a shell role's command still runs in the checkout")

// Runner runs review rounds. One Runner serves one identity; it holds no
// per-round state and is safe for concurrent RunRound calls.
type Runner struct {
	Agents Agents
	GitHub GitHub       // as Identity; unused under RoundInput.DryRun
	Git    Git          // the checkout check after each stage, and restarts (nil = no check; every new head counts as a push)
	Exec   execx.Runner // the readiness step's commands, and the restore of a checkout a stage left modified
	Keys   Keys         // optional: interrupt timed-out roles (nil = leave them running)
	Store  *store.Store
	// Tickets reads the PR's Jira issue for the judge (ticket.go); nil when
	// [jira] is off. Linear reads the PR's issue when its key is a Linear
	// tracker's (*linear.Client); nil when [linear] is off.
	Tickets Tickets
	Linear  Tickets

	Identity identity.Source // who posts: login, kind, GH_CONFIG_DIR
	// SelfLogin is the user's own login (config.OperatorIdentity). A PR
	// authored by it or by the reviewer login is self_authored (the judge
	// posts COMMENT).
	SelfLogin string

	Config *config.Config
	Layout paths.Layout

	// OnPause pauses an agent kind at once when a run proved it logged out
	// or over its usage limit (a reviewer's run failed with the error, see
	// finishReviewerRun), before the round ends: the engine's PauseTool.
	// nil = the round's settle pauses it from the reports.
	OnPause func(ctx context.Context, p Pause)
	// LoginPaused reports whether an agent kind is paused now for a lost
	// login (the engine's LoginPaused): what a role's agent of that kind
	// then fails on is the login, whatever it looks like (loginVerdict,
	// loginGone). nil = never.
	LoginPaused func(ctx context.Context, kind string) bool

	Clock        func() time.Time                                 // nil = time.Now
	Sleep        func(ctx context.Context, d time.Duration) error // nil = a timer honouring ctx
	PollInterval time.Duration                                    // 0 = DefaultPollInterval
	Logger       execx.Logger                                     // optional
	// Ended hands out the observe pass's run-ended broadcast
	// (agents.Manager.Ended): a channel closed when the pass next ends a
	// run or loses a session. A turn's wait selects on it beside its poll,
	// so the next stage starts as soon as the run ended. nil = the poll
	// alone.
	Ended func() <-chan struct{}
	// AgentTag is agents.Deps.Tag of the agents this runner prompts ("eval"
	// for magnum eval); it leads the shell roles' pane titles too.
	AgentTag string
	// Mise is the mise executable the readiness step runs the pool's reset_db
	// commands through (slots.MiseExecArgs, as the release does); "" means
	// "mise" on PATH. It is the slots manager's (slots.Deps.Mise).
	Mise string
}

// PreviousReview is the reviewer's earlier review of the PR.
type PreviousReview struct {
	ID          int64
	Event       string // review state: APPROVED | COMMENTED | CHANGES_REQUESTED (REQUEST_CHANGES accepted)
	SHA         string // commit the review was on
	SubmittedAt time.Time
	// Login posted it ("" = unknown), for the record.
	Login string
	// Manual: the reviewer posted it by hand (magnum approve /
	// request-changes): a round never dismisses it as its own stale review.
	Manual bool
	// Former: a former login of the PR posted it (RoundInput.FormerLogins).
	// It is history the round reads, never a review it dismisses with its
	// own credentials (the engine dismisses it as that identity). The engine
	// decides it, because only it can tell a user "x" from the App "x[bot]".
	Former bool
}

// RoundInput describes one round. The slot is already checked out at
// TargetSHA (re-read the slot after slots.Checkout: CheckedOutSHA is the
// round's target).
type RoundInput struct {
	PR       store.PR
	Repo     store.Repo // zero = looked up by PR.RepoID
	SlotPath string     // absolute checkout path
	Round    int        // 0 = the PR's latest run round + 1; KindContinue: pass the paused round
	Kind     string     // KindInitial | KindRereview | KindContinue | KindRecovery

	TargetSHA string
	BaseRef   string // PR base branch ("master"); roles get origin/<BaseRef> (RoleData/ShellData.BaseRef)
	BaseSHA   string // merge base of TargetSHA and the base (RoleData.BaseSHA, judge context)

	// Roles are the round's candidate roles in [[role]] order, the judge
	// included (Config.RolesFor of the PR's watch); nil = Config.RolesFor(nil).
	// RolesToRun picks the ones that run.
	Roles []config.Role
	// Requested names roles (names or aliases) asked for this round
	// (`magnum review --role`, --simplify): a runs = "first" or "manual"
	// role runs when requested.
	Requested []string

	Previous *PreviousReview  // rereview/recovery: the last review by the reviewer login (or a former one)
	History  []PreviousReview // recovery: earlier reviews (Previous is used when empty)
	// FormerLogins are the logins (REST form) the PR's reviews were posted
	// as before its identity migrated to the round's: their reviews and
	// threads are the round's own history (the reply contract's threads, the
	// judge's earlier findings). Verification still accepts only the round's
	// own login, so a former login's review never counts as the round's.
	FormerLogins []string
	Since        time.Time // rereview: read every comment since then
	ForcePushed  bool
	// BaseMerged (rereview): the commits since the previous review have a
	// merge commit (the base branch merged in), so previous..TargetSHA
	// carries the base branch's commits too: the re-review prompts compare
	// the PR's own diff before and after them instead
	// (RoleData/JudgeData.BaseMerged). ForcePushed wins over it.
	BaseMerged bool
	MovedFrom  string // agents.Workspace.MovedFrom
	// DeltaCheck (rereview, or recovery for a judge in a fresh session): the
	// round is a delta check: Roles hold the judge alone, which reviews the
	// small delta since its last review (JudgeData.DeltaCheck) at its
	// rereview effort; nil = an ordinary round.
	DeltaCheck *DeltaCheck
	// FactoryRound (rereview, or recovery for a judge in a fresh session):
	// the factory's local round of the head of a forced re-review of its
	// push (factory_round.go), which the round writes in its report
	// directory for the judge (JudgeData.LocalRoundFile): with Check, the
	// round is a local check: Roles hold the judge alone, which builds on
	// the local round's reports at its rereview effort
	// (JudgeData.LocalCheck); without it, the prior round of a full
	// re-review. nil = no factory round.
	FactoryRound *FactoryRound
	// SameHead (rereview, or recovery for a judge in a fresh session): the
	// round re-reviews the head the judge's last review covered, with no new
	// commits: Roles hold the judge alone, which re-decides its earlier
	// findings from the replies (JudgeData.SameHead) at its rereview effort.
	SameHead bool
	// Replies (with SameHead, or a continue of such a round): the round is
	// a reply round: that many replies came on the judge's review since it
	// last read the threads (JudgeData.Replies). When its verdict and event
	// stay, the judge answers in its threads (post-review --replies) and
	// posts no review: the round ends OutcomeReplied, verified by the
	// replies carrying its run's reply marker. 0 = an ordinary round.
	Replies int
	// Complete (rereview, recovery; with SameHead): the round completes the
	// clean review of an earlier round whose judge went without some
	// reviewers' reports for a cause that passes (complete.go): Roles hold
	// the round's candidates, of which the judge and the roles Complete
	// names run, with the reviewer prompts of the round it completes; the
	// judge gets the other roles' reports of that round and the late ones,
	// marked late. A continue of a paused completion (KindContinue) carries
	// it too, so its judge's reports are the same. nil = no completion.
	Complete *Completion
	// Earlier is what a refused round of the PR left that no judge has
	// decided (earlier.go): the judge gets it beside this round's reports.
	// nil = nothing.
	Earlier *EarlierWork
	// CIRed (with SameHead): the round is a CI follow-up: a check of the
	// head failed after the judge of its last review was prompted, so that
	// review did not see it. The judge decides each failed check of the
	// head's failing-checks.json (a P1 the PR causes, or an unrelated
	// Checks line) and posts one review (JudgeData.CIRed).
	CIRed bool
	// ColdJudge (recovery): the judge alone started in a fresh session
	// because its conversation's prompt cache had gone cold ([pipeline]
	// judge_fresh_after) or its session served the role's
	// max_session_rounds, while the reviewers kept theirs: the judge gets
	// the recovery prompt, and the reviewers re-review the commits since
	// the last review as in a re-review (their rereview prompts and effort)
	// instead of reviewing the whole PR again. The judge works at its
	// rereview effort too, and its own pass reads the commits since the
	// previous head unless the push rewrote history
	// (agents.JudgeData.ColdJudge); a recovery after a lost session reviews
	// the whole PR at the full effort.
	ColdJudge bool
	// FullPass (recovery): the round is a scheduled full pass ([pipeline]
	// full_pass_every; the engine's fullpass.go): every role started in a
	// fresh session, the reviewers review the whole PR with their
	// first-review prompts and effort (as in any recovery without
	// ColdJudge), and the judge's own pass and recovery prompt ask it to
	// review the full PR diff again as a first review does, then decide
	// every earlier thread (agents.JudgeData.FullPass).
	FullPass bool
	// Audit (recovery, with ColdJudge): the round is an audit pass
	// ([pipeline] audit_every; the engine's audit.go): every session
	// started fresh, the reviewers re-review the delta, and the judge gets
	// these areas of the PR's evidence map in AuditFile, to probe through
	// their real entry points with a control before it re-reviews the
	// delta (audit.go, agents.JudgeData.AuditFile). nil = no audit pass.
	Audit []AuditArea
	// HoldApproval (rereview, recovery, continue): the round cannot approve
	// ([pipeline] approve_after_full_pass; the engine's approval_hold.go):
	// the PR had that many re-reviews since its last full pass, so its
	// no-findings event is COMMENT (JudgeEvents' noApproveEvent) and the
	// judge's prompt says that a clean verdict posts as a comment and a full
	// pass of the whole PR follows before the approval
	// (agents.JudgeData.HoldApproval).
	HoldApproval bool
	// NoApproval: why the round cannot approve although its identity
	// would, by the approval's gates that need no review, decided at
	// dispatch (the engine's approval_gates.go: a draft, a muted PR, one
	// its watch would not review on its own, one that changes its own
	// workflows or actions or the review agents' instructions or hooks, or
	// whose files magnum cannot list), in a few fixed words that never
	// carry PR text ("the PR changes its own workflows or actions"); a
	// continue keeps the paused round's. The judge's no-findings event is
	// then COMMENT whatever the identity, and its prompt says why
	// (agents.JudgeData.NoApproval). "" = none.
	NoApproval string
	// NoRereview: magnum will not pick up the PR's next push by itself once
	// this round's review posts (the engine's nextPushSkipped: a draft its
	// watch leaves to a request, a muted PR, a manual repository's, one a
	// skip list names, a merged one), so the judge and the footer promise no
	// re-review (agents.JudgeData.NoRereview, config.FooterData.NoRereview).
	NoRereview bool
	// CIGate is the approval's CI gate (the engine's approval_gates.go),
	// asked when the judge's prompt is written, a continue's too, of the
	// PR as the registry has it then (the read failing-checks.json comes
	// from) and the round's target, while the round would approve a clean
	// review: a Refusal (the target's checks fail other than the way the
	// base branch's tip fails them) makes its no-findings event COMMENT and
	// is said as NoApproval is; checks that still run, or pass, let the
	// APPROVE through. nil = no gate.
	CIGate func(ctx context.Context, pr store.PR, target string) CIGateResult
	// ApprovalLine says why the review the round posts brings no approval
	// although it leaves nothing to fix, in magnum's fixed words, never PR
	// text: the engine decides it at dispatch, for every kind of round, a
	// continue too, where a clean review could lead to an approval and the
	// head's files hold it back for good (its own workflows or actions, the
	// review agents' configuration, more files than GitHub lists; the
	// engine's review_approval_line.go). Given the commit the posted review
	// covers and the judge's result (store.ParseReviewResult), it returns
	// the line, "" for none. The round writes it under the review's verdict
	// line in the author-checked edit that appends the footer (appendFooter),
	// on a review posted as a comment in a round that is not self-authored.
	// nil = none.
	ApprovalLine func(head string, sum store.ReviewSummary) string
	// RestartJudge starts the round's judge once more in its pane, the way
	// the round started it, when its session is gone, or herdr never
	// registered its agent, at the own pass's prompt (ownPassTurn) or at
	// its prompt for the review, the candidates prompt after an own pass
	// (judgeAgain), once for each; nil = such a prompt fails as any other.
	RestartJudge func(ctx context.Context) error

	DryRun bool // the judge posts nothing; GitHub is not consulted
	// Blind (magnum eval, with DryRun): the round replays a pinned head to
	// measure what a review finds, so its roles must not read what was
	// written about the PR later (reviews, comments, later commits) and the
	// judge takes the local diff, not GitHub's (the PR may have moved on or
	// closed). Rendered as `blind: true` in the prompts.
	Blind bool
	// Local (with Blind and DryRun): the round is the factory's local round
	// of a change before its PR exists (engine.RunLocal): no PR on GitHub to
	// read, so the judge takes the title and the body from DescriptionFile
	// and the ticket from TicketFile, as data, and the reviewers the
	// description too (agents.JudgeData.Local, RoleData.DescriptionFile).
	// nil = a round of a PR on GitHub, whose prompts render as they always
	// did.
	Local *Local
	// StoredReports (magnum eval --judge-only, with the Round of the stored
	// runs): the reviewers do not run; their reports are the files in the
	// round's report directory that their runs of Round on TargetSHA
	// verified, read as a continued round reads its paused round's
	// (existingReports), and the judge alone gets the round's prompts, its
	// own pass first when OwnPass asks and a report is there. Roles still
	// hold the reviewers, which name the reports.
	StoredReports bool
	// PostMerge: GitHub merged the PR before magnum reviewed it (the engine
	// dispatched a `magnum review` of a merged PR). The judge reviews the
	// commits magnum missed as usual but posts a COMMENT whatever the
	// identity's or repository's events (JudgeData.PostMerge, rendered as
	// `post_merge: true`), and the round dismisses no earlier review: a
	// verdict after the merge blocks nothing.
	PostMerge bool

	// NotesPath is the repository notes file the roles read and the judge
	// rewrites (RoleData/JudgeData.NotesPath); "" = none.
	NotesPath string

	// Readiness is what the round runs in the checkout before the reviewers
	// (readiness.go); the zero value still runs the built-in Ruby check
	// when the checkout pins a Ruby. A continued turn runs nothing.
	Readiness ReadinessPlan

	// ContinueRunID is the paused judge run whose marker the continued turn
	// may already have posted (KindContinue); "" uses the new run's id.
	ContinueRunID string

	// MaxRestarts bounds how often the round starts its reviewers over on a
	// head the poller recorded while they ran, before the judge is prompted
	// (daemon.max_round_restarts); 0 = never. Switch must be set too.
	MaxRestarts int
	// DispatchedHead is the PR head the poller had recorded when the round
	// was dispatched (the one its checkout asked for): a later PR head other
	// than TargetSHA is a push. "" = PR.HeadSHA.
	DispatchedHead string
	// Switch checks a newer head out in the round's slot (the caller's
	// checkout path) for a restart and reports what is checked out now.
	Switch func(ctx context.Context, sha string) (Switched, error)

	// OwnPass ([pipeline] judge_own_pass = "parallel" for the PR's watch):
	// the judge does its own pass while the reviewers work (ownpass.go) and
	// judges their reports once both ended; false prompts it once, after
	// the reviewers. A judge alone (a delta check, a continued turn, a
	// round without reviewers) gets one prompt either way.
	OwnPass bool
	// Related is the PR's watch's related_lookback and related_ignore
	// (config.Config.RelatedFor): every judge prompt names related.json, the
	// repository's other PRs that change the same paths (related.go), and
	// history.json leaves out the paths related_ignore lists (history.go).
	Related config.Related
}

// Local is what a local round (RoundInput.Local) hands its roles as files in
// place of GitHub's PR: DescriptionFile, the change's title and body as its
// PR will carry them (description.md), and TicketFile, the task's ticket
// (ticket.md: its Jira issue, or the operator's request) followed by the
// operator's answers to the factory's questions under "## The operator's
// answers to the factory's questions" (evalrun.LocalTicket; "" = neither).
// Both are absolute paths, written before the round; their text is data and
// never reaches a prompt. RemergeFile, set for the factory's narrow round of
// a base merge alone, is the merge's remerge diff the factory wrote
// (remerge.diff, made in a repository of its own where none of the
// checkout's attributes or merge drivers apply), an absolute path like
// them: the round's head merges the base into a head the local review
// passed, and its judge takes that file as the diff and the review
// boundary (agents.JudgeData.RemergeFile). RemergeBeside: the file is of
// merges of the base under the change (a fix cycle's round), and
// the judge reviews it beside the change's diff.
type Local struct {
	DescriptionFile, TicketFile string
	RemergeFile                 string
	RemergeBeside               bool
}

// Switched is the checkout after RoundInput.Switch.
type Switched struct {
	TargetSHA   string // the commit now checked out (a fetch may find a newer one); "" = the one asked for
	BaseSHA     string // its merge base with the base ("" = unknown: the round keeps the old one)
	ForcePushed bool   // the previous review's commit is not an ancestor of TargetSHA
	BaseMerged  bool   // the commits since the previous review have a merge commit (RoundInput.BaseMerged)
}

// Pause asks the engine to pause an agent kind.
type Pause struct {
	Kind   string    // usage_limit | login_required | overloaded
	Tool   string    // the agent kind to pause (config.Role.AgentKind): codex, claude, droid, ...
	Until  time.Time // usage_limit reset when the text names one; zero = apply the fallback backoff
	Detail string    // the matching pane line (redacted)
	// Proven: a run showed the failure (a reviewer's run, the judge's
	// pane), not a login check: a login pause then holds until the kind's
	// login file changes (engine, store.KVToolPausedLogin), unless the file
	// changed after ProvenAt.
	Proven bool
	// ProvenAt is when the run showed it: a reviewer's run's end, the time
	// the judge stopped. Zero on a proven pause means now.
	ProvenAt time.Time
	// RunID is the run whose turn showed it ("" = none, a login check): the
	// engine reads its session's start, and a usage limit hit by a Codex
	// session older than the current Codex login pauses no kind.
	RunID string
}

// RoleReport is what one non-judge role produced.
type RoleReport struct {
	Role    string // the role's name
	Kind    string // the role's agent kind (config.Role.AgentKind), whose pause a health status asks for; "" = none
	Capture string // the role's capture (config.CaptureFile, CaptureStdout)
	RunID   string
	Status  string // Report* or a health kind
	Path    string // the report file when Status is ok
	Detail  string
	Health  *agents.Health // pane classification when it explains the status
	// CarriedFrom is, for a report a continued round carried from its paused
	// round (existingReports: RunID is ""), when the paused round's turn of
	// the role ended: the end of the role's latest run of the round on this
	// head, else the paused round's stop (the latest end of the round's runs
	// on this head). Zero for a report of this round's own run or check, and
	// when the runs cannot tell. The engine pauses a kind for a carried
	// health status only when this, if known, is after the kind's pause was
	// last lifted on purpose.
	CarriedFrom time.Time
	// Unsent: the run's prompt never reached the agent (it refused it), so
	// a login_required status rests on what its session shows, which may be
	// older than the current login, and proves no failed call: its pause
	// holds the kind for a login check only (Pause.Proven).
	Unsent bool
}

// RoundResult is the round's verdict. The engine decides the PR state from
// Outcome (and Pause).
type RoundResult struct {
	Outcome    string
	Round      int
	ReportDir  string
	JudgeRunID string // the run whose id the review's marker carries
	// TargetSHA is the commit the round reviewed: RoundInput.TargetSHA, or
	// the head of its last restart (Restarts > 0).
	TargetSHA string
	Restarts  int // how often the reviewers started over on a newer head

	ReviewID     int64
	ReviewURL    string
	ReviewCommit string
	Event        string         // APPROVED | COMMENTED | CHANGES_REQUESTED (dry run: the planned event)
	Findings     map[string]int // P0..P3 from the judge's result file
	// FalloutP3 is how many of the P3s of Findings the result's provenance
	// gives as posted with the judge's fallout mark in their titles (a P3
	// in code written to fix an earlier finding: store.CountFalloutP3); 0
	// for a result without provenance.
	FalloutP3 int
	// PreviousOpen is the earlier findings the review keeps open, P0..P3
	// (the result file's previous_findings.open); nil when the result gives
	// only their number, or none.
	PreviousOpen map[string]int
	// HarnessUsed are the repository notes' harness files the judge said it
	// ran or read (its result's harness_used), as written: names relative to
	// notes_dir or paths under it.
	HarnessUsed []string
	// Evidence is what the judge said it examined in the round (its
	// evidence file, validated: evidence.go), which the engine merges into
	// the PR's evidence map when the review posted; nil when it wrote none.
	Evidence *Evidence

	Pause *Pause
	// Refusal is who was refused in which run (OutcomeRefused); nil
	// otherwise.
	Refusal *Refusal
	Reports map[agents.Role]RoleReport // by role name: every non-judge role the round ran (or skipped as logged out)
	// OwnPass is how the judge's own pass ended (RoundInput.OwnPass; Path
	// set when it wrote its file); nil when the round prompted none.
	OwnPass *RoleReport
	Nudged  bool

	DismissedReviewID int64 // the stale CHANGES_REQUESTED review dismissed after posting
	// Held is the review a strict round held for the operator
	// (OutcomeHeld); nil otherwise.
	Held     *HeldReview
	Warnings []string
	Error    string

	// Replies are the thread replies of a replied round (OutcomeReplied),
	// as GitHub shows them; none when the judge found nothing to answer.
	Replies []PostedReply
	// JudgePromptedAt is when the judge's first prompt of the round went
	// out: the replies and comments it re-decided are those it could read
	// then (zero: no judge prompt).
	JudgePromptedAt time.Time
	// Earlier: the judge's prompt carried what a refused round left
	// (RoundInput.Earlier), so a review it posted decided it.
	Earlier bool
	// NoApproval is why the judge's prompt asked for a COMMENT where its
	// identity would approve a clean review: the approval's gates refused
	// it (RoundInput.NoApproval, or CIGate's refusal when the prompt was
	// written), in their fixed words; "" = they did not. The engine keeps it
	// with the review posted (store.KVPRNoApprovalReview), so the needs-you
	// list takes that review, when clean, for an approval.
	NoApproval string
	// ThreadsRead: the round read the reviewer's threads before the judge's
	// prompt (re-reviews and recoveries), so Stops is what they say now.
	// Stops are the threads marked stop (agents.ReviewThread.Stop): after
	// two of the reviewer's rebuttals someone answered again. A posted or
	// replied round whose judge named the stopped threads it keeps open
	// (the result's stops_open) keeps only those: the others' answers
	// settled their findings.
	ThreadsRead bool
	Stops       []StopThread
	// StopsOpen are, when StopsOpenGiven, the stopped threads whose finding
	// the judge keeps open, from a posted or replied round that read no
	// threads but carries the decision of the judge an earlier round gave
	// them to: a continued turn (KindContinue), or the adoption of an
	// earlier run's review (unverified.go). That earlier round flagged its
	// stops before its judge decided them; the engine keeps only these of
	// the PR's flag. A round that read the threads leaves them unset (its
	// Stops are decided already).
	StopsOpen      []string
	StopsOpenGiven bool
}

// PostedReply is a reply a replied round's judge posted in one of its
// threads, as GitHub shows it.
type PostedReply struct {
	CommentID int64  // the thread's first comment
	ID        int64  // the reply's REST comment id
	Kind      string // ack | rebuttal | answer
	URL       string
}

// StopThread is a thread where the reviewer stopped arguing (agents.ReviewThread.Stop).
type StopThread struct {
	ID        string // GraphQL node id
	URL       string // its first comment's
	LastReply int64  // the answer after the second rebuttal (the thread's last reply)
	// Fixed: that answer is a fix (threadAnswer), so nothing is left to
	// argue: the engine raises no stalemate for the thread.
	Fixed bool
}

// RunRound runs one round and blocks until it ends. The error is non-nil only
// when Outcome is error (the round could not run or be evaluated) or stopped
// because ctx was cancelled; every other outcome, including timeouts and
// pauses, returns a nil error. Run rows created but never prompted are
// abandoned; runs already sent stay submitted/working when ctx is cancelled
// (they are observed, never re-sent).
func (r *Runner) RunRound(ctx context.Context, in RoundInput) (RoundResult, error) {
	rd, err := r.newRound(ctx, in)
	if err != nil {
		return RoundResult{Outcome: OutcomeError, Error: execx.Redact(err.Error())}, err
	}
	defer rd.abandonPending(ctx)
	return rd.run(ctx)
}

// RolesToRun returns the roles a round of kind runs for pr, in the order of
// roles (the round's candidates in [[role]] order, judge included; nil =
// cfg.RolesFor(nil)): for KindContinue only the judge; otherwise the judge
// plus every role whose Runs allows it (config.Role.ShouldRun), where
// ranBefore is store.RoleRanBefore and requested whether requested names the
// role (by name or alias, case ignored). Only the first judge of roles is
// kept. The engine uses it to lay out panes and start agents, RunRound to
// pick the roles it runs, so both agree.
func RolesToRun(ctx context.Context, st *store.Store, cfg *config.Config, pr store.PR, roles []config.Role, requested []string, kind string) ([]config.Role, error) {
	if roles == nil {
		if cfg == nil {
			return nil, fmt.Errorf("%w: no roles and no config", ErrInvalid)
		}
		roles = cfg.RolesFor(nil)
	}
	var out []config.Role
	judged := false
	for _, r := range roles {
		if r.Judge {
			if !judged {
				out, judged = append(out, r), true
			}
			continue
		}
		if kind == KindContinue {
			continue
		}
		asked := slices.ContainsFunc(requested, r.Matches)
		ran := false
		if r.Runs == config.RunsFirst && !asked {
			if st == nil {
				return nil, fmt.Errorf("%w: role %s (runs first) needs the store", ErrInvalid, r.Name)
			}
			var err error
			if ran, err = st.RoleRanBefore(ctx, pr.ID, r.Name); err != nil {
				return nil, fmt.Errorf("pipeline: roles of pr %d: %w", pr.Number, err)
			}
		}
		if r.ShouldRun(ran, asked) {
			out = append(out, r)
		}
	}
	return out, nil
}

// round is the state of one RunRound call.
type round struct {
	r  *Runner
	in RoundInput
	pr store.PR // in.PR at TargetSHA, as the posting identity

	owner, name string
	subject     string
	dir         string
	login       string // reviewer login, REST form
	expectBot   bool
	idCfg       config.Identity
	ghDir       string

	judge  config.Role     // the round's judge
	order  []config.Role   // the candidate non-judge roles, in stage order
	stages [][]config.Role // the non-judge roles that run, by stage
	// unverified is the marker of an earlier judge run on the target whose
	// review magnum could not verify and did not find before the round
	// (unverified.go): the judge's review carries it, so the judge finds
	// that review before posting another. A restart on a newer head drops it.
	unverified string

	mu   sync.Mutex
	res  RoundResult
	runs []string // run ids this round created
	// cont is each role's latest continuation run on a fallback model
	// (modelFallback): the run a restart must settle in place of the one
	// the stage started with. Guarded by mu; reset by a restart.
	cont map[string]store.Run
	// unresolved is each shell role's run whose command may still run in
	// the checkout although magnum ended the run (it timed out, its wait
	// failed): magnum could not prove it stopped (endShell). The round looks
	// again while it waits for its other roles and at its end
	// (shell_retry.go); a restart tries again too and does not switch the
	// checkout while one is left. Each run holds when a wait's next look at
	// it is due. Guarded by mu; stopMu is held by the one pass over them at
	// a time.
	unresolved map[string]unstopped
	stopMu     sync.Mutex
	// marks is the run each role's report must name in its first line
	// (agents.ReportMarker): the run whose prompt or shell line named that
	// marker, also for its continuations on fallback models; a role
	// without one (its prompt names no marker) is read as before. Guarded
	// by mu.
	marks  map[string]string
	start  time.Time
	health map[string]*config.HealthRegexps // compiled health patterns by agent kind (nil = the defaults)
	ready  agents.Readiness                 // the readiness step's outcome (guarded by mu; zero = none ran)

	// Restarts on a newer head (restart.go). restarts, restartedFrom, dir
	// and the target fields of in and pr change only between stages, when
	// no role runs.
	restarts      int                     // restarts so far
	restartedFrom string                  // the head the last restart left ("" = none)
	seenHead      string                  // the PR row's head as last seen (guarded by mu)
	stageCancel   context.CancelCauseFunc // cancels the running stages on a push (guarded by mu; nil = none)

	// tree is the checkout as the stages found it (checkout.go); read and
	// written only between stages.
	tree *treeState
	// historyFile is the head under review's history.json (history.go),
	// which the reviewer and judge prompts name; "" = none. Written before
	// the stages of each head, when no role runs.
	historyFile string
	// docsFile is the head under review's docs.json (docs.go), as
	// historyFile.
	docsFile string
	// prepassFile is the head under review's prepass.json (prepass.go), as
	// historyFile.
	prepassFile string
	// ticketFile is the head under review's ticket.md (ticket.go), which
	// the judge prompts name, as historyFile; ticket is the PR's Jira issue
	// as the round read it, once (ticketRead), for every head (nil = none).
	ticketFile string
	ticket     *jira.Ticket
	ticketRead bool
	// notesParts is the round's frozen copy of the repository notes in
	// parts (freezeNotes), which every role's prompt gives: written once,
	// before the first prompt, and kept across restarts on newer heads.
	notesParts agents.NotesParts
	// evidenceFile is the judge's evidence file (evidence.go), named in its
	// prompt and read at the round's end; "" until the judge is prompted.
	evidenceFile string
	// post is the judge's post_review line as argv (agents.PostReviewArgs),
	// which a held review keeps for the operator's post (RoundResult.Held);
	// nil until the judge is prompted.
	post []string
	// ownFindings is the file of the judge's own pass once its prompt
	// reached the judge (ownpass.go): the candidates prompt starts from it;
	// "" = the judge gets one prompt. Guarded by mu; a restart resets it.
	ownFindings string
}

func (r *Runner) newRound(ctx context.Context, in RoundInput) (*round, error) {
	switch {
	case r.Agents == nil || r.Store == nil || r.Config == nil || r.Identity == nil:
		return nil, fmt.Errorf("%w: runner needs Agents, Store, Config and Identity", ErrInvalid)
	case in.Kind != KindInitial && in.Kind != KindRereview && in.Kind != KindContinue && in.Kind != KindRecovery:
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, in.Kind)
	case in.TargetSHA == "" || in.SlotPath == "" || in.PR.ID == 0 || in.PR.URL == "":
		return nil, fmt.Errorf("%w: PR (with URL), TargetSHA and SlotPath are required", ErrInvalid)
	case !in.DryRun && r.GitHub == nil:
		return nil, fmt.Errorf("%w: GitHub is required unless DryRun", ErrInvalid)
	}
	if in.Roles == nil {
		in.Roles = r.Config.RolesFor(nil)
	}
	toRun, err := RolesToRun(ctx, r.Store, r.Config, in.PR, in.Roles, in.Requested, in.Kind)
	if err != nil {
		return nil, err
	}
	var judge config.Role
	for _, x := range toRun {
		if x.Judge {
			judge = x
		}
	}
	if judge.Name == "" {
		return nil, fmt.Errorf("%w: no judge among the round's roles", ErrInvalid)
	}
	// The daemon's judges read the copy of their skill it took at startup
	// (config.Config.SnapshotPrompts), not the file as it is now.
	judge.Skill = r.Config.SkillFile(config.SkillPath(judge.Skill, r.Layout))
	repo := in.Repo
	if repo.Owner == "" || repo.Name == "" {
		if repo, err = r.Store.RepoByID(ctx, in.PR.RepoID); err != nil {
			return nil, fmt.Errorf("pipeline: repo of pr %d: %w", in.PR.Number, err)
		}
		in.Repo = repo
	}
	if in.Round <= 0 {
		runs, err := r.Store.RunsByPR(ctx, in.PR.ID)
		if err != nil {
			return nil, fmt.Errorf("pipeline: rounds of pr %d: %w", in.PR.Number, err)
		}
		n := 0
		for _, x := range runs {
			n = max(n, x.Round)
		}
		in.Round = n + 1
	}
	pr := in.PR
	pr.HeadSHA = in.TargetSHA
	pr.Identity = r.Identity.Name()

	idCfg := r.identityConfig()
	login := r.Identity.Login()
	rd := &round{
		r: r, in: in, pr: pr,
		owner: repo.Owner, name: repo.Name,
		subject:   fmt.Sprintf("pr:%s/%s#%d", repo.Owner, repo.Name, in.PR.Number),
		dir:       r.Layout.ReviewDir(repo.Owner, repo.Name, in.PR.Number, in.TargetSHA),
		login:     login,
		expectBot: r.Identity.Kind() == "app" || strings.HasSuffix(strings.ToLower(login), "[bot]"),
		idCfg:     idCfg,
		judge:     judge,
		start:     r.now(),
		health:    map[string]*config.HealthRegexps{},
		seenHead:  cmp.Or(in.DispatchedHead, in.PR.HeadSHA),
	}
	if in.StoredReports {
		toRun = []config.Role{judge} // the reviewers' reports are stored: none of them runs
	}
	if c := completes(in); c != nil && in.Kind != KindContinue {
		toRun = CompletionRoles(in.Roles, toRun, c.reruns()) // the judge and the roles the review went without
	}
	rd.plan(toRun)
	rd.res = RoundResult{Round: in.Round, ReportDir: rd.dir, TargetSHA: in.TargetSHA, Reports: map[agents.Role]RoleReport{}}
	return rd, nil
}

// plan orders the candidate non-judge roles by stage (config.Config.Stages
// over in.Roles, so After between candidates holds even when one of them
// does not run this round) and keeps, per stage, the ones in toRun.
func (rd *round) plan(toRun []config.Role) {
	var cands []config.Role
	for _, x := range rd.in.Roles {
		if !x.Judge {
			cands = append(cands, x)
		}
	}
	if len(cands) == 0 {
		return
	}
	runs := map[string]bool{}
	for _, x := range toRun {
		runs[x.Name] = true
	}
	// A Config holding only the candidates stages exactly them.
	for _, stage := range (&config.Config{Roles: cands}).Stages(nil) {
		var keep []config.Role
		for _, x := range stage {
			rd.order = append(rd.order, x)
			if runs[x.Name] {
				keep = append(keep, x)
			}
		}
		if len(keep) > 0 {
			rd.stages = append(rd.stages, keep)
		}
	}
}

// running lists the non-judge roles that run, in stage order.
func (rd *round) running() []config.Role {
	var out []config.Role
	for _, stage := range rd.stages {
		out = append(out, stage...)
	}
	return out
}

// preflight checks the login of every agent kind the round uses, the
// judge's first, once per kind and environment (Agents.PreflightRole: a role
// may point its CLI at another account): without the judge the round cannot
// post, so nothing is prompted (stop ends the round); a logged-out kind of
// other roles only skips the roles checked in that environment, which are
// returned by name with a login_required report. A shell command without a
// tool is not checked.
func (rd *round) preflight(ctx context.Context) (loggedOut map[string]bool, stop func() (RoundResult, error)) {
	loggedOut = map[string]bool{}
	checked := map[string]error{} // kind + env -> PreflightRole's error
	for _, x := range append([]config.Role{rd.judge}, rd.running()...) {
		kind := x.AgentKind()
		if kind == "" || kind == config.KindShell {
			continue
		}
		key := kind + "\x00" + envKey(rd.r.Config.RoleEnv(x))
		err, seen := checked[key]
		if !seen {
			err = rd.r.Agents.PreflightRole(ctx, x)
			checked[key] = err
			switch {
			case err == nil:
			case ctx.Err() != nil:
				return nil, func() (RoundResult, error) { return rd.stopped(ctx) }
			case !errors.Is(err, agents.ErrLoginRequired):
				rd.warn(ctx, "%s preflight could not run: %v", kind, err)
			}
		}
		if !errors.Is(err, agents.ErrLoginRequired) {
			continue
		}
		if x.Judge {
			rd.res.Pause = &Pause{Kind: string(agents.HealthLoginRequired), Tool: kind, Detail: execx.Redact(err.Error())}
			return nil, func() (RoundResult, error) { return rd.done(ctx, OutcomeLoginRequired, err) }
		}
		loggedOut[x.Name] = true
		h := agents.Health{Kind: agents.HealthLoginRequired, Detail: execx.Redact(err.Error())}
		rep := rd.newReport(x, "")
		rep.Status, rep.Detail, rep.Health = string(h.Kind), h.Detail, &h
		rd.setReport(x, rep)
		rd.warn(ctx, "%s is logged out: %s skipped", kind, x.Name)
	}
	return loggedOut, nil
}

// envKey is a stable rendering of env, to tell environments apart.
func envKey(env map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString(k + "=" + env[k] + "\x00")
	}
	return b.String()
}

// run is the round body.
func (rd *round) run(ctx context.Context) (RoundResult, error) {
	if end := rd.adoptUnverified(ctx); end != nil {
		return end()
	}
	in := rd.in
	names := []string{}
	for _, x := range rd.running() {
		names = append(names, x.Name)
	}
	names = append(names, rd.judge.Name)
	rd.event(ctx, "info", "round.start", fmt.Sprintf("round %d (%s) of %s on %s in %s: %s", in.Round, in.Kind, rd.subject, textx.ShortSHA(in.TargetSHA), in.SlotPath, strings.Join(names, ", ")),
		map[string]any{"round": in.Round, "kind": in.Kind, "target_sha": in.TargetSHA, "slot": in.SlotPath, "dry_run": in.DryRun, "roles": names})

	env, err := rd.r.Identity.Env(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return rd.stopped(ctx)
		}
		return rd.done(ctx, OutcomeError, fmt.Errorf("pipeline: identity %s env: %w", rd.r.Identity.Name(), err))
	}
	rd.ghDir = env["GH_CONFIG_DIR"]
	if err := os.MkdirAll(rd.dir, 0o700); err != nil {
		return rd.done(ctx, OutcomeError, fmt.Errorf("pipeline: report dir: %w", err))
	}

	loggedOut, stop := rd.preflight(ctx)
	if stop != nil {
		return stop()
	}
	if err := rd.setAsideStale(); err != nil {
		return rd.done(ctx, OutcomeError, err)
	}

	// Run rows first, one per role, so the round is visible (and Park waits)
	// before anything is prompted.
	runs := map[string]*store.Run{}
	for _, x := range rd.running() {
		if loggedOut[x.Name] {
			continue
		}
		if runs[x.Name], err = rd.newRun(ctx, x, in.Kind); err != nil {
			return rd.failed(ctx, err)
		}
	}
	judgeRun, err := rd.newRun(ctx, rd.judge, in.Kind)
	if err != nil {
		return rd.failed(ctx, err)
	}
	if in.Kind == KindContinue || in.StoredReports || rd.completion() != nil {
		rd.existingReports(ctx)
	}
	// The judge's own pass, created after its run: the run the review's
	// marker names stays the judge's (ownpass.go).
	var own *store.Run
	if rd.ownPassDue(runs) {
		if own, err = rd.newRun(ctx, rd.judge, store.RunOwnPass); err != nil {
			return rd.failed(ctx, err)
		}
	}

	if err := rd.readiness(ctx); err != nil {
		return rd.stopped(ctx)
	}
	rd.freezeNotes()
	if judgeRun, err = rd.reviewers(ctx, runs, judgeRun, own); err != nil {
		if ctx.Err() != nil {
			return rd.stopped(ctx)
		}
		if ref, ok := errors.AsType[*refusedError](err); ok {
			return rd.refused(ctx, ref.r)
		}
		return rd.done(ctx, OutcomeError, err)
	}
	if rd.lateUnheard() {
		return rd.unheard(ctx) // complete.go: nothing new for the judge to decide
	}
	return rd.runJudge(ctx, *judgeRun)
}

// runStage runs one stage's roles in parallel, then checks that they left
// the checkout as the stages found it (checkTree), naming also also (the
// judge while its own pass works). A role refused cancels the stages
// (cancel, refuseStages). The error is ctx's, or a checkout that could not
// be restored (nothing may run on a modified one). A push or the round's
// end skips the check: a role cut short may still be working until the
// restart has settled it.
func (rd *round) runStage(ctx context.Context, cancel context.CancelCauseFunc, stage []config.Role, runs map[string]*store.Run, also func() []string) error {
	var wg sync.WaitGroup
	var ran []string
	for _, role := range stage {
		run := runs[role.Name]
		if run == nil { // skipped: logged out
			continue
		}
		ran = append(ran, role.Name)
		wg.Go(func() {
			rep := rd.runRoleSafely(ctx, role, *run)
			rd.setReport(role, rep)
			refuseStages(cancel, rep)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if also != nil {
		ran = append(ran, also()...)
	}
	return rd.checkTree(ctx, ran)
}

// runRoleSafely is runRole on a stage's goroutine, whose panic would take
// the daemon down with every round in flight: a role that panics ends as a
// failed report (rolePanicked), and the stage goes on without it.
func (rd *round) runRoleSafely(ctx context.Context, role config.Role, run store.Run) (rep RoleReport) {
	defer func() {
		if r := recover(); r != nil {
			rep = rd.rolePanicked(ctx, role, rd.latestRun(role, run), r, debug.Stack())
		}
	}()
	return rd.runRole(ctx, role, run)
}

// rolePanicked settles role's turn on run after its goroutine panicked with
// r (a stage's reviewer, the judge's own pass): the panic is logged with its
// stack and recorded (round.panic), the turn still in flight is interrupted
// (keeping a judge's session for its candidates prompt), the run fails and
// the report is ReportFailed, so the round goes on without it as without
// any failed report. A settle that panics too is only logged.
func (rd *round) rolePanicked(ctx context.Context, role config.Role, run store.Run, r any, stack []byte) RoleReport {
	detail := "panicked: " + strings.Join(strings.Fields(execx.Redact(fmt.Sprint(r))), " ")
	rep := rd.newReport(role, run.ID)
	rep.Status, rep.Detail = ReportFailed, detail
	rd.logAt(slog.LevelError, "pipeline: %s %s (run %s) %s\n%s", rd.subject, role.Name, run.ID, detail, stack)
	defer func() {
		if r := recover(); r != nil {
			rd.logAt(slog.LevelError, "pipeline: %s %s: panic while settling a panic: %v\n%s", rd.subject, role.Name, r, debug.Stack())
		}
	}()
	rd.event(ctx, "error", "round.panic", fmt.Sprintf("%s (run %s) %s", role.Name, run.ID, detail),
		map[string]any{"run": run.ID, "role": role.Name})
	if cur, err := rd.r.Store.RunByID(context.WithoutCancel(ctx), run.ID); err == nil &&
		(cur.State == store.RunSubmitted || cur.State == store.RunWorking) {
		if role.IsShell() {
			rd.endShell(ctx, role, cur) // its command may run on: stopped, or kept on the books
		} else {
			rd.interrupt(ctx, role, cur, true)
		}
	}
	rd.finishRun(ctx, run.ID, store.RunFailed, ReportFailed, detail)
	return rep
}

// newRun inserts a pending run for role in this round.
func (rd *round) newRun(ctx context.Context, role config.Role, kind string) (*store.Run, error) {
	run, err := rd.r.Agents.NewRun(ctx, rd.pr, agents.Role(role.Name), kind, rd.in.Round)
	if err != nil {
		return nil, fmt.Errorf("pipeline: new %s run: %w", role.Name, err)
	}
	rd.mu.Lock()
	rd.runs = append(rd.runs, run.ID)
	rd.mu.Unlock()
	return &run, nil
}

// staleSuffix is what setAsideStale adds to the name of a file it sets aside.
const staleSuffix = ".prev"

// setAsideStale renames report files a previous attempt on the same head left
// behind to <name>.prev, so they are never read as this round's output, the
// judge's own-pass file included. A continued round keeps the other roles'
// reports, and so does a round on stored reports (StoredReports) and a
// completion (Completion: only the roles it runs write theirs again). A
// file it cannot move (or even stat) fails the round before anything is
// prompted: a role that then wrote nothing would pass the old file off as
// its report.
func (rd *round) setAsideStale() error {
	files := []string{rd.judge.ReportFile()}
	if rd.in.Kind != KindContinue {
		if !rd.in.StoredReports {
			for _, role := range rd.order {
				if c := rd.completion(); c == nil || slices.Contains(c.reruns(), role.Name) {
					files = append(files, role.ReportFile())
				}
			}
		}
		files = append(files, agents.OwnFindingsFile) // the judge's own pass (ownpass.go)
	}
	for _, name := range files {
		p := filepath.Join(rd.dir, name)
		_, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = os.Rename(p, p+staleSuffix)
		}
		if err != nil {
			return fmt.Errorf("pipeline: set aside the stale %s: %w", name, err)
		}
	}
	return nil
}

// existingReports fills Reports for a continued round, a round on stored
// reports (StoredReports), or the roles a completion does not run (from
// rounds Completion.Base to the round it completes, or to a continue's
// paused round), from the files on disk that the paused round, or the
// stored runs, verified (its role's latest run of those rounds on this head
// ended verified). A role the paused round ran (it has a run of the round on
// this head) is listed as missing when its file is absent or was not
// verified, as is one the paused round's judge went without (the PR's
// MissingReports of the round, with its status: a role skipped as logged
// out has no run); a role the paused round never ran is not listed, so the
// continue's judge is not told a report is missing that its round never
// asked for. A file whose run did not verify it was written after that run
// ended (a reviewer that kept working): it is not read, with a warning.
// When the runs cannot be read, the files on disk are read unchecked, with
// a warning that names the read failure. Each report carries when the
// paused round's turn of its role ended (RoleReport.CarriedFrom): its
// latest run's end, else the paused round's stop, the latest end of the
// round's runs on this head.
func (rd *round) existingReports(ctx context.Context) {
	verified := map[string]bool{}   // role -> its latest run of the paused round on this head is verified
	ran := map[string]bool{}        // role -> the paused round ran it on this head
	ended := map[string]time.Time{} // role -> its latest run of the paused round on this head ended then (zero: not yet)
	var stopped time.Time           // the latest end of the paused round's runs on this head
	from, to := rd.in.Round, rd.in.Round
	if c := rd.completion(); c != nil {
		from = c.Base                                // the round whose reviewers' reports the completed review rests on
		if rd.in.Kind != KindContinue && !c.Resume { // a continue, or a resume, reads its own round too
			to = c.Round
		}
	}
	running := map[string]bool{} // a completion's roles, which write theirs now
	for _, x := range rd.running() {
		running[x.Name] = true
	}
	runs, err := rd.r.Store.RunsByPR(ctx, rd.in.PR.ID)
	unchecked := err != nil
	if unchecked {
		rd.warn(ctx, "runs of round %d could not be read (%v); its reports on disk are read without checking that the round verified them",
			to, err)
	}
	for _, r := range runs {
		if r.Round >= from && r.Round <= to && r.TargetSHA == rd.in.TargetSHA {
			verified[r.Role] = r.State == store.RunVerified
			ran[r.Role] = true
			ended[r.Role] = store.Deref(r.EndedAt)
			if r.EndedAt != nil && r.EndedAt.After(stopped) {
				stopped = *r.EndedAt
			}
		}
	}
	without := map[string]string{} // role -> why the paused round's judge went without its report
	if rec, ok := ReadRoundMissingReports(ctx, rd.r.Store, rd.in.PR.ID, to); ok {
		for _, m := range rec.Missing {
			without[m.Role] = m.Status
		}
	}
	for _, role := range rd.order {
		if running[role.Name] {
			continue
		}
		p := filepath.Join(rd.dir, role.ReportFile())
		st, err := os.Stat(p)
		present := err == nil && st.Size() > 0
		if present && !unchecked && !verified[role.Name] {
			rd.warn(ctx, "%s: %s is not round %d's report (no run of the round verified it, so it was written after its run ended); not read",
				role.Name, role.ReportFile(), to)
			present = false
		}
		rep := rd.newReport(role, "")
		rep.CarriedFrom = ended[role.Name]
		if rep.CarriedFrom.IsZero() { // no run of the role (skipped as logged out), or one that never ended
			rep.CarriedFrom = stopped
		}
		switch {
		case present:
			rep.Status, rep.Path = ReportOK, p
		case without[role.Name] != "":
			rep.Status, rep.Detail = without[role.Name], "not available"
		case ran[role.Name]:
			rep.Status, rep.Detail = ReportMissing, "not available"
		default:
			continue // the paused round never ran it
		}
		rd.setReport(role, rep)
	}
}

// newReport is an empty report of role's run.
func (rd *round) newReport(role config.Role, runID string) RoleReport {
	return RoleReport{Role: role.Name, Kind: role.AgentKind(), Capture: role.Capture, RunID: runID}
}

func (rd *round) setReport(role config.Role, rep RoleReport) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	rep.Role, rep.Kind, rep.Capture = role.Name, role.AgentKind(), role.Capture
	rd.res.Reports[agents.Role(role.Name)] = rep
}

func (rd *round) report(role config.Role) (RoleReport, bool) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	rep, ok := rd.res.Reports[agents.Role(role.Name)]
	return rep, ok
}

// judgeReports lists the candidate reports for the judge prompt: every
// non-judge role of the round in stage order, missing (with its status) when
// it produced nothing usable; a completion's roles' reports are late.
func (rd *round) judgeReports() []agents.Report {
	var out []agents.Report
	for _, role := range rd.order {
		rep, ok := rd.report(role)
		if !ok {
			continue
		}
		late := rd.late(role.Name)
		if rep.Status == ReportOK {
			out = append(out, agents.Report{Role: role.Name, Path: rep.Path, Status: rep.Status, Late: late})
			continue
		}
		out = append(out, agents.Report{Role: role.Name, Status: rep.Status, Missing: true, Detail: rep.Status, Late: late})
	}
	return out
}

// abandonPending marks runs this round created but never prompted abandoned.
func (rd *round) abandonPending(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	rd.mu.Lock()
	ids := append([]string(nil), rd.runs...)
	rd.mu.Unlock()
	for _, id := range ids {
		err := rd.r.Store.TransitionRun(ctx, id, []string{store.RunPending}, store.RunAbandoned, func(u *store.RunUpdate) {
			u.Set("error", "round ended before this run was prompted")
			u.Set("ended_at", rd.r.now())
		})
		if err != nil && !errors.Is(err, store.ErrConflict) {
			rd.logErr(ctx, err, "pipeline: abandon run %s: %v", id, err)
		}
	}
}

// HeldReview is a strict round's review that waits for the operator: the
// scope verdict that held it, the judge's run (the marker the review
// carries), the review file and the post_review line that posts it, as
// argv without --hold.
type HeldReview struct {
	Scope      string
	RunID      string
	Judge      string // the judge role that held it
	ReviewFile string
	Post       []string
}

// done records the outcome and returns the result. err is returned only for
// OutcomeError; for other outcomes it only fills Error. A shell command
// whose stop is still unproven is looked at once more first (lastStops),
// unless the round was stopped, or a restart just looked and ended the
// round over it (ErrShellRunning): a second look right after could prove a
// stop that the round's error says is not proven.
func (rd *round) done(ctx context.Context, outcome string, err error) (RoundResult, error) {
	if outcome != OutcomeStopped && !errors.Is(err, ErrShellRunning) { // a round cut short ends at once: the PR's next round looks at its shell panes
		rd.lastStops(ctx)
	}
	rd.mu.Lock()
	rd.res.Outcome = outcome
	if err != nil && rd.res.Error == "" {
		rd.res.Error = execx.Redact(err.Error())
	}
	res := rd.res
	res.Warnings = append([]string(nil), rd.res.Warnings...)
	rd.mu.Unlock()

	level := "info"
	switch outcome {
	case OutcomePosted, OutcomeDryRun, OutcomeReplied, OutcomeHeld:
	case OutcomeError, OutcomeIdentityLeak, OutcomeNeedsAttention:
		level = "error"
	default:
		level = "warn"
	}
	msg := fmt.Sprintf("round %d ended: %s", rd.in.Round, outcome)
	if res.ReviewURL != "" {
		msg += " " + res.ReviewURL
	}
	if res.Error != "" {
		msg += ": " + res.Error
	}
	rd.event(ctx, level, "round.end", msg, map[string]any{"outcome": outcome, "review_id": res.ReviewID,
		"event": res.Event, "judge_run": res.JudgeRunID, "nudged": res.Nudged})
	if outcome == OutcomeError {
		if err == nil {
			err = errors.New("pipeline: round failed")
		}
		return res, err
	}
	return res, nil
}

// failed is done(OutcomeError) for an internal error, or stopped when ctx ended.
func (rd *round) failed(ctx context.Context, err error) (RoundResult, error) {
	if ctx.Err() != nil {
		return rd.stopped(ctx)
	}
	return rd.done(ctx, OutcomeError, err)
}

// stopped ends the round because ctx was cancelled.
func (rd *round) stopped(ctx context.Context) (RoundResult, error) {
	cause := ctx.Err()
	res, _ := rd.done(context.WithoutCancel(ctx), OutcomeStopped, fmt.Errorf("pipeline: round cancelled: %w", cause))
	return res, fmt.Errorf("pipeline: round %d of %s: %w", rd.in.Round, rd.subject, cause)
}

func (rd *round) warn(ctx context.Context, format string, args ...any) {
	msg := execx.Redact(fmt.Sprintf(format, args...))
	rd.mu.Lock()
	rd.res.Warnings = append(rd.res.Warnings, msg)
	rd.mu.Unlock()
	rd.event(ctx, "warn", "round.warning", msg, nil)
}

// event appends an audit row (never fails the round).
func (rd *round) event(ctx context.Context, level, kind, msg string, data map[string]any) {
	msg = execx.Redact(msg)
	if rd.r.Logger != nil {
		execx.LogEvent(rd.r.Logger, level, rd.subject, kind, execx.Redact(fmt.Sprintf("pipeline: %s %s: %s", rd.subject, kind, msg)))
	}
	e := store.Event{Level: level, Subject: &rd.subject, Kind: kind, Message: msg}
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			e.Data = json.RawMessage(execx.Redact(string(b)))
		}
	}
	if _, err := rd.r.Store.AppendEvent(context.WithoutCancel(ctx), e); err != nil {
		rd.logErr(ctx, err, "pipeline: event %s %s: %v", rd.subject, kind, err)
	}
}

func (rd *round) logf(format string, args ...any) { rd.logAt(slog.LevelInfo, format, args...) }

// logErr logs a line that reports err, a failure the round goes on after:
// at Warn, or at Info when err is the round's context ending
// (execx.FailLevel).
func (rd *round) logErr(ctx context.Context, err error, format string, args ...any) {
	rd.logAt(execx.FailLevel(ctx, err), format, args...)
}

// logAt logs one redacted line at level (execx.LogAt).
func (rd *round) logAt(level slog.Level, format string, args ...any) {
	if rd.r.Logger != nil {
		execx.LogAt(rd.r.Logger, level, "%s", execx.Redact(fmt.Sprintf(format, args...)))
	}
}

func (r *Runner) now() time.Time {
	if r.Clock != nil {
		return r.Clock()
	}
	return time.Now()
}

func (r *Runner) poll() time.Duration {
	if r.PollInterval > 0 {
		return r.PollInterval
	}
	return DefaultPollInterval
}

// ended is the observe pass's run-ended channel (Runner.Ended); nil, which
// never fires, without one.
func (r *Runner) ended() <-chan struct{} {
	if r.Ended == nil {
		return nil
	}
	return r.Ended()
}

// sleepUntil sleeps d, or less when wake is closed first (at once when it
// is already): nil then, as after the whole sleep; otherwise the sleep's
// own answer. A nil wake is the plain sleep.
func (r *Runner) sleepUntil(ctx context.Context, d time.Duration, wake <-chan struct{}) error {
	if wake == nil {
		return r.sleep(ctx, d)
	}
	select {
	case <-wake:
		return ctx.Err()
	default:
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-wake:
			cancel()
		case <-sctx.Done():
		}
	}()
	err := r.sleep(sctx, d)
	if err != nil && ctx.Err() == nil && sctx.Err() != nil {
		return nil // woken: only wake cancels sctx while ctx lives
	}
	return err
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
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
