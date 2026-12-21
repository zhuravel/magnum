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
// so.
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
			q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR})
			if want := "the loop at work (fixing, cycle 2 of 5) ends after its current cycle's re-review"; q.State != registry.RequestDone ||
				!strings.Contains(q.Result, want) {
				t.Fatalf("fix --off: %s %q, want it to say %q", q.State, q.Result, want)
			}
			r.reReviewOfCycle2(w, [4]int{0, 0, 1, 0})
			got := r.work(w.ID)
			if got.Cycle != 2 || got.Phase == registry.PRWorkQueued || registry.PRWorkBusy(got.Phase) {
				t.Fatalf("the loop is %s at cycle %d, want it ended at cycle 2", got.Phase, got.Cycle)
			}
			if n := len(r.rt.fixerTurns()); n != 2 {
				t.Fatalf("%d fixer turns, want cycles 1 and 2 and no cycle 3", n)
			}
			words := "the fix loop ends after 2 fix cycles: you took the PR out of the factory's fixes (`magnum fix --off`); 1 finding left: " +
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
