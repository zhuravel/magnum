package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A fix request on the fix lane queues the PR's fix (the port of the
// engine's TestAFixRequestStartsTheJobAndHoldsThePR, the start now the
// lane's at its next tick): a serial queue per PR, where a fix asked while
// one is queued moves it to the newest head, and a fix asked while its
// loop is at work is refused until it ends. Its dry run answers the plan.
func TestAFixRequestQueuesItsPRAndTheNewestHeadWins(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick() // the import of its handover
	q := h.ask(ReqFix, FixPayload{PRRef: shopPR, DryRun: true})
	plan, ok := ParseFixPlan(q.Result)
	if q.State != registry.RequestDone || !ok || plan.Asked.Head != headA || !strings.Contains(plan.Text, "would queue a fix of magnum's review") {
		t.Fatalf("the dry run: %s %q", q.State, q.Result)
	}
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, "queued a fix of example/shop#7 at aaaaaaa") {
		t.Fatalf("the fix: %s %q", q.State, q.Result)
	}
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if w.Phase != registry.PRWorkQueued || w.Head != headA || w.Cycle != 1 || w.Cap != 3 || !w.WorkedAt.IsZero() {
		t.Fatalf("the queued fix: %s at %s, cycle %d of %d, worked %v", w.Phase, w.Head, w.Cycle, w.Cap, w.WorkedAt)
	}
	pr := fixes.prs[shopPR]
	pr.Head = headB
	fixes.prs[shopPR] = pr
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, "fixes the newest head, bbbbbbb") {
		t.Fatalf("a second fix while queued: %s %q", q.State, q.Result)
	}
	if w := h.work(w.ID); w.Phase != registry.PRWorkQueued || w.Head != headB {
		t.Fatalf("after the second fix: %s at %s, want queued at the newest head", w.Phase, w.Head)
	}
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers for one queued fix", n)
	}
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || !strings.Contains(q.Result, "a fix loop is at work on") {
		t.Fatalf("a fix while its loop is at work: %s %q", q.State, q.Result)
	}
}

// A fix is refused, with why and nothing queued, for a PR the factory does
// not fix (no owner row, returning), one whose records are not imported
// yet, one you took out of the factory's fixes, one magnum's registry has
// closed or never reviewed, and one whose last review found nothing (the
// port of the engine's TestFixRefusals, the refusals of the start the
// lane has).
func TestFixRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(h *harness, f *fakeMagnumFixes)
		want string
	}{
		{"magnum's", func(*harness, *fakeMagnumFixes) {}, "magnum fixes example/shop#7: hand it over first"},
		{"returning", func(_ *harness, f *fakeMagnumFixes) {
			f.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt, Flipped: flipAt}
		}, "is returning to magnum"},
		{"not imported", func(_ *harness, f *fakeMagnumFixes) { f.handOver(shopPR) }, "not imported yet"},
		{"fix off", func(h *harness, f *fakeMagnumFixes) {
			f.handOver(shopPR)
			f.imports[shopPR] = FixImport{Off: &fixwork.FixOff{Since: flipAt, By: "magnum fix --off"}}
			h.tick()
		}, "somebody (the record does not say who) took example/shop#7 out of the factory's fixes (since "},
		{"closed", func(h *harness, f *fakeMagnumFixes) {
			f.handOver(shopPR)
			h.tick()
			pr := f.prs[shopPR]
			pr.Open = false
			f.prs[shopPR] = pr
		}, "is not open"},
		{"no review", func(h *harness, f *fakeMagnumFixes) {
			f.handOver(shopPR)
			h.tick()
			pr := f.prs[shopPR]
			pr.HasReview = false
			f.prs[shopPR] = pr
		}, "has posted no review"},
		{"nothing to fix", func(h *harness, f *fakeMagnumFixes) {
			f.handOver(shopPR)
			h.tick()
			pr := f.prs[shopPR]
			pr.Review = store.ReviewSummary{SHA: headA, Event: "APPROVE"}
			f.prs[shopPR] = pr
		}, "the review on aaaaaaa found nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			tc.set(h, fixes)
			q := h.ask(ReqFix, FixPayload{PRRef: shopPR})
			if q.State != registry.RequestFailed || !strings.Contains(q.Result, tc.want) {
				t.Fatalf("%s %q, want a refusal with %q", q.State, q.Result, tc.want)
			}
			if w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number); err == nil && w.Phase != registry.PRWorkIdle {
				t.Fatalf("the refused fix left its work %s", w.Phase)
			}
		})
	}
}

// --off takes the PR out of the factory's fixes and --on puts it back (the
// port of the engine's TestFixOffAndOnToggleTheFlag): the opt-out is the
// PR work's, a queued fix goes back to idle, and neither starts a loop.
func TestFixOffAndOnToggleTheFlag(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.tick()
	h.ask(ReqFix, FixPayload{PRRef: shopPR})
	if q := h.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, Surface: "cli"}); q.State != registry.RequestDone ||
		!strings.Contains(q.Result, "no longer fixes") {
		t.Fatalf("off: %s %q", q.State, q.Result)
	}
	w, _ := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if w.FixOff == nil || w.FixOff.By != "magnum fix --off (cli)" || w.Phase != registry.PRWorkIdle {
		t.Fatalf("after off: %+v, %s", w.FixOff, w.Phase)
	}
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed {
		t.Fatalf("a fix with the PR off: %s %q", q.State, q.Result)
	}
	if q := h.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, "fixes example/shop#7 again") {
		t.Fatalf("on: %s %q", q.State, q.Result)
	}
	if w := h.work(w.ID); w.FixOff != nil || w.Phase != registry.PRWorkIdle {
		t.Fatalf("after on: %+v, %s; want no opt-out and no loop", w.FixOff, w.Phase)
	}
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixers started by the switches", n)
	}
}

// A stop ends a fix loop (the factory's fix_stop, in place of the engine's
// magnum abort in TestAbortEndsAFix): its fixer parked, its checkout let
// go, its lease released and its work back to idle, with fix.stopped; a
// stop with no loop says so.
func TestAStopEndsAFixLoop(t *testing.T) {
	h, fixes := fixHarness(t)
	w, _ := h.fixerAtWork(fixes, shopPR)
	q := h.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "stopped the fix loop on example/shop#7") {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	got := h.work(w.ID)
	if got.Phase != registry.PRWorkIdle || got.LeaseHolder != "" {
		t.Fatalf("after the stop: %s, lease %q", got.Phase, got.LeaseHolder)
	}
	if parks := h.rt.fixer.parks; len(parks) != 1 || parks[0] != w.ID {
		t.Fatalf("parks %v, want the fixer of %d", parks, w.ID)
	}
	if rel := h.copies.fix.released; len(rel) != 1 || rel[0] != w.ID {
		t.Fatalf("released %v, want the checkout of %d", rel, w.ID)
	}
	if evs := h.eventsWith("fix.stopped", "you stopped its fix loop (fixing, cycle 1)"); len(evs) != 1 {
		t.Fatalf("fix.stopped %+v", h.events(0, "fix.stopped"))
	}
	h.clock.Add(time.Minute)
	if q := h.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, "no fix loop runs") {
		t.Fatalf("a stop with no loop: %s %q", q.State, q.Result)
	}
}
