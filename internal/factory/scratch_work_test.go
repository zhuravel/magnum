package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/scratch"
)

// endedLocalRound is an ended local round's report folder of task id with
// its agents' copy of the head, two hours quiet, and that copy's path.
func (r *reviewRig) endedLocalRound(id int64, tag string) string {
	r.t.Helper()
	round := filepath.Join(r.layout.FactoryTaskDir(id), "local-review", "1-local-"+tag)
	head := filepath.Join(round, "reviews", "example", "shop", "900001", "abc1234def56")
	leftInReport(r.t, head)
	ageTree(r.t, round, r.e.now().Add(-2*time.Hour))
	return filepath.Join(head, "own-head")
}

// workNamed reports whether the work a restart would cut names a scratch
// removal of what, in the engine and in the record `magnum factory install
// --drain` reads (work.json).
func workNamed(t *testing.T, e *Engine, what string) (inEngine, inRecord bool) {
	t.Helper()
	e.workMu.Lock()
	for _, w := range e.work {
		inEngine = inEngine || (w.Kind == WorkScratch && w.What == what)
	}
	e.workMu.Unlock()
	rec, ok, err := ReadWork(e.d.Layout)
	if err != nil {
		t.Fatal(err)
	}
	return inEngine, ok && slices.ContainsFunc(rec.Work, func(w WorkItem) bool { return w.Kind == WorkScratch && w.What == what })
}

// Each removal of scratch is work a restart would cut from its begin to its
// end, named in the record `magnum factory install --drain` reads, so the
// install waits for it.
func TestARemovalOfScratchIsWorkARestartWouldCutUntilItEnds(t *testing.T) {
	r := newReviewRig(t, result())
	copyOfHead := r.endedLocalRound(7, "aaaaaa")
	what := "scratch " + scratch.WhatReport + " of " + copyOfHead
	var during [2]bool
	r.e.scratchSeen = func(st scratch.Step) {
		if st.Phase == scratch.PhaseBegin {
			during[0], during[1] = workNamed(t, r.e, what)
		}
	}
	r.e.sweepLocalReports(r.ctx, r.e.now())
	if present(copyOfHead) {
		t.Fatal("the sweep left the ended round's copy of the head")
	}
	if !during[0] || !during[1] {
		t.Fatalf("while the removal ran: named in the engine's work %v, in the record %v; want both", during[0], during[1])
	}
	if inEngine, inRecord := workNamed(t, r.e, what); inEngine || inRecord {
		t.Fatalf("after the removal: still named in the engine's work %v, in the record %v", inEngine, inRecord)
	}
}

// A drain (`magnum factory install --drain`) that the daemon takes during a
// sweep waits for the removal under way and for no other: the sweep begins
// no removal while the drain holds, starts none, and goes on once the drain
// is gone.
func TestADrainDuringTheFactorysSweepWaitsForTheRemovalUnderWayAndNoOther(t *testing.T) {
	r := newReviewRig(t, result())
	first, second := r.endedLocalRound(7, "aaaaaa"), r.endedLocalRound(8, "bbbbbb")
	r.e.lastSweep = r.e.now() // the startup's sweep: the next is a day away
	var named bool
	r.e.scratchSeen = func(st scratch.Step) {
		if st.Phase == scratch.PhaseBegin && st.Path == first {
			r.e.drainHeld.Store("drain of the test") // the tick takes install's drain now
			named, _ = workNamed(t, r.e, "scratch "+scratch.WhatReport+" of "+first)
		}
	}
	r.e.sweepLocalReports(r.ctx, r.e.now())
	if present(first) || !named {
		t.Fatalf("the removal under way: its folder there %v, named in the work %v; want it done and named", present(first), named)
	}
	if !present(second) {
		t.Fatal("the sweep began a removal while the drain held")
	}
	r.e.workMu.Lock()
	left := len(r.e.work)
	r.e.workMu.Unlock()
	if left != 0 {
		t.Fatalf("%d works a restart would cut after the removal under way, want none for the drain to wait for", left)
	}
	r.e.scratchSeen = nil
	_, before := r.rt.scratchCalls()
	r.e.sweepScratch(false) // a tick while the drain holds
	r.e.waitBackground()
	if _, swept := r.rt.scratchCalls(); len(swept) != len(before) || !present(second) {
		t.Fatalf("a tick under the drain swept (%d sweeps more, the second folder there %v)", len(swept)-len(before), present(second))
	}
	r.e.drainHeld.Store("") // the drain is lifted, no restart followed
	r.e.sweepScratch(false)
	r.e.waitBackground()
	if present(second) {
		t.Fatal("the tick after the drain did not go on with the sweep it held back")
	}
}

// The factory's agents managers remove through the scratch space New gives
// the engine's hook (Deps.Scratch): their removals are work a restart would
// cut.
func TestTheFactorysScratchSpaceCountsItsAgentsRemovals(t *testing.T) {
	base := t.TempDir()
	vol := filepath.Join(base, "Work")
	sp := scratch.New(scratch.Factory, filepath.Join(base, "home")).WithDevice(func(p string) (uint64, error) {
		if p == vol || strings.HasPrefix(p, vol+"/") {
			return 2, nil
		}
		return 1, nil
	})
	h := newHarness(t, func(d *Deps) { d.Scratch = sp })
	dir, err := sp.Dir(filepath.Join(vol, "shop-copy-1"), "fx-writer")
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "own-head"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var named [2]bool
	if err := sp.Remove(dir, sp.Gen(dir), func(st scratch.Step) {
		if st.Phase == scratch.PhaseBegin {
			named[0], named[1] = workNamed(t, h.e, "scratch "+scratch.WhatRemove+" of "+dir)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !named[0] || !named[1] {
		t.Fatalf("a retire's removal: named in the engine's work %v, in the record %v; want both", named[0], named[1])
	}
}
