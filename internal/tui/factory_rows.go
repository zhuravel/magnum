package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/waits"
)

// The data of the factory's home screen. The painter (factory_view.go) draws
// it and nothing else: the factory package turns its registry into these rows.

// FactoryGroup is the band of the home list a task sits in, by who it waits on.
type FactoryGroup int

const (
	// GroupNeedsYou holds the tasks that are stopped until the operator decides or acts.
	GroupNeedsYou FactoryGroup = iota
	// GroupWaits holds the tasks that wait on someone or something else.
	GroupWaits
	// GroupYours holds the open PRs from magnum's registry that magnum's
	// look leaves alone, or that magnum does not review (LEFT ALONE: a
	// baseline, a mute, a draft), your own and the published tasks' alike:
	// they ask nothing. The other PRs sit in GroupNeedsYou or GroupWaits by
	// what they wait on, fix off included (magnum still reviews them).
	GroupYours
	// GroupDone holds the tasks that finished today.
	GroupDone
)

// factoryGroupWords are the groups' words in the JSON of `magnum factory
// status --json`, by group: stable lowercase words that readers key on, as
// the headings name the groups (factoryGroupLabels).
var factoryGroupWords = [...]string{"needs_you", "waits_on_others", "left_alone", "done_today"}

// Word is the group's word for readers of the status JSON ("needs_you",
// "waits_on_others", "left_alone", "done_today"); "" for no group.
func (g FactoryGroup) Word() string {
	if g < 0 || int(g) >= len(factoryGroupWords) {
		return ""
	}
	return factoryGroupWords[g]
}

// WaitsOnYou is the Who of a blocker that is the operator: the one word the
// painter draws in yellow ("you:"), and the word the data writes for it
// (the factory's own wait on you is this constant).
const WaitsOnYou = "you"

// AgentWaitsOnYou is the state of an agent that waits on the operator, the
// only agent state drawn in yellow, as the painter and the factory's
// screen data both spell it.
const AgentWaitsOnYou = "waits on " + WaitsOnYou

// FactoryMark is the one-cell mark before a row: what the task is doing now.
type FactoryMark int

const (
	// MarkNeedsYou is drawn in yellow: the task is on the operator.
	MarkNeedsYou FactoryMark = iota
	// MarkWorking is the only moving mark: an agent works on the task.
	MarkWorking
	// MarkWaits marks a task that waits on someone or something else.
	MarkWaits
	// MarkDone marks a task that finished.
	MarkDone
)

// factoryMarkWords are the marks' words in the status JSON, by mark.
var factoryMarkWords = [...]string{"needs_you", "working", "waits", "done"}

// Word is the mark's word for readers of the status JSON ("needs_you",
// "working": an agent works on the row, "waits", "done"); "" for no mark.
func (m FactoryMark) Word() string {
	if m < 0 || int(m) >= len(factoryMarkWords) {
		return ""
	}
	return factoryMarkWords[m]
}

// FactoryRow is one task on the home list, one line.
//
// The fields after Help are optional extra forms of the text before them:
// the painter draws the form that fits the screen and falls back to the
// plain one when a form is empty.
type FactoryRow struct {
	ID int64
	// Key is what the task is called in the list: its Jira key, or its GitHub
	// number ("#4512") for a PR the operator wrote by hand. GitHub is the
	// PR's number, shown beside the Jira key on a wide screen.
	Key, GitHub, Title string
	// Repo is the repository the row is of ("owner/name"): the task's, or
	// your PR's. The painter draws it in a column of its own, unless the
	// title names one repository and every row is of it.
	Repo     string
	Group    FactoryGroup
	Mark     FactoryMark
	WaitsOn  []WaitsOn
	Move     string // the step the factory recommends; NeedsYou rows only
	Stagings []StagingCell
	Since    time.Time // when the task began to wait on this; zero = not shown
	Help     string    // the line under the rule while the row is selected
	// Began is the onset of the row's wait (spec 5.4): the time of the fact
	// that made it true, which no restart moves, and BeganWhat that fact
	// ("rev-ann approved", "pushed c0ffee1 after rev-ann's approval"); zero
	// and "" when the wait has none, so WAITED counts from Since. WAITED and
	// the order within a group take Began first (Waited); the digest's "new
	// for you" counts by Since.
	Began     time.Time
	BeganWhat string
	// Class is the class of the row's wait (waits.Class: one row of the
	// class table, "merge_yours", "ci_runs", "muted"), and Why its why
	// lines (waits.WhyLines, at most 3): whom it waits on since when with
	// its cause, why magnum did not do it or what the one who acts does
	// now, and what follows the move. The why panel under home's list draws
	// Why for the row under the cursor.
	Class string
	Why   []string
	// Lane is the lane of the wait of your own PR's row when it is the
	// factory's, as what waits on you names it (needyou.Item.From): "qa"
	// for its staging QA, "fix" for what its fix lane left you; "" for
	// magnum's review daemon's, and on a task's row.
	Lane string

	// Jira is the Jira key of a task keyed by its GitHub number, for the wide
	// screen's JIRA cell. Empty: the Key, unless the Key is the GitHub number.
	Jira string
	// JiraStatus is where the task's Jira issue stands, as the factory
	// daemon last read it; nil before the first try of its key, and on a
	// row of your own PR.
	JiraStatus *FactoryJiraStatus
	// MoveShort is Move on a narrow screen.
	MoveShort string
	// DeployFirst says the row's PR waits on your merge, changes a
	// migration and is on no staging (staging.DeployBeforeMerge): its move
	// is E, a staging deploy before the merge, which home's hints and its
	// card's offer first.
	DeployFirst bool
	// HelpShort and HelpLong are Help on a narrow and on a wide screen.
	HelpShort, HelpLong string
	// Frees is what frees a queued task ("frees when PR-12360 is pushed"):
	// the text of its last blocker on a 140-column screen ("copy: frees when
	// PR-12360 is pushed"), after the blocker's own text on a wide one; a
	// narrow one keeps the blocker's Short, or Frees when it has none.
	Frees string

	// CI, Findings and Approvals are the row's PR as magnum's registry tells
	// it, for the CI, FINDINGS and APPR columns: the head's CI and magnum's
	// last posted review as the board's CI and FINDINGS columns say them,
	// and the people's reviews GitHub counts. nil on a row without a PR, or
	// before magnum read the PR.
	CI        *CIInfo
	Findings  *FindingsInfo
	Approvals *FactoryApprovals

	// PR is the row's open PR in magnum's registry, which f, F, K, r, R, z,
	// M and U act on: on a row of your own PR, not a task (in any group but DONE
	// TODAY), whose ID is the negative of magnum's id of the PR, which no
	// task's has (yourPR); and on a task's row whose PR magnum read. nil on
	// a task's row without one.
	PR *FactoryPR

	// Asks are the requests the daemons hold of the row, as their
	// registries keep them (they survive a restart of the screen): of its
	// PR (magnum's by the payload's PR, the factory's fix kinds by theirs)
	// and of its task (the factory's task kinds by their task), each
	// pending or answered within the last 10 minutes, the newest first.
	// The row draws the most pressing of them, beside its PR's staging
	// deploys and the screen's own actions, as its one mark
	// (factory_marks.go).
	Asks []FactoryAsk
}

// The daemons a FactoryAsk is held by.
const (
	AskMagnum  = "magnum"
	AskFactory = "factory"
)

// FactoryAsk is a request one of the daemons holds of a row
// (FactoryRow.Asks).
type FactoryAsk struct {
	// Daemon is who holds it (AskMagnum, AskFactory) and ID its id there.
	Daemon string
	ID     int64
	// Noun is what it asks in the screen's words ("deploy", "fix",
	// "parent merge", "review", "retry"); Plan is the key that plans it
	// again for a plan's own dry run (E, P, c, enter) that no request of
	// its kind followed (a plan a y followed is no ask), "" for any other
	// request.
	Noun, Plan string
	// State is RequestPending, RequestDone or RequestFailed; At is when it
	// was queued, Ended when it was answered (zero while pending).
	State     string
	At, Ended time.Time
	// Words is the daemon's answer, its first line ("" while pending),
	// which ! says.
	Words string
	// Withdrawn says the CLI failed the request itself, since no daemon
	// answered its wake-up: nothing ran it, and no daemon refused it.
	// Expired says the daemon let it expire, older than its wait when it
	// came to it: nothing ran it, and no daemon refused it either.
	Withdrawn, Expired bool
	// Quiet says no key of the screens sends a request of its kind: one
	// the daemons send each other (the factory's fix_attention, its
	// re-review of a fix), or a command's. ! lists it, dim; it takes no row
	// mark, so it never hides what the row's own actions left there.
	Quiet bool
}

// yourPR reports whether r is a row of your own PR, not a task's: it has a
// PR and the negative of magnum's id of it.
func (r FactoryRow) yourPR() bool { return r.PR != nil && r.ID < 0 }

// Waited is since when r has waited, as WAITED counts it and a group
// orders its rows: its onset (Began), else its Since; zero when it has
// neither.
func (r FactoryRow) Waited() time.Time { return cmp.Or(r.Began, r.Since) }

// ShownWaited is since when the WAITED cell counts r (Waited); zero on a
// row in LEFT ALONE, on which nothing waits (spec rule 3: no since), and on
// a row without a time.
func (r FactoryRow) ShownWaited() time.Time {
	if r.Group == GroupYours {
		return time.Time{}
	}
	return r.Waited()
}

// FactoryPR is a row's open PR on the factory screen (your own PR's, or a
// task's), as magnum's registry tells it: what the row's keys go by.
type FactoryPR struct {
	// Ref names it as magnum's commands do ("owner/name#4512").
	Ref string
	// Fixing says magnum's fix loop runs on it.
	Fixing bool
	// Rereview says its fix loop (magnum's, or the factory's of a PR it
	// fixes) pushed and waits on magnum's re-review of the push: its fixer
	// rests until the review ends, so o opens the pane of magnum's review,
	// never the fixer's (`magnum open`'s rule). ReviewRuns says magnum's
	// round of that review runs now, at the loop's head: the footer offers
	// o then ("o pane of magnum's review"); while the review waits to start
	// it offers none, and o says why no pane opens.
	Rereview, ReviewRuns bool
	// FixOff says you switched it out of autofix (`magnum fix --off`).
	FixOff bool
	// RecreateDBs says the factory's fix of it failed to start 3 times in a
	// row because its fix copy's databases could not be reset, and no
	// claim of its fix runs now: D asks the factory to recreate them and
	// retry (`magnum fix --recreate-dbs`); on any other row D says why it
	// does nothing.
	RecreateDBs bool
	// KeptAttention is the attention the factory's fix loop of the PR kept
	// for you itself, which magnum's row of it does not hold (an ineligible
	// PR of a manual repository), in the words magnum would store, as the
	// board's PRBoardRow.KeptAttention; "" for none. d lifts it at the
	// factory, its question naming it, and Facts.AttentionSum is its digest.
	KeptAttention string
	// Off is why magnum's look leaves it alone (its verdict is off: a
	// baseline, fix off, a watch that leaves your PRs out), in its words;
	// "" when the look covers it. The row is drawn dim: it asks nothing.
	Off string
	// Restores says magnum's open of the PR (o) restores it in a slot,
	// which claims the slot and holds the PR for Hold ([daemon] open_hold):
	// o asks y/N first, as the board's does; false when it focuses a live
	// pane, which asks nothing.
	Restores bool
	Hold     time.Duration
	// Facts are what r, R, z, M and U go by, as magnum's registry tells
	// them; nil when the screen read none: the keys then refuse only what
	// the rest of the row tells, and magnum's daemon decides the rest.
	Facts *FactoryPRFacts
	// StagingDeploys are the PR's staging deploys magnum's daemon runs, or
	// ran in the last day, live ones first, each as its newest event left
	// it (engine.StagingDeployRecord, the records the board reads): the
	// task card draws them under STAGINGS, home's rows none. nil when the
	// screen read none.
	StagingDeploys []StagingDeploy
	// StagingEnvs are the staging envs the config names for the PR's
	// repository ([[factory.repo.staging]], config.Stagings), in its order:
	// on a row without staging cells (none read yet, or your own PR's, whose
	// the factory reads none of) E's chooser lists them, each not read yet,
	// and the review daemon plans them. nil: the repository has none.
	StagingEnvs []string
}

// FactoryPRFacts are what the board's row actions (review, fresh review,
// snooze, mute, unmute) know of a PR on the factory screen, read from
// magnum's registry, read only, and from its watch: the facts the board's
// refusals and y/N questions go by, so a key refuses where the board's does.
type FactoryPRFacts struct {
	// State is magnum's state of the PR ("reviewed", "reviewing"), GHState
	// GitHub's (OPEN, CLOSED, MERGED).
	State, GHState string
	// Head is the PR's head commit, Reviewed the head magnum reviewed last
	// ("" when never).
	Head, Reviewed string
	// Muted says the PR is muted (`magnum mute`, M); SnoozedUntil is when its
	// snooze ends (zero: not snoozed; `magnum snooze`, z).
	Muted        bool
	SnoozedUntil time.Time
	// CodexFlag is the PR's Codex flag in one cell ("" when not flagged, or
	// when a fallback judge reviews it): the review keys refuse it, as
	// `magnum review` does. JudgeNote says who that fallback judge is
	// ("Claude reviews this one"), as PRBoardRow.JudgeNote.
	CodexFlag, JudgeNote string
	// MergedUnreviewed says GitHub merged it before magnum reviewed its last
	// push; FlagDismissed that a mute dismissed that flag (M and U act on it).
	MergedUnreviewed, FlagDismissed bool
	// Replies counts the replies on magnum's review its judge has not
	// re-decided yet (store.PR.PendingReplies): r then has the judge alone
	// re-decide them, as the board's r does.
	Replies int
	// Autofix says the PR's watch starts fix loops by itself (autofix "own"
	// or "open"): the questions say what a key does to them.
	Autofix bool
	// AttentionKind is why magnum parked the PR in needs attention (its
	// recorded kind, as the board's PRBoardRow.AttentionKind; "" when it
	// does not need attention), and AttentionSum a digest of its stored
	// error, or, where magnum's row holds no attention, of the PR's
	// FactoryPR.KeptAttention (the board's PRBoardRow.AttentionSum; "" for
	// none): d marks what the fixer left done only for the fixer's calls or
	// a kept attention, and sends the digest as the attention you saw, which
	// `magnum fix --done` checks.
	AttentionKind, AttentionSum string
}

// FactoryApprovals is what the people's reviews of a PR say, as GitHub's
// merge gate counts them: Approved and Changes count the reviewers whose
// latest opinion is an approval or a changes request, Stale the approvals
// of an older commit than the head; Decision is GitHub's review decision
// (APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED; "" when the base branch
// requires no review). Wanted is how many approvals the base branch's rules
// ask for, as magnum last read them (waits.RulesFacts.Approvals), and
// RulesRead whether it read them (false: Wanted is not known): the APPR
// cell draws neither, the status JSON says them.
type FactoryApprovals struct {
	Approved, Changes, Stale int
	Decision                 string
	Wanted                   int
	RulesRead                bool
}

// Digest is what happened while the operator was away, shown until the next
// key. Since is when the operator was last seen. Done are the tasks that
// finished since then, one line each ("PR-12302 Remove old sync job · merged
// 21:15"), drawn under "DONE SINCE <day time>" in place of the DONE TODAY
// group; Chip is the chip line's segment ("away 14h: 2 done, 2 new for you"),
// in place of the done count.
type Digest struct {
	Since time.Time
	Done  []string
	Chip  string
}

// WaitsOn is one thing a task waits on. Who is "you" (WaitsOnYou), "agent", "CI", a
// login, "magnum", "memory", "usage", "copy" or "nothing"; What says why.
type WaitsOn struct {
	Who, What string
	OnYou     bool // the blocker is the operator: drawn in yellow, whatever Who says

	// Short and Long are What on a narrow and on a wide screen.
	Short, Long string

	// Since is when the step What names began, on a wait on the factory's
	// own work (a check's command, a copy's preparation, a QA server's
	// boot): the painter adds how long it has run after the text
	// ("precheck: jest · 3m"), from each frame's clock. Zero: no time.
	Since time.Time
}

// StagingCell is one staging server's column on a row. A cell of the
// review daemon's staging record carries its Facts, which the painter
// draws in internal/waits' words (EnvWord on the row, EnvLine a line on
// the task card), its age from the frame's clock; State then stays its
// state in the words below, which a staging QA overlay replaces (a qa
// state is drawn over the facts). A cell without Facts is drawn from
// State alone, one of
// "none", "outdated", "merging", "conflict", "ci", "ci-fail" (the staging
// branch's CI failed on the PR's own change), "deploying", "unconfirmed"
// (magnum's deploy of the head pushed, and its confirm step gave up on a
// deployment of it: pushed, unconfirmed), "qa", "qa-pass", "qa-fail",
// "latest" or "unknown", and for the factory's staging QA of a live head
// "qa-wait" (it waits to walk), "qa-skip" (you skipped it), "qa-accepted"
// (you accepted its bugs at the head) and "qa-you" (it needs you). Count is
// the progress of a "ci" or "qa" cell ("12/41", "4/9"), and the bugs of a
// "qa-fail" cell ("2"). Seen is when the factory's read first saw its
// state: a wide screen and the task card show its age, how long the state
// has stood as the reads tell it.
type StagingCell struct {
	Name, State, Count string
	Seen               time.Time

	// OnYou marks a conflict that is out of fix tries, which is on the
	// operator: the cell turns yellow.
	OnYou bool

	// Ran is staging's words for an "outdated" cell whose env ran the
	// head's migrations at the older commit it holds (staging.RanWords:
	// "holds 5e6f7a8, one commit behind; both migrations ran here"), which
	// satisfies the deploy before the merge; "" for any other. The task
	// card's STAGINGS block says them after the cell's state, one env a
	// line; a cell whose state is no longer outdated says none.
	Ran string

	// Facts are what the review daemon's staging record says of the PR on
	// this env, with what the factory adds (a deploy of the head that runs,
	// the PR's own migrations, whether it is on another env); nil for a
	// cell drawn from State alone. An env the record cannot tell is unknown
	// with Facts.Why ("magnum does not watch #4534", "the head moved since
	// the last read"). Nothing in them is relative to a clock: the painter
	// draws ages and clocks from its own.
	Facts *waits.EnvFacts
}

// ShownFacts are the facts the cell draws in internal/waits' words: nil
// for a cell drawn from its State alone, a staging QA overlay among them.
func (c StagingCell) ShownFacts() *waits.EnvFacts { return factsOf(c) }

// FactoryJiraStatus is where a task's Jira issue stands, as the factory
// daemon's last read of it that worked says it (its tracking row): the
// status's name ("In Review": one line of at most 64 bytes, without
// control or format characters; "" while no read worked, when LastError
// says why), Jira's category of it ("new", "indeterminate", "done"; "" for
// another word), since when the issue holds it (zero: not known), whether
// it has an assignee and whether that is you, when the read was (zero:
// none worked), when the last try was, and its failure ("" when it
// worked): a class of failure in fixed words, never ticket text. The row
// and its task card share one value: a painter reads it, never changes it.
// A failed try after the read (TriedAt after ReadAt), or DaemonDown, leaves
// facts that may no longer hold: the painters say so.
type FactoryJiraStatus struct {
	Name, Category          string
	Since                   time.Time
	Assigned, AssignedToYou bool
	// YouUnknown says the issue is assigned but not known to be you: the
	// read of your account failed after the issue answered, so
	// AssignedToYou is false without saying someone else has it.
	YouUnknown      bool
	ReadAt, TriedAt time.Time
	LastError       string
	// DaemonDown says no factory daemon runs to read the issue again: the
	// facts are as old as ReadAt.
	DaemonDown bool
}

// FactoryJiraPlan is the factory's plan of a move of a task's Jira issue
// at a milestone ("start", "published"), in its mode ("shadow": planned
// and never made): its outcome ("" while it waits for its read, else
// planned, already, assigned_other, no_transition, needs_fields,
// target_done or unread), the status it read (From) and the target (To),
// the transition it would take, the transitions Jira offers (none to the
// target), the failure of an unread plan (a class, never ticket text),
// when it began and when its read was; then what the factory saw after a
// planned move: Moved ("target", "elsewhere", "none"; "" before anything
// was seen), the status it moved to, when, and who moved it (MovedBy:
// "you", "other", "" unknown). The names are Jira's statuses and
// transitions, never a person's.
type FactoryJiraPlan struct {
	Milestone, Mode, Outcome string
	From, To, Transition     string
	Transitions              []string
	Cause                    string
	Begun, At                time.Time
	Moved, MovedTo, MovedBy  string
	MovedAt                  time.Time
}

// The data of the factory's cards (spec 9.C): the question card and its recap,
// the ready card, the task card and the new task form. The painters
// (factory_card.go) draw them and nothing else: the factory package builds
// them from its registry.

// QuestionCard is the agents' questions before coding, one at a time, and
// their recap. Questions are drawn in the order given; Current is the one on
// the card.
type QuestionCard struct {
	// TaskKey is the task's Jira key ("PR-12345") or its GitHub number.
	TaskKey, Title, Kind string
	Asked                time.Time // when the batch was asked
	Questions            []CardQuestion
	Current              int // the index of the question on the card

	// AsOf is the revision of the questions the answers are for ("as of
	// 14:12"), drawn on the recap. Zero: the sentence is left out.
	AsOf time.Time

	// Cursor is the option of the current question under the mark, which j k
	// move; out of range (-1) = none. The screen starts it on the
	// recommended option, and on none when there is no recommendation.
	Cursor int
	// Needless offers the − key: flag the current question as needless.
	Needless bool
	// NeedlessReasons are the reasons a needless flag takes, picked by their
	// digit: while they are set (after −) the footer asks for one.
	NeedlessReasons []string
	// Hints are the footer's key hints; none: the card's own (questionHints).
	Hints []hint `json:"-"`

	// Revision is the revision of the questions on the card: the batch of
	// answers binds to it, and the factory refuses a batch for another
	// (ErrQuestionsChanged).
	Revision int
	// Ask is the y/N question being asked; empty: the key hints (or the
	// line you type).
	Ask string

	// Calls makes the card a PR's call card: the decision calls its fixer
	// left you, one per question (CardQuestion.Thread), answered as the
	// replies the plan of `magnum fix --decide` posts in their threads, as
	// you, after its y (FixDecidePlan, FixDecide). nil for a task's
	// questions.
	Calls *CardCalls

	// After is what goes on once the questions are answered, at the task's
	// stage, which the header names ("the local review goes on after this
	// answer"); empty: "coding starts", the words of a gate before coding.
	After string

	// Override makes the card the one of a task's answers the answerer gave
	// from your past answers (FactoryCards.Past), which the ready card's o
	// opens: each question is one to override (o, after its y/N), never a
	// batch to send.
	Override bool

	// The screen's own state, which the factory never fills: the note on the
	// rule (styled), the line typed in the footer, the recap's "the
	// questions changed" variant, and how far pgdn scrolled the question's
	// text on a pane too short for it (scroll, in lines; the recap's lines
	// and a call's files view's too).
	rule      string
	input     *cardInput
	changed   *recapChange
	sending   bool // the batch is on its way: the recap draws its keys, not its y/N
	files     bool // a call card's files view (f) is open
	recapRead bool // a call card's recap was on screen to its end for its replies: enter plans their post
	scroll    int
	askKeys   string // the keys Ask names after its y/N ("" for confirmKeys): a plan's own (planConfirmKeys)
}

// cardInput is a line typed in a card's footer (your own answer, the note
// of a send back): what it is for, the text so far and its cursor, after
// being how many of its runes follow the cursor (0: at its end).
type cardInput struct {
	label, text string
	after       int
}

// recapChange is the recap after the factory refused the batch because the
// questions changed: when, why (may be empty) and the question to see again
// (from 1; 0: the questions).
type recapChange struct {
	at    time.Time
	why   string
	again int
}

// CardCalls is what a call card is of (QuestionCard.Calls): the PR whose
// fixer left the calls ("owner/name#4512", as magnum's commands name it),
// the fixer's name (its report's: "claude-fix", "fx-fixer"), and Optional,
// calls that hold nothing (a later slice's: never in NEEDS YOU). Unraised
// says the factory drew the card from its loop's own record while magnum's
// row does not hold the fixer's attention yet: magnum refuses d and T on
// it until the raise lands, so the card offers neither.
type CardCalls struct {
	Ref, Fixer string
	Optional   bool
	Unraised   bool
}

// CardQuestion is one question with its options and, once answered, its answer.
type CardQuestion struct {
	Text    string
	Context string // why it is asked, in markdown: drawn as text, every line of it (readableLines)
	Example string // one example, drawn behind "Example:"
	// Options are drawn in the order given, the recommended one first. The
	// last one is usually "Type your own answer", which has no Means.
	Options []CardOption
	// Recommended is the index of the option the factory picks; -1 means no
	// recommendation, and nothing is marked.
	Recommended int
	// Why is the reason of the recommendation. With no recommendation it is
	// why there is none ("the ticket and the code give no hint").
	Why string
	// Forming, with no recommendation yet, names who forms one and its
	// bound ("fx-judge, up to 10 minutes"): the card says "recommendation:
	// forming (…)" in place of "no recommendation", and the question takes
	// an answer all the same. Empty: none is being formed.
	Forming    string
	Answer     string // the answer as the recap says it; empty: not answered
	AnsweredAt time.Time

	// TookRecommendation is true when the answer is the recommended option.
	TookRecommendation bool
	// Comment is the drafted Jira comment of an answer that asks someone: the
	// recap draws it, and counts the question as an ask, not an answer.
	Comment string
	// Asks is who the Comment asks ("rev-ann").
	Asks string

	// Thread and URL are a call card's call (QuestionCard.Calls): the id of
	// the first comment of the thread the fixer left it in, and the
	// thread's link (b opens it); Place is its priority and place as the
	// card's header names it ("P2 app/models/offer.rb:42"). Zero for a
	// task's question.
	Thread     int64
	URL, Place string
	// Detail is a call card's call in parts, the fixer's details of it
	// (CallDetail): the card draws the question, its contrast, the people
	// of its examples, a box per option, the fixer's pick and why the call
	// is yours, and f shows the files each option touches. nil: the card
	// draws the call from the fixer's words (Context) and options alone,
	// and invents nothing.
	Detail *CallDetail
	// Item is a call card's item that is no decision call (a local
	// review's finding, the PR's description, a conflict: its key, "" for
	// a call): the card draws its words, or its details, and no option, as
	// yours to do; enter moves on, no reply goes out for it, and d marks
	// what the fixer left done. Report is the fixer's report that holds the
	// call or the item (its cycle's), which e opens on its question; "" for
	// the card's own (FactoryTask.FixReport).
	Item, Report string

	// Past is where the answer came from when the answerer gave it from
	// your past answers ("from your answer in task 11 (revision 1,
	// question 2), Nov 20"): the card and the recap tag it, and o overrides
	// it with the marked option, or your own words, after its y/N. Revision
	// and Index (from 0) are its place, which the override names. Empty:
	// your answer, or none yet.
	Past            string
	Revision, Index int

	// sent marks an answer the factory already has: the recap shows it, and
	// the batch of the screen neither sends nor counts it.
	sent bool
}

// CallDetail is the fixer's details of a call card's call (its report's
// "## Call details" block, which the factory reads and holds to its
// bounds): the question in one sentence, the lines that contrast what
// clashes (Contrast: a label and a text each), the people its examples are
// about (People: a name and a role each, "Alice", "a merchant"), its
// options in the order of the card's (each the card's option of the same
// index), the fixer's pick (Pick, from 1; 0: none) and why (PickWhy), and
// why the call is yours, a reason a line (WhyYou). All of it is the
// fixer's words: drawn, never acted on.
type CallDetail struct {
	Question string
	Contrast []CallLine
	People   []CallLine
	Options  []CallDetailOption
	Pick     int
	PickWhy  string
	WhyYou   []string
}

// CallLine is a labelled line of a call's details: a contrast's label and
// text, or a person's name and role.
type CallLine struct{ Label, Text string }

// CallDetailOption is an option of a call's details: its short title,
// what it means for each person (Means, in the order of People), its
// effect, its size (S, M or L), the specs it adds and the files it
// touches, each with its line refs.
type CallDetailOption struct {
	Title, Effect, Size string
	Means               []string
	Specs               int
	Files               []string
}

// AskComment is the Jira comment the factory drafts when you ask login a
// question of task key instead of answering it: the question, why it is
// asked, its example and the options (the ask and your-own-words options
// of a card left out). The factory writes it for you to post, and the
// recap shows the same text before you send.
func AskComment(login, key, question, context, example string, options []CardOption) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s, a question on %s: %s\n", login, key, question)
	if context != "" {
		fmt.Fprintf(&b, "\n%s\n", context)
	}
	if example != "" {
		fmt.Fprintf(&b, "\nFor example: %s\n", example)
	}
	options = slices.DeleteFunc(slices.Clone(options), func(o CardOption) bool {
		return o.Own || strings.HasPrefix(strings.TrimSpace(o.Send), "ask:")
	})
	if len(options) > 0 {
		b.WriteString("\nThe options as we see them:\n")
		for _, o := range options {
			if o.Means != "" {
				fmt.Fprintf(&b, "- %s: %s\n", o.Label, o.Means)
			} else {
				fmt.Fprintf(&b, "- %s\n", o.Label)
			}
		}
	}
	return b.String()
}

// CardOption is one choice and what it means for the question's example.
type CardOption struct {
	Label, Means string
	// Send is what the option answers: "" for its Label; "ask:<login>" asks
	// that person instead (the factory drafts the comment).
	Send string
	// Own marks the option that takes your own words ("Type your own
	// answer"): picking it asks for them.
	Own bool
	// Lead is what an Own option's answer starts with, your words after it
	// (a call card's "Won't fix (say why)": "Won't fix: "); "" for none.
	Lead string
}

// ReadyCard is a finished task waiting for the operator's decision: read the
// diff, then push, send back or drop. The recommendation is hidden until the
// operator opened the diff.
type ReadyCard struct {
	// TaskKey is the task's Jira key or its GitHub number.
	TaskKey, Title, Branch string
	Waited                 time.Duration // how long the card has waited
	Cause, Fix, Proof      string
	Files                  []CardFile
	Doubts                 []string // what the agents were unsure of or skipped
	Screenshots            int
	// DiffOpened is when the operator opened the diff; zero: not yet, and
	// neither Recommended nor Why is drawn.
	DiffOpened time.Time
	// Recommended is the option the factory picks: 0 push + PR, 1 send back,
	// 2 drop; -1 for none.
	Recommended int
	Why         string

	// Kind is the task's kind ("bug"), Commits the commits on the branch.
	Kind    string
	Commits int
	// ScreenshotsNote says what the screenshots show ("from the copy's own
	// server: the copied campaign shows 25 points").
	ScreenshotsNote string
	// Ask is the y/N question being asked; empty: the key hints.
	Ask string

	// Flags are the FLAGS line: what needs a second look before the push,
	// one each ("not in the plan: spec/factories/reward_rules.rb").
	Flags []string
	// Leftovers are the KNOWN row, what the local review left open that does
	// not block (the PR body's "Known" list), one each: its leftovers, the
	// findings the writer declined with their risks, the doubts, and the
	// reviewers a round went without.
	Leftovers []string
	// FixedAfter are the FIXED AFTER row, the findings the writer fixed after
	// the local review's last round, at its cap, which no round reviewed
	// (the PR body lists them under Known too), one each; none: no row.
	FixedAfter []string
	// Known is how many of the local review's leftovers are defects that w
	// sends back to the writer, in one key (not the simplifications, the
	// doubts or the declined findings, which the KNOWN row also lists). The
	// key is offered only while it is above zero; the y/N names the count.
	Known int
	// Unread are the changed files the operator has not opened in the diff,
	// drawn as "unread: <file>".
	Unread []string
	// Frees is what the push frees ("talkable.factory3; PR-12395 starts in
	// it"): the push's y/N names it ("It frees ..."). A drop's y/N is the
	// spec's sentence, which names the copy itself.
	Frees string
	// Reasons are the reason keys of a send back, picked by their digit:
	// while they are set the footer asks for one, before the note.
	Reasons []string
	// Cursor is the option under the mark, which j k and 1-3 move; -1 (any
	// value out of range) = no mark. It is -1 until the operator moves it or
	// opens the diff: before the diff nothing is marked (spec 9.C). Its zero
	// value marks push + PR.
	Cursor int
	// Hints are the footer's key hints; none: the card's own (readyHints).
	Hints []hint `json:"-"`

	// Copy is the copy the task holds ("talkable.factory3"), which a drop
	// frees: its y/N names it.
	Copy string
	// NoPush says why push is not offered on this card ("the base conflicts:
	// the writer merges it"); empty: it is. The screen refuses a push then,
	// and the card says so on the option.
	NoPush string
	// RulePush says that the factory pushes this card by itself at the next
	// tick, by your standing rule ([factory] push_when_recommended): the
	// push's y/N adds it. "" for a card the rule does not push.
	RulePush string
	// Failed are the checks that failed ("rubocop: 2 offenses"), drawn under
	// PROOF behind a red ✗; the recommendation is then send back.
	Failed []string
	// PastAnswers are the ANSWERED FOR YOU list: the answers the answerer
	// gave from your past answers that stand, one each, with its source
	// ("question 2 of revision 1, fx-judge: one PR, from your answer in task
	// 11 (revision 1, question 1), Nov 20"); o opens them to override one.
	PastAnswers []string
	// QA is the QA row, after PROOF: what the change's visual QA found
	// ("clean: 3 pages walked at abc1234, 1 note", "not needed: no
	// user-facing file changed"); empty: no row. QAReport is the QA run's
	// report (summary.md, absolute), which e opens in the pager: "" for
	// none, and no e then.
	QA, QAReport string

	// The screen's own state: the note on the rule (styled), the line
	// typed in the footer, and whether the question up (Ask) is another's
	// than the card's own decision (no "It frees" after it).
	rule     string
	input    *cardInput
	askOther bool
}

// CardFile is one changed file of a ready card.
type CardFile struct {
	Path           string
	Added, Removed int
	// InPlan is false for a file the plan did not name: checking it is on the
	// operator.
	InPlan bool
	// Flagged marks a file a FLAGS line names (a migration, a sensitive
	// file, an old guard): it is drawn first, with the files not in the plan.
	Flagged bool
}

// TaskCard is a task's card, cut to what milestone 1a draws: the header, what
// the task waits for, its stages, agents, report and lessons.
type TaskCard struct {
	Key, Kind, Title, Branch string
	// Repo is the task's repository ("owner/name"), the first fact under
	// the header with its PR's number.
	Repo string
	// Copy says which copy the task holds ("copy 2 of 3, server off").
	Copy       string
	Started    time.Time
	WaitingFor string // starts with who it waits on ("rev-ann: review of #4527")
	// WaitingStep is the part of WaitingFor that names a step of the
	// factory's own work ("precheck: jest") and WaitingSince when it began
	// (WaitsOn.Since): the painter adds how long it has run after that part.
	// Zero WaitingSince: no time.
	WaitingStep  string
	WaitingSince time.Time
	// Follow is the file o follows live (less +F) while no agent of the
	// task works and the factory itself runs something for it: its checks'
	// live.log, its copy's setup log, its QA server's log (absolute; "" for
	// none, and o steps into the task's pane). The card names it on a line
	// of its own.
	Follow string
	// OpensNothing is why o opens nothing on the task, in one line, for the
	// screen's message line ("nothing runs: the factory holds every stage
	// (MySQL does not answer since 17:03)"): the task has no live agent to
	// step into and the factory runs no output to follow. "" when o opens
	// something (and on a task the data could not read).
	OpensNothing string
	// Links are what the task waits on you for, as links (the threads and
	// findings its PR's verdict says need you), drawn under WAITING FOR.
	Links []string
	// FixNeeds are what magnum's fixer left you on the PR, one item each in
	// its own words (its report's Needs you, the comment id left out), drawn
	// under WAITING FOR before the links; FixReport is that report (absolute),
	// which e opens in the pager: set for any fix attention whose report
	// magnum keeps, "" for none.
	FixNeeds  []string
	FixReport string
	// Options are your moves on what the task or the PR waits on you for,
	// one a line with its key ("(1) f retry now"), the factory's pick last
	// ("the factory picks (1): …"), drawn under WAITING FOR after FixNeeds
	// (a fix loop's start that failed 3 times in a row for one cause); none
	// for any other wait.
	Options []string
	// Findings are the local review's blocking findings of a task its cap
	// stopped for you ("P2 <title> · <path>"), one each, drawn under WAITING
	// FOR as FixNeeds are; none for any other task.
	Findings []string
	// PRInfo is the PR's own lines (CardPR), drawn first in the card's
	// body: on your PR's card and on a published task's once magnum read
	// its PR; nil before.
	PRInfo *CardPR
	// Stagings are where a published task's PR stands on each staging
	// server, as its row's cells say it, drawn as one STAGINGS line after
	// the PR's lines (each server's state and how long it has stood); none:
	// no line.
	Stagings []StagingCell
	// StagingUnread is staging's line of a PR whose deploy before the merge
	// is not asked only because magnum cannot read the stagings yet
	// (staging.UnreadBeforeMerge: "it changes db/migrate/a.rb; magnum
	// cannot read the stagings yet (the head moved since the last read), so
	// it cannot tell whether the migration ran on one"), drawn dim under
	// the STAGINGS line; "": no line.
	StagingUnread string
	// StagingDeploys are the PR's staging deploys magnum's daemon runs or
	// ran in the last day (its row's FactoryPR.StagingDeploys), drawn under
	// the STAGINGS line in the board card's words; none: no lines.
	StagingDeploys []StagingDeploy
	// StagingQA are the factory's staging QA of a published task's PR, one
	// line per env whose QA is on ("void · passed at a1b2c3d · 9/9 checks",
	// "bastion · waits for QA on void"), drawn under STAGING QA; none: no
	// lines.
	StagingQA []string
	// JiraStatus is where the task's Jira issue stands, as its row's
	// JiraStatus says it; nil: not read.
	JiraStatus *FactoryJiraStatus
	// JiraPlan is the factory's latest plan of a move of the task's Jira
	// issue (its repository's jira_moves in shadow), drawn as the card's
	// JIRA MOVE line; nil: none.
	JiraPlan *FactoryJiraPlan
	Stages   []CardStage
	Agents   []CardAgent
	// Report lines each start with a label word and a space ("cause the offer
	// email takes ...").
	Report []string
	// Learned is what the task taught the factory, one lesson per entry.
	Learned []string

	// PR is the task's GitHub number once pushed ("#4527"); PRURL its page,
	// which b opens: "" until the factory published the PR or adopted one.
	PR, PRURL string
	// Issue is the task's Jira key ("PR-12330"), "" for a task of your
	// words; IssueURL its page, which t opens: the key's link by the [board]
	// trackers, as the board links a PR's issue, "" when no template names
	// the key.
	Issue, IssueURL string
	// YourTime is how long the operator spent on the task.
	YourTime time.Duration
	// Cursor is the line the mark is on: the stages, then the agents, then
	// the REPORT line, counted in that order; out of range = none.
	Cursor int
	// AgentsNote is the AGENTS line's remark ("the factory merges bastion itself").
	AgentsNote string
	// Spinner is the frame of the working marks, the card's only motion.
	Spinner int
	// Retry is true when a retry can go on: the task needs the operator at
	// a stage that checks again what stopped it (magnum factory retry), not
	// for its questions. The card's hints then offer r.
	Retry bool
	// Rate is true on the card of a task that is published or done: + and −
	// rate it (a rating is undoable and asks no y/N), and the card's hints
	// offer them. A task at work, waiting or stopped is rated by neither.
	Rate bool
	// AcceptQA is what A accepts: the QA defects the writer declined at the
	// task's head, which its QA fix loop stopped on ("1 QA defect the writer
	// declined at abc1234 (flow on /settings/security)", magnum factory
	// retry --accept-qa), the fixes a QA run there did not walk again ("1
	// fix QA did not walk again at abc1234 (...)"), or the states a walk
	// there could not reach ("1 state QA could not reach at abc1234 (...)");
	// "" for none, and no A then.
	AcceptQA string
	// AcceptDeclined is what A accepts at the local review's stop the task
	// waits on (at the round limit or by your end): every finding the writer
	// declined in its loop, at the head its round reviewed, and what follows
	// ("1 finding the writer declined at abc1234 (...), and the stop is then
	// safe: the task goes to its ready card ...", or "..., and the task still
	// waits on you: a P0 or P1 is open"; magnum factory retry
	// --accept-declined); "" for none. A card that has it offers A for it,
	// never QA's: the factory sets at most one of the two. AcceptHead is the
	// head of that stop, or of the QA run AcceptQA names, which A's accept
	// carries: the factory refuses it once the stop or the run moved to
	// another head.
	AcceptDeclined string
	AcceptHead     string
	// FinishReview is the y/N of S, which ends the task's local review now
	// (`magnum factory finish-review`), naming what happens: the round in
	// flight finishes, none starts after it, a safe stop goes to the ready
	// card; "" when the task is not in its local review at work, and no S
	// then.
	FinishReview string
	// Stack is the y/N of s, which stacks the task on the task StackOn names
	// (its PR then opens on that task's branch: `magnum factory stack`), or,
	// with StackOn 0, undoes its stack; "" for no s. StackLine is the card's
	// STACK line: what the task is stacked on and what that means for its
	// push, or what an ended or undone stack left ("" for no line). StackNo
	// is why s does nothing on a stacked task's card now (its writer merging
	// its base: the unstack waits for that turn), which s says; "" for none.
	Stack     string
	StackOn   int64
	StackLine string
	StackNo   string
	// QAReport is the report of the QA run whose stop AcceptQA names
	// (summary.md, absolute), which e opens in the pager there; "" for none.
	QAReport string
	// Hints are the footer's key hints; none: the card's own (taskHints).
	Hints []hint `json:"-"`
	// Ask is the y/N question being asked (a retry, a drop); empty: the key
	// hints.
	Ask string

	rule    string // the screen's note on the rule (styled)
	askWrap bool   // Ask wraps over as many of the footer's lines as it needs (factoryQuestion.wrap)
	askKeys string // the keys Ask names after its y/N ("" for confirmKeys): a plan's own (planConfirmKeys)
	// mark is the screen's own action on the task's row, which WAITING FOR
	// says first, as home's row does (factory_marks.go); nil for none.
	mark *rowMark
	// rateAsk and rateReasons are the footer's question for the reason of a
	// rating just given ("Why +?") and the reasons it takes, picked by their
	// digit; esc gives the rating with none. The screen sets them.
	rateAsk     string
	rateReasons []string
}

// CardPR is what a PR is, on its card (your PR's, or a published task's),
// as magnum's registry tells it: each line is drawn only when it has its
// data, under its label in WAITING FOR's column. State is the PR line (its
// state, head, branches, last activity); CI is drawn as the board's CI
// cell; Review is magnum's last posted review in words, after its
// findings' cell (Findings); Reviewers are the people's reviews and whom
// the PR asks, after the APPR cell (Approvals); Threads are the replies
// magnum's judge has not read; FixLoop is magnum's fix loop on it.
type CardPR struct {
	State     string
	CI        *CIInfo
	Review    string
	Findings  *FindingsInfo
	Approvals *FactoryApprovals
	Reviewers string
	Threads   string
	FixLoop   string
}

// CardStage is one stage of a task. State is one of "done", "skipped",
// "waiting", "working", "failed" or "todo". Proof says what makes the stage
// done, in words.
type CardStage struct {
	Name, State, Proof string
	Took               time.Duration
	Finished           time.Time
}

// CardAgent is one agent of a task. State is "working", "done" or any other
// state the agents view names ("waits on you", "stopped"). Why says what it is
// for, Now what it does at the moment (a working agent), For how long it has
// worked and Output when its pane last printed.
type CardAgent struct {
	Name, Why, Now, State string
	For                   time.Duration
	Output                time.Time
}

// NewTaskForm is the new task screen: the operator's text and what the
// factory understood of it. A row is drawn only when its field is filled.
type NewTaskForm struct {
	Text string
	// Jira is the issue the text starts with, read by the daemon; nil: the
	// text is a prompt.
	Jira                  *JiraPreview
	Kind, KindWhy, Branch string
	Starts                string // "now, in talkable.factory2 (free)" or why it is queued
	Agents, Rules         []string
	// AgentsByKind are the agents each kind's start launches, by the kind's
	// name: the AGENTS row and the y/N of a kind picked with tab draw that
	// kind's (Agents are the guessed kind's). None for a kind: Agents stay.
	AgentsByKind map[string][]string
	Err          string // a problem with the text, drawn in the JIRA row
	Repo         string // the repository, named in "3 talkable rules go into its prompts"
	Title        string // the title of a task started from words
	Ask          string // the y/N question being asked; empty: the key hints
	// ShowRules lists the rules under their count; false: the count alone.
	ShowRules bool

	// Links are the links the text holds, in its order.
	Links []FormLink
	// Overlap is the advisory line of what else touches the work: commits
	// and PRs that name the key, open PRs that change the same files.
	Overlap string
	// Reading is true while the daemon reads Jira: the JIRA row says so,
	// behind the spinner frame Spinner.
	Reading bool
	Spinner int
	// Guidance is what goes to every agent with the ticket, as the daemon
	// parsed the text: the words after a key or a Jira link at its start, or
	// the whole text for a key found in it. The form draws it as it is and
	// never parses the text; empty: no GUIDANCE row.
	Guidance string
	// Keys are the keys Jira knows that the text names, when it names
	// several: the task is the prompt task it is, whose questions ask which
	// issue it is, and no ticket is drawn as its own.
	Keys []string
	// WordsOnly is true when the key at the start of the text is one Jira
	// does not know (Err says so): enter then asks to start from your words
	// only, the key kept as words and never read as the task's ticket.
	WordsOnly bool
	// RepoWhy says how the factory chose Repo: "from the EX tracker" (a key
	// of the tracker of that repository alone), "from the link" (a GitHub
	// link of it) or "your pick".
	RepoWhy string
	// Repos are the factory's repositories, in the config's order: with two
	// or more the form draws a REPO row, whose key cycles through them, and
	// with none chosen (Repo empty) it draws that row only, and enter starts
	// nothing.
	Repos []string
	// NotJira is the key the text starts with when its tracker is not Jira:
	// the task's key, never read from Jira; the task starts from your words.
	NotJira string
	// Tracker names the tracker the daemon read the key the text starts with
	// from, when it is not Jira: "Linear" (a key of a Linear tracker, with
	// [linear] on). Its row is drawn under the tracker's name (LINEAR), and
	// Jira and Err are that tracker's issue and words; "" is Jira's.
	Tracker string `json:",omitempty"`
	// Hints are the footer's key hints; none: the form's own (newTaskHints).
	Hints []hint `json:"-"`

	rule  string // the screen's note on the rule (styled)
	after int    // the cursor: how many runes of Text follow it (0: at its end)
}

// FormLink is a link in the new task text. Kind is "jira" (a Jira link is
// its key), "pr" (a GitHub PR, which offers adoption) or "run" (a GitHub
// Actions run, which offers a CI task); Offer says what the factory makes of
// it ("its key PR-12345", "adoption comes in milestone 2").
type FormLink struct{ Kind, URL, Offer string }

// JiraPreview is a Jira issue as the daemon read it.
type JiraPreview struct {
	Key, Type, Status, Priority, Reporter, Summary, Excerpt string
	Read                                                    time.Time
	// More is true when the description has more than the Excerpt.
	More bool
	// Found is the note drawn after the key on its row when the text names
	// it elsewhere than at its start ("found in your text"); empty for a key
	// at the start.
	Found string
}
