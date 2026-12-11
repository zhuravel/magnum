package factory

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The ports of the engine's tests of a held merge's push (fix_held_push.go):
// its stops, its restart and panic, a push GitHub took, and the drains.

// startParkedPush plans the push of the shop PR's held merge and sends its
// y with the fake's call what ("push", "fetch") parked, and waits until it
// starts; closing the gate it returns lets it go on.
func (r *parentRig) startParkedPush(what string) chan struct{} {
	r.t.Helper()
	asked := r.heldPlan().Asked
	gate, started := make(chan struct{}), make(chan string, 4)
	r.git.set(func(g *fakeMergeGit) { g.gates, g.started = map[string]chan struct{}{what: gate}, started })
	r.t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	if q := r.askMerge(false, &asked); q.State != registry.RequestDone || q.Result != heldPushing {
		r.t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		r.t.Fatalf("the push's %s never started", what)
	}
	return gate
}

// stopShop asks `magnum fix --stop` of the shop PR.
func (r *parentRig) stopShop() registry.Request {
	r.t.Helper()
	return r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR})
}

// The push runs to its end once it started: a stop during git push hears
// that it came too late, and the push settles as pushed (no "stopped", no
// drop). A stop before the push acts: nothing is pushed, and the merge
// stays held for P.
func TestAnAbortDuringTheHeldPushLetsItFinishAsPushed(t *testing.T) {
	t.Run("during the push", func(t *testing.T) {
		r := holdMerged(t)
		gate := r.startParkedPush("push")
		const want = "nothing to stop: magnum pushes the held merge of example/shop#7 already"
		if q := r.stopShop(); q.State != registry.RequestDone || q.Result != want {
			t.Errorf("the stop: %s %q, want done %q", q.State, q.Result, want)
		}
		close(gate)
		r.e.waitBackground()
		r.fixTick()
		if _, pushes := r.git.made(); len(pushes) != 1 {
			t.Fatalf("pushes = %v, want the held merge's", pushes)
		}
		r.wantNoHeld()
		if evs := r.eventsWith("fix.parent_pushed", "after your y"); len(evs) != 1 {
			t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
		}
		for _, kind := range []string{"fix.held_dropped", "fix.stopped", "fix.failed"} {
			if evs := r.events(0, kind); len(evs) != 0 {
				t.Errorf("%s %+v after a push that went", kind, evs)
			}
		}
		if w := r.shopWork(); w.Phase != registry.PRWorkIdle || w.Head != fixerMerge {
			t.Errorf("the work is %s at %s, want idle at the merge", w.Phase, w.Head)
		}
	})
	t.Run("before the push", func(t *testing.T) {
		r := holdMerged(t)
		gate := r.startParkedPush("fetch")
		const want = "stopped the push of the held merge of example/shop#7: nothing was pushed, and the merge stays held for P"
		if q := r.stopShop(); q.State != registry.RequestDone || q.Result != want {
			t.Errorf("the stop: %s %q, want done %q", q.State, q.Result, want)
		}
		close(gate)
		r.e.waitBackground()
		r.fixTick()
		r.wantNoPush()
		if _, ok := r.heldRecord(); !ok {
			t.Error("the held merge went")
		}
		if w := r.shopWork(); w.Phase != registry.PRWorkHeld || w.LeaseHolder != "" {
			t.Errorf("the work is %s under %q, want held for you with no lease", w.Phase, w.LeaseHolder)
		}
		if evs := r.eventsWith("fix.stopped", "nothing was pushed, and the merge stays held for P"); len(evs) != 1 {
			t.Errorf("fix.stopped %+v", r.events(0, "fix.stopped"))
		}
		if evs := r.events(0, "fix.failed"); len(evs) != 0 {
			t.Errorf("fix.failed %+v after a stop", evs)
		}
		if plan := r.heldPlan(); plan.Asked.Merge != fixerMerge {
			t.Errorf("the plan = %+v, want the held merge's push again", plan)
		}
	})
}

// A tick while the push's job holds the PR work leaves its held merge to
// the job, even when it looks stale (master's tip moved): the record and
// the attention stay, and nothing says it was dropped.
func TestThePollLeavesTheHeldMergeOfAPushAtWork(t *testing.T) {
	r := holdMerged(t)
	gate := r.startParkedPush("push")
	asked := len(r.reqs.attentions(t))
	r.details.set(func(d *fakeDetails) { d.tip = heldMovedTip })
	r.clock.Add(time.Minute)
	r.tick()
	raw := r.heldRaw()
	dropped := len(r.events(0, "fix.held_dropped"))
	raised := len(r.reqs.attentions(t))
	close(gate)
	r.e.waitBackground()
	if raw == "" || dropped != 0 || raised != asked {
		t.Errorf("after a tick during the push: record %q, %d drops, %d attentions (want %d); want the record kept, no drop", raw, dropped, raised, asked)
	}
}

// heldCut leaves the shop PR work as a daemon restart cuts the push of its
// held merge: phase pushing under the stopped daemon's lease, no job. The
// holder's name is one the heartbeat does not read (dead_lease frees the
// lease of a holder it proves gone: TestTheHeartbeatFreesTheLeaseOfADaemonThatIsGone),
// so the lease runs out here, as it did before the heartbeat, whatever the
// machine's pid 1 started.
func (r *parentRig) heldCut() {
	r.t.Helper()
	w := r.shopWork()
	if err := r.reg.TakePRWorkLease(r.ctx, w.ID, "factory pid 1 #1 since earlier", r.clock.Now().Add(fixLeaseSpan)); err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkPushing, nil); err != nil {
		r.t.Fatal(err)
	}
}

// A restart that cut the push leaves its phase pushing: once the stopped
// daemon's lease ran out, the start ends it quietly, never as a failed fix:
// the held merge, its attention and the calls the loop carried stay (no
// new raise), and P asks its push again.
func TestARestartThatCutTheHeldPushKeepsItsAttentionAndCalls(t *testing.T) {
	r := heldWithCalls(t)
	before := r.lastAttention()
	asked := len(r.reqs.attentions(t))
	r.heldCut()
	r.restart()
	r.fixTick()
	if w := r.shopWork(); w.Phase != registry.PRWorkPushing {
		t.Fatalf("the cut push's work is %s while the stopped daemon's lease runs, want it left", w.Phase)
	}
	r.clock.Add(fixLeaseSpan)
	r.fixTick()
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld || w.LeaseHolder != "" {
		t.Errorf("the cut push's work is %s under %q, want held for you with no lease", w.Phase, w.LeaseHolder)
	}
	if evs := r.eventsWith("fix.ended", "a daemon restart cut it; the merge stays held for P"); len(evs) != 1 {
		t.Errorf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Errorf("fix.failed %+v", evs)
	}
	if got := len(r.reqs.attentions(t)); got != asked || r.lastAttention().Why != before.Why {
		t.Errorf("attentions %d, last %q; want %q kept", got, r.lastAttention().Why, before.Why)
	}
	if plan := r.heldPlan(); plan.Asked.Merge != fixerMerge {
		t.Errorf("the plan = %+v, want the held merge's push", plan)
	}
}

// A panic during the push ends its job as a failure of its own, never of
// the loop: the held merge, its record and its attention stay, and
// fix.failed says what happened.
func TestAPanicDuringTheHeldPushKeepsTheHeldMerge(t *testing.T) {
	r := holdMerged(t)
	r.git.set(func(g *fakeMergeGit) { g.pushPanics = true })
	asked := len(r.reqs.attentions(t))
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	if _, ok := r.heldRecord(); !ok {
		t.Error("the held merge went")
	}
	if got := len(r.reqs.attentions(t)); got != asked {
		t.Errorf("attentions %d, want %d: the merge-ready one kept", got, asked)
	}
	if evs := r.eventsWith("fix.failed", "panicked"); len(evs) != 1 || !strings.Contains(evs[0].Text, "the merge stays held, and P asks its push again") {
		t.Errorf("fix.failed %+v", r.events(0, "fix.failed"))
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
		t.Errorf("the work is %s, want held for you", w.Phase)
	}
}

// A push that reached GitHub before a stop cut its job is no stale merge:
// the tick that finds the PR's head on the held merge settles it as pushed
// (its record, ref and file go, its CI is noted, fix.parent_pushed says
// so, the attention is lifted), never "merge dropped … P merges the parent
// again" over a merge that is on GitHub.
func TestAHeldMergeThePollFindsOnGitHubSettlesAsPushed(t *testing.T) {
	r := holdMerged(t)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = fixerMerge }) // the push went, and the daemon stopped before it said so
	r.fixTick()
	r.wantNoHeld()
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("fix.held_dropped %+v over a merge on GitHub", evs)
	}
	if evs := r.eventsWith("fix.parent_pushed", "as the factory's tick found it on GitHub: the head is d3d3d3d"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryPRWork("example/shop", 7), ciPushedFile)); err != nil {
		t.Errorf("the push is not recorded for its CI: %v", err)
	}
	if a := r.lastAttention(); a.Raise || attention.MergeDropped(a.Why) {
		t.Errorf("the last attention request %+v, want the merge's lifted", a)
	}
}

// P on a held merge GitHub already took (a stop cut its push's job, or git
// push failed after GitHub updated the branch) settles it as pushed (H5),
// in the plan (GitHub's head), at the y (its plan reads GitHub's head) and
// on magnum's registry's head: no new push, its record, ref and file go,
// fix.parent_pushed says so and its CI is noted.
func TestPOnAHeldMergeGitHubTookSettlesItAsPushed(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, r *parentRig)
	}{
		{"the plan", func(t *testing.T, r *parentRig) {
			t.Helper()
			r.details.set(func(d *fakeDetails) { d.head = fixerMerge })
			if q := r.askMerge(true, nil); !strings.Contains(q.Result, "is on GitHub already") {
				t.Errorf("the plan's answer = %s %q, want the merge on GitHub", q.State, q.Result)
			}
		}},
		{"the y", func(t *testing.T, r *parentRig) {
			t.Helper()
			asked := r.heldPlan().Asked
			r.details.set(func(d *fakeDetails) { d.head = fixerMerge })
			if q := r.heldY(asked); !strings.Contains(q.Result, "is on GitHub already") {
				t.Errorf("the y: %s %q, want the merge on GitHub", q.State, q.Result)
			}
		}},
		{"the registry's head", func(t *testing.T, r *parentRig) {
			t.Helper()
			r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = fixerMerge })
			if q := r.askMerge(true, nil); !strings.Contains(q.Result, "is on GitHub already") {
				t.Errorf("the plan's answer = %s %q, want the merge on GitHub", q.State, q.Result)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := holdMerged(t)
			tc.run(t, r)
			r.wantNoPush()
			r.wantNoHeld()
			if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
				t.Errorf("fix.held_dropped %+v over a merge on GitHub", evs)
			}
			if evs := r.eventsWith("fix.parent_pushed", "as P found it on GitHub"); len(evs) != 1 {
				t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
			}
			if _, err := os.Stat(filepath.Join(r.layout.FactoryPRWork("example/shop", 7), ciPushedFile)); err != nil {
				t.Errorf("the push is not recorded for its CI: %v", err)
			}
			if got := r.lastAttention().Why; attention.MergeDropped(got) {
				t.Errorf("attention = %q over a merge on GitHub", got)
			}
		})
	}
}

// A ref git cannot read now (a cancelled context, a clone briefly away)
// keeps the hold (H6): the push fails, and P asks again.
func TestAGitErrorReadingTheHeldRefKeepsTheHold(t *testing.T) {
	r := holdMerged(t)
	r.git.set(func(g *fakeMergeGit) { g.refReadErr = context.Canceled })
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	r.wantNoPush()
	if _, ok := r.heldRecord(); !ok {
		t.Error("the held merge went")
	}
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("fix.held_dropped %+v", evs)
	}
	if evs := r.eventsWith("fix.failed", "nothing was pushed"); len(evs) != 1 {
		t.Errorf("fix.failed %+v", r.events(0, "fix.failed"))
	}
}

// The held push fetches the base through the fix lane's one fetcher
// (fix_base.go's fetchBase, DECISIONS "The merge of T4d.1 with T4c.1: one
// fetch of a PR's base, and the seams"), as the push of a handed merge and
// the look's base check do, within fixRequestFetch: a fetch past it says
// so, naming the bound, nothing is pushed, and the merge stays held for P.
func TestTheHeldPushFetchesTheBaseThroughTheLanesOneFetcher(t *testing.T) {
	r := holdMerged(t)
	asked := r.heldPlan().Asked
	r.e.requestFetch = time.Second // fixRequestFetch, shortened
	r.git.set(func(g *fakeMergeGit) { g.gates = map[string]chan struct{}{"fetch": make(chan struct{})} })
	if q := r.heldY(asked); q.State != registry.RequestDone || q.Result != heldPushing {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	r.wantNoPush()
	if _, ok := r.heldRecord(); !ok {
		t.Error("the held merge went")
	}
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("fix.held_dropped %+v", evs)
	}
	evs := r.eventsWith("fix.failed", "the fetch of master took over 1 second")
	if len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want one that names the fetch's bound", r.events(0, "fix.failed"))
	}
	if n := strings.Count(evs[0].Text, "the fetch of master"); n != 1 { // T4d.1's merge review, P3-1: fetchBase's error as it is
		t.Errorf("fix.failed = %q: it names the fetch %d times, want once", evs[0].Text, n)
	}
}

// A held merge whose workflow objects are forged after the hold is dropped
// at the y, never pushed (the push's check and the hold's passed; the y's
// finds it).
func TestAHeldMergeWhoseObjectsAreForgedIsDroppedAtTheY(t *testing.T) {
	r := holdMerged(t)
	r.git.set(func(g *fakeMergeGit) { g.forgeFrom = g.verifies + 1 })
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	r.wantNoPush()
	r.wantDropped("is not what its name says")
}

// A fix on a PR whose head magnum's registry has as the held merge (GitHub
// took the push, and its job ended before it said so) settles it as pushed
// first (K5), as the tick and P do, and goes on: no drop, fix.parent_pushed
// with what found it.
func TestAFixSettlesAHeldMergeGitHubTookAsPushed(t *testing.T) {
	r := heldWithCalls(t)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = fixerMerge })
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = fixerMerge })
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); strings.Contains(q.Result, "the factory holds") {
		t.Errorf("the fix: %s %q, refused over a merge on GitHub", q.State, q.Result)
	}
	if evs := r.events(0, "fix.held_dropped"); len(evs) != 0 {
		t.Errorf("fix.held_dropped %+v over a merge on GitHub", evs)
	}
	if evs := r.eventsWith("fix.parent_pushed", "as a fix found it on GitHub"); len(evs) != 1 {
		t.Errorf("fix.parent_pushed %+v", r.events(0, "fix.parent_pushed"))
	}
	r.wantNoHeld()
}

// The push of a held merge runs off the loop with the fixer App's
// Workflows token: the drain for a reboot names it as that push and is not
// quiet while it runs, and once it ended the factory is quiet. `factory
// install --drain` waits for it too (its work item, and its phase pushing).
func TestTheRebootDrainNamesTheHeldMergesPushAndWaitsForIt(t *testing.T) {
	r := holdMerged(t)
	gate := r.startParkedPush("push")
	r.rebootDrain(90, engine.DrainUntilBoot, factoryBoot)
	r.tick()
	const want = "push of the held merge of example/shop#7 (Workflows token)"
	ack := r.workRecord().RebootDrain
	if ack == nil || ack.Quiet || !slices.Contains(ack.Work, want) {
		t.Errorf("acknowledgement %+v while the held merge's push runs, want not quiet, naming %q", ack, want)
	}
	close(gate)
	r.e.waitBackground()
	r.fixTick()
	if _, pushes := r.git.made(); len(pushes) != 1 {
		t.Fatalf("pushes = %v, want the held merge's", pushes)
	}
	if ack := r.workRecord().RebootDrain; ack == nil || !ack.Quiet || len(ack.Work) != 0 {
		t.Errorf("acknowledgement %+v once the push ended, want quiet", ack)
	}
}

// Under the drain the y of a held merge pushes nothing: it is refused in
// the drain's words, and the merge stays held for P after it.
func TestARebootDrainRefusesTheYOfAHeldMerge(t *testing.T) {
	r := holdMerged(t)
	asked := r.heldPlan().Asked
	r.rebootDrain(91, engine.DrainUntilBoot, factoryBoot)
	r.tick()
	q := r.heldY(asked)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "drains for a reboot") || !strings.Contains(q.Result, "stays held for P") {
		t.Errorf("the y under the drain = %s %q, want refused for the drain for a reboot", q.State, q.Result)
	}
	r.wantNoPush()
	if _, ok := r.heldRecord(); !ok {
		t.Error("the held merge went")
	}
}

// A held merge's push a stop cut runs nothing: the drain does not wait for
// it (no work item names it), and the start after the stop goes on from
// its record once the stopped daemon's lease ran out: the merge stays held,
// and P asks the push again.
func TestARebootDrainLeavesTheRowOfACutHeldPushToTheStart(t *testing.T) {
	r := holdMerged(t)
	r.heldCut()
	r.rebootDrain(92, engine.DrainUntilBoot, factoryBoot)
	r.tick()
	if ack := r.workRecord().RebootDrain; ack == nil || !ack.Quiet || len(ack.Work) != 0 {
		t.Errorf("acknowledgement %+v, want quiet: a cut push runs nothing", ack)
	}
	r.restart()
	r.clock.Add(fixLeaseSpan)
	r.fixTick()
	if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
		t.Errorf("the cut push's work is %s, want held for you", w.Phase)
	}
	if _, ok := r.heldRecord(); !ok {
		t.Error("the held merge went")
	}
	if evs := r.eventsWith("fix.ended", "a daemon restart cut it; the merge stays held for P"); len(evs) != 1 {
		t.Errorf("fix.ended %+v", r.events(0, "fix.ended"))
	}
}

// A held merge's push and a fixer's push to confirm never end each other.
// They cannot run on one PR work together (a fix is refused while a merge
// is held, and a held push needs the work held or idle), so each case
// builds the other's record by hand. A cut held push's phase is no turn's:
// the start ends it as a cut push, never as an unconfirmed fix, and leaves
// the turn's record. A turn whose unconfirmed push is settled late no more
// leaves the merge the factory holds.
func TestAHeldMergeAndAPushToConfirmOnOnePRLeaveEachOtherAlone(t *testing.T) {
	unconfirmed := func(r *parentRig, failed time.Time) {
		r.t.Helper()
		w := r.shopWork()
		if err := r.e.writeTurn(w, fixerTurn{Work: w.ID, Cycle: w.Cycle, Run: "r-other", Report: "/r/other.md", HeadBefore: headA, State: turnUnconfirmed,
			Unconfirmed: headB, Failed: failed, Settled: failed, Outcome: settledFailed, Why: "fix settle failed: push not confirmed"}); err != nil {
			r.t.Fatal(err)
		}
	}
	t.Run("a cut held push and a push to confirm", func(t *testing.T) {
		r := holdMerged(t)
		unconfirmed(r, r.clock.Now())
		r.heldCut()
		r.restart()
		r.clock.Add(fixLeaseSpan)
		r.fixTick()
		if evs := r.events(0, "fix.failed"); len(evs) != 0 {
			t.Errorf("fix.failed %+v", evs)
		}
		if tu, ok, _ := r.e.readTurn(r.shopWork()); !ok || tu.State != turnUnconfirmed || tu.Run != "r-other" {
			t.Errorf("the turn's record %+v, %v; want it as it was", tu, ok)
		}
		if _, ok := r.heldRecord(); !ok {
			t.Error("the held merge went")
		}
		if w := r.shopWork(); w.Phase != registry.PRWorkHeld {
			t.Errorf("the work is %s, want held", w.Phase)
		}
	})
	t.Run("a push settled late no more and a held merge", func(t *testing.T) {
		r := holdMerged(t)
		unconfirmed(r, r.clock.Now().Add(-fixPushKeep))
		r.fixTick()
		if evs := r.events(0, "fix.late_dropped"); len(evs) != 1 {
			t.Fatalf("fix.late_dropped %+v", r.events(0, "fix.late_dropped"))
		}
		if _, ok := r.heldRecord(); !ok {
			t.Error("the held merge went with the push to confirm")
		}
		if refs := r.git.heldRefs(); refs[r.heldRefKey()] != fixerMerge {
			t.Errorf("held refs = %v", refs)
		}
	})
}
