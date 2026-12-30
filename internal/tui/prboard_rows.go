package tui

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// FindingsInfo is what magnum's latest posted review of a PR concluded.
type FindingsInfo struct {
	Counts          [4]int // P0..P3 findings posted
	Simplifications int    // optional simplification suggestions posted
	Fixed, Open     int    // earlier findings fixed / still open (a re-review)
	// OpenProblems is how many of Open are problems to fix before merging
	// (store.ReviewSummary.OpenProblems: P0 to P2, or all of Open when their
	// priorities are unknown): f fixes them too.
	OpenProblems int
	// OpenCounts is Open by priority, P0..P3
	// (store.ReviewSummary.OpenCounts); nil when the result gives only
	// their number.
	OpenCounts *[4]int
	Answered   int // earlier findings answered with a reason
	// Verdict is the review's decision whatever its repository lets it
	// post: blocking (request changes), non_blocking (comment) or clean
	// (approve).
	Verdict string
	Posted  string // what it was posted as: APPROVED, CHANGES_REQUESTED or COMMENTED (an event's name, APPROVE, is read alike)
	SHA     string // the reviewed head
	// Held: this review held its approval ([pipeline]
	// approve_after_full_pass): its clean verdict posted as a comment and a
	// full pass of the whole PR decides the approval. Only the review the
	// hold record names (engine.HeldReviewID) is held, never a clean comment
	// by itself (a comment-only repository posts every one so); FINDINGS
	// reads "✔ held" in place of "✔ clean".
	Held bool
}

// ShownCounts are the findings the FINDINGS cell counts by priority, P0 to
// P3, as its short form picks its worst ("✗ P1"): those the review posted
// and the earlier ones it keeps open (OpenCounts), together.
func (f FindingsInfo) ShownCounts() [4]int {
	n := f.Counts
	if f.OpenCounts != nil {
		for i, o := range f.OpenCounts {
			n[i] += o
		}
	}
	return n
}

// ShownOpen is how many earlier findings stay open that the cell counts
// without a priority ("3 open", "+3 open"): Open when OpenCounts gives none
// of them a priority, else 0 (ShownCounts has them).
func (f FindingsInfo) ShownOpen() int {
	if f.OpenCounts != nil && slices.ContainsFunc(f.OpenCounts[:], func(n int) bool { return n > 0 }) {
		return 0
	}
	return max(f.Open, 0)
}

// ShownVerdict is the cell's word for what the review concluded: blocking
// or non_blocking (its glyph's), else clean, which a review that held its
// approval says as held.
func (f FindingsInfo) ShownVerdict() string {
	switch v := findingsVerdictWord(f.Verdict); {
	case v == "clean" && f.Held:
		return "held"
	default:
		return v
	}
}

// findingsVerdictWord is the verdict a review's glyph draws: blocking,
// non_blocking, or clean for any other.
func findingsVerdictWord(v string) string {
	if v == "blocking" || v == "non_blocking" {
		return v
	}
	return "clean"
}

// CIInfo is the head commit's CI as the board shows it.
type CIInfo struct {
	// State is "passed" | "failed" | "pending" | "skipped" (every check
	// skipped: none ran) | "none" (no checks).
	State                                   string
	Total, Passed, Failed, Pending, Skipped int
	// Failing names the failed checks, "workflow / job" when the workflow is known.
	Failing []string
	// Workflows summarises the checks per GitHub Actions workflow ("" = checks outside a workflow).
	Workflows []WorkflowCI
	// Required are the repository's required checks with their state: Name
	// as GitHub or [[repo]] required_checks names it ("Completion",
	// "workflow:CI"), State "passed" | "failed" | "pending" | "skipped" |
	// "missing" (never ran on this head).
	Required []CheckState
	// RequiredSource says who requires them: "github" (the repository's
	// rulesets) or "config" ([[repo]] required_checks overrides them).
	RequiredSource string
	Stale          bool // describes an older commit than the PR's head
	// Links are the failed checks' pages, in Failing's order and named as
	// it names them; a failed check that posted no page has none. Whoever
	// posts a check sets its page: cleanCI keeps only an http or https one.
	Links []CheckLink
	// Blocked is why GitHub blocks the merge, in words ("GitHub blocks
	// the merge: Completion failed"); "" when GitHub does not, has not said
	// or said it of an older commit than the head.
	Blocked string
}

// ShownState is the state the CI column draws, folded to lower case: with
// required checks, the worst one's (failed, missing: it never ran on the
// head, skipped, pending, passed), else the head's (State: passed, failed,
// pending, skipped or none). A CI of an older commit than the head (Stale)
// keeps its required checks pending (prview.CI), and the column adds ⟳.
func (ci CIInfo) ShownState() string {
	if w, ok := ci.worstRequired(); ok {
		return normCI(w.State)
	}
	return normCI(ci.State)
}

// worstRequired is the required check the column draws: the worst first
// (ciRank); false without required checks.
func (ci CIInfo) worstRequired() (CheckState, bool) {
	if len(ci.Required) == 0 {
		return CheckState{}, false
	}
	return slices.MinFunc(ci.Required, func(a, b CheckState) int { return cmp.Compare(ciRank(a.State), ciRank(b.State)) }), true
}

// CheckLink is a check's page: Name as CIInfo.Failing names the check,
// URL its run's page.
type CheckLink struct{ Name, URL string }

// WorkflowCI is one workflow's checks on the head commit.
type WorkflowCI struct {
	Name, State                    string
	Passed, Failed, Pending, Total int
}

// CheckState is one required check and its state: Name as configured
// ("ci / *", "workflow:CI"), Label the short name the board's cell shows
// ("" = Name), Total the checks it matched on the head and Done those that
// finished (Total 0: none, or the head's are not known yet).
type CheckState struct {
	Name, Label, State string
	Done, Total        int
}

// Badge marks a PR that carries a GitHub label: Text (e.g. "🚩") shows
// before the title, Label names it on the card.
type Badge struct {
	Label, Text string
	// Color is one of red, green, yellow, blue, magenta, cyan or gray ("" =
	// the terminal's; an emoji keeps its own colors).
	Color string
}

// PRBoardRow is one pull request on the PR board. Ref is what actions
// receive; Owner, Repo and Number label the row (Ref is parsed when they
// are empty).
type PRBoardRow struct {
	Ref, Owner, Repo   string
	Number             int
	Title, Author, URL string
	// Issue is the first issue key in the title a [board] trackers template
	// knows ("PS-38553"), IssueURL its page; "" when the title names none.
	Issue, IssueURL   string
	Draft             bool
	Labels, Assignees []string
	// State is magnum's state: baseline, queued, reviewing, reviewed,
	// rereview_pending, needs_attention, paused, closed, released,
	// ineligible (the configuration skips it; the board says "skipped") or
	// ignored (magnum ignore).
	State string
	// SkipReason says why the configuration skips an ineligible PR ("bot
	// author", `author "x" is in skip_authors`, ...).
	SkipReason string
	// Manual says the PR's repository is in its watch's manual_repos, which
	// magnum reviews only when you ask: f on your own PR there leaves the
	// daemon to decide when magnum has not reviewed its head (the factory
	// answers its other reviewers without magnum's review).
	Manual bool
	// Badges are the PR's labels that [board] badges marks, in its order.
	Badges  []Badge
	GHState string // GitHub's state: OPEN, CLOSED, MERGED
	// ActivityAt is the PR's last activity, which the UPDATED column, the
	// updated sort and the card show: a push, a comment, a review, a label,
	// a review request, a draft change, a rename, a description edit, a base
	// change, a close, reopen or merge; GitHubUpdatedAt until magnum read it.
	ActivityAt time.Time
	// GitHubUpdatedAt is GitHub's updatedAt, which also moves for what a
	// reviewer never sees (a project field, a resolved thread); tui --json
	// only.
	GitHubUpdatedAt time.Time
	// ChangedAt is magnum's last write of the PR's row (store.BoardRow's),
	// for tui --json only: a later write (a colleague's comment) moves it,
	// so it is never the start of a wait (ReviewNeeds takes AttentionSince
	// and StalemateSince, and a wait whose start is unknown has none).
	ChangedAt time.Time
	// AttentionSince is when magnum raised the PR's attention it is in
	// (store.BoardRow's), StalemateSince when magnum first flagged the
	// threads where it stopped arguing (engine.Stalemate.Since): what waits
	// on you of them waits since then; zero when unknown.
	AttentionSince, StalemateSince time.Time
	HeadSHA                        string
	LastReview                     *ReviewInfo // the latest review magnum knows of; nil when none
	// Replies counts the replies on magnum's review its judge has not
	// re-decided yet: LAST REVIEW shows "↩N" and r re-decides them now (the
	// judge alone) while the head is the reviewed one.
	Replies int
	// Stalemate are the URLs of the threads where magnum stopped arguing
	// after two rebuttals, which wait for the operator: the title cell
	// carries the attention mark and the card's NEEDS YOU says what to do.
	// Empty when magnum argues in none (or the operator has acted).
	Stalemate []string
	// Findings is what magnum's latest posted review concluded (its findings
	// by priority, simplifications and verdict), also where it could only
	// comment; nil when magnum has not reviewed the PR.
	Findings *FindingsInfo
	// CI is the head commit's checks; nil when unknown.
	CI          *CIInfo
	Reviewers   []ReviewerInfo // everyone who reviewed or was asked to
	SinceReview *ReviewDelta   // what changed since the last review; nil when unknown
	Slot        string         // folder of the review slot holding the PR, if any
	// SlotHold is the hold a slot guard persisted on that slot (slots.hold_reason:
	// head_drift, unpushed_commits, dirty_worktree, ...); "" when the PR holds no
	// slot or the slot holds nothing. u acknowledges a head_drift or
	// unpushed_commits hold, and x says so instead of skipping the slot.
	SlotHold string
	Pinned   bool
	// Starred: the operator starred the PR (`magnum star`, the board's *;
	// store.KVPRStar), so it leads its section, the open PRs or the
	// recently closed ones, whatever the sort; StarredAt is when (zero when
	// the record does not say). The title's first tag marks it.
	Starred   bool
	StarredAt time.Time
	Muted     bool
	Notes     bool // the repository has reviewer notes (magnum notes)
	// Panes is the backend of the destination its watch runs its review
	// panes on when that is not the daemon's binding ([[watch]] panes:
	// "rex", "herdr-core", "herdr"); "" on the daemon's binding. The title
	// tags an open PR with it.
	Panes          string
	NextEligibleAt time.Time // earliest next automatic review; zero when not scheduled
	// LastError is the one-line explanation of the PR's stored error (for a
	// PR in needs_attention, why it needs you); ErrorFix the next step and
	// ErrorDetail the end of the failing command's output.
	LastError   string
	ErrorFix    string
	ErrorDetail []string
	// AttentionSum is a digest of the PR's stored error as the engine wrote
	// it (its last_error, which LastError explains; "" for none), or, where
	// the PR's row holds no attention, of KeptAttention; never drawn: the
	// board's d sends it as the attention you saw, so `magnum fix --done`
	// lifts no attention that changed since the row was read.
	AttentionSum string
	// KeptAttention is the attention the factory's fix loop of the PR kept
	// for you itself, which magnum's row of it does not hold (an ineligible
	// PR of a manual repository: factoryread.FixLoop.KeptAttention), in the
	// words magnum would store; "" for none. d lifts it at the factory, and
	// its question names it.
	KeptAttention string
	// AttentionKind is why the engine parked a PR in needs_attention, the
	// reason kind it recorded (attention.Kind*: failed, overloaded, blocked,
	// needs_attention, identity_error, identity_leak, fix; inferred from the
	// stored error for older rows); the attention pill names it in a word
	// ("attention · failed"). "" for a PR that does not need attention.
	AttentionKind string
	RoundsToday   int
	LastRound     *RoundTimings // the stages of the last review round; nil when none ran
	// RoundWhy says which roles the last round ran and why; nil when unknown.
	RoundWhy *RoundWhy
	// Progress is the round in flight: its start and its roles, which the
	// state cell turns into the stage and the time ("simplify · 17m") and
	// the card into a timeline; nil when no round runs or it is unknown.
	Progress *RoundProgress
	// Spend is the agent time the PR's runs took over the last 7 days and
	// how many rounds they ran in; nil when none ran.
	Spend *SpendInfo

	// Wait and WaitDetail say why a PR waiting for a round has none yet (the
	// daemon's account): the compact form the state cell shows ("re-review
	// · quiet → 14:09") and the sentence with the command that lifts it,
	// which the card shows. "" when the PR does not wait or no daemon said.
	// WaitNarrow is Wait for a narrow state cell (a retry without its cause:
	// "re-review · retry 2/3 → 22:57"); "" when it has no narrower form.
	Wait, WaitDetail, WaitNarrow string
	// PinWait: the round the PR waits for waits on its pinned slot
	// (engine.WaitPinned), pinned by PinnedBy ("magnum open"; "" when
	// unknown); the card says who pinned it and that u unpins it.
	PinWait  bool
	PinnedBy string
	// HeldUntil is when the hold `magnum open` set on the PR ends
	// (engine.OpenHold.End): its pin is that hold, which ends by itself, so
	// the state cell says "held → 03:21" where nothing else waits there, the
	// card "held by open until 03:21" and the title line counts it held, not
	// pinned. Zero for a lasting pin, or no pin.
	HeldUntil time.Time
	// OpenRestores: o restores the PR in a slot (the role it opens has no
	// live pane and its session is parked, or its session is gone and
	// another role's parked one stands in for it), so o asks first, saying for how
	// long the restore holds the PR: OpenHold, [daemon] open_hold (0: until
	// `magnum unpin`).
	OpenRestores bool
	OpenHold     time.Duration
	// DeltaCheck: the round the PR waits for is a delta check (the judge
	// alone on a small delta); the state cell says so, as it does for a
	// round in flight whose RoundWhy is one.
	DeltaCheck bool
	// SnoozedUntil is when the PR's snooze ends (`magnum snooze`, z): no
	// automatic round starts before; SnoozedAt is when it was set and
	// SnoozedBy who set it ("magnum snooze", "the board"). Zero while the
	// PR is not snoozed. The state cell says "snoozed → 18:00" when nothing
	// else waits there, the card says all three, and z lifts it.
	SnoozedUntil, SnoozedAt time.Time
	SnoozedBy               string
	// CodexFlag is the PR's Codex flag in one cell ("Codex flagged · never
	// reviewed again", engine.CodexFlag.Short): its provider refused a round
	// as a possible cybersecurity risk, so magnum never reviews it again,
	// and the review keys refuse. CodexFlagSentence is the card's account
	// of it, with the command that lifts it. "" while the PR is not flagged,
	// and for one that a fallback judge of another kind reviews: that row
	// is one like any other, and JudgeNote ("Claude reviews this one",
	// engine.CodexFlag.JudgeNote) says so on the card and in the question
	// before a review.
	CodexFlag, CodexFlagSentence, JudgeNote string
	// MuteReason is why the PR was muted (the latest `magnum mute`'s
	// reason), for the card; "" when it was muted without one or is not.
	MuteReason string
	// Fixing is the PR's fix loop while its fixer works, as the state cell
	// shows it ("fixing 1/3 · claude-fix", engine.FixState.Short; the
	// factory's loop also says "fixing 1/3 · local review" and "fixing 1/3
	// · pushing"), and "fixing · claude-fix" while the fixer's pane works
	// with no loop at work (a prompt of yours, after a loop ended needing
	// you: the row keeps its state and its attention, and K has no loop to
	// stop); "" when no fixer works on it (a loop waiting for its re-review
	// shows the PR's state). FixLoop: the PR has a fix loop in
	// either phase, the fixer at work or the loop waiting for its re-review
	// or next cycle: K aborts it, although the PR may be reviewed. FixOff:
	// the PR was switched out of autofix (`magnum fix --off`); its tags and
	// the card say "fix off". The board's source fills them from whoever
	// fixes the PR, magnum's loop row (engine.KVPRFix) or the factory's
	// loop of a PR it fixes; the screen does not know which.
	Fixing  string
	FixLoop bool
	// FixHeld is when the fix that waits in line for the PR starts: magnum's
	// held fix (engine.HeldFixStarts: "after the restart") or the factory's
	// first cycle of its loop in line (factoryread.FixLoop.Starts); "" when
	// none waits. Its fixer takes the PR's attention or stalemate then, so
	// they wait on it and not on you (ReviewNeeds).
	FixHeld string
	// Fixer is the login the PR's fixer pushes and replies as (its watch's
	// fix role's identity, or the factory's fixer's for a PR the factory
	// fixes: a fixer App's bot, or yours), which f's question names; ""
	// when the config does not say.
	Fixer  string
	FixOff bool
	// FixOffBy says who switched it out of autofix, since when, and how that
	// ends by itself when an agent's session did: the card's line under its
	// "fix off"; "" when the source does not say.
	FixOffBy string
	// FixUnread says, in words, that the PR's fix loop cannot be read (the
	// factory's registry of a PR it fixes, or its record of the loop), so
	// the fields above say nothing of it; the card shows it, and K asks to
	// stop it, as `magnum abort` reaches the factory's stop of such a loop.
	// "" when it reads.
	FixUnread string
	// HeldMerge is the held-merge.diff (absolute) of the merge of the
	// parent held for your y on the PR (magnum's, or the factory's for a PR
	// it fixes: fixwork.HeldMerge), which e opens in the pager and P's
	// question pushes; "" for none.
	HeldMerge string
	// HeldReview is the scope verdict of the strict review magnum holds
	// for you on the PR (split, redo or decision: engine.ScopeHold), and
	// HeldReviewHead the head it reviews, which P's question names and
	// binds; "" for none. P posts it, T edits it with its judge.
	HeldReview, HeldReviewHead string
	// Whiteboard is the PR's whiteboard, the Whiteboard session that holds
	// it and the head it describes (engine.KVPRWhiteboard, written after a
	// review or by `magnum whiteboard`); nil when the PR has none. The card
	// says "whiteboard <head>" among the PR's flags, and w opens it in
	// Whiteboard Desktop.
	Whiteboard *PRWhiteboard
	// Note is a one-line remark about the last review shown under LAST REVIEW
	// on the card (e.g. "comment-only push skipped (a7b3f8c → 602da9d)").
	Note string
	// ProjectNote says that the agents of the PR's head ran without the
	// PR's changes to the checkout's own agent config (e.g. the PR changes
	// .codex/, so Codex ran with the checkout untrusted) or, for a record of
	// residue (agents.ProjectNote.Residue), without the checkout's files
	// there that the PR's commits do not change; the card shows it under
	// LAST REVIEW. "" = nothing to say.
	ProjectNote string

	// RequestedToMe is the latest review request that asked one of the self
	// logins; LastRequest the latest one whoever it asked; Requests the
	// latest request to each reviewer, newest first. Nil or empty when the
	// registry knows none (only the newest ten requests of a PR are kept).
	RequestedToMe, LastRequest *RequestInfo
	Requests                   []RequestInfo

	// ClosedAt is when GitHub merged the PR, else closed it; zero while it
	// is open. Recent marks a PR GitHub merged or closed within [board]
	// recent_closed: the board lists it in a section after the open PRs.
	ClosedAt time.Time
	Recent   bool
	// ReleaseAfter is when the close grace of a PR GitHub merged or closed
	// ends and the daemon releases its slot; zero when there is none.
	ReleaseAfter time.Time
	// MergedUnreviewed: GitHub merged the PR before magnum reviewed its last
	// push (store.IsMergedUnreviewed); LastReview.CommitSHA is the commit
	// magnum reviewed last, if any.
	MergedUnreviewed bool
	// FlagDismissed: the PR is muted without being flagged though it would
	// be flagged unmuted (store.IsFlagDismissed): a mute dismissed the
	// merged-unreviewed flag, and M restores it.
	FlagDismissed bool
	// NeedsMe: magnum approved the PR's head, but GitHub, which never counts
	// a GitHub App's approval, still blocks it on the operator
	// (store.NeedsMe): NeedsMeApprove while it requires an approval that
	// counts, NeedsMeLift while the operator's own changes request is the
	// only one blocking it; "" otherwise. The state cell says "✔ needs you"
	// or "✔ lift your ✗" and the updated sort lists it first.
	NeedsMe string
	// NeedsMeReason: magnum's clean review of the head is a comment because
	// the approval's gates refused the approval its identity would have
	// posted, in the list's words ("approve by hand: the PR changes its own
	// workflows or actions", store.NeedsMeWords); "" otherwise. The card says
	// it when no line about the approval as the operator does.
	NeedsMeReason string
	// ReviewDecision is GitHub's reviewDecision: APPROVED,
	// CHANGES_REQUESTED or REVIEW_REQUIRED; "" when the base branch requires
	// no review or magnum has not read it yet. tui --json only.
	ReviewDecision string
	// AutoApproved is the approval magnum posted as the operator that
	// stands on the PR ([[watch]] auto_approve); nil when none. The state
	// cell says "✔ auto" and D withdraws it.
	AutoApproved *AutoApproval
	// AutoStopped is why magnum no longer approves the PR as the operator
	// (they dismissed one of its approvals, reviewed the PR by hand or ran
	// magnum unapprove); "" when it may. The card says so.
	AutoStopped string
	// AutoRefused is why magnum does not approve the PR as the operator
	// although its review of the head left nothing to fix
	// (engine.AutoApproveRefused: an author auto_approve_skip_authors
	// lists or auto_approve_authors leaves out, a reviewer's missing report,
	// a PR its watch would not review on its own, a change to the review
	// agents' instructions, the head's checks); "" otherwise. The card says
	// so ("auto-approval: off for this author (auto_approve_skip_authors)"
	// or "(not in auto_approve_authors)" for the first).
	AutoRefused string
	// ApproveAs is whom A approves a NeedsMe row as: the watch's
	// auto_approve_as, the operator's own account, whose approval GitHub
	// counts. nil on a row that does not need the operator, or whose watch
	// names none: A then refuses (only an approval by hand counts) and the
	// card says so.
	ApproveAs *ApproveAs
	// Open is autofix = "open"'s verdict on your own open PR (the engine's
	// pr.<id>.open); nil on another's PR and on one without a verdict. The
	// title's tags mark the row with its merge line's word ("merge: yes",
	// "merge: your call": PROpen.Short) and the card says the line
	// ("merge: not yet · ...": PROpen.Line).
	Open *PROpen
	// Stagings is where the PR stands on its repository's staging envs, in
	// the config's order, as the daemon last told it (engine.KVPRStaging,
	// unknown once it is stale or of another head): the STAGE column's
	// glyphs and the card's STAGINGS block. nil for a repository without
	// staging envs and for a PR that is not open.
	Stagings []StagingInfo
	// StagingDeploys are the staging deploys of the PR magnum runs, or ran
	// in the last day, live ones first, each as its newest event left it
	// (engine.StagingDeployRecord): the card's lines under each env.
	StagingDeploys []StagingDeploy
	// DeployFirst is staging's line for an open PR whose head changes a
	// migration that no env of Stagings holds or may hold: "deploy to a
	// staging before the merge (it changes db/migrate/...)"
	// (staging.DeployBeforeMergeWords of engine.StagingFirst over the
	// head's file list); "" otherwise, for a PR that can never deploy to a
	// staging (engine.StagingNeverDeploys: a fork's), and while a deploy of
	// the head is on its way (Deploying: E would say it is already
	// deploying; one that needs you keeps the line), unless magnum's own
	// deploy left another env to you: the line then says why
	// (engine.StagingAutoLeftWords), and E stays the move there. The card
	// says it: in yellow where the deploy is your next step (DeployNeedsYou),
	// else dimmed; the ready view leaves the PR out.
	DeployFirst string
	// Deploying says a deploy of the head is on its way: one in
	// StagingDeploys is live, or magnum deploys the head by itself (an env
	// of Stagings reads Auto "deploys", which the review daemon marks in
	// the same tick that finds the head settled, before it plans). An idle
	// verdict then reads "deploying", a wait on others, unless DeployFirst
	// still asks E for an env magnum left to you; the ready view leaves
	// the PR out.
	Deploying bool
	// Retrying says Deploying is only magnum's own deploy waiting to try
	// again after a failed try (an env of Stagings reads Auto "retry", no
	// deploy of the head runs and no plan is on its way:
	// engine.StagingAutoWaiting): the verdict then reads "retrying", and
	// the env's line says when and which try.
	Retrying bool
	// StagingUnread is staging's line of an open PR whose deploy before
	// the merge DeployFirst does not ask only because magnum cannot read
	// the stagings yet (engine.StagingUnread: "it changes db/migrate/a.rb;
	// magnum cannot read the stagings yet (the head moved since the last
	// read), so it cannot tell whether the migration ran on one"), only
	// while the PR is at its merge step (AtMergeStep), as the factory says
	// it on a wait at the merge alone; "" for any other, and where
	// DeployFirst is left out. The card says it dimmed.
	StagingUnread string
}

// DeployNeedsYou reports whether r's staging deploy before the merge is
// the operator's next step: their own PR at its merge step (AtMergeStep:
// approved, or a base that requires no review, whatever the merge judge
// says, since the desk's rule 8 comes before its rules 9 and 10) while the
// board's read says the deploy comes first (DeployFirst), as the factory
// screen puts it on its wait at the merge. Its tag and verdict line then
// say it needs you. Never on another's PR, whose merge is its author's: a
// NeedsMe there stays about the approval; nor while anything the verdict
// names comes first (needs_you, waits).
func (r PRBoardRow) DeployNeedsYou() bool {
	return r.DeployFirst != "" && r.AtMergeStep()
}

// AtMergeStep reports whether r is the operator's own PR at its merge
// step: a fresh idle verdict whose review gate allows the merge
// (PROpen.Approved), whether or not the merge judge leaves the merge to
// them (MergeIsYours).
func (r PRBoardRow) AtMergeStep() bool {
	o := r.Open
	return o != nil && !o.Stale && o.Verdict == "idle" && (o.Approved || o.Merge)
}

// MergeIsYours reports whether the merge is the operator's next move on r:
// their own PR whose fresh verdict is idle with the merge theirs
// (PROpen.Merge), the board's twin of the factory's wait on your merge.
func (r PRBoardRow) MergeIsYours() bool {
	o := r.Open
	return o != nil && !o.Stale && o.Verdict == "idle" && o.Merge
}

// StagingByAuto is staging.ByAuto, StagingDeploy.By of a deploy the review
// daemon started by itself (the screens say "by magnum").
const StagingByAuto = "auto"

// StagingDeploy is a staging deploy of a PR on one env: its effect, the
// step and phase of its last event, its state (queued, running, done,
// failed, cancelled, needs you), why it ended, that event's words, ci.yml's
// run on its merge, when the event came, whether it still runs, and
// whether it is a done that no deployment confirms (pushed, not
// confirmed: engine.StagingDeployRecord.Unconfirmed), and the PR head it
// deploys (which StagingDeploysFolded compares).
type StagingDeploy struct {
	Effect, Env, Head, Step, Phase, State, Why, Text, RunURL string
	// By is who started it (staging's By: cli, liaison, factory, or
	// StagingByAuto, the review daemon's own decision); "" when not known.
	By string
	// Resolver is what the resolver's job does for the live deploy's
	// conflict ("try 1: the agent resolves ... pane w3:p1 ..."); "" when
	// none works on it.
	Resolver          string
	At                time.Time
	Live, Unconfirmed bool
}

// StagingInfo is where a PR stands on one staging env.
type StagingInfo struct {
	Env string
	// State is latest (live: the env's newest deployment holds the PR's
	// head), pushed, outdated (an older commit of the PR is there), none or
	// unknown; Detail says why a pushed one is not live yet: ci_running,
	// ci_failed_ours, ci_failed_not_ours, ci_runner_lost, waiting_jenkins or
	// not_confirmed.
	State, Detail string
	// InTip is the PR's commit the env's branch holds: the head, or an
	// older one Behind commits before it.
	InTip  string
	Behind int
	// PushedAt is when the merge that brought InTip in was made,
	// DeployedAt (live only) when the deployment that holds it was.
	PushedAt, DeployedAt time.Time
	RunURL               string // ci.yml's run on that merge
	Why                  string // why it is unknown, or what could not be told
	// ReadAt is when the env was last read well (engine.StagingEnv.ReadAt):
	// the card draws a stale read's age from it at paint time
	// (waits.ShownWhy); zero for a record of an older build.
	ReadAt time.Time
	// Auto is what magnum's own deploy does with the head here
	// (engine.StagingEnv.Auto): "deploys" (it deploys the head by itself),
	// "waits" (it waits at this head, AutoWhy saying why, and decides
	// again when that ends), "left" (it leaves the env to you at this
	// head, AutoWhy saying why), "off" ([staging] auto_deploy = false),
	// "held" (a drain or a pause), "retry" (a try failed; it tries again),
	// "first" (the PR goes to the first env alone, AutoWhy naming it) or
	// "master_ci" (the default branch's CI runs); "" for none.
	// StagingAutoWords says it.
	Auto, AutoWhy string
	// Ran is staging's words for an outdated env that ran the head's
	// migrations at the older commit it holds (staging.RanWords: "holds
	// 5e6f7a8, one commit behind; both migrations ran here"), which
	// satisfies the deploy before the merge; "" for any other. The card's
	// STAGINGS line says them in place of the commit and how far behind.
	Ran string
}

// StagingAutoWords say what magnum's own deploy does with the head on s's
// env (StagingInfo.Auto), for the card and `magnum staging`: "magnum
// deploys the head here by itself", "magnum's own deploy waits: <why>",
// "magnum leaves it to you: <why>", and for off, held, a retry, the first
// env and the default branch's CI the factory card's own words
// (waits.AutoWords: a retry says when and which try, once); "" for none.
func StagingAutoWords(s StagingInfo) string {
	switch s.Auto {
	case "deploys":
		return "magnum deploys the head here by itself"
	case "waits":
		return strings.TrimSuffix("magnum's own deploy waits: "+s.AutoWhy, ": ")
	case "left":
		return strings.TrimSuffix("magnum leaves it to you: "+s.AutoWhy, ": ")
	}
	return waits.AutoWords(s.Auto, s.AutoWhy)
}

// PROpen is autofix = "open"'s verdict on your own PR as the board shows
// it: fixing, waits, needs_you, idle, unknown or off, why in magnum's plain
// words (never the PR's text), the head magnum decided at, and whether it
// is stale (magnum's last tick long ago, another head, a PR row changed
// since): magnum is then looking at the PR, never idle.
type PROpen struct {
	Verdict, Why, Head string
	Stale              bool
	// Merge: the verdict is idle and leaves the merge to you
	// (engine.OpenMergeIsYours over the PR's review gate, approved or a base
	// that requires no review, and the merge judge's verdict). Approved: the
	// verdict is idle and the review gate allows the merge, whatever the
	// judge says (engine.OpenApproved): the merge step, where a staging
	// deploy comes first.
	Merge, Approved bool
	// Since is since when the verdict has said the same (OpenVerdict.Since,
	// else its At): what waits on you of the PR waits since then (ReviewNeeds).
	Since time.Time
	// Line and Short are the PR's merge line (waits.MergeLineOf over
	// engine.MergeLineFacts: the answer to "can I merge?" its status comment
	// leads with on GitHub), read at the board's refresh: Line its long
	// local form ("merge: not yet · waits for you: decide \"...\" · 5 optional
	// left"), which the card shows, and Short the board's word ("yes",
	// "review", "fixing 2/5", "your call", "cap 5/5", "blocking", "CI red",
	// "approval", "2 threads", "looking"; waits.MergeLine.Short, at most
	// waits.MergeShortMax cells), which the row's tag says. "" from a
	// source that reads none: the tag then says "looking". The card says
	// Verdict and Why under the line where the look waits, fixes, is off
	// or needs you (LookLine).
	Line, Short string
}

// mergeWord is the word r's merge tag says (PROpen.Short); "looking" from
// a source that read no merge line.
func (o PROpen) mergeWord() string { return cmp.Or(o.Short, "looking") }

// LookLine is the line under the merge line, on the board's card and in
// `magnum status <pr>`: the look's own word and reason (Verdict and Why,
// the words `magnum prs --json` has in open.why), which the merge line does
// not repeat. needsYou marks a verdict that needs you, whose reason may be
// no part of the merge (a thread of a person, a stalemate): the card draws
// it yellow. The others are a look that waits ("waits: ...": why it does
// not start a fix yet), that fixes ("fixing: ...": what the fixer works on)
// or that is off ("off: ...": why automatic fixes are off for the PR). ""
// for an idle look and one that could not tell, which the merge line says
// in full, for a stale verdict (its reason is of another state of the PR)
// and for a look that gave no reason.
func (o PROpen) LookLine() (line string, needsYou bool) {
	why := oneLine(o.Why)
	if o.Stale || why == "" {
		return "", false
	}
	switch o.Verdict {
	case "needs_you":
		return "needs you: " + why, true
	case "waits", "fixing", "off":
		return o.Verdict + ": " + why, false
	}
	return "", false
}

// ApproveAs is the operator's own account A approves a row that needs them
// as: the identity the approval names, its login (the question names it),
// and why the daemon would refuse the approval now, "" when it would not
// (engine.OperatorApprovalRefusal).
type ApproveAs struct {
	Identity, Login, Refusal string
}

// AutoApproval is an approval magnum posted as the operator: GitHub's
// review, the head it approved and when.
type AutoApproval struct {
	ReviewID int64
	Head     string
	URL      string
	At       time.Time
}

// PRWhiteboard is a PR's whiteboard as the board knows it: the Whiteboard
// session that holds it, which w opens, and the head it describes
// (engine.WhiteboardRecord).
type PRWhiteboard struct {
	Session string
	Head    string
}

// PRBoardRow.NeedsMe values (store.NeedsMe's).
const (
	NeedsMeApprove = "approve"
	NeedsMeLift    = "lift"
)

// RequestInfo is a review request: who was asked, by whom and when.
type RequestInfo struct {
	To   string // the reviewer: a login (a bot's keeps "[bot]") or "team:<slug>"
	By   string // who asked; "" when unknown (a deleted account)
	At   time.Time
	Mine bool // To is one of the self logins
}

// ReviewInfo is the latest review on a PR.
type ReviewInfo struct {
	Login, Event string // Event: APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED (any case)
	SubmittedAt  time.Time
	CommitSHA    string
	Stale        bool // the head moved since
	Mine         bool // Login is one of the self logins
}

// ReviewerInfo is one reviewer's latest verdict on a PR.
type ReviewerInfo struct {
	Login       string
	Verdict     string // approved | changes_requested | commented | dismissed | pending
	SubmittedAt time.Time
	CommitSHA   string
	Stale       bool // the head moved since the verdict
	Requested   bool // a review is requested from them
	Mine        bool
}

// ReviewDelta is what changed on a PR since Base: "reviewed" (the last
// reviewed head) or "base branch" (no review yet: the whole PR).
type ReviewDelta struct {
	Base                                 string
	BaseSHA                              string
	Commits, Files, Additions, Deletions int
	Truncated                            bool // the counts are lower bounds
	// MergedBase is the base branch the commits since merged in (or were
	// rebased onto) when the counts leave its changes out (the PR's own);
	// Raw: they merged it, but the counts include its changes (the PR's
	// own diff could not be compared in full). RawBase names it then.
	MergedBase, RawBase string
}

// PRSort orders the board.
type PRSort string

// The board's sorts, in the order s cycles through them.
const (
	SortUpdated          PRSort = "updated"           // newest update first
	SortLastReview       PRSort = "last-review"       // latest review first
	SortReviewerActivity PRSort = "reviewer-activity" // latest verdict by anyone first
	SortRequested        PRSort = "requested"         // latest review request first
	SortChanges          PRSort = "changes"           // most lines changed since the review first
	SortState            PRSort = "state"             // most urgent state first
)

var prSortOrder = []PRSort{SortUpdated, SortLastReview, SortReviewerActivity, SortRequested, SortChanges, SortState}

// PRSorts lists the sorts in the order the s key cycles through them.
func PRSorts() []PRSort { return slices.Clone(prSortOrder) }

// ParsePRSort reads a sort name such as "updated" or "last-review" (case,
// "_" and spaces do not matter); empty means SortUpdated.
func ParsePRSort(s string) (PRSort, error) {
	n := strings.ToLower(strings.TrimSpace(s))
	n = strings.NewReplacer("_", "-", " ", "-").Replace(n)
	if n == "" {
		return SortUpdated, nil
	}
	for _, v := range prSortOrder {
		if string(v) == n {
			return v, nil
		}
	}
	names := make([]string, len(prSortOrder))
	for i, v := range prSortOrder {
		names[i] = string(v)
	}
	return "", fmt.Errorf("unknown sort %q (want %s)", s, strings.Join(names, ", "))
}

func (s PRSort) valid() bool { return slices.Contains(prSortOrder, s) }

// label names the sort in the title bar.
func (s PRSort) label() string { return strings.ReplaceAll(string(s), "-", " ") }

func (s PRSort) next() PRSort {
	i := slices.Index(prSortOrder, s)
	return prSortOrder[(i+1)%len(prSortOrder)]
}

// PRBoardSource supplies the board's rows; Rows is called once per
// refresh, never concurrently with itself.
type PRBoardSource interface {
	Rows(ctx context.Context) ([]PRBoardRow, error)
}

// PRBoardSourceFunc adapts a function to PRBoardSource.
type PRBoardSourceFunc func(ctx context.Context) ([]PRBoardRow, error)

// Rows calls f.
func (f PRBoardSourceFunc) Rows(ctx context.Context) ([]PRBoardRow, error) { return f(ctx) }

// SortPRBoard returns a copy of rows in the given order; desc puts the
// largest key first (newest update, latest review, most recent verdict,
// newest request, most lines changed, most urgent state). Rows lacking the
// key (never reviewed, no request, no delta) come last either way; ties put
// the newest update first, then order by ref. An unknown sort means
// SortUpdated. The recently closed rows (Recent) come after all the others,
// newest closed first, whatever the sort: they are the board's own section.
// In each section the starred rows come first, newest update first (then by
// ref), whatever the sort and its direction: the operator starred them to
// keep them in sight. The updated sort, the board's default, lists the
// unstarred PRs that need the operator's approval (NeedsMe) first, either
// way, each part in its order.
func SortPRBoard(rows []PRBoardRow, by PRSort, desc bool) []PRBoardRow {
	out := slices.Clone(rows)
	key := prSortKey(by)
	needsFirst := by == SortUpdated || !by.valid()
	slices.SortStableFunc(out, func(a, b PRBoardRow) int {
		switch {
		case a.Recent != b.Recent:
			if b.Recent {
				return -1
			}
			return 1
		case a.Starred != b.Starred:
			if a.Starred {
				return -1
			}
			return 1
		case a.Starred:
			if c := b.ActivityAt.Compare(a.ActivityAt); c != 0 {
				return c
			}
			return cmp.Compare(prRef(a), prRef(b))
		case a.Recent:
			if c := b.ClosedAt.Compare(a.ClosedAt); c != 0 {
				return c
			}
			return cmp.Compare(prRef(a), prRef(b))
		case needsFirst && (a.NeedsMe != "") != (b.NeedsMe != ""):
			if a.NeedsMe != "" {
				return -1
			}
			return 1
		}
		va, oka := key(a)
		vb, okb := key(b)
		switch {
		case oka != okb:
			if oka {
				return -1
			}
			return 1
		case oka && va != vb:
			if desc {
				return cmp.Compare(vb, va)
			}
			return cmp.Compare(va, vb)
		}
		if c := b.ActivityAt.Compare(a.ActivityAt); c != 0 {
			return c
		}
		return cmp.Compare(prRef(a), prRef(b))
	})
	return out
}

// prSortKey is the value a sort compares; false when the row lacks it.
func prSortKey(by PRSort) func(PRBoardRow) (int64, bool) {
	at := func(t time.Time) (int64, bool) { return t.UnixNano(), !t.IsZero() }
	switch by {
	case SortLastReview:
		return func(r PRBoardRow) (int64, bool) {
			if r.LastReview == nil {
				return 0, false
			}
			return at(r.LastReview.SubmittedAt)
		}
	case SortReviewerActivity:
		return func(r PRBoardRow) (int64, bool) { return at(latestVerdict(r)) }
	case SortRequested:
		return func(r PRBoardRow) (int64, bool) {
			q, ok := shownRequest(r)
			if !ok {
				return 0, false
			}
			return at(q.At)
		}
	case SortChanges:
		return func(r PRBoardRow) (int64, bool) {
			d := r.SinceReview
			if d == nil {
				return 0, false
			}
			return int64(d.Additions+d.Deletions)*1_000_000 + int64(min(d.Commits, 999_999)), true
		}
	case SortState:
		return func(r PRBoardRow) (int64, bool) { return int64(stateUrgency(r.State)), true }
	}
	return func(r PRBoardRow) (int64, bool) { return at(r.ActivityAt) }
}

// shownRequest is the review request the REQUESTED column shows and the
// requested sort orders by: the latest to me, else the latest of all;
// false when the PR has none (or none with a time).
func shownRequest(r PRBoardRow) (RequestInfo, bool) {
	for _, q := range []*RequestInfo{r.RequestedToMe, r.LastRequest} {
		if q != nil && !q.At.IsZero() {
			return *q, true
		}
	}
	return RequestInfo{}, false
}

// latestVerdict is when anyone last reviewed the PR.
func latestVerdict(r PRBoardRow) time.Time {
	var t time.Time
	if r.LastReview != nil {
		t = r.LastReview.SubmittedAt
	}
	for _, v := range r.Reviewers {
		if v.SubmittedAt.After(t) {
			t = v.SubmittedAt
		}
	}
	return t
}

// prStateOrder lists magnum's states from the most urgent; the summary
// line counts them in this order.
var prStateOrder = []string{
	"needs_attention", "paused", "reviewing", "rereview_pending", "queued",
	"reviewed", "baseline", "ineligible", "ignored", "closed", "released",
}

// stateUrgency ranks a state: higher is more urgent, unknown is 0.
func stateUrgency(state string) int {
	if i := slices.Index(prStateOrder, normState(state)); i >= 0 {
		return len(prStateOrder) - i
	}
	return 0
}

func normState(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "-", "_")
}

// prRefParts names the row's PR, from its fields or else its Ref or URL.
func prRefParts(r PRBoardRow) (owner, repo string, number int) {
	owner, repo, number = r.Owner, r.Repo, r.Number
	if repo != "" && number > 0 {
		return owner, repo, number
	}
	for _, s := range []string{r.Ref, r.URL} {
		if p, ok := parsePickRef(s); ok {
			if owner == "" {
				owner = p.owner
			}
			if repo == "" {
				repo = p.repo
			}
			if number <= 0 {
				number = p.number
			}
		}
	}
	return owner, repo, number
}

// prRef is what actions receive: Ref, else owner/repo#N built from the
// fields.
func prRef(r PRBoardRow) string {
	if ref := strings.TrimSpace(r.Ref); ref != "" {
		return ref
	}
	owner, repo, n := prRefParts(r)
	switch {
	case owner != "" && repo != "":
		return fmt.Sprintf("%s/%s#%d", owner, repo, n)
	case repo != "":
		return fmt.Sprintf("%s#%d", repo, n)
	case n > 0:
		return fmt.Sprintf("#%d", n)
	}
	return ""
}

// prURL is the PR's web page: URL, else github.com's page when the owner
// and repository are known.
func prURL(r PRBoardRow) string {
	if r.URL != "" {
		return r.URL
	}
	if owner, repo, n := prRefParts(r); owner != "" && repo != "" && n > 0 {
		return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, n)
	}
	return ""
}

// inRepo reports whether the row belongs to repo ("name" or "owner/name").
func inRepo(r PRBoardRow, repo string) bool {
	if strings.TrimSpace(repo) == "" {
		return true
	}
	owner, name, _ := prRefParts(r)
	return repoInScope(owner, name, repo)
}

// isOpen reports whether the PR is still open on GitHub (an unknown
// GitHub state counts as open unless magnum closed or released it).
func isOpen(r PRBoardRow) bool {
	switch strings.ToUpper(strings.TrimSpace(r.GHState)) {
	case "", "OPEN":
		s := normState(r.State)
		return s != "closed" && s != "released"
	}
	return false
}

// mergedOnGitHub reports whether GitHub merged the PR.
func mergedOnGitHub(r PRBoardRow) bool {
	return strings.EqualFold(strings.TrimSpace(r.GHState), "MERGED")
}

// closedUnmerged reports whether GitHub closed the PR without merging it:
// there is nothing to review.
func closedUnmerged(r PRBoardRow) bool {
	return strings.EqualFold(strings.TrimSpace(r.GHState), "CLOSED")
}

// postMergeRound reports whether a post-merge review of the merged PR waits
// or runs: its state is a round's, not the closed or released of a PR magnum
// is done with.
func postMergeRound(r PRBoardRow) bool {
	if !mergedOnGitHub(r) {
		return false
	}
	switch normState(r.State) {
	case "queued", "rereview_pending", "claiming", "reviewing", "verifying", "paused":
		return true
	}
	return false
}

// shortLogin is a login without "@" and "[bot]" ("talkable[bot]" →
// "talkable"); the narrow columns mark a bot's (prbPainter.loginText).
func shortLogin(s string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "@"), "[bot]")
}

// fuzzyContains reports whether term's runes appear in s in order and
// close together: the tightest such run may be at most about twice as
// long as term, so "rfrlwdgt" finds "referral widget" but "frank" does
// not find "Referral analytics: add the campaign breakdown".
func fuzzyContains(s, term string) bool {
	if strings.Contains(s, term) {
		return true
	}
	rs, ts := []rune(s), []rune(term)
	if len(ts) == 0 {
		return true
	}
	limit := 2*len(ts) + 2
	for start := range rs {
		if rs[start] != ts[0] {
			continue
		}
		i := 1
		for j := start + 1; j < len(rs) && i < len(ts) && j-start < limit; j++ {
			if rs[j] == ts[i] {
				i++
			}
		}
		if i == len(ts) {
			return true
		}
	}
	return false
}

// scopeRows keeps the rows in repo, with their text made safe to draw:
// GitHub's strings may carry escape sequences or control characters.
func scopeRows(rows []PRBoardRow, repo string) []PRBoardRow {
	out := make([]PRBoardRow, 0, len(rows))
	for _, r := range rows {
		if inRepo(r, repo) {
			out = append(out, sanitizeRow(r))
		}
	}
	return out
}

func sanitizeRow(r PRBoardRow) PRBoardRow {
	r.Ref, r.Owner, r.Repo = cleanText(r.Ref), cleanText(r.Owner), cleanText(r.Repo)
	r.Title, r.Author, r.URL = cleanText(r.Title), cleanText(r.Author), cleanText(r.URL)
	r.Issue, r.IssueURL = cleanText(r.Issue), cleanText(r.IssueURL)
	r.State, r.GHState, r.Slot, r.LastError = cleanText(r.State), cleanText(r.GHState), cleanText(r.Slot), cleanText(r.LastError)
	r.HeadSHA, r.SlotHold, r.Panes = cleanText(r.HeadSHA), cleanText(r.SlotHold), cleanText(r.Panes)
	r.Wait, r.WaitDetail, r.SnoozedBy = cleanText(r.Wait), cleanText(r.WaitDetail), cleanText(r.SnoozedBy)
	r.WaitNarrow, r.PinnedBy = cleanText(r.WaitNarrow), cleanText(r.PinnedBy)
	r.CodexFlag, r.CodexFlagSentence, r.MuteReason = cleanText(r.CodexFlag), cleanText(r.CodexFlagSentence), cleanText(r.MuteReason)
	r.JudgeNote = cleanText(r.JudgeNote)
	r.Fixing, r.AttentionSum, r.Fixer = cleanText(r.Fixing), cleanText(r.AttentionSum), cleanText(r.Fixer)
	r.HeldMerge, r.FixUnread, r.KeptAttention = cleanText(r.HeldMerge), cleanText(r.FixUnread), cleanText(r.KeptAttention)
	r.FixOffBy = cleanText(r.FixOffBy)
	r.FixHeld, r.HeldReview, r.HeldReviewHead = cleanText(r.FixHeld), cleanText(r.HeldReview), cleanText(r.HeldReviewHead)
	if r.Open != nil {
		o := *r.Open
		o.Verdict, o.Why, o.Head = cleanText(o.Verdict), cleanText(o.Why), cleanText(o.Head)
		o.Line, o.Short = cleanText(o.Line), cleanText(o.Short) // the call's question is the fixer's words
		r.Open = &o
	}
	if r.Whiteboard != nil {
		w := *r.Whiteboard
		w.Session, w.Head = cleanText(w.Session), cleanText(w.Head)
		r.Whiteboard = &w
	}
	r.Stalemate = cleanAll(r.Stalemate)
	r.Note, r.SkipReason, r.ProjectNote = cleanText(r.Note), cleanText(r.SkipReason), cleanText(r.ProjectNote)
	r.AutoStopped, r.AutoRefused = cleanText(r.AutoStopped), cleanText(r.AutoRefused)
	r.NeedsMe, r.NeedsMeReason, r.ReviewDecision = cleanText(r.NeedsMe), cleanText(r.NeedsMeReason), cleanText(r.ReviewDecision)
	if r.Findings != nil {
		f := *r.Findings
		f.Verdict, f.Posted, f.SHA = cleanText(f.Verdict), cleanText(f.Posted), cleanText(f.SHA)
		r.Findings = &f
	}
	if r.AutoApproved != nil {
		a := *r.AutoApproved
		a.Head, a.URL = cleanText(a.Head), cleanText(a.URL)
		r.AutoApproved = &a
	}
	if r.Badges != nil {
		badges := make([]Badge, 0, len(r.Badges))
		for _, b := range r.Badges {
			if b.Text = cleanText(b.Text); b.Text != "" {
				badges = append(badges, Badge{Label: cleanText(b.Label), Text: b.Text, Color: cleanText(b.Color)})
			}
		}
		r.Badges = badges
	}
	r.ErrorFix, r.ErrorDetail, r.AttentionKind = cleanText(r.ErrorFix), cleanAll(r.ErrorDetail), cleanText(r.AttentionKind)
	r.Labels, r.Assignees = cleanAll(r.Labels), cleanAll(r.Assignees)
	if r.LastReview != nil {
		li := *r.LastReview
		li.Login, li.Event, li.CommitSHA = cleanText(li.Login), cleanText(li.Event), cleanText(li.CommitSHA)
		r.LastReview = &li
	}
	if r.Reviewers != nil {
		revs := make([]ReviewerInfo, len(r.Reviewers))
		for i, v := range r.Reviewers {
			v.Login, v.Verdict, v.CommitSHA = cleanText(v.Login), cleanText(v.Verdict), cleanText(v.CommitSHA)
			revs[i] = v
		}
		r.Reviewers = revs
	}
	if r.RequestedToMe != nil {
		q := cleanRequest(*r.RequestedToMe)
		r.RequestedToMe = &q
	}
	if r.LastRequest != nil {
		q := cleanRequest(*r.LastRequest)
		r.LastRequest = &q
	}
	if r.ApproveAs != nil {
		a := ApproveAs{Identity: cleanText(r.ApproveAs.Identity), Login: cleanText(r.ApproveAs.Login), Refusal: cleanText(r.ApproveAs.Refusal)}
		r.ApproveAs = &a
	}
	if r.Requests != nil {
		qs := make([]RequestInfo, len(r.Requests))
		for i, q := range r.Requests {
			qs[i] = cleanRequest(q)
		}
		r.Requests = qs
	}
	r.SinceReview = cleanDelta(r.SinceReview)
	r.CI = cleanCI(r.CI)
	if r.LastRound != nil {
		lr := *r.LastRound
		lr.Kind = cleanText(lr.Kind)
		lr.Stages = slices.Clone(lr.Stages)
		for i := range lr.Stages {
			lr.Stages[i].Name = cleanText(lr.Stages[i].Name)
		}
		r.LastRound = &lr
	}
	if r.RoundWhy != nil {
		w := cleanRoundWhy(*r.RoundWhy)
		r.RoundWhy = &w
	}
	if r.Progress != nil {
		g := cleanRoundProgress(*r.Progress)
		r.Progress = &g
	}
	r.Stagings = cleanStagings(r.Stagings)
	r.StagingDeploys = cleanStagingDeploys(r.StagingDeploys)
	r.DeployFirst, r.StagingUnread = cleanText(r.DeployFirst), cleanText(r.StagingUnread)
	return r
}

// cleanStagingDeploys is a copy of ds with its text cleaned and a run page
// that is no web address left out; nil for nil.
func cleanStagingDeploys(ds []StagingDeploy) []StagingDeploy {
	if ds == nil {
		return nil
	}
	out := make([]StagingDeploy, len(ds))
	for i, d := range ds {
		d.Effect, d.Env, d.Head, d.Step, d.Phase, d.State = cleanText(d.Effect), cleanText(d.Env), cleanText(d.Head), cleanText(d.Step),
			cleanText(d.Phase), cleanText(d.State)
		d.Why, d.Text, d.Resolver, d.By, d.RunURL = cleanText(d.Why), cleanText(d.Text), cleanText(d.Resolver), cleanText(d.By), ""
		if l := cleanLinks([]CheckLink{{URL: ds[i].RunURL}}); len(l) == 1 {
			d.RunURL = l[0].URL
		}
		out[i] = d
	}
	return out
}

// cleanStagings is a copy of ss with its text cleaned and a run page that
// is no web address left out; nil for nil.
func cleanStagings(ss []StagingInfo) []StagingInfo {
	if ss == nil {
		return nil
	}
	out := make([]StagingInfo, len(ss))
	for i, s := range ss {
		s.Env, s.State, s.Detail, s.InTip, s.Why = cleanText(s.Env), cleanText(s.State), cleanText(s.Detail), cleanText(s.InTip), cleanText(s.Why)
		s.Auto, s.AutoWhy, s.Ran = cleanText(s.Auto), cleanText(s.AutoWhy), cleanText(s.Ran)
		s.RunURL = ""
		if l := cleanLinks([]CheckLink{{URL: ss[i].RunURL}}); len(l) == 1 {
			s.RunURL = l[0].URL
		}
		out[i] = s
	}
	return out
}

// cleanDelta is a copy of d with its text safe to draw; nil for nil.
func cleanDelta(d *ReviewDelta) *ReviewDelta {
	if d == nil {
		return nil
	}
	c := *d
	c.Base, c.BaseSHA = cleanText(c.Base), cleanText(c.BaseSHA)
	c.MergedBase, c.RawBase = cleanText(c.MergedBase), cleanText(c.RawBase)
	return &c
}

// cleanReviewFacts is a copy of f with its text safe to draw; nil for nil.
func cleanReviewFacts(f *ReviewFacts) *ReviewFacts {
	if f == nil {
		return nil
	}
	c := *f
	c.HeadSHA, c.ReviewedSHA, c.ReviewedBy = cleanText(c.HeadSHA), cleanText(c.ReviewedSHA), cleanText(c.ReviewedBy)
	c.SinceReview = cleanDelta(c.SinceReview)
	return &c
}

func cleanRequest(q RequestInfo) RequestInfo {
	q.To, q.By = cleanText(q.To), cleanText(q.By)
	return q
}

// cleanText drops escape sequences and control characters and folds
// whitespace, so the text measures and draws as what it says.
func cleanText(s string) string {
	s = ansi.Strip(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, s)
	return oneLine(s)
}

func cleanAll(ss []string) []string {
	if ss == nil {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = cleanText(s)
	}
	return out
}

// cleanCI is a copy of ci with its text cleaned (check and workflow names
// come from the PR's own workflow files); nil for nil.
func cleanCI(in *CIInfo) *CIInfo {
	if in == nil {
		return nil
	}
	ci := *in
	ci.State, ci.RequiredSource, ci.Failing = cleanText(ci.State), cleanText(ci.RequiredSource), cleanAll(ci.Failing)
	ci.Workflows = slices.Clone(ci.Workflows)
	for i := range ci.Workflows {
		ci.Workflows[i].Name, ci.Workflows[i].State = cleanText(ci.Workflows[i].Name), cleanText(ci.Workflows[i].State)
	}
	ci.Required = slices.Clone(ci.Required)
	for i := range ci.Required {
		r := &ci.Required[i]
		r.Name, r.Label, r.State = cleanText(r.Name), cleanText(r.Label), cleanText(r.State)
	}
	ci.Blocked, ci.Links = cleanText(ci.Blocked), cleanLinks(ci.Links)
	return &ci
}

// cleanLinks are links with their text cleaned, leaving out a page that is
// no web address (an http or https URL with a host): whoever posts a check
// sets its page.
func cleanLinks(in []CheckLink) []CheckLink {
	var out []CheckLink
	for _, l := range in {
		l.Name, l.URL = cleanText(l.Name), cleanText(l.URL)
		u, err := url.Parse(l.URL)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http") || strings.Contains(l.URL, " ") {
			continue
		}
		out = append(out, l)
	}
	return out
}
