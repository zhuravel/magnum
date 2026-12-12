package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// The day's cap of loops (autofix_max_loops) and the look's start on a
// conflict with the base alone (fixwork.FreeConflict), the engine's half:
// the merge alone starts past the cap and counts none of the day's starts,
// once a head.

// conflictLook is openHarness with PR #2 reviewed clean and conflicting
// with master, a fixer that pushes nothing (it gives the merge up), and the
// day's starts in its ledger.
func conflictLook(t *testing.T, starts int, mods ...func(*harness)) *harness {
	t.Helper()
	h, git := openHarness(t, findings(map[string]int{}, "COMMENTED"), mods...)
	git.conflict("app/models/offer.rb")
	fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", "0 threads", "none") })
	h.tick() // reviewed clean
	l := h.ledgerOf(2)
	l.Starts = nil
	for i := range starts {
		l.Starts = append(l.Starts, h.clock.Now().Add(-time.Duration(i+1)*time.Hour))
	}
	seen(t, h, l)
	return h
}

// Three loops started on the PR today and its head conflicts with master:
// the look starts the loop of the merge alone, which counts no start of
// the day and records the head. The fixer gives the merge up (it pushes
// nothing): the loop's end hands the conflict, which the look raises as
// needing you, and no second loop starts at the head. Mutants: the cap
// without the exception; the free start counted in the ledger's Starts.
func TestTheEnginesConflictAloneStartsPastTheDaysCapAndCountsNoStart(t *testing.T) {
	h := conflictLook(t, 3)
	h.pastSettle()
	h.tick()
	if n := len(h.fixRuns(h.pr(2).ID)); n != 1 {
		v, _ := h.openOf(2)
		t.Fatalf("fix runs = %d (verdict %s %q), want the loop of the merge alone past the day's cap", n, v.Verdict, v.Why)
	}
	if l := h.ledgerOf(2); len(l.Starts) != 3 || l.ConflictLoop != fixHead {
		t.Errorf("starts %v, conflict loop %q; want the day's three alone and the free loop's head", l.Starts, l.ConflictLoop)
	}
	for range 3 {
		h.advance(40 * time.Minute)
		h.tick()
	}
	if n := len(h.fixRuns(h.pr(2).ID)); n != 1 {
		t.Errorf("fix runs = %d, want no second loop on the conflict at the same head", n)
	}
	if v := h.wantOpen(OpenNeedsYou, "needs your attention (fix)"); !slices.ContainsFunc(v.Needs, func(n OpenNeed) bool { return n.Reason == fixwork.ReasonConflict }) {
		t.Errorf("needs %+v, want the conflict the loop handed", v.Needs)
	}
}

// A free loop on the conflict whose claim found no slot (a round took the
// free one first) started no fixer: it gives its head back, and the next
// look starts the loop free again, past a cap of one loop a day used up.
// Mutant: the no-slot end that takes back only the day's starts, which
// leaves the head used and holds the next start as "1 loop today".
func TestAFreeConflictLoopThatFoundNoSlotStartsFreeAgain(t *testing.T) {
	h := conflictLook(t, 1, func(h *harness) { h.cfg.Pipeline.AutofixMaxLoops = 1 })
	handBack(h)
	h.sl.reserveErr = fmt.Errorf("slots: reserve for PR #2 in talkable/talkable: %w", slots.ErrNoFreeSlot) // a round takes it first
	h.pastSettle()
	h.tick()
	if ev, ok := h.fixEvent("fix.ended"); !ok || !strings.Contains(ev.Message, "no free talkable/talkable slot") {
		t.Fatalf("fix.ended = %q, %v; want the loop ended for want of a slot", ev.Message, ok)
	}
	h.sl.reserveErr = nil
	h.tick()
	if n := len(h.fixRuns(h.pr(2).ID)); n != 1 {
		v, _ := h.openOf(2)
		t.Fatalf("fix runs = %d (verdict %s %q), want the free loop started again", n, v.Verdict, v.Why)
	}
	if l := h.ledgerOf(2); len(l.Starts) != 1 || l.ConflictLoop != fixHead {
		t.Errorf("starts %v, conflict loop %q; want the day's one start and the free loop's head", l.Starts, l.ConflictLoop)
	}
}
