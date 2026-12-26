package engine

// The steps of the operator agent (operator_agent.go): it names one, and
// the daemon checks it against the shared setup failure it was started for
// and runs it, on the heavy worker, the way its own tries go. A step that
// names anything else is refused.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
)

// The verbs of the agent's steps.
const (
	verbRepair  = "repair"  // a broken slot of the failure
	verbRelease = "release" // the stalled release of a slot of the failure
	verbRetry   = "retry"   // a PR parked on the failure
)

// byOperatorAgent says in an event who asked for a step.
const byOperatorAgent = " by operator agent"

// operatorStepKey starts the key of a step's heavy job, with the run and the
// step's number after it; operatorResultRunes bounds a step's result.
const (
	operatorStepKey     = "operator_step"
	operatorResultRunes = 500
)

// The starts of a step's result, as the agent, the event and `magnum
// operator` read it.
const (
	stepDone    = "done: "
	stepRefused = "refused: "
	stepFailed  = "failed: "
)

// runIsOver refuses a step whose run ended before the step began.
const runIsOver = "the run is over"

// stepRanAlready refuses a step that this run ran before.
const stepRanAlready = "this run ran it already"

// operatorStep is one step the agent asked for.
type operatorStep struct {
	verb, target string
	over         func() bool // the run ended meanwhile; nil for a try of the code's own
}

// gone reports that the run which asked for st is over: st may not begin.
func (st operatorStep) gone() bool { return st.over != nil && st.over() }

// kept says why a release may not begin in the slot, which was sl at the
// try's look and is now what the eviction read under its reservation.
func (st operatorStep) kept(sl, now store.Slot) string {
	switch {
	case now.Pinned || now.HoldReason != nil:
		return "a person pinned or holds it"
	case deref(now.PRID) != deref(sl.PRID):
		return "it has another PR now"
	case !stalled(now):
		return "it is " + now.State
	case st.gone():
		return runIsOver
	}
	return ""
}

// parseOperatorStep reads "repair <slot>", "release <slot>" or "retry
// <owner/name#N>", exactly.
func parseOperatorStep(s string) (operatorStep, bool) {
	verb, target, ok := strings.Cut(s, " ")
	if !ok || target == "" || strings.ContainsAny(target, " \t\r\n") || !slices.Contains([]string{verbRepair, verbRelease, verbRetry}, verb) {
		return operatorStep{}, false
	}
	return operatorStep{verb: verb, target: target}, true
}

// stepFits reports a slot in the state that verb works on: a broken one is
// repaired, a stalled release finished. A try of the code's own ("") takes
// either.
func stepFits(verb string, sl store.Slot) bool {
	switch verb {
	case "":
		return true
	case verbRepair:
		return sl.State == store.SlotBroken
	case verbRelease:
		return stalled(sl)
	}
	return false
}

// operatorHold says why no step may run now ("" = one may): the daemon
// holds its own work on slots for the same reasons.
func (e *Engine) operatorHold(ctx context.Context, pool config.Pool) string {
	if _, held := e.memoryWait(); held {
		return "the memory hold is on"
	}
	for _, why := range []string{e.holdReason(ctx), e.userPause(ctx), e.poolWaits(ctx, pool)} {
		if why != "" {
			return why
		}
	}
	return ""
}

// step checks and runs the step raw, and returns its result once it ended.
// It runs on the heavy worker, after what is queued there, and looks at the
// off switch, the run's time and the daemon's stop right before it begins. A
// run that ends meanwhile (ctx) leaves a step that began to its end and
// starts none.
func (o *operatorLook) step(ctx context.Context, raw string) OperatorStepResult {
	e := o.e
	st, ok := parseOperatorStep(raw)
	switch {
	case !ok:
		return o.tell(ctx, raw, stepRefused+"it is no step of yours")
	case o.ran[raw]: // raw is the verb and the target, exactly
		return o.tell(ctx, raw, stepRefused+stepRanAlready)
	}
	o.queued++
	done, began := make(chan OperatorStepResult, 1), false // began is read once done has the result
	// A key of its own: the last step's is taken until its job is put away,
	// which is after its result came.
	queued := e.enqueueHeavy(fmt.Sprintf("%s:%s:%d", operatorStepKey, o.run.ID, o.queued), func(hctx context.Context) error {
		res := stepFailed + "it did not end"
		defer func() {
			began = !strings.HasPrefix(res, stepRefused) // before the cleaner may change the word
			done <- o.tell(hctx, raw, res)
		}()
		st.over = func() bool { e.endOperator(hctx); return ctx.Err() != nil }
		if st.gone() {
			res = stepRefused + runIsOver
			return nil
		}
		res = e.operatorStepNow(hctx, o.pool, o.since, st)
		return nil
	})
	if !queued {
		return o.tell(ctx, raw, stepRefused+"magnum has too much other work on its slots")
	}
	select {
	case res := <-done:
		if began {
			if o.ran == nil {
				o.ran = map[string]bool{}
			}
			o.ran[raw] = true
		}
		return res
	case <-ctx.Done():
		return o.result(raw, stepFailed+"the run ended before it did")
	}
}

// result is the step raw and what became of it, cleaned.
func (o *operatorLook) result(raw, res string) OperatorStepResult {
	c := o.cleaner()
	return OperatorStepResult{Step: c.words(raw, operatorStepRunes), Result: c.words(res, operatorResultRunes)}
}

// tell records the step raw and what became of it, and returns both.
func (o *operatorLook) tell(ctx context.Context, raw, res string) OperatorStepResult {
	o.refresh(ctx)
	r, level := o.result(raw, res), "info"
	if !strings.HasPrefix(res, stepDone) {
		level = "warn"
	}
	o.e.event(context.WithoutCancel(ctx), level, "pool:"+o.run.Pool, eventOperatorStep, fmt.Sprintf("step%s: %s: %s", byOperatorAgent, r.Step, r.Result),
		map[string]any{"run": o.run.ID, "step": r.Step, "result": r.Result, "by": incidents.ByOperatorAgent})
	return r
}

// operatorStepNow runs st on the heavy worker.
func (e *Engine) operatorStepNow(ctx context.Context, pool config.Pool, since time.Time, st operatorStep) string {
	if why := e.operatorHold(ctx, pool); why != "" {
		return stepRefused + why
	}
	if st.verb == verbRetry {
		return e.setups.retryFor(ctx, pool, since, st)
	}
	return e.setups.stepOn(ctx, pool, since, st)
}

// stepOn repairs or releases a slot of the pool's open failure of since, as
// a try does (try, whose look decides under the lock).
func (w *setupWatch) stepOn(ctx context.Context, pool config.Pool, since time.Time, st operatorStep) string {
	e := w.e
	sl, err := e.st.SlotByName(ctx, st.target)
	if err != nil || sl.RepoFullName != pool.Repo || sl.Kind != store.SlotKindPool {
		return stepRefused + "it is no slot of this failure now"
	}
	if st.verb == verbRelease && (e.releasingNow(sl.ID) || e.releaseStepRunning(ctx, sl)) {
		return stepRefused + "its release runs"
	}
	why, err := w.try(ctx, pool, sl.ID, since, st)
	switch {
	case why != "":
		return stepRefused + why
	case err != nil:
		return stepFailed + clipCause(setupCause(err, st.verb))
	}
	after, err := e.st.SlotByID(ctx, sl.ID)
	if err != nil || after.State != store.SlotFree { // a release that found a round's PR in it did nothing
		return stepRefused + "a review holds the slot, or it changed meanwhile"
	}
	return stepDone + after.Name + " is free"
}

// retryFor puts the PR label back in line when it is parked on the pool's
// open failure of since, as giveBack does at each tick. It forces no review.
func (w *setupWatch) retryFor(ctx context.Context, pool config.Pool, since time.Time, st operatorStep) string {
	e, label := w.e, st.target
	w.mu.Lock()
	defer w.mu.Unlock()
	all, err := w.load(ctx)
	if err != nil {
		return stepRefused + "the failure's record cannot be read"
	}
	r := all[pool.Repo]
	if _, ok := r.prs()[label]; !ok || !r.Since.Equal(since) {
		return stepRefused + "it is no PR of this failure now"
	}
	pr, repo, err := w.prOf(ctx, label)
	if err != nil {
		return stepRefused + "the PR cannot be read"
	}
	if _, flagged := e.codexFlag(ctx, pr.ID); flagged {
		return stepRefused + "an agent refused this PR, so only a person starts it again"
	}
	why, _ := e.getKV(ctx, KVPRAttention(pr.ID))
	switch {
	case e.roundActive(pr.ID):
		return stepRefused + "a review of it runs"
	case pr.State != store.PRNeedsAttention || why != attention.KindFailed || !w.heldError(r, deref(pr.LastError)):
		return stepRefused + "it is not parked on this failure"
	}
	if sl, has, err := e.slotOf(ctx, pr.ID); err != nil || pr.Pinned || has && (sl.Pinned || sl.HoldReason != nil) {
		return stepRefused + "a person pinned or holds it"
	}
	if st.gone() { // it may have waited for the lock
		return stepRefused + runIsOver
	}
	w.refund(ctx, r, pr, repo)
	after, err := e.st.PRByID(ctx, pr.ID)
	if err != nil || after.State == store.PRNeedsAttention {
		return stepRefused + "the PR changed meanwhile"
	}
	return stepDone + label + " is " + after.State
}

// prs are the PRs of the failure while it is open.
func (r *SharedSetup) prs() map[string]SetupPR {
	if !r.Open() {
		return nil
	}
	return r.PRs
}
