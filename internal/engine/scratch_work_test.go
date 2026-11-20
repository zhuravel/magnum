package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/scratch"
)

// endedRound is an ended round's report folder of PR n with its agents'
// copy of the head, two hours quiet, and that copy's path.
func (h *harness) endedRound(n int, head string) string {
	h.t.Helper()
	dir := h.layout.ReviewDir("talkable", "talkable", n, head)
	agentsLeftScratch(h.t, dir)
	old := h.clock.Now().Add(-2 * time.Hour)
	if err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error { return os.Chtimes(p, old, old) }); err != nil {
		h.t.Fatal(err)
	}
	return filepath.Join(dir, "own-head")
}

// workNamed reports whether the work in flight, in the engine and in the
// mark the CLI reads (KVDaemonWork), names what.
func (h *harness) workNamed(what string) (inEngine, inMark bool) {
	h.t.Helper()
	inEngine = slices.ContainsFunc(h.e.workInFlight(), func(w WorkItem) bool { return w.What == what })
	v, _, err := h.st.GetKV(h.ctx, KVDaemonWork)
	if err != nil {
		h.t.Fatal(err)
	}
	return inEngine, strings.Contains(v, what)
}

// Each removal of scratch is the daemon's work in flight from its begin to
// its end, named in the mark `magnum daemon-restart --drain` reads, so a
// drain and a restart wait for it.
func TestARemovalOfScratchIsTheDaemonsWorkUntilItEnds(t *testing.T) {
	h := newHarness(t)
	copyOfHead := h.endedRound(2, "abc1234def56")
	what := "scratch " + scratch.WhatReport + " of " + copyOfHead
	var during [2]bool
	h.e.scratchSeen = func(st scratch.Step) {
		if st.Phase == scratch.PhaseBegin {
			during[0], during[1] = h.workNamed(what)
		}
	}
	h.e.sweepReportFolders(h.ctx, h.clock.Now())
	if there(copyOfHead) {
		t.Fatal("the sweep left the ended round's copy of the head")
	}
	if !during[0] || !during[1] {
		t.Fatalf("while the removal ran: named in the engine's work %v, in the mark %v; want both", during[0], during[1])
	}
	if inEngine, inMark := h.workNamed(what); inEngine || inMark {
		t.Fatalf("after the removal: still named in the engine's work %v, in the mark %v", inEngine, inMark)
	}
}

// A drain (`magnum daemon-restart --drain`) that begins during a sweep waits
// for the removal under way and for no other: the sweep begins no removal
// while the drain holds, starts none, and goes on at the next reconcile
// once the drain is gone.
func TestADrainDuringASweepWaitsForTheRemovalUnderWayAndNoOther(t *testing.T) {
	h := newHarness(t)
	h.startup()
	first, second := h.endedRound(2, "abc1234def56"), h.endedRound(3, "fed4321cba65")
	var named bool
	h.e.scratchSeen = func(st scratch.Step) {
		if st.Phase == scratch.PhaseBegin && st.Path == first {
			h.e.setKV(h.ctx, KVDaemonDraining, `{"pid":0}`) // the CLI begins its drain now
			named, _ = h.workNamed("scratch " + scratch.WhatReport + " of " + first)
		}
	}
	h.e.sweepReportFolders(h.ctx, h.clock.Now())
	if there(first) || !named {
		t.Fatalf("the removal under way: its folder there %v, named in the work %v; want it done and named", there(first), named)
	}
	if !there(second) {
		t.Fatal("the sweep began a removal while the drain held")
	}
	if work := h.e.workInFlight(); len(work) != 0 {
		t.Fatalf("work in flight after the removal under way: %v, want none for the drain to wait for", work)
	}
	h.e.scratchSeen = nil
	_, before := h.ag.scratchCalls()
	h.e.sweepScratch(h.ctx) // a reconcile while the drain holds
	h.e.sweepWG.Wait()
	if _, swept := h.ag.scratchCalls(); len(swept) != len(before) || !there(second) {
		t.Fatalf("a reconcile under the drain swept (%d sweeps more, the second folder there %v)", len(swept)-len(before), there(second))
	}
	h.e.delKV(h.ctx, KVDaemonDraining) // the drain is lifted, no restart followed
	h.e.sweepScratch(h.ctx)
	h.e.sweepWG.Wait()
	if there(second) {
		t.Fatal("the reconcile after the drain did not go on with the sweep it held back")
	}
}

// The review daemon's agents manager removes through the space FromApp
// gives the engine's hook: its removals are the daemon's work in flight, and
// its sweep begins no removal under a drain.
func TestTheReviewDaemonsSpaceCountsItsRemovalsAndHoldsItsSweepUnderADrain(t *testing.T) {
	base := t.TempDir()
	vol := filepath.Join(base, "Work")
	sp := scratch.New(scratch.Review, filepath.Join(base, "home")).WithDevice(func(p string) (uint64, error) {
		if p == vol || strings.HasPrefix(p, vol+"/") {
			return 2, nil
		}
		return 1, nil
	})
	e, _, _ := appEngine(t, nil, app.Options{Scratch: sp}, nil)
	dir, err := sp.Dir(filepath.Join(vol, "talkable.review1"), "claude-review")
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "own-head"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	named := false
	if err := sp.Remove(dir, sp.Gen(dir), func(st scratch.Step) {
		if st.Phase == scratch.PhaseBegin {
			named = slices.ContainsFunc(e.workInFlight(), func(w WorkItem) bool { return w.What == "scratch remove of "+dir })
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !named || len(e.workInFlight()) != 0 {
		t.Fatalf("a retire's removal: named in the work while it ran %v, work after it %v", named, e.workInFlight())
	}
	if err := os.MkdirAll(dir, 0o700); err != nil { // left by a crash: no owner, not held
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	e.setKV(t.Context(), KVDaemonDraining, `{"pid":0}`)
	if err := sp.Sweep([]string{filepath.Dir(dir)}, nil, time.Now(), nil); !errors.Is(err, scratch.ErrHeld) {
		t.Fatalf("a sweep under the drain: %v, want scratch.ErrHeld", err)
	}
	if !there(dir) || !e.sweepAgain.Load() {
		t.Fatalf("under the drain: the orphan there %v, the next reconcile sweeps again %v; want both", there(dir), e.sweepAgain.Load())
	}
}
