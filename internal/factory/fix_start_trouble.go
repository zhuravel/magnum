package factory

// A fix loop that cannot start says so once (DECISIONS "A fix loop that
// cannot start says so once per head and cause"). Two troubles share one
// path (startTrouble): a loop whose first turn has waited longer than the
// fixer's own time limit (point 4: the claim, the park of an earlier fixer
// or a hold keeps it), which raises the PR's attention on magnum's row by
// request and an alert, naming why and what to do; and a loop that ended as
// failed before its first turn went out (point 6), which an alert names
// with its cause, and after which autofix waits out a backoff (the look's
// ledger, fixwork.StartFail) before it starts one again. Each is said once
// per head and cause: the loop's record keeps what it said (StartRaised),
// which a restart reads and the next loop carries (nextLoop). The wait's
// attention lifts when the loop's turn goes out or the loop ends; a turn
// that goes out also ends the backoff.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// startRaise is one trouble a loop's start said (startTrouble): the head
// and the cause it is for, its words, when, whether it raised magnum's
// attention on the PR (Attention, its request's id) and when that was
// lifted.
type startRaise struct {
	Head      string    `json:"head"`
	Cause     string    `json:"cause"`
	Why       string    `json:"why"`
	At        time.Time `json:"at"`
	Attention bool      `json:"attention,omitempty"`
	Request   int64     `json:"request,omitempty"`
	Lifted    time.Time `json:"lifted,omitzero"`
}

// startRaisesMax bounds the troubles a loop record keeps, the newest.
const startRaisesMax = 8

// The causes of a start's troubles that are no failure's class
// (startFailCause): the first turn waited past the fixer's time limit.
const (
	startCauseWaits = "waits"
	// causeUnstarted is the cause of the attention it raises on magnum's PR
	// row (fixwork.AttentionPayload.Cause).
	causeUnstarted = "unstarted"
)

// startTrouble says once per head and cause that PR work w's loop cannot
// start (why: fixed words of the factory's): an event (fix.cannot_start)
// and an alert, and, with attention, the PR's attention on magnum's row by
// request, in the same words. The loop's record keeps it before anything is
// said (StartRaised), so a later tick, a restart and the next loop's
// trouble of the same head and cause say nothing again while it stands (an
// attention lifted no longer stands). An ineligible PR of a manual
// repository, whose row magnum raises no attention of the factory's on
// (keptHead, fix_manual.go, as a loop's end asks: raiseAttention), gets no
// request: the event, the alert and the look's verdict (the loop waits to
// start, and why) say it.
func (e *Engine) startTrouble(ctx context.Context, w registry.PRWork, head, cause, why string, attention bool) {
	l, ok, err := e.readLoop(w)
	if err != nil {
		e.log.Warn("fix lane: read a loop's record to say it cannot start", "work", w.ID, "err", err)
		return
	}
	if !ok {
		l = fixLoop{Work: w.ID, StartedAt: e.now().UTC()}
	}
	if slices.ContainsFunc(l.StartRaised, func(r startRaise) bool { return r.Head == head && r.Cause == cause && r.Lifted.IsZero() }) {
		return
	}
	if attention && e.keptHead(ctx, w) != "" { // magnum's row of the PR takes no attention of the factory's
		attention = false
	}
	r := startRaise{Head: head, Cause: cause, Why: why, At: e.now().UTC(), Attention: attention}
	l.StartRaised = append(slices.Clone(l.StartRaised), r)
	if n := len(l.StartRaised); n > startRaisesMax {
		l.StartRaised = l.StartRaised[n-startRaisesMax:]
	}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record that a loop cannot start", "work", w.ID, "err", err)
		return
	}
	e.event(ctx, w.TaskID, "fix.cannot_start", registry.PhaseFail, workKey(w)+": "+why)
	e.alert(ctx, w.TaskID, workKey(w)+": "+why)
	if !attention {
		return
	}
	id, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Raise: true,
		Cause: causeUnstarted, Why: why, At: r.At})
	if err != nil {
		e.event(ctx, w.TaskID, "fix.attention", registry.PhaseFail, fmt.Sprintf("%s: magnum could not be asked to raise the PR's attention "+
			"for a loop that cannot start (%v)", workKey(w), err))
		return
	}
	e.markStartRaise(w, head, cause, func(s *startRaise) { s.Request = id })
}

// markStartRaise changes PR work w's trouble of head and cause in its loop's
// record (a record that cannot be read or written is logged).
func (e *Engine) markStartRaise(w registry.PRWork, head, cause string, change func(*startRaise)) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return
	}
	for i := range l.StartRaised {
		if l.StartRaised[i].Head == head && l.StartRaised[i].Cause == cause && l.StartRaised[i].Lifted.IsZero() {
			change(&l.StartRaised[i])
		}
	}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a loop's start trouble", "work", w.ID, "err", err)
	}
}

// liftStartTrouble lifts the troubles PR work w's loop said that stand: at
// its turn's start every one (all: the loop started, and the backoff ends
// with it), at its end without a turn the wait's alone (a failure's stands
// with its backoff). An attention it raised is lifted on magnum's row by
// request, in its words.
func (e *Engine) liftStartTrouble(ctx context.Context, w registry.PRWork, all bool) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return
	}
	var lifted []startRaise
	for i, r := range l.StartRaised {
		if !r.Lifted.IsZero() || !all && r.Cause != startCauseWaits {
			continue
		}
		l.StartRaised[i].Lifted = e.now().UTC()
		lifted = append(lifted, r)
	}
	if len(lifted) == 0 {
		return
	}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record a loop's start trouble lifted", "work", w.ID, "err", err)
		return
	}
	for _, r := range lifted {
		if !r.Attention {
			continue
		}
		if _, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Cause: causeUnstarted,
			Why: r.Why, At: e.now().UTC()}); err != nil {
			e.log.Warn("fix lane: ask magnum to lift a loop's start attention", "work", w.ID, "err", err)
		}
	}
}

// startLimit is how long a loop's first turn may wait before it says it
// cannot start: the fixer's own time limit (its role's timeout), an hour
// when it has none.
func (e *Engine) startLimit(ctx context.Context, w registry.PRWork) time.Duration {
	if run, why := e.fixRunOf(ctx, w); why == "" && run.role.Timeout.Duration > 0 {
		return run.role.Timeout.Duration
	}
	return time.Hour
}

// startWaitTooLong raises, once per loop, the trouble of PR work w's loop l
// whose first turn has waited (why: fixwork.StartWait*) past startLimit
// since its start: the PR's attention and an alert, naming why and what to
// do. The clone of its repository is named in its claim's words, with the
// path and who clones it (fix_clone.go: cloneWhat). A loop that waits for a
// service of the machine that is down says nothing of its own while the
// service's hold stands: its NEEDS YOU blocker says the outage once, for
// every loop it holds (services.go).
func (e *Engine) startWaitTooLong(ctx context.Context, w registry.PRWork, l fixLoop, why string) {
	if why == fixwork.StartWaitService && e.serviceHoldOf(ctx, w.Repo) != nil {
		return
	}
	limit := e.startLimit(ctx, w)
	if l.StartedAt.IsZero() || e.now().Before(l.StartedAt.Add(limit)) {
		return
	}
	words := cmpOr(fixwork.StartWaitWords(why), "it waits")
	if why == fixwork.StartWaitClone {
		words = cmpOr(e.cloneWhat(w), words)
	}
	e.startTrouble(ctx, w, w.Head, startCauseWaits, fmt.Sprintf("the fix loop has waited %s to start (%s): `magnum factory status` "+
		"says what holds it, and `magnum abort %s` stops the loop", textx.DurationWords(limit), words, workKey(w)), true)
}

// startFailCause is the class of a failed start's why, in fixed words, by
// which its trouble is said once (startTrouble's cause) and the backoff
// names it.
func startFailCause(why string) string {
	low := strings.ToLower(why)
	switch {
	case strings.Contains(low, "connection refused") && (strings.Contains(low, "3306") || strings.Contains(low, "mysql") ||
		strings.Contains(low, "schema") || strings.Contains(low, "database")):
		return "the machine's database refuses"
	case strings.Contains(low, "connection refused"):
		return "a service of the machine refuses"
	case strings.HasPrefix(why, failClaimLead):
		return "its checkout could not be claimed"
	case strings.HasPrefix(why, failStartLead):
		return "its fixer did not start"
	}
	return "its start failed"
}

// The leads of failFix's whys that name a class (startFailCause).
const (
	failClaimLead = "its checkout could not be claimed: "
	failStartLead = "its fixer did not start: "
)

// failedStart is a loop of PR work w that ended as failed before its first
// turn went out (why): the backoff before autofix starts one again on its
// head (the ledger's StartFail, the count in a row going on on the same
// head, from 1 on another), and the failure said once per head and cause
// (startTrouble), naming the cause and when autofix tries again.
func (e *Engine) failedStart(ctx context.Context, w registry.PRWork, why string) {
	cause, now := startFailCause(why), e.now().UTC()
	fail := fixwork.StartFail{Head: w.Head, Fails: 1, Cause: cause, At: now}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err == nil {
		l := cur.Ledger
		if p := l.StartFail; p != nil && p.Head == w.Head {
			fail.Fails = p.Fails + 1
		}
		fail.Next = now.Add(fixwork.StartBackoff(fail.Fails))
		l.StartFail = &fail
		err = e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) })
	}
	if err != nil {
		e.log.Warn("fix lane: record a failed start's backoff", "work", w.ID, "err", err)
	}
	e.startTrouble(ctx, w, w.Head, cause, fmt.Sprintf("%s%s (%s): autofix starts it again at %s", endedEarlyLead, textx.Clip(why, 300),
		cause, fixwork.WaitClock(fail.Next, now)), false)
}

// endStartFail ends PR work w's backoff after failed starts (a turn went
// out, or you asked a fix), as the look's ledger keeps it.
func (e *Engine) endStartFail(ctx context.Context, w registry.PRWork) {
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil || cur.Ledger.StartFail == nil {
		return
	}
	l := cur.Ledger
	l.StartFail = nil
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		e.log.Warn("fix lane: end a failed start's backoff", "work", w.ID, "err", err)
	}
}
