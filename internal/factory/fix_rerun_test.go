package factory

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/store"
)

// A fix cycle's local round that ends unavailable runs again once, on the
// same head with the fixer's commits, as the same round (fix_local.go:
// rerunLocal, offRerun; DECISIONS "The factory resolves people's
// reviews").

// A refused round 2 runs again without Codex (the mark written first, so
// the one check drops every Codex role and claude-judge judges), and its
// clean run sends the fixer to its push, whose re-review's request names
// the run again. Mutant: today's end (the refused round ends the loop).
func TestARefusedRoundTwoRunsAgainWithoutCodexAndTheLoopPushes(t *testing.T) {
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), refusedRound, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB) // round 1 blocks: the fixer fixes its finding
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC) // round 2 is refused
	r.fixTick()             // its run again
	calls := r.review.calls()
	if len(calls) != 3 || calls[2].HeadSHA != headC {
		t.Fatalf("local rounds %d (%+v), want round 2's run again on %s", len(calls), calls, headC[:7])
	}
	wantNoCodex(t, r.cfg, calls[2])
	if evs := r.eventsWith("fix.local_round", "round 2 of 2 of the fix's local review"); len(evs) != 2 {
		t.Errorf("fix.local_round %+v, want round 2 and its run again, each round 2 of 2", r.events(0, "fix.local_round"))
	}
	conts := r.continues()
	if len(conts) != 2 || !strings.Contains(conts[1], "found them clean (its round 2)") {
		t.Fatalf("the cycle's later turns %q, want the push after round 2's clean run again", conts)
	}
	r.pushTurn(w, headC)
	cs := r.workCycles(w.ID)
	if ask := r.reReviewAsk(); ask.LocalRound == nil || ask.LocalRound.Cycle != cs[len(cs)-1].ID || ask.LocalRound.SHA != headC {
		t.Fatalf("the re-review's request names local round %+v, want the run again (cycle %d)", ask.LocalRound, cs[len(cs)-1].ID)
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v: the refusal ended the loop", evs)
	}
}

// Round 1 refused, its run again blocks: that run is round 1 still, so the
// fixer gets its findings (round 1 of at most 2) and round 2 runs on its
// fix before the push. Mutant: the run again counted as a round (the cap
// at it).
func TestARerunCountsAsItsRound(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, blockingRound("P2", 42, store.VerdictNonBlocking), cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick() // the run again, which blocks
	conts := r.continues()
	if len(conts) != 1 || !strings.Contains(conts[0], "its round 1 of at most 2") {
		t.Fatalf("the cycle's later turns %q, want the held fix of round 1's run again", conts)
	}
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	calls := r.review.calls()
	if len(calls) != 3 || calls[2].HeadSHA != headC {
		t.Fatalf("local rounds %d (%+v), want round 2 on the fix, %s", len(calls), calls, headC[:7])
	}
	if conts := r.continues(); len(conts) != 2 || !strings.Contains(conts[1], "found them clean (its round 2)") {
		t.Fatalf("the cycle's later turns %q, want the push after round 2", conts)
	}
}

// A refusal whose mark the registry does not take starts no run again and
// no Codex role: the loop ends needing you, naming the flag and the mark it
// could not write, and magnum is still asked to flag the PR, so a later
// loop runs no Codex either. Mutant: the run again before the mark.
func TestARefusalWhoseMarkIsNotTakenRunsNothingAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory.db")
	lr := &localFixRig{review: &fakeReviewer{answers: []func(evalrun.LocalCase) evalrun.LocalResult{refusedRound, cleanRound}},
		magnum: &fakeMagnum{posted: map[PRRef][]PostedRound{}}}
	lr.settleRig = newSettleRig(t, lr.wire(t), func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) })
	r := lr
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER lose_marks BEFORE UPDATE OF codex_mark ON pr_work WHEN NEW.codex_mark != ''
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	for range 2 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	if n := len(r.review.calls()); n != 1 {
		t.Fatalf("%d local rounds, want the refused one alone: no run again without the mark", n)
	}
	r.wantStoppedUnpushed(w, "round 1 of the fix's local review was refused, and the factory's mark on the PR's work could not be written")
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v, want magnum asked to flag the PR", reqs)
	}
}

// A round cut by your stop is not run again: the loop is idle, the round's
// cycle ends as yours and its cycle hands nothing, and no tick runs it. A
// round a restart cut runs again in its cycle at the next daemon, which is
// not its run again: its result unavailable still gets its one rerun.
// Mutant: every cut round counted as its run again.
func TestOnlyARoundThatEndedUnavailableByItselfRunsAgain(t *testing.T) {
	t.Run("your stop", func(t *testing.T) {
		r := newLocalFixRig(t, unavailableRound)
		r.review.mu.Lock()
		r.review.block = make(chan struct{})
		r.review.mu.Unlock()
		w, run := r.fixerAtWork(r.fixes, shopPR)
		r.settleRig.mu.Lock()
		r.head = headB
		r.settleRig.mu.Unlock()
		r.report(run, []string{headB[:7]})
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.tick() // the round launches, and waits
		waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
		if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
			t.Fatal(err)
		}
		r.review.mu.Lock()
		r.review.block = nil
		r.review.mu.Unlock()
		for range 3 {
			r.clock.Add(time.Minute)
			r.fixTick()
		}
		if n := len(r.review.calls()); n != 1 {
			t.Fatalf("%d local rounds, want the cut one alone", n)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
			t.Fatalf("the loop is %s, want idle", got.Phase)
		}
		if cs := r.workCycles(w.ID); len(cs) != 1 || cs[0].Exit != registry.ExitOperator {
			t.Fatalf("the work's local rounds %+v, want the one ended as yours", cs)
		}
		if rec := r.shopCycles(); len(rec.Cycles) != 1 || rec.Cycles[0].End != cycleEndStopped {
			t.Fatalf("the cycles record %+v, want the cycle stopped", rec.Cycles)
		}
	})
	t.Run("a restart", func(t *testing.T) {
		cut := cleanRound // the restart cuts the first call: its answer is never read
		r := newLocalFixRig(t, cut, unavailableRound, cleanRound)
		r.review.mu.Lock()
		r.review.block = make(chan struct{})
		r.review.mu.Unlock()
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.settleRig.mu.Lock()
		r.head = headB
		r.settleRig.mu.Unlock()
		r.report(run, []string{headB[:7]})
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.tick() // the round launches, and waits
		waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
		r.restart()
		r.review.mu.Lock()
		r.review.block = nil
		r.review.mu.Unlock()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the stopped daemon's lease runs out
		r.fixTick()                                  // the cut round runs again in its cycle, and does not finish
		r.fixTick()                                  // its one run again
		if n := len(r.review.calls()); n != 3 {
			t.Fatalf("%d local rounds, want the cut one, its run in its cycle and its one run again", n)
		}
		if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean") {
			t.Fatalf("the cycle's later turns %q, want the push after the run again", conts)
		}
	})
}
