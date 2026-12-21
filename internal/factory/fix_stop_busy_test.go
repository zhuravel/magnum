package factory

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/store"
)

// StopFixer is the fake's stop of the fixer of PR work work: the run of its
// live fixer, while in flight, abandoned with the runtime's words, then the
// park (ParkFixer).
func (f *fakeRuntime) StopFixer(ctx context.Context, work int64) error {
	f.mu.Lock()
	if run, ok := f.fixer.live[work]; ok {
		switch f.fixer.runs[run].State {
		case store.RunPending, store.RunSubmitted, store.RunWorking:
			f.fixer.runs[run] = runtime.FixerRunState{State: store.RunAbandoned, Why: "you stopped its fix loop"}
		}
	}
	f.mu.Unlock()
	return f.ParkFixer(ctx, work)
}

// busyFixer is the fake runtime of a fixer herdr shows at work while its run
// works, as agents.Park reads it: a plain park (ParkFixer) refuses it with
// agents.ErrBusy, as each of the six aborts of the evidence was refused.
// still keeps it at work after the stop's interrupt too: StopFixer, after
// the run's end, answers the busy park.
type busyFixer struct {
	*fakeRuntime
	still bool
}

// busy is the busy park's refusal of PR work work's fixer while its run is
// in flight, "" when it is not.
func (b *busyFixer) busy(work int64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	run, ok := b.fixer.live[work]
	if !ok {
		return ""
	}
	switch b.fixer.runs[run].State {
	case store.RunPending, store.RunSubmitted, store.RunWorking:
		return "run " + run + " is working"
	}
	return ""
}

func (b *busyFixer) ParkFixer(ctx context.Context, work int64) error {
	if why := b.busy(work); why != "" {
		return fmt.Errorf("agents: park pr %d: %s: %w", work, why, agents.ErrBusy)
	}
	return b.fakeRuntime.ParkFixer(ctx, work)
}

func (b *busyFixer) StopFixer(ctx context.Context, work int64) error {
	if !b.still {
		return b.fakeRuntime.StopFixer(ctx, work)
	}
	b.mu.Lock()
	if run, ok := b.fixer.live[work]; ok {
		b.fixer.runs[run] = runtime.FixerRunState{State: store.RunAbandoned, Why: "you stopped its fix loop"}
	}
	b.mu.Unlock()
	return fmt.Errorf("agents: park pr %d: fx-fixer is working: %w", work, agents.ErrBusy)
}

// stopAtWork is the settle rig with a fixer's turn at work on shopPR, its
// fixer busy while its run works (busyFixer, still): the work and the run.
func stopAtWork(t *testing.T, still bool) (*settleRig, registry.PRWork, string) {
	t.Helper()
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.e.d.Runtime = &busyFixer{fakeRuntime: r.rt, still: still}
	return r, w, run
}

// `magnum abort` on a PR whose factory fix loop has its fixer at work stops
// the loop (on a PR, `magnum abort` refused six times in four minutes: "the
// fixer … could not be parked (agents: park pr 74: run … is working: agent
// busy): its loop runs on"): the stop ends the fixer's turn and parks it
// (Runtime.StopFixer), the work goes idle, its loop record ends stopped,
// and fix.stopped says so.
func TestTheStopOfALoopWhoseFixerIsAtWorkInterruptsAndParksIt(t *testing.T) {
	r, w, run := stopAtWork(t, false)
	answer, err := r.e.stopFix(r.ctx, shopPR)
	if err != nil {
		t.Fatalf("the stop of a loop whose fixer is at work: %v", err)
	}
	if !strings.HasPrefix(answer, "stopped the fix loop on ") {
		t.Errorf("the stop answered %q", answer)
	}
	if st, err := r.rt.FixerRun(r.ctx, run); err != nil || st.State != store.RunAbandoned {
		t.Errorf("the fixer's run is %+v, %v; want abandoned by the stop", st, err)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Errorf("the stopped loop is %s, want idle", got.Phase)
	}
	if l := r.loop(w.ID); l.Ended != "stopped" {
		t.Errorf("the loop record ended %q, want stopped", l.Ended)
	}
	if evs := r.eventsWith("fix.stopped", "you stopped its fix loop (fixing, cycle 1)"); len(evs) != 1 {
		t.Errorf("fix.stopped events %+v, want one", r.events(0, "fix.stopped"))
	}
}

// A fixer that stays at work after the stop's interrupt and Park's tries
// refuses the stop in today's words, which the CLI's refusal and its --off
// hint read: the loop stays as it was, and nothing says it stopped.
func TestTheStopOfALoopWhoseFixerStaysAtWorkRefusesInTodaysWords(t *testing.T) {
	r, w, _ := stopAtWork(t, true)
	_, err := r.e.stopFix(r.ctx, shopPR)
	if err == nil || !strings.HasPrefix(err.Error(), "the fixer of example/shop#7 could not be parked (agents: park pr ") ||
		!strings.HasSuffix(err.Error(), "agent busy): its loop runs on") {
		t.Fatalf("the stop of a fixer that stays at work: %v; want today's refusal", err)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Errorf("the loop is %s after the refused stop, want fixing", got.Phase)
	}
	if evs := r.events(0, "fix.stopped"); len(evs) != 0 {
		t.Errorf("fix.stopped events %+v after a refused stop", evs)
	}
}

// The turn a stop cut short is a stopped cycle: the lane's later passes take
// nothing from it. Here the fixer wrote a report of a push before the stop
// reached it, GitHub shows that push and its run reads ended: the stopped
// loop confirms no push, asks magnum for no re-review, posts no reply and
// never settles the turn, whose record waits, unread, for the next loop's
// start to retire it.
func TestAStopThatCutATurnShortTakesNothingFromIt(t *testing.T) {
	r, w, run := stopAtWork(t, false)
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
		t.Fatalf("the stop of a loop whose fixer is at work: %v", err)
	}
	r.reqs.mu.Lock()
	asked := len(r.reqs.reqs)
	r.reqs.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.fixTick()
	if evs := r.events(0, "fix.pushed"); len(evs) != 0 {
		t.Errorf("fix.pushed events %+v from the turn the stop cut short", evs)
	}
	r.reqs.mu.Lock()
	later := r.reqs.reqs[asked:]
	r.reqs.mu.Unlock()
	if len(later) != 0 {
		t.Errorf("magnum was asked %+v after the stop", later)
	}
	if posts := r.replies.postsOf(); len(posts) != 0 {
		t.Errorf("replies %+v from the turn the stop cut short", posts)
	}
	tr, ok, err := r.e.readTurn(r.work(w.ID))
	if err != nil || !ok || tr.Run != run || tr.State != turnRunning {
		t.Errorf("the cut turn's record %+v (%v, %v), want it left running, unsettled", tr, ok, err)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Errorf("the stopped loop is %s, want idle", got.Phase)
	}
	if l := r.loop(w.ID); l.Ended != "stopped" {
		t.Errorf("the loop record ended %q, want stopped", l.Ended)
	}
}
