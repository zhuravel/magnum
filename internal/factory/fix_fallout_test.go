package factory

import (
	"fmt"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// A P3 in the code of a fix of an earlier finding (the judge's "(in the fix
// for …)", store.ReviewSummary.FalloutP3) is polish: it starts no fix cycle
// and no fix loop, under every autofix value.

// earlierCalls are the threads of the 4 P3s of magnum's first review (id 1)
// that you hold as optional calls.
var earlierCalls = []int64{4302866751, 4302866752, 4302866753, 4302866754}

// holdsEarlierCalls makes PR work w's loop hold earlierCalls as your
// optional calls, made an hour after their threads began, which GitHub
// shows waiting (no reply since the call).
func (r *settleRig) holdsEarlierCalls(w registry.PRWork) {
	r.t.Helper()
	l := r.loop(w.ID)
	var threads []github.Thread
	for i, id := range earlierCalls {
		th := magnumsThread(id, "app/models/offer.rb", 60+i, r.clock.Now().Add(-2*time.Hour), false)
		th.Comments[0].ReviewID = 1
		threads = append(threads, th)
		l.Optional = append(l.Optional, fixwork.OptionalCall{Thread: id, URL: fmt.Sprintf("%s#discussion_r%d", shopPage, id),
			At: r.clock.Now().Add(-time.Hour)})
	}
	r.threads.set(7, threads...)
	if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
		r.t.Fatal(err)
	}
}

// reReviewWithFallout makes magnum's re-review of headB (review 2) post counts,
// fallout of its P3s in the loop's own fixes, keeping open the earlier P3s
// openP3.
func (r *settleRig) reReviewWithFallout(counts [4]int, fallout, openP3 int) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	fp := r.fixes.prs[shopPR]
	fp.Head, fp.HasReview = headB, true
	verdict, event := store.VerdictNonBlocking, "COMMENT"
	if counts[0]+counts[1] > 0 {
		verdict, event = store.VerdictBlocking, "REQUEST_CHANGES"
	}
	fp.Review = store.ReviewSummary{RunID: "r-rereview", ReviewID: 2, SHA: headB, URL: fp.URL + "#pullrequestreview-2", Event: event,
		At: r.clock.Now(), Counts: counts, FalloutP3: fallout, Open: openP3, OpenCounts: &[4]int{0, 0, 0, openP3}, Verdict: verdict}
	r.fixes.prs[shopPR] = fp
}

// A loop whose re-review leaves, as work, only P3s in its own fixes ends as
// done, info, with no next cycle and nothing raised, and says so; the live
// case: autofix = "open", cycle 1 of 5, 2 such P3s and nothing else, beside
// 4 earlier P3s the re-review keeps open that are your optional calls. A
// plain new P3 beside them is work under "open" (rule A1) and a P2 under any
// value: the next cycle runs. Under "own" such a round ends as done too.
func TestALoopWhoseReReviewLeavesOnlyFalloutP3sEndsDone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		autofix string
		counts  [4]int
		fallout int
		next    bool
	}{
		{name: "the live case: open, 2 fallout P3s beside 4 optional calls", autofix: config.AutofixOpen, counts: [4]int{0, 0, 0, 2}, fallout: 2},
		{name: "open, a plain new P3 beside a fallout one", autofix: config.AutofixOpen, counts: [4]int{0, 0, 0, 2}, fallout: 1, next: true},
		{name: "open, a P2 beside fallout P3s", autofix: config.AutofixOpen, counts: [4]int{0, 0, 1, 2}, fallout: 2, next: true},
		{name: "own, fallout P3s alone", autofix: config.AutofixOwn, counts: [4]int{0, 0, 0, 2}, fallout: 2},
		{name: "own, a P2 beside fallout P3s", autofix: config.AutofixOwn, counts: [4]int{0, 0, 1, 1}, fallout: 1, next: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Pipeline.Autofix = tc.autofix
			w, _ := r.pushedTurn()
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 5) }); err != nil {
				t.Fatal(err)
			}
			ref := r.inReview(w)
			r.holdsEarlierCalls(w)
			r.reReviewWithFallout(tc.counts, tc.fallout, len(earlierCalls))
			r.fixes.endReReview(ref, "posted", "")
			r.fixTick()
			got := r.work(w.ID)
			if tc.next {
				if got.Cycle != 2 || (got.Phase != registry.PRWorkQueued && got.Phase != registry.PRWorkFixing) {
					t.Fatalf("the loop is %s at cycle %d, want its next cycle on the other work", got.Phase, got.Cycle)
				}
				return
			}
			words := "the fix loop ends after 1 fix cycle: the re-review of bbbbbbb left only 2 optional P3s in the loop's own fixes " +
				"(\"in the fix for …\"), which start no cycle"
			if evs := r.eventsWith("fix.done", words); len(evs) != 1 || got.Phase != registry.PRWorkIdle || got.Cycle != 1 {
				t.Fatalf("fix.done %+v, the loop %s at cycle %d; want it done on its one cycle, saying %q", r.events(0, "fix.done"), got.Phase,
					got.Cycle, words)
			}
			if n := len(r.rt.fixerTurns()); n != 1 {
				t.Fatalf("%d fixer turns, want the one", n)
			}
			if a := r.reqs.attentions(t); len(a) != 0 {
				t.Fatalf("the end raised %+v, want nothing", a)
			}
		})
	}
}

// The look starts no new loop on the live case's re-review (2 P3s in the
// loop's own fixes, 4 earlier P3s kept open that are your optional calls)
// once its loop ended as done, where it started one on the 2 new P3s (rule
// A1); a plain new P3 beside them still starts one.
func TestTheLookStartsNoLoopOnAReviewOfOnlyFalloutP3s(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fallout int
		start   bool
	}{{name: "fallout P3s alone", fallout: 2}, {name: "a plain new P3 beside one", fallout: 1, start: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLookRig(t)
			r.edit(shopPR, func(l *FixLook) {
				l.Review.RunID, l.Review.ReviewID, l.Review.URL = "r-rereview", 2, shopPage+"#pullrequestreview-2"
				l.Review.Counts, l.Review.FalloutP3, l.Review.Open, l.Review.OpenCounts = [4]int{0, 0, 0, 2}, tc.fallout, 4, &[4]int{0, 0, 0, 4}
				l.Review.Verdict, l.Review.Event = store.VerdictNonBlocking, "COMMENT"
				sum := l.Review
				l.Stands = &sum
			})
			var threads []github.Thread
			var calls []fixwork.OptionalCall
			for i, id := range earlierCalls {
				th := thread(id, "app/models/offer.rb", 60+i, r.clock.Now().Add(-3*time.Hour), []string{"talkable"}, "**[P3] Rename the total**")
				th.Comments[0].ReviewID = 1
				threads = append(threads, th)
				calls = append(calls, fixwork.OptionalCall{Thread: id, URL: fmt.Sprintf("%s#discussion_r%d", shopPage, id), At: r.clock.Now().Add(-2 * time.Hour)})
			}
			for i, id := range []int64{4302866801, 4302866802} {
				th := thread(id, "app/models/offer.rb", 80+i, r.clock.Now().Add(-80*time.Minute), []string{"talkable"},
					"**[P3] A tap misses Send (in the fix for Send moves) (optional, no reply needed)**")
				th.Comments[0].ReviewID = 2
				threads = append(threads, th)
			}
			r.threads.set(7, threads...)
			if err := r.e.writeLoop(r.work(r.w.ID), fixLoop{Work: r.w.ID, StartedAt: r.clock.Now().Add(-3 * time.Hour), By: "autofix", Ended: "done",
				Optional: calls}); err != nil {
				t.Fatal(err)
			}
			r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-4 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")},
				Handed: map[string]time.Time{fixwork.ReviewKey("r-review"): r.clock.Now().Add(-3 * time.Hour)}})
			for range 3 {
				r.clock.Add(31 * time.Minute)
				r.fixTick()
			}
			if tc.start {
				r.wantAutofixLoop()
				return
			}
			r.wantNothingQueued()
			r.wantOpen(fixwork.OpenIdle, "4 optional calls")
		})
	}
}

// autofix = "own" starts no loop on a review whose only findings are P3s in
// the code of an earlier fix.
func TestAutofixOwnStartsNoLoopOnAReviewOfOnlyFalloutP3s(t *testing.T) {
	r := ownShop(t)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.Review.Counts, pr.Review.FalloutP3, pr.Review.Event, pr.Review.Verdict = [4]int{0, 0, 0, 2}, 2, "COMMENT", store.VerdictNonBlocking
	})
	r.fixTick()
	r.wantNoAutofix()
}
