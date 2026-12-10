package factory

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The T6 fix-2 review's P2-3 (its probe S1): you stop a fix loop while
// its local round runs, and the round then ends with its refusal unknown
// (RefusalUnknown: the round's Codex sessions could not be read). The
// unknown is never dropped: the round's cycle ends unavailable, never as
// your end, and the work stops for you (fix.needs_you, the work held)
// with the round's words, as a loop that decides such a round stops. So
// too when the daemon lost the stop's entry of the round (a restart): the
// tick reads the open cycle's result (markRefusedRounds).
func TestAStoppedLoopsUnknownRefusalStopsTheWorkForYou(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "stopped", true: "entry lost"}[lost], func(t *testing.T) { stoppedUnknown(t, lost) })
	}
}

// stoppedUnknown is TestAStoppedLoopsUnknownRefusalStopsTheWorkForYou,
// with the stop's entry of the round dropped before the tick when lost.
func stoppedUnknown(t *testing.T, lost bool) {
	t.Helper()
	r := newLocalFixRig(t, cleanRound)
	ending := make(chan struct{})
	r.review.mu.Lock()
	r.review.block = make(chan struct{})
	r.review.stopped = func(c evalrun.LocalCase) evalrun.LocalResult {
		<-ending
		return evalrun.LocalResult{Outcome: pipeline.OutcomeError, RefusalUnknown: "database is locked",
			Error: "whether Codex refused the round cannot be read: database is locked"}
	}
	r.review.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.tick()
	// The round runs off the loop: a stop before it reaches the reviewer
	// drains it unrun (launchFixRound: its last check meets the cancelled
	// context), which ends the cycle as your end, or leaves nothing to read
	// once the entry is lost. The stop this test makes cuts a running round.
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	r.tick()
	close(ending)
	r.e.waitBackground()
	if lost {
		r.e.forgetStopped(r.workCycles(w.ID)[0].ID)
	}
	r.tick()
	r.tick()
	cs := r.workCycles(w.ID)
	if len(cs) != 1 || cs[0].Ended.IsZero() || cs[0].Exit != registry.ExitUnavailable {
		t.Fatalf("the round's cycles %+v, want it ended unavailable, never as your end", cs)
	}
	ny := r.events(0, "fix.needs_you")
	if !slices.ContainsFunc(ny, func(ev registry.Event) bool { return strings.Contains(ev.Text, "cannot be read") }) {
		t.Fatalf("needs-you events %+v, want the work stopped for you on the unknown refusal", ny)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the work is %s, want held for you", got.Phase)
	}
	if _, stopped := r.e.stoppedRound(cs[0].ID); stopped {
		t.Fatal("the stopped round's entry is kept after its cycle ended")
	}
}

// The T6 fix-2 review's P3-5: the entry of a round a stop cut, whose cycle
// a later loop of the PR tends (that loop decides the round, whose result
// is in), goes at the tick, never kept for good.
func TestAStoppedRoundsEntryGoesWhenALaterLoopTendsItsCycle(t *testing.T) {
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
	r.tick()
	cs := r.workCycles(w.ID)
	if len(cs) != 1 || !cs[0].Ended.IsZero() {
		t.Fatalf("cycles %+v, want the round's open", cs)
	}
	ended := make(chan struct{})
	close(ended)
	r.e.reviewMu.Lock()
	r.e.stoppedFix[cs[0].ID] = &localRound{cycle: cs[0].ID, done: ended} // an earlier loop's stopped round of the cycle, ended
	r.e.reviewMu.Unlock()
	r.tick()
	if _, kept := r.e.stoppedRound(cs[0].ID); kept {
		t.Fatal("the stopped round's entry is kept while a later loop tends its cycle")
	}
	close(r.review.block)
	r.e.waitBackground()
}

// The T6 fix-2 review's P3-6: on a task marked never for Codex, a round
// whose refusal cannot be read (RefusalUnknown: a round the mark cancelled,
// whose late read failed) is set aside as a refused round is and runs once
// more, without Codex: no stop for you, since Codex never works on the
// task again.
func TestAnUnknownRoundOnATaskMarkedNeverForCodexRunsAgain(t *testing.T) {
	unknown := func(evalrun.LocalCase) evalrun.LocalResult {
		return evalrun.LocalResult{Outcome: pipeline.OutcomeError, RefusalUnknown: "database is locked",
			Error: "whether Codex refused the round cannot be read: database is locked"}
	}
	r := newReviewRig(t, unknown, result())
	task, _ := r.reviewTask("PR-12393")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		t.Fatal(err)
	}
	r.run(8, func() bool {
		return r.reload(task.ID).Stage != "local_review" || r.reload(task.ID).State == registry.TaskNeedsYou
	})
	got := r.reload(task.ID)
	if got.State == registry.TaskNeedsYou || got.Stage == "local_review" {
		t.Fatalf("task %s at %s waits %q, want the round set aside and run once more", got.State, got.Stage, got.WaitsWhat)
	}
	if calls := r.rv.calls(); len(calls) != 2 || calls[1].Round != calls[0].Round {
		t.Fatalf("rounds %+v, want the unknown one and its run again", calls)
	}
}
