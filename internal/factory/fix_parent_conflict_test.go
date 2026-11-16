package factory

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// conflicting is the parent rig with the shop PR handed over, magnum's
// last review of it clean, and its head conflicting with master.
func conflicting(t *testing.T) *parentRig {
	t.Helper()
	r := merging(t)
	r.magnumReviews(headA, [4]int{})
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	return r
}

// askFix asks a fix of the shop PR (dry: its plan).
func (r *parentRig) askFix(dry bool) registry.Request {
	r.t.Helper()
	return r.ask(ReqFix, FixPayload{PRRef: shopPR, DryRun: dry})
}

// A conflict with the base is work for a fix (the engine's talkable#12079):
// a fix asked on a PR whose last review of magnum's found nothing starts
// for the merge alone when the PR conflicts with its base; the ask fetches
// the base (bounded) and looks in the main clone, its answer and its plan
// say the fixer merges the base, and the prompt names the base, the tip
// and the conflicting paths, with no findings.
func TestAHandStartedFixOnAConflictingPRWhoseReviewFoundNothingStartsAndNamesTheBase(t *testing.T) {
	r := conflicting(t)
	const words = "the fixer merges master at c0c0c0c (1 conflicting file): magnum's review of aaaaaaa found nothing"
	if q := r.askFix(true); q.State != registry.RequestDone || !strings.Contains(q.Result, words) {
		t.Fatalf("the dry run: %s %q, want %q", q.State, q.Result, words)
	}
	q := r.askFix(false)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, words) {
		t.Fatalf("magnum fix: %s %q, want %q", q.State, q.Result, words)
	}
	if f := r.git.fetched(); len(f) < 2 || f[0] != "/clones/shop:master" {
		t.Fatalf("fetches = %v, want the asks' of master in the main clone", f)
	}
	r.untilTurn()
	in := r.input()
	if in.ConflictBase != "master" || in.ConflictSHA != parentTipSHA || !slices.Equal(in.ConflictPaths, []string{"app/models/offer.rb"}) || !in.NoFindings {
		t.Fatalf("the prompt merges %q at %q %v (no findings %v), want the conflict alone", in.ConflictBase, in.ConflictSHA, in.ConflictPaths, in.NoFindings)
	}
	r = merging(t)
	r.magnumReviews(headA, [4]int{})
	if q := r.askFix(false); q.State != registry.RequestFailed || !strings.Contains(q.Result, "found nothing and no other reviewer's thread or comment waits") {
		t.Fatalf("a clean PR's fix: %s %q, want refused", q.State, q.Result)
	}
}

// A fix for the merge alone keeps the tip its request fetched when the
// step's own fetch fails after the claim: the fixer still merges it, and
// fix.conflict_unchecked says so.
func TestAMergeOnlyFixWhoseGuardFetchFailsMergesTheTipTheRequestFetched(t *testing.T) {
	r := conflicting(t)
	if q := r.askFix(false); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	r.git.set(func(g *fakeMergeGit) { g.fetchErr = errors.New("fatal: unable to access the remote") })
	r.untilTurn()
	if in := r.input(); in.ConflictSHA != parentTipSHA {
		t.Fatalf("the prompt merges %q, want the request's tip", in.ConflictSHA)
	}
	if evs := r.eventsWith("fix.conflict_unchecked", "fx-fixer merges the tip c0c0c0c that the request fetched"); len(evs) != 1 {
		t.Fatalf("fix.conflict_unchecked %+v", r.events(0, "fix.conflict_unchecked"))
	}
}

// A fix for the merge alone has nothing left to do when its step finds the
// head merging its base cleanly after all (the base moved in between): the
// loop ends quietly (fix.ended), with no fixer.
func TestAMergeOnlyFixWhoseConflictIsGoneEndsQuietly(t *testing.T) {
	r := conflicting(t)
	if q := r.askFix(false); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	r.git.set(func(g *fakeMergeGit) { g.conflicts = nil })
	r.untilTurn()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts for a conflict that is gone", n)
	}
	if evs := r.eventsWith("fix.ended", "nothing to fix: the head aaaaaaa merges master cleanly now, and magnum's review on aaaaaaa found nothing"); len(evs) != 1 {
		t.Fatalf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want ended quietly", w.Phase)
	}
}

// A stop during the step's fetch of the base stops the loop quietly: no
// warning that the base could not be checked, no fixer, no failure.
func TestAStopDuringTheBaseFetchStopsTheFixQuietly(t *testing.T) {
	r := conflicting(t)
	if q := r.askFix(false); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	started := make(chan string, 2)
	r.git.set(func(g *fakeMergeGit) {
		g.gates, g.started = map[string]chan struct{}{"fetch": make(chan struct{})}, started
	})
	r.tick()
	r.e.waitBackground()
	r.tick()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the step's fetch never started")
	}
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	r.e.waitBackground()
	r.fixTick()
	for _, kind := range []string{"fix.conflict_unchecked", "fix.failed"} {
		if evs := r.events(0, kind); len(evs) != 0 {
			t.Fatalf("%s %+v after a stop", kind, evs)
		}
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("%d fixer starts after the stop", n)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s after the stop, want idle", w.Phase)
	}
}

// Below the floor a fix of a conflicting PR whose review found nothing
// fetches nothing at its ask: it waits in line, and its step looks at the
// base when it starts, once the budget recovered.
func TestBelowTheFloorTheConflictsFixWaitsInLineAndFetchesNothing(t *testing.T) {
	r := conflicting(t)
	r.lowBudget(300, r.clock.Now().Add(20*time.Minute))
	q := r.askFix(false)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "merges master if the PR conflicts with it when the fix starts") {
		t.Fatalf("magnum fix below the floor: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if f := r.git.fetched(); len(f) != 0 || len(r.rt.fixerStarts()) != 0 {
		t.Fatalf("fetches %v, %d fixer starts below the floor; want none", f, len(r.rt.fixerStarts()))
	}
	r.clock.Add(21 * time.Minute)
	r.untilTurn()
	if f := r.git.fetched(); len(f) != 1 {
		t.Fatalf("fetches %v once the budget recovered, want the step's", f)
	}
	if in := r.input(); in.ConflictSHA != parentTipSHA || !in.NoFindings {
		t.Fatalf("the prompt merges %q (no findings %v), want the conflict", in.ConflictSHA, in.NoFindings)
	}
}

// The fixer's report names the merge commit among its pushed commits,
// first or alone: the settle takes the pushed head as it takes any listed
// commit, and the loop goes on to the forced re-review of it.
func TestAPushWhoseFirstCommitMergesTheBaseSettles(t *testing.T) {
	r := newParentRig(t)
	r.git.set(func(g *fakeMergeGit) { g.conflicts = []string{"app/models/offer.rb"} })
	w := r.start()
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = fixerFix
	r.mu.Unlock()
	r.report(run, []string{fixerMerge[:7], fixerFix[:7]})
	r.setPRHead(fixerFix, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.eventsWith("fix.pushed", "the head is a9a9a9a"); len(evs) != 1 {
		t.Fatalf("fix.pushed %+v", r.events(0, "fix.pushed"))
	}
	if reqs := r.reqs.ofKind("review"); len(reqs) != 1 {
		t.Fatalf("review requests %+v, want the re-review of the push", reqs)
	}
}

// A conflict entry the fixer left after it merged the base and pushed the
// merge asks nothing (the engine's dropMergedConflicts, fix.conflict_merged):
// the push holds the tip it merged; a push that does not hold the tip (the
// fixer aborted the merge) keeps the call.
func TestAConflictTheFixerMergedAndPushedAsksNothing(t *testing.T) {
	const entry = "conflict: app/models/offer.rb: kept the base's label for the offer card"
	for _, tc := range []struct {
		name  string
		holds bool
	}{{"the push holds the tip", true}, {"a push without the tip", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newParentRig(t)
			r.git.set(func(g *fakeMergeGit) {
				g.conflicts = []string{"app/models/offer.rb"}
				if tc.holds {
					g.withTip = []string{fixerFix}
				}
			})
			w := r.start()
			_, run := r.turnOf(w.ID)
			r.mu.Lock()
			r.head = fixerFix
			r.mu.Unlock()
			r.report(run, []string{fixerFix[:7]}, entry)
			r.setPRHead(fixerFix, nil)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			merged := r.eventsWith("fix.conflict_merged", "fx-fixer merged master at c0c0c0c and pushed it in a9a9a9a: its conflict entry asks nothing")
			needs := r.events(0, "fix.needs_you")
			switch {
			case tc.holds && (len(merged) != 1 || len(needs) != 0):
				t.Fatalf("fix.conflict_merged %+v, fix.needs_you %+v; want the entry dropped", merged, needs)
			case !tc.holds && (len(merged) != 0 || len(needs) != 1):
				t.Fatalf("fix.conflict_merged %+v, fix.needs_you %+v; want the call kept", merged, needs)
			}
		})
	}
}
