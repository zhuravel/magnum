package factory

import (
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// startWaitOf is why PR work id's loop record says it waits to start, and
// whether it has sent no turn yet.
func (h *harness) startWaitOf(id int64) (string, bool) {
	h.t.Helper()
	l, _, err := h.e.readLoop(h.work(id))
	if err != nil {
		h.t.Fatal(err)
	}
	return l.StartWait, l.Unstarted
}

// drainHeld has the harness's daemon hold the drain `magnum factory install
// --drain` asks for, its asker alive.
func (h *harness) drainHeld() {
	h.t.Helper()
	h.e.drainerAlive = func(Drain) bool { return true }
	h.installDrain(4242)
}

// A loop that has not sent its first turn, whose claim waits with no
// goroutine of it running, holds no agent: under the drain of `magnum
// factory install --drain` the daemon names it in its work record as a loop
// that waits on the drain (whatever wait its claim met last, the drain
// holds its next claim back), so install does not wait for it. With no
// drain held it names nothing. Its record says why it waits to start.
func TestAnUnstartedLoopWhoseClaimWaitsDoesNotHoldTheInstallDrain(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.copies.mu.Lock()
	h.copies.fix.claimErr = noCopy{what: "all 2 busy"}
	h.copies.mu.Unlock()
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	if why, unstarted := h.startWaitOf(w.ID); !unstarted || why != fixwork.StartWaitCheckout {
		t.Fatalf("the loop record says %q (unstarted %v), want it waits to start for its checkout", why, unstarted)
	}
	if rec := h.workRecord(); len(rec.DrainWaits) != 0 {
		t.Fatalf("with no drain held the record names %+v, want none", rec.DrainWaits)
	}
	h.drainHeld()
	h.tick()
	rec := h.workRecord()
	if len(rec.DrainWaits) != 1 || rec.DrainWaits[0].Work != w.ID || rec.DrainWaits[0].Phase != registry.PRWorkFixing ||
		rec.DrainWaits[0].What != startDrainWhat {
		t.Fatalf("under the drain the record names %+v, want the loop that waits to start, in phase fixing", rec.DrainWaits)
	}
}

// A loop that has not sent its first turn whose claim's goroutine runs is
// work a restart would cut (goClaim's beginWork): under the drain the record
// does not name it as a loop that waits on the drain, and install waits
// for it (FS8).
func TestAnUnstartedLoopWhoseClaimGoroutineRunsStillHoldsTheInstallDrain(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	block := make(chan struct{})
	h.copies.mu.Lock()
	h.copies.fix.block = block
	h.copies.mu.Unlock()
	w := h.queueFix(shopPR, headA)
	h.tick()
	if why, _ := h.startWaitOf(w.ID); why != fixwork.StartWaitPreparing {
		t.Fatalf("the loop record says %q, want it waits while its claim prepares the checkout", why)
	}
	h.drainHeld()
	h.tick()
	rec := h.workRecord()
	if len(rec.DrainWaits) != 0 {
		t.Fatalf("with its claim running the record names %+v as waiting on the drain, want none", rec.DrainWaits)
	}
	if n := len(whats(rec)); n == 0 {
		t.Fatalf("the record names no work, want the claim a restart would cut")
	}
	close(block)
	h.e.waitBackground()
}

// The look's verdict of a loop that has not sent its first turn says it
// waits to start, with why, never that it fixes: "starting, cycle 1 of 3:
// its checkout is not free yet" (the live case's open.json said "fixing,
// cycle 1 of 5" for 7 hours).
func TestTheLooksVerdictOfAnUnstartedLoopSaysItWaitsToStart(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.copies.mu.Lock()
	r.copies.fix.claimErr = noCopy{what: "all 2 busy"}
	r.copies.mu.Unlock()
	r.fixTick()
	r.fixTick()
	r.wantOpen(fixwork.OpenWaits, "starting, cycle 1 of 3: its checkout is not free yet")
}
