package factory

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/store"
)

// The fix loops that wait on the drain itself (restart.go, DrainWait; the
// review of T5a, its P3-4): the daemon names them in its work record while
// they wait, so `magnum factory install --drain` does not wait for them,
// and the restarted daemon finishes their cycle from their records.

// drainedFixes has the daemon of rig h hold a drain of `magnum factory
// install --drain`, and the fake fixer's continue pass the daemon's holds as
// the runtime's does (runtime.Deps.MayStart).
func (r *settleRig) drainedFixes() {
	r.t.Helper()
	r.e.drainerAlive = func(Drain) bool { return true }
	r.installDrain(4242)
	r.rt.mu.Lock()
	r.rt.fixer.mayStart = func() (string, string, bool) { return r.e.MayLaunch() }
	r.rt.mu.Unlock()
}

// wantDrainWaits fails unless the daemon's work record names exactly want
// as the fix loops that wait on the drain, by work, phase and what waits,
// each with since when.
func (r *settleRig) wantDrainWaits(want ...DrainWait) {
	r.t.Helper()
	rec := r.workRecord()
	got := slices.Clone(rec.DrainWaits)
	for i := range got {
		if got[i].Since.IsZero() {
			r.t.Errorf("drain wait %+v names no time", got[i])
		}
		got[i].Since = time.Time{}
	}
	if !slices.Equal(got, want) {
		r.t.Fatalf("the record names %+v as waiting on the drain, want %+v", rec.DrainWaits, want)
	}
}

// nextDaemon is the restart the drain of `magnum factory install --drain`
// waited for (restartAfterTheDrain), once the old daemon's lease on the
// loops it worked ran out.
func (r *settleRig) nextDaemon() {
	r.t.Helper()
	r.restartAfterTheDrain()
	r.clock.Add(r.e.fixLeaseFor() + time.Minute)
}

// shopWait is the shop PR's loop (PR work id) as the record names it while
// it waits on the drain in phase, what waiting.
func shopWait(id int64, phase, what string) DrainWait {
	return DrainWait{Work: id, Repo: "example/shop", Number: 7, Phase: phase, What: what}
}

// A fix cycle whose held turn ended while the factory drains for `magnum
// factory install --drain` waits with its local round unstarted, in phase
// local_review: the daemon names it in its work record as a loop that waits
// on the drain (round 1 of its local review), and the restarted daemon runs
// the round in the cycle and goes on to the push turn, the record naming it
// no longer.
func TestALoopWhoseLocalRoundWaitsOnTheDrainIsNamedAndTheNextDaemonRunsIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.drainedFixes()
	r.heldTurn(run, headB)
	if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview || len(r.review.calls()) != 0 {
		t.Fatalf("during the drain the loop is %s with %d local rounds, want its round waiting in local_review", got.Phase, len(r.review.calls()))
	}
	r.wantDrainWaits(shopWait(w.ID, registry.PRWorkLocalReview, "round 1 of its local review"))
	since := r.workRecord().DrainWaits[0].Since
	r.clock.Add(time.Minute)
	r.fixTick()
	if got := r.workRecord().DrainWaits; len(got) != 1 || !got[0].Since.Equal(since) {
		t.Fatalf("a tick later the record names %+v, want the wait since %v", got, since)
	}

	r.nextDaemon()
	r.fixTick()
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds after the restart, want the waiting one run", n)
	}
	if conts := r.continues(); len(conts) != 1 {
		t.Fatalf("the cycle's later turns %q after the restart, want the push turn", conts)
	}
	r.wantDrainWaits()
}

// A fixer's turn its kind's pause cut short, whose pause ends while the
// factory drains, waits with its continue held back by the drain (the
// runtime's hold, in phase fixing): the daemon names it as a loop that
// waits on the drain, and the restarted daemon continues the turn in the
// same session, the record naming it no longer.
func TestAPausedTurnWhoseContinueWaitsOnTheDrainIsNamedAndTheNextDaemonContinuesIt(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.pauseClaude()
	r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.fixTick()
	r.drainedFixes()
	r.rt.setPaused("claude", nil)
	r.fixTick()
	if turn := r.turnNow(w.ID); turn.State != turnPaused || turn.Run != run || len(r.rt.fixer.continues) != 0 {
		t.Fatalf("during the drain the turn is %s on %s with %d continues, want it paused on %s", turn.State, turn.Run,
			len(r.rt.fixer.continues), run)
	}
	r.wantDrainWaits(shopWait(w.ID, registry.PRWorkFixing, "the fixer's paused turn"))

	r.nextDaemon()
	r.fixTick()
	if turn := r.turnNow(w.ID); turn.State != turnRunning || turn.Run == run || len(r.rt.fixer.continues) != 1 {
		t.Fatalf("after the restart the turn is %s on %s with %d continues, want it gone on in a new run", turn.State, turn.Run,
			len(r.rt.fixer.continues))
	}
	r.wantDrainWaits()
}

// A fixer's turn its kind's pause cut short that still waits out that pause
// (a usage limit) while the factory drains meets the pause before the drain,
// but the drain would hold its continue back too: the daemon names it as a
// loop that waits on the drain, so `magnum factory install --drain` does not
// wait hours for the pause (the review of T7b, its P3-1). The restarted
// daemon waits out the pause, then continues the turn in the same session.
func TestAPausedTurnThatWaitsOutItsPauseDuringADrainIsNamedAndContinuedAfterThePause(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.pauseClaude()
	r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.fixTick()
	r.wantDrainWaits() // no drain yet: the pause alone is no wait on the drain
	r.drainedFixes()
	r.fixTick()
	if turn := r.turnNow(w.ID); turn.State != turnPaused || turn.Run != run || len(r.rt.fixer.continues) != 0 {
		t.Fatalf("during the drain the turn is %s on %s with %d continues, want it paused on %s", turn.State, turn.Run,
			len(r.rt.fixer.continues), run)
	}
	r.wantDrainWaits(shopWait(w.ID, registry.PRWorkFixing, "the fixer's paused turn"))

	r.nextDaemon()
	r.fixTick()
	if turn := r.turnNow(w.ID); turn.State != turnPaused || len(r.rt.fixer.continues) != 0 {
		t.Fatalf("after the restart, still paused, the turn is %s with %d continues, want it waiting out the pause", turn.State,
			len(r.rt.fixer.continues))
	}
	r.wantDrainWaits()
	r.rt.setPaused("claude", nil)
	r.fixTick()
	if turn := r.turnNow(w.ID); turn.State != turnRunning || turn.Run == run || len(r.rt.fixer.continues) != 1 {
		t.Fatalf("after the pause the turn is %s on %s with %d continues, want it gone on in a new run", turn.State, turn.Run,
			len(r.rt.fixer.continues))
	}
	r.wantDrainWaits()
}

// A cycle whose local round ended clean while the factory drains has its
// push turn held back by the drain: the daemon names it (the fixer's push
// turn), and the restarted daemon sends the push turn.
func TestAPushTurnThatWaitsOnTheDrainIsNamedAndTheNextDaemonSendsIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.review.mu.Lock()
	r.review.block = make(chan struct{})
	r.review.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.tick() // the round launches, and waits
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	r.drainedFixes()
	r.tick() // the drain holds, and the round runs: no name
	r.wantDrainWaits()
	r.review.mu.Lock()
	close(r.review.block)
	r.review.block = nil
	r.review.mu.Unlock()
	r.e.waitBackground()
	r.tick()
	if conts := r.continues(); len(conts) != 0 {
		t.Fatalf("the cycle's later turns %q during the drain, want none", conts)
	}
	r.wantDrainWaits(shopWait(w.ID, registry.PRWorkFixing, "the fixer's push turn"))

	r.nextDaemon()
	r.fixTick()
	if conts := r.continues(); len(conts) != 1 {
		t.Fatalf("the cycle's later turns %q after the restart, want the push turn", conts)
	}
	r.wantDrainWaits()
}

// A loop whose local round runs, or whose fixer's turn runs, holds the
// drain: the daemon never names it, so install waits for it.
func TestALoopWhoseRoundOrTurnRunsIsNeverNamedAsWaitingOnTheDrain(t *testing.T) {
	t.Run("a turn", func(t *testing.T) {
		r := newSettleRig(t)
		w, _ := r.fixerAtWork(r.fixes, shopPR)
		r.drainedFixes()
		r.fixTick()
		r.fixTick()
		if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
			t.Fatalf("the loop is %s, want its turn at work", got.Phase)
		}
		r.wantDrainWaits()
	})
	t.Run("a round", func(t *testing.T) {
		r := newLocalFixRig(t, cleanRound)
		r.review.mu.Lock()
		r.review.block = make(chan struct{})
		r.review.mu.Unlock()
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.settleRig.mu.Lock()
		r.head = headB
		r.settleRig.mu.Unlock()
		r.report(run, []string{headB[:7]})
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.tick() // the round launches, and waits
		waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
		r.drainedFixes()
		r.tick()
		r.tick()
		if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview {
			t.Fatalf("the loop is %s, want its round at work", got.Phase)
		}
		r.wantDrainWaits()
		r.review.mu.Lock()
		close(r.review.block)
		r.review.block = nil
		r.review.mu.Unlock()
		r.e.waitBackground()
	})
}

// A drain lifted without a restart (install's command gone, or ended)
// lets the loops that waited on it go on at the next tick, and the record
// names none of them from before the round's start or the prompt on: the
// round, the paused turn's continue and the push turn.
func TestALoopThatWaitedOnALiftedDrainGoesOnAndIsNamedNoLonger(t *testing.T) {
	lift := func(r *settleRig) {
		r.t.Helper()
		if err := LiftDrain(r.layout, r.e.heldDrain()); err != nil {
			r.t.Fatal(err)
		}
	}
	// named reports whether the record names a loop as waiting on the drain
	// now.
	named := func(r *settleRig) bool {
		rec, ok, err := ReadWork(r.layout)
		return err == nil && ok && len(rec.DrainWaits) > 0
	}
	t.Run("the round", func(t *testing.T) {
		r := newLocalFixRig(t, cleanRound)
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.drainedFixes()
		r.heldTurn(run, headB)
		if !named(r.settleRig) {
			t.Fatal("the round that waits on the drain is not named")
		}
		lift(r.settleRig)
		r.tick()
		r.e.waitBackground()
		if n := len(r.review.calls()); n != 1 || named(r.settleRig) {
			t.Fatalf("after the lift: %d local rounds, named %v; want the round run, named no longer", n, named(r.settleRig))
		}
	})
	t.Run("the push turn", func(t *testing.T) {
		r := newLocalFixRig(t, cleanRound)
		r.review.mu.Lock()
		r.review.block = make(chan struct{})
		r.review.mu.Unlock()
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.settleRig.mu.Lock()
		r.head = headB
		r.settleRig.mu.Unlock()
		r.report(run, []string{headB[:7]})
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.tick() // the round launches, and waits
		waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
		r.drainedFixes()
		r.tick()
		r.review.mu.Lock()
		close(r.review.block)
		r.review.block = nil
		r.review.mu.Unlock()
		r.e.waitBackground()
		r.tick()
		if !named(r.settleRig) {
			t.Fatal("the push turn that waits on the drain is not named")
		}
		during := true
		r.rt.mu.Lock()
		r.rt.fixer.onContinue = func() { during = named(r.settleRig) }
		r.rt.mu.Unlock()
		lift(r.settleRig)
		r.tick()
		if n := len(r.continues()); n != 1 || during || named(r.settleRig) {
			t.Fatalf("after the lift: %d later turns, named %v as it went on and %v after; want the push turn out, named no longer", n,
				during, named(r.settleRig))
		}
	})
	t.Run("the continue", func(t *testing.T) {
		r := newSettleRig(t)
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.pauseClaude()
		r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
		r.fixTick()
		r.drainedFixes()
		r.rt.setPaused("claude", nil)
		r.fixTick()
		if !named(r) {
			t.Fatal("the continue that waits on the drain is not named")
		}
		during := true
		r.rt.mu.Lock()
		r.rt.fixer.onContinue = func() { during = named(r) }
		r.rt.mu.Unlock()
		lift(r)
		r.fixTick()
		if n := len(r.rt.fixer.continues); n != 1 || during || named(r) {
			t.Fatalf("after the lift: %d continues, named %v as it went on and %v after; want it gone on, named no longer", n, during,
				named(r))
		}
	})
}

// A loop that waits on the drain and then ends (your stop, or an end of its
// own) is named no longer: an ended loop waits on nothing.
func TestALoopThatWaitedOnTheDrainIsNamedNoLongerOnceItEnds(t *testing.T) {
	waiting := func(t *testing.T) (*localFixRig, registry.PRWork) {
		t.Helper()
		r := newLocalFixRig(t, cleanRound)
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.drainedFixes()
		r.heldTurn(run, headB)
		r.wantDrainWaits(shopWait(w.ID, registry.PRWorkLocalReview, "round 1 of its local review"))
		return r, w
	}
	t.Run("your stop", func(t *testing.T) {
		r, w := waiting(t)
		if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("the stop: %s %q", q.State, q.Result)
		}
		if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
			t.Fatalf("the stopped loop is %s, want idle", got)
		}
		r.wantDrainWaits()
	})
	t.Run("its end", func(t *testing.T) {
		r, w := waiting(t)
		r.e.endFixLoop(r.ctx, r.work(w.ID), loopEnding{kind: "fix.failed", cause: causeFailed, msg: "fix loop ended: the fixer's session is gone"})
		r.wantDrainWaits()
	})
}

// Only the drain's own wait names a loop: the runtime's drain as the daemon
// stops (ErrDraining) and the engine's hold of a drain (holdRestart); a
// pause, a hold of the machine or any other error is no wait on the drain.
func TestOnlyTheDrainsWaitNamesALoopAsWaitingOnTheDrain(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{runtime.ErrDraining, "the fixer's paused turn"},
		{fmt.Errorf("the fixer of example/shop#7: %w", runtime.ErrDraining), "the fixer's paused turn"},
		{&runtime.WaitError{Who: holdRestart, What: drainWhat}, "the fixer's paused turn"},
		{&runtime.WaitError{Who: "usage", What: "claude limit until 16:00"}, ""},
		{&runtime.WaitError{Who: HoldMemory, What: "the Mac's memory is low"}, ""},
		{errors.New("herdr: pane p_9 does not answer"), ""},
	} {
		if got := drainWaitWords(tc.err, "the fixer's paused turn"); got != tc.want {
			t.Errorf("drainWaitWords(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
