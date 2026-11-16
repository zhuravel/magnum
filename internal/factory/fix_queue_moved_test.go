package factory

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
)

// `magnum fix` on a loop whose next cycle waits in line (fixQueue, the
// P3-1 of the review of T4b's fix round): the queue never moves a next
// cycle to a head its re-review did not review.

// cycle2InLine has the shop PR's loop end its first cycle with a push of
// headB (needs: the Needs you entries the loop carries), whose re-review
// leaves work, so cycle 2 waits in line at headB behind a loop of PR #8
// (fix_max_active = 1); it returns the rig, the shop's work and PR #8.
func cycle2InLine(t *testing.T, needs ...string) (*settleRig, registry.PRWork, PRRef) {
	t.Helper()
	return cycle2InLineOf(t, newSettleRig(t), needs...)
}

// cycle2InLineOf is cycle2InLine on rig r.
func cycle2InLineOf(t *testing.T, r *settleRig, needs ...string) (*settleRig, registry.PRWork, PRRef) {
	t.Helper()
	r.cfg.Factory.FixMaxActive = 1
	other := PRRef{Repo: "example/shop", Number: 8}
	pr := r.fixes.prs[shopPR]
	pr.URL = "https://github.com/example/shop/pull/8"
	r.fixes.prs[other] = pr
	w, _ := r.pushedTurn(needs...)
	ref := r.inReview(w)
	r.fixerAtWork(r.fixes, other) // the one loop at work, started while the shop's loop is in review
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 || got.Head != headB {
		t.Fatalf("after the re-review: %s, cycle %d at %s; want cycle 2 queued at %s", got.Phase, got.Cycle, got.Head, headB)
	}
	return r, w, other
}

// yourPush has the PR at headC with magnum's review of it, which leaves
// work (#pullrequestreview-3).
func (r *settleRig) yourPush() {
	r.magnumReviews(headC, [4]int{0, 1, 0, 0})
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.URL = pr.URL + "#pullrequestreview-3" })
}

// A `magnum fix` on a loop whose next cycle waits in line after your push
// ends that loop in F2's words, as its start would end it (quietly, or
// needing you with the calls it carries, the attention raised), and queues
// a new loop's first cycle on magnum's review of your push, at its head;
// once a loop frees, cycle 1 starts on that review, by `magnum fix`, with no
// call of the old loop carried (beside an end that needs you it starts over
// that attention, whose calls stay asked: nextLoop). Never cycle 2 at the
// new head.
func TestMagnumFixOnANextCycleInLineAfterYourPushEndsTheLoopAndQueuesANewOne(t *testing.T) {
	const moved = "the fix loop ends before cycle 2: the head moved to ccccccc after the re-review of bbbbbbb"
	for _, tc := range []struct {
		name, needs, kind, ends string
	}{
		{name: "no calls", kind: "fix.ended",
			ends: "the fix loop on example/shop#7 ends before cycle 2: the head moved to ccccccc after the re-review of bbbbbbb; queued a fix of " +
				"example/shop#7 at ccccccc: "},
		{name: "the calls left", needs: "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change", kind: "fix.needs_you",
			ends: "the fix loop on example/shop#7 ends before cycle 2: the head moved to ccccccc after the re-review of bbbbbbb, and the calls it " +
				"carries stay yours (`magnum status example/shop#7`); queued a fix of example/shop#7 at ccccccc: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var needs []string
			if tc.needs != "" {
				needs = append(needs, tc.needs)
			}
			r, w, other := cycle2InLine(t, needs...)
			r.yourPush()
			q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
			if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, tc.ends) {
				t.Fatalf("magnum fix: %s %q, want it to start %q", q.State, q.Result, tc.ends)
			}
			if evs := r.eventsWith(tc.kind, moved); len(evs) != 1 {
				t.Fatalf("%s %+v, want the loop's end in F2's words", tc.kind, r.events(0, tc.kind))
			}
			a := r.reqs.attentions(t)
			switch {
			case tc.needs == "" && len(a) != 0:
				t.Fatalf("the quiet end raised %+v", a)
			case tc.needs != "" && (len(a) != 1 || a[0].Cause != causeNeedsYou || !strings.Contains(a[0].Why, moved) ||
				!strings.Contains(a[0].Why, "#discussion_r2101")):
				t.Fatalf("attention requests %+v, want the end with the carried call", a)
			}
			if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 1 || got.Head != headC {
				t.Fatalf("after magnum fix: %s, cycle %d at %s; want a new loop's cycle 1 queued at %s", got.Phase, got.Cycle, got.Head, headC)
			}

			turns := len(r.rt.fixerTurns())
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: other}); q.State != registry.RequestDone { // the loop frees
				t.Fatalf("the stop of PR #8: %s %q", q.State, q.Result)
			}
			r.fixTick()
			var after []string
			for _, s := range r.rt.fixerTurns()[turns:] {
				after = append(after, fmt.Sprintf("cycle %d on %s", s.Cycle, s.Input.ReviewURL))
			}
			if len(after) != 1 || after[0] != "cycle 1 on https://github.com/example/shop/pull/7#pullrequestreview-3" {
				t.Fatalf("fixer turns after the loop freed %q, want cycle 1 on magnum's review of your push", after)
			}
			l := r.loop(w.ID)
			if len(l.Carried) != 0 || len(l.NeedsYou) != 0 || l.By != "magnum fix" {
				t.Fatalf("the new loop by %q carries %+v and needs %q, want `magnum fix`'s with no call carried", l.By, l.Carried, l.NeedsYou)
			}
			if over := l.Over != nil && strings.Contains(l.Over.Why, moved); over != (tc.needs != "") {
				t.Fatalf("the new loop starts over %+v, want over the end's attention only when it needs you", l.Over)
			}
		})
	}
}

// A loop whose end the registry does not take (a write that fails) stays
// in line, and the fix asked on it is refused with nothing queued: no new
// loop's cycle 1 over the old loop's record, which would carry its calls.
// Once the registry takes writes again, the same ask ends it and queues.
func TestMagnumFixOnANextCycleWhoseEndDoesNotLandQueuesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory.db")
	r, w, _ := cycle2InLineOf(t, newSettleRig(t, func(d *Deps) {
		d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock})
	}))
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	execSQL(t, db, `CREATE TRIGGER lose_ends BEFORE UPDATE ON pr_work WHEN OLD.phase = 'queued' AND NEW.phase IN ('idle', 'held')
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	r.yourPush()
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	const want = "the fix loop on example/shop#7 could not end before cycle 2 (the head moved to ccccccc after the re-review of bbbbbbb): " +
		"it is queued, cycle 2; nothing was queued; ask again"
	if q.State != registry.RequestFailed || q.Result != want {
		t.Fatalf("magnum fix: %s %q, want %q", q.State, q.Result, want)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 || got.Head != headB {
		t.Fatalf("after the refusal: %s, cycle %d at %s; want cycle 2 still in line at %s", got.Phase, got.Cycle, got.Head, headB)
	}
	execSQL(t, db, `DROP TRIGGER lose_ends`)
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, "ends before cycle 2") {
		t.Fatalf("magnum fix again: %s %q", q.State, q.Result)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 1 || got.Head != headC {
		t.Fatalf("after the second ask: %s, cycle %d at %s; want cycle 1 queued at %s", got.Phase, got.Cycle, got.Head, headC)
	}
}

// The dry run of `magnum fix` on that loop says the same, and changes
// nothing: cycle 2 stays in line at its head.
func TestTheFixPlanOnANextCycleInLineAfterYourPushSaysTheLoopEnds(t *testing.T) {
	r, w, _ := cycle2InLine(t)
	r.yourPush()
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR, DryRun: true})
	plan, ok := ParseFixPlan(q.Result)
	const want = "would end the fix loop on example/shop#7 before cycle 2 (the head moved to ccccccc after the re-review of bbbbbbb), and " +
		"would queue a fix of magnum's review https://github.com/example/shop/pull/7#pullrequestreview-3 on example/shop#7 at ccccccc " +
		"(cycle 1 of 3)"
	if q.State != registry.RequestDone || !ok || !strings.HasPrefix(plan.Text, want) {
		t.Fatalf("the dry run: %s %q, want a plan that says %q", q.State, q.Result, want)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 || got.Head != headB {
		t.Fatalf("after the dry run: %s, cycle %d at %s; want cycle 2 still in line at %s", got.Phase, got.Cycle, got.Head, headB)
	}
	if evs := r.events(0, "fix.ended"); len(evs) != 0 {
		t.Fatalf("the dry run ended the loop: %+v", evs)
	}
}

// A `magnum fix` on a next cycle in line at the head its re-review reviewed
// changes nothing of it (F2's rule does not apply: no push since), and one
// on a loop's first cycle in line still moves it to the newest head, as
// before: neither ends a loop.
func TestMagnumFixKeepsANextCycleAtItsHeadAndMovesAQueuedFirstCycle(t *testing.T) {
	t.Run("a next cycle at its head", func(t *testing.T) {
		r, w, _ := cycle2InLine(t)
		q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
		if q.State != registry.RequestDone || q.Result != "a fix of example/shop#7 was queued: it fixes the newest head, bbbbbbb" {
			t.Fatalf("magnum fix: %s %q", q.State, q.Result)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 || got.Head != headB {
			t.Fatalf("after magnum fix: %s, cycle %d at %s; want cycle 2 in line at %s", got.Phase, got.Cycle, got.Head, headB)
		}
		if evs := r.events(0, "fix.ended"); len(evs) != 0 {
			t.Fatalf("fix.ended %+v", evs)
		}
	})
	t.Run("a loop you stopped before its next cycle", func(t *testing.T) {
		r, w, _ := cycle2InLine(t)
		if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("the stop: %s %q", q.State, q.Result)
		}
		r.yourPush()
		q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
		if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "queued a fix of example/shop#7 at ccccccc: ") {
			t.Fatalf("magnum fix: %s %q, want a new loop queued, nothing ended", q.State, q.Result)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 1 || got.Head != headC {
			t.Fatalf("after magnum fix: %s, cycle %d at %s; want cycle 1 in line at %s", got.Phase, got.Cycle, got.Head, headC)
		}
		if evs := r.events(0, "fix.ended"); len(evs) != 0 {
			t.Fatalf("fix.ended %+v: a stopped loop ends no second time", evs)
		}
	})
	t.Run("a first cycle", func(t *testing.T) {
		r := newSettleRig(t)
		r.cfg.Factory.FixMaxActive = 1
		other := PRRef{Repo: "example/shop", Number: 8}
		pr := r.fixes.prs[shopPR]
		pr.URL = "https://github.com/example/shop/pull/8"
		r.fixes.prs[other] = pr
		r.fixerAtWork(r.fixes, other) // the one loop at work
		r.fixes.handOver(shopPR)
		r.tick() // the import of the handover
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("magnum fix at %s: %s %q", headA, q.State, q.Result)
		}
		r.magnumReviews(headB, [4]int{0, 1, 0, 0}) // your push, and magnum's review of it
		q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
		if q.State != registry.RequestDone || q.Result != "a fix of example/shop#7 was queued: it fixes the newest head, bbbbbbb" {
			t.Fatalf("magnum fix at %s: %s %q", headB, q.State, q.Result)
		}
		w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
		if err != nil || w.Phase != registry.PRWorkQueued || w.Cycle != 1 || w.Head != headB {
			t.Fatalf("after magnum fix: %+v, %v; want cycle 1 in line at %s", w, err, headB)
		}
		if evs := r.events(0, "fix.ended"); len(evs) != 0 {
			t.Fatalf("fix.ended %+v", evs)
		}
	})
}
