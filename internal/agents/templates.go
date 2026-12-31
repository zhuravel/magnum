package agents

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// RenderPrompt executes a resolved prompt template (config.Config.ResolvePrompt
// or RolePrompt) with data: JudgeData for the judge's prompts, RoleData for
// every other session role and ShellData for a shell role's full-line
// template (values or pointers). Prompts are Go text/template files, a
// judge prompt parsed with the partials file whose blocks it includes
// (config.Prompt.Shared); a field the template needs but data lacks is an
// error. JudgeData is completed
// first: its Reports (see Report), the notes fields NotesPath implies
// (NotesDir, NotesLock and the lock commands; see NotesFiles) and the
// derived command lines; RoleData's DBLockCommand too. A judge or role
// prompt whose base ref, or a fix prompt whose head ref, a shell would read
// is refused (ErrUnsafeBaseRef, ErrUnsafeHeadRef). ShellData values are
// shell-quoted when needed (see ShellLine; use it to build a shell role's
// line). Trailing newlines are trimmed: a prompt or typed command must not
// end with one (a shell line would submit an extra empty command).
func RenderPrompt(p config.Prompt, data any) (string, error) {
	name := cmp.Or(p.Name, "prompt")
	ok := true
	switch d := data.(type) {
	case *JudgeData:
		data, ok = pointee(d)
	case *RoleData:
		data, ok = pointee(d)
	case *ShellData:
		data, ok = pointee(d)
	}
	if !ok {
		return "", fmt.Errorf("agents: render %s: nil data", name)
	}
	base, head := "", ""
	switch d := data.(type) {
	case JudgeData:
		base, data = d.BaseRef, d.completed()
	case RoleData:
		base, head, data = d.BaseRef, d.HeadRef, d.completed()
		if err := checkConflict(name, d); err != nil {
			return "", err
		}
	case ShellData:
		q, err := d.shellSafe()
		if err != nil {
			return "", fmt.Errorf("agents: render %s: %w", name, err)
		}
		data = q
	}
	if err := checkBaseRef(name, base); err != nil {
		return "", err
	}
	if head != "" && !gitx.ShellSafeRef(head) {
		return "", fmt.Errorf("agents: render %s: %w", name, ErrUnsafeHeadRef)
	}
	return render(name, p.Text, p.Shared, data)
}

// pointee is *p as data for a template, false for a nil p.
func pointee[T any](p *T) (any, bool) {
	if p == nil {
		return nil, false
	}
	return *p, true
}

// ErrUnsafeBaseRef means a judge or reviewer prompt's base ref is not a
// branch name gitx.ShellSafeRef passes. The prompts put it, unquoted, into
// git commands the agent runs; the error never quotes it.
var ErrUnsafeBaseRef = errors.New("base branch name has characters magnum does not pass to a shell")

// ErrUnsafeHeadRef means the fix prompt's branch (RoleData.HeadRef) is not a
// branch name gitx.ShellSafeRef passes: the prompt puts it, unquoted, into
// the push the fixer runs. The error never quotes it.
var ErrUnsafeHeadRef = errors.New("head branch name has characters magnum does not pass to a shell")

// checkBaseRef refuses a judge or reviewer prompt's base ref that is set and
// not shell-safe (ErrUnsafeBaseRef). A shell role's line quotes its values
// instead (ShellData.shellSafe).
func checkBaseRef(name, ref string) error {
	if ref != "" && !gitx.ShellSafeRef(ref) {
		return fmt.Errorf("agents: render %s: %w", name, ErrUnsafeBaseRef)
	}
	return nil
}

// commitIDRe is a commit id as the fix prompt's merge line takes it.
var commitIDRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// checkConflict refuses a fix prompt's conflict that the prompt could not
// name safely: a base branch a shell would read (ErrUnsafeBaseRef) or a base
// tip that is no commit id, which the merge line puts, unquoted, into the
// command the fixer runs. Neither is quoted in the error.
func checkConflict(name string, d RoleData) error {
	if d.MergedSHA != "" {
		if err := checkBaseRef(name, d.MergedBase); err != nil {
			return err
		}
		if !commitIDRe.MatchString(d.MergedSHA) {
			return fmt.Errorf("agents: render %s: the merged base tip is not a commit id", name)
		}
	}
	if d.ConflictSHA == "" {
		return nil
	}
	if d.ConflictBase == "" {
		return fmt.Errorf("agents: render %s: a conflict without its base branch", name)
	}
	if err := checkBaseRef(name, d.ConflictBase); err != nil {
		return err
	}
	if !commitIDRe.MatchString(d.ConflictSHA) {
		return fmt.Errorf("agents: render %s: the conflict's base tip is not a commit id", name)
	}
	if d.KeptMerge != "" && (!commitIDRe.MatchString(d.KeptMerge) || !commitIDRe.MatchString(d.KeptTip)) {
		return fmt.Errorf("agents: render %s: the kept merge or its tip is not a commit id", name)
	}
	return nil
}

// render executes template text with data as is, parsed with shared, the
// judge prompts' partials file a judge prompt includes blocks of
// (config.Prompt.Shared; "" for none; see config.ParseTemplate).
func render(name, text, shared string, data any) (string, error) {
	t, err := config.ParseTemplate(name, text, shared)
	if err != nil {
		return "", fmt.Errorf("agents: render %s: %w", name, err)
	}
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", fmt.Errorf("agents: render %s: %w", name, err)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// RolePrompt resolves the role's prompt of a prompt kind (config.PromptInitial,
// PromptRereview, PromptContinue, PromptRecovery, PromptNudge, PromptStop;
// see config.Role.PromptFile) in pipeline.prompts_dir or the embedded
// defaults and renders it with data (see RenderPrompt). A role without such
// a prompt, or a name that resolves nowhere, wraps ErrUnknownTemplate
// (config.ErrPromptNotFound). JudgeData and RoleData without a Role get
// role's name.
func (m *Manager) RolePrompt(role config.Role, promptKind string, data any) (string, error) {
	p, err := m.d.Config.RolePrompt(role, promptKind)
	if err != nil {
		return "", fmt.Errorf("agents: %w", err)
	}
	return RenderPrompt(p, withRole(data, role.Name))
}

// withRole is data with Role set to name when it is judge or role data
// without one (a copy; data is not modified).
func withRole(data any, name string) any {
	switch d := data.(type) {
	case JudgeData:
		d.Role = cmp.Or(d.Role, name)
		return d
	case *JudgeData:
		if d != nil {
			c := *d
			c.Role = cmp.Or(c.Role, name)
			return &c
		}
	case RoleData:
		d.Role = cmp.Or(d.Role, name)
		return d
	case *RoleData:
		if d != nil {
			c := *d
			c.Role = cmp.Or(c.Role, name)
			return &c
		}
	}
	return data
}

// Report is one candidate report listed in a judge prompt, one per non-judge
// role of the round in pipeline order. RenderPrompt completes it: Label
// defaults to Role; a report without Path is Missing; a Missing report has
// no Path; Detail and Reason fill each other, then default to Status (or
// "no report") for a missing one.
type Report struct {
	Role    string // the role's name, e.g. claude-review
	Label   string // how the prompt names it ("" = Role)
	Path    string // the report file (absolute); "" when Missing
	Status  string // the role's outcome this round (ok, failed, timeout, ...); informational
	Missing bool   // no usable report this round
	// Late: a completion's report of a role the review it completes went
	// without (pipeline.Completion), rendered as `<label> (late)` in
	// `reports` and named in JudgeData.LateReports.
	Late bool
	// Earlier is the head (7 characters) a report of an earlier round read
	// that no judge decided (pipeline.EarlierWork), rendered as `<label>
	// (earlier round, at <head>)` in `reports` and listed in
	// JudgeData.EarlierReports; "" for a report of this round.
	Earlier string
	Detail  string // why it is missing, e.g. "timed out after 40m"
	// Reason is Detail under its older name, for prompt files that still
	// render `missing ({{.Reason}})`.
	Reason string
}

func (r Report) completed() Report {
	if r.Label == "" {
		r.Label = r.Role
	}
	if r.Path == "" {
		r.Missing = true
	}
	if r.Missing {
		r.Path = ""
	}
	if r.Detail == "" {
		r.Detail = r.Reason
	}
	if r.Missing && r.Detail == "" {
		r.Detail = r.Status
		if r.Detail == "" {
			r.Detail = "no report"
		}
	}
	if r.Reason == "" {
		r.Reason = r.Detail
	}
	return r
}

// PreviousReview is an earlier review by the reviewer login (recovery mode).
type PreviousReview struct {
	ID          int64
	Event       string // APPROVE, COMMENT, CHANGES_REQUESTED, ...
	SHA         string // commit the review was on (short is fine)
	SubmittedAt string // RFC3339
}

// ReviewThread is an inline thread the reviewer login started on the PR
// (JudgeData.Threads), as magnum writes it to the threads file.
type ReviewThread struct {
	ID string `json:"id"` // GraphQL node id
	// CommentID is the REST id of the thread's first comment: a reply goes
	// to POST repos/{o}/{r}/pulls/{n}/comments/{CommentID}/replies.
	CommentID int64  `json:"comment_id"`
	URL       string `json:"url"`
	Finding   string `json:"finding"`  // the first line of the thread's first comment
	Location  string `json:"location"` // path:line; the original line when outdated
	// ReviewID, CreatedAt and Commit say when and where the finding was
	// posted: the review the first comment belongs to, its creation time
	// (RFC3339, UTC) and the commit it was made on. Each is omitted when
	// GitHub reports none.
	ReviewID  int64         `json:"review_id,omitempty"`
	CreatedAt string        `json:"created_at,omitempty"`
	Commit    string        `json:"commit,omitempty"`
	Resolved  bool          `json:"resolved"`
	Outdated  bool          `json:"outdated"`
	Replies   []ThreadReply `json:"replies"` // oldest first
	// Rebuttals counts the reviewer's rebuttals in the thread: its replies
	// of kind rebuttal, and those without a kind (magnum's earlier rebuttals
	// carried no reply marker). Stop: after two of them someone answered
	// again; the judge replies there no more, and magnum asks the operator,
	// unless the answer says fixed.
	Rebuttals int  `json:"rebuttals,omitempty"`
	Stop      bool `json:"stop,omitempty"`
}

// ThreadReply is one reply of a ReviewThread.
type ThreadReply struct {
	ID     int64  `json:"id"` // REST comment id
	Author string `json:"author"`
	// Own: the reviewer login wrote it (an earlier rebuttal or answer); it
	// has no Class. Kind is what its reply marker says it was (ack,
	// rebuttal, answer; "" without a marker).
	Own  bool   `json:"own,omitempty"`
	Kind string `json:"kind,omitempty"`
	// Class is what the reply's first clause claims (past an
	// acknowledgement such as "Good catch,"): fixed, not a bug, won't fix or
	// other.
	Class     string `json:"class,omitempty"`
	Body      string `json:"body"`                // an excerpt: at most 600 characters
	Truncated bool   `json:"truncated,omitempty"` // Body was cut
	// CreatedAt is when the reply was written (RFC3339, UTC); omitted when
	// GitHub reports none, and in a threads file written before replies
	// carried it.
	CreatedAt string `json:"created_at,omitempty"`
}

// JudgeData feeds every judge prompt (judge-*.md). Fields a template does not
// use may stay zero.
type JudgeData struct {
	// Readiness is what magnum's prepare/ready probes found before the
	// reviewers (status and reason only; command output stays in
	// readiness.json because it is PR text).
	Readiness Readiness

	RunID         string
	Owner, Repo   string
	Number        int
	URL           string
	HeadSHA       string
	BaseRef       string
	BaseSHA       string
	Checkout      string // absolute checkout path the judge works in
	IdentityKind  string // gh | app
	ReviewerLogin string // REST form, e.g. talkable[bot]
	GhConfigDir   string // "" for the gh identity
	// NoFindingsEvent is APPROVE or COMMENT: COMMENT whenever a reviewer
	// of the round left no usable report or the auto-approval author lists
	// refuse the PR's author (pipeline.JudgeEvents), the round holds its
	// approval for a full pass (HoldApproval), or the approval's gates
	// refuse it (NoApproval). The post_review line passes the same value as
	// --no-findings-event (PostReviewLine).
	NoFindingsEvent string
	BlockingEvent   string // REQUEST_CHANGES | COMMENT
	SelfAuthored    bool
	Reports         []Report // one per non-judge role of the round, in pipeline order
	// LateReports are the labels of the Reports marked Late (always
	// derived): a completion's judge (SameHead) went without them in its
	// last review and decides their findings now, while the other reports
	// stand as that review judged them. Rendered as one instruction by the
	// rereview and recovery prompts, only then.
	LateReports []string
	// LateSince is the head the late reports' round reviewed from
	// (pipeline.Completion.Since): a late claude-simplify report's proposals
	// keep to the lines changed since it; "" = the lines the whole PR added
	// or modified (a first review's round). Only with LateReports.
	LateSince string
	// EarlierReports are the Reports with an Earlier head (always derived):
	// what the reviewers of a round finished that a refusal ended before its
	// judge posted (pipeline.EarlierWork). EarlierFiles is the folder with
	// what that round's judge left (probe scripts, notes; "" = none). Every
	// judge prompt but the own pass renders both as one instruction (the
	// block `earlier-work`): candidates to decide, and unproven hints.
	EarlierReports []Report
	EarlierFiles   string
	ResultFile     string // <report dir>/<the judge's output>, e.g. codex-judge.json
	// Magnum is the magnum executable the judge's post_review line runs
	// (the daemon's own, absolute; "" = magnum on PATH). ReviewFile is
	// where the judge writes the review it posts (<report dir>/review.json,
	// derived from ResultFile when empty), and PostReviewCommand the line
	// that posts it, rendered as `post_review` (PostReviewLine; always
	// derived).
	Magnum, ReviewFile, PostReviewCommand string
	// Role is the judge role's name (Manager.RolePrompt fills it when
	// empty), and DBLockCommand the line its database commands run through
	// in Checkout, rendered as `db_lock` (DBLockLine; always derived).
	Role, DBLockCommand string
	DryRun              bool
	// Blind: an evaluation replay (pipeline.RoundInput.Blind), rendered as
	// `blind: true`; the skill then judges the local diff of HeadSHA only.
	Blind bool
	// Local (with Blind and DryRun): the factory's local round of a change
	// before its PR exists (pipeline.RoundInput.Local), rendered as
	// `local: true` with `description_file`, only then: no PR is on GitHub,
	// so the judge reads the title and the body from DescriptionFile (the
	// factory's description.md) and the ticket from TicketFile, and makes no
	// gh call (the prompt's "Local round", its `blind` block). A round of a
	// PR on GitHub leaves both zero, and its prompts render as they always
	// did.
	Local           bool
	DescriptionFile string
	// RemergeFile (with Local): the factory's narrow round of a base merge
	// (pipeline.Local.RemergeFile), rendered as `remerge_file` only then:
	// HeadSHA merges the base into a head the local review passed, and the
	// judge takes the file, the merge's remerge diff the factory wrote (the
	// conflicts the merge resolved, the changes git's own merge would not
	// have made, from a repository of the factory's own where none of the
	// checkout's attributes or merge drivers apply), as the diff and the
	// review boundary, the change's diff only as context.
	RemergeFile string
	// RemergeBeside (with RemergeFile): the file is of merges of the base
	// under the change (a fix cycle's round), and
	// the diff and the boundary are the file and `git diff BaseSHA..HeadSHA`.
	RemergeBeside bool
	// PostMerge: GitHub merged the PR before magnum reviewed HeadSHA
	// (pipeline.RoundInput.PostMerge), rendered as `post_merge: true` only
	// then; the skill posts a COMMENT that asks for follow-ups, and
	// NoFindingsEvent and BlockingEvent are both COMMENT.
	PostMerge     bool
	SkillPath     string // the role's skill, absolute
	Model, Effort string // the judge role's model and this round's effort (config.Role.EffortFor)
	// EffortInPrompt: the agent's kind sets the effort only at launch (its
	// effort args) and this round's Effort differs from the role's, so a
	// running session cannot switch to it; the prompt asks for it in words.
	EffortInPrompt bool
	// NotesPath is the repository notes file: the judge reads it first and
	// rewrites it at the end of a round that taught something durable. ""
	// = no notes, and the prompts leave the notes fields out. The judge
	// prompts pass it and the fields below as `notes`, `notes_dir`,
	// `notes_harness`, `notes_lock` and `notes_unlock` in the <magnum>
	// block; the steps are the skill's.
	NotesPath string
	// NotesDir is the harness directory next to NotesPath and NotesLock the
	// lock the judge holds while it rewrites the notes (NotesFiles; derived
	// from NotesPath when empty). NotesLockCommand and NotesUnlockCommand
	// are the shell lines that take and release it (NotesLockLine,
	// NotesUnlockLine; always derived).
	NotesDir, NotesLock                  string
	NotesLockCommand, NotesUnlockCommand string
	// NotesParts is the round's frozen copy of the notes, in parts
	// (FreezeNotes): the judge prompts render it as `notes_parts`, the
	// copy, its size and one command per part, with the sentence that asks
	// for one part per tool call; zero = no notes to read (none yet, or
	// empty), and the field is left out.
	NotesParts NotesParts
	// NotesRereadCommand prints the parts of the live notes file
	// (NotesRereadLine; always derived from NotesPath): rendered as
	// `notes_reread` beside `notes_lock`, which the judge runs once it holds
	// the lock, before it merges, since the frozen copy can be older.
	NotesRereadCommand string
	// NotesHarness names the harness directory's entries (sorted; a
	// directory ends in "/"), at most NotesHarnessMax of them, so the judge
	// sees scripts the notes no longer mention; NotesHarnessMore counts the
	// rest.
	NotesHarness     []string
	NotesHarnessMore int
	// NotesMaxLine is [notes] max_line: a notes line longer than this many
	// characters marks the repository for a curation. The judge prompts that
	// rewrite the notes (not the own pass, which writes none) pass it as
	// `notes_max_line` and ask the judge to keep each line within it; 0 =
	// unknown, and they leave both out.
	NotesMaxLine int

	// Re-review / recovery.
	PreviousReviewID int64
	PreviousEvent    string
	PreviousHeadSHA  string
	Since            string // RFC3339: read every comment since then
	// ForcePushed (rereview, recovery): PreviousHeadSHA is no longer in the
	// branch, so the judge reviews the full PR diff again.
	ForcePushed bool
	// ColdJudge (recovery): the judge started fresh on purpose, because its
	// conversation's prompt cache had gone cold or its session served its
	// max_session_rounds (pipeline.RoundInput.ColdJudge), not because its
	// session was lost: the earlier reviews cover the PR up to
	// PreviousHeadSHA, so the own pass reads the commits since (unless
	// ForcePushed or BaseMerged says otherwise).
	ColdJudge bool
	// FullPass (recovery): a scheduled full pass ([pipeline]
	// full_pass_every; pipeline.RoundInput.FullPass): every session started
	// fresh, and the judge reviews the full PR diff again as a first review
	// does, then decides every earlier thread under the reply contract; a
	// finding the earlier reviews missed ends its title with `(missed
	// earlier)`, and the body is headed as a full pass. Rendered as
	// `full_pass: true` and one instruction, only then.
	FullPass bool
	// AuditFile (recovery): an audit pass ([pipeline] audit_every;
	// pipeline.RoundInput.Audit): audit.json in the report directory lists
	// AuditAreas areas of the PR's evidence map (unknown or stale ones, the
	// riskiest first, and an earlier probe to run again; PR content, so
	// never in the prompt), which the judge probes through their real entry
	// points with a control before the re-review; an unknown area is a lead,
	// never a finding. Rendered as one instruction, only then; "" = none.
	AuditFile  string
	AuditAreas int
	// HoldApproval (rereview, recovery): the round cannot approve
	// ([pipeline] approve_after_full_pass; pipeline.RoundInput.HoldApproval):
	// NoFindingsEvent is COMMENT, a clean verdict posts as a comment, and a
	// full pass of the whole PR follows before the approval. Rendered as
	// one instruction, with the body line a clean verdict adds, only then.
	HoldApproval bool
	// NoApproval (initial, rereview, recovery, continue): why the round
	// cannot approve although its identity would (pipeline.RoundInput:
	// NoApproval, the gates decided at dispatch, else CIGate's refusal when
	// the prompt is written), in a few fixed words that never carry PR text
	// ("the PR changes its own workflows or actions"); NoFindingsEvent is
	// then COMMENT. Rendered as one instruction beside the events, only
	// then; "" = none.
	NoApproval string
	// NoRereview: magnum will not pick up the PR's next push by itself
	// (pipeline.RoundInput.NoRereview), with no reason, which could quote PR
	// text. The strict review's body (strict-voice) then says that the next
	// review must be requested, in place of the promise to review again.
	NoRereview bool
	// PreviousHeadShort is PreviousHeadSHA cut to 7 characters (always
	// derived; see textx.ShortSHA).
	PreviousHeadShort string
	// BaseMerged (rereview): the commits since PreviousHeadSHA merged a
	// branch in, usually the base, so PreviousHeadSHA..HeadSHA carries its
	// commits: the prompt compares the PR's own diff before and after.
	BaseMerged bool
	// DeltaCheck (rereview, recovery): the round is a delta check: the judge
	// alone reviews the commits since its last review, DeltaLines changed
	// code lines in the files DeltaFile lists (a JSON file in the report
	// directory, "" when it could not be written: the file names are PR
	// content); in a recovery its fresh session first reads its previous
	// review and threads. Rendered as `delta_check: true` and one
	// instruction, only then.
	DeltaCheck bool
	DeltaLines int
	DeltaFile  string
	// LocalRoundFile (rereview, recovery): the factory's local review round
	// of a fix's pushed head (local-round.json in the report directory, with
	// its reports' copies beside it: the factory's files, read as data). With
	// LocalCheck the round is a local check: the judge alone builds on that
	// round in place of fresh reviewers; without it, the file is the prior
	// round of a full re-review. Rendered as one instruction that names the
	// file, only then; no <magnum> field.
	LocalRoundFile string
	LocalCheck     bool
	// SameHead (rereview, recovery): the round re-reviews the head the
	// judge's last review covered (no new commits), the judge alone: the
	// prompt asks it to re-decide its earlier findings from the replies and
	// comments since, running no check that review already ran. Rendered as
	// one instruction, only then.
	SameHead bool
	// CIRed (rereview, recovery; with SameHead): a CI follow-up: a check of
	// the head failed after the judge's last review of it was prompted, so
	// that review did not see it. The prompt asks the judge to decide each
	// check `failing_checks` lists (a P1 broken build the PR causes, with
	// the failing example or step quoted, else an unrelated Checks line) and
	// to post exactly one review. Rendered as one instruction, only then; no
	// <magnum> field.
	CIRed bool
	// Replies (rereview, recovery; with SameHead): a reply round: Replies
	// replies came on the judge's review since it last read the threads,
	// with no new commits. When its verdict and event stay those of its
	// last review, the judge posts no review but answers in the threads
	// with PostRepliesCommand. 0 = not a reply round.
	//
	// PostRepliesCommand (PostRepliesLine, rendered as `post_replies`)
	// posts RepliesFile (<report dir>/replies.json, derived from ResultFile
	// when empty): every thread reply of the judge, alone in a reply round
	// or after its review in any round with an earlier review (Replies,
	// PreviousReviewID or PreviousHeadSHA set). Both always derived; empty
	// in a first review.
	Replies                         int
	RepliesFile, PostRepliesCommand string
	// StopThreads counts the threads of Threads marked Stop: the prompt
	// says not to reply there again.
	StopThreads     int
	MovedFrom       string // previous checkout path when the PR changed slots
	PreviousReviews []PreviousReview
	// Threads are the inline threads the reviewer login started on the PR,
	// each reply classified (re-review). Replies are PR content, so no
	// prompt prints them: magnum writes Threads to ThreadsFile and a prompt
	// names that file and ThreadSummary.
	Threads []ReviewThread
	// ThreadsFile is the JSON file holding Threads; "" = magnum did not read
	// the threads, and the judge reads the replies itself.
	ThreadsFile string
	// ThreadSummary counts Threads and their replies by class, e.g. "3
	// threads (1 resolved, 1 outdated); replies: 1 fixed, 1 not a bug; 1
	// thread without a reply".
	ThreadSummary string
	// FormerLogins are the logins (REST form) this PR's earlier reviews were
	// posted as before magnum moved it to ReviewerLogin (an identity
	// migration): their reviews and threads are the judge's own history,
	// while every new write goes as ReviewerLogin. Empty for most PRs.
	FormerLogins []string

	// Mode is the round's kind (initial, rereview or recovery), which the
	// own-pass prompt renders as `mode` (each other judge prompt serves one
	// kind and names it itself).
	Mode string
	// Phase is the judge's phase of a round that prompts it twice
	// ([pipeline] judge_own_pass = "parallel"): PhaseOwnPass for its own
	// pass, prompted with the reviewers, PhaseCandidates for judging their
	// reports once both ended; "" for a round with one judge prompt.
	// Rendered as `phase` only when set.
	Phase string
	// OwnFindings is the file the own pass writes (OwnFindingsFile in the
	// report directory) and the candidates phase starts from, rendered as
	// `own_findings`; "" outside a two-phase round. OwnFindingsMissing
	// (candidates phase): the own pass left no such file, or an empty one,
	// so the prompt asks for the pass now.
	OwnFindings        string
	OwnFindingsMissing bool
	// RestartedFrom (own pass): a push cut the judge's own pass on this
	// head short and the round restarted on HeadSHA; the prompt asks it to
	// reuse what still applies.
	RestartedFrom string
	// RelatedPRs is related.json in the report directory: the repository's
	// other open PRs, and those merged lately, that change the same paths
	// (numbers, URLs, heads, the shared paths and magnum's reviews of them;
	// never PR text), rendered as `related_prs`; "" when there is none, and
	// always in a blind replay.
	RelatedPRs string
	// StackedBelow and StackedAbove are the open PRs of the related set
	// (before related.json leaves out those an earlier review named)
	// stacked under this one, their head in HeadSHA's history, and on top
	// of it, HeadSHA in theirs, as git answers in the checkout (pipeline's
	// related step), by number. RelatedStack says both in words after
	// `related_prs` on its line (RelatedStackLine; always derived). With a
	// PR below, the own pass and the initial, rereview and recovery
	// prompts say in one line, related.json or not, that a finding only on
	// that PR's lines is that PR's (`outside_diff`).
	StackedBelow, StackedAbove []int
	RelatedStack               string
	// HistoryFile is history.json in the report directory: each file the PR
	// changes (at most 40, related_ignore's paths aside) with its last 8
	// commits on the base (pipeline.FilesHistory), rendered as `history` by
	// the own pass and the initial, rereview and recovery prompts; "" when
	// magnum wrote none (no file of the PR on the base, a continued turn, a
	// git failure).
	HistoryFile string
	// DocsFile is docs.json in the report directory: for each file the PR
	// changes (related_ignore's paths aside), the .md pages of the base
	// that name it, or else that name its directory (pipeline.BaseDocs:
	// page paths, never their text; at most 10 per path), rendered as
	// `docs` by the own pass and the initial, rereview and recovery
	// prompts; "" when no page names a changed path, and as for
	// HistoryFile.
	DocsFile string
	// TicketFile is ticket.md in the report directory: the Jira issue the
	// PR's title or head branch names (pipeline.TicketFile: its key, URL,
	// summary, status, type, priority, labels, parent, description and
	// requirement fields, the text as Jira gives it, never a comment or a
	// person), rendered as `ticket` by every judge prompt, the path only
	// (it is data); "" when [jira] is off, the PR names no issue, or the
	// read failed. A continued turn names the paused turn's file.
	TicketFile string
	// PrepassFile is prepass.json in the report directory, magnum's reading
	// of the PR's diff with git (pipeline.Prepass: the removed definitions
	// files outside the diff still name, the changed source files without a
	// test change, the body of each method a hunk changes, each added
	// file's closest existing sibling; or why it was skipped), rendered as
	// `prepass` by the own pass and the initial, rereview and recovery
	// prompts, which say to read it first, a method's body before its hunk,
	// each item a lead to check, never a finding by itself; "" in a
	// continued turn and without Git.
	PrepassFile string
	// Stakes is what the PR's repository puts at risk, as the operator's
	// config states it ([[repo]] or [[watch]] stakes;
	// config.Config.StakesFor), one line: the skill sizes each harm against
	// it, never against a stakes block in the checkout (PR content).
	// Rendered as `stakes` after `prepass` by the own pass and the initial,
	// rereview and recovery prompts; "" = unsaid, and they leave it out.
	Stakes string
	// Strict: the PR's author gets the strict review
	// (config.Config.StrictAuthor: outside the team_authors that applies,
	// no bot, not the operator); never in a local round. The own pass and
	// the initial, rereview and recovery prompts carry judge-shared.md's
	// strict-scope block (why first, every written convention; not in a
	// post-merge round, where a split or a ticket only adds noise), and the
	// initial, rereview, recovery and continue prompts its strict-voice
	// block (the body and a very polite voice); no <magnum> field.
	Strict bool
	// StrictHold: the operator's [pipeline] strict_hold is on, so a strict
	// review whose scope is split, redo or decision waits for his key. The
	// initial, rereview and recovery prompts then carry judge-shared.md's
	// strict-hold block (the scope verdict, --hold, the status held) and the
	// strict-scope block its scope definitions; false (the default) renders
	// neither, and the judge posts every strict review at once. Only with
	// Strict; no <magnum> field.
	StrictHold bool
	// MaxSimplifications is how many of claude-simplify's proposals the
	// judge posts at most, the most substantial first, as the operator's
	// config states it ([[repo]] or [pipeline] max_simplifications;
	// config.Config.MaxSimplificationsFor). Rendered in the simplification
	// rules of the initial, rereview and recovery prompts, which carry them
	// only with a usable claude-simplify report; 0 renders
	// config.DefaultMaxSimplifications (completed), never "at most 0".
	MaxSimplifications int
	// EvidenceFile is where the judge writes what it examined in the round
	// (EvidenceFile in the report directory, beside ResultFile): one entry
	// per behaviour it read or probed and one unknown entry per file of the
	// diff it reviewed that it did not read (pipeline.Evidence), rendered
	// as `evidence_file` beside
	// `result_file` by the initial, rereview, recovery and continue
	// prompts, the first three with the instruction; "" = none (the
	// pipeline always sets it).
	EvidenceFile string
	// EvidenceMap is the PR's evidence map (pipeline.EvidenceMapPath): what
	// the earlier rounds examined, merged by the engine, each entry read,
	// probed, skipped, unknown or stale (its file changed since), rendered
	// as `evidence` by the own pass and the initial, rereview and recovery
	// prompts, which say to read the unknown and stale areas first; "" when
	// the PR has none, in a continued turn and in a blind replay.
	EvidenceMap string
	// RepeatPaths is repeat-paths.json in the report directory
	// (pipeline.RepeatPathsFile): each path of the PR with posted P1 or P2
	// findings in three or more rounds, with those rounds, the findings'
	// titles and the earlier finding each "(in the fix for ...)" names,
	// rendered as `repeat_paths` by the own pass and the rereview and
	// recovery prompts; "" when no path qualifies, in a first review, a
	// continued turn, a blind replay and a local round.
	RepeatPaths string
	// FailingChecks is failing-checks.json in the report directory: the
	// head's failed CI checks as the poller last saw them (prs.ci_json:
	// name, workflow, state, time), rendered as `failing_checks` by the
	// initial, rereview and continue prompts; "" when none failed, when
	// the checks are another commit's, and in a blind replay. A file, as
	// check names come from the PR's workflows.
	FailingChecks string
	// ProjectChecks is the review's Checks line for the round's agent CLIs
	// whose sessions of its head ran without the PR's changes to the
	// project config they load from the checkout or, for a record of
	// residue (ProjectNote.Residue), without the checkout's files there that
	// the PR's commits do not change (the PR's ProjectNote of the kind names
	// the round's head): "Codex ran without the PR's AGENTS.md changes;
	// Claude ran without the PR's CLAUDE.md and .claude/ changes", for
	// residue "Claude ran without the checkout's .claude/ files, which the
	// PR's commits do not change" (projectChecks of projectCheckOf; magnum's
	// names of the paths, never a path the PR named), rendered as
	// `project_checks` by the initial, rereview and recovery prompts; ""
	// when none did. Set by NoteDeclinedProjects, each CLI only in a round
	// with a role of its kind.
	ProjectChecks string
}

// RelatedStackLine is JudgeData.RelatedStack, and the round.related event's
// words for the stacks: "#751 stacked below this PR; #753 above it", either
// half alone ("#753 stacked above this PR"); "" without either.
func RelatedStackLine(below, above []int) string {
	prs := func(nums []int) string {
		s := make([]string, len(nums))
		for i, n := range nums {
			s[i] = fmt.Sprintf("#%d", n)
		}
		return strings.Join(s, ", ")
	}
	switch {
	case len(below) > 0 && len(above) > 0:
		return prs(below) + " stacked below this PR; " + prs(above) + " above it"
	case len(below) > 0:
		return prs(below) + " stacked below this PR"
	case len(above) > 0:
		return prs(above) + " stacked above this PR"
	}
	return ""
}

// projectCheck says that the sessions of one agent CLI ran without the
// PR's changes to the named project paths: "Claude ran without the PR's
// CLAUDE.md changes" (the board's card adds how, ProjectSentences).
func projectCheck(cli, paths string) string {
	return cli + " ran without the PR's " + paths + " changes"
}

// projectCheckOf is projectCheck for record n, whose residue was no change
// of the PR's (ProjectNote.Residue: files left in the slot, uncommitted
// edits): "Claude ran without the checkout's .claude/ files, which the PR's
// commits do not change".
func projectCheckOf(n ProjectNote, cli, paths string) string {
	if n.Residue {
		return cli + " ran without the checkout's " + paths + " files, which the PR's commits do not change"
	}
	return projectCheck(cli, paths)
}

// projectChecks is JudgeData.ProjectChecks: the CLIs' projectCheckOf
// sentences as one Checks line.
func projectChecks(checks []string) string {
	return strings.Join(checks, "; ")
}

// Judge phases of JudgeData.Phase.
const (
	PhaseOwnPass    = "own_pass"   // the judge's own pass, while the reviewers work
	PhaseCandidates = "candidates" // the judge judges the reviewers' reports against its own pass
)

// OwnFindingsFile is the file the judge's own pass writes in the round's
// report directory (JudgeData.OwnFindings): its findings, their proofs and
// the checks it ran.
const OwnFindingsFile = "judge-own.md"

// EvidenceFile is the file the judge writes what it examined to, in the
// report directory next to its result file (JudgeData.EvidenceFile), and
// the name of the PR's merged evidence map above the per-head directories
// (JudgeData.EvidenceMap).
const EvidenceFile = "evidence.json"

// completed is d with its Reports (and LateReports, EarlierReports), notes fields, PreviousHeadShort,
// post-review line, RelatedStack and simplification cap
// (MaxSimplifications) completed (a copy; d is not modified).
func (d *JudgeData) completed() JudgeData {
	out := *d
	out.PreviousHeadShort = textx.ShortSHA(d.PreviousHeadSHA)
	if out.MaxSimplifications < 1 {
		out.MaxSimplifications = config.DefaultMaxSimplifications
	}
	if out.ReviewFile == "" && out.ResultFile != "" {
		out.ReviewFile = filepath.Join(filepath.Dir(out.ResultFile), PostReviewFile)
	}
	out.PostReviewCommand = PostReviewLine(out)
	out.DBLockCommand = DBLockLine(out.Magnum, out.Checkout, out.Role)
	out.RelatedStack = RelatedStackLine(d.StackedBelow, d.StackedAbove)
	out.RepliesFile, out.PostRepliesCommand = "", ""
	if d.Replies > 0 || d.PreviousReviewID != 0 || d.PreviousHeadSHA != "" {
		out.RepliesFile = cmp.Or(d.RepliesFile, filepath.Join(filepath.Dir(out.ResultFile), PostRepliesFile))
		out.PostRepliesCommand = PostRepliesLine(out)
	}
	out.Reports = make([]Report, len(d.Reports))
	out.LateReports, out.EarlierReports = nil, nil
	for i, r := range d.Reports {
		out.Reports[i] = r.completed()
		if r.Late {
			out.LateReports = append(out.LateReports, out.Reports[i].Label)
		}
		if r.Earlier != "" && !out.Reports[i].Missing {
			out.EarlierReports = append(out.EarlierReports, out.Reports[i])
		}
	}
	if out.NotesPath != "" {
		dir, lock := NotesFiles(out.NotesPath)
		out.NotesDir, out.NotesLock = cmp.Or(out.NotesDir, dir), cmp.Or(out.NotesLock, lock)
		out.NotesLockCommand, out.NotesUnlockCommand = NotesLockLine(out.NotesLock), NotesUnlockLine(out.NotesLock)
		out.NotesRereadCommand = NotesRereadLine(out.NotesPath)
	}
	return out
}

// Prompt modes of RoleData.Mode.
const (
	ModeInitial  = config.PromptInitial  // the role's first run for the PR
	ModeRereview = config.PromptRereview // a new head after the role's earlier run
	ModeRestart  = config.PromptRestart  // a push cut the role's turn short; the round restarted on the new head
)

// RoleData feeds the prompts of every non-judge session role (claude-review,
// claude-simplify, a droid or omp reviewer, ...): the union of what those
// prompts may use. Fields a template does not use may stay zero.
type RoleData struct {
	URL             string // the pull request
	Owner, Repo     string // repo is the name part, e.g. talkable
	Number          int
	HeadSHA         string // the commit under review (checked out, detached)
	PreviousHeadSHA string // the head of the role's previous run (rereview)
	BaseSHA         string // the merge base; `git diff <BaseSHA>..HEAD` is the PR's diff
	BaseRef         string // the base ref, e.g. origin/master or a stacked PR's parent branch
	ReportPath      string // where the role writes its report (its output, absolute)
	Model, Effort   string // the role's model and this round's effort (config.Role.EffortFor; claude-review passes it to /code-review)
	// EffortInPrompt: the agent's kind sets the effort only at launch and
	// this round's Effort differs from the role's (see JudgeData).
	EffortInPrompt bool
	Mode           string // ModeInitial, ModeRereview or ModeRestart
	Since          string // RFC3339: the role's previous run (rereview)
	// ForcePushed: PreviousHeadSHA is no longer in the branch (rereview).
	ForcePushed bool
	// BaseMerged: the commits since PreviousHeadSHA merged a branch in,
	// usually the base (rereview), so PreviousHeadSHA..HeadSHA carries its
	// commits: the prompt compares the PR's own diff before and after.
	BaseMerged bool
	// RestartedFrom is the head the role was reviewing when a push cut its
	// turn short (ModeRestart); HeadSHA is the new head.
	RestartedFrom string
	// NotesPath is the repository notes file the role reads first (hints from
	// earlier reviews of the repository); "" = no notes.
	NotesPath string
	// NotesParts is the round's frozen copy of the notes, in parts
	// (FreezeNotes; the fix job freezes its own): the claude reviewer
	// prompts and the fix prompt name the copy and give one command per
	// part, with the sentence that asks for one part per tool call; zero =
	// no notes to read, and they name none.
	NotesParts NotesParts
	// HistoryFile is history.json in the report directory, the changed
	// files' last commits on the base (see JudgeData.HistoryFile): the claude
	// reviewer prompts name it in one sentence; "" = none.
	HistoryFile string
	// DocsFile is docs.json in the report directory, the base's pages that
	// name the changed files (see JudgeData.DocsFile): the claude reviewer
	// prompts name it in one sentence; "" = none.
	DocsFile string
	// PrepassFile is prepass.json in the report directory, magnum's reading
	// of the PR's diff (see JudgeData.PrepassFile): the claude reviewer
	// prompts say to read it first, a changed method's body before its
	// hunk, each item a lead to check; "" = none.
	PrepassFile string
	// Stakes is what the PR's repository puts at risk, as the operator
	// states it (see JudgeData.Stakes): the claude reviewer prompts give it
	// in one sentence, to size each finding's harm against; "" = none.
	Stakes string
	// Strict: the PR's author gets the strict review (see
	// JudgeData.Strict): the claude reviewer prompts (initial, rereview,
	// restart) ask in one paragraph for broken stated rules, unused code,
	// parts outside the ticket and what the PR owns as findings, not style
	// (not in a post-merge round, as the judge's strict-scope block).
	Strict bool
	// EvidenceMap is the PR's evidence map, what the earlier rounds
	// examined (see JudgeData.EvidenceMap): the claude reviewer prompts say
	// to read its unknown and stale areas first; "" = none.
	EvidenceMap string
	// Blind: an evaluation replay (pipeline.RoundInput.Blind); the role
	// must not read reviews, comments or commits after HeadSHA.
	Blind bool
	// DescriptionFile is a local round's description.md (pipeline.Local):
	// the change's title and body, which no PR on GitHub holds yet. Only the
	// local reviewer prompt (claude-review-local.md) names it; "" = a round
	// of a PR on GitHub.
	DescriptionFile string
	// PostMerge: GitHub merged the PR before magnum reviewed HeadSHA
	// (pipeline.RoundInput.PostMerge); the prompts that name the PR say it
	// is merged and to review it anyway.
	PostMerge bool
	// Budget is the role's turn timeout in words ("40 minutes"): the
	// prompts tell the agent to end its turn with the report written
	// within it.
	Budget string
	// RunID is the run the prompt starts: the shipped prompts ask for its
	// marker, ReportMarker(RunID), as the report's first line, and a role
	// whose prompt names it has a report only when the report carries it.
	RunID string
	// Magnum is the magnum executable (the daemon's own, absolute; "" =
	// magnum on PATH), Checkout the checkout the role works in and Role its
	// name (Manager.RolePrompt fills it when empty). DBLockCommand is the
	// line the role runs its database commands through (DBLockLine, derived
	// from the three when empty; the fix job passes its own): the prompts
	// of the roles that run tests name it.
	Magnum, Checkout, Role, DBLockCommand string
	// The fix prompt's (Manager.FixPrompt; empty for every other role):
	// HeadRef is the PR's branch, which the fixer pushes to; ReviewURL the
	// review it fixes and ReviewFile that review's review.json (its event,
	// body and comments, as the judge posted it); ExternalFile the other
	// reviewers' open threads, review bodies and comments, which the fixer
	// handles after the review's findings ("" = magnum could not list
	// them); ReviewerLogin the login that posted the review, whose threads
	// the fixer answers; SkillPath the fix skill's startup copy, absolute.
	HeadRef, ReviewURL, ReviewFile, ExternalFile, ReviewerLogin, SkillPath string
	// FixReplyCommand is the line the fixer posts every reply through,
	// `magnum fix-reply` (FixReplyLine, derived from Magnum when empty for
	// every role, as DBLockCommand is; the fix job passes its own): only the
	// fix prompt names it.
	FixReplyCommand string
	// FixSyncCommand is the fix prompt's too: the line the fixer runs once
	// when GitHub rejects its push because the branch moved, `magnum
	// fix-sync` with the slot's checkout, the run's start head, the PR's
	// branch and its base (FixSyncLine), which replays the fixer's commits
	// onto a merge of the base the branch gained. Never derived, since only
	// the fix job knows the PR's base: "" = the prompt names no fix-sync.
	FixSyncCommand string
	// PushCommand and FixerLogin are the fix prompt's too, set for a fixer
	// that acts as a GitHub App of its own: the line it pushes with
	// (PushLine, `magnum push`; "" = `git push origin HEAD:<HeadRef>`, a
	// gh fixer's) and the login its commits, push and replies carry ("" =
	// the PR author's, a gh fixer's).
	PushCommand, FixerLogin string
	// HoldPush is the fix prompt's too: the factory's fix cycle runs its
	// local review on the fixer's commits before they go out (DECISIONS "A
	// fix cycle's local rounds"), so the prompt names no push line and asks
	// for the commits and the report alone: the fixer pushes, replies and
	// edits the description in a later turn of the cycle, which names the
	// push line then. false = today's prompt.
	HoldPush bool
	// RetakeShots is the fix prompt's too: the factory retakes the
	// screenshots of the PR's description that the fixer's commits made
	// untrue, so the prompt tells the fixer to list each under "## Stale
	// screenshots" (the fix skill's sections 5 and 7), never under Needs you,
	// and to leave its line in the description as it is. false = today's
	// prompt, whose skill leaves such a line to the author.
	RetakeShots bool
	// NoFindings is the fix prompt's too: the review found nothing and left
	// nothing open, so the fixer handles ExternalFile's unanswered items
	// alone, and merges the base when the PR conflicts with it (the fix job
	// starts on such a review only when one of the two waits).
	NoFindings bool
	// Polish is the fix prompt's too: the links of the review's optional
	// findings the run changes code for, each judged worth a fix, and no
	// other finding of it.
	Polish []string
	// NoReview is the fix prompt's too: magnum has not reviewed the PR's
	// head, in a repository magnum reviews only when you ask (the
	// factory's loop in a manual repository), so the prompt names no review,
	// review file or reviewer, and the fixer handles ExternalFile's
	// unanswered items alone, merging the base first when the PR conflicts
	// with it; no re-review of magnum's follows its push. The engine never
	// sets it: its prompts render as before.
	NoReview bool
	// OwnPR is the fix prompt's too: the PR's author is the operator, as
	// the fix job checked before it started (a PR the factory opened
	// counts: it opens them as the operator), so the fixer may edit the
	// PR's description as the fix skill's section 5 says. false = the
	// prompt grants no such edit, and the skill changes no description.
	OwnPR bool
	// TakeDefaults is the fix prompt's too: the fixer may take the clearly
	// smaller and safer option of an author's call by default and list it
	// under "## Defaults taken" (the fix skill's section 4, step 7), as the
	// factory's loop reads it. false = the prompt grants no default, and
	// every such call stays under Needs you (the engine's loop).
	TakeDefaults bool
	// ConflictBase, ConflictSHA, ConflictPaths and ConflictFiles are the fix
	// prompt's too (FixPrompt fills them from FixPromptInput): the PR
	// conflicts with its base branch ConflictBase, whose tip magnum fetched
	// is ConflictSHA, in ConflictFiles files, ConflictPaths the first of
	// them in plain path characters (at most maxConflictPaths; a path with
	// any other character is counted, never named); the fixer merges that
	// tip first, as the fix skill's base merge says. "" and none when the PR
	// merges its base cleanly, or magnum could not check.
	ConflictBase, ConflictSHA string
	ConflictPaths             []string
	ConflictFiles             int
	// MergeOnly, MergedBase and MergedSHA are the fix prompt's too: the run
	// merges the PR's parent alone (the conflict above) with no review to
	// fix; magnum merged the tip MergedSHA of the base MergedBase into the
	// PR before the run, so the head the fixer starts from is that merge.
	// false and "" otherwise.
	MergeOnly             bool
	MergedBase, MergedSHA string
	// KeptMerge and KeptTip are the fix prompt's too: a commit an earlier
	// turn made and did not push, which merges the tip KeptTip of
	// ConflictBase and is checked out as the head. "" otherwise.
	KeptMerge, KeptTip string
	// CIOnly and CIFile are the fix prompt's too: the run fixes the PR's
	// failed required CI (the engine's CI fix mode) from CIFile, the CI
	// reader's ci-failures.json beside the report (the failed jobs, their
	// failed steps and the end of their logs: the output of the PR's code
	// and its tests, data), with no finding or other reviewer's item to
	// answer; false and "" otherwise.
	CIOnly bool
	CIFile string
	// QAOnly, QAFile and QAEnv are the fix prompt's too: the run fixes the
	// bugs the factory's staging QA found on the staging environment QAEnv
	// (the factory's QA-only fix) from QAFile, qa-bugs.json beside the report
	// (each bug's class, acceptance check, page path, state and shot: the
	// factory's reading of the staging pages, data), with no finding or other
	// reviewer's item to answer; false and "" otherwise.
	QAOnly        bool
	QAFile, QAEnv string
	// WhiteboardSession is the whiteboard prompt's (Manager.WhiteboardPrompt;
	// empty for every other role, ReviewURL and ReviewFile its review as
	// for the fix prompt): the Whiteboard session of an earlier head of the
	// PR, which the writer moves to HeadSHA; "" = it creates the PR's first.
	WhiteboardSession string
}

// completed is d with DBLockCommand and FixReplyCommand derived when empty
// (a copy).
func (d RoleData) completed() RoleData {
	d.DBLockCommand = cmp.Or(d.DBLockCommand, DBLockLine(d.Magnum, d.Checkout, d.Role))
	d.FixReplyCommand = cmp.Or(d.FixReplyCommand, FixReplyLine(d.Magnum))
	return d
}

// FixReplyLine is the line the fixer posts each of its replies through
// (RoleData.FixReplyCommand): `magnum fix-reply` of the daemon's binary
// (else magnum on PATH), shell-quoted; the fixer adds `--comment <id>` or
// `--issue` and passes the reply on stdin. The command signs the reply
// with postreview.FixReplyMarker, by which magnum tells the fixer's replies
// from the author's own.
func FixReplyLine(magnum string) string {
	return shellLine([]string{cmp.Or(magnum, "magnum"), "fix-reply"})
}

// FixSyncLine is the line the fixer runs when GitHub rejects its push
// because the branch moved (RoleData.FixSyncCommand): `magnum fix-sync`
// of the daemon's binary (else magnum on PATH) with the fixer's checkout
// (the slot's path, so the line replays there wherever the fixer's shell
// stands, as DBLockLine's does; "" leaves it out, and the command takes
// the git work tree it runs in), the run's start head (from), the PR's
// branch and its base branch, each shell-quoted. The command replays the
// fixer's commits onto the branch's new tip when the branch gained only
// merges of the base, and changes nothing otherwise.
func FixSyncLine(magnum, checkout, from, branch, base string) string {
	args := []string{cmp.Or(magnum, "magnum"), "fix-sync"}
	if checkout != "" {
		args = append(args, "--checkout", checkout)
	}
	return shellLine(append(args, "--from", from, "--branch", branch, "--base", base))
}

// PushLine is the line a fixer App pushes with (FixPromptInput.PushCommand):
// `magnum push` of the daemon's binary (else magnum on PATH) with the
// fixer's checkout (the slot's path, so the line pushes from there wherever
// the fixer's shell stands, as DBLockLine's does; "" leaves it out, and the
// command takes the git work tree it runs in) and the PR's base as the
// cycle reads it (--base, which wins over the pane's MAGNUM_BASE_BRANCH, set
// when the pane was made; "" leaves it out), each shell-quoted. The
// command reads the PR's branch and repository from the pane's env and
// pushes HEAD there alone, with a lease, as the App.
func PushLine(magnum, checkout, base string) string {
	args := []string{cmp.Or(magnum, "magnum"), "push"}
	if checkout != "" {
		args = append(args, "--checkout", checkout)
	}
	if base != "" {
		args = append(args, "--base", base)
	}
	return shellLine(args)
}

// PushLineCI is PushLine for a CI fix's push (the engine's CI fix mode):
// with --ci, which refuses a change to CI config.
func PushLineCI(magnum, checkout, base string) string {
	return PushLine(magnum, checkout, base) + " --ci"
}

// FixPromptInput is what the fix job knows beyond the PR, the role and the
// run that FixPrompt reads: the PR's branch (HeadRef), the review it fixes
// (ReviewURL, its review.json ReviewFile and ReviewerLogin, the login that
// posted it), the file of the other reviewers' open items (ExternalFile,
// external-threads.json beside the report; "" = none, the prompt then
// names no such file), the line the fixer runs its database commands
// through (DBLockCommand, DBLockLine; "" = derived without a checkout),
// the line it posts every reply through (FixReplyCommand, FixReplyLine;
// "" = magnum on PATH), the line it runs when a push is rejected because
// the branch moved (FixSyncCommand, FixSyncLine; "" = none, the prompt
// then names no such line), for a fixer App the line it pushes with and
// the login it acts as (PushCommand, PushLine, and FixerLogin; "" = a gh
// fixer, which pushes with git push as the author), whether the review found nothing, leaving the
// fixer the external file's items and the base merge alone (NoFindings),
// whether magnum has not reviewed the head at all, in a manual repository,
// leaving the fixer the same with no review named (NoReview; the factory's
// alone),
// whether the PR is the operator's own, which lets the fixer edit its
// description (OwnPR; RoleData.OwnPR), the job's frozen copy of the repository notes in parts (NotesParts,
// FreezeNotes beside the report; zero = none), which the fixer reads and
// never edits, and the PR's conflict with its base, which the fixer merges
// first: the base branch (ConflictBase), the tip of it magnum fetched
// (ConflictSHA; "" = no conflict, or magnum could not check) and the
// conflicting paths (ConflictPaths, as git names them).
type FixPromptInput struct {
	HeadRef, ReviewURL, ReviewFile, ExternalFile, ReviewerLogin, DBLockCommand, FixReplyCommand string
	FixSyncCommand, PushCommand, FixerLogin                                                     string
	NoFindings, NoReview                                                                        bool
	// Polish are the links of the review's optional findings the run is on,
	// each judged worth a fix; nil: a run on the whole review.
	Polish                    []string
	NotesParts                NotesParts
	ConflictBase, ConflictSHA string
	ConflictPaths             []string
	OwnPR                     bool
	// TakeDefaults: the fixer may take a call's safer option by default
	// (RoleData.TakeDefaults).
	TakeDefaults bool
	// MergeOnly: the run merges the PR's parent alone (the conflict above),
	// with no review, finding or other reviewer's item. MergedBase and
	// MergedSHA are the base whose tip magnum merged into the PR before the
	// run ("" = none): the head the fixer starts from is that merge.
	MergeOnly             bool
	MergedBase, MergedSHA string
	// KeptMerge: the commit of an earlier turn, never pushed, that merges the
	// tip KeptTip of ConflictBase already (ConflictSHA, or an earlier tip);
	// the checkout is at it ("" = none).
	KeptMerge, KeptTip string
	// CIOnly: the run fixes the PR's failed required CI from CIFile,
	// ci-failures.json beside the report, which the fix job wrote (the CI
	// reader's: data, the output of the PR's code and its tests), and
	// replies in no thread.
	CIOnly bool
	CIFile string
	// QAOnly: the run fixes the bugs the factory's staging QA found on the
	// environment QAEnv from QAFile, qa-bugs.json beside the report, which
	// the factory wrote (data), and replies in no thread.
	QAOnly        bool
	QAFile, QAEnv string
	// HoldPush: the run's push waits for the factory's local review of its
	// commits (RoleData.HoldPush).
	HoldPush bool
	// RetakeShots: the factory retakes the screenshots of the PR's
	// description that the run's commits made untrue, which the fixer lists
	// as stale (RoleData.RetakeShots).
	RetakeShots bool
}

// maxConflictPaths bounds the conflicting paths the fix prompt names: the
// prompt is one paragraph, and the fixer reads the rest from `git status`.
const maxConflictPaths = 20

// plainPathRe is a path the fix prompt may name: plain path characters
// only, so nothing of a file's name but the name reaches the prompt.
var plainPathRe = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,200}$`)

// conflictPaths are the paths of paths the fix prompt names: the first
// maxConflictPaths in plain path characters (plainPathRe).
func conflictPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if len(out) < maxConflictPaths && plainPathRe.MatchString(p) {
			out = append(out, p)
		}
	}
	return out
}

// FixPrompt renders the fix role's prompt (its initial prompt, fix.md by
// default) for run, a run of that role on pr (NewRun, kind store.RunFix):
// RoleData with the PR's URL and number, the run's target as HeadSHA, its
// report path and id, in's fields and the fix skill's startup copy as
// SkillPath (config.RoleSkillPath, Config.SkillFile). It never carries PR
// text. A role that is not a fix role, or a run without a report path, is
// an error.
func (m *Manager) FixPrompt(pr store.PR, role Role, run store.Run, in FixPromptInput) (string, error) {
	spec, ok := m.roleSpec(role)
	if !ok || !spec.Fix {
		return "", fmt.Errorf("agents: fix prompt pr %d: %q is not a fix role", pr.Number, role)
	}
	report := store.Deref(run.ReportPath)
	if report == "" {
		return "", fmt.Errorf("agents: fix prompt pr %d: run %s has no report path", pr.Number, run.ID)
	}
	d := RoleData{
		URL: pr.URL, Number: pr.Number, HeadSHA: cmp.Or(run.TargetSHA, pr.HeadSHA), ReportPath: report, RunID: run.ID,
		HeadRef: in.HeadRef, ReviewURL: in.ReviewURL, ReviewFile: in.ReviewFile, ExternalFile: in.ExternalFile, ReviewerLogin: in.ReviewerLogin,
		DBLockCommand: in.DBLockCommand, FixReplyCommand: in.FixReplyCommand, SkillPath: m.d.Config.SkillFile(config.RoleSkillPath(spec, m.d.Layout)),
		FixSyncCommand: in.FixSyncCommand, PushCommand: in.PushCommand, FixerLogin: in.FixerLogin, NoFindings: in.NoFindings, Polish: in.Polish, NoReview: in.NoReview,
		NotesParts: in.NotesParts, OwnPR: in.OwnPR, MergeOnly: in.MergeOnly, CIOnly: in.CIOnly && in.CIFile != "", CIFile: in.CIFile, HoldPush: in.HoldPush,
		RetakeShots: in.RetakeShots, TakeDefaults: in.TakeDefaults, QAOnly: in.QAOnly && in.QAFile != "", QAFile: in.QAFile, QAEnv: in.QAEnv,
	}
	if in.MergedSHA != "" {
		d.MergedBase, d.MergedSHA = in.MergedBase, in.MergedSHA
	}
	if in.ConflictSHA != "" {
		d.ConflictBase, d.ConflictSHA = in.ConflictBase, in.ConflictSHA
		d.ConflictPaths, d.ConflictFiles = conflictPaths(in.ConflictPaths), max(len(in.ConflictPaths), 1)
		d.KeptMerge, d.KeptTip = in.KeptMerge, in.KeptTip
	}
	return m.RolePrompt(spec, config.PromptInitial, d)
}

// WhiteboardPromptInput is what the whiteboard job knows beyond the PR, the
// role and the run that WhiteboardPrompt reads: the PR's repository (Owner,
// Repo), the slot's checkout the whiteboard's code views read (Checkout,
// absolute), the base ref the writer takes the merge base from (BaseRef,
// e.g. origin/master), the review magnum posted on the head (ReviewURL and
// its review.json ReviewFile) and the Whiteboard session of an earlier head
// (Session; "" = none yet).
type WhiteboardPromptInput struct {
	Owner, Repo, Checkout, BaseRef, ReviewURL, ReviewFile, Session string
}

// WhiteboardPrompt renders the whiteboard role's prompt (its initial
// prompt, whiteboard.md by default) for run, a run of that role on pr
// (NewRun, kind store.RunWhiteboard): RoleData with the PR's URL, name and
// number, the run's target as HeadSHA, its report path and id, and in's
// fields. It never carries PR text: the writer reads the PR's title with gh.
// A role that is not a whiteboard role, a run without a report path or an
// input without a checkout is an error.
func (m *Manager) WhiteboardPrompt(pr store.PR, role Role, run store.Run, in WhiteboardPromptInput) (string, error) {
	spec, ok := m.roleSpec(role)
	if !ok || !spec.IsWhiteboard() {
		return "", fmt.Errorf("agents: whiteboard prompt pr %d: %q is not a whiteboard role", pr.Number, role)
	}
	report := store.Deref(run.ReportPath)
	switch {
	case report == "":
		return "", fmt.Errorf("agents: whiteboard prompt pr %d: run %s has no report path", pr.Number, run.ID)
	case in.Checkout == "":
		return "", fmt.Errorf("agents: whiteboard prompt pr %d: no checkout to read the code from", pr.Number)
	}
	return m.RolePrompt(spec, config.PromptInitial, RoleData{
		URL: pr.URL, Owner: in.Owner, Repo: in.Repo, Number: pr.Number, HeadSHA: cmp.Or(run.TargetSHA, pr.HeadSHA),
		BaseRef: in.BaseRef, Checkout: in.Checkout, ReportPath: report, RunID: run.ID,
		ReviewURL: in.ReviewURL, ReviewFile: in.ReviewFile, WhiteboardSession: in.Session,
	})
}

// ShellData feeds a shell role's line (ShellLine): the role's command
// template, or a full-line .sh prompt template. Every value is shell-quoted
// when needed before it is substituted, because the result is typed into a
// shell.
type ShellData struct {
	Title      string   // the pane title, e.g. "PR #729 codex-review - talkable"; "" = no title prefix
	Command    string   // the role's command template ("" = role.Command)
	Args       []string // the role's args (nil = role.Args)
	Capture    string   // the role's capture ("" = role.Capture)
	ReportPath string   // the role's output, absolute
	Marker     string   // the done marker, DoneMarker(runID); [A-Za-z0-9._-]+
	BaseRef    string   // e.g. origin/master, or the parent branch of a stacked PR
	// BaseSHA is the merge base of HeadSHA and the base; "" when unknown.
	// Unlike BaseRef it does not move when the base branch gains commits,
	// so `codex review --base {{if .BaseSHA}}{{.BaseSHA}}{{else}}{{.BaseRef}}{{end}}`
	// reviews exactly the PR's diff.
	BaseSHA string
	HeadSHA string
	URL     string
	// Model and Effort are the role's model and its effort for the round
	// (config.Role.EffortFor); "" = the role's model and effort.
	// codex-review's command passes Effort as a config override.
	Model, Effort string
	// MCPOff are the args that keep configuration out of the session of
	// the role's tool kind (config.Kind.ConfigOffArgs): the MCP servers of
	// the Codex config (mcp_off), and the checkout's project config (Codex's
	// .codex/, Claude's .claude/ and .mcp.json) when the PR changes it
	// (project_untrust), else Codex's servers under project_mcp "off";
	// codex-review's command passes them after its effort.
	// Manager.ShellLine fills it when nil.
	MCPOff []string
	// ToolOutput are the args that raise the most tokens of one tool
	// call's output the role's tool kind keeps (config.Kind.ToolOutputArgs,
	// its tool_output_limit; codex: -c tool_output_token_limit=65536), as
	// its sessions get them; codex-review's command passes them after its
	// effort. Manager.ShellLine fills it when nil.
	ToolOutput []string
	// FullAccess are the args that run the role's tool kind without its
	// sandbox and give it the kind's rules (config.Kind.FullAccessArgs, its
	// full_access and full_access_rules; codex: -c
	// sandbox_mode="danger-full-access" and -c developer_instructions=<the
	// rules>); codex-review's command passes them after its effort, and a
	// command that leaves them out runs in the tool's own sandbox.
	// Manager.ShellLine fills it when nil.
	FullAccess []string

	// RunID and ExtraArgs keep full-line templates written for the old
	// codex_review.sh data working: RunID is Marker without its
	// MAGNUM_DONE_ prefix (or, when Marker is empty, sets it), ExtraArgs
	// defaults to Args.
	RunID     string
	ExtraArgs []string

	// Template is the resolved full-line template of a role with Prompt
	// (config.Config.RolePrompt(role, config.PromptInitial)); nil = resolve
	// role.Prompt among the embedded defaults. Manager.ShellLine fills it
	// from the configuration. Not a template variable.
	Template *config.Prompt
	// Checkout is the PR's checkout the line runs in, whose project config
	// Manager.ShellLine compares with BaseSHA (else BaseRef), and whose
	// databases DBLockCommand locks; "" = unknown, nothing kept out and
	// db-lock takes the git work tree it runs in. Not a template variable.
	Checkout string
	// Magnum is the magnum executable DBLockCommand runs (the daemon's own,
	// absolute; "" = magnum on PATH; Manager.ShellLine fills it from the
	// layout when empty). Not a template variable.
	Magnum string
	// DBLockCommand is the line a command that touches the checkout's
	// databases runs through, as RoleData's, with the run (ShellDBLockLine
	// from Magnum, Checkout, the role's name and RunID when empty:
	// `magnum db-lock --checkout <slot> --role <role> --run <run> --`, the
	// run token StopShell looks for): codex-review's command runs
	// `{{.DBLockCommand}} codex review ...`, so its specs take turns with
	// the other roles'. It is a ready shell line: nothing quotes it again.
	DBLockCommand string
}

const donePrefix = "MAGNUM_DONE_"

// DoneMarker is the line a shell role's line prints when its command
// finished, followed by the command's exit status ("<marker> 0").
func DoneMarker(runID string) string { return donePrefix + runID }

// doneFormat is the printf format a shell line ends with: the marker on a
// line of its own with the exit status of the command before it.
func doneFormat(marker string) string { return marker + " %d" }

// ReportMarker is the line a role's report starts with to say which run
// wrote it (`<!-- magnum:run=<runID> -->`, an HTML comment Markdown does not
// show): report paths are per head, not per run, so a reviewer that kept
// working after its run ended can write where a later run on the same head
// looks. The reviewer prompts ask for it (RoleData.RunID), and a shell
// role's line with capture "stdout" prints it before the output it tees
// into the report (ShellLine).
func ReportMarker(runID string) string { return "<!-- magnum:run=" + runID + " -->" }

// reportMarkerLine matches a ReportMarker line.
var reportMarkerLine = regexp.MustCompile(`^<!-- magnum:run=([A-Za-z0-9._-]+) -->$`)

// ReportRun reads the run a report's ReportMarker names, on its first line
// that is not blank (a byte-order mark aside), and returns the report after
// that line; a report whose first line is no marker returns "" and itself.
func ReportRun(report []byte) (runID string, rest []byte) {
	b := bytes.TrimLeft(bytes.TrimPrefix(report, []byte("\ufeff")), " \t\r\n")
	line, after, _ := bytes.Cut(b, []byte("\n"))
	m := reportMarkerLine.FindSubmatch(bytes.TrimSpace(line))
	if m == nil {
		return "", report
	}
	return string(m[1]), after
}

// CommandAnchor is text that only the pane's echo of a shell line built
// with marker contains (the done printf's format, which the output shows
// with a number instead): pane text after it is the command's output.
func CommandAnchor(marker string) string { return doneFormat(marker) }

var markerSafe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// filled completes d from the role: Command, Args and Capture when unset,
// Marker/RunID/ExtraArgs from each other and DBLockCommand from Magnum,
// Checkout, the role's name and RunID (ShellDBLockLine: the run token).
func (d ShellData) filled(role config.Role) ShellData {
	if d.Command == "" {
		d.Command = role.Command
	}
	if d.Args == nil {
		d.Args = role.Args
	}
	if d.Capture == "" {
		d.Capture = role.Capture
	}
	if d.Model == "" {
		d.Model = role.Model
	}
	if d.Effort == "" {
		d.Effort = role.Effort
	}
	if d.Marker == "" && d.RunID != "" {
		d.Marker = DoneMarker(d.RunID)
	}
	if d.RunID == "" {
		d.RunID = strings.TrimPrefix(d.Marker, donePrefix)
	}
	if d.ExtraArgs == nil {
		d.ExtraArgs = d.Args
	}
	d.DBLockCommand = cmp.Or(d.DBLockCommand, ShellDBLockLine(d.Magnum, d.Checkout, role.Name, d.RunID))
	return d
}

// shellSafe checks d and returns it with every value shell-quoted.
func (d ShellData) shellSafe() (ShellData, error) {
	if !markerSafe.MatchString(d.Marker) {
		return d, fmt.Errorf("shell line: done marker %q must match %s", d.Marker, markerSafe)
	}
	if d.RunID != "" && !markerSafe.MatchString(d.RunID) {
		return d, fmt.Errorf("shell line: run id %q must match %s", d.RunID, markerSafe)
	}
	if strings.ContainsFunc(d.Title, unicode.IsControl) {
		return d, fmt.Errorf("shell line: title %q has control characters", d.Title)
	}
	quoteAll := func(in []string) []string {
		if in == nil {
			return nil
		}
		out := make([]string, len(in))
		for i, a := range in {
			out[i] = shellQuote(a)
		}
		return out
	}
	out := ShellData{
		Command: d.Command, Capture: d.Capture, Marker: d.Marker, RunID: d.RunID,
		Args: quoteAll(d.Args), ExtraArgs: quoteAll(d.ExtraArgs),
		ReportPath: quoteNonEmpty(d.ReportPath), BaseRef: quoteNonEmpty(d.BaseRef), BaseSHA: quoteNonEmpty(d.BaseSHA),
		HeadSHA: quoteNonEmpty(d.HeadSHA), URL: quoteNonEmpty(d.URL), Title: quoteNonEmpty(d.Title),
		Model: quoteNonEmpty(d.Model), Effort: quoteNonEmpty(d.Effort), MCPOff: quoteAll(d.MCPOff), ToolOutput: quoteAll(d.ToolOutput),
		FullAccess:    quoteAll(d.FullAccess),
		DBLockCommand: d.DBLockCommand, // a quoted shell line already (DBLockLine)
	}
	return out, nil
}

// requireUsed refuses a template that uses an argument value d leaves empty
// (an empty value renders as nothing, which would shift the command's
// arguments, e.g. `--base` without a ref). Title, the args and Capture may
// be empty. A template that names both .BaseSHA and .BaseRef falls back
// from one to the other, so one of them is enough.
func (d ShellData) requireUsed(text string) error {
	uses := func(name string) bool { return strings.Contains(text, "."+name) }
	if uses("BaseSHA") && uses("BaseRef") {
		if d.BaseSHA == "" && d.BaseRef == "" {
			return errors.New("uses .BaseSHA and .BaseRef, which are both empty")
		}
	} else {
		for _, f := range [][2]string{{"BaseSHA", d.BaseSHA}, {"BaseRef", d.BaseRef}} {
			if f[1] == "" && uses(f[0]) {
				return fmt.Errorf("uses .%s, which is empty", f[0])
			}
		}
	}
	for _, f := range [][2]string{
		{"ReportPath", d.ReportPath}, {"HeadSHA", d.HeadSHA}, {"URL", d.URL}, {"Marker", d.Marker}, {"RunID", d.RunID},
	} {
		if f[1] == "" && uses(f[0]) {
			return fmt.Errorf("uses .%s, which is empty", f[0])
		}
	}
	return nil
}

// quoteNonEmpty is shellQuote, keeping "" empty (so `{{if .Title}}` works).
func quoteNonEmpty(s string) string {
	if s == "" {
		return ""
	}
	return shellQuote(s)
}

// ShellLine builds the one-line command typed into a shell role's pane
// (see RunShell). With role.Command set (the role's command template
// overridable by d.Command) the line is
//
//	[printf '\033]0;%s\007' <Title>; DISABLE_AUTO_TITLE=true; ]set -o pipefail; [{ printf '<ReportMarker(RunID)>\n'; [exec ]]<command> <args...>[; } | tee <ReportPath>]; printf '\n<Marker> %d\n' "$?"
//
// where <command> is the command template executed with d (every value
// shell-quoted, e.g. `{{.DBLockCommand}} codex review --base {{.BaseSHA}}`), the args
// (role.Args, or d.Args) are shell-quoted and appended, and the braces and
// the tee are there only for capture "stdout" (ReportPath is then
// required): the report starts with the run's ReportMarker, then the
// command's output. A command that begins with the db-lock line takes the
// place of the braces' subshell (exec), so its db-lock leads the pane's job,
// which a stop looks for (ownShell) and herdr-core names alone: zsh does so
// by itself, bash keeps the subshell in front. Any other command may be a
// function or a builtin, which exec cannot start. The optional
// prefix sets the pane's terminal title (OSC 0), which herdr's sidebar
// shows, and stops oh-my-zsh from resetting it after the command (its title
// hooks honour DISABLE_AUTO_TITLE at run time). pipefail makes the status
// the command's, not tee's; the final printf puts the marker on a line of
// its own (also after output without a trailing newline) followed by that
// status, which RunShell returns (config.Role.StatusOK judges it). With
// role.Prompt set instead, that full-line .sh template (d.Template, else the
// embedded default of that name) is rendered with d and must contain the
// marker (prompts/codex-review.sh shows the same ending). Marker must match
// [A-Za-z0-9._-]+; trailing newlines are trimmed.
func ShellLine(role config.Role, d ShellData) (string, error) {
	if !role.IsShell() {
		return "", fmt.Errorf("agents: shell line %s: not a shell role (kind %q)", role.Name, role.Kind)
	}
	d = d.filled(role)
	if d.Command == "" {
		return promptLine(role, d)
	}
	q, err := d.shellSafe()
	if err != nil {
		return "", fmt.Errorf("agents: shell line %s: %w", role.Name, err)
	}
	if d.Capture == config.CaptureStdout && d.ReportPath == "" {
		return "", fmt.Errorf("agents: shell line %s: capture stdout needs a report path", role.Name)
	}
	if err := d.requireUsed(d.Command); err != nil {
		return "", fmt.Errorf("agents: shell line %s: command: %w", role.Name, err)
	}
	cmd, err := render(role.Name+" command", d.Command, "", q)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cmd) == "" {
		return "", fmt.Errorf("agents: shell line %s: the command renders empty", role.Name)
	}
	var b strings.Builder
	if q.Title != "" {
		fmt.Fprintf(&b, `printf '\033]0;%%s\007' %s; DISABLE_AUTO_TITLE=true; `, q.Title)
	}
	b.WriteString("set -o pipefail; ")
	tee := d.Capture == config.CaptureStdout
	if tee {
		// The report starts with the run's marker (RunID is [A-Za-z0-9._-]+,
		// so it needs no quoting inside the format).
		fmt.Fprintf(&b, `{ printf '%s\n'; `, ReportMarker(q.RunID))
		if strings.HasPrefix(cmd, q.DBLockCommand+" ") {
			b.WriteString("exec ")
		}
	}
	b.WriteString(cmd)
	for _, a := range q.Args {
		b.WriteString(" " + a)
	}
	if tee {
		// stdout only: `codex review` prints its verdict there and the whole
		// transcript on stderr, which stays visible in the pane.
		b.WriteString("; } | tee " + q.ReportPath)
	}
	fmt.Fprintf(&b, `; printf '\n%s\n' "$?"`, doneFormat(q.Marker))
	return b.String(), nil
}

// promptLine renders a shell role's full-line .sh template.
func promptLine(role config.Role, d ShellData) (string, error) {
	p := d.Template
	if p == nil {
		if role.Prompt == "" {
			return "", fmt.Errorf("agents: shell line %s: the role has neither command nor prompt", role.Name)
		}
		embedded, err := (&config.Config{}).ResolvePrompt(role.Prompt)
		if err != nil {
			return "", fmt.Errorf("agents: shell line %s: %w", role.Name, err)
		}
		p = &embedded
	}
	if err := d.requireUsed(p.Text); err != nil {
		return "", fmt.Errorf("agents: shell line %s: %s: %w", role.Name, p.Name, err)
	}
	line, err := RenderPrompt(*p, d)
	if err != nil {
		return "", err
	}
	if !strings.Contains(line, d.Marker) {
		return "", fmt.Errorf("agents: shell line %s: %s must echo the done marker %s", role.Name, p.Name, d.Marker)
	}
	return line, nil
}

// shellProjectBase is ProjectBase for PR prID's shell line: base unless
// the PR is stacked on another branch than its repository's default; ""
// (the session leaves the project config out) when the registry cannot
// tell.
func (m *Manager) shellProjectBase(ctx context.Context, prID int64, base string) string {
	pr, err := m.d.Store.PRByID(ctx, prID)
	if err == nil {
		var repo store.Repo
		if repo, err = m.d.Store.RepoByID(ctx, pr.RepoID); err == nil {
			return ProjectBase(pr, m.withDefaultBranch(ctx, pr, repo), base)
		}
	}
	m.logErr(ctx, err, "agents: pr %d: cannot read its base branch, so its shell line leaves the project config out: %v", prID, err)
	return ""
}

// ShellLine is ShellLine with the role's full-line template (role.Prompt)
// resolved through the configuration (pipeline.prompts_dir, then the
// embedded defaults) unless d.Template is set, d.MCPOff, when nil,
// keeping out what a session of the role's tool kind must not load: the MCP
// servers and plugins of the Codex home (codexOff) and the PR's project config in
// d.Checkout (checkoutProject against d.BaseSHA, else d.BaseRef, or the
// default branch for a stacked PR: shellProjectBase; a rendered line
// records the decision for PR prID, recordProject), d.ToolOutput,
// when nil, the kind's tool output ceiling (config.Kind.ToolOutputArgs), as
// a session of the kind gets it, and d.FullAccess, when nil, the kind's
// args that run it without its sandbox and with its rules
// (config.Kind.FullAccessArgs). d.Magnum, when
// empty, is the daemon's own executable (the layout's), which d.DBLockCommand
// runs for the checkout and the role.
func (m *Manager) ShellLine(ctx context.Context, prID int64, role config.Role, d ShellData) (string, error) {
	d.Magnum = cmp.Or(d.Magnum, m.d.Layout.Binary())
	var project projectScope
	if k, ok := m.kindSpec(role.AgentKind()); ok {
		if d.MCPOff == nil {
			project = m.checkoutProject(ctx, role, d.Checkout, m.shellProjectBase(ctx, prID, cmp.Or(d.BaseSHA, d.BaseRef)), d.HeadSHA)
			servers, plugins := m.codexOff(role)
			d.MCPOff = k.ConfigOffArgs(servers, plugins, project.servers, project.paths, project.docsOff)
		}
		if d.ToolOutput == nil {
			d.ToolOutput = k.ToolOutputArgs()
		}
		if d.FullAccess == nil {
			d.FullAccess = k.FullAccessArgs()
		}
	}
	if d.Template == nil && role.IsShell() && role.Command == "" && d.Command == "" && role.Prompt != "" {
		p, err := m.d.Config.RolePrompt(role, config.PromptInitial)
		if err != nil {
			return "", fmt.Errorf("agents: shell line %s: %w", role.Name, err)
		}
		d.Template = &p
	}
	line, err := ShellLine(role, d)
	if err == nil {
		m.recordProject(ctx, prID, role, d.Checkout, project)
	}
	return line, err
}

var shellPlain = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote leaves plain words alone and single-quotes everything else,
// including a word starting with "=" (zsh expands =word to a command path).
func shellQuote(s string) string {
	if shellPlain.MatchString(s) && !strings.HasPrefix(s, "=") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
