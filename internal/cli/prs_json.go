package cli

// The JSON shape of `magnum tui --json`. It is its own set of types, not tags
// on the board's (tui.PRBoardRow and what it holds): the screen's types are
// free to change with the screen, and the output is a contract. Like the other
// --json outputs its keys are snake_case; a time is RFC 3339 and left out
// while unset (never 0001-01-01), a duration is whole seconds under a key
// ending _seconds, an optional part is null and a list is [] when empty, so a
// consumer never has to test for a missing key. TestPRsJSONMirrorsEveryBoardRowField
// fails when a field is added on one side only.

import (
	"time"

	"github.com/zhuravel/magnum/internal/tui"
)

// prsJSONRow is one PR of `magnum tui --json`: tui.PRBoardRow's fields, in its order.
type prsJSONRow struct {
	Ref              string            `json:"ref"` // owner/name#N
	Owner            string            `json:"owner"`
	Repo             string            `json:"repo"` // the name without the owner
	Number           int               `json:"number"`
	Title            string            `json:"title"`
	Author           string            `json:"author"`
	URL              string            `json:"url"`
	Issue            string            `json:"issue"`     // the issue key of the title a [board] trackers template knows; "" when none
	IssueURL         string            `json:"issue_url"` // its page
	Draft            bool              `json:"draft"`
	Labels           []string          `json:"labels"`
	Assignees        []string          `json:"assignees"`
	State            string            `json:"state"` // magnum's state: queued, reviewing, reviewed, ..., ineligible (skipped), ignored
	SkipReason       string            `json:"skip_reason"`
	Manual           bool              `json:"manual"` // its repository is in its watch's manual_repos: reviewed only when you ask
	Badges           []prsJSONBadge    `json:"badges"`
	GHState          string            `json:"gh_state"`                   // GitHub's: OPEN, CLOSED, MERGED
	ActivityAt       time.Time         `json:"activity_at,omitzero"`       // the last activity (UPDATED); GitHub's updatedAt until magnum read it
	GitHubUpdatedAt  time.Time         `json:"github_updated_at,omitzero"` // GitHub's updatedAt, which also moves for what a reviewer never sees
	ChangedAt        time.Time         `json:"changed_at,omitzero"`        // magnum's last write of the PR's row, which any write moves
	AttentionSince   time.Time         `json:"attention_since,omitzero"`   // when magnum raised the attention the PR is in (its event); left out when unknown
	StalemateSince   time.Time         `json:"stalemate_since,omitzero"`   // when magnum first flagged the threads it stopped arguing in; left out when unknown
	HeadSHA          string            `json:"head_sha"`
	LastReview       *prsJSONReview    `json:"last_review"`
	PendingReplies   int               `json:"pending_replies"`   // replies on magnum's review its judge has not re-decided yet
	StalemateThreads []string          `json:"stalemate_threads"` // URLs of the threads magnum stopped arguing in, waiting for you
	Findings         *prsJSONFindings  `json:"findings"`
	CI               *prsJSONCI        `json:"ci"`
	Reviewers        []prsJSONReviewer `json:"reviewers"`
	SinceReview      *prsJSONDelta     `json:"since_review"`
	Slot             string            `json:"slot"`
	SlotHold         string            `json:"slot_hold"` // the hold a guard persisted on that slot (head_drift, unpushed_commits, dirty_worktree, ...); "" when none
	Pinned           bool              `json:"pinned"`
	Starred          bool              `json:"starred"`             // you starred it (magnum star, the board's *): it leads its section
	StarredAt        time.Time         `json:"starred_at,omitzero"` // when; left out while not starred
	Muted            bool              `json:"muted"`
	Notes            bool              `json:"notes"`
	Panes            string            `json:"panes,omitempty"` // the backend its watch runs its review panes on off the daemon's binding ([[watch]] panes); left out on the binding
	NextEligibleAt   time.Time         `json:"next_eligible_at,omitzero"`
	LastError        string            `json:"last_error"`
	ErrorFix         string            `json:"error_fix"`
	ErrorDetail      []string          `json:"error_detail"`
	AttentionKind    string            `json:"attention_kind"` // why it needs attention: failed, overloaded, blocked, needs_attention, identity_error, identity_leak, fix; "" otherwise
	AttentionSum     string            `json:"attention_sum"`  // a digest of the stored error (else of kept_attention), which the board's d sends to `magnum fix --done`; "" for none
	RoundsToday      int               `json:"rounds_today"`
	LastRound        *prsJSONRound     `json:"last_round"`
	RoundWhy         *prsJSONRoundWhy  `json:"round_why"` // which roles the last round ran and why
	Progress         *prsJSONProgress  `json:"progress"`  // the round in flight; null when none runs
	Spend            *prsJSONSpend     `json:"spend"`     // agent time over the last 7 days
	Wait             string            `json:"wait"`
	WaitDetail       string            `json:"wait_detail"`
	WaitNarrow       string            `json:"wait_narrow"`            // wait for a narrow cell (a retry without its cause)
	PinWait          bool              `json:"pin_wait"`               // the round waits on the PR's pinned slot
	PinnedBy         string            `json:"pinned_by"`              // who pinned it ("magnum open"), while a round waits on the pin
	HeldUntil        time.Time         `json:"held_until,omitzero"`    // when magnum open's hold of the PR ends (its pin then goes by itself); left out for a lasting pin
	OpenRestores     bool              `json:"open_restores"`          // magnum open (the board's o) restores the PR in a slot: the pane it opens is parked
	OpenHoldSeconds  int64             `json:"open_hold_seconds"`      // how long such a restore holds the PR ([daemon] open_hold; 0 = until magnum unpin)
	ReleaseAfter     time.Time         `json:"release_after,omitzero"` // when the close grace ends and the slot is released
	DeltaCheck       bool              `json:"delta_check"`            // the round it waits for is a delta check
	SnoozedUntil     time.Time         `json:"snoozed_until,omitzero"` // when the PR's snooze ends (magnum snooze); left out while not snoozed
	SnoozedAt        time.Time         `json:"snoozed_at,omitzero"`    // when the snooze was set
	SnoozedBy        string            `json:"snoozed_by"`             // by whom: "magnum snooze", "the board"; "" while not snoozed
	CodexFlag        string            `json:"codex_flag"`             // "Codex flagged · never reviewed again" (magnum codex-flag); "" while not flagged, or while a fallback judge reviews it
	CodexFlagDetail  string            `json:"codex_flag_detail"`      // when and where it was flagged, and how to lift the flag
	JudgeNote        string            `json:"judge_note,omitempty"`   // who reviews a PR its judge's provider refused: "Claude reviews this one" (it has no codex_flag then)
	MuteReason       string            `json:"mute_reason"`            // the latest mute's reason; "" when none was given
	Fixing           string            `json:"fixing"`                 // "fixing 1/3 · claude-fix" while its fixer works (magnum fix, autofix; the factory's loop also "fixing 1/3 · local review", "· pushing"); "" otherwise
	FixLoop          bool              `json:"fix_loop"`               // has a fix loop in either phase, the fixer at work or waiting for its re-review (magnum abort ends it)
	FixOff           bool              `json:"fix_off"`                // switched out of autofix (magnum fix --off)
	FixOffBy         string            `json:"fix_off_by,omitempty"`   // who did, since when, and how a session's ends by itself
	FixHeld          string            `json:"fix_held,omitempty"`     // when the fix that waits in line for it starts ("after the restart"; the factory's "when one of 2 fix loops is free"), which then takes its attention
	Fixer            string            `json:"fixer,omitempty"`        // the login its fixer pushes and replies as (a fixer App's bot, or yours; the factory's fixer for a PR it fixes)
	FixUnread        string            `json:"fix_unread,omitempty"`   // why its fix loop cannot be read (the factory's registry of a PR it fixes); the fields above then say nothing of it
	HeldMerge        string            `json:"held_merge,omitempty"`   // held-merge.diff of the merge of the parent held for your y (magnum's, or the factory's for a PR it fixes)
	Note             string            `json:"note"`
	HeldReview       string            `json:"held_review,omitempty"`      // the scope (split, redo, decision) of the strict review magnum holds for your key (P posts it, T edits it)
	HeldReviewHead   string            `json:"held_review_head,omitempty"` // the head that held review is of, which P's post is bound to
	ProjectNote      string            `json:"project_note"`               // the agents ran without the PR's own agent config changes or, for a record of residue, the checkout's files the PR's commits do not change (agents.ProjectSentences)
	RequestedToMe    *prsJSONRequest   `json:"requested_to_me"`
	LastRequest      *prsJSONRequest   `json:"last_request"`
	Requests         []prsJSONRequest  `json:"requests"`
	ClosedAt         time.Time         `json:"closed_at,omitzero"` // when GitHub merged the PR, else closed it
	Recent           bool              `json:"recent"`             // merged or closed within [board] recent_closed
	MergedUnreviewed bool              `json:"merged_unreviewed"`
	FlagDismissed    bool              `json:"flag_dismissed"`
	// Whiteboard is the PR's whiteboard (magnum whiteboard): its Whiteboard
	// session and the head it describes; null when it has none.
	Whiteboard *prsJSONWhiteboard `json:"whiteboard"`
	// KeptAttention is the attention the factory's fix loop kept for you,
	// which the row does not hold (an ineligible PR of a manual repository);
	// d and `magnum fix --done` lift it. Left out for none.
	KeptAttention string `json:"kept_attention,omitempty"`
	// NeedsMe: magnum approved the head, but GitHub still blocks the PR on
	// your approval: "approve" (a review that counts is required), "lift"
	// (your changes request is the only one); "" otherwise.
	NeedsMe string `json:"needs_me"`
	// NeedsMeReason: magnum's clean review there is a comment because the
	// approval's gates refused its approval, in the list's words ("approve
	// by hand: the PR changes its own workflows or actions"); "" otherwise.
	NeedsMeReason  string `json:"needs_me_reason"`
	ReviewDecision string `json:"review_decision"` // GitHub's: APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED; "" when none is required or not read yet
	// AutoApproved is the approval magnum posted as you that stands
	// ([[watch]] auto_approve); null when none. AutoApproveStopped is why
	// magnum no longer approves the PR as you; "" when it may.
	AutoApproved       *prsJSONAutoApproval `json:"auto_approved"`
	AutoApproveStopped string               `json:"auto_approve_stopped"`
	// AutoApproveRefused is why magnum does not approve the PR as you
	// although its review of the head left nothing to fix ("the author is in
	// auto_approve_skip_authors", "the author is not in
	// auto_approve_authors", a reviewer's missing report, a PR its watch
	// would not review on its own, a change to the review agents'
	// instructions, the head's checks); "" otherwise.
	AutoApproveRefused string `json:"auto_approve_refused"`
	// ApproveAs is whom the board's A approves a PR that needs you as (the
	// watch's auto_approve_as) and why it would be refused now; null when
	// the PR does not need you or the watch names none.
	ApproveAs *prsJSONApproveAs `json:"approve_as"`
	// Open is autofix = "open"'s verdict on your own open PR; null on
	// another's PR and on one without a verdict.
	Open *prsJSONOpen `json:"open"`
	// Stagings is where the open PR stands on its repository's staging
	// envs, in the config's order, as the daemon last told it; [] for a
	// repository without staging envs and a PR that is not open.
	Stagings []prsJSONStaging `json:"stagings"`
	// StagingDeploys are the PR's staging deploys magnum runs, or ran in
	// the last day, live ones first; [] for none.
	StagingDeploys []prsJSONStagingDeploy `json:"staging_deploys"`
	// DeployBeforeMerge is staging's line for an open PR whose head
	// changes a migration that no staging env holds ("deploy to a staging
	// before the merge (it changes db/migrate/...)"); "" otherwise, and for
	// a PR that never deploys to a staging (a fork's). It needs you where
	// open.deploy says so (your own PR whose merge is yours), never on
	// another's.
	DeployBeforeMerge string `json:"deploy_before_merge"`
	// Deploying says a staging deploy of the open PR's head is on its
	// way: one of staging_deploys is live, or magnum deploys the head by
	// itself (a staging's auto is "deploys"). The board's open tag then
	// reads "deploying", a wait on others, and deploy_before_merge is "".
	Deploying bool `json:"deploying"`
	// Retrying says deploying is only magnum's own deploy waiting to try
	// again after a failed try (a staging's auto is "retry", no deploy of the
	// head runs and no plan is on its way): the board's open tag reads
	// "retrying".
	Retrying bool `json:"retrying"`
	// StagingUnread is staging's line of an open PR whose deploy before
	// the merge is not asked only because magnum cannot read the stagings
	// yet ("it changes db/migrate/...; magnum cannot read the stagings yet
	// (the head moved since the last read), so it cannot tell whether the
	// migration ran on one"), while the merge is your next move; ""
	// otherwise.
	StagingUnread string `json:"staging_unread"`
}

// prsJSONStagingDeploy is a staging deploy of a PR as its newest event
// left it: its effect and env, the step and phase of that event, its state
// (queued, running, done, failed, cancelled, needs you), why, the event's
// words, ci.yml's run, when the event came, whether it still runs, and
// whether it is a done no deployment confirms (pushed, not confirmed); by
// is who started it (cli, liaison, factory, or auto: the review daemon's
// own decision; "" when not known). Head
// is the PR head the effect deploys: the cards fold an ended deploy that a
// later one of the same env and head supersedes, and the JSON keeps both.
type prsJSONStagingDeploy struct {
	Effect      string    `json:"effect"`
	Env         string    `json:"env"`
	Head        string    `json:"head"`
	Step        string    `json:"step"`
	Phase       string    `json:"phase"`
	State       string    `json:"state"`
	Why         string    `json:"why"`
	Text        string    `json:"text"`
	Resolver    string    `json:"resolver,omitempty"` // a live deploy's conflict: what the resolver's job does now
	By          string    `json:"by,omitempty"`
	RunURL      string    `json:"run_url"`
	At          time.Time `json:"at,omitzero"`
	Live        bool      `json:"live"`
	Unconfirmed bool      `json:"unconfirmed"`
}

func prsJSONStagingDeployOf(d tui.StagingDeploy) prsJSONStagingDeploy {
	return prsJSONStagingDeploy{Effect: d.Effect, Env: d.Env, Head: d.Head, Step: d.Step, Phase: d.Phase, State: d.State, Why: d.Why, Text: d.Text,
		Resolver: d.Resolver, By: d.By, RunURL: d.RunURL, At: d.At, Live: d.Live, Unconfirmed: d.Unconfirmed}
}

// prsJSONStaging is a PR's state on one staging env: latest (live),
// pushed (detail: ci_running, ci_failed_ours, ci_failed_not_ours, ci_runner_lost,
// waiting_jenkins, not_confirmed), outdated, none or unknown (why); auto
// is what magnum's own deploy does with the head there (tui.StagingInfo.
// Auto): deploys (by itself) or left (to you at this head, auto_why saying
// why), "" for neither.
type prsJSONStaging struct {
	Env        string    `json:"env"`
	State      string    `json:"state"`
	Detail     string    `json:"detail"`
	InTip      string    `json:"in_tip"` // the PR's commit the env's branch holds: the head, or an older one
	Behind     int       `json:"behind"` // outdated: the PR's commits after it
	PushedAt   time.Time `json:"pushed_at,omitzero"`
	DeployedAt time.Time `json:"deployed_at,omitzero"` // live: when the deployment that holds it was made
	RunURL     string    `json:"run_url"`
	Why        string    `json:"why"`
	Auto       string    `json:"auto,omitempty"`
	AutoWhy    string    `json:"auto_why,omitempty"`
	// Ran is staging's words for an outdated env that ran the head's
	// migrations at the older commit it holds (tui.StagingInfo.Ran), which
	// satisfies the deploy before the merge; left out otherwise.
	Ran string `json:"ran,omitempty"`
	// ReadAt is when the env was last read well (a stale read's age is
	// drawn from it); left out for a record of an older build.
	ReadAt time.Time `json:"read_at,omitzero"`
}

func prsJSONStagingOf(s tui.StagingInfo) prsJSONStaging {
	return prsJSONStaging{Env: s.Env, State: s.State, Detail: s.Detail, InTip: s.InTip, Behind: s.Behind,
		PushedAt: s.PushedAt, DeployedAt: s.DeployedAt, RunURL: s.RunURL, Why: s.Why, Auto: s.Auto, AutoWhy: s.AutoWhy, Ran: s.Ran, ReadAt: s.ReadAt}
}

// prsJSONOpen is autofix = "open"'s verdict on your own PR: fixing, waits,
// needs_you, idle, unknown or off, why in magnum's words, the head it was
// decided at, whether it is stale (it no longer tells the PR's state:
// magnum is looking at the PR, never idle), and whether it needs you for a
// staging deploy before the merge (tui.PRBoardRow.DeployNeedsYou: an idle
// verdict whose merge is yours, tui.PROpen.Merge, on a PR whose
// deploy_before_merge says the deploy comes first). merge and merge_line
// are the PR's merge line, the answer to "can I merge?" its status comment
// leads with on GitHub: the board's word (tui.PROpen.Short: "yes",
// "review", "your call", "looking") and the long local form
// (tui.PROpen.Line).
type prsJSONOpen struct {
	Verdict   string    `json:"verdict"`
	Why       string    `json:"why"`
	Head      string    `json:"head"`
	Stale     bool      `json:"stale"`
	Approved  bool      `json:"approved"` // idle at the merge step: GitHub's review gate allows the merge, whatever the merge judge says
	Deploy    bool      `json:"deploy"`
	Since     time.Time `json:"since,omitzero"` // since when the verdict says what it says (the review daemon's since, else its write)
	Merge     string    `json:"merge"`
	MergeLine string    `json:"merge_line"`
}

type prsJSONApproveAs struct {
	Identity string `json:"identity"`
	Login    string `json:"login"`
	Refusal  string `json:"refusal"` // "" when it would post
}

// prsJSONWhiteboard is the PR's whiteboard: the Whiteboard session that
// holds it (`whiteboard app pick --session <session>` opens it) and the head
// it describes.
type prsJSONWhiteboard struct {
	Session string `json:"session"`
	Head    string `json:"head"`
}

type prsJSONAutoApproval struct {
	ReviewID int64     `json:"review_id"`
	Head     string    `json:"head"`
	URL      string    `json:"url"`
	At       time.Time `json:"at,omitzero"`
}

type prsJSONBadge struct {
	Label string `json:"label"`
	Text  string `json:"text"`
	Color string `json:"color"`
}

type prsJSONReview struct {
	Login       string    `json:"login"`
	Event       string    `json:"event"` // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED
	SubmittedAt time.Time `json:"submitted_at,omitzero"`
	CommitSHA   string    `json:"commit_sha"`
	Stale       bool      `json:"stale"`
	Mine        bool      `json:"mine"`
}

type prsJSONFindings struct {
	Counts          [4]int  `json:"counts"` // P0, P1, P2, P3 posted
	Simplifications int     `json:"simplifications"`
	Fixed           int     `json:"fixed"`
	Open            int     `json:"open"`
	OpenProblems    int     `json:"open_problems"`         // of open: P0 to P2, or all when their priorities are unknown
	OpenCounts      *[4]int `json:"open_counts,omitempty"` // open by priority, P0..P3; absent when the result gives only their number
	Answered        int     `json:"answered"`
	Verdict         string  `json:"verdict"` // blocking, non_blocking, clean
	Posted          string  `json:"posted"`  // APPROVE, REQUEST_CHANGES, COMMENT
	SHA             string  `json:"sha"`
	Held            bool    `json:"held"` // its approval waits for a full pass of the whole PR (approve_after_full_pass)
}

type prsJSONCI struct {
	State          string            `json:"state"` // passed, failed, pending, skipped, none
	Total          int               `json:"total"`
	Passed         int               `json:"passed"`
	Failed         int               `json:"failed"`
	Pending        int               `json:"pending"`
	Skipped        int               `json:"skipped"`
	Failing        []string          `json:"failing"`
	Workflows      []prsJSONWorkflow `json:"workflows"`
	Required       []prsJSONCheck    `json:"required"`
	RequiredSource string            `json:"required_source"` // github or config
	Stale          bool              `json:"stale"`
	Links          []prsJSONLink     `json:"links"`   // the failed checks' pages
	Blocked        string            `json:"blocked"` // why GitHub blocks the merge; "" when it does not
}

type prsJSONLink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type prsJSONWorkflow struct {
	Name    string `json:"name"`
	State   string `json:"state"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	Pending int    `json:"pending"`
	Total   int    `json:"total"`
}

type prsJSONCheck struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	State string `json:"state"` // passed, failed, pending, skipped, missing
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

type prsJSONReviewer struct {
	Login       string    `json:"login"`
	Verdict     string    `json:"verdict"` // approved, changes_requested, commented, dismissed, pending
	SubmittedAt time.Time `json:"submitted_at,omitzero"`
	CommitSHA   string    `json:"commit_sha"`
	Stale       bool      `json:"stale"`
	Requested   bool      `json:"requested"`
	Mine        bool      `json:"mine"`
}

type prsJSONDelta struct {
	Base      string `json:"base"` // reviewed, or base branch
	BaseSHA   string `json:"base_sha"`
	Commits   int    `json:"commits"`
	Files     int    `json:"files"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Truncated bool   `json:"truncated"` // the counts are lower bounds
	// MergedBase: the base branch a merge brought in, left out of the counts
	// (the PR's own); RawBase: the one the counts include (raw).
	MergedBase string `json:"merged_base"`
	RawBase    string `json:"raw_base"`
}

type prsJSONRound struct {
	Round        int            `json:"round"`
	Kind         string         `json:"kind"`
	Stages       []prsJSONStage `json:"stages"`
	TotalSeconds int64          `json:"total_seconds"`
	Running      bool           `json:"running"`
}

type prsJSONStage struct {
	Name            string `json:"name"`
	DurationSeconds int64  `json:"duration_seconds"`
	Running         bool   `json:"running"`
	Failed          bool   `json:"failed"`
}

type prsJSONRoundWhy struct {
	Kind           string             `json:"kind"`
	PostMerge      bool               `json:"post_merge"`
	DeltaCheck     bool               `json:"delta_check"` // the judge alone on a small delta
	DeltaLines     int                `json:"delta_lines"`
	LocalCheck     bool               `json:"local_check,omitempty"` // the judge alone on the factory's local round of its fix
	FullPass       bool               `json:"full_pass"`             // a scheduled full pass of every role over the whole PR
	BeforeApproval bool               `json:"before_approval"`       // the full pass after a review that held its approval (approve_after_full_pass)
	AuditPass      bool               `json:"audit_pass"`            // a scheduled audit pass: the judge probes what no round probed first
	Replies        int                `json:"replies"`               // a reply round: the replies its judge re-decides on the reviewed head
	Roles          []string           `json:"roles"`
	Requested      []string           `json:"requested"`
	Reruns         []prsJSONRoleRerun `json:"reruns"`
	Triaged        bool               `json:"triaged"`
	Skipped        []string           `json:"skipped"`
	Reason         string             `json:"reason"`
	EveryRole      string             `json:"every_role"`          // why triage kept every role
	Rotated        []prsJSONRotation  `json:"rotated"`             // roles started in a fresh session after their max_session_rounds
	StartedAt      time.Time          `json:"started_at,omitzero"` // its engine.round_start
}

type prsJSONRoleRerun struct {
	Role  string `json:"role"`
	Lines int    `json:"lines"` // code lines changed since its last run
}

type prsJSONRotation struct {
	Role   string `json:"role"`
	Rounds int    `json:"rounds"` // the rounds its old session served
}

type prsJSONProgress struct {
	StartedAt time.Time             `json:"started_at,omitzero"` // last_round_started_at
	Roles     []prsJSONRoleProgress `json:"roles"`               // the judge last, its own pass right before it
}

type prsJSONRoleProgress struct {
	Role      string    `json:"role"`
	Label     string    `json:"label"` // the state cell's stage: the shortest of its name and aliases
	Judge     bool      `json:"judge"`
	OwnPass   bool      `json:"own_pass"`            // the judge's own pass (runs of kind own_pass), an entry before the judge's
	StartedAt time.Time `json:"started_at,omitzero"` // unset: not started yet
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Working   bool      `json:"working"`
	Failed    bool      `json:"failed"`
}

type prsJSONSpend struct {
	WindowSeconds int64 `json:"window_seconds"`
	AgentSeconds  int64 `json:"agent_seconds"`
	Rounds        int   `json:"rounds"`
}

type prsJSONRequest struct {
	To   string    `json:"to"` // a login, or team:<slug>
	By   string    `json:"by"`
	At   time.Time `json:"at,omitzero"`
	Mine bool      `json:"mine"`
}

// prsJSONRows is the output of `tui --json` for rows: never nil, so no rows
// print as [].
func prsJSONRows(rows []tui.PRBoardRow) []prsJSONRow {
	out := make([]prsJSONRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, prsJSONOf(r))
	}
	return out
}

func prsJSONOf(r tui.PRBoardRow) prsJSONRow {
	return prsJSONRow{
		Ref: r.Ref, Owner: r.Owner, Repo: r.Repo, Number: r.Number, Title: r.Title, Author: r.Author, URL: r.URL,
		Issue: r.Issue, IssueURL: r.IssueURL, Draft: r.Draft, Labels: listOf(r.Labels), Assignees: listOf(r.Assignees),
		State: r.State, SkipReason: r.SkipReason, Manual: r.Manual, Badges: mapList(r.Badges, prsJSONBadgeOf), GHState: r.GHState,
		ActivityAt: r.ActivityAt, GitHubUpdatedAt: r.GitHubUpdatedAt, ChangedAt: r.ChangedAt, AttentionSince: r.AttentionSince,
		StalemateSince: r.StalemateSince, HeadSHA: r.HeadSHA, LastReview: mapPtr(r.LastReview, prsJSONReviewOf),
		PendingReplies: r.Replies, StalemateThreads: listOf(r.Stalemate),
		Findings: mapPtr(r.Findings, prsJSONFindingsOf), CI: mapPtr(r.CI, prsJSONCIOf),
		Reviewers: mapList(r.Reviewers, prsJSONReviewerOf), SinceReview: mapPtr(r.SinceReview, prsJSONDeltaOf),
		Slot: r.Slot, SlotHold: r.SlotHold, Pinned: r.Pinned, Starred: r.Starred, StarredAt: r.StarredAt, Muted: r.Muted, Notes: r.Notes, Panes: r.Panes, NextEligibleAt: r.NextEligibleAt,
		LastError: r.LastError, ErrorFix: r.ErrorFix, ErrorDetail: listOf(r.ErrorDetail), AttentionKind: r.AttentionKind, AttentionSum: r.AttentionSum, RoundsToday: r.RoundsToday,
		LastRound: mapPtr(r.LastRound, prsJSONRoundOf), RoundWhy: mapPtr(r.RoundWhy, prsJSONRoundWhyOf),
		Progress: mapPtr(r.Progress, prsJSONProgressOf), Spend: mapPtr(r.Spend, prsJSONSpendOf), Wait: r.Wait, WaitDetail: r.WaitDetail,
		WaitNarrow: r.WaitNarrow, PinWait: r.PinWait, PinnedBy: r.PinnedBy, HeldUntil: r.HeldUntil,
		OpenRestores: r.OpenRestores, OpenHoldSeconds: wholeSeconds(r.OpenHold), ReleaseAfter: r.ReleaseAfter, DeltaCheck: r.DeltaCheck, Note: r.Note, ProjectNote: r.ProjectNote,
		SnoozedUntil: r.SnoozedUntil, SnoozedAt: r.SnoozedAt, SnoozedBy: r.SnoozedBy,
		CodexFlag: r.CodexFlag, CodexFlagDetail: r.CodexFlagSentence, JudgeNote: r.JudgeNote, MuteReason: r.MuteReason, Fixing: r.Fixing, FixLoop: r.FixLoop, FixOff: r.FixOff, FixOffBy: r.FixOffBy, FixHeld: r.FixHeld, Fixer: r.Fixer,
		FixUnread: r.FixUnread, HeldMerge: r.HeldMerge, HeldReview: r.HeldReview, HeldReviewHead: r.HeldReviewHead, KeptAttention: r.KeptAttention,
		Whiteboard:    mapPtr(r.Whiteboard, func(w tui.PRWhiteboard) prsJSONWhiteboard { return prsJSONWhiteboard{Session: w.Session, Head: w.Head} }),
		RequestedToMe: mapPtr(r.RequestedToMe, prsJSONRequestOf), LastRequest: mapPtr(r.LastRequest, prsJSONRequestOf),
		Requests: mapList(r.Requests, prsJSONRequestOf), ClosedAt: r.ClosedAt, Recent: r.Recent, MergedUnreviewed: r.MergedUnreviewed, FlagDismissed: r.FlagDismissed,
		NeedsMe: r.NeedsMe, NeedsMeReason: r.NeedsMeReason, ReviewDecision: r.ReviewDecision, AutoApproveStopped: r.AutoStopped, AutoApproveRefused: r.AutoRefused,
		AutoApproved: mapPtr(r.AutoApproved, func(a tui.AutoApproval) prsJSONAutoApproval {
			return prsJSONAutoApproval{ReviewID: a.ReviewID, Head: a.Head, URL: a.URL, At: a.At}
		}),
		ApproveAs: mapPtr(r.ApproveAs, func(a tui.ApproveAs) prsJSONApproveAs {
			return prsJSONApproveAs{Identity: a.Identity, Login: a.Login, Refusal: a.Refusal}
		}),
		Open: mapPtr(r.Open, func(o tui.PROpen) prsJSONOpen {
			return prsJSONOpen{Verdict: o.Verdict, Why: o.Why, Head: o.Head, Stale: o.Stale, Approved: o.Approved, Deploy: r.DeployNeedsYou(), Since: o.Since,
				Merge: o.Short, MergeLine: o.Line}
		}),
		Stagings:          mapList(r.Stagings, prsJSONStagingOf),
		StagingDeploys:    mapList(r.StagingDeploys, prsJSONStagingDeployOf),
		DeployBeforeMerge: r.DeployFirst,
		Deploying:         r.Deploying,
		Retrying:          r.Retrying,
		StagingUnread:     r.StagingUnread,
	}
}

func prsJSONRoundWhyOf(w tui.RoundWhy) prsJSONRoundWhy {
	return prsJSONRoundWhy{Kind: w.Kind, PostMerge: w.PostMerge, DeltaCheck: w.DeltaCheck, DeltaLines: w.DeltaLines, LocalCheck: w.LocalCheck, FullPass: w.FullPass, BeforeApproval: w.BeforeApproval,
		AuditPass: w.AuditPass, Replies: w.Replies, Roles: listOf(w.Roles), Requested: listOf(w.Requested),
		Reruns:  mapList(w.Reruns, func(r tui.RoleRerun) prsJSONRoleRerun { return prsJSONRoleRerun{Role: r.Role, Lines: r.Lines} }),
		Triaged: w.Triaged, Skipped: listOf(w.Skipped), Reason: w.Reason, EveryRole: w.EveryRole, StartedAt: w.At,
		Rotated: mapList(w.Rotated, func(r tui.RoleRotation) prsJSONRotation { return prsJSONRotation{Role: r.Role, Rounds: r.Rounds} })}
}

func prsJSONProgressOf(g tui.RoundProgress) prsJSONProgress {
	return prsJSONProgress{StartedAt: g.StartedAt, Roles: mapList(g.Roles, func(r tui.RoleProgress) prsJSONRoleProgress {
		return prsJSONRoleProgress{Role: r.Role, Label: r.Label, Judge: r.Judge, OwnPass: r.OwnPass, StartedAt: r.Started, EndedAt: r.Ended,
			Working: r.Working, Failed: r.Failed}
	})}
}

func prsJSONSpendOf(s tui.SpendInfo) prsJSONSpend {
	return prsJSONSpend{WindowSeconds: int64(s.Window / time.Second), AgentSeconds: int64(s.AgentTime / time.Second), Rounds: s.Rounds}
}

func prsJSONBadgeOf(b tui.Badge) prsJSONBadge {
	return prsJSONBadge{Label: b.Label, Text: b.Text, Color: b.Color}
}

func prsJSONReviewOf(r tui.ReviewInfo) prsJSONReview {
	return prsJSONReview{Login: r.Login, Event: r.Event, SubmittedAt: r.SubmittedAt, CommitSHA: r.CommitSHA, Stale: r.Stale, Mine: r.Mine}
}

func prsJSONFindingsOf(f tui.FindingsInfo) prsJSONFindings {
	return prsJSONFindings{Counts: f.Counts, Simplifications: f.Simplifications, Fixed: f.Fixed, Open: f.Open,
		OpenProblems: f.OpenProblems, OpenCounts: f.OpenCounts, Answered: f.Answered, Verdict: f.Verdict, Posted: f.Posted, SHA: f.SHA, Held: f.Held}
}

func prsJSONCIOf(c tui.CIInfo) prsJSONCI {
	return prsJSONCI{State: c.State, Total: c.Total, Passed: c.Passed, Failed: c.Failed, Pending: c.Pending, Skipped: c.Skipped,
		Failing: listOf(c.Failing), Workflows: mapList(c.Workflows, prsJSONWorkflowOf), Required: mapList(c.Required, prsJSONCheckOf),
		RequiredSource: c.RequiredSource, Stale: c.Stale, Links: mapList(c.Links, prsJSONLinkOf), Blocked: c.Blocked}
}

func prsJSONLinkOf(l tui.CheckLink) prsJSONLink { return prsJSONLink{Name: l.Name, URL: l.URL} }

func prsJSONWorkflowOf(w tui.WorkflowCI) prsJSONWorkflow {
	return prsJSONWorkflow{Name: w.Name, State: w.State, Passed: w.Passed, Failed: w.Failed, Pending: w.Pending, Total: w.Total}
}

func prsJSONCheckOf(c tui.CheckState) prsJSONCheck {
	return prsJSONCheck{Name: c.Name, Label: c.Label, State: c.State, Done: c.Done, Total: c.Total}
}

func prsJSONReviewerOf(r tui.ReviewerInfo) prsJSONReviewer {
	return prsJSONReviewer{Login: r.Login, Verdict: r.Verdict, SubmittedAt: r.SubmittedAt, CommitSHA: r.CommitSHA,
		Stale: r.Stale, Requested: r.Requested, Mine: r.Mine}
}

func prsJSONDeltaOf(d tui.ReviewDelta) prsJSONDelta {
	return prsJSONDelta{Base: d.Base, BaseSHA: d.BaseSHA, Commits: d.Commits, Files: d.Files, Additions: d.Additions,
		Deletions: d.Deletions, Truncated: d.Truncated, MergedBase: d.MergedBase, RawBase: d.RawBase}
}

func prsJSONRoundOf(r tui.RoundTimings) prsJSONRound {
	return prsJSONRound{Round: r.Round, Kind: r.Kind, Stages: mapList(r.Stages, prsJSONStageOf), TotalSeconds: wholeSeconds(r.Total), Running: r.Running}
}

func prsJSONStageOf(s tui.StageTiming) prsJSONStage {
	return prsJSONStage{Name: s.Name, DurationSeconds: wholeSeconds(s.Duration), Running: s.Running, Failed: s.Failed}
}

func prsJSONRequestOf(r tui.RequestInfo) prsJSONRequest {
	return prsJSONRequest{To: r.To, By: r.By, At: r.At, Mine: r.Mine}
}

// wholeSeconds is d in seconds, rounded, and never negative.
func wholeSeconds(d time.Duration) int64 { return int64(max(d, 0).Round(time.Second) / time.Second) }

// listOf is s, or an empty (not nil) list, so it prints as [].
func listOf[E any](s []E) []E {
	if s == nil {
		return []E{}
	}
	return s
}

// mapList maps every element of in; an empty list prints as [].
func mapList[A, B any](in []A, f func(A) B) []B {
	out := make([]B, 0, len(in))
	for _, a := range in {
		out = append(out, f(a))
	}
	return out
}

// mapPtr maps *p, or is nil (null) for nil.
func mapPtr[A, B any](p *A, f func(A) B) *B {
	if p == nil {
		return nil
	}
	v := f(*p)
	return &v
}
