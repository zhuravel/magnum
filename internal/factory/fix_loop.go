package factory

// A fix loop's own record and its ends (DECISIONS "The factory's fix loop
// settles and cycles"). pr_work holds where the loop is (its phase, head,
// cycle and cap, its lease); what the loop carries from cycle to cycle,
// which 0009 has no column for, is loop.json in the PR work's folder (no
// migration): when it started and who asked, the fixer's turns on the PR,
// the last cycle's report and the calls its fixer left you (NeedsYou,
// Answered, and its details of the author's calls among them, Details)
// while its push is re-reviewed, the calls earlier cycles left
// and the loop carries to its end (Carried, fixwork.FixCarry, as the
// engine's FixState.Carried), the keys of the items its fixer leaves alone
// (Waits, as FixState.Waits: the external file marks them), the
// optional calls its fixers left you, which hold nothing (Optional), the forced
// re-review it asked of magnum (ReReview: the effect keyed by its FixRef)
// and the attention its end raised on magnum's PR row (Attention), which
// `magnum fix --done` lifts. A loop ends (endFixLoop) quietly, done or moved
// on (idle), or needing you (held), and every end that needs you raises
// the PR's attention by request (fixwork.ReqFixAttention: Raise, the end's
// words as its why, the cap's words before any calls it carries, and the
// cause needs_you, capped or failed; the reviewer's P2-4 on T4a.2), with
// the factory's own alert. The fixer is parked and its checkout let go at
// every end, so a loop that waits for you holds no fix copy and counts
// toward no fix_max_active.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixLoopFile is the loop's record in the PR work's folder.
const fixLoopFile = "loop.json"

// The causes of an attention a loop's end raises on magnum's PR row
// (fixwork.AttentionPayload.Cause).
const (
	causeNeedsYou = "needs_you"
	causeCapped   = "capped"
	causeFailed   = "failed"
)

// fixLoop is a fix loop's record (loop.json): the file's doc.
type fixLoop struct {
	Work      int64                  `json:"work"`
	StartedAt time.Time              `json:"started_at"`
	By        string                 `json:"by,omitempty"`
	Runs      int                    `json:"runs,omitempty"`
	Report    string                 `json:"report,omitempty"`
	NeedsYou  []string               `json:"needs_you,omitempty"`
	Answered  []string               `json:"answered,omitempty"`
	Carried   []fixwork.FixCarry     `json:"carried,omitempty"`
	Waits     []string               `json:"waits,omitempty"`
	Optional  []fixwork.OptionalCall `json:"optional,omitempty"`
	// Details are the fixer's details of the author's calls among NeedsYou
	// (its report's "## Call details", fixwork.DetailsOf): the next cycle
	// carries them with the calls (fixwork.CarryOn), so the call card of a
	// carried call draws them too.
	Details map[string]fixwork.CallDetail `json:"details,omitempty"`
	// Holds are magnum's own threads the loop holds for you: the reversals
	// it went on beside (fix_reversal.go), each also a call it carries
	// (Carried, Calls). Every cycle's external file names them (Held), so
	// its fixer leaves them alone, until your decision in one lifts its
	// hold (handOthers).
	Holds []fixwork.HeldThread `json:"holds,omitempty"`
	// Defaults are the author's calls whose clearly smaller and safer
	// option the PR's fixers took by default (fix_defaults.go): no call of
	// the loop's, which it neither waits on nor ends needing you for,
	// carried by the next loop as the optional calls are. Each thread's
	// call, from its At, is one `magnum fix --decide` takes once the loop
	// ended (fixerCalls).
	Defaults []fixwork.DefaultCall `json:"defaults,omitempty"`
	// LocalDefaults are the findings of the factory's local review whose
	// safer option the loop's fixers took by default (fix_defaults.go): no
	// thread carries them, and they hold nothing either. The loop's end
	// names those it took as information; the next loop does not carry
	// them, as no --decide takes them.
	LocalDefaults []fixwork.LocalDefault `json:"local_defaults,omitempty"`
	// Shots are the screenshots of the PR's description that the loop's
	// pushed commits made stale, as its fixers listed them (retake.go,
	// settleShots): the factory retakes them at the loop's end, never you.
	// The next loop does not carry them: the retake's record does.
	Shots []fixwork.StaleShot `json:"shots,omitempty"`
	// Judged are the people's review bodies a fixer of the PR judged to
	// ask for nothing beyond their review's inline threads (fix_summary.go),
	// carried by the next loop: the look answers such a body once every
	// thread of its review has its answer.
	Judged    []summaryJudged `json:"judged,omitempty"`
	ReReview  *fixReReview    `json:"rereview,omitempty"`
	Attention *loopAttention  `json:"attention,omitempty"`
	// Over is the attention an earlier loop's held end raised on magnum's
	// PR row that this loop started over, while it is not lifted (nil after
	// a push: magnum's re-review of it replaces that attention). A failed or
	// capped end keeps its decision calls in its own words
	// (fixwork.KeepDecisions), and a quiet end that built every decision it
	// asks lifts it (Lift, liftOver; the engine's liftDecided).
	Over *loopAttention `json:"over,omitempty"`
	// Lift is what the last settle found the loop built of Over's calls
	// when it covers them all: the decisions built and the calls left as
	// optional calls (nil: none, or not all).
	Lift  *loopLift `json:"lift,omitempty"`
	Ended string    `json:"ended,omitempty"`
	// ContextUnknown is when the PR's fixer pane first showed no context
	// figure (fix.context_unknown, said once per PR until a figure is
	// read), which every loop on the PR keeps (beginLoop).
	ContextUnknown time.Time `json:"context_unknown,omitzero"`
	// Calls are the fixer's calls a loop's held end asks you to decide, by
	// the id of each thread's first comment, with when the fixer made each
	// (the engine's kvPRFixCalls): set at the end (recordCalls), kept by
	// the next loop while that attention is not lifted, joined at a start
	// by the calls a decide planned against (fix_decided.go), and read into
	// the external file's decision marks (fixerCalls). CallsAt is when this
	// loop's settles took each call (a cycle's settle reads the report).
	Calls   map[string]time.Time `json:"calls,omitempty"`
	CallsAt map[string]time.Time `json:"calls_at,omitempty"`
	// Spans are the times the PR's loops were at work, a span per cycle,
	// the last ones, oldest first (To zero: at work now): a word of yours
	// made in one may be a gh fixer's, which posts as you (busy). A cycle's
	// span opens at its start (beginLoop for a loop's first, startFix for a
	// next one) and closes at its push's re-review (toReviewing) or at any
	// end of its loop (endFixLoop, cutLoop, failFix), and a start closes one
	// a crash left open (openSpan): no re-review and no ended loop holds a
	// word of yours. A start that did not go out (refused, the lane
	// switched off) leaves no span (dropStartSpan). SpansCut says the
	// record dropped its oldest spans for the bound (fixLoopSpans): every
	// time before the oldest it keeps is then busy.
	Spans    []loopSpan `json:"spans,omitempty"`
	SpansCut bool       `json:"spans_cut,omitempty"`
	// Unstarted says no turn of this loop went out yet: beginLoop sets it
	// and the loop's first turn clears it (turnStarted). The next loop
	// starts from what an unstarted loop started from (beginLoop), so a
	// start that did not go out drops no call of yours.
	Unstarted bool `json:"unstarted,omitempty"`
	// StartWait is why the loop waits to start while it is Unstarted
	// (fixwork.StartWait*, fix_starting.go): the readers say it with the
	// word "starting", never that the loop fixes. "" before its first wait.
	StartWait string `json:"start_wait,omitempty"`
	// OthersUnread is what the fixer of the last cycle did not get of the
	// other reviewers' items ("not read (HTTP 502)"; "" when it got all).
	OthersUnread string `json:"others_unread,omitempty"`
	// Counts are what the factory's loops on the PR did, carried across its
	// loops as Runs is (nextLoop): the factory's countable record of its
	// fix loops, which the readers of the fix records take from the PR's
	// flip on (FixRecords, FixLoopsOf).
	Counts fixCounts `json:"counts,omitzero"`
	// CIHead is the head the loop's first cycle fixed the failed CI of (a CI
	// fix, fix_ci.go: its record's start there takes the loop's outcome) and
	// CIChecks the failed required entries it fixed; "" for a loop on
	// findings. The next cycles fix the re-review's findings.
	CIHead   string   `json:"ci_head,omitempty"`
	CIChecks []string `json:"ci_checks,omitempty"`
	// QAHead is the head the loop's first cycle fixed staging QA's bugs at
	// (a QA-only fix, fix_qa.go), QAEnv the staging env QA found them on and
	// QABugs their file in the PR work's folder, which the first turn gets
	// beside its report; "" for any other loop. The next cycles fix the
	// re-review's findings.
	QAHead string `json:"qa_head,omitempty"`
	QAEnv  string `json:"qa_env,omitempty"`
	QABugs string `json:"qa_bugs,omitempty"`
	// Mode is FixModeMerge for a loop that merges the PR's parent alone
	// (fix_parent_request.go), "" for a fix; Asked is the plan its y bound
	// it to (nil: `--yes`), which its step checks again after its fetch.
	// ForMerge is the conflict a fix asked on a clean review starts for
	// alone (the request's fetch), nil for none. ParentRefused is why the
	// daemon did not push its merge of the parent in the loop's first
	// cycle, which the loop's end puts under needs you (withParent), ""
	// when it merged or had nothing to merge.
	Mode          string            `json:"mode,omitempty"`
	Asked         *FixAsked         `json:"asked,omitempty"`
	ForMerge      *fixwork.Conflict `json:"for_merge,omitempty"`
	ParentRefused string            `json:"parent_refused,omitempty"`
	// Late is the failed turn of the loop before, whose kept merge this one
	// may take up (fix_late.go).
	Late *lateWork `json:"late,omitempty"`
	// LateLeft says a stop, or another end short of the loop's own, came
	// after this loop failed: no later loop takes up what it left.
	LateLeft bool `json:"late_left,omitempty"`
	// Stray says a loop before this one may have left the checkout at a
	// kept merge, and a pane kept it from its release: the claim takes its
	// switch to the head as done, so the first step goes back to it.
	Stray bool `json:"stray,omitempty"`
	// Look says the look queued the loop (fix_open_start.go): its first
	// turn counts toward autofix_max_loops (the ledger's Starts), but for a
	// start on a conflict with the base alone that the cap left free (Free:
	// the head it was queued at, from its ask; "" for any other loop), whose
	// first turn records that head as the ledger's ConflictLoop instead
	// (fixwork.FreeConflict: one such loop a head). Others says
	// its first cycle answers the other reviewers' items alone, magnum's
	// review having found nothing (fix_others.go): a turn whose read of them
	// fails, or shows nothing waiting, gets no prompt. NoReview says the loop
	// works on a head no review of magnum's stood at, in a manual repository
	// (fix_manual.go): its run's PR carries no review, its prompt names none,
	// and its push gets no re-review of magnum's, so it ends after its cycle.
	Look     bool   `json:"look,omitempty"`
	Free     string `json:"free,omitempty"`
	Others   bool   `json:"others,omitempty"`
	NoReview bool   `json:"no_review,omitempty"`
	// Polish are the threads of the optional findings the loop's first cycle
	// is on, judged worth a fix (verdicts.go).
	Polish []int64 `json:"polish,omitempty"`
	// ParkOwed is the park of the PR's fixer a loop's end could not make
	// (its run still at work, you in its pane, herdr busy: fix_park.go),
	// which the lane pays once nobody is at work in it (payFixParks), and
	// a new loop's first claim pays when it parks that fixer (leftFirst);
	// every loop record carries it until then (nextLoop). nil: none owed.
	ParkOwed *parkDebt `json:"park_owed,omitempty"`
	// StartRaised are the troubles the PR's loops said of a start that
	// could not go out, once per head and cause (fix_start_trouble.go: a
	// first turn that waited past the fixer's time limit, a start that
	// failed), the newest; every loop record carries them (nextLoop), so a
	// restart and the next loop say none of them twice.
	StartRaised []startRaise `json:"start_raised,omitempty"`
	// Outage is the loop's wait for the end of an outage that holds its
	// fixer's turn (fix_outage_wait.go); nil: none does.
	Outage *outageWait `json:"outage,omitempty"`
}

// fixCounts are what the factory's fix loops on a PR did, counted across
// its loops (fixLoop.Counts; the brief check's J2 on T4a.3b: loop.json held
// the newest loop alone, and the factory's events carry words alone, which
// no reader parses): the loops whose first turn went out, by who asked
// them (engine.AutofixBy, else by hand; turnStarted), the cycle of the
// newest turn that went out, and, from each settle that read its run's
// report (decideTurn), the pushes GitHub confirmed with the commits each
// listed (one at least, as magnum counts a push that names none) and the
// review threads the fixer replied in (the report's count). Settled is the
// run whose settle counted last, so a settle run again after a restart
// counts nothing twice. Counts only, never an event's text.
type fixCounts struct {
	ByHand    int    `json:"by_hand,omitempty"`
	ByAutofix int    `json:"by_autofix,omitempty"`
	Cycle     int    `json:"cycle,omitempty"`
	Pushes    int    `json:"pushes,omitempty"`
	Commits   int    `json:"commits,omitempty"`
	Threads   int    `json:"threads,omitempty"`
	Settled   string `json:"settled,omitempty"`
}

// loops counts the loops whose first turn went out.
func (c fixCounts) loops() int { return c.ByHand + c.ByAutofix }

// leftToYou says whether the newest loop's end left the PR to you: it
// raised an attention (needs you, the cap, a failure) and nothing came
// after it (a new loop's start, a stop), as magnum's fix events say it for
// its own loops (FixRecord.LeftToYou).
func (l fixLoop) leftToYou() bool { return l.Attention != nil && l.Ended == l.Attention.Cause }

// loopLift is what a settle that pushed nothing and left nothing found its
// fixer did of every call of the attention its loop started over (Over):
// the decisions of yours it built (Built) and the calls to decide magnum's
// P3 it left as optional calls (Optional), which hold nothing.
type loopLift struct {
	Built    int `json:"built,omitempty"`
	Optional int `json:"optional,omitempty"`
}

// loopSpan is a loop's cycle at work: from its start to its push's
// re-review or its loop's end (To zero while it runs); Turn says the
// cycle's turn went out in it (its prompt), so its fixer may have worked.
type loopSpan struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to,omitzero"`
	Turn bool      `json:"turn,omitempty"`
}

// fixLoopSpans bounds the cycles' spans a record keeps: ten loops' worth
// of fix_cycles' default 3, the reach a span per loop had.
const fixLoopSpans = 30

// openSpan starts a span at now, closing at now one still open (a crash
// cut the end that would have closed it), so no span runs on past the
// next one's start; the oldest beyond fixLoopSpans go, and the record says
// it cut them (SpansCut).
func (l *fixLoop) openSpan(now time.Time) {
	l.closeSpan(now)
	l.Spans = append(slices.Clone(l.Spans), loopSpan{From: now})
	if n := len(l.Spans); n > fixLoopSpans {
		l.Spans, l.SpansCut = l.Spans[n-fixLoopSpans:], true
	}
}

// turnOut marks that the turn of the cycle at work went out (its prompt):
// the loop is started, and the cycle's span holds a fixer at work.
func (l *fixLoop) turnOut() {
	l.Unstarted, l.StartWait = false, ""
	if n := len(l.Spans); n > 0 && l.Spans[n-1].To.IsZero() {
		l.Spans[n-1].Turn = true
	}
}

// dropStartSpan ends the span of PR work w's start that did not go out (R-P3-1
// of the review of T4a.3a's fix round: a start refused after its span
// opened, the fix lane switched off before its turn): an open span whose
// turn never went out goes, since no fixer worked in it, so the start
// leaves no span; one a crash left open after its turn went out is closed
// at now. A PR with no loop record has none, and a record that cannot be
// written is logged.
func (e *Engine) dropStartSpan(w registry.PRWork) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return
	}
	n := len(l.Spans)
	switch {
	case n == 0 || !l.Spans[n-1].To.IsZero():
		return
	case l.Spans[n-1].Turn:
		l.Spans[n-1].To = e.now().UTC()
	default:
		l.Spans = slices.Clone(l.Spans[:n-1])
	}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record the end of a start that did not go out", "work", w.ID, "err", err)
	}
}

// closeSpan ends the span still open at now; false when none was.
func (l *fixLoop) closeSpan(now time.Time) bool {
	if n := len(l.Spans); n > 0 && l.Spans[n-1].To.IsZero() {
		l.Spans[n-1].To = now
		return true
	}
	return false
}

// cycleSpan opens the span of PR work w's next cycle at its start (a
// loop's first opens in beginLoop), and takes the calls of a decide that
// joined the cycle in line into the loop's record (fix_decided.go); an
// error (the loop's record that cannot be read or written) refuses the
// start, which is tried again: a cycle at work in no span would read a gh
// fixer's reply as your decision.
func (e *Engine) cycleSpan(w registry.PRWork) error {
	l, ok, err := e.readLoop(w)
	switch {
	case err != nil:
		return fmt.Errorf("the loop's record cannot be read (%w)", err)
	case !ok:
		l = fixLoop{Work: w.ID, StartedAt: e.now().UTC()}
	}
	l.openSpan(e.now().UTC())
	e.takeDecided(w, &l)
	if err := e.writeLoop(w, l); err != nil {
		return fmt.Errorf("the loop's record cannot be written (%w)", err)
	}
	e.dropDecided(w)
	return nil
}

// endSpan closes the span of PR work w's cycle still open, for its push's
// re-review or an end of its loop that is not endFixLoop's (a failed
// start, a refused one, the fix lane switched off), with ended as the
// loop's end when it is set; a PR with no loop record has none, and a
// record that cannot be written is logged.
func (e *Engine) endSpan(w registry.PRWork, ended string) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return
	}
	if !l.closeSpan(e.now().UTC()) && (ended == "" || l.Ended == ended) {
		return
	}
	if ended != "" {
		l.Ended = ended
	}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record the end of a loop's time at work", "work", w.ID, "err", err)
	}
}

// fixBusy says whether a fixer of PR work w may have been at work at a
// time, for a gh fixer, which posts as you (the engine's fixBusy): in a
// span of one of its loop's cycles (l.busy), or at or before the PR's flip
// to the factory (w.FlippedAt): magnum's fixer worked the PR until then,
// posting as you under a gh fixer, and the flip waits until none of
// magnum's fix work is in flight, so no run of magnum's comes after it.
func (e *Engine) fixBusy(w registry.PRWork, l fixLoop) func(time.Time) bool {
	spans, handover := l.busy(e.now()), w.FlippedAt
	return func(at time.Time) bool {
		return !handover.IsZero() && !at.After(handover) || spans(at)
	}
}

// busy says whether a cycle of the PR's loops was at work at a time (the
// engine's fixBusy over the cycles' spans rather than the fix runs: a
// cycle spans its runs and its claim, resume and settle around them, so it
// holds a word of yours no decision more often, never less, and leaves out
// the re-reviews between the cycles, as the runs do); now ends a span
// still at work. Once the record cut its oldest spans (SpansCut), every
// time up to the oldest it keeps is busy too, so a span pushed out never
// lets an old fixer's word read as yours: the bound limits only precision
// (the controller's ruling on R-P3-1). With no span cut the rule adds
// nothing, and the time between the PR's flip and its first factory span is
// not busy: no fixer of the PR was at work then.
func (l fixLoop) busy(now time.Time) func(time.Time) bool {
	spans := slices.Clone(l.Spans)
	cut := l.SpansCut && len(spans) > 0
	return func(at time.Time) bool {
		if cut && !at.After(spans[0].From) {
			return true
		}
		return slices.ContainsFunc(spans, func(s loopSpan) bool {
			to := s.To
			if to.IsZero() {
				to = now
			}
			return at.After(s.From) && !at.After(to)
		})
	}
}

// fixerCalls are the calls of the fixer's that loop l still asks you about,
// by the id of each thread's first comment, with when each was made (the
// engine's fixerCalls): the calls an earlier loop's held end left you
// (Calls), the optional calls the PR's fixers left you (Optional), and the
// calls the look's raise names (w's ledger, fixwork.Ledger.LookCallTimes:
// fix_look_calls.go), where the loop's own record of a thread wins; none
// while there are none. Your own word after such a call in its thread is
// your decision on it (fixwork.DecisionIn), which the external file marks
// for the fixer to build.
func (e *Engine) fixerCalls(w registry.PRWork, l fixLoop) map[int64]time.Time {
	calls := map[int64]time.Time{}
	for id, at := range l.Calls {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			calls[n] = at
		}
	}
	for _, c := range l.Optional {
		if _, ok := calls[c.Thread]; !ok && !c.At.IsZero() {
			calls[c.Thread] = c.At
		}
	}
	for _, c := range l.Defaults { // fix_defaults.go: your word after a default picks the other option
		if _, ok := calls[c.Thread]; !ok && !c.At.IsZero() {
			calls[c.Thread] = c.At
		}
	}
	for id, at := range w.Ledger.LookCallTimes() {
		if _, ok := calls[id]; !ok {
			calls[id] = at
		}
	}
	if len(calls) == 0 {
		return nil
	}
	return calls
}

// callThreads are the threads, by their first comment's id, of the entries
// among needs that ask you to decide (an id of a thread, and not "fixed
// in": a fix asks for a reply, never a decision).
func callThreads(needs []string) []string {
	var out []string
	for _, entry := range needs {
		n, ok := fixwork.ReadNeedsYouEntry(entry)
		if !ok || n.ID == "" || n.FixedIn != "" {
			continue
		}
		if _, err := strconv.ParseInt(n.ID, 10, 64); err == nil && !slices.Contains(out, n.ID) {
			out = append(out, n.ID)
		}
	}
	return out
}

// takeCalls notes when this loop's settle took each call among needs
// (CallsAt), at now, keeping an earlier time.
func (l *fixLoop) takeCalls(needs []string, now time.Time) {
	for _, id := range callThreads(needs) {
		if _, ok := l.CallsAt[id]; ok {
			continue
		}
		if l.CallsAt == nil {
			l.CallsAt = map[string]time.Time{}
		}
		l.CallsAt[id] = now
	}
}

// recordCalls sets the calls loop l's held end asks you to decide (Calls):
// its last cycle's and the ones it carries, each dated when a settle took
// it (CallsAt), else when an earlier end asked it, else now. An end that
// failed or hit the cap (keep) keeps the calls the attention it replaces
// asked, at their times, as the engine's keepDecisions keeps them: a word
// of yours after such a call is still your decision on it.
func (l *fixLoop) recordCalls(now time.Time, keep bool) {
	needs := slices.Clone(l.NeedsYou)
	for _, c := range l.Carried {
		needs = append(needs, c.NeedsYou...)
	}
	calls := map[string]time.Time{}
	if keep {
		maps.Copy(calls, l.Calls)
	}
	for _, id := range callThreads(needs) {
		switch at, ok := l.CallsAt[id]; {
		case ok:
			calls[id] = at
		case !l.Calls[id].IsZero():
			calls[id] = l.Calls[id]
		default:
			calls[id] = now
		}
	}
	l.Calls = calls
	if len(calls) == 0 {
		l.Calls = nil
	}
}

// fixReReview is the forced re-review a loop asked of magnum for its
// fixer's push: its FixRef (the work, the cycle and the pushed head: the
// effect's key), when the lane began to ask it (Intent, written before the
// request, so a restart that cut the request's id finds it in magnum's
// table from then on), the request's id once EnqueueRequest returned and
// when (Asked), and when magnum answered it (Answered: done, or past the
// wait the lane gives the answer).
type fixReReview struct {
	Ref      fixwork.FixRef `json:"ref"`
	Intent   time.Time      `json:"intent"`
	Request  int64          `json:"request,omitempty"`
	Asked    time.Time      `json:"asked,omitzero"`
	Answered time.Time      `json:"answered,omitzero"`
	// Local is the cycle's last local round, which the request names
	// (fixwork.LocalRound: fix_local.go), nil when the cycle ran none.
	Local *fixwork.LocalRound `json:"local,omitempty"`
}

// loopAttention is the attention a loop's end asked magnum to raise on the
// PR (fixwork.ReqFixAttention): its why, its cause, the request and when,
// and when you lifted it (`magnum fix --done`). Answered is when the lane
// read magnum's answer to the raise (done, refused, or no longer in its
// table), and Refused magnum's words of a raise it refused (attentionAnswer).
// Kept is the PR's head, as magnum's registry had it, where the factory
// kept the attention itself and asked magnum for none: magnum's row of an
// ineligible PR of a manual repository takes no attention of the factory's
// (fix_manual.go: keptHead), so the look's verdict says it instead
// (keptAttention). Row is magnum's row of the PR, as reviewedRow prints
// it, on which the factory last asked again a raise magnum refused on a row
// that was not reviewed (raiseWhenReviewed): it asks again once per such
// row. Calls is whether its words ask the loop's calls alone (the calls it
// carries and its last cycle's entries, as fixwork.LoopNeedsText words
// them), and nothing of another cause: only such a hold is the one the
// heartbeat's default_proven lifts and a person's review starts a loop
// beside (heldOnCalls).
type loopAttention struct {
	Why      string    `json:"why"`
	Cause    string    `json:"cause"`
	Calls    bool      `json:"calls,omitempty"`
	Request  int64     `json:"request,omitempty"`
	At       time.Time `json:"at"`
	Lifted   time.Time `json:"lifted,omitzero"`
	Answered time.Time `json:"answered,omitzero"`
	Refused  string    `json:"refused,omitempty"`
	Kept     string    `json:"kept,omitempty"`
	Row      string    `json:"row,omitempty"`
}

// state is the loop as fixwork's loop row has it, for its calls
// (fixwork.FixCalls, LoopNeedsText).
func (l fixLoop) state() fixwork.FixState {
	return fixwork.FixState{Report: l.Report, NeedsYou: l.NeedsYou, Answered: l.Answered, Carried: l.Carried, Waits: l.Waits,
		StartedAt: l.StartedAt, By: l.By}
}

// calls says whether the loop has calls of yours to ask at its end: its
// last cycle's or carried ones.
func (l fixLoop) calls() bool { return len(l.NeedsYou) > 0 || len(l.Carried) > 0 }

// heldOnCalls says whether the loop is held for you on its calls alone: its
// attention, not lifted, needs you, and its end recorded that its words ask
// the calls and nothing else (loopAttention.Calls). The heartbeat's
// default_proven (beatDefault) and the start beside a person's review
// (loopLeft) both read this one fact, so neither acts on a hold whose words
// name another cause (the re-review's unmatched defaults, a merge by hand,
// a local stop, the parent's note) with the last cycle's entries after it.
func (l fixLoop) heldOnCalls() bool {
	a := l.Attention
	return a != nil && a.Lifted.IsZero() && a.Cause == causeNeedsYou && a.Calls
}

// alone is why the loop's first cycle answers the other reviewers' items
// (or merges the base) alone, pr being the PR its run works on: no review
// of magnum's at pr's head in a manual repository (NoReview,
// fix_manual.go), else magnum's review of it that found nothing.
func (l fixLoop) alone(pr FixPR) alone {
	if l.NoReview {
		return alone{on: textx.ShortSHA(pr.Head), unreviewed: true}
	}
	return alone{on: textx.ShortSHA(pr.Review.SHA)}
}

// loopPath is loop.json of PR work w.
func (e *Engine) loopPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixLoopFile)
}

// readLoop is PR work w's loop record; false when it has none.
func (e *Engine) readLoop(w registry.PRWork) (fixLoop, bool, error) {
	return readLoopFile(e.loopPath(w))
}

// readLoopFile is the loop record at path; false when there is none.
func readLoopFile(path string) (fixLoop, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fixLoop{}, false, nil
	}
	if err != nil {
		return fixLoop{}, false, loopUnread(path, err)
	}
	var l fixLoop
	if err := json.Unmarshal(b, &l); err != nil {
		return fixLoop{}, false, loopUnread(path, err)
	}
	return l, true, nil
}

// loopUnread is the error of a loop record at path that does not read.
func loopUnread(path string, err error) error {
	return fmt.Errorf("the loop's record %s does not read (%w)", path, err)
}

// keptAsItIs is what a write or a start over a loop record that does not
// read (err) says: nothing replaces it (P3-6 of T4a.3b's review: a fresh
// record over it lost the PR's counts, runs and spans in silence).
func keptAsItIs(err error) error {
	return fmt.Errorf("%w: it is kept as it is; repair it, or move it aside, and the fix goes on", err)
}

// writeLoop writes PR work w's loop record l, never over a record that
// does not read (keptAsItIs): its loop's counts, runs and spans would be
// gone in silence.
func (e *Engine) writeLoop(w registry.PRWork, l fixLoop) error {
	if _, _, err := e.readLoop(w); err != nil {
		return keptAsItIs(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.loopPath(w)), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.loopPath(w), b, 0o600)
}

// loopAside moves PR work w's loop record aside when it does not read, to
// loop.json.unread-<UTC time> beside it (its bytes kept for a repair): your
// stop clears it so (stopFix), as the engine's abort clears a fix row it
// cannot read, and the PR's open verdict no longer needs you for it
// (FixBad: "`magnum abort` clears it"), and the next loop begins a record of
// its own. aside is where it went, "" when the record reads or there is
// none.
func (e *Engine) loopAside(w registry.PRWork) (aside string, err error) {
	if _, _, err := e.readLoop(w); err == nil {
		return "", nil
	}
	path := e.loopPath(w)
	aside = path + ".unread-" + e.now().UTC().Format("20060102T150405Z")
	if err := os.Rename(path, aside); err != nil {
		return "", err
	}
	return aside, nil
}

// loopOf is PR work w's loop record, a fresh one for a loop with none (a
// record that cannot be read is logged, and the loop goes on without what
// it carried).
func (e *Engine) loopOf(w registry.PRWork) fixLoop {
	l, ok, err := e.readLoop(w)
	if err != nil {
		e.log.Warn("fix lane: read a loop's record", "work", w.ID, "err", err)
	}
	if !ok || err != nil {
		l = fixLoop{Work: w.ID}
	}
	return l
}

// beginLoop writes the record of a loop that starts on PR work w (its
// cycle 1; ci, when set, is the CI fix it is: fix_ci.go), keeping of an
// earlier loop only its count of the fixer's turns
// on the PR, for the cap's words, after it retired the earlier loop's turn
// record (the reviewer's P1-1 on T4a.2): turn.json is the turn of the loop
// at work, matched by its cycle and run, and a new loop starts at cycle 1,
// so the last loop's turn at its cycle 1 (it ended clean, needing you, or
// failed, or you stopped it while its fixer ran) would be read as the new
// loop's own, which would end on it or watch its parked run. An error
// (the turn record that cannot be removed, the loop's record that cannot
// be written) refuses the start, which is tried again: a loop that ran on
// the last loop's records would end on its turn or carry its calls.
func (e *Engine) beginLoop(w registry.PRWork, by string, ci *fixwork.CIFixStart) error {
	late, err := e.keepLate(w) // fix_late.go: before its turn's record goes
	if err != nil {
		return err
	}
	if err := os.Remove(e.turnPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the last loop's turn record cannot be retired (%w)", err)
	}
	now := e.now().UTC()
	l, err := e.nextLoop(w, by, now)
	if err != nil {
		return err
	}
	l.Late = late
	if ci != nil { // fix_ci.go: its first cycle fixes the failed CI
		l.CIHead, l.CIChecks = ci.Head, ci.Entries
		l.Waits = factoryLedger(w.Ledger).LastReadWaits() // its next cycles leave alone what waits for you, as the ledger's last read sorts it
	}
	if a, ok := e.queuedMerge(w); ok { // fix_parent_request.go: a merge of the parent alone, bound to its y
		l.Mode, l.Asked = FixModeMerge, a.Asked
	}
	qa, isQA := e.queuedQAFix(w)
	if isQA { // fix_qa.go: its first cycle fixes staging QA's bugs alone
		l.QAHead, l.QAEnv, l.QABugs = qa.Head, qa.Env, qa.Bugs
		l.Waits = factoryLedger(w.Ledger).LastReadWaits() // its next cycles leave alone what waits for you, as a CI fix's
	}
	if a, ok := e.queuedConflict(w); ok { // fix_parent_conflict.go: a fix of a conflict alone
		l.ForMerge = &a.Conflict
	}
	if a, ok := e.queuedAsk(w); ok { // fix_open_start.go: the look's start, or a fix of the other reviewers' items alone
		// fix_manual.go: NoReview, no review of magnum's at the head
		l.Look, l.Others, l.NoReview, l.Polish = a.Look, a.Others, a.NoReview, a.Polish
		if a.Free { // a start on a conflict alone that the day's cap left free, at the head it was queued at
			l.Free = a.Head
		}
		if len(a.Waits) > 0 || len(a.Carried) > 0 { // what its fixer leaves alone, and the calls beside it, carried to its end
			l.Waits, l.Carried = a.Waits, append(slices.Clone(a.Carried), l.Carried...) // with the held threads' calls (nextLoop)
		}
	}
	if len(l.Polish) > 0 { // verdicts.go: the PR's one start on such findings is spent before its fixer works
		if err := e.spendPolish(w); err != nil {
			return fmt.Errorf("the start on optional findings cannot be recorded (%w)", err)
		}
	}
	l.openSpan(now) // an earlier loop's span a crash left open ends here
	if err := e.writeLoop(w, l); err != nil {
		return fmt.Errorf("the loop's record cannot be written (%w)", err)
	}
	e.dropDecided(w) // fix_decided.go: the loop's record holds the decide's calls now (nextLoop)
	if isQA {
		e.dropQAFix(w) // the loop's record holds the QA fix now
	}
	return nil
}

// nextLoop is the record a loop that starts on PR work w at now begins
// with, before its span (beginLoop; the decide reads the calls it would
// ask): of the earlier loop its count of the fixer's turns and its counts
// (Counts), its pane's missing context figure, the optional calls, the park
// its end owes (ParkOwed: fix_park.go), and the calls you are
// asked: those the earlier loop's held end asked while that attention is
// not lifted; magnum's, as the import took them, for the PR's first loop
// since the handover; and, after a loop no turn of which went out (a start
// refused, stopped or switched off before it: Unstarted, with no attention
// of its own), what that loop started from, so a start that did not go out
// drops no call of yours and no import (R-P3-1 of the review of T4a.3a's
// fix round). The spans are the earlier loop's. The attention the loop
// starts over (Over) is the earlier loop's held end's, else the one that
// loop started over and left up (it ended quietly, or did not start), while
// it is not lifted: magnum's PR row still asks it, so its calls stay asked
// too. In each case the calls a decide planned against join them
// (takeDecided), where the loop's own record of a thread wins. The threads
// the earlier loop held for you (Holds: the reversals it went on beside,
// fix_reversal.go) stay held while their calls stay asked, with the calls it
// carried for them (keptHolds): the new loop's fixer leaves them alone, and
// its end asks them again, until your decision in one lifts its hold. An
// earlier record that does not read is an error (keptAsItIs): a loop begun
// without it would lose what it counted and the calls it asks.
func (e *Engine) nextLoop(w registry.PRWork, by string, now time.Time) (fixLoop, error) {
	prev, had, err := e.readLoop(w)
	if err != nil {
		return fixLoop{}, keptAsItIs(err)
	}
	l := fixLoop{Work: w.ID, StartedAt: now, By: by, Runs: prev.Runs, ContextUnknown: prev.ContextUnknown, Optional: prev.Optional,
		Defaults: prev.Defaults, Judged: prev.Judged, Unstarted: true, Spans: prev.Spans, SpansCut: prev.SpansCut, Counts: prev.Counts,
		ParkOwed:    prev.ParkOwed,                                   // fix_park.go: carried until paid (leftFirst, payFixParks)
		Stray:       prev.LateLeft || prev.Late != nil || prev.Stray, // for good: one more move to the head costs little
		StartRaised: prev.StartRaised}                                // fix_start_trouble.go: said once per head and cause
	over := prev.Attention
	if over == nil {
		over = prev.Over
	}
	switch {
	case had && prev.Unstarted && prev.Attention == nil: // the start before did not go out: this one starts from where it started
		l.Calls, l.Over = prev.Calls, prev.Over
	case over != nil && over.Lifted.IsZero(): // the calls its held end asked stay asked
		l.Calls, l.Over = prev.Calls, over
	case !had: // the PR's first loop since the handover: magnum's calls, as the import took them
		if in, ok := e.importedCalls(w); ok {
			l.Calls, l.Optional = in.Calls, in.Optional
		}
	}
	e.takeDecided(w, &l) // fix_decided.go: the calls a decide planned against, in each branch, the loop's own record winning
	// fix_reversal.go: a hold stands while its call is asked
	l.Holds, l.Carried = keptHolds(prev, l.Calls)
	return l, nil
}

// keptDecisions is msg, the words of PR work w's loop l's end that raises
// an attention of cause, with the decision calls of the attention the loop
// started over (l.Over) that GitHub does not show built, when the end is a
// failed run or the cap and asks no call of its own (fixwork.KeepDecisions,
// the engine's keepDecisions): a person's decision never closes on a
// failure, and the next fix builds it. msg as it is for any other end.
func (e *Engine) keptDecisions(ctx context.Context, w registry.PRWork, l fixLoop, cause, msg string) string {
	if o := l.Over; o == nil || !o.Lifted.IsZero() || (cause != causeFailed && cause != causeCapped) {
		return msg
	}
	return fixwork.KeepDecisions(fixwork.AttentionMessage(l.Over.Why), msg, e.callsOpen(ctx, w, l))
}

// callsOpen says whether the fixer's call in a thread (by its first
// comment's id) that loop l of PR work w asks you about is still open on
// GitHub (fixwork.CallOpen; the engine's callsOpen): no fix-marked reply of
// the fixer's came there since it was made. The PR's threads are read once,
// when first asked, as its poll identity; a call the loop has no time for,
// a thread the read does not list, a read that fails and a poll identity
// below the floor (no read then) count as open: a person's decision never
// closes on a guess.
func (e *Engine) callsOpen(ctx context.Context, w registry.PRWork, l fixLoop) func(thread string) bool {
	calls := e.fixerCalls(w, l)
	read := e.threadsOnce(ctx, w)
	pr := e.turnPR(ctx, w)
	author := github.Account(pr.Author, pr.AuthorType)
	own := e.magnumLogins(w, pr)
	byAuthor := func(login, typ string) bool { return github.SameAccount(github.Account(login, typ), author) }
	isOwn := func(login, typ string) bool {
		a := github.Account(login, typ)
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, a) })
	}
	return func(thread string) bool {
		id, err := strconv.ParseInt(thread, 10, 64)
		at, ok := calls[id]
		if err != nil || !ok {
			return true
		}
		if _, low := e.threadsLow(ctx, w); low {
			return true
		}
		threads, err := read()
		if err != nil {
			return true
		}
		for _, t := range threads {
			if all := t.AllComments(); len(all) > 0 && all[0].ID == id {
				return fixwork.CallOpen(all, at, byAuthor, isOwn)
			}
		}
		return true
	}
}

// liftOver asks magnum to lift the attention PR work w's loop l started
// over (l.Over), by request in its words, once the settle found that the
// loop built or left as optional calls every call it asks (l.Lift) and the
// loop pushed nothing and left you nothing (the engine's liftDecided), and
// records it lifted, with fix.decisions_built, or fix.optional_lifted when
// an optional call covered one of its calls. A request that cannot be
// written is said (fix.attention) and lifts nothing: the next loop still
// starts over the attention.
func (e *Engine) liftOver(ctx context.Context, w registry.PRWork, l fixLoop, role string) {
	o, lift := l.Over, l.Lift
	if o == nil || lift == nil || !o.Lifted.IsZero() {
		return
	}
	now := e.now().UTC()
	if _, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Cause: o.Cause, Why: o.Why,
		At: now}); err != nil {
		e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, fmt.Sprintf("%s: magnum could not be asked to lift the PR's attention, "+
			"whose calls the fixer built (%v): it stands until `magnum fix --done`", workKey(w), err))
		return
	}
	o.Lifted = now
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a lifted attention", "work", w.ID, "err", err)
	}
	kind, did := "fix.decisions_built", role+" built every decision you made"
	if n := lift.Optional; n > 0 {
		left := fmt.Sprintf("left %s of the attention as %s, which %s nothing before the merge", textx.Count(n, "call", "calls"),
			textx.Plural(n, "an optional call", "optional calls"), textx.Plural(n, "holds", "hold"))
		kind, did = "fix.optional_lifted", role+" "+left
		if lift.Built > 0 {
			did = role + " built every decision you made and " + left
		}
	}
	e.event(ctx, w.TaskID, kind, registry.PhaseInfo, fmt.Sprintf("%s: %s: magnum lifts the PR's attention, with no new round", workKey(w), did))
}

// overLift is what the settle of PR work w's loop l finds its fixer did of
// every call of the attention the loop started over (l.Over): the decisions
// it built (built, decisionsLeft) and the calls to decide magnum's P3 at the
// place where it left the call's thread as an optional call (optional, by
// thread, its place: attention.MagnumsDecision), when they cover every call
// of an attention of decision calls alone (fixwork.CallsDecided); nil when
// they do not. An optional call is the fixer's word, so it covers no other
// call, and none without the external file beside the report (handed): a
// decision of yours in its thread was read there.
func overLift(l fixLoop, built map[int64]bool, optional map[int64]string, handed bool) *loopLift {
	if !handed {
		optional = nil
	}
	if o := l.Over; o == nil || !o.Lifted.IsZero() || len(built) == 0 && len(optional) == 0 {
		return nil
	}
	msg := fixwork.AttentionMessage(l.Over.Why)
	covered := map[int64]bool{}
	if calls, ok := attention.FixDecisionCalls(msg); ok {
		for _, c := range calls {
			id, err := strconv.ParseInt(c.Thread, 10, 64)
			if place, ok := optional[id]; err == nil && ok && !built[id] && attention.MagnumsDecision(c, "P3", place) {
				covered[id] = true
			}
		}
	}
	if !fixwork.CallsDecided(msg, func(id int64) bool { return built[id] || covered[id] }) {
		return nil
	}
	return &loopLift{Built: len(built), Optional: len(covered)}
}

// loopEnding is how a loop ends: its event's kind (fix.done, fix.needs_you,
// fix.capped, fix.failed, fix.ended), the cause of the attention it raises
// ("" for an end that needs nothing of you: the loop goes idle) and its
// words. calls is an end that needs you for the loop's calls alone, msg
// being their words (loopAttention.Calls, while nothing is added to msg).
type loopEnding struct {
	kind, cause, msg string
	calls            bool
}

// endFixLoop ends PR work w's loop as end says (the file's doc): its phase
// idle, or held for an end that needs you, compared against w's (a stop
// that ended it meanwhile wins), the loop's record of its end, with the
// attention it raises recorded before magnum is asked (so a raise magnum's
// table does not take, or that a daemon stop cuts, is sent again:
// tendAttention), its lease released, its fixer parked and its checkout
// let go, the end's event, and for an end that needs you the PR's attention
// raised by request and an alert.
func (e *Engine) endFixLoop(ctx context.Context, w registry.PRWork, end loopEnding) {
	l := e.loopOf(w)
	e.endOpenFixCycles(w, l.StartedAt, cycleEndLoop) // fix_open_loops.go: a cycle no settle ended hands nothing, before the phase moves
	callsAlone := end.calls && end.cause == causeNeedsYou
	callsWords := end.msg
	end, quiet := e.withParent(ctx, w, l, end) // fix_parent.go: the parent its first cycle did not merge is yours
	to := registry.PRWorkIdle
	if end.cause != "" {
		to = registry.PRWorkHeld
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, to, nil); err != nil {
		e.log.Warn("fix lane: end a loop", "work", w.ID, "err", err)
		return
	}
	// restart.go: an ended loop waits on no drain
	e.noteDrainWait(w, "", "")
	if quiet.kind != "" { // the quiet end, before the parent's needs you
		e.event(ctx, w.TaskID, quiet.kind, registry.PhaseInfo, workKey(w)+": "+quiet.msg)
	}
	e.dropParent(w)
	l.Ended = cmp.Or(end.cause, strings.TrimPrefix(end.kind, "fix."))
	l.closeSpan(e.now().UTC())
	// A failure or the cap keeps your decisions in its words, and no end's
	// all-clear covers the other reviewers' items nobody read (fix_external.go).
	end.msg = e.keptDecisions(ctx, w, l, end.cause, end.msg)
	if l.OthersUnread != "" && end.kind != "fix.failed" {
		end.msg += unreadWords(l.OthersUnread, workKey(w))
	}
	if end.cause != "" {
		// heldOnCalls: words added to the calls' (the parent's note, the
		// unread items) are another cause, so the end asks the calls alone
		// only while its words are theirs
		l.Attention = &loopAttention{Why: end.msg, Cause: end.cause, Calls: callsAlone && end.msg == callsWords, At: e.now().UTC()}
		l.recordCalls(e.now().UTC(), end.cause == causeFailed || end.cause == causeCapped)
	}
	// fix_park.go: a fixer still at work (a time-up end while its run works),
	// or you in its pane, is a park the record owes, paid once nobody is at
	// work in it (payFixParks), with the checkout's release
	e.owePark(ctx, w, &l, e.parkLeft(ctx, w, config.Role{}, nil))
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a loop's end", "work", w.ID, "err", err)
	}
	// fix_start_trouble.go: a wait's attention lifts at the loop's end, after its record
	e.liftStartTrouble(ctx, w, false)
	e.ciLoopEnd(ctx, w, l, ciOutcomeOf(end), "", "") // fix_ci.go: a CI fix's end, unless its settle said it
	e.releaseLease(ctx, w)
	e.stopFixRound(ctx, w)             // fix_local.go: no local round runs on in a checkout let go
	retake := e.beginRetake(ctx, w, l) // retake.go: the screenshots its fixes made stale, its walk in the fix copy
	if !retake.holds {
		e.releaseFix(ctx, w, "", "its fix loop ended")
	}
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	e.dropCompaction(w.ID)
	phase := registry.PhaseInfo
	if end.kind == "fix.failed" {
		phase = registry.PhaseFail
	}
	e.event(ctx, w.TaskID, end.kind, phase, workKey(w)+": "+end.msg)
	e.defaultsAtEnd(ctx, w, l) // fix_defaults.go: the defaults its fixers took, as information
	if end.cause != "" {
		e.raiseAttention(ctx, w, l, "")
		e.alert(ctx, w.TaskID, workKey(w)+fixNeedsYouWords+end.msg)
	}
	retake.say(ctx) // after the end's own words
}

// unreadWords says, after an end's or a reply's words, what the fixer of PR
// ref's last cycle did not get of the other reviewers' items (unread: "not
// read (HTTP 502)", "not all read (over 1000 review threads)") and what
// reads them again (the port of the engine's withUnread): a loop that ends
// "clean" after it would be an all-clear for items nobody read.
func unreadWords(unread, ref string) string {
	return "; the other reviewers' threads and comments were " + unread + ": `magnum fix " + ref + "` reads them again"
}

// raiseAttention asks magnum to raise the attention loop l of PR work w
// recorded at its end (l.Attention) on its PR row, silently: the factory
// alerts you itself. Its request's id goes in the loop's record; a request
// that cannot be written is said in the work's events (once while it fails,
// again: a later tick's resend) and is sent again (tendAttention). again is
// why a later tick asks again, which its event says after the cause ("" for
// the loop's end's own ask). An ineligible PR of a manual repository, whose
// row magnum raises no attention of the factory's on, is asked nothing: the
// factory keeps the attention (Kept: keptHead, fix_manual.go), which its
// look's verdict, the end's event and its alert say.
func (e *Engine) raiseAttention(ctx context.Context, w registry.PRWork, l fixLoop, again string) {
	a := l.Attention
	if a.Kept != "" {
		return
	}
	if head := e.keptHead(ctx, w); head != "" {
		a.Kept = head
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record the attention the factory keeps", "work", w.ID, "err", err)
		}
		return
	}
	id, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Raise: true,
		Cause: a.Cause, Why: a.Why, At: a.At})
	if err != nil {
		what := fmt.Sprintf("%s: magnum could not be asked to raise the PR's attention (%s): %v; the factory asks again at its next ticks",
			workKey(w), a.Cause, err)
		if again != "" {
			e.fixNote(ctx, w, "attention", what)
			return
		}
		e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, what)
		return
	}
	a.Request = id
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record the attention's request", "work", w.ID, "err", err)
	}
	if again != "" {
		delete(e.fixNotes, w.ID)
		e.event(ctx, w.TaskID, "fix.attention", registry.PhaseInfo, fmt.Sprintf("%s: magnum was asked again to raise the PR's attention (%s), "+
			"%s (magnum request %d)", workKey(w), a.Cause, again, id))
	}
}

// The words of tendAttention's asks again (raiseAttention's again).
const (
	// untakenAgain: magnum's requests table did not take the end's raise.
	untakenAgain = "which its requests table did not take at the loop's end"
	// reviewedAgain: magnum refused the raise while its row of the PR was
	// not reviewed (fixwork.RaiseWaitsReviewed), and the row reads reviewed
	// now.
	reviewedAgain = "now that magnum's row of the PR is reviewed: it refused it on a row that was not"
)

// tendAttention sends again the attention raise of PR work w's loop that
// magnum's requests table did not take at the loop's end (the review of
// T4a.2, its P3-6), reads magnum's answer to one it took
// (attentionAnswer), and asks again, once magnum's row of the PR reads
// reviewed, a raise magnum refused on a row that was not
// (raiseWhenReviewed), bounded as the reviewer's B6 on T4a.2b says: only
// while the loop is held with that attention not lifted, so a new loop's
// start (beginLoop writes a record with none) or `magnum fix --done` (idle,
// lifted) drops it, and no late raise lands over a newer state.
func (e *Engine) tendAttention(ctx context.Context, w registry.PRWork) {
	if w.Phase != registry.PRWorkHeld {
		return
	}
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || l.Attention == nil || !l.Attention.Lifted.IsZero() {
		return
	}
	switch a := l.Attention; {
	case a.Request == 0:
		e.raiseAttention(ctx, w, l, untakenAgain)
	case a.Answered.IsZero():
		e.attentionAnswer(ctx, w, l)
	case fixwork.RaiseWaitsReviewed(a.Refused):
		e.raiseWhenReviewed(ctx, w, l)
	}
}

// raiseWhenReviewed asks magnum again to raise the attention of PR work w's
// held loop l, which magnum refused while its row of the PR was not
// reviewed (fixwork.RaiseWaitsReviewed: a round claimed or ran, or an
// attention of magnum's own stood; a live loop on 2026-12-09 ended while
// magnum claimed a slot for a full pass, and the board never showed what
// it held for you), once magnum's row of the open PR reads reviewed: the
// board then shows it. It asks once per row (Row: reviewedRow), so a raise
// magnum refuses again on the row it read reviewed (it moved on meanwhile)
// waits for the row to change. The loop's record forgets the refusal only
// with the new request's id (raiseAttention), so a request that cannot be
// written is asked again at a later tick; a read of magnum's row that
// fails, or a row that is not reviewed yet, waits for one too. A refusal
// for any other reason is never asked again by itself.
func (e *Engine) raiseWhenReviewed(ctx context.Context, w registry.PRWork, l fixLoop) {
	ci, err := e.heldCI(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil || !ci.Found || ci.PR.State != store.PRReviewed || ci.PR.GHState != store.GHOpen {
		return
	}
	a, row := l.Attention, reviewedRow(ci.PR)
	if a.Row == row {
		return // asked again on this row already, and refused
	}
	a.Request, a.Answered, a.Refused, a.Row = 0, time.Time{}, "", row
	e.raiseAttention(ctx, w, l, reviewedAgain)
}

// reviewedRow prints magnum's row pr as raiseWhenReviewed tells its rows
// apart: its head and when the row last changed.
func reviewedRow(pr store.PR) string {
	return pr.HeadSHA + "|" + pr.UpdatedAt.UTC().Format(time.RFC3339Nano)
}

// attentionAnswer reads magnum's answer to the raise of the attention PR
// work w's held loop l recorded (X1 of the review of T4a.3a2: the lane
// recorded the request's id and never read the answer, so a raise magnum
// refused vanished), as the re-review reads FixReReview's: a raise magnum
// refused (the PR needs you for an attention of magnum's own, or its row
// moved on) is said once (fix.attention, in magnum's words): magnum's PR
// row keeps its own attention, so `magnum status` shows that one and not
// the factory's. The answer goes in the loop's record (Answered, Refused)
// before it is said, so a restart says it no second time; a raise magnum
// has not answered yet, and a read that fails, are read again at the next
// tick.
func (e *Engine) attentionAnswer(ctx context.Context, w registry.PRWork, l fixLoop) {
	a := l.Attention
	if !a.Answered.IsZero() {
		return
	}
	got, err := e.d.Fixes.MagnumAnswer(ctx, a.Request)
	switch {
	case err != nil:
		e.log.Info("fix lane: read magnum's answer to an attention's raise", "work", w.ID, "request", a.Request, "err", err)
		return
	case got.State == store.RequestFailed:
		a.Refused = cmp.Or(got.Answer, "magnum gave no words")
	case !got.Gone && got.State != store.RequestDone:
		return // magnum answers it at its next tick
	}
	a.Answered = e.now().UTC()
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record magnum's answer to an attention's raise", "work", w.ID, "err", err)
		return
	}
	if a.Refused != "" {
		e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, fmt.Sprintf("%s: magnum refused to raise the PR's attention (%s, magnum "+
			"request %d): %s; magnum's PR row keeps its own attention, and the factory's loop stays held for you", workKey(w), a.Cause,
			a.Request, a.Refused))
	}
}

// askMagnum writes a request of kind to magnum's daemon (Deps.MagnumRequests)
// and wakes it; a daemon that does not run answers it when it starts.
func (e *Engine) askMagnum(ctx context.Context, kind string, payload any) (int64, error) {
	if e.d.MagnumRequests == nil {
		return 0, errors.New("this factory daemon writes magnum no request")
	}
	id, err := e.d.MagnumRequests.EnqueueRequest(ctx, kind, payload)
	if err != nil {
		return 0, err
	}
	if _, err := e.d.MagnumRequests.KickDaemon(); err != nil {
		e.log.Info("fix lane: wake magnum's daemon for a request", "kind", kind, "request", id, "err", err)
	}
	return id, nil
}

// doneFix serves `magnum fix --done` on a PR the factory fixes: you did
// what the fixer's calls asked, so the attention the loop's end raised
// (needs_you) is lifted by request with the same why (Raise false), and
// the loop held for you goes idle (fix.acknowledged). As magnum's own
// --done, it takes the fixer's calls alone, never the cap or a failed run
// (`magnum fix` starts a new loop on those), only the attention you saw
// (p.Seen, in the words magnum stores and shows: fixwork.AttentionMessage
// of the why, clipped as magnum clips it; the review of T4a.2, its P2-1),
// and only on a loop held for you. Never a merge held for your y: an
// attention that says "merge ready" (attention.MergeReady), or any while a
// held merge's record stands (heldStands), is refused in the engine's words
// (its fixDone: attention.FixAsks is false for it), since P pushes the
// merge and `magnum merge-parent --drop` drops it (the review of T4c.2, its
// ruling 1). A dry run (p.DryRun) answers after the same refusals, as the
// engine's dry run of --done, and lifts nothing. An attention the factory
// kept itself (loopAttention.Kept: magnum's row of an ineligible PR of a
// manual repository takes none of the factory's, fix_manual.go) is lifted
// at the factory alone, with no request of magnum's (it holds nothing to
// lift), whatever its cause (the fixer's calls, the local review's
// leftovers, the cap, a failed run) and whatever its fixer did not read of
// the other reviewers' items (its words say so): nothing else lifts it
// there, since no round of magnum's comes by itself and `magnum fix` starts
// nothing while no other reviewer waits, so the PR would need you until a
// push. It takes the attention you saw alone, as any other.
func (e *Engine) doneFix(ctx context.Context, p FixDonePayload) (string, error) {
	label := prLabel(p.PRRef)
	w, err := e.reg.PRWorkOf(ctx, p.Repo, p.Number)
	if errors.Is(err, registry.ErrNotFound) {
		return "", fmt.Errorf("no fix loop of the factory's left you anything on %s", label)
	}
	if err != nil {
		return "", err
	}
	if lookRaisedSeen(w.Ledger, p.Seen) { // fix_open_needs.go: the look lifts its own raise once you answer on GitHub
		return "", fmt.Errorf("%s needs you for what the fixer left, which the factory's look raised, so `magnum fix --done` does not "+
			"apply and nothing changed: %s", label, attention.LookLift)
	}
	l, ok, err := e.readLoop(w)
	if err != nil {
		return "", fmt.Errorf("the fix loop's record of %s cannot be read (%w): nothing changed", label, err)
	}
	if err := e.doneRefusal(w, l, ok, p, label); err != nil {
		return "", err
	}
	kept := l.Attention.Kept != ""
	if p.DryRun { // after every refusal, as the engine's dry run of --done
		if kept {
			return fmt.Sprintf("dry run: would lift the attention the factory keeps on %s: you did what the fixer's loop left you, with no "+
				"new round", label), nil
		}
		return fmt.Sprintf("dry run: would have magnum lift the attention of %s: you did what the fixer left, with no new round", label), nil
	}
	if err := e.liftLoop(ctx, w, l, !kept); err != nil {
		return "", err
	}
	by := "magnum fix --done"
	if p.Surface != "" {
		by += " (" + p.Surface + ")"
	}
	if kept {
		e.event(ctx, w.TaskID, "fix.acknowledged", registry.PhaseInfo, fmt.Sprintf("%s: you did what the fixer's loop left you (%s): the "+
			"factory lifts the attention it kept (%s), which magnum's row of the PR does not hold", workKey(w), by, l.Attention.Cause))
		return fmt.Sprintf("you did what the fixer's loop left on %s: the factory lifts the attention it kept, with no new round", label), nil
	}
	e.event(ctx, w.TaskID, "fix.acknowledged", registry.PhaseInfo, fmt.Sprintf("%s: you did what the fixer left (%s): magnum lifts the PR's "+
		"attention", workKey(w), by))
	return fmt.Sprintf("you did what the fixer left on %s: magnum lifts its attention, with no new round", label), nil
}

// liftLoop lifts the attention of PR work w's held loop l and puts the work
// back to idle (doneFix on your word, the heartbeat on a cause it proved
// gone): magnum is asked to lift it with the same why (Raise false) while
// its row holds it (ask; not one the factory kept, which magnum's row does
// not hold), and the loop's record says when (Lifted).
func (e *Engine) liftLoop(ctx context.Context, w registry.PRWork, l fixLoop, ask bool) error {
	now := e.now().UTC()
	if ask {
		if _, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Cause: l.Attention.Cause,
			Why: l.Attention.Why, At: now}); err != nil {
			return fmt.Errorf("magnum could not be asked to lift the attention of %s (%w): nothing changed", workKey(w), err)
		}
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkIdle, nil); err != nil {
		return err
	}
	l.Attention.Lifted = now
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a lifted attention", "work", w.ID, "err", err)
	}
	return nil
}

// doneRefusal is doneFix's refusal of `magnum fix --done` (p) on PR work w,
// whose loop's record is l (ok: there is one), in the words of label; nil
// when it takes it. An attention the factory kept (Kept) is taken whatever
// its cause and its fixer's unread items, but for a merge held for your y
// (P and `magnum merge-parent --drop` answer that), and only as you saw it.
func (e *Engine) doneRefusal(w registry.PRWork, l fixLoop, ok bool, p FixDonePayload, label string) error {
	if w.Phase != registry.PRWorkHeld || !ok || l.Attention == nil || !l.Attention.Lifted.IsZero() {
		return fmt.Errorf("the factory's fix loop on %s needs nothing of you (%s): `magnum fix --done` answers what a fix loop left you",
			label, w.Phase)
	}
	kept := l.Attention.Kept != ""
	switch {
	case attention.MergeReady(l.Attention.Why) || e.heldStands(w):
		// fix_held_merge.go: a merge held for your y asks P's y, never --done
		// (the engine's fixDone: attention.FixAsks is false for "merge ready")
		return fmt.Errorf("the factory's fix loop on %s asks for something else than calls you can mark done (%s): `magnum status %s` "+
			"says what; nothing changed", label, textx.Clip(strings.Join(strings.Fields(textx.FirstLine(l.Attention.Why)), " "), 200), label)
	case !kept && l.Attention.Cause != causeNeedsYou:
		return fmt.Errorf("the factory's fix loop on %s asks for something else than calls you can mark done (%s): `magnum fix %s` starts "+
			"a new loop", label, l.Attention.Cause, label)
	case !kept && l.OthersUnread != "": // the engine's --done refuses an attention with items nobody read (attention.fixDoneFits)
		return fmt.Errorf("the fixer of the loop on %s did not get the other reviewers' threads and comments (%s), so it may have left you "+
			"more: `magnum fix %s` reads them again; nothing changed", label, l.OthersUnread, label)
	case p.Seen == "":
		return fmt.Errorf("%s needs you for something you did not see: `magnum status %s` says what; nothing changed", label, label)
	case p.Seen != fixwork.AttentionMessage(l.Attention.Why):
		return fmt.Errorf("%s needs you for something else since you looked: `magnum status %s` says what; nothing changed", label, label)
	}
	return nil
}
