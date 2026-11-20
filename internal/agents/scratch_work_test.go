package agents

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
)

// orphans makes n folders in the root of the claude pane's folder, three
// hours old and no session's: a crash's leftovers.
func (e *env) orphans(slot string, n int) []string {
	e.t.Helper()
	e.scratchWorkspace(slot)
	root := filepath.Dir(e.session(RoleClaude).Env[scratch.EnvDir])
	now := e.clock.Now()
	var out []string
	for _, id := range []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"}[:n] {
		d := filepath.Join(root, id)
		if err := os.MkdirAll(filepath.Join(d, "own-head"), 0o700); err != nil {
			e.t.Fatal(err)
		}
		if err := os.Chtimes(d, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

// scratchEvents are the scratch events of kind, of any subject.
func (e *env) scratchEvents(kind string) []store.Event {
	e.t.Helper()
	evs, err := e.st.EventsOfKindsSince(e.ctx, time.Time{}, kind)
	if err != nil {
		e.t.Fatal(err)
	}
	return evs
}

// A drain that begins during the sweep's first removal holds the rest back
// (the daemon's Work): the removal under way ends with its events, and the
// sweep begins no removal more and says so (scratch.ErrHeld), the other
// orphans left for its next pass.
func TestTheSweepEndsAtARemovalTheDaemonHoldsBack(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	orphans := e.orphans(slot, 2)
	draining := false
	e.m.d.Scratch.SetWork(func(what, _ string) (func(), bool) {
		if what == scratch.WhatSweep && draining {
			return nil, false
		}
		draining = true // the drain begins as the first removal runs
		return func() {}, true
	})
	err := e.m.SweepScratch(e.ctx, []string{slot})
	if !errors.Is(err, scratch.ErrHeld) {
		t.Fatalf("the sweep: %v, want scratch.ErrHeld", err)
	}
	if _, err := os.Stat(orphans[0]); !os.IsNotExist(err) {
		t.Fatalf("the first orphan: %v, want it removed", err)
	}
	if _, err := os.Stat(orphans[1]); err != nil {
		t.Fatalf("the second orphan: %v, want it left for the next pass", err)
	}
	if b, ok := len(e.scratchEvents(EventScratchBegin)), len(e.scratchEvents(EventScratchOK)); b != 1 || ok != 1 {
		t.Fatalf("%d begins and %d ends, want one of each", b, ok)
	}
}

// A retire's removal and a round end's emptying decide from a read of the
// owners: a fresh session of the role in the same checkout that takes the
// folder as they run (its Ensure) keeps it, with what is in it, and the
// removal ends as kept (EventScratchKept).
func TestARetireAndARoundsEndKeepAFolderASessionTakesAsTheyRemoveIt(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	sp := e.m.d.Scratch
	sp.SetWork(func(what, path string) (func(), bool) {
		if what == scratch.WhatRemove || what == scratch.WhatEmpty {
			if err := sp.Ensure(path); err != nil { // a fresh session starts in the folder now
				t.Error(err)
			}
		}
		return func() {}, true
	})
	old := e.session(RoleJudge)
	dir := old.Env[scratch.EnvDir]
	claudeTree(t, dir)
	if err := e.m.retireAs(e.ctx, old, store.SessionClosed); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, dir); len(got) != 2 {
		t.Fatalf("the folder a session took during the retire's removal holds %v, want it as it was", got)
	}
	idle := e.session(RoleClaude).Env[scratch.EnvDir]
	claudeTree(t, idle)
	if err := e.m.TidyScratch(e.ctx, e.pr); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, idle); len(got) != 2 {
		t.Fatalf("the folder a session took during the round end's emptying holds %v, want it as it was", got)
	}
	if kept := e.scratchEvents(EventScratchKept); len(kept) < 2 {
		t.Fatalf("%d %s events, want the retire's and the round end's", len(kept), EventScratchKept)
	}
}
