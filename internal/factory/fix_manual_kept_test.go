package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The guards of the attention a loop's end kept (fix_manual.go:
// keptAttention), each with its row (humanfix's second fix round, P3-1).

// While a fix you asked by hand over a kept attention waits in line (the
// work queued, the old loop's record still there until its turn goes out),
// the look does not take the old attention: its verdict says the fix is
// queued, never that the PR needs you for the attention the fix answers.
// Mutant: kept-phase-cut (keptAttention without its held-phase check).
func TestAFixInLineOverAKeptAttentionIsNotHeldByIt(t *testing.T) {
	r, w := keptAtAFailedRun(t)
	// the failed run left the colleague's thread unanswered, and `magnum
	// factory install --drain` holds the fix you ask in line
	r.threads.set(7, r.colleaguesMinor())
	r.drainHeld()
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || r.loop(w.ID).Attention == nil || r.loop(w.ID).Attention.Kept == "" {
		t.Fatalf("the work is %s, its loop's attention %+v: want the fix in line, the old record still there", got.Phase, r.loop(w.ID).Attention)
	}
	r.clock.Add(time.Minute)
	r.fixTick()
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || strings.HasPrefix(v.Why, fixwork.AttentionWhy("fix")) || !strings.HasPrefix(v.Why, fixwork.QueuedFixWords) {
		t.Fatalf("verdict %+v, %v: want the fix in line, not the old attention", v, ok)
	}
}

// A kept attention that is lifted is no attention of the look's, even in a
// record whose work is held for you again with it (a phase that came back
// to held without a new end): keptAttention takes one that stands alone.
// Mutant: kept-lifted-cut (keptAttention without its lifted check), which
// `magnum fix --done` alone cannot reach (TestDoneLiftsTheAttention…: its
// lift moves the work out of held first).
func TestALiftedKeptAttentionIsNoAttentionOfTheLooks(t *testing.T) {
	a := &loopAttention{Why: "the fixer of the loop on example/shop#7 failed (its run ended with no report)", Cause: causeFailed,
		Kept: headA, At: time.Now()}
	in := lookInput{w: registry.PRWork{Repo: shopPR.Repo, Number: shopPR.Number, Phase: registry.PRWorkHeld}, hasLoop: true,
		loop: fixLoop{Ended: causeFailed, Attention: a}}
	pr := store.PR{HeadSHA: headA}
	if got := keptAttention(in, pr); got != fixwork.AttentionMessage(a.Why) {
		t.Fatalf("a kept attention that stands: %q, want it", got)
	}
	a.Lifted = time.Now()
	if got := keptAttention(in, pr); got != "" {
		t.Errorf("a lifted kept attention: %q, want none", got)
	}
}
