package tui

// The factory's screen (spec 9): `magnum factory` with no subcommand. One
// line per task on home, grouped by who it waits on, and the cards behind
// them: the questions before coding with their recap, the ready card, the
// task card and new task. The painters (factory_view.go, factory_card*.go)
// draw the frames; this model holds what the operator does between two
// frames of the factory's data: the cursor, the answers not sent yet, the
// ready card's mark and the time its diff was read, the new task's text.
//
// Two interfaces stand between it and the factory: FactorySource reads the
// data, FactoryActions makes the requests (the cli adapts the factory's
// registries and requests into them). Every action that leaves the Mac,
// starts or stops agents or frees a copy asks y/N on the factory's own bar
// (factory_actions.go); only y confirms. An answer to a question asks
// nothing (the batch's y sends it), and stepping into a pane or opening a
// page in the browser asks nothing.
//
// The keys of spec 9.D for milestone 1a: on home j k g G move, enter opens
// the row's card, a walks what needs you oldest first (the decision cards
// and the cards of the PRs that need you), o steps into the row's pane
// (magnum's, on your PR's row and while magnum's fixer works on the PR), b
// and t open its PR and its Jira issue in the browser, e the report of
// magnum's fixer in the pager (a row or a task card whose fix loop left you
// items: factory_report.go), n starts a new task, ! is the action log with
// the alerts, ? the help and its words, `,` settings, m the mouse, ctrl+r a
// refresh and q quits; the cards' keys are in factory_keys.go. The board's
// letters keep their meaning: b and t open the PR and the issue (on home
// and the cards), K stops magnum's loop, r and R review the PR, z snoozes
// it or lifts its snooze, M and U mute and unmute it, and p and x do
// nothing here, except x on the task card (drop, y/N); r on a task card
// that offers a retry is the retry (y/N), and R the review there. A row of
// your own PR (FactoryRow.yourPR) opens its PR's card: the task card's view
// with the PR's lines alone (CardPR) and the PR's keys. f, F, K, r, R, z, M
// and U act on a row or a card whose PR magnum's registry has, yours or a
// task's (FactoryRow.PR), y/N, through the board's own calls: f, F and K go
// to whoever fixes the PR (the factory daemon for a PR the factory fixes),
// the others through magnum's own request paths; on a
// task's without one they say so and start nothing. r, R, z, M and U are
// the board's row actions (rowacts.go): the board's refusals and questions
// over the facts magnum's registry has of the PR (FactoryPR.Facts).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/needyou"
)

// FactorySource reads what the factory screen shows. The screen calls Frame
// from a command, on its refresh and after each action, with a context that
// ends when the screen closes.
type FactorySource interface {
	Frame(ctx context.Context) (FactoryData, error)
}

// FactoryData is one read of the factory: home's rows and chips and every
// task's cards. Rows are drawn grouped by Group (factory_rows.go); Cards
// are by task id (FactoryRow.ID).
type FactoryData struct {
	// Repos are the factory's repositories ("owner/name"), in its config's
	// order: the title line names them, or counts them when they do not fit.
	Repos    []string
	Rows     []FactoryRow
	Blocking []string // the machine facts that stop work ("memory full: new tasks wait")
	RuleChip string   // "1 rule to approve (L)"
	Digest   *Digest  // what finished while the operator was away; nil: none
	Cards    map[int64]FactoryCards

	// BlockingLong are Blocking with their detail, for a wide screen.
	BlockingLong []string
	// Decisions counts the single answers owed across all tasks ("5
	// decisions"), apart from the tasks.
	Decisions int
	// Next is what the operator does next when nothing waits on them.
	Next string
	// Flash is the last news for the status rule ("14:02 you said MFA done →
	// bart deploy resumed"), drawn green when the screen has none of its own.
	Flash string
	// Alerts are the alert events, newest first: ! lists every one with its
	// time (spec 9.F: nothing vanishes).
	Alerts []FactoryAlert
	// OwnUnread says this read could not list your own open PRs: their
	// rows are missing (Blocking says why), so an owner scope whose only
	// rows they were is kept, as the board keeps its scope on a load that
	// failed.
	OwnUnread bool
	// Queued counts the requests the daemons have not answered yet, of a
	// row or of none (a new task's start), the screen's own focus reports
	// and previews left out: the chips say "N queued at the daemons".
	Queued int
	// FlashFailed says Flash is a request of yours the daemon refused or
	// that failed: the rule draws it red, as a failure. FlashExpired says it
	// is one the daemon let expire, which nobody refused: drawn dim.
	FlashFailed, FlashExpired bool
	// StalledEnvs are the staging envs that record no deployment while
	// their branch takes pushes: home's blocker line flags each once, and
	// ! says it.
	StalledEnvs []StalledEnv
	// Needs is what waits on you from both daemons (needyou.List): the
	// waits line under the title on every view counts it and names its
	// oldest, the window's title and the chips count it, and a walks it
	// oldest first. nil (a source that reads none) draws no waits line and
	// counts the rows in NEEDS YOU.
	Needs *needyou.List
	// NudgeSnoozed is until when the nudges (`magnum nudge`) are snoozed,
	// zero when they are not: the waits line says till when.
	NudgeSnoozed time.Time
}

// StalledEnv is a staging env of a repository that has recorded no GitHub
// deployment since Since, more than a day ago, while its branch took
// pushes since, the first at FirstPushAt (longer ago than a deploy's own
// bound) and the last at PushedAt, as magnum's daemon last read it:
// nothing deploys it (Jenkins stuck), so a deploy there stays pushed and
// unconfirmed, whatever magnum does.
type StalledEnv struct {
	Repo, Env                    string
	Since, FirstPushAt, PushedAt time.Time
}

// FactoryAlert is one alert the factory raised: when, and what it said.
type FactoryAlert struct {
	At   time.Time
	Text string
}

// FactoryCards are a task's cards: its task card always, and the decision
// card it waits on, if any: its questions or its ready card.
type FactoryCards struct {
	Task     TaskCard
	Question *QuestionCard
	Ready    *ReadyCard
	// Past is the card of the task's answers the answerer gave from your
	// past answers that stand (QuestionCard.Override), which the ready
	// card's o opens to override one; nil for none.
	Past *QuestionCard
	// Bind is the ready card's head and hashes as the factory drew it; the
	// screen fills in its own times and sends it with the decision.
	Bind ReadyBinding
}

// ReadyBinding binds a decision on the ready card to what the card showed:
// the head and the hashes of the report and the diff (from the source), and
// the screen's own times: when the card was first shown, when the diff was
// first opened and how long the pager was open in all (zero: never).
// Recommended is the choice the card marked recommended as it was drawn
// when you decided (FactoryPush, FactorySendBack or FactoryDrop), "" when
// it drew none (before the diff was read, or push not offered).
type ReadyBinding struct {
	HeadSHA, ReportHash, DiffHash string
	DiffOpened, Shown             time.Time
	DiffDwell                     time.Duration
	Recommended                   string
}

// The ready card's choices, as Decide sends them.
const (
	FactoryPush     = "push"
	FactorySendBack = "send_back"
	FactoryDrop     = "drop"
)

// FactoryReasonKnown is the reason of the send back that w makes on the
// ready card: the known defects of the local review go back to the writer,
// with a note the factory writes (factory.ReasonKnown, which a test in the
// cli pins this to). Decide sends it with no note.
const FactoryReasonKnown = "known"

// ErrQuestionsChanged is the refusal of a batch of answers to questions that
// newer evidence replaced: nothing of it was kept. Answer returns it (or a
// *QuestionsChangedError, which is it) and the recap says so (spec 9.C).
var ErrQuestionsChanged = errors.New("the questions changed, nothing was sent")

// QuestionsChangedError is ErrQuestionsChanged with when the questions
// changed and, when the factory knows, why ("Question 2 is open again.").
type QuestionsChangedError struct {
	At  time.Time
	Why string
}

func (e *QuestionsChangedError) Error() string {
	if e.At.IsZero() {
		return ErrQuestionsChanged.Error()
	}
	return "the questions changed at " + e.At.Local().Format("15:04") + ", nothing was sent"
}

// Is makes every QuestionsChangedError match ErrQuestionsChanged.
func (e *QuestionsChangedError) Is(target error) bool { return target == ErrQuestionsChanged }

// FactoryActions are the screen's requests to the factory. Each runs from a
// command on the screen's context; the ones that change something return
// what they did (its last line goes to the footer, all of it to the log).
//
//   - Start starts a task from the new task's text, of kind ("" = the
//     factory picks it), in repository repo ("" = the one the text tells);
//     Preview is what the factory makes of a text in repo, making nothing.
//   - Answer sends a batch for the questions of revision rev, by question
//     index from 0: an option's label, the operator's words, or
//     "ask:<login>"; needless flags questions with the key of the reason.
//   - Decide decides on the ready card: FactoryPush, FactorySendBack (with
//     the reason's key and the note; the reason FactoryReasonKnown takes
//     none) or FactoryDrop.
//   - Stop drops a task (frees its copy, keeps its branch); Retry lets a
//     task that waits on the operator go on at its stage.
//   - Rate rates a published or a done task + (value 1) or − (-1), with the
//     key of a reason ("" for none); diffOpened says the screen showed the
//     operator the task's diff first (the factory adds the diff its newest
//     push on the ready card recorded as opened). It asks no y/N: a rating
//     is undoable, rating again stores a new one.
//   - Open steps into the task's pane (asks nothing).
//   - OpenBrowser opens url in the browser: b a task's PR, t its Jira issue
//     (asks nothing, as the board's b and t).
//   - Seen says the operator saw home at at: the first key after a digest,
//     and any key or click at most once a minute (the digest counts the
//     absence from the last input); Focus that the screen's terminal
//     gained or lost focus at at, the event's time (the factory holds its
//     toasts then).
//   - Diff is the pager on the task's diff, run with tea.ExecProcess; nil:
//     there is no diff to show. It is called on the screen's own turn, so
//     it only builds the command: it reads and waits for nothing.
//   - Fix, FixOff and Abort act on your own PR ref ("owner/name#4512", a
//     row's FactoryPR) through the board's calls, as the board's f, F and
//     K do: Fix has the fixer take what is open, FixOff switches the PR out
//     of autofix (off) or back in, and Abort stops what runs on it (its fix
//     loop, the re-review the loop forced). The board's calls send each to
//     whoever fixes the PR: the factory daemon for a PR the factory fixes,
//     magnum's for every other.
//   - OpenPR steps into magnum's pane of PR ref, as the board's o does
//     (magnum open): the judge's, or the fixer's while its loop works,
//     restoring a parked one in a slot (the screen asked y/N first then,
//     FactoryPR.Restores).
//   - Review, Snooze, Unsnooze, Mute and Unmute act on PR ref as the
//     board's r and R (a review, fresh with o.Fresh), z (a snooze of d, or
//     its lift) and M and U do, through the same calls (DashboardActions):
//     magnum's own request paths, never the factory daemon. The screen
//     asked y/N first, in the board's words.
//   - StagingPlan and StagingDeploy are DashboardActions': E's plan of a
//     staging deploy of PR ref to envs (a dry run, whose Ask the screen
//     puts as its y/N and whose Staging binds the deploy), then the deploy
//     so bound, through magnum's daemon, never the factory's.
type FactoryActions interface {
	Start(ctx context.Context, text, kind, repo string, wordsOnly bool) (ActionResult, error)
	Preview(ctx context.Context, text, repo string) (NewTaskForm, error)
	Answer(ctx context.Context, taskID int64, rev int, answers map[int]string, needless map[int]string) (ActionResult, error)
	// Override replaces the answer the answerer gave question idx (from 0)
	// of revision rev of a task from your past answers with yours, answer
	// (an option's label or your own words), as `magnum factory override`:
	// the screen asked y/N first.
	Override(ctx context.Context, taskID int64, rev, idx int, answer string) (ActionResult, error)
	Decide(ctx context.Context, taskID int64, choice, reason, note string, bound ReadyBinding) (ActionResult, error)
	Stop(ctx context.Context, taskID int64) (ActionResult, error)
	Retry(ctx context.Context, taskID int64) (ActionResult, error)
	Rate(ctx context.Context, taskID int64, value int, reason string, diffOpened bool) (ActionResult, error)
	Open(ctx context.Context, taskID int64) (ActionResult, error)
	OpenBrowser(ctx context.Context, url string) error
	Seen(ctx context.Context, at time.Time) error
	Focus(ctx context.Context, focused bool, at time.Time) error
	Diff(taskID int64) *exec.Cmd
	Fix(ctx context.Context, ref string) (ActionResult, error)
	FixOff(ctx context.Context, ref string, off bool) (ActionResult, error)
	// FixRecreate is D on your PR ref whose factory fix failed to start for
	// its fix copy's databases (FactoryPR.RecreateDBs): `magnum fix
	// --recreate-dbs`, the factory's fix whose claim recreates that copy's
	// databases first. The screen asked y/N first.
	FixRecreate(ctx context.Context, ref string) (ActionResult, error)
	// FixDone is DashboardActions': d, `magnum fix --done` on PR ref with
	// seen, the digest of the attention the screen showed (one that changed
	// since is refused), through the board's call, which routes it by
	// owner. The screen asked y/N first, in the board's words.
	FixDone(ctx context.Context, ref, seen string) (ActionResult, error)
	// MergeParentPlan and MergeParent are DashboardActions': the factory's
	// P on a PR row, the plan first, then the merge bound to it.
	MergeParentPlan(ctx context.Context, ref string) (ActionResult, error)
	MergeParent(ctx context.Context, ref string, asked MergeAsked) (ActionResult, error)
	// FixCIPlan and FixCI are DashboardActions' too: the factory's c on a PR
	// row or card, a CI fix of the PR's failed required check (magnum fix
	// --ci), the daemon's plan first (a dry run, whose Ask the screen puts
	// as its y/N and whose CIFix binds the start), then the CI fix so bound.
	FixCIPlan(ctx context.Context, ref string) (ActionResult, error)
	FixCI(ctx context.Context, ref string, asked CIFixAsked) (ActionResult, error)
	// FixDecidePlan and FixDecide are a call card's send (factory_calls.go):
	// the plan of `magnum fix --decide` with replies, in their order, from
	// the daemon that fixes PR ref (a dry run, whose Ask the screen puts as
	// its y/N and whose Decide, the factory's alone, binds the post), then
	// the replies posted as you in their threads, the same ones in the same
	// order, bound to asked (nil: unbound, as magnum's decide on a
	// terminal).
	FixDecidePlan(ctx context.Context, ref string, replies []CallReply) (ActionResult, error)
	FixDecide(ctx context.Context, ref string, replies []CallReply, asked *DecideAsked) (ActionResult, error)
	Abort(ctx context.Context, ref string) (ActionResult, error)
	OpenPR(ctx context.Context, ref string) (ActionResult, error)
	Review(ctx context.Context, ref string, o ReviewOpts) (ActionResult, error)
	Snooze(ctx context.Context, ref string, d time.Duration) (ActionResult, error)
	Unsnooze(ctx context.Context, ref string) (ActionResult, error)
	Mute(ctx context.Context, ref string) (ActionResult, error)
	Unmute(ctx context.Context, ref string) (ActionResult, error)
	StagingPlan(ctx context.Context, ref string, envs []string) (ActionResult, error)
	StagingDeploy(ctx context.Context, ref string, asked StagingAsked) (ActionResult, error)
	// AcceptQA lets a task go on with what QA left you accepted by you, at
	// its head: the defects the writer declined, at its fix loop's stop or
	// whose pages a QA run did not walk again, the writer's fixes a QA run
	// did not walk again, and the states a walk that reached its pages could
	// not reach (the task card's A, as `magnum factory retry --accept-qa`).
	// head is the head of QA's run the y/N named, which the factory checks
	// (it refuses another).
	AcceptQA(ctx context.Context, taskID int64, head string) (ActionResult, error)
	// AcceptDeclined accepts every finding the writer declined in the loop
	// a task's local review's stop at the round limit or by your end ended,
	// at the head its round reviewed, which is head, the one the y/N named
	// (the factory refuses another): the stop decides again with no round,
	// and a safe one goes to the ready card (the task card's A there, as
	// `magnum factory retry --accept-declined`).
	AcceptDeclined(ctx context.Context, taskID int64, head string) (ActionResult, error)
	// FinishReview ends a task's local review now: the round in flight
	// finishes, none starts after it, and the stage ends as at the round
	// limit (the task card's S, as `magnum factory finish-review`).
	FinishReview(ctx context.Context, taskID int64) (ActionResult, error)
	// Stack stacks a task on another of its repository (on), whose branch
	// its PR then opens on, or with off undoes its stack (the task card's s,
	// as `magnum factory stack`).
	Stack(ctx context.Context, taskID, on int64, off bool) (ActionResult, error)
	// Talk starts the liaison of a task, or finds it, and steps into its
	// pane: T on a task's row or its task card, as `magnum factory talk`
	// (the same request and wait, then the step in as Open's). The screen
	// asked y/N first.
	Talk(ctx context.Context, taskID int64) (ActionResult, error)
	// TalkPR starts the call liaison of the PR ref names (owner/name#N),
	// the agent that explains the calls its fixer left you and posts your
	// decision on your word, or finds it, and steps into its pane: T on a
	// call card, as `magnum factory talk <owner/name#N>` (the same request
	// and wait, then the step in as Talk's). The screen asked y/N first.
	TalkPR(ctx context.Context, ref string) (ActionResult, error)
}

// FactoryOptions tune the factory screen.
type FactoryOptions struct {
	Icons   IconMode // the symbols: unicode (default), nerd or ascii
	NoMouse bool     // start with mouse support off ([terminal] mouse = false); m turns it on and off
	Now     func() time.Time
	// Tick schedules the screen's timers (the refresh, the spinner's frames,
	// the end of a footer note, the wait before a preview); default tea.Tick.
	Tick func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	// Settings, when set, lets `,` open the settings screen over the factory.
	Settings *SettingsScreen
	// Repo shows only this repository's rows ("name" or "owner/name", as
	// the board's --repo; case aside) and the rows that name none; ""
	// shows every repository.
	Repo string
	// DefaultRepo is daemon.default_repo ("owner/name"): its owner comes
	// first when O cycles the owners, as on the PR board.
	DefaultRepo string
	// DefaultOwner is the owner scope the screen opens in, the board's (O):
	// "" shows every owner, as does an owner with no rows. OwnerChanged,
	// when set, hears every change of it (O, or its owner's last row
	// leaving), so the next screen can open in it.
	DefaultOwner string
	OwnerChanged func(owner string)
	// SnoozeNudges, when set, is Z on every view: after y/N it snoozes the
	// nudges (`magnum nudge`) for NudgeSnoozeFor and says till when; nil
	// says Z is not available.
	SnoozeNudges func(ctx context.Context) (time.Time, error)
	// Goto, when set, is asked every second for a request `magnum goto`
	// left this screen: the wait to show and when it was left
	// (factory_goto.go). GotoFirst is
	// the wait `magnum factory --goto` names, shown once home loads; nil
	// for none.
	Goto      func() (GotoRequest, bool)
	GotoFirst *needyou.Item
	// Focused, when set, hears every report of the screen's terminal that
	// it gained or lost the focus, with the event's time: `magnum goto`
	// shows the screen focused last.
	Focused func(focused bool, at time.Time)
	// Drafts, when set, keeps the question card's answers not sent yet
	// across the screen's restarts: the screen opens with what it holds and
	// saves each change of them.
	Drafts FactoryDrafts
}

// RunFactory shows the factory screen until the operator quits or ctx ends.
// act may be nil: the screen then only shows, and its action keys say so.
func RunFactory(ctx context.Context, src FactorySource, act FactoryActions, opts FactoryOptions) error {
	if src == nil {
		return errors.New("tui: RunFactory needs a source")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // ends an action still running when the screen closes; the log keeps its outcome
	_, err := runProgram(ctx, withSettings(ctx, newFactoryModel(ctx, src, act, opts), opts.Settings))
	return err
}

const (
	factoryRefresh     = 3 * time.Second
	factoryAnimEvery   = 125 * time.Millisecond
	factoryClockEvery  = time.Second            // the timer of a row's action in flight
	factoryPreviewWait = 400 * time.Millisecond // the pause in typing before the new task's preview is read
	factoryTitleMax    = 48                     // the runes of a prompt task's title a y/N names
)

type (
	factoryDataMsg struct {
		data FactoryData
		err  error
	}
	factoryTickMsg struct{}
	// factoryAnimMsg is the next frame of the working marks.
	factoryAnimMsg struct{}
	// factoryClockMsg is the next second of the timer on the row of the
	// action in flight.
	factoryClockMsg      struct{}
	factoryPreviewDueMsg struct{ seq int }
	factoryPreviewMsg    struct {
		text, repo string
		form       NewTaskForm
		err        error
	}
	// factoryPagerMsg ends the pager on a task's diff.
	factoryPagerMsg struct {
		task int64
		err  error
	}
	// factoryEditorMsg ends the editor on the new task's text: what it wrote.
	factoryEditorMsg struct {
		text string
		err  error
	}
)

// factoryView is what the screen shows.
type factoryView int

const (
	fvHome factoryView = iota
	fvQuestion
	fvRecap
	fvReady
	fvTask
	fvNew
	fvHelp
	fvLog
)

// factoryAnswer is an answer of the screen's batch, not sent yet: the
// option picked (-1 for typed words), what it sends and when it was given.
type factoryAnswer struct {
	option int
	text   string
	at     time.Time
}

// factoryBatch is a task's answers and needless flags not sent yet, for the
// questions of revision rev, by question text: an answer is bound to its
// question, and a new revision keeps only the answers to questions it asks
// again with the same option.
type factoryBatch struct {
	rev      int
	answers  map[string]factoryAnswer
	needless map[string]string // the reason's key
}

// factoryQuestions is the question card's own state: the question on it,
// the mark, whether − waits for a reason's digit, whether your own answer
// is typed, and the recap's "the questions changed".
type factoryQuestions struct {
	cur, cursor int
	reasons     bool
	typing      bool
	changed     *recapChange
	scroll      int // how far pgdn scrolled the question's text, the recap or a call's files view (QuestionCard.scroll)
	// past: the card on is the task's answers from your past answers
	// (FactoryCards.Past), opened by the ready card's o; overriding: the
	// line typed is your own words to override one with.
	past, overriding bool
	files            bool   // a call card's files view is open (f)
	recapRead        string // the replies whose call recap was on screen to its end (repliesKey): enter plans their post
}

// factoryReady is the ready card's own state, by task: the mark (-1: none,
// until the operator moves it or opens the diff), when the card was first
// shown, when the diff was first opened and for how long it was read, and
// the send back's reason and note being asked.
//
// The state is bound to the card the factory drew (bind: its head and
// hashes): a card drawn again for a new head is a card not read yet, and
// its state starts over.
type factoryReady struct {
	bind    ReadyBinding
	cursor  int
	shown   time.Time
	diffAt  time.Time
	opening time.Time // the pager runs since
	dwell   time.Duration
	reasons bool
	reason  int    // the send back's reason, an index of factorySendBackReasons
	noting  bool   // the send back's note is typed
	note    string // the note typed last, kept when its y/N is answered no
}

// newReady is the state of a ready card first shown at now.
func newReady(bind ReadyBinding, now time.Time) *factoryReady {
	bind.Shown, bind.DiffOpened, bind.DiffDwell = time.Time{}, time.Time{}, 0
	return &factoryReady{bind: bind, cursor: -1, shown: now}
}

// freshReady is the state of a ready card first shown now, bound to what the
// factory drew. The diff you read, for a rating, is the diff of the newest
// card: one read for a card you sent back is not this one's, so it starts
// over; a card that is gone after a push keeps it.
func (m *factoryModel) freshReady(task int64, bind ReadyBinding) *factoryReady {
	rs := newReady(bind, m.now())
	m.readies[task] = rs
	delete(m.diffs, task)
	return rs
}

// sameCard reports whether two bindings name one drawn card.
func sameCard(a, b ReadyBinding) bool {
	return a.HeadSHA == b.HeadSHA && a.ReportHash == b.ReportHash && a.DiffHash == b.DiffHash
}

// diffState is where the operator is with a task's diff.
type diffState int

const (
	diffOpening diffState = iota + 1 // the pager runs
	diffRead                         // the pager ended: the diff was opened
)

// factoryRating is a + or − just pressed on the task card of task, whose
// reason's digit (or esc) the screen waits for: value is 1 or -1.
type factoryRating struct {
	task  int64
	value int
}

// factoryDraft is the new task's text and what the factory made of it.
type factoryDraft struct {
	area       textarea.Model
	preview    NewTaskForm
	previewFor string // the text preview is for
	pickFor    string // the repository preview is for ("" = the one the text tells)
	inFlight   bool   // a preview is being read
	again      bool   // the text changed while it was: read it again after
	seq        int    // the text's changes, for the pause before a preview
	kind       string // the kind the operator picked with tab; "" = the preview's
	repo       string // the repository the operator picked with shift+tab; "" = the preview's
	cycles     int    // shift+tab presses before the text's first preview, applied when it lands
	askOnce    bool   // enter waits for the preview of the text to ask y/N
	// goal is the cell column up and down keep, one more (0: none): a
	// row too short for it does not lose it for the rows after.
	goal int
}

// fresh reports whether the preview is the one of the text and the pick on
// the form.
func (d factoryDraft) fresh() bool { return d.previewFor == d.area.Value() && d.pickFor == d.repo }

// factoryFollowKind is what happens when an action ends.
type factoryFollowKind int

const (
	followAnswer factoryFollowKind = iota + 1
	followDecide
	followStart
	followTask // a retry: the task card stays
	followStop // a drop from the task card: home, once it is done
	followPR   // f, F, K, r, R, z, M or U on a PR: on a walk, its card leaves for the next
	followDone // d on a call card: its replies not posted are dropped, and the card leaves
	// followOverride is o on an answer from your past answers: the card of
	// those answers goes back to the ready card it was opened from.
	followOverride
)

// factoryFollow is what the screen does when an action it asked ends: an
// answered batch or a decision leaves the card for the next one, a start
// goes home onto its new row.
type factoryFollow struct {
	kind factoryFollowKind
	task int64
	key  string // a start: the key or title of the new task's row
	rev  int    // an answer: the revision of the questions the batch was for
	// sent and sentNeedless are what an answer's batch sent, by question
	// text: once it went through, only they leave the batch.
	sent, sentNeedless map[string]string
}

type factoryModel struct {
	mouseState
	bar  factoryBar
	ctx  context.Context
	src  FactorySource
	act  FactoryActions
	opts FactoryOptions
	st   styles
	g    glyphs

	width, height int

	data     FactoryData
	haveData bool
	loading  bool
	again    bool // an action ended while a load ran: read once more
	loadErr  error

	selID  int64 // home's cursor: a task
	selIdx int   // its place, for when the task leaves home
	view   factoryView
	under  factoryView // where the help and the log go back to
	scroll int         // the help's and the log's
	task   int64       // the task whose card shows
	// cardName is the key of the row whose card was opened last, for the
	// note when it leaves home (your PR merged).
	cardName string
	walk     bool // a: a decision leads to the next oldest
	walked   map[int64]bool
	// gotoPending is the wait `magnum goto` asked to show before home
	// loaded (opts.GotoFirst, or a request), or while something was typed
	// or asked (gotoBusy): shown once home loads and nothing is, unless it
	// is older than GotoKeep by then; gotoPendingAt is when goto left it
	// (zero for opts.GotoFirst until the screen holds it).
	gotoPending   *needyou.Item
	gotoPendingAt time.Time
	// settingsOpen is true while the settings screen shows over this one.
	settingsOpen bool
	// filter is home's / filter (factoryMatch), which has the keyboard
	// while filtering, and does not outlive the screen; owner is the owner
	// scope O cycles, the board's ("" = every owner), which the cli keeps
	// for both screens (opts.OwnerChanged). A walk (a) ignores both, and
	// the repository scope (opts.Repo) too.
	filter    textinput.Model
	filtering bool
	owner     string

	batches map[int64]*factoryBatch
	// draftsSaved is the batches as last saved or loaded (opts.Drafts), as
	// JSON: saveDrafts saves only a change.
	draftsSaved string
	readies     map[int64]*factoryReady
	cursors     map[int64]int // the task card's mark, by task
	// diffs is where the operator is with each task's diff in this run of
	// the screen (d, on the task card or the ready card): the pager
	// opening, or its end read; a rating says whether it was read first.
	diffs  map[int64]diffState
	rating factoryRating
	q      factoryQuestions
	input  textinput.Model // your own answer, a send back's note
	form   factoryDraft

	asked, inflight *factoryFollow
	selectKey       string // after a start: the row to put the cursor on once it shows

	digestSeen time.Time // the digest the operator dismissed (its Since)
	digestGone bool      // a digest was dismissed
	seenSent   time.Time // when the screen last told the factory you saw home (seeHome)
	anim       int
	animating  bool
	clocking   bool // a factoryClockMsg is on its way: the timer of the action in flight on its row

	editor   func(ctx context.Context, path string) *exec.Cmd // the editor ctrl+g runs on the new task's text
	draftDir string                                           // where its file is written; "" = the system's temporary directory
	pager    func(ctx context.Context, path string) *exec.Cmd // the pager e runs on the fixer's report
	follow   func(ctx context.Context, path string) *exec.Cmd // the pager o follows the factory's own output in

	cache *frameCache[factoryFrameKey] // shared by every copy of the model
}

func newFactoryModel(ctx context.Context, src FactorySource, act FactoryActions, opts FactoryOptions) factoryModel {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Tick == nil {
		opts.Tick = tea.Tick
	}
	area := newTextInput() // the painter draws it and its cursor (inputRows)
	area.SetWidth(200)
	in, filter := typedLine(500), typedLine(200)
	m := factoryModel{
		bar: newFactoryBar(ctx, nil, opts.Now, opts.Tick), ctx: ctx, src: src, act: act, opts: opts,
		g: newGlyphs(opts.Icons), loading: true, selIdx: 0,
		walked: map[int64]bool{}, batches: map[int64]*factoryBatch{}, readies: map[int64]*factoryReady{}, cursors: map[int64]int{},
		diffs: map[int64]diffState{},
		input: in, filter: filter, form: factoryDraft{area: area}, editor: defaultEditor, pager: defaultPager, follow: defaultFollow, cache: &frameCache[factoryFrameKey]{},
		owner: strings.TrimSpace(opts.DefaultOwner), gotoPending: opts.GotoFirst,
	}
	m.mouseOn = !opts.NoMouse
	m.applyStyles(defaultStyles)
	m.loadDrafts()
	return m
}

// typedLine is a line typed on the screen of at most limit runes (your own
// answer, a send back's note, home's filter), with the shared editing keys;
// the painter draws its text and its cursor (typedLineCell).
func typedLine(limit int) textinput.Model {
	in := newLineInput(limit)
	_ = in.Focus()
	return in
}

// defaultEditor is $VISUAL, else $EDITOR, else vi, on path.
func defaultEditor(ctx context.Context, path string) *exec.Cmd {
	args := strings.Fields(cmp.Or(strings.TrimSpace(os.Getenv("VISUAL")), strings.TrimSpace(os.Getenv("EDITOR")), "vi"))
	return exec.CommandContext(ctx, args[0], append(args[1:], path)...) //nolint:gosec // the operator's own editor on the operator's own draft
}

func (m *factoryModel) applyStyles(st styles) {
	m.st = st
	m.bar.applyStyles(st)
}

func (m factoryModel) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, m.loadCmd(), m.tickCmd(), m.gotoTick())
}

func (m factoryModel) now() time.Time { return m.opts.Now() }

func (m factoryModel) loadCmd() tea.Cmd {
	ctx, src := m.ctx, m.src
	return func() tea.Msg {
		ctx, cancel := loadContext(ctx)
		defer cancel()
		d, err := src.Frame(ctx)
		return factoryDataMsg{data: d, err: err}
	}
}

// reload reads the factory again, once the load in flight ends if one is.
func (m *factoryModel) reload() tea.Cmd {
	if m.loading {
		m.again = true
		return nil
	}
	m.loading = true
	return m.loadCmd()
}

func (m factoryModel) tickCmd() tea.Cmd {
	return m.opts.Tick(factoryRefresh, func(time.Time) tea.Msg { return factoryTickMsg{} })
}

func (m factoryModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	gone := m.dropHeld() // before a key: a stale plan is never put up
	cmd := tea.Batch(gone, m.update(msg))
	m.keepRecapAsking()
	cmd = tea.Batch(cmd, m.dropHeld()) // after new data: a row gone, a PR merged
	if s := m.saveDrafts(); s != nil {
		cmd = tea.Batch(cmd, s)
	}
	if a := m.startAnim(); a != nil {
		cmd = tea.Batch(cmd, a)
	}
	if c := m.startClock(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	return m, cmd
}

// startClock starts the timer of the action in flight on its row
// (factoryBar.busyOn) when none is on its way: a frame a second while it
// runs, whose mark's words change with it; factoryClockMsg ends the chain
// once no row's action runs.
func (m *factoryModel) startClock() tea.Cmd {
	if m.clocking || m.bar.busyOn == nil {
		return nil
	}
	m.clocking = true
	return m.opts.Tick(factoryClockEvery, func(time.Time) tea.Msg { return factoryClockMsg{} })
}

// update changes the model for msg in place and returns what to run.
func (m *factoryModel) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.applyStyles(newStyles(msg.IsDark()))
	case tea.FocusMsg:
		return tea.Batch(m.focusCmd(true), m.focusedCmd(true))
	case tea.BlurMsg:
		return tea.Batch(m.focusCmd(false), m.focusedCmd(false))
	case factoryDataMsg:
		return m.loaded(msg)
	case factoryTickMsg:
		return tea.Batch(m.reload(), m.tickCmd())
	case factoryGotoMsg:
		return tea.Batch(m.gotoKept(), m.takeGoto(), m.gotoTick())
	case settingsShownMsg:
		m.settingsOpen = msg.open
	case factoryGotoTakenMsg:
		return m.gotoWait(msg.r.Item, gotoAsked(msg.r.At, m.now()))
	case factoryAnimMsg:
		m.animating = false // Update starts the next frame while something moves
		if m.moving() {
			m.anim++
		}
	case factoryClockMsg:
		m.clocking = false // Update starts the next second while a row's action runs
	case factoryDoneMsg:
		f := m.inflight
		m.inflight = nil
		cmd, _ := m.bar.update(msg)
		if q := msg.next; q != nil && msg.err == nil && q.plan != nil && m.planHere(*q.plan) && m.repliesStand(q) { // still where its key was pressed
			m.raiseHeld(q.plan.row, q.plan.key)
		}
		return tea.Batch(cmd, m.followed(f, msg.err))
	case factoryExpireMsg:
		cmd, _ := m.bar.update(msg)
		return cmd
	case factoryPreviewDueMsg:
		if msg.seq == m.form.seq {
			return m.previewCmd()
		}
	case factoryPreviewMsg:
		return m.previewed(msg)
	case factoryPagerMsg:
		return m.pagerDone(msg)
	case factoryEditorMsg:
		return m.edited(msg)
	case tea.KeyPressMsg:
		return m.updateKey(msg)
	case tea.MouseMsg:
		return m.updateMouse(msg)
	case tea.PasteMsg:
		return m.paste(msg)
	}
	return nil
}

// focusCmd tells the factory the screen's terminal gained or lost focus,
// with the event's time, taken here on the screen's turn: two reports run
// on their own goroutines in any order, and the factory keeps the newer.
func (m factoryModel) focusCmd(focused bool) tea.Cmd {
	if m.act == nil {
		return nil
	}
	ctx, act, at := m.ctx, m.act, m.now()
	return func() tea.Msg {
		_ = act.Focus(ctx, focused, at) // best effort: a toast held or not is the factory's call
		return nil
	}
}

// loaded takes a read of the factory.
func (m *factoryModel) loaded(msg factoryDataMsg) tea.Cmd {
	m.loading = false
	var cmd tea.Cmd
	if m.again {
		m.again = false
		cmd = m.reload()
	}
	if msg.err != nil {
		m.loadErr = msg.err
		return cmd
	}
	m.data, m.haveData, m.loadErr = msg.data, true, nil
	cmd = tea.Batch(cmd, m.rebind(), m.rebindReady(), m.keepOwner()) // a question they drop leaves its note, which expires
	m.fixCursor()
	if m.selectKey != "" {
		if i := slices.IndexFunc(m.data.Rows, func(r FactoryRow) bool { return r.Key == m.selectKey || r.Title == m.selectKey }); i >= 0 {
			m.selID, m.selectKey = m.data.Rows[i].ID, ""
			m.fixCursor()
		}
	}
	cmd = tea.Batch(cmd, m.cardGone())
	return tea.Batch(cmd, m.gotoKept()) // factory_goto.go: what `magnum goto` asked before home loaded
}

// rebind keeps the answers not sent yet of a task whose questions changed
// to a new revision: those to a question it asks again, with the same
// option, stay; the rest are dropped. The open card's question and mark
// start over when its revision changed; the command expires the note of a
// question it drops. A plan's question up there (a call card's replies)
// is held again, never dropped (factoryBar.cancel): enter on the recap
// asks it again, while it stands.
func (m *factoryModel) rebind() tea.Cmd {
	var cmds []tea.Cmd
	for id, b := range m.batches {
		c := m.data.Cards[id].Question
		if c == nil || c.Revision == b.rev {
			continue
		}
		kept := &factoryBatch{rev: c.Revision, answers: map[string]factoryAnswer{}, needless: map[string]string{}}
		for _, q := range c.Questions {
			key := batchKey(q)
			if a, ok := b.answers[key]; ok && (a.option < 0 || a.option < len(q.Options) && optionAnswer(c, q.Options[a.option]) == a.text) {
				kept.answers[key] = a
			}
			if r, ok := b.needless[key]; ok {
				kept.needless[key] = r
			}
		}
		m.batches[id] = kept
		if m.task != id || (m.view != fvQuestion && m.view != fvRecap) {
			continue
		}
		if ch := m.q.changed; ch != nil { // the recap of the refused batch names the question open again
			if i := m.nextOpen(c, -1); i >= 0 {
				ch.again = i + 1
			}
			continue
		}
		// The old revision's batch is no longer asked: the next key answers
		// the question that is open again.
		cancel, _ := m.bar.cancel()
		cmds = append(cmds, cancel)
		m.asked = nil
		m.startQuestions(id)
	}
	return tea.Batch(cmds...)
}

// rebindReady keeps the state of each ready card the factory still draws as
// it was: a card gone, or drawn again for a new head or new hashes, takes its
// state with it, and the card on screen starts over unread (no mark, no
// diff read, shown now), its question dropped (the command expires the
// note it leaves; a plan's would be held again, factoryBar.cancel).
func (m *factoryModel) rebindReady() tea.Cmd {
	var cmds []tea.Cmd
	for id, rs := range m.readies {
		cards := m.data.Cards[id]
		if cards.Ready != nil && sameCard(rs.bind, cards.Bind) {
			continue
		}
		delete(m.readies, id)
		if cards.Ready != nil && m.view == fvReady && m.task == id {
			cancel, _ := m.bar.cancel()
			cmds = append(cmds, cancel)
			m.asked = nil
			m.freshReady(id, cards.Bind)
		}
	}
	return tea.Batch(cmds...)
}

// cardGone leaves a decision card the factory no longer shows (the task
// moved on; the card of a ready card's answers from your past answers, which
// o opened, is gone once the factory lists none of them, questionSrc),
// unless the action that moved it is still in flight, and the
// card of your PR once its row left home; a question about it is taken
// down: a plan's is held again (factoryBar.cancel), and dropHeld, right
// after, drops it with its words when its row or its PR is gone; any other
// is cancelled.
func (m *factoryModel) cardGone() tea.Cmd {
	if m.inflight != nil && m.inflight.task == m.task {
		return nil
	}
	cards, ok := m.data.Cards[m.task]
	gone := false
	switch m.view {
	case fvQuestion, fvRecap:
		gone = (!ok || m.questionSrc() == nil) && m.q.changed == nil
	case fvReady:
		gone = !ok || cards.Ready == nil
	case fvTask:
		if _, onHome := m.row(m.task); m.task < 0 && !onHome { // your PR merged or closed: no card is left
			m.bar.cancel() // its own note follows
			m.asked = nil
			m.goHome()
			return m.bar.show(m.cardName+" is no longer open", factoryFlashNote)
		}
	}
	if !gone {
		return nil
	}
	m.bar.cancel()
	m.asked = nil
	key := m.taskKey(m.task)
	m.goHome()
	return m.bar.show(key+" no longer waits on that card", factoryFlashNote)
}

// planHere reports whether the operator is still on the view and the row
// where the key of plan p was pressed: home with p's row under the cursor
// (the filter not typed), or that row's card, the same of the two, the
// menu closed and no question or chooser up; for a call card's replies, the
// recap of that row (that it is still the recap of its call card, with the
// replies planned, is repliesStand's check, which every such plan goes up
// behind). The plan's question goes up at once there;
// anywhere else it is held, for its key on its row (factoryBar.raiseHeld),
// and never comes up by itself: a task's recap draws its own question, the
// other cards and the form cut one, the form and
// the filter take a y as text, the help and the log draw one cut line, and
// another row, or the row's other view, is not where it was asked.
func (m factoryModel) planHere(p planOf) bool {
	if m.menu.open || m.bar.asking != nil || m.bar.choose != nil || m.bar.dropped || m.view != p.view {
		return false
	}
	switch m.view {
	case fvHome:
		r, ok := m.selectedRow()
		return ok && !m.filtering && r.ID == p.row
	case fvTask:
		return m.task == p.row
	case fvRecap: // the recap of that row: of its call card, which draws the plan's question as its y/N (repliesStand)
		return m.task == p.row
	}
	return false
}

// raiseHeld puts up the held question of row's plan by key
// (factoryBar.raiseHeld), with what follows its y (factoryQuestion.follow:
// a call card's replies posted leave their card) as the screen's asked.
func (m *factoryModel) raiseHeld(row int64, key string) {
	if m.bar.raiseHeld(row, key) {
		m.asked = m.bar.asking.follow
	}
}

// heldPlanFor is how long a held plan waits for its key on its row:
// engine.StagingDeployWait, the review daemon's own wait for a deploy's
// answer, past which the envs may be in other hands (a test keeps the two
// equal). It bounds P's plans too, whose y binds nothing of the plan.
const heldPlanFor = 10 * time.Minute

// dropHeld takes down a plan's question up past heldPlanFor since its plan
// answered (factoryBar.takeDownOld), and drops each held plan that cannot
// wait any more, with its note (factoryBar.dropHeldNote): one heldPlanFor
// old by the screen's clock, one whose row left home, whose PR is no
// longer the row's open PR, or which magnum's registry says is merged or
// closed (none of these while a refresh fails: the rows are stale).
func (m *factoryModel) dropHeld() tea.Cmd {
	m.bar.pruneNotes(m.now()) // the rows' marks of what ended rowNoteFor ago
	down := m.bar.takeDownOld()
	if len(m.bar.held) == 0 {
		return down
	}
	cmds := []tea.Cmd{down}
	now := m.now()
	m.bar.held = slices.DeleteFunc(m.bar.held, func(h heldPlan) bool {
		why := m.heldGone(h, now)
		if why != "" {
			cmds = append(cmds, m.bar.dropHeldNote(h, why))
		}
		return why != ""
	})
	if len(m.bar.held) == 0 {
		m.bar.held = nil
	}
	return tea.Batch(cmds...)
}

// heldAgeWords say a plan is heldPlanFor old.
func heldAgeWords() string {
	return fmt.Sprintf("the plan waited %d min", int(heldPlanFor/time.Minute))
}

// heldGone is why held plan h cannot wait any more at now; "" while it can.
func (m factoryModel) heldGone(h heldPlan, now time.Time) string {
	p := h.q.plan
	switch {
	case p == nil:
		return "it is no row's"
	case planTooOld(h.q, now):
		return heldAgeWords()
	case !m.haveData || m.loadErr != nil: // stale rows tell nothing of a row gone or a PR merged
		return ""
	}
	r, ok := m.row(p.row)
	switch {
	case !ok:
		return "its row left home"
	case r.PR == nil || r.PR.Ref != p.ref:
		return "its PR is not open"
	case r.PR.Facts == nil:
		return ""
	}
	switch strings.ToUpper(strings.TrimSpace(cleanText(r.PR.Facts.GHState))) {
	case "MERGED":
		return "its PR is merged"
	case "CLOSED":
		return "its PR is closed"
	}
	return ""
}

// keepRecapAsking keeps the recap's question up: the recap is one y for the
// batch, and a key that is not y leaves it open and asking (spec 9.C). A
// call card's recap asks nothing by itself: its enter asks the daemon's
// plan first, whose words are its y/N (factory_calls.go).
func (m *factoryModel) keepRecapAsking() {
	if m.view != fvRecap || m.q.changed != nil || m.bar.asking != nil || m.bar.busy != "" || m.act == nil || m.callCard() {
		return
	}
	c, ok := m.questionCard()
	if !ok {
		return
	}
	sentence := recapQuestion(splitAnswers(c.Questions))
	if sentence == "" {
		return
	}
	task, rev := m.task, c.Revision
	answers, needless := m.batchOf(c)
	f := &factoryFollow{kind: followAnswer, task: task, rev: rev, sent: map[string]string{}, sentNeedless: map[string]string{}}
	for i, text := range answers {
		f.sent[batchKey(c.Questions[i])] = text
	}
	for i, why := range needless {
		f.sentNeedless[batchKey(c.Questions[i])] = why
	}
	act := m.act
	_ = m.ask(f, onRow(task, "answers"), sentence, func(ctx context.Context) (ActionResult, error) {
		return act.Answer(ctx, task, rev, answers, needless)
	}) // a question asks for no timer
}

// moving reports whether something on screen moves: a working row on home,
// a working stage or agent on the task card, the new task while Jira is read.
func (m factoryModel) moving() bool {
	if len(m.g.working) == 0 && len(m.g.spinner.Frames) == 0 {
		return false
	}
	switch m.view {
	case fvHome:
		ids := m.order()
		return slices.ContainsFunc(m.data.Rows, func(r FactoryRow) bool { return r.Mark == MarkWorking && slices.Contains(ids, r.ID) })
	case fvTask:
		c := m.data.Cards[m.task].Task
		return slices.ContainsFunc(c.Stages, func(s CardStage) bool { return s.State == "working" }) ||
			slices.ContainsFunc(c.Agents, func(a CardAgent) bool { return a.State == "working" })
	case fvNew:
		return m.reading()
	}
	return false
}

// startAnim starts the working marks' frames when something moves and none
// is pending; factoryAnimMsg ends the chain once nothing does.
func (m *factoryModel) startAnim() tea.Cmd {
	if m.animating || !m.moving() {
		return nil
	}
	m.animating = true
	return m.opts.Tick(factoryAnimEvery, func(time.Time) tea.Msg { return factoryAnimMsg{} })
}

// home's rows

// order is home's tasks in the order they are drawn: grouped by who they
// wait on, the done ones a visible digest lists left out (its line stands
// for them).
func (m factoryModel) order() []int64 { return m.orderOf(true) }

// orderOf is home's tasks in the order they are drawn, the ones the filter
// and the scope hide left out when narrowed (order), or kept.
func (m factoryModel) orderOf(narrowed bool) []int64 {
	rows := slices.Clone(m.data.Rows)
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].Group < rows[b].Group })
	dig := &factoryPainter{}
	if d := m.digest(); d != nil {
		dig.f.Digest = &Digest{Since: d.Since, Done: cleanAll(d.Done)}
	}
	out := make([]int64, 0, len(rows))
	for _, r := range rows {
		if r.Group == GroupDone && dig.digestLists(cleanText(r.Key)) || narrowed && !m.shown(r) {
			continue
		}
		out = append(out, r.ID)
	}
	return out
}

// shown reports whether home shows row r: it is of the repository scope
// (inRepo) and of the owner scope's owner (ofOwner), and the filter
// matches it.
func (m factoryModel) shown(r FactoryRow) bool {
	return m.inRepo(r) && m.ofOwner(r) && factoryMatch(r, m.filter.Value())
}

// homeList is how many lines home's list has at the view's height, as the
// painter draws it (homeBody): beside the lines of a question that wraps
// (homeAsk) and the why panel while it shows. The page keys step by it.
func (m factoryModel) homeList() int {
	list, _ := m.homeBody(m.homeAsk())
	return list
}

// homeBody is homeBody at the view's height beside ask lines of a question,
// for home's rows in the order drawn (the filter's and the scope's, the
// digest's done rows left out) and its cursor.
func (m factoryModel) homeBody(ask int) (int, bool) {
	_, selected := m.selectedRow()
	why := slices.ContainsFunc(m.order(), func(id int64) bool {
		r, _ := m.row(id)
		return hasWhy(r)
	})
	return homeBody(m.viewHeight(), ask, selected, m.filtering, why)
}

// homeAsk are the lines of home's question that wraps (askLines), the
// rule's own left out: at most half of the list beside no question, plus
// one; 0 when no question wraps.
func (m factoryModel) homeAsk() int {
	if !m.bar.asksWrapped() {
		return 0
	}
	return len(m.homeAskLines()) - 1
}

// homeAskLines are the lines of home's question that wraps, the last of
// them the rule's.
func (m factoryModel) homeAskLines() []string {
	list, _ := m.homeBody(0)
	return m.bar.askLines(max(m.viewWidth()-4, 1), 1+list/2)
}

// narrowed reports whether the filter, the repository scope or the owner
// scope hides rows of home.
func (m factoryModel) narrowed() bool {
	return m.repo() != "" || m.owner != "" || strings.TrimSpace(m.filter.Value()) != ""
}

// factoryMatch reports whether the filter q matches row r, as the board's
// filter matches its rows by their words, but each word a substring: every
// word of q, in any case, is in the row's key, its title, its repository
// or its PR's number (#4530, its ref). An empty q matches every row.
func factoryMatch(r FactoryRow, q string) bool {
	words := strings.Fields(strings.ToLower(q))
	if len(words) == 0 {
		return true
	}
	fields := []string{r.Key, r.Title, r.Repo, r.GitHub, r.Jira}
	if r.PR != nil {
		fields = append(fields, r.PR.Ref)
	}
	for i, f := range fields {
		fields[i] = strings.ToLower(cleanText(f))
	}
	for _, w := range words {
		if !slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(f, w) }) {
			return false
		}
	}
	return true
}

// factoryRowRepo is the row's repository ("owner/name") in its parts: no
// owner for a bare name, neither for a row that names none.
func factoryRowRepo(r FactoryRow) (owner, name string) {
	repo := cleanText(r.Repo)
	if owner, name, ok := strings.Cut(repo, "/"); ok {
		return owner, name
	}
	return "", repo
}

// factoryRowOwner is the owner of the row's repository: "" for a row that
// names none.
func factoryRowOwner(r FactoryRow) string {
	owner, _ := factoryRowRepo(r)
	return owner
}

// repo is the repository scope, opts.Repo ("" = every repository).
func (m factoryModel) repo() string { return strings.TrimSpace(m.opts.Repo) }

// inRepo reports whether row r is in the repository scope, by the board's
// rule (repoInScope): every row with no scope, else the scope's rows and a
// row that names no repository, which every scope shows.
func (m factoryModel) inRepo(r FactoryRow) bool {
	owner, name := factoryRowRepo(r)
	return name == "" || repoInScope(owner, name, m.repo())
}

// ofOwner reports whether row r is in the owner scope: every row with no
// scope, else the scope owner's (case aside) and a row that names no
// owner, which every scope shows.
func (m factoryModel) ofOwner(r FactoryRow) bool {
	o := factoryRowOwner(r)
	return m.owner == "" || o == "" || sameOwner(o, m.owner)
}

// owners are the owners of home's rows in the repository scope, as O
// cycles them: the board's order (ownerOrder), daemon.default_repo's
// owner first.
func (m factoryModel) owners() []string {
	owners := make([]string, 0, len(m.data.Rows))
	for _, r := range m.data.Rows {
		if m.inRepo(r) {
			owners = append(owners, factoryRowOwner(r))
		}
	}
	return ownerOrder(owners, homeOwner(m.opts.DefaultRepo, m.repo()))
}

// setOwner changes the owner scope and tells opts.OwnerChanged.
func (m *factoryModel) setOwner(owner string) {
	m.owner = owner
	if m.opts.OwnerChanged != nil {
		m.opts.OwnerChanged(owner)
	}
}

// nextOwner moves O's owner scope on, as the board's O (ownerAfter); the
// cursor stays on its row or goes to the nearest one shown.
func (m *factoryModel) nextOwner() tea.Cmd {
	owners := m.owners()
	if len(owners) == 0 {
		return m.note("no owner to show alone")
	}
	m.setOwner(ownerAfter(owners, m.owner))
	m.fixCursor()
	return m.note(ownerNote(m.owner))
}

// keepOwner is the board's rule for an owner scope whose owner has no rows
// (its last one left, or none at the start): home shows every owner again,
// a change OwnerChanged hears, and the footer says why. A read without your
// PRs (OwnUnread) proves no owner gone, so the scope stays, as the board's
// does on a load that failed.
func (m *factoryModel) keepOwner() tea.Cmd {
	if m.owner == "" || m.data.OwnUnread || slices.ContainsFunc(m.owners(), func(o string) bool { return sameOwner(o, m.owner) }) {
		return nil
	}
	gone := m.owner
	m.setOwner("")
	return m.note("owner: all (" + gone + " has no tasks or PRs now)")
}

// row is the task id's row.
func (m factoryModel) row(id int64) (FactoryRow, bool) {
	i := slices.IndexFunc(m.data.Rows, func(r FactoryRow) bool { return r.ID == id })
	if i < 0 {
		return FactoryRow{}, false
	}
	return m.data.Rows[i], true
}

// selectedRow is the row under home's cursor.
func (m factoryModel) selectedRow() (FactoryRow, bool) {
	if !slices.Contains(m.order(), m.selID) {
		return FactoryRow{}, false
	}
	return m.row(m.selID)
}

// fixCursor keeps the cursor on its task, or at its place when the task left.
// A row the filter or the scope hides keeps no cursor: it goes to the
// nearest row shown, the next one first, as the board's does; with none
// shown, the row stays the cursor's for when the filter lets it show.
func (m *factoryModel) fixCursor() {
	ids := m.order()
	if len(ids) == 0 {
		m.selIdx = 0
		if !m.narrowed() {
			m.selID = 0
		}
		return
	}
	if i := slices.Index(ids, m.selID); i >= 0 {
		m.selIdx = i
		return
	}
	if all := m.orderOf(false); m.narrowed() {
		if at := slices.Index(all, m.selID); at >= 0 {
			for d := 1; d < len(all); d++ {
				for _, j := range []int{at + d, at - d} {
					if j >= 0 && j < len(all) && slices.Contains(ids, all[j]) {
						m.selID, m.selIdx = all[j], slices.Index(ids, all[j])
						return
					}
				}
			}
		}
	}
	m.selIdx = min(max(m.selIdx, 0), len(ids)-1)
	m.selID = ids[m.selIdx]
}

// moveTo puts the cursor on the row at place i of the order.
func (m *factoryModel) moveTo(i int) {
	ids := m.order()
	if len(ids) == 0 {
		return
	}
	m.selIdx = min(max(i, 0), len(ids)-1)
	m.selID = ids[m.selIdx]
}

func (m factoryModel) taskKey(id int64) string {
	if r, ok := m.row(id); ok && r.Key != "" {
		return cleanText(r.Key)
	}
	if c, ok := m.data.Cards[id]; ok && c.Task.Key != "" {
		return cleanText(c.Task.Key)
	}
	return fmt.Sprintf("task %d", id)
}

// digest is the digest to draw: the factory's, unless the operator
// dismissed it with a key.
func (m factoryModel) digest() *Digest {
	d := m.data.Digest
	if d == nil || (m.digestGone && d.Since.Equal(m.digestSeen)) {
		return nil
	}
	return d
}

// needsYou counts the tasks that need the operator.
func (m factoryModel) needsYou() int {
	n := 0
	for _, r := range m.data.Rows {
		if r.Group == GroupNeedsYou {
			n++
		}
	}
	return n
}

// windowTitle says how many things need the operator (spec 9.F): the
// waits line's count (Needs) when the screen has it, else its rows in NEEDS
// YOU; it never looks like the marker reveal puts on herdr's client.
func (m factoryModel) windowTitle() string {
	n := m.needsYou()
	if l := m.data.Needs; l != nil {
		n = l.Len()
	}
	switch n {
	case 0:
		return "factory · nothing waits on you"
	case 1:
		return "factory · 1 needs you"
	default:
		return fmt.Sprintf("factory · %d need you", n)
	}
}

// view

// factoryFrameKey is everything a frame shows (AGENTS.md: frames are cached
// by fingerprint): the screen, its size and palette, the bar's state, the
// action log's generation, the mouse and its menu, and a fingerprint of the
// painter's data (the spinner's frame among it); the clock is in it by the second.
type factoryFrameKey struct {
	view          factoryView
	width, height int
	dark          bool
	question      string
	choose        string // E's chooser up (stagingChoice.key), as on the board
	held          string // the held plans' marker (factoryBar.heldMarker)
	note          string
	noteKind      factoryFlashKind
	busy          string
	logGen        int64
	mouseOn       bool
	menu          ctxMenu
	clock         int64
	data          uint64
	waits         string // the waits line as drawn (factory_needs.go)
}

func (m factoryModel) frameKey() factoryFrameKey {
	return factoryFrameKey{view: m.view, width: m.width, height: m.height, dark: m.st.dark,
		question: m.bar.question(), choose: m.bar.choose.key(), held: m.bar.heldMarker(), note: m.bar.flash, noteKind: m.bar.flashKind, busy: m.bar.busy,
		logGen: m.bar.log.generation(), mouseOn: m.mouseOn, menu: m.menu, clock: clockKey(m.opts.Now),
		data: fingerprint(m.payload()), waits: m.waitsLine(m.viewWidth())}
}

// View draws the screen, or the last frame when nothing it shows changed.
func (m factoryModel) View() tea.View {
	v := newView(m.cache.get(m.frameKey(), m.render))
	v.WindowTitle = m.windowTitle()
	v.ReportFocus = true
	return withMouse(v, m.mouseOn)
}

func (m factoryModel) viewWidth() int { return cmp.Or(m.width, factoryDefaultW) }

// viewHeight is the height a view's painter draws in: the screen's, less
// the waits line render puts under the title (factory_needs.go).
func (m factoryModel) viewHeight() int { return m.screenHeight() - needsLines(m.data.Needs) }

// screenHeight is the screen's whole height.
func (m factoryModel) screenHeight() int { return cmp.Or(m.height, 40) }

// payload is what the painter of the current view draws.
func (m factoryModel) payload() any {
	switch m.view {
	case fvQuestion:
		c, _ := m.questionCard()
		return c
	case fvRecap:
		c, _ := m.questionCard()
		return c
	case fvReady:
		c, _ := m.readyCard()
		return c
	case fvTask:
		return m.taskCard()
	case fvNew:
		return m.newTaskForm()
	case fvHelp:
		return [2]any{m.scroll, m.helpContent(m.viewWidth())}
	case fvLog:
		return [2]any{m.scroll, m.logContent(m.viewWidth())}
	}
	return m.homeFrame()
}

func (m factoryModel) render() string {
	w, h := m.viewWidth(), m.viewHeight()
	now := m.now()
	var frame string
	switch p := m.payload().(type) {
	case factoryFrame:
		frame, _ = renderFactory(p, w, h, m.st, m.g, now)
	case QuestionCard:
		if m.view == fvRecap {
			frame = renderQuestionRecap(p, w, h, m.st, m.g, now)
		} else {
			frame = renderQuestionCard(p, w, h, m.st, m.g, now)
		}
	case ReadyCard:
		frame = renderReadyCard(p, w, h, m.st, m.g, now)
	case TaskCard:
		frame, _ = renderTaskCard(p, w, h, 0, m.st, m.g, now)
	case NewTaskForm:
		frame = renderNewTask(p, w, h, m.st, m.g, now)
	default:
		frame = m.boxScreen(w, h)
	}
	frame = withLineUnder(frame, m.waitsLine(w), m.data.Needs != nil) // what waits on you, on every view
	h = m.screenHeight()
	if m.menu.open {
		lines := strings.Split(frame, "\n")
		for len(lines) < h {
			lines = append(lines, "")
		}
		items := m.menuItems()
		l := placeMenu(items, m.menu.sel, m.menu.x, m.menu.y, w, h)
		overlay(lines, m.st.menuBox(items, m.menu.sel, l, m.g.mode == IconsASCII), l.x, l.y, w)
		frame = strings.Join(lines[:min(len(lines), h)], "\n")
	}
	return frame
}

// rule is the bar's note for a card's rule, or E's chooser while it is up;
// "" when it has neither.
func (m factoryModel) rule() string {
	if c := m.bar.choose; c != nil {
		return c.line(m.bar.st, max(m.viewWidth()-4, 1))
	}
	return m.bar.note(max(m.viewWidth()-4, 1))
}

// homeFrame is home as the painter draws it.
func (m factoryModel) homeFrame() factoryFrame {
	d := m.data
	rows := d.Rows
	if m.narrowed() { // the filter's and the scope's rows; the chips count every one
		rows = slices.DeleteFunc(slices.Clone(d.Rows), func(r FactoryRow) bool { return !m.shown(r) })
	}
	owners := m.owners()
	short, long := stalledLines(d.StalledEnvs, m.now()) // a staging env nothing deploys: once, beside the machine's facts
	wide := d.BlockingLong
	if len(wide) == 0 && len(long) > 0 { // the wide form takes the place of the short facts: keep theirs
		wide = d.Blocking
	}
	f := factoryFrame{Repos: d.Repos, Rows: rows, Blocking: append(slices.Clone(d.Blocking), short...),
		BlockingLong: append(slices.Clone(wide), long...), RuleChip: d.RuleChip, Flash: d.Flash, FlashFailed: d.FlashFailed, FlashExpired: d.FlashExpired,
		Decisions: d.Decisions, Next: d.Next, Digest: m.digest(), Spinner: m.anim, Cursor: -1,
		repo: m.repo(), owner: m.owner, owners: len(owners) > 1, waitsLine: d.Needs != nil}
	if m.narrowed() {
		f.all, f.filter, f.ownerNext = d.Rows, strings.TrimSpace(cleanInput(m.filter.Value())), ownerAfter(owners, m.owner)
		f.hidden = len(m.orderOf(false)) - len(m.order())
	}
	if m.filtering {
		t := lineTyped(m.filter)
		f.input = &t
	}
	if _, ok := m.selectedRow(); ok {
		f.Cursor = slices.IndexFunc(rows, func(r FactoryRow) bool { return r.ID == m.selID })
	}
	// Answers not sent yet are the screen's: the row's line under the rule
	// counts them, and the rule says nothing is sent (spec 9.C, 9.G).
	f.Rows = slices.Clone(rows)
	for i, r := range f.Rows {
		answered, total, last, ok := m.unsent(r.ID)
		if !ok {
			continue
		}
		count := fmt.Sprintf("%d answered, %d to go", answered, total-answered)
		for _, help := range []*string{&f.Rows[i].Help, &f.Rows[i].HelpShort, &f.Rows[i].HelpLong} {
			if *help != "" {
				*help += m.g.sep + count
			}
		}
		if f.Rows[i].Help == "" {
			f.Rows[i].Help = count
		}
		if r.ID == m.selID {
			f.Flash = fmt.Sprintf("%s you answered %d of %d%snothing sent yet", last.In(m.now().Location()).Format("15:04"),
				answered, total, m.g.sep)
		}
	}
	f.Hints = m.homeHints()
	// the screen's own actions and what the daemons hold, on their rows wherever the cursor is
	f.marks, f.plans, f.queued = m.rowMarks(fvHome), m.bar.plansWaiting(), d.Queued
	f.rule = m.bar.view(max(m.viewWidth()-4, 1))
	if m.loadErr != nil && m.bar.onlyMarker() { // the refresh failure wins over the held plans' marker
		f.rule = ""
	}
	if m.bar.asksWrapped() { // a question that wraps takes the body's last lines above the rule, as on the board
		lines := m.homeAskLines()
		for _, l := range lines[:len(lines)-1] {
			f.ask = append(f.ask, "   "+l)
		}
		f.rule = lines[len(lines)-1]
	}
	switch {
	case !m.haveData && m.loadErr != nil:
		f.status = m.st.Err.Render("could not read the factory: " + errLine(m.loadErr))
	case !m.haveData:
		f.status = m.st.Dim.Render("reading the factory's tasks…")
	case m.loadErr != nil && f.rule == "":
		f.rule = m.st.Err.Render(m.g.fail + " refresh failed: " + errLine(m.loadErr))
	}
	return f
}

// homeHints are home's key hints for the row under the cursor: on your
// PR's row its card and its PR's keys, T on a task's row, O while the rows span several
// owners, and E on a row it deploys (dropped first on a narrow line);
// while the filter is typed, its own.
func (m factoryModel) homeHints() []hint {
	if m.filtering {
		return []hint{{"enter", "keep the filter"}, {"esc", "clear it"}, {"↑ ↓", "move"}}
	}
	var hs []hint
	r, ok := m.selectedRow()
	switch {
	case ok && r.yourPR():
		enter := "PR card"
		if m.openVerb(r) == "answer" { // the call card of what its fixer left you
			enter = "answer"
		}
		hs = append(hs, hint{"enter", enter}, hint{"f", "fix"}, hint{"F", prFixOffVerb(*r.PR)})
		if r.PR.RecreateDBs {
			hs = append(hs, recreateHint)
		}
		if r.PR.Fixing {
			hs = append(hs, hint{"K", "stop"})
		}
		hs = m.reportHints(append(append(hs, m.undoHints(r, true)...), hint{"b", "PR"}), r.ID)
	case ok:
		hs = append(hs, hint{"enter", m.openVerb(r)})
		if r.PR != nil && r.PR.Fixing { // magnum's loop on the task's PR
			hs = append(hs, hint{"K", "stop magnum"})
		}
		hs = m.reportHints(append(hs, m.undoHints(r, true)...), r.ID)
	}
	deploys, deployFirst := m.deployFirstHint(r)
	if ok && deployFirst { // the row's move: right after enter
		hs = slices.Insert(hs, min(1, len(hs)), deploys)
	}
	if _, ok := m.nextDecision(); ok {
		hs = append(hs, hint{"a", "oldest ask"})
	}
	if follow := m.followHint(r); ok && follow != "" {
		hs = append(hs, hint{"o", follow})
	} else if pane := m.paneHint(r); ok && m.act != nil && pane != "" {
		hs = append(hs, hint{"o", pane})
	}
	if ok && m.act != nil && !r.yourPR() { // the task's liaison (talkKey); your PR has no task
		hs = append(hs, hint{"T", "talk"})
	}
	if m.act != nil {
		hs = append(hs, hint{"n", "new task"})
	}
	if m.filter.Value() != "" {
		hs = append(hs, hint{"esc", "clear filter"})
	}
	if len(m.owners()) > 1 { // as the board's: O has an owner to show alone
		hs = append(hs, hint{"O", "owner"})
	}
	if _, _, why := m.stagingRow(r); ok && m.act != nil && why == "" && !deployFirst { // last before ?: the first a narrow line drops
		hs = append(hs, hint{"E", "staging"})
	}
	return append(hs, hint{"?", "more"})
}

// followHint is what o follows on row r ("follow live.log"): the output
// the factory runs for its task while no agent of it works; "" for none
// (o steps into a pane), and on a row whose o is magnum's pane.
func (m factoryModel) followHint(r FactoryRow) string {
	f := m.followOf(r.ID)
	if f == "" || magnumsPane(r) {
		return ""
	}
	return "follow " + cleanText(filepath.Base(f))
}

// paneHint names the pane o steps into, in the approved frames' words: the
// pane that asked a task's questions, the pane of magnum's review while the
// PR's fix loop waits on magnum's re-review of its push and magnum's round
// of it runs (FactoryPR.ReviewRuns; none while it waits to start, when no
// pane of it may be live: o then says why), the pane of the agent a row
// waits on ("pane fixing bart"), else, for a task that needs you, the step
// in itself; "" for a row with no pane to step into (a review by a person, a
// queued or a done task): o is not offered there.
func (m factoryModel) paneHint(r FactoryRow) string {
	if r.Group == GroupNeedsYou && !r.yourPR() && m.data.Cards[r.ID].Question != nil {
		return "pane that asked"
	}
	if pr := r.PR; pr != nil && pr.Rereview {
		if pr.ReviewRuns {
			return "pane of magnum's review"
		}
		return ""
	}
	for _, w := range r.WaitsOn {
		if who := strings.ToLower(cleanText(w.Who)); who == "agent" || who == "agents" {
			what, _, _ := strings.Cut(cleanText(w.What), ",")
			what, _, _ = strings.Cut(what, strings.TrimSpace(m.g.sep))
			what, _, _ = strings.Cut(what, " (")
			if what = strings.TrimSpace(what); what != "" {
				return "pane " + what
			}
		}
	}
	switch {
	case magnumsPane(r):
		return "magnum's pane"
	case r.Group == GroupNeedsYou:
		return "step in"
	}
	return ""
}

// magnumsPane reports whether o on row r steps into magnum's pane of its
// PR rather than the factory's: your PR's row, and a task's whose PR
// magnum's fixer works on (its row waits on "magnum fixes #N", or on
// "magnum re-reviews #N" while the loop waits on the review of its push:
// magnum's open then opens the review's pane, open_factory.go).
func magnumsPane(r FactoryRow) bool {
	return r.yourPR() || r.PR != nil && r.PR.Fixing
}

// unsent counts a task's answers: answered of total questions, when the
// last answer not sent yet was given; ok is false when it has none unsent.
func (m factoryModel) unsent(id int64) (answered, total int, last time.Time, ok bool) {
	c, b := m.data.Cards[id].Question, m.batches[id]
	if c == nil || b == nil || b.rev != c.Revision || len(b.answers) == 0 {
		return 0, 0, time.Time{}, false
	}
	for _, q := range c.Questions {
		total++
		if q.Answer != "" {
			answered++
			continue
		}
		if a, has := b.answers[batchKey(q)]; has {
			answered, ok = answered+1, true
			if a.at.After(last) {
				last = a.at
			}
		}
	}
	return answered, total, last, ok
}

// openVerb says what enter opens for a row.
func (m factoryModel) openVerb(r FactoryRow) string {
	switch c := m.data.Cards[r.ID]; {
	case r.Group == GroupNeedsYou && c.Question != nil:
		return "answer"
	case r.Group == GroupNeedsYou && c.Ready != nil:
		return "decide"
	}
	return "task card"
}

// fingerprint is a hash of everything v holds, its pointers followed and
// its unexported fields read: two values that draw the same frame hash the
// same, and a change of anything they draw changes it.
func fingerprint(v any) uint64 {
	h := fnv.New64a()
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Invalid:
			h.Write([]byte{0})
		case reflect.Pointer, reflect.Interface:
			if v.IsNil() {
				h.Write([]byte("nil"))
				return
			}
			walk(v.Elem())
		case reflect.Struct:
			if v.Type() == reflect.TypeFor[time.Time]() { // its instant; its location is the clock's
				fmt.Fprint(h, v.Field(0).Uint(), v.Field(1).Int())
				return
			}
			for _, f := range v.Fields() {
				walk(f)
			}
		case reflect.Slice, reflect.Array:
			fmt.Fprint(h, "[", v.Len())
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Map:
			keys := v.MapKeys()
			sort.Slice(keys, func(a, b int) bool { return fmt.Sprint(keys[a]) < fmt.Sprint(keys[b]) })
			for _, k := range keys {
				walk(k)
				walk(v.MapIndex(k))
			}
		case reflect.String:
			fmt.Fprintf(h, "%q", v.String())
		case reflect.Bool:
			fmt.Fprint(h, v.Bool())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			fmt.Fprint(h, v.Int(), ";")
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			fmt.Fprint(h, v.Uint(), ";")
		case reflect.Float32, reflect.Float64:
			fmt.Fprint(h, v.Float(), ";")
		default: // funcs and channels draw nothing
		}
	}
	walk(reflect.ValueOf(v))
	return h.Sum64()
}

// boxScreen is the help or the action log: a title, the box, the rule (the
// bar's question when one is asked, else its note) and the keys.
func (m factoryModel) boxScreen(w, h int) string {
	p := &prbPainter{st: m.st, pal: newPRBPalette(m.st), g: m.g}
	title, content, closer := "help", m.helpContent(w), hint{"?", "close"}
	if m.view == fvLog {
		title, content, closer = "action log", m.logContent(w), hint{logKey, "close"}
	}
	bodyH := max(h-3, 1)
	body, below := p.box(content, w, bodyH, m.scroll)
	for len(body) < bodyH {
		body = append(body, "")
	}
	lines := append([]string{" " + m.st.Title.Render("magnum factory") + m.st.Dim.Render(m.g.sep+title)}, body[:bodyH]...)
	lines = append(lines, p.footerRule(w, m.bar.view(max(w-4, 1)), below), " "+m.st.fitHints(w-1, []hint{{"j k", "scroll"}, closer, {"q", "quit"}}, []hint{closer}))
	if len(lines) > h {
		lines = lines[len(lines)-h:]
	}
	for i, l := range lines {
		lines[i] = truncate(l, w)
	}
	return strings.Join(lines, "\n")
}

// dropHints are hs without the keys milestone 1a's screen does not have.
func dropHints(hs []hint, keys ...string) []hint {
	return slices.DeleteFunc(slices.Clone(hs), func(h hint) bool { return slices.Contains(keys, ansi.Strip(h.key)) })
}
