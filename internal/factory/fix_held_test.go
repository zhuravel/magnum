package factory

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's fix_held_test (DECISIONS "The factory's held
// fixes start, and the fix data's readers split at the flip"): the
// factory's held fix is its queued pr_work row, which startFix waits out in
// line, with no lease, through a drain, its fixer's pause and its poll
// identity's GitHub budget, and which starts only at the head it was asked
// at.

// heldFixDuringADrain has a fix of the shop PR asked (ReqFix) while the
// factory drains for `magnum factory install --drain`, and checks the
// answer: the fix is queued, not refused, and says what it waits for, and
// nothing starts meanwhile (no lease, no claim, no fixer, fix.waits naming
// the drain once); a second ask during the drain keeps it in line at the
// newest head.
func heldFixDuringADrain(t *testing.T, r *settleRig) registry.PRWork {
	t.Helper()
	r.fixes.handOver(shopPR)
	r.tick() // the import of the handover
	r.e.drainerAlive = func(Drain) bool { return true }
	r.installDrain(4242)
	r.tick()
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	const want = "queued a fix of example/shop#7 at aaaaaaa: it starts after the drain (the factory daemon is restarting), if the PR is " +
		"still at aaaaaaa"
	if q.State != registry.RequestDone || q.Result != want {
		t.Fatalf("magnum fix during the drain: %s %q, want %q", q.State, q.Result, want)
	}
	if again := r.ask(ReqFix, FixPayload{PRRef: shopPR}); again.State != registry.RequestDone ||
		!strings.Contains(again.Result, "it fixes the newest head, aaaaaaa") {
		t.Fatalf("a second magnum fix during the drain: %s %q", again.State, again.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" || len(r.rt.fixerStarts()) != 0 ||
		r.copies.fixClaims() != 0 {
		t.Fatalf("during the drain: phase %s, lease %q, %d fixers, %d claims; want queued with nothing taken", got.Phase, got.LeaseHolder,
			len(r.rt.fixerStarts()), r.copies.fixClaims())
	}
	if evs := r.eventsWith("fix.waits", "the factory daemon is restarting"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the drain named once", r.events(0, "fix.waits"))
	}
	return r.work(w.ID)
}

// restartAfterTheDrain is the restart `magnum factory install --drain`
// waited for: a new engine over the same registry, which ends the drain.
func (r *settleRig) restartAfterTheDrain() {
	r.t.Helper()
	r.restart()
	r.e.endDrainAtStart(r.ctx)
}

// A fix asked during the factory's drain for a restart is queued, not
// refused (the engine held it: from 2026-10-14 on its refusal cost fixes
// days), and after the restart, or once the drain is lifted without one,
// it starts cycle 1 on the review that still stands at the head it was
// asked at, with nothing dropped.
func TestAFixAskedDuringADrainStartsAfterTheRestartWhenTheReviewStands(t *testing.T) {
	for _, end := range []string{"restart", "lifted"} {
		t.Run(end, func(t *testing.T) {
			r := newSettleRig(t)
			w := heldFixDuringADrain(t, r)
			if end == "restart" {
				r.restartAfterTheDrain()
			} else if err := LiftDrain(r.layout, r.e.heldDrain()); err != nil { // install's command ended without a restart
				t.Fatal(err)
			}
			r.fixTick()
			starts := r.rt.fixerStarts()
			if len(starts) != 1 || starts[0].Work != w.ID || starts[0].Input.ReviewURL != r.fixes.prs[shopPR].Review.URL {
				t.Fatalf("fixer starts after the drain %+v, want one on magnum's review at %s", starts, headA)
			}
			if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || got.Cycle != 1 || got.Head != headA {
				t.Fatalf("the fix after the drain: %s, cycle %d at %s; want cycle 1 at work on %s", got.Phase, got.Cycle, got.Head, headA)
			}
			if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
				t.Errorf("fix.dropped recorded: %+v", evs)
			}
		})
	}
}

// A fix whose PR moved on while it waited in line (you pushed, so magnum's
// review no longer stands at the head it was asked at) is dropped when it
// would start, as the engine drops its held fix, whatever it waited for:
// after the restart that ends a drain, and behind fix_max_active once a
// loop frees (the brief check's J1: the factory's start took the PR's new
// head and fixed it against the review of the old one). fix.dropped names
// both heads, an alert says it (the engine's toast), no fixer starts and
// nothing is leased or worked; the work goes back to idle.
func TestAFixAskedDuringADrainIsDroppedWhenTheHeadMoved(t *testing.T) {
	moved := func(r *settleRig) {
		r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB }) // a push while it waits; magnum's review stays at aaaaaaa
	}
	wantDropped := func(t *testing.T, r *settleRig, w registry.PRWork, starts int) {
		t.Helper()
		if n := len(r.rt.fixerStarts()); n != starts {
			t.Fatalf("%d fixer starts after the push, want %d", n, starts)
		}
		got := r.work(w.ID)
		if got.Phase != registry.PRWorkIdle || got.LeaseHolder != "" || !got.WorkedAt.IsZero() {
			t.Fatalf("the dropped fix: %s, lease %q, worked %v; want idle, no lease, never worked", got.Phase, got.LeaseHolder, got.WorkedAt)
		}
		const why = "the head moved to bbbbbbb since it was asked on aaaaaaa"
		if evs := r.eventsWith("fix.dropped", why); len(evs) != 1 {
			t.Fatalf("fix.dropped %+v, want one that says %q", r.events(0, "fix.dropped"), why)
		}
		if evs := r.eventsWith("alert", why); len(evs) != 1 {
			t.Fatalf("alerts %+v, want the drop said", r.events(0, "alert"))
		}
	}
	t.Run("the drain", func(t *testing.T) {
		r := newSettleRig(t)
		w := heldFixDuringADrain(t, r)
		moved(r)
		r.restartAfterTheDrain()
		r.fixTick()
		wantDropped(t, r, w, 0)
	})
	t.Run("fix_max_active", func(t *testing.T) {
		r := newSettleRig(t)
		r.cfg.Factory.FixMaxActive = 1
		other := PRRef{Repo: "example/shop", Number: 8}
		pr := r.fixes.prs[shopPR]
		pr.URL = "https://github.com/example/shop/pull/8"
		r.fixes.prs[other] = pr
		first, _ := r.fixerAtWork(r.fixes, other) // the one loop at work
		r.fixes.handOver(shopPR)
		w := r.queueFix(shopPR, headA)
		r.fixTick()
		if evs := r.eventsWith("fix.waits", "1 of [factory] fix_max_active = 1 are at work"); len(evs) != 1 {
			t.Fatalf("fix.waits %+v, want the fix in line behind the loop at work", r.events(0, "fix.waits"))
		}
		moved(r)
		if q := r.ask(ReqFixStop, FixStopPayload{PRRef: other}); q.State != registry.RequestDone { // the loop frees
			t.Fatalf("the stop of %d: %s %q", first.ID, q.State, q.Result)
		}
		r.fixTick()
		wantDropped(t, r, w, 1)
	})
}

// A loop's next cycle in line never fixes a review of another head than its
// own (F2 of T4b's review, the port of the engine's loopMovedOn; M2 of its
// fix round's brief check). The cycle the re-review queued at the fixer's
// push waits behind fix_max_active while your push moves the PR; once a
// loop frees, the loop ends before the cycle, whatever magnum's last review
// is of (none of your push yet, a clean one, one with work): your push gets
// magnum's own review, and `magnum fix` asks a new loop on it. With no calls
// the loop ends quietly in loopMovedOn's words (fix.ended), with the calls
// it carries it needs you with them, and a PR that merged meanwhile ends it
// as loopMovedOn's first case says. No fixer turn runs at the new head, and
// nothing is dropped as a first cycle is. A next cycle whose PR is still at
// its own head starts as before, on the re-review.
func TestANextCycleInLineEndsItsLoopOnceThePRMovedOffItsHead(t *testing.T) {
	const moved = "the fix loop ends before cycle 2: the head moved to ccccccc after the re-review of bbbbbbb"
	push := func(r *settleRig) { r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headC }) } // your push; magnum's review stays at headB
	for _, tc := range []struct {
		name, needs string             // needs: cycle 1's Needs you entry, which the loop carries
		meanwhile   func(r *settleRig) // while cycle 2 waits in line
		kind, words string             // the loop's end; no kind: cycle 2 starts
	}{
		{name: "no review of your push yet", meanwhile: push, kind: "fix.ended", words: moved},
		{name: "a clean review of your push", meanwhile: func(r *settleRig) { r.magnumReviews(headC, [4]int{}) }, kind: "fix.ended", words: moved},
		{name: "a review of your push with work", meanwhile: func(r *settleRig) { r.magnumReviews(headC, [4]int{0, 1, 0, 0}) }, kind: "fix.ended",
			words: moved},
		{name: "the calls left", needs: "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change", meanwhile: push,
			kind: "fix.needs_you", words: moved + "; "},
		{name: "the PR merged", meanwhile: func(r *settleRig) {
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Open, pr.State = false, store.GHMerged })
		}, kind: "fix.ended", words: "the fix loop ends before cycle 2: the PR is merged on GitHub"},
		{name: "at its own head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.cfg.Factory.FixMaxActive = 1
			other := PRRef{Repo: "example/shop", Number: 8}
			pr := r.fixes.prs[shopPR]
			pr.URL = "https://github.com/example/shop/pull/8"
			r.fixes.prs[other] = pr
			var needs []string
			if tc.needs != "" {
				needs = append(needs, tc.needs)
			}
			w, _ := r.pushedTurn(needs...)
			ref := r.inReview(w)
			first, _ := r.fixerAtWork(r.fixes, other) // the one loop at work, started while the shop's loop is in review
			r.magnumReviews(headB, [4]int{0, 1, 0, 0})
			r.fixes.endReReview(ref, "posted", "")
			r.clock.Add(r.e.fixAnswerWait())
			r.fixTick()
			r.fixTick()
			if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 || got.Head != headB {
				t.Fatalf("after the re-review: %s, cycle %d at %s; want cycle 2 queued at %s", got.Phase, got.Cycle, got.Head, headB)
			}
			if evs := r.eventsWith("fix.waits", "1 of [factory] fix_max_active = 1 are at work"); len(evs) == 0 {
				t.Fatalf("fix.waits %+v, want the next cycle in line behind the loop at work", r.events(0, "fix.waits"))
			}
			if tc.meanwhile != nil {
				tc.meanwhile(r)
			}
			turns := len(r.rt.fixerTurns())
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: other}); q.State != registry.RequestDone { // the loop frees
				t.Fatalf("the stop of %d: %s %q", first.ID, q.State, q.Result)
			}
			r.fixTick()
			if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
				t.Fatalf("fix.dropped %+v: a next cycle is not the first cycle's drop", evs)
			}
			got := r.work(w.ID)
			var after []string // the turns since the loop freed: their cycle and review
			for _, s := range r.rt.fixerTurns()[turns:] {
				after = append(after, fmt.Sprintf("cycle %d on %s", s.Cycle, s.Input.ReviewURL))
			}
			if tc.kind == "" {
				if got.Phase != registry.PRWorkFixing || got.Cycle != 2 || got.Head != headB ||
					len(after) != 1 || after[0] != "cycle 2 on https://github.com/example/shop/pull/7#pullrequestreview-2" {
					t.Fatalf("the next cycle at its own head: %s, cycle %d at %s, turns %q; want cycle 2 at work on the re-review of %s", got.Phase,
						got.Cycle, got.Head, after, headB)
				}
				return
			}
			if len(after) != 0 {
				t.Fatalf("fixer turns after the PR moved %q, want none", after)
			}
			if got.Phase == registry.PRWorkFixing || got.Phase == registry.PRWorkQueued || got.LeaseHolder != "" {
				t.Fatalf("the loop after the PR moved: %s, lease %q; want it ended", got.Phase, got.LeaseHolder)
			}
			if evs := r.eventsWith(tc.kind, tc.words); len(evs) != 1 {
				t.Fatalf("%s %+v, want the loop's end that says %q", tc.kind, r.events(0, tc.kind), tc.words)
			}
			a := r.reqs.attentions(t)
			switch {
			case tc.needs == "" && len(a) != 0:
				t.Fatalf("the quiet end raised %+v", a)
			case tc.needs != "" && (len(a) != 1 || !strings.Contains(a[0].Why, moved) || !strings.Contains(a[0].Why, "#discussion_r2101")):
				t.Fatalf("attention requests %+v, want the end with the carried call", a)
			}
		})
	}
}

// The factory's stop of a queued fix (ReqFixStop, the engine's `magnum
// abort` of a held fix) takes it back: nothing starts after the restart.
func TestAbortDropsAFixHeldForTheRestart(t *testing.T) {
	r := newSettleRig(t)
	w := heldFixDuringADrain(t, r)
	q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || q.Result != "stopped the fix loop on example/shop#7: the fix queued during a drain is dropped" {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the stopped fix is %s, want idle", got.Phase)
	}
	r.restartAfterTheDrain()
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixers after the restart, want none", n)
	}
}

// pauseClaude pauses the fixer's kind, claude, for its usage limit.
func (r *settleRig) pauseClaude() {
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
}

// On 2026-10-19 talkable#12054's fix, asked during a drain, was dropped
// after the restart because the fixer's kind was paused, and the operator
// had to ask again by hand. A fix asked during a drain whose fixer's kind
// is paused at the restart waits out the pause in line: no fixer, no lease
// and no fix.dropped, fix.waits naming the pause once, and the tick after
// the pause ends starts it. One whose PR moved on meanwhile is dropped, as
// a drain's is.
func TestAFixHeldThroughADrainWaitsOutTheFixersPause(t *testing.T) {
	for _, push := range []bool{false, true} {
		t.Run(map[bool]string{false: "the pause ends", true: "the head moved"}[push], func(t *testing.T) {
			r := newSettleRig(t)
			w := heldFixDuringADrain(t, r)
			r.pauseClaude()
			r.restartAfterTheDrain() // the restart, with the fixer's kind still paused
			r.fixTick()
			r.fixTick()
			if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" || len(r.rt.fixerStarts()) != 0 {
				t.Fatalf("while claude is paused: phase %s, lease %q, %d fixers; want queued with nothing taken", got.Phase, got.LeaseHolder,
					len(r.rt.fixerStarts()))
			}
			if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
				t.Fatalf("the fix was dropped for the pause: %+v", evs)
			}
			if evs := r.eventsWith("fix.waits", "waits out its fixer's pause: usage: claude limit until 16:00"); len(evs) != 1 {
				t.Fatalf("fix.waits %+v, want the pause named once", r.events(0, "fix.waits"))
			}
			if push {
				r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB }) // a push during the pause
			}
			r.rt.setPaused("claude", nil) // the pause ends
			r.clock.Add(time.Minute)
			r.fixTick()
			if push {
				if n := len(r.rt.fixerStarts()); n != 0 {
					t.Fatalf("%d fixers after the push, want none", n)
				}
				if evs := r.eventsWith("fix.dropped", "the head moved to bbbbbbb since it was asked on aaaaaaa"); len(evs) != 1 {
					t.Fatalf("fix.dropped %+v, want the drop naming both heads", r.events(0, "fix.dropped"))
				}
				if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
					t.Fatalf("the dropped fix is %s, want idle", got)
				}
				return
			}
			if starts := r.rt.fixerStarts(); len(starts) != 1 || starts[0].Work != w.ID {
				t.Fatalf("fixer starts after the pause %+v, want one", starts)
			}
			if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
				t.Errorf("fix.dropped recorded: %+v", evs)
			}
		})
	}
}

// lowBudget makes magnum's record of the shop PR's poll identity's GitHub
// budget below the floor, at remaining points, until until.
func (r *settleRig) lowBudget(remaining int, until time.Time) {
	r.t.Helper()
	r.cfg.GitHub.BudgetFloor = 500
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	r.fixes.lows["talkable-app"] = engine.GitHubLow{Since: r.clock.Now(), Remaining: remaining, Limit: 5000, Floor: 500, Until: until}
}

// A fix the GitHub budget holds whose fixer's kind is paused when the
// budget recovers waits for the pause instead of being dropped, and one the
// pause holds whose budget is low when the pause ends waits for the budget:
// no fix in line is dropped for a hold the factory can wait out, and it
// starts once nothing holds it.
func TestAHeldFixPassesFromTheBudgetToThePauseAndBack(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.tick()
	r.lowBudget(300, r.clock.Now().Add(30*time.Minute))
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it starts once the GitHub budget recovers (github budget: talkable-app at 300 points") {
		t.Fatalf("magnum fix below the floor: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.pauseClaude()

	r.clock.Add(31 * time.Minute) // the budget recovers; claude is still paused
	r.fixTick()
	if evs := r.eventsWith("fix.waits", "waits out its fixer's pause"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the pause named once the budget recovered", r.events(0, "fix.waits"))
	}
	r.lowBudget(200, r.clock.Now().Add(time.Hour))

	r.rt.setPaused("claude", nil) // the pause ends; the budget is low again
	r.clock.Add(30 * time.Minute)
	r.fixTick()
	if evs := r.eventsWith("fix.waits", "talkable-app at 200 points"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the budget named once the pause ended", r.events(0, "fix.waits"))
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" || len(r.rt.fixerStarts()) != 0 {
		t.Fatalf("while held: phase %s, lease %q, %d fixers; want queued with nothing taken", got.Phase, got.LeaseHolder,
			len(r.rt.fixerStarts()))
	}

	r.clock.Add(31 * time.Minute)
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 1 || starts[0].Work != w.ID {
		t.Fatalf("fixer starts once nothing holds it %+v, want one", starts)
	}
	if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
		t.Errorf("fix.dropped recorded: %+v", evs)
	}
}

// The factory's stop of a queued fix (the engine's `magnum abort` of a held
// fix) says what the fix waited for: the drain, the GitHub budget, the
// fixer's pause, a free loop under fix_max_active or a hold of the
// factory's that is not a drain, in its answer and in fix.stopped; the
// ask said it in its own words (P3-3 of T4a.3b's review: the last two had
// no row).
func TestAbortingAFixTheBudgetHeldSaysSo(t *testing.T) {
	askWaits := func(t *testing.T, r *settleRig, want string) {
		t.Helper()
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, want) {
			t.Fatalf("magnum fix: %s %q, want it to say %q", q.State, q.Result, want)
		}
	}
	for _, c := range []struct {
		name, note string
		hold       func(t *testing.T, r *settleRig)
	}{
		{"drain", "the fix queued during a drain is dropped", func(t *testing.T, r *settleRig) {
			t.Helper()
			heldFixDuringADrain(t, r)
		}},
		{"budget", "the fix queued while the GitHub budget was low is dropped", func(t *testing.T, r *settleRig) {
			t.Helper()
			r.fixes.handOver(shopPR)
			r.tick()
			r.lowBudget(300, r.clock.Now().Add(30*time.Minute))
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("magnum fix below the floor: %s %q", q.State, q.Result)
			}
			r.fixTick()
		}},
		{"pause", "the fix queued while claude was paused is dropped", func(t *testing.T, r *settleRig) {
			t.Helper()
			heldFixDuringADrain(t, r)
			r.pauseClaude()
			r.restartAfterTheDrain()
			r.fixTick()
		}},
		{"a free loop", "the fix queued while it waited for a free loop is dropped", func(t *testing.T, r *settleRig) {
			t.Helper()
			r.cfg.Factory.FixMaxActive = 1
			other := PRRef{Repo: "example/shop", Number: 8}
			pr := r.fixes.prs[shopPR]
			pr.URL = "https://github.com/example/shop/pull/8"
			r.fixes.prs[other] = pr
			r.fixerAtWork(r.fixes, other) // the one loop at work
			r.fixes.handOver(shopPR)
			r.tick()
			askWaits(t, r, "it starts when one of 1 fix loops is free (1 of [factory] fix_max_active = 1 are at work), if the PR is still at aaaaaaa")
			r.fixTick()
		}},
		{"a hold of the factory's", "the fix queued while the factory was held is dropped", func(t *testing.T, r *settleRig) {
			t.Helper()
			r.fixes.handOver(shopPR)
			r.tick()
			r.e.holds[HoldDisk] = &Hold{Kind: HoldDisk, Reason: "the disk has 2 GB free", Since: r.clock.Now()}
			askWaits(t, r, "it starts once the factory's hold ends ("+HoldDisk+": the disk has 2 GB free), if the PR is still at aaaaaaa")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSettleRig(t)
			c.hold(t, r)
			w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil || w.Phase != registry.PRWorkQueued {
				t.Fatalf("no queued fix to stop: %+v, %v", w, err)
			}
			q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
			if want := "stopped the fix loop on example/shop#7: " + c.note; q.State != registry.RequestDone || q.Result != want {
				t.Errorf("the stop: %s %q, want %q", q.State, q.Result, want)
			}
			if evs := r.eventsWith("fix.stopped", fmt.Sprintf("you stopped its fix loop (%s, cycle 1): %s", registry.PRWorkQueued, c.note)); len(evs) != 1 {
				t.Errorf("fix.stopped %+v, want one naming the hold", r.events(0, "fix.stopped"))
			}
			if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
				t.Errorf("the stopped fix is %s, want idle", got)
			}
		})
	}
}
