package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// stopped is the look rig's loop the look started, stopped by you
// (`magnum abort`'s fix_stop request) while its claim waited, as in the live
// case; then a checkout is free.
func (r *lookRig) stopped() {
	r.t.Helper()
	r.threads.set(7, r.colleagueThread(4322458360))
	r.busyClaims(true)
	r.fixTick()
	if n := r.autofixStarts(); n != 1 {
		r.t.Fatalf("%d starts, want the look's loop", n)
	}
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		r.t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	if evs := r.eventsWith("fix.stopped", "autofix starts no loop on aaaaaaa until the head moves"); len(evs) != 1 {
		r.t.Fatalf("fix.stopped %+v, want the hold said", r.events(0, "fix.stopped"))
	}
	r.busyClaims(false)
}

// reviewedNow has magnum post a review of the shop PR's head now, after any
// stop of yours (its standing review's time).
func (r *lookRig) reviewedNow() {
	r.edit(shopPR, func(l *FixLook) {
		sum := *l.Stands
		sum.At = r.clock.Now()
		l.Stands = &sum
	})
}

// An operator's stop holds autofix off that head (the live case: `magnum
// abort` stopped the loop, and the look started it again 7 seconds later
// on the same review of the same head): no loop starts on it, the verdict
// says the hold and its end, and it raises no attention or alert.
func TestAnOperatorsStopKeepsAutofixOffThatHead(t *testing.T) {
	r := newLookRig(t)
	r.stopped()
	for range 3 {
		r.fixTick()
	}
	if n := r.autofixStarts(); n != 1 {
		t.Fatalf("%d starts after your stop, want none again", n)
	}
	r.wantOpen(fixwork.OpenWaits, "you stopped its fix loop at aaaaaaa: autofix starts none until the head moves, magnum reviews it again, or you ask for a fix")
	if evs := r.eventsWith("alert", "stopped"); len(evs) != 0 {
		t.Fatalf("alerts %+v for your stop, want none", evs)
	}
}

// The hold ends at a new head: magnum's review of it stands, and the look
// starts a loop there again.
func TestAnOperatorsStopEndsAtANewHead(t *testing.T) {
	r := newLookRig(t)
	r.stopped()
	r.fixes.mu.Lock()
	r.fixes.looks[shopPR] = r.lookPR(shopPR, headB)
	r.fixes.prs[shopPR] = r.fixes.looks[shopPR].fixPR()
	r.fixes.mu.Unlock()
	r.threads.set(7, r.colleagueThread(4322458361))
	r.fixTick()
	r.fixTick()
	if n := r.autofixStarts(); n != 2 {
		v, _ := r.verdictOf(shopPR)
		t.Fatalf("%d starts at the new head (verdict %s: %s), want a second", n, v.Verdict, v.Why)
	}
	if h := r.ledger().Stopped; h != nil {
		t.Fatalf("the hold %+v at the new head, want none", h)
	}
}

// Your own fix after the stop is never held (FS15): it starts at once, and
// the hold ends with it.
func TestAnOperatorsFixAfterAStopStartsTheLoop(t *testing.T) {
	r := newLookRig(t)
	r.stopped()
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); !strings.Contains(q.Result, "queued a fix") {
		t.Fatalf("your fix after the stop: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 1 {
		t.Fatalf("%d fixers, want your fix's turn at once", n)
	}
	if h := r.ledger().Stopped; h != nil {
		t.Fatalf("the hold %+v after your fix, want none", h)
	}
}

// The hold and the backoff are in the look's ledger, so a factory restart
// keeps both (FS12).
func TestAFactoryRestartKeepsTheHoldAndTheBackoff(t *testing.T) {
	t.Run("the hold", func(t *testing.T) {
		r := newLookRig(t)
		r.stopped()
		r.restart()
		r.fixTick()
		r.fixTick()
		if n := r.autofixStarts(); n != 1 {
			t.Fatalf("%d starts after a restart, want the stop's hold kept", n)
		}
	})
	t.Run("the backoff", func(t *testing.T) {
		r := newLookRig(t)
		r.threads.set(7, r.colleagueThread(4322458360))
		r.failingClaims(errDBRefused)
		r.fixTick()
		r.restart()
		r.fixTick()
		r.fixTick()
		if n := r.autofixStarts(); n != 1 {
			t.Fatalf("%d starts after a restart within the backoff, want the backoff kept", n)
		}
	})
}
