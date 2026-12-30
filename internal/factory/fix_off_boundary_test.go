package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// `magnum fix --off` during a loop ends it at its next cycle boundary: the
// cycle at work finishes, and its re-review starts no next cycle
// (fixwork.FixOff.EndsLoop: an opt-out made after the loop started).

// reReviewOfCycle2 drives the turn of cycle 2 of PR work w to a push of
// headC that magnum's re-review posts counts on, and ticks the lane once
// past the re-review's end.
func (r *settleRig) reReviewOfCycle2(w registry.PRWork, counts [4]int) {
	r.t.Helper()
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = headC
	r.mu.Unlock()
	r.report(run, []string{headC[:7]})
	r.setPRHead(headC, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.magnumReviews(headC, counts)
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 2, Head: headC}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
}

// --off during cycle 2 of 5 lets that cycle push and its re-review run,
// then ends the loop where cycle 3 would start: its words say why and what
// the re-review left in the cap's form, quietly (fix.ended) without calls,
// as needs you with the calls the loop carries. The answer to --off says
// what still finishes and names the stop.
func TestFixOffDuringALoopEndsItAtItsCycleBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		needs []string
	}{{name: "no calls"}, {name: "a carried call", needs: []string{"2101 P1 app/models/offer.rb:42: not fixed. contested"}}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.fixerAtWork(r.fixes, shopPR)
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 5) }); err != nil {
				t.Fatal(err)
			}
			if len(tc.needs) > 0 { // cycle 1 leaves you a call, which the loop carries on
				_, run := r.turnOf(w.ID)
				r.mu.Lock()
				r.head = headB
				r.mu.Unlock()
				r.report(run, []string{headB[:7]}, tc.needs...)
				r.setPRHead(headB, nil)
				r.rt.endFixer(run, store.RunEnded, "", false)
				r.fixTick()
				r.magnumReviews(headB, [4]int{0, 1, 0, 0})
				r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
				r.clock.Add(r.e.fixAnswerWait())
				r.fixTick()
			} else {
				r.toNextCycle(w, 1, headB)
			}
			if got := r.work(w.ID); got.Cycle != 2 || got.Phase != registry.PRWorkFixing {
				t.Fatalf("the loop is %s at cycle %d, want fixing cycle 2", got.Phase, got.Cycle)
			}
			r.clock.Add(time.Minute)
			q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: fixwork.OffAtTerminal})
			if want := "the factory starts no new fix of example/shop#7; the loop at work runs on (fixing, cycle 2 of 5): its fixer's turn, " +
				"local review, push and re-review still finish, then it ends; `magnum abort example/shop#7` stops it now, before the push, " +
				"and keeps the fixer's commits"; q.State != registry.RequestDone || q.Result != want {
				t.Fatalf("fix --off: %s %q, want %q", q.State, q.Result, want)
			}
			r.reReviewOfCycle2(w, [4]int{0, 0, 1, 0})
			got := r.work(w.ID)
			if got.Cycle != 2 || got.Phase == registry.PRWorkQueued || registry.PRWorkBusy(got.Phase) {
				t.Fatalf("the loop is %s at cycle %d, want it ended at cycle 2", got.Phase, got.Cycle)
			}
			if n := len(r.rt.fixerTurns()); n != 2 {
				t.Fatalf("%d fixer turns, want cycles 1 and 2 and no cycle 3", n)
			}
			words := "the fix loop ends after 2 fix cycles: you (at a terminal) took the PR out of the factory's fixes (`magnum fix --off`); 1 finding left: " +
				r.loop(w.ID).Report
			if len(tc.needs) == 0 {
				if evs := r.eventsWith("fix.ended", words); len(evs) != 1 {
					t.Fatalf("fix.ended %+v, want one saying %q", r.events(0, "fix.ended"), words)
				}
				if a := r.reqs.attentions(t); len(a) != 0 {
					t.Fatalf("the end raised %+v, want nothing", a)
				}
				return
			}
			a := r.reqs.attentions(t)
			if len(a) != 1 || !strings.HasPrefix(a[0].Why, words+"; ") || !strings.Contains(a[0].Why, "#discussion_r2101") {
				t.Fatalf("attention requests %+v, want the end saying %q, then the carried call", a, words)
			}
		})
	}
}

// A loop that started while the PR was already out of the factory's fixes
// keeps its cycles: the opt-out came before it (the rule the engine's loop
// reads too), so its re-review's P2 starts the next cycle.
func TestALoopThatStartedAfterFixOffKeepsItsCycles(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Set("cap", 5)
		u.FixOff(&fixwork.FixOff{Since: r.loop(w.ID).StartedAt.Add(-time.Hour), By: "magnum fix --off"})
	}); err != nil {
		t.Fatal(err)
	}
	r.toNextCycle(w, 1, headB)
	if n := len(r.rt.fixerTurns()); n != 2 {
		t.Fatalf("%d fixer turns, want cycle 2's too", n)
	}
}

// --off and then --on before the boundary undo each other: the boundary
// reads the PR's state then, and the next cycle runs.
func TestFixOnBeforeTheBoundaryKeepsTheLoop(t *testing.T) {
	r := newSettleRig(t)
	w := r.loopAtCycle2(5)
	r.clock.Add(time.Minute)
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("fix --off: %s %q", q.State, q.Result)
	}
	if q := r.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("fix --on: %s %q", q.State, q.Result)
	}
	r.reReviewOfCycle2(w, [4]int{0, 0, 1, 0})
	if got := r.work(w.ID); got.Cycle != 3 || got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s at cycle %d, want fixing cycle 3", got.Phase, got.Cycle)
	}
}

// The answer to --off on a loop at work says what of its cycle still
// finishes, by its phase, and names the command that stops it now, which
// keeps the fixer's commits: before the push while the cycle has not
// reached it, and without those words from the push on. It said "the loop
// at work (local_review, cycle 1 of 5) ends after its current cycle's
// re-review: stop it to end it now", which named no command; a stop
// followed 4 of 6 such answers within 16 seconds.
func TestFixOffDuringALoopSaysWhatStillRunsAndThatAbortStopsItNow(t *testing.T) {
	const lead = "the factory starts no new fix of example/shop#7; the loop at work runs on "
	for _, tc := range []struct {
		name, phase string
		settle      bool // a held loop whose fixer's ended turn waits for its settle
		want        string
	}{
		{name: "fixing", phase: registry.PRWorkFixing, want: lead + "(fixing, cycle 1 of 5): its fixer's turn, local review, push and re-review " +
			"still finish, then it ends; `magnum abort example/shop#7` stops it now, before the push, and keeps the fixer's commits"},
		{name: "local review", phase: registry.PRWorkLocalReview, want: lead + "(local_review, cycle 1 of 5): its local review, push and " +
			"re-review still finish, then it ends; `magnum abort example/shop#7` stops it now, before the push, and keeps the fixer's commits"},
		{name: "pushing", phase: registry.PRWorkPushing, want: lead + "(pushing, cycle 1 of 5): its push and re-review still finish, then it " +
			"ends; `magnum abort example/shop#7` stops it now and keeps the fixer's commits"},
		{name: "reviewing", phase: registry.PRWorkReviewing, want: lead + "(reviewing, cycle 1 of 5): magnum's re-review of its push still " +
			"finishes, then it ends; `magnum abort example/shop#7` stops it now and keeps the fixer's commits"},
		{name: "held, its ended turn waits for its settle", phase: registry.PRWorkHeld, settle: true, want: lead + "(held, cycle 1 of 5): its " +
			"local review, push and re-review still finish, then it ends; `magnum abort example/shop#7` stops it now, before the push, and " +
			"keeps the fixer's commits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			w := offWork(t, h, tc.phase)
			if tc.settle {
				if err := h.e.writeTurn(w, fixerTurn{Cycle: w.Cycle, Run: "run-1", State: turnSettlePending}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := h.e.switchFix(h.ctx, FixSwitchPayload{PRRef: shopPR}, true)
			if err != nil || got != tc.want {
				t.Fatalf("fix --off = %q, %v\nwant %q", got, err, tc.want)
			}
			if cur, err := h.reg.PRWorkByID(h.ctx, w.ID); err != nil || cur.FixOff == nil || cur.Phase != tc.phase {
				t.Fatalf("the work after --off = %+v, %v, want it off and still %s: only the words changed", cur, err, tc.phase)
			}
		})
	}
}

// --off on a loop that is held for you promises no re-review: the loop
// starts no cycle, and the answer says where to read what it asks. It gave
// the held loop the sentence of a loop at work ("the loop at work (held, …)
// ends after its current cycle's re-review: stop it to end it now"), and
// once caused a stop nobody needed.
func TestFixOffOnALoopHeldForYouPromisesNoReReview(t *testing.T) {
	h := newHarness(t)
	w := offWork(t, h, registry.PRWorkHeld)
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cycle", 2) }); err != nil {
		t.Fatal(err)
	}
	got, err := h.e.switchFix(h.ctx, FixSwitchPayload{PRRef: shopPR}, true)
	want := "the factory no longer fixes example/shop#7; its loop is held for you (cycle 2 of 5) and starts no cycle: `magnum status " +
		"example/shop#7` says what it asks"
	if err != nil || got != want {
		t.Fatalf("fix --off on a held loop = %q, %v\nwant %q", got, err, want)
	}
	for _, word := range []string{"re-review", "magnum abort", "runs on"} {
		if strings.Contains(got, word) {
			t.Fatalf("fix --off on a held loop says %q: %q", word, got)
		}
	}
}

// --off with no loop at work keeps its answer: an idle PR, and a queued fix
// that goes back to idle.
func TestFixOffWithNoLoopAtWorkKeepsItsAnswer(t *testing.T) {
	for _, phase := range []string{registry.PRWorkIdle, registry.PRWorkQueued} {
		t.Run(phase, func(t *testing.T) {
			h := newHarness(t)
			offWork(t, h, phase)
			got, err := h.e.switchFix(h.ctx, FixSwitchPayload{PRRef: shopPR}, true)
			if want := "the factory no longer fixes example/shop#7"; err != nil || got != want {
				t.Fatalf("fix --off = %q, %v, want %q", got, err, want)
			}
		})
	}
}

// offWork is the fix work of example/shop#7 in phase, cycle 1 of 5.
func offWork(t *testing.T, h *harness, phase string) registry.PRWork {
	t.Helper()
	w, err := h.reg.EnsurePRWork(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, nil, phase, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 5)
		u.Set("head", headA)
	}); err != nil {
		t.Fatal(err)
	}
	if w, err = h.reg.PRWorkByID(h.ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	return w
}
