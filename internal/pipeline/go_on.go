package pipeline

// A turn the network cut off. Claude Code gives up on an API call whose
// connection is lost, or whose answer stops arriving, by writing the error
// into its transcript and ending the turn, and waits: "Send a message to try
// again". To the round such a turn looked like one the reviewer finished
// without a report, and all of its work was lost with the report it was
// about to write. The transcript tells the two apart (agents.TurnError's
// CutOff), so the round asks the agent to go on, in the same conversation.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// goOnWaits are the waits before each ask to go on, the most a role gets
// after one prompt of the round: an answer that stopped arriving works again
// at once, and a network that is gone for a few minutes comes back within
// the later ones.
var goOnWaits = []time.Duration{15 * time.Second, time.Minute, 4 * time.Minute}

// The shortest turns an ask to go on gets, whatever is left of the role's
// time. A reviewer's first ask goes also when its time is nearly up (its
// report may be all that is left to write, and the time-up note still
// follows), a later one only while goOnLeast is left after its wait. The
// judge's review is the round, so each of its asks gets at least
// goOnJudgeLeast.
const (
	goOnLeast      = time.Minute
	goOnJudgeLeast = 10 * time.Minute
)

// cutOffText says what ended the turn, before what the agent is to do.
const cutOffText = "A network or API error cut off your last answer; your work up to there stands."

// goOnText asks a reviewer, or the judge in its own pass, to go on.
const goOnText = cutOffText + " Go on exactly where you stopped and finish the task as you were asked, for head `%s`: write the report to %s and end your turn."

// cutOff is the error that cut off role's ended turn t, if one did
// (agents.TurnError's CutOff) and the conversation it cut off can still go
// on: its session is the role's live one, and its CLI waits for no login.
// Whether the turn wrote what it was asked for is the caller's to see.
func (rd *round) cutOff(ctx context.Context, role config.Role, t turn) (agents.TurnError, bool) {
	if t.kind != waitEnded || role.IsShell() || ctx.Err() != nil || rd.loginPaused(ctx, role) {
		return agents.TurnError{}, false
	}
	s, ok := rd.session(ctx, t.run)
	if !ok {
		return agents.TurnError{}, false
	}
	if live, err := rd.r.Store.LiveSessionByPRRole(context.WithoutCancel(ctx), rd.pr.ID, role.Name); err != nil || live.ID != s.ID {
		return agents.TurnError{}, false
	}
	te, ok := rd.r.Agents.TurnEnd(ctx, s, t.run)
	return te, ok && te.CutOff
}

// goOn asks role, whose turn t the network cut off before its report was
// written, to go on: after each of goOnWaits, in a new run of the same
// conversation (continuation), waited for as the first was. The turn is
// looked at before the wait and again after it: the agent may have gone on
// by itself, its report be there or its session be replaced. began is when
// the role was first prompted: what is left of its timeout bounds each ask
// (goOnLeast at least; a switch to a fallback model gets its own time, as
// ever). It returns the last turn and the anchor of its prompt; t itself
// where nothing was cut off.
func (rd *round) goOn(ctx context.Context, role config.Role, t turn, path, anchor string, began time.Time) (turn, string) {
	cut := func() (agents.TurnError, bool) {
		if _, ok := rd.reportFile(role, t.run, path); ok {
			return agents.TurnError{}, false
		}
		return rd.cutOff(ctx, role, t)
	}
	left := func() time.Duration { return rd.timeout(role) - rd.r.now().Sub(began) }
	for i, wait := range goOnWaits {
		if _, ok := cut(); !ok || i > 0 && left() < wait+goOnLeast {
			break
		}
		if !rd.rest(ctx, wait) { // a push, or the round's end: a cut turn, as one still at work
			return turn{kind: waitCancelled, run: t.run, err: ctx.Err()}, anchor
		}
		te, ok := cut()
		switch {
		case ctx.Err() != nil: // a push right after the wait
			return turn{kind: waitCancelled, run: t.run, err: ctx.Err()}, anchor
		case !ok:
			return t, anchor
		}
		nrun, err := rd.continuation(ctx, role, t.run)
		switch { // t's run is not settled yet: the caller's to settle
		case err != nil && ctx.Err() != nil:
			return turn{kind: waitCancelled, run: t.run, err: ctx.Err()}, anchor
		case err != nil:
			rd.warn(ctx, "%v", err)
			return t, anchor
		}
		rd.finishRun(ctx, t.run.ID, store.RunFailed, ReportMissing, te.Message)
		rd.wentOn(ctx, role, t.run, *nrun, te)
		text := fmt.Sprintf(goOnText, rd.in.TargetSHA, path)
		next := rd.submitAndWait(ctx, *nrun, text, max(left(), goOnLeast), "", nil)
		if next.run.ID == "" { // the registry did not answer: the run is still this one
			next.run = *nrun
		}
		t, anchor = rd.reviewerFallbacks(ctx, role, next, path, fallbackAnchor(text, path, rd.in.TargetSHA))
	}
	return t, anchor
}

// judgeAsks is what runJudge asked a judge whose turn left no result: up to
// len(goOnWaits) asks to go on after a cut-off, and one nudge for a judge
// that stopped by itself.
type judgeAsks struct {
	began  time.Time // when the judge took its prompt: its timeout runs from there
	asked  int       // the asks to go on
	waited bool      // the wait before the next ask is over, and the turn was looked at again
	nudged bool      // the nudge went out
}

// judgeStep is what comes next for a judge whose turn left no result.
type judgeStep int

const (
	judgeNudge   judgeStep = iota // the round's one nudge
	judgeGoOn                     // an ask to go on after a cut-off
	judgeLook                     // the wait before an ask is over: read the verdict again first
	judgeStopped                  // the round ended in the wait
	judgeGivesUp                  // nothing is left to ask
)

// judgeNext decides what comes next for the judge, whose turn t left no
// result, and waits before an ask to go on. te is the error that cut t off,
// if one did. A judge cut off by every ask gets no nudge: it would meet the
// same error at once.
func (rd *round) judgeNext(ctx context.Context, t turn, a *judgeAsks) (te agents.TurnError, next judgeStep) {
	te, cut := rd.cutOff(ctx, rd.judge, t)
	waited := a.waited
	a.waited = false
	switch {
	case cut && a.asked < len(goOnWaits) && !waited:
		a.waited, next = rd.rest(ctx, goOnWaits[a.asked]), judgeLook
		if !a.waited {
			next = judgeStopped
		}
	case cut && a.asked < len(goOnWaits):
		a.asked++
		next = judgeGoOn
	case cut || a.nudged:
		next = judgeGivesUp
	default:
		a.nudged = true
	}
	if ctx.Err() != nil {
		next = judgeStopped
	}
	return te, next
}

// noResult is the error of a judge that left no result after a: whether it
// was nudged, and what cut off its last turn.
func (a *judgeAsks) noResult(te agents.TurnError) error {
	msg := agents.JudgeNoResult
	if a.nudged {
		msg += ", also after a nudge"
	}
	if te.CutOff {
		msg += ": its turn was cut off: " + te.Message
	}
	return errors.New(msg)
}

// left is the time an ask to go on gets of the judge's timeout.
func (a *judgeAsks) left(timeout time.Duration, now time.Time) time.Duration {
	return max(timeout-now.Sub(a.began), goOnJudgeLeast)
}

// wentOn records that role was asked to go on in run next after te cut off
// its run prev.
func (rd *round) wentOn(ctx context.Context, role config.Role, prev, next store.Run, te agents.TurnError) {
	rd.event(ctx, "warn", "round.go_on", fmt.Sprintf("%s's turn was cut off (%s): asking it to go on (run %s)", role.Name, te.Message, next.ID),
		map[string]any{"run": next.ID, "previous_run": prev.ID, "role": role.Name, "detail": te.Message})
}

// rest waits d as a wait for a turn does: a push cuts it short (noticePush),
// also one recorded in its last sleep, and a shell command whose stop is
// unproven is looked at again. It reports whether the round still goes on.
func (rd *round) rest(ctx context.Context, d time.Duration) bool {
	for end := rd.r.now().Add(d); ; {
		rd.noticePush(ctx)
		if ctx.Err() != nil {
			return false
		}
		left := end.Sub(rd.r.now())
		if left <= 0 {
			return true
		}
		rd.retryStops(ctx)
		if rd.r.sleep(ctx, min(left, rd.r.poll())) != nil {
			return false
		}
	}
}
