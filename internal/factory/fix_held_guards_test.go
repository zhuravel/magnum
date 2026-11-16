package factory

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// The guards of a held merge's push (fix_held_push.go), each a row of its
// own (T4c.2's review, P3-1): the push writes workflow files with the
// fixer App's Workflows token, so every check before it is pinned here.

// wantHeldKept fails unless the shop PR's held merge stayed whole (its
// record, its ref, held-merge.diff), nothing was pushed and nothing says
// it was dropped.
func (r *parentRig) wantHeldKept() {
	r.t.Helper()
	r.wantNoPush()
	if _, ok := r.heldRecord(); !ok {
		r.t.Error("the held merge's record went")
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

// The push reads the merge's parents in a repository of the factory's own,
// on objects hashed again, and pushes only a merge of the held tip into the
// held head: a merge whose parents are not those (the ref's commit is
// another merge now, or the clone's git was written meanwhile) is refused,
// the hold dropped, before any Workflows token is minted.
func TestAHeldMergeWhoseParentsAreNotTheHeldHeadAndTipIsDroppedAtThePush(t *testing.T) {
	for _, tc := range []struct {
		name    string
		parents []string
	}{
		{"another head", []string{headB, parentTipSHA}},
		{"another tip", []string{headA, heldMovedTip}},
		{"one parent", []string{headA}},
		{"the parents swapped", []string{parentTipSHA, headA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := holdMerged(t)
			asked := r.heldPlan().Asked
			r.git.set(func(g *fakeMergeGit) { g.parents = map[string][]string{fixerMerge: tc.parents} })
			if q := r.heldY(asked); q.State != registry.RequestDone || q.Result != heldPushing {
				t.Fatalf("the y: %s %q", q.State, q.Result)
			}
			r.wantNoPush()
			const why = "the merge d3d3d3d is not one of master at c0c0c0c into the head aaaaaaa"
			r.wantDropped(why)
			if evs := r.eventsWith("fix.failed", why+"; magnum dropped the held merge: nothing was pushed"); len(evs) != 1 {
				t.Errorf("fix.failed %+v", r.events(0, "fix.failed"))
			}
			if r.pushes.released != 1 {
				t.Errorf("Workflows tokens released %d, want the hold's alone: none is minted for a merge that is not pushed", r.pushes.released)
			}
		})
	}
}

// GitHub takes the merge between the plan and the push (a push of the
// branch to the merge, from another machine, after the y was asked): the
// push's Details read shows the merge as the PR's head, so the push settles
// it as pushed ("as the push found it on GitHub"), never as a merge whose
// head moved on GitHub, and pushes nothing.
func TestAHeldMergeGitHubTookBetweenThePlanAndThePushSettlesAsPushed(t *testing.T) {
	r := holdMerged(t)
	gate := r.startParkedPush("fetch") // the push's fetch of the base, after the y's plan
	r.details.set(func(d *fakeDetails) { d.head = fixerMerge })
	close(gate)
	r.e.waitBackground()
	r.fixTick()
	r.wantNoPush()
	r.wantNoHeld()
	if evs := r.eventsWith("fix.parent_pushed", "as the push found it on GitHub: the head is d3d3d3d"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	for _, kind := range []string{"fix.held_dropped", "fix.failed"} {
		if evs := r.events(0, kind); len(evs) != 0 {
			t.Errorf("%s %+v over a merge on GitHub", kind, evs)
		}
	}
	if w := r.shopWork(); w.Head != fixerMerge || w.Phase != registry.PRWorkIdle {
		t.Errorf("the work is %s at %s, want idle at the merge", w.Phase, w.Head)
	}
}

// A held ref that is gone at the push (git gc'd nothing, but someone
// deleted it, or a sweep of another build) drops the hold: the merge's
// objects may be gone with it. A ref that names another merge drops it too.
// A read git cannot make keeps it (TestAGitErrorReadingTheHeldRefKeepsTheHold).
func TestAHeldMergeWhoseRefIsGoneAtThePushIsDropped(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(g *fakeMergeGit, key string)
	}{
		{"gone", func(g *fakeMergeGit, key string) { delete(g.refs, key) }},
		{"another merge", func(g *fakeMergeGit, key string) { g.refs[key] = heldMovedTip }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := holdMerged(t)
			asked := r.heldPlan().Asked
			key := r.heldRefKey()
			r.git.set(func(g *fakeMergeGit) { tc.edit(g, key) })
			if q := r.heldY(asked); q.State != registry.RequestDone || q.Result != heldPushing {
				t.Fatalf("the y: %s %q", q.State, q.Result)
			}
			r.wantNoPush()
			why := factoryHeldRef(r.shopWork().ID) + " no longer holds the merge d3d3d3d"
			if _, ok := r.heldRecord(); ok {
				t.Error("the held merge stayed")
			}
			if evs := r.eventsWith("fix.held_dropped", why); len(evs) != 1 {
				t.Errorf("fix.held_dropped %+v, want %q", r.events(0, "fix.held_dropped"), why)
			}
			if evs := r.eventsWith("fix.failed", why+"; magnum dropped the held merge: nothing was pushed"); len(evs) != 1 {
				t.Errorf("fix.failed %+v", r.events(0, "fix.failed"))
			}
		})
	}
}

// The App lost Workflows between the hold and the y (its permissions were
// changed on GitHub): the push is refused in the token's words, nothing is
// pushed, and the merge stays held for P once the grant is back.
func TestAHeldMergeWhoseAppLostWorkflowsIsRefusedAndStaysHeld(t *testing.T) {
	r := holdMerged(t)
	asked := r.heldPlan().Asked
	r.pushes.mu.Lock()
	r.pushes.workflowsErr = identity.ErrWorkflowsNotGranted
	r.pushes.mu.Unlock()
	if q := r.heldY(asked); q.State != registry.RequestDone || q.Result != heldPushing {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	r.wantHeldKept()
	const why = "example/shop#7: the merge of master at c0c0c0c brings its workflow changes (2 files): needs Workflows on the App " +
		"(fixer-app[bot] lacks it): nothing was pushed"
	if evs := r.eventsWith("fix.failed", why); len(evs) != 1 {
		t.Errorf("fix.failed %+v, want %q", r.events(0, "fix.failed"), why)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld || w.LeaseHolder != "" {
		t.Errorf("the work is %s under %q, want held for P with no lease", w.Phase, w.LeaseHolder)
	}
	r.pushes.mu.Lock()
	r.pushes.workflowsErr = nil
	r.pushes.mu.Unlock()
	if plan := r.heldPlan(); plan.Asked.Merge != fixerMerge {
		t.Errorf("the plan = %+v, want the held merge's push again", plan)
	}
}

// A y while a round of magnum's is in flight on the PR (claimed, reviewing,
// verifying), or while you paused the PR in magnum, pushes nothing: it is
// refused, and the merge stays held.
func TestAHeldMergesYDuringARoundOfMagnumsIsRefused(t *testing.T) {
	for _, state := range []string{store.PRReviewing, store.PRPaused} {
		t.Run(state, func(t *testing.T) {
			r := holdMerged(t)
			asked := r.heldPlan().Asked
			r.fixes.setCI(func(c *FixCIPR) { c.PR.State = state })
			q := r.heldY(asked)
			if want := "example/shop#7: a round is already in progress (" + state + "); ask again shortly"; q.State != registry.RequestFailed ||
				!strings.Contains(q.Result, want) {
				t.Errorf("the y: %s %q, want failed %q", q.State, q.Result, want)
			}
			r.wantHeldKept()
			if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
				t.Errorf("the work is %s, want held", w.Phase)
			}
		})
	}
}

// A drain (the daemon's stop, which cancels the work off the loop) during
// git push lets the push run to its end: it was not cut after GitHub took
// the merge. The next daemon goes on from the record and GitHub's head, and
// settles the merge as pushed.
func TestADrainDuringTheHeldPushLetsItRunToItsEnd(t *testing.T) {
	r := holdMerged(t)
	gate := r.startParkedPush("push")
	stopped := make(chan struct{})
	go func() {
		r.e.stopBackground()
		close(stopped)
	}()
	for r.e.bgCtx.Err() == nil { // the drain cancelled the work off the loop
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // a push the drain cut would have returned by now
	close(gate)
	<-stopped
	r.e.waitBackground()
	if _, pushes := r.git.made(); len(pushes) != 1 {
		t.Fatalf("pushes = %v, want the held merge's, run to its end through the drain", pushes)
	}
	r.restart()
	r.clock.Add(fixLeaseSpan)
	r.fixTick()
	r.wantNoHeld()
	if evs := r.eventsWith("fix.parent_pushed", "as the restart found it on GitHub"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Errorf("fix.failed %+v", evs)
	}
}

// A restart after GitHub took the push (the daemon stopped in the push's
// phase, before it said so) settles the merge as pushed at the recovery,
// once the stopped daemon's lease ran out: its record, ref and file go and
// fix.parent_pushed says the restart found it, never "the merge stays held
// for P".
func TestARestartAfterGitHubTookTheHeldPushSettlesItAtTheRecovery(t *testing.T) {
	r := holdMerged(t)
	r.heldCut()
	r.setPRHead(fixerMerge, nil) // GitHub took the push
	r.restart()
	r.clock.Add(fixLeaseSpan)
	r.fixTick()
	r.wantNoPush()
	r.wantNoHeld()
	if evs := r.eventsWith("fix.parent_pushed", "as the restart found it on GitHub: the head is d3d3d3d"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	if evs := r.eventsWith("fix.ended", "stays held for P"); len(evs) != 0 {
		t.Errorf("fix.ended %+v over a merge on GitHub", evs)
	}
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("fix.held_dropped %+v", evs)
	}
	if w := r.shopWork(); w.Head != fixerMerge || w.LeaseHolder != "" {
		t.Errorf("the work is %s at %s under %q, want at the merge with no lease", w.Phase, w.Head, w.LeaseHolder)
	}
}

// A handed merge's push whose fetch of the base ran out of its bound says
// so once: the fetch's own words ("the fetch of master took over 1
// second"), never wrapped in a second "the fetch of master" (T4d.1's merge
// review, P3-1).
func TestAHandedPushsFetchPastItsBoundNamesTheFetchOnce(t *testing.T) {
	r := merging(t)
	r.handedConflict(nil)
	r.e.requestFetch = time.Second // fixRequestFetch, shortened
	r.git.set(func(g *fakeMergeGit) { g.gates = map[string]chan struct{}{"fetch": make(chan struct{})} })
	r.fixTick()
	r.fixTick()
	r.wantNoPush()
	evs := r.eventsWith("fix.failed", "the fetch of master took over 1 second")
	if len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want one that names the fetch's bound", r.events(0, "fix.failed"))
	}
	if n := strings.Count(evs[0].Text, "the fetch of master"); n != 1 {
		t.Errorf("fix.failed = %q: it names the fetch %d times, want once", evs[0].Text, n)
	}
}
