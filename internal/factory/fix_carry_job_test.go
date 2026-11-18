package factory

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// The carry runs off the loop (P2-1 of the carry's review, and the
// reviewer's HCF1 and HCF2): one job per PR work, which writes its own
// record alone, while the tick writes nothing of the work's.

// heldEnd ends the fixer's held turn run of r's PR with headB as the
// checkout's HEAD and someone else's push theirHead on GitHub, without a
// tick.
func (r *carryRig) heldEnd(run string) {
	r.t.Helper()
	r.setPRHead(theirHead, nil)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
}

// blockMoves makes the fake copies' moves wait until the channel it
// returns closes (or their context ends).
func (r *carryRig) blockMoves() chan struct{} {
	block := make(chan struct{})
	r.copies.mu.Lock()
	r.copies.fix.moveBlock = block
	r.copies.mu.Unlock()
	return block
}

// carryRecordOf is PR work w's carry job's record of the turn's carry,
// false for none.
func (r *carryRig) carryRecordOf(w registry.PRWork) (carryRecord, bool) {
	r.t.Helper()
	tr := r.turn(w)
	if tr.Local == nil || tr.Local.Carry == nil {
		return carryRecord{}, false
	}
	return r.e.readCarry(r.work(w.ID), *tr.Local.Carry)
}

// tickWithin runs one tick, which must return within d; one that does not
// fails the test, and unblock lets the work it waits on go before the test
// waits for it.
func (r *carryRig) tickWithin(d time.Duration, unblock func()) bool {
	r.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.e.Tick(r.ctx)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		r.t.Errorf("a tick did not return within %s: it waits on the carry's move", d)
		unblock()
		<-done
		return false
	}
}

// The probe of the carry's review as a row: a carry whose move blocks (a
// fix copy's data steps and reset_db) leaves the tick free. The tick that
// saw the held turn's end starts the carry's job and returns; while the
// move blocks, the ticks return, write nothing of the work's (turn.json
// stays as it was: one writer, HCF1), the job's own record names the merge
// before the move, and the daemon's work record names the job, which
// `factory install --drain` waits for. Once the move goes, a later tick
// ends the carry with one merge and a whole turn record. Run under -race
// by the gate: the job and the ticks run at once. Mutant: the move called
// inline (the job run on the tick).
func TestACarrysMergeAndMoveRunOffTheLoop(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	fetched := make(chan struct{})
	r.git.set(func(g *fakeMergeGit) {
		g.merged = []string{carryMerge}
		g.prFetch = func() (string, error) { <-fetched; return theirHead, nil }
	})
	w, run := r.start()
	block := r.blockMoves()
	fetch, move := sync1(func() { close(fetched) }), sync1(func() { close(block) })
	unblock := func() { fetch(); move() }
	r.heldEnd(run)
	if !r.tickWithin(5*time.Second, unblock) {
		return
	}
	before, err := os.ReadFile(r.e.turnPath(w)) // as the tick wrote it, the job waiting in its fetch
	if err != nil {
		t.Fatal(err)
	}
	fetch()
	waitFor(t, "the merge in the carry's record", func() bool {
		rec, ok := r.carryRecordOf(w)
		return ok && rec.Merge == carryMerge
	})
	if rec, _ := r.carryRecordOf(w); rec.Moved || rec.To != theirHead {
		t.Fatalf("the carry's record while its move blocks is %+v, want the merge of the new head, not moved", rec)
	}
	for range 3 {
		if !r.tickWithin(5*time.Second, unblock) {
			return
		}
	}
	if after, err := os.ReadFile(r.e.turnPath(w)); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("turn.json changed while the carry's job ran (%v):\n%s\nwant it as it was:\n%s", err, after, before)
	}
	if rec, ok, err := ReadWork(r.layout); err != nil || !ok || !slices.ContainsFunc(rec.Work, func(it WorkItem) bool {
		return it.Kind == WorkMerge && it.What == carryWhat(w)
	}) {
		t.Fatalf("the work record %+v (%v, %v), want the carry's job in it", rec.Work, ok, err)
	}
	if evs := r.eventsWith("fix.waits", "the carry of the PR's new head 5858585 runs off the loop at the held head bbbbbbb: the fixer waits"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the carry's job named once", r.events(0, "fix.waits"))
	}
	unblock()
	r.e.waitBackground()
	r.fixTick()
	if commits, _ := r.git.made(); len(commits) != 1 || !slices.Equal(r.copies.fixMoves(), []string{carryMerge}) || r.checkoutHead() != carryMerge {
		t.Fatalf("merges %q, moves %q, HEAD %s; want one merge, the checkout moved to it", commits, r.copies.fixMoves(), r.checkoutHead()[:7])
	}
	tr := r.turn(w)
	if tr.Local.Carry != nil || tr.Local.Carries != 1 || tr.Local.Carried != carryMerge || tr.Local.Base != theirHead || tr.Local.Head != carryMerge ||
		tr.HeadBefore != theirHead {
		t.Fatalf("the turn's record after the carry: head before %s, local %+v; want it whole at the merge", tr.HeadBefore[:7], tr.Local)
	}
	if evs := r.events(0, "fix.carried"); len(evs) != 1 {
		t.Fatalf("fix.carried %+v, want one", evs)
	}
}

// sync1 is f, run once however often it is called.
func sync1(f func()) func() {
	done := false
	return func() {
		if !done {
			done = true
			f()
		}
	}
}

// A carry's job cut in its move (the daemon stops: its context ends, and
// the move with it, as `factory install --now` or any restart cuts it),
// then a fresh Engine on the same files: the job's record names the merge,
// so the next daemon moves to it and ends the carry with one merge, never
// a second (HCF2). A stop of the loop (K) while the move runs stops the
// job: its record goes, and nothing more is written. Mutants: the record
// not read again (a second merge), and the stop that leaves the record.
func TestACarryCutInItsMoveEndsWithOneMergeOnTheNextDaemon(t *testing.T) {
	t.Run("a restart", func(t *testing.T) {
		r := newCarryRig(t, cleanRound)
		r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge, carryMerge2} })
		w, run := r.start()
		r.blockMoves()
		r.heldEnd(run)
		r.tick()
		waitFor(t, "the merge in the carry's record", func() bool {
			rec, ok := r.carryRecordOf(w)
			return ok && rec.Merge == carryMerge
		})
		r.restart() // the old daemon's context ends: its move with it
		if rec, ok := r.carryRecordOf(w); !ok || rec.Merge != carryMerge || rec.Moved {
			t.Fatalf("the carry's record after the cut is %+v (%v), want its merge, not moved", rec, ok)
		}
		r.copies.mu.Lock()
		r.copies.fix.moveBlock = nil
		r.copies.mu.Unlock()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute)
		r.fixTick()
		if commits, _ := r.git.made(); len(commits) != 1 || r.checkoutHead() != carryMerge {
			t.Fatalf("merges %q, HEAD %s; want the one merge, the checkout at it", commits, r.checkoutHead()[:7])
		}
		if tr := r.turn(w); tr.Local.Carry != nil || tr.Local.Carried != carryMerge || len(r.events(0, "fix.carried")) != 1 {
			t.Fatalf("local %+v, fix.carried %+v; want the carry ended once at the merge", tr.Local, r.events(0, "fix.carried"))
		}
	})
	t.Run("a stop of the loop", func(t *testing.T) {
		r := newCarryRig(t, cleanRound)
		r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
		w, run := r.start()
		r.blockMoves()
		r.heldEnd(run)
		r.tick()
		waitFor(t, "the merge in the carry's record", func() bool {
			rec, ok := r.carryRecordOf(w)
			return ok && rec.Merge == carryMerge
		})
		if _, err := r.e.stopFix(r.ctx, shopPR); err != nil {
			t.Fatal(err)
		}
		r.e.waitBackground()
		if _, err := os.Stat(r.e.carryPath(w)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the carry's record after the stop: %v, want it gone", err)
		}
		if moves := r.copies.fixMoves(); len(moves) != 0 || r.work(w.ID).Phase != registry.PRWorkIdle {
			t.Fatalf("moves %q, phase %s; want the cut move landed nothing, the loop stopped", moves, r.work(w.ID).Phase)
		}
	})
}

// A move of the checkout to the carry's merge that keeps failing (a data
// step, reset_db) is tried again a poll after each failure, carryMoveTries
// times in all, then the cycle ends needing you, nothing pushed, the held
// head kept under its ref (P3-4 of the carry's review). Mutants: no bound
// (the next tick tries again for ever), and no poll between the tries.
func TestAMoveThatKeepsFailingEndsTheCarryAndKeepsTheHeldHead(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge, carryMerge2} })
	r.copies.mu.Lock()
	r.copies.fix.moveErr = errors.New("reset_db: exit status 1")
	r.copies.mu.Unlock()
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	if moves := r.copies.fixMoves(); len(moves) != 1 {
		t.Fatalf("moves %q in the ticks within a poll of the first failure, want one", moves)
	}
	if evs := r.eventsWith("fix.waits", "try 1 of 5 failed, and the next comes a poll later"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the failed move said", r.events(0, "fix.waits"))
	}
	for range carryMoveTries - 1 {
		r.clock.Add(r.e.poll())
		r.fixTick()
	}
	ref := fixKeptRef(7, headB)
	evs := r.eventsWith("fix.needs_you", "the checkout could not move to the factory's merge 6d6d6d6 of the PR's new head 5858585: 5 tries in a row "+
		"failed, the last with reset_db: exit status 1, so the factory pushes nothing")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "is kept as "+ref) {
		t.Fatalf("fix.needs_you %+v, want the failed moves and the ref", r.events(0, "fix.needs_you"))
	}
	if commits, _ := r.git.made(); len(commits) != 1 || len(r.copies.fixMoves()) != carryMoveTries || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("merges %q, moves %q, phase %s; want one merge, %d moves, the loop held", commits, r.copies.fixMoves(), r.work(w.ID).Phase,
			carryMoveTries)
	}
	if got := r.git.heldRefs()[shopClone+" "+ref]; got != headB || len(r.continues()) != 0 {
		t.Fatalf("the ref %s is at %q, later turns %q; want the held head kept, nothing pushed", ref, got, r.continues())
	}
}

// A carry's move waits while you are in the fixer's pane (FixAtWork's
// answer through MoveFix's guard: ErrPaneInCopy), as a task's copy waits
// for you: the wait names your pane once, costs the carry none of its
// tries, and the move goes once you left (P3-2 of the carry's review).
// Mutant: a wait for a pane counted as a failed move.
func TestACarrysMoveWaitsWhileYouAreInTheFixersPane(t *testing.T) {
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	r.copies.mu.Lock()
	r.copies.fix.moveErr = fmt.Errorf("move pr-7 for example/shop#7 to 6d6d6d6: step: %w: you're in the fx-fixer pane of example/shop#7 (%s)",
		ErrPaneInCopy, r.layout.FactoryCheckout("example/shop", 7))
	r.copies.mu.Unlock()
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	for range carryMoveTries + 2 {
		r.clock.Add(r.e.poll())
		r.fixTick()
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v: the wait for you cost the carry its tries", evs)
	}
	if evs := r.eventsWith("fix.waits", "waits: a pane runs in it: you're in the fx-fixer pane of example/shop#7"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the wait for you named once", r.events(0, "fix.waits"))
	}
	r.copies.mu.Lock()
	r.copies.fix.moveErr = nil
	r.copies.mu.Unlock()
	r.fixTick()
	if tr := r.turn(w); tr.Local.Carried != carryMerge || r.checkoutHead() != carryMerge {
		t.Fatalf("local %+v, HEAD %s; want the carry ended at the merge once you left", tr.Local, r.checkoutHead()[:7])
	}
}
