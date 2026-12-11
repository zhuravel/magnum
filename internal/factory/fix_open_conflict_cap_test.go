package factory

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The day's cap of loops (autofix_max_loops) and the look's start on a
// conflict with the base alone (fixwork.FreeConflict): the base moved, not
// a fixer that goes round in circles, so the merge alone starts past the
// cap and counts none of the day's starts, once a head.

// conflictPastTheCap is a look rig whose shop PR conflicts with master at
// headA (magnum's review there found nothing), with the day's three loops
// started already, and the look's free loop on the conflict started.
func conflictPastTheCap(t *testing.T) *lookRig {
	t.Helper()
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.conflicts = []string{"app/models/offer.rb"}
	git.mu.Unlock()
	now := r.clock.Now()
	r.seedLedger(fixwork.Ledger{Starts: []time.Time{now.Add(-5 * time.Hour), now.Add(-3 * time.Hour), now.Add(-time.Hour)}})
	r.lookAndFetch() // the look fetches master off the loop, then checks the merge and queues the loop
	r.e.waitBackground()
	r.tick() // the claim taken, the fixer's turn
	r.wantAutofixLoop()
	return r
}

// Live case: a loop on a review thread pushed a head that conflicts with
// master (two PRs merged into it during the loop), and the look found the
// conflict, but three loops had started on the PR that day, so the day's
// cap held the merge as "3 loops today" for two more hours. A conflict
// alone starts its loop past the cap, the loop of the merge alone
// (ForMerge), and its first turn counts no start of the day: it records the
// head instead. Mutants: the cap without the exception; the free start
// counted in the ledger's Starts.
func TestTheLooksConflictAloneStartsPastTheDaysCapAndCountsNoStart(t *testing.T) {
	r := conflictPastTheCap(t)
	if l := r.ledger(); len(l.Starts) != 3 || l.ConflictLoop != headA {
		t.Errorf("ledger starts %v, conflict loop %q; want the day's three starts alone and the free loop's head %s", l.Starts, l.ConflictLoop, headA)
	}
	l, ok, err := r.e.readLoop(r.work(r.w.ID))
	if err != nil || !ok || l.ForMerge == nil || l.Free != headA || !l.Look {
		t.Errorf("the loop's record = %+v (%v, %v), want the look's loop of the merge alone, free at %s", l, ok, err, headA)
	}
}

// The free loop is one a head: one whose fixer's run failed (an end for a
// cause, which hands nothing) leaves the same conflict at the same head as
// work, and the next looks do not start a second loop on it past the cap:
// the day's cap holds it, as it holds any loop. Mutant: FreeConflict
// without its check of the head (ConflictLoop), which starts a loop at
// every look while the fixer fails.
func TestNoSecondFreeConflictLoopOnTheSameHead(t *testing.T) {
	r := conflictPastTheCap(t)
	_, run := r.turnOf(r.w.ID)
	r.rt.endFixer(run, store.RunFailed, "the fixer's process exited", false)
	r.fixTick()
	for range 4 {
		r.clock.Add(10 * time.Minute)
		r.e.waitBackground()
		r.fixTick()
	}
	if n := r.fixersOf(shopPR); n != 1 {
		v, _ := r.verdictOf(shopPR)
		t.Fatalf("%d fixers (verdict %s: %s), want no second free loop on the conflict at %s", n, v.Verdict, v.Why, headA)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "3 loops today: f starts another")
	if l := r.ledger(); len(l.Starts) != 3 {
		t.Errorf("ledger starts %v, want the day's three alone", l.Starts)
	}
}
