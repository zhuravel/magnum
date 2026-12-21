package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// `magnum fix --off` during a loop ends it at its next cycle boundary: the
// cycle at work finishes, and its re-review starts no next cycle
// (fixwork.FixOff.EndsLoop: an opt-out made after the loop started).

// --off during cycle 2 of 5 lets that cycle's re-review run, then ends the
// loop where cycle 3 would start, quietly (fix.ended), saying why and what
// the re-review left in the cap's form; the answer to --off says so.
func TestFixOffDuringAnEngineLoopEndsItAtItsCycleBoundary(t *testing.T) {
	h, git := fixHarness(t, func(h *harness) { h.cfg.Pipeline.FixCycles = 5 })
	pr := loopToReReview(t, h, git, findings(map[string]int{"P2": 1}, "CHANGES_REQUESTED"), fixPushed2)
	reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"}) // re-review 1: cycle 2 runs and pushes
	if st, ok := h.fixStateOf(2); !ok || st.Cycle != 2 || st.Phase != FixPhaseReviewing {
		t.Fatalf("fix state after cycle 2's push = %+v, %v", st, ok)
	}
	h.advance(time.Minute)
	off := h.fix(FixPayload{Off: true})
	h.handle()
	want := "fix is off for PR #2: autofix leaves it to you; `magnum fix --on` lifts it; the fix loop at work (cycle 2 of 5) " +
		"ends after its current cycle's re-review"
	if res := h.wantDone(off); res != want {
		t.Errorf("--off answer = %q, want %q", res, want)
	}
	reqPoll(h, prSpec{n: 2, head: fixPushed2, author: "zhuravel"}) // re-review 2: a P2, where cycle 3 would start
	runs := h.fixRuns(pr.ID)
	if len(runs) != 2 {
		t.Fatalf("fix runs = %d, want cycles 1 and 2 and no cycle 3", len(runs))
	}
	words := "the fix loop ends after 2 fix cycles: you took the PR out of autofix (`magnum fix --off`); 1 finding left: " +
		deref(runs[1].ReportPath)
	if ev, ok := h.fixEvent("fix.ended"); !ok || ev.Message != words {
		t.Errorf("fix.ended = %+v, %v; want %q", ev, ok, words)
	}
	if _, ok := h.fixStateOf(2); ok {
		t.Error("the loop goes on after the boundary")
	}
	h.wantState(2, store.PRReviewed)
	h.flush()
	h.wantToasts("needs attention", 0)
}

// A loop you asked for while the PR was already off ("this requested loop
// runs anyway") keeps its cycles: the opt-out came before it (the rule the
// factory's loop reads too), so its re-review's P2 starts the next cycle.
func TestAnEngineLoopAskedForWhileThePRWasOffKeepsItsCycles(t *testing.T) {
	h, git := fixHarness(t)
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 2})
	pushingFixer(h, git, fixPushed, fixPushed2)
	off := h.fix(FixPayload{Off: true})
	h.handle()
	h.wantDone(off)
	h.advance(time.Minute)
	id := h.fix(FixPayload{})
	h.handle()
	if res := h.wantDone(id); !strings.Contains(res, "fix is off for this PR: this requested loop runs anyway") {
		t.Fatalf("answer = %q", res)
	}
	reviewWith(h, findings(map[string]int{"P2": 1}, "CHANGES_REQUESTED"))
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"})
	if n := len(h.fixRuns(pr.ID)); n != 2 {
		t.Fatalf("fix runs = %d, want the next cycle's too", n)
	}
	if st, ok := h.fixStateOf(2); !ok || st.Cycle != 2 {
		t.Fatalf("fix state = %+v, %v; want cycle 2", st, ok)
	}
}
