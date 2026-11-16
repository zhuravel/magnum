package factory

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The sweep of what a hold wrote and the edges of a held merge's life
// (T4c.2's review, P3-2 and P3-3).

// wantHeldWhole fails unless the shop PR's held merge stands whole: its
// record, its ref in the main clone and held-merge.diff, with no
// fix.held_dropped.
func (r *parentRig) wantHeldWhole() {
	r.t.Helper()
	if h, ok := r.heldRecord(); !ok || h.Merge != fixerMerge {
		r.t.Errorf("the held merge's record = %+v, %v; want the hold's", h, ok)
	}
	if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge {
		r.t.Errorf("held refs = %v, want the hold's", refs)
	}
	if _, err := os.Stat(r.heldDiffPath()); err != nil {
		r.t.Errorf("held-merge.diff: %v", err)
	}
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		r.t.Errorf("fix.held_dropped %+v", evs)
	}
}

// The factory's start sweeps what a hold wrote that no record names: a
// restart's startup (recover.go, not a call of the sweep by the test)
// removes an orphan ref under refs/magnum/factory-held/ and an orphan
// held-merge.diff, and leaves the held merge a record names whole.
func TestARestartsStartupSweepsTheHeldRefsAndFilesNoRecordNames(t *testing.T) {
	r := holdMerged(t)
	orphanRef := "/clones/shop " + factoryHeldRef(77)
	if err := r.git.UpdateRef(r.ctx, "/clones/shop", factoryHeldRef(77), fixerMerge); err != nil {
		t.Fatal(err)
	}
	other, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	orphan := r.e.heldDiffPath(other)
	if err := fixwork.WriteHeldDiff(filepath.Dir(orphan), orphan, []byte("Held merge …\n")); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.startup()
	if refs := r.git.heldRefs(); len(refs) != 1 || refs[orphanRef] != "" {
		t.Errorf("held refs = %v, want the shop PR's alone", refs)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the orphan held-merge.diff stayed: %v", err)
	}
	r.wantHeldWhole()
}

// A record that does not read (its JSON cut, or no file where it goes)
// cannot say which ref and file are its own: the start's sweep keeps its
// work's ref and held-merge.diff.
func TestTheSweepKeepsTheRefAndFileOfARecordThatDoesNotRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *parentRig, path string)
	}{
		{"cut", func(r *parentRig, path string) {
			if err := os.WriteFile(path, []byte(`{"repo":"example/shop","merge":`), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"unreadable", func(r *parentRig, path string) { // a directory where the record goes: its read fails
			if err := os.Remove(path); err != nil {
				r.t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := holdMerged(t)
			tc.edit(r, r.e.heldPath(r.shopWork()))
			r.restart()
			r.startup()
			if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge {
				t.Errorf("held refs = %v, want the work's kept", refs)
			}
			if _, err := os.Stat(r.heldDiffPath()); err != nil {
				t.Errorf("held-merge.diff: %v", err)
			}
		})
	}
}

// A ref under the factory's prefix in another clone than the one its
// work's record names (a clone the fix checkouts use now) is no hold's: the
// sweep removes it, and keeps the ref in the clone the record names.
func TestTheSweepRemovesAHeldRefInAnotherCloneThanItsRecordNames(t *testing.T) {
	r := holdMerged(t)
	r.copies.mu.Lock()
	r.copies.fix.clone = "/clones/other" // the clone the PR's fix works from now
	r.copies.mu.Unlock()
	ref := factoryHeldRef(r.shopWork().ID)
	if err := r.git.UpdateRef(r.ctx, "/clones/other", ref, fixerMerge); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.startup()
	if refs := r.git.heldRefs(); refs["/clones/other "+ref] != "" || len(refs) != 1 {
		t.Errorf("held refs = %v, want the record's clone's alone", refs)
	}
	r.wantHeldWhole()
}

// The push of a held merge of a fix of findings that carried no call (the
// fixer merged the base first, and its findings wait): the attention says
// the findings wait for `magnum fix`, fix.needs_you says so, and the loop
// does not end with fix.ended.
func TestAHeldPushOfAFixOfFindingsWithNoCallSaysTheFindingsWait(t *testing.T) {
	r := newParentRig(t)
	r.heldConflicts()
	w := r.start()
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = fixerMerge
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.fixTick()
	if h, ok := r.heldRecord(); !ok || !h.Findings {
		t.Fatalf("held = %+v, %v; want the merge of a fix of findings", h, ok)
	}
	if l := r.loop(w.ID); len(l.Carried) != 0 {
		t.Fatalf("the loop carries %+v, want no call", l.Carried)
	}
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
		t.Fatalf("the push: %s %q", q.State, q.Result)
	}
	if _, pushes := r.git.made(); len(pushes) != 1 {
		t.Fatalf("pushes = %v, want the held merge's", pushes)
	}
	const want = "fix: magnum pushed fx-fixer's held merge d3d3d3d after your y; the findings wait: `magnum fix example/shop#7` (f on the " +
		"screens) runs fx-fixer again"
	if a := r.lastAttention(); !a.Raise || a.Why != want {
		t.Errorf("attention %+v, want %q raised", a, want)
	}
	if evs := r.eventsWith("fix.needs_you", want); len(evs) != 1 {
		t.Errorf("fix.needs_you %+v", r.events(0, "fix.needs_you"))
	}
	if evs := r.eventsWith("fix.ended", "the merge of the parent ends"); len(evs) != 0 {
		t.Errorf("fix.ended %+v: the findings wait", evs)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
		t.Errorf("the work is %s, want held for you", w.Phase)
	}
}

// A restart between the turn that settled with the hold in it and the
// record (mergeHeld writes the turn, then the loop ends and writes the
// record): the start's sweep keeps the ref and held-merge.diff the turn's
// Held names while its loop is at work, the next daemon goes on from the
// turn (merge ready, then the record), and P pushes the merge.
func TestARestartBetweenTheHoldsTurnAndItsRecordKeepsTheHeldMerge(t *testing.T) {
	r := merging(t)
	r.heldConflicts()
	r.handHeld(nil)
	r.tick()             // the settle starts the handed step off the loop
	r.e.waitBackground() // the step held the merge: its ref and held-merge.diff
	w := r.shopWork()
	job := r.e.parentJobOf(w.ID, jobHanded, w.Cycle, fixerMerge)
	if job == nil || job.handed.held == nil {
		t.Fatalf("the handed step's job %+v, want the merge held", job)
	}
	tu, ok, err := r.e.readTurn(w)
	if err != nil || !ok {
		t.Fatalf("the turn: %v, %v", ok, err)
	}
	// the turn settled with the hold in it (mergeHeld's first write), then the
	// daemon stopped before the loop's end and the record
	if err := r.e.writeTurn(w, r.e.heldTurn(tu, *job.handed.held, job.handed.refused)); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.startup()
	if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge {
		t.Fatalf("held refs after the start's sweep = %v, want the turn's hold kept", refs)
	}
	if _, err := os.Stat(r.heldDiffPath()); err != nil {
		t.Fatalf("held-merge.diff after the start's sweep: %v", err)
	}
	r.clock.Add(fixLeaseSpan) // the stopped daemon's lease runs out
	r.fixTick()
	r.wantHeldWhole()
	if a := r.lastAttention(); !a.Raise || a.Why != heldAttention {
		t.Errorf("attention %+v, want merge ready", a)
	}
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone || q.Result != heldPushing {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	if _, pushes := r.git.made(); len(pushes) != 1 {
		t.Fatalf("pushes = %v, want the held merge's", pushes)
	}
	r.wantNoHeld()
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("fix.held_dropped %+v", evs)
	}
}

// noRegistry is magnum's answer of FixCI with its registry file gone
// (magnumRegistry.FixCI): no row, and NoRegistry.
func (r *parentRig) noRegistry() {
	r.fixes.setCI(func(c *FixCIPR) { *c = FixCIPR{NoRegistry: true} })
}

// With magnum's registry file gone, FixCI's not found is no answer: none
// of the three paths that drop a held merge on a PR row that is gone drops
// it. The tick keeps every held merge and logs it once per run; a fix's
// refusal (heldBlocksFix) and P (heldTargetOf) refuse as on a read error,
// "nothing was done" (or pushed): ask again. A PR row that is gone still
// drops (TestAHeldMergeOfAPRRowThatIsGoneIsDropped).
func TestAMissingMagnumRegistryDropsNoHeldMerge(t *testing.T) {
	t.Run("the tick", func(t *testing.T) {
		r := holdMerged(t)
		log := &syncBuffer{}
		r.e.log = slog.New(slog.NewTextHandler(log, nil))
		r.noRegistry()
		r.clock.Add(r.cfg.Daemon.PollInterval.Duration) // the base's tip is due a read too
		r.fixTick()
		r.fixTick()
		r.wantHeldWhole()
		if n := strings.Count(log.String(), "magnum's registry file does not exist"); n != 1 {
			t.Errorf("the log says the registry is missing %d times, want once per run:\n%s", n, log.String())
		}
	})
	t.Run("a fix's refusal", func(t *testing.T) {
		r := holdMerged(t)
		r.noRegistry()
		q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "magnum's registry cannot read example/shop#7") ||
			!strings.Contains(q.Result, "nothing was done; ask again") {
			t.Errorf("the fix: %s %q, want it refused as on a read error", q.State, q.Result)
		}
		r.wantHeldWhole()
		if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
			t.Errorf("the work is %s, want held", w.Phase)
		}
	})
	t.Run("P", func(t *testing.T) {
		r := holdMerged(t)
		r.noRegistry()
		q := r.askMerge(true, nil)
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "magnum's registry cannot read example/shop#7") ||
			!strings.Contains(q.Result, "nothing was pushed; ask again") {
			t.Errorf("the plan: %s %q, want it refused as on a read error", q.State, q.Result)
		}
		r.wantHeldWhole()
	})
}

// magnum's registry reader tells a registry file that does not exist
// (NoRegistry) from a registry with no row of the PR (Found false alone).
func TestFixCITellsAMissingRegistryFromAPRRowThatIsGone(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	m := NewMagnum(l, config.Defaults()).(MagnumFixes)
	ci, err := m.FixCI(t.Context(), shopPR, nil)
	if err != nil || ci.Found || !ci.NoRegistry {
		t.Fatalf("FixCI with no registry file = %+v, %v; want NoRegistry", ci, err)
	}
	storetest.Seed(t, l.DB()) // magnum's registry, with no row of the PR
	ci, err = m.FixCI(t.Context(), shopPR, nil)
	if err != nil || ci.Found || ci.NoRegistry {
		t.Fatalf("FixCI of a PR the registry has no row of = %+v, %v; want not found, with the registry there", ci, err)
	}
}
