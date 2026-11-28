package factory

import (
	"errors"
	"strings"
	"testing"
	"time"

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

// A loop whose first claim finds a tool missing from the daemon's PATH
// while a read of the login shell's PATH is due again (the claim's wait for
// it: shell_path.go's toolPending) waits to start for that read, and says
// so through each try of its claim, a retry's run too (FX2 of fixstart's
// merge round): its record, whose reason `magnum factory status` prints
// (fixwork.StartingCycle, as fixJobState does), and its attention after the
// hour name the daemon's PATH, never its checkout. Mutant: the old class
// (claimWaitKind takes the wait for a copy's: its checkout is not free).
func TestALoopWhoseFirstClaimWaitsForTheShellsPATHSaysSo(t *testing.T) {
	missing := claimWithoutRedisCLI(t)
	r := newSettleRig(t, func(d *Deps) {
		d.ShellPATHPending = func() string { return "no PATH from zsh yet (1 try, the next at 23:24)" }
	})
	r.fixes.handOver(shopPR)
	r.copies.mu.Lock()
	r.copies.fix.claimErr = missing
	r.copies.mu.Unlock()
	w := r.queueFix(shopPR, headA)
	r.fixTick()
	const status = "starting, cycle 1: the daemon's PATH lacks a tool its claim runs; a read of the login shell's PATH is due"
	says := func(when string) {
		t.Helper()
		why, unstarted := r.startWaitOf(w.ID)
		if got := fixwork.StartingCycle(why, 1, 0); !unstarted || why != fixwork.StartWaitShellPATH || got != status {
			t.Fatalf("%s: the loop record says %q (unstarted %v), factory status %q; want %q", when, why, unstarted, got, status)
		}
	}
	says("its first claim's wait")
	for range 12 { // the claim's tries for an hour, a retry's run and its end each
		r.clock.Add(claimRetryMax)
		r.tick()
		says("a retry's run")
		r.e.waitBackground()
		r.tick()
		says("a retry's wait")
	}
	r.fixTick()
	a := startAttentions(t, r)
	if len(a) != 1 || !a[0].Raise || !strings.Contains(a[0].Why, "the fix loop has waited 1 hour to start (the daemon's PATH lacks a tool "+
		"its claim runs; a read of the login shell's PATH is due)") || strings.Contains(a[0].Why, "checkout") {
		t.Fatalf("attention requests %+v, want one raise naming the shell's PATH, never the checkout", a)
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts while redis-cli is on no PATH, want none", n)
	}
	// A hold of the factory's that keeps the next try back is the hold's
	// wait, though the claim's last wait was for the shell's PATH.
	r.drainHeld()
	r.clock.Add(claimRetryMax)
	r.tick()
	if why, _ := r.startWaitOf(w.ID); why != fixwork.StartWaitHold {
		t.Fatalf("under the drain the loop record says %q, want the factory's hold", why)
	}
}

// A claim whose goroutine ended before the loop reads why it waits (the
// next call takes its result) is still the claim the loop waits on, as
// while it runs: a first claim prepares the checkout, one that clones
// names its clone, and a retry after the wait for magnum's clone waits for
// the clone, whose start trouble names magnum's clone, never a checkout
// that is not free. Under load a retry's claim answered before
// claimWaitKind read it, and the loop said its checkout was not free (the
// flake of TestALoopWaitsToStartWhileMagnumClonesItsRepository). Mutant: a
// claim read as the loop's only while its goroutine runs (run.ended()).
func TestAClaimThatEndedBeforeTheLoopReadsItIsStillTheLoopsWait(t *testing.T) {
	// ended is the loop's claim of PR work id with its goroutine ended before
	// the loop reads why it waits, as under load: the wait's kind, and the
	// clone it names.
	ended := func(r *settleRig, id int64) (kind, clone string) {
		t.Helper()
		w := r.work(id)
		_, err := r.e.claimFix(r.ctx, w)
		if !errors.Is(err, ErrHeld) {
			t.Fatalf("claimFix = %v, want the wait of the claim it began", err)
		}
		r.e.waitBackground()
		return r.e.claimWaitKind(w, err), r.e.cloneWhat(w)
	}
	busy := noCopy{what: "all 2 busy"}
	t.Run("a first claim", func(t *testing.T) {
		r := newSettleRig(t)
		r.fixes.handOver(shopPR)
		r.failingClaimsWith(busy)
		w := r.queueFix(shopPR, headA)
		if kind, _ := ended(r, w.ID); kind != fixwork.StartWaitPreparing {
			t.Fatalf("the loop waits to start for %q, want its claim's preparing", kind)
		}
	})
	t.Run("a first claim that clones", func(t *testing.T) {
		r := newSettleRig(t)
		r.fixes.handOver(shopPR)
		r.failingClaimsWith(busy)
		r.copies.mu.Lock()
		r.copies.fix.cloning = cloningAt
		r.copies.mu.Unlock()
		w := r.queueFix(shopPR, headA)
		if kind, clone := ended(r, w.ID); kind != fixwork.StartWaitClone || clone != cloningAt {
			t.Fatalf("the loop waits to start for %q, naming %q: want the clone, %q", kind, clone, cloningAt)
		}
	})
	t.Run("a retry after magnum's clone", func(t *testing.T) {
		r := newSettleRig(t)
		r.fixes.handOver(shopPR)
		magnums := "no clone of example/shop yet: magnum clones it into /clones/shop now"
		r.failingClaimsWith(noCopy{what: magnums, clone: &cloneTarget{path: "/clones/shop"}})
		w := r.queueFix(shopPR, headA)
		r.fixTick() // the first claim, and its wait for magnum's clone
		if why, _ := r.startWaitOf(w.ID); why != fixwork.StartWaitClone {
			t.Fatalf("the loop waits to start for %q, want the clone", why)
		}
		r.clock.Add(time.Hour)
		kind, clone := ended(r, w.ID)
		if kind != fixwork.StartWaitClone || clone != magnums {
			t.Fatalf("the retry's loop waits to start for %q, naming %q: want magnum's clone", kind, clone)
		}
		r.e.startWait(r.ctx, r.work(w.ID), kind) // as startTurn says it
		want := "the fix loop has waited 1 hour to start (" + magnums + ")"
		if evs := r.eventsWith("fix.cannot_start", want); len(evs) != 1 {
			t.Fatalf("fix.cannot_start %+v, want one naming magnum's clone", r.events(0, "fix.cannot_start"))
		}
	})
}
