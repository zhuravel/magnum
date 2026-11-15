package factory

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A restart during the merge of the parent goes on from GitHub's head,
// with one merge: the record (parent.json, written before the push) of a
// merge GitHub has is the loop's, and the fixer starts from it with no
// second merge; one whose push the restart cut before it landed is made
// again from the head the claim fetches, and pushed once.
func TestARestartDuringTheParentsMergeGoesOnFromGitHubsHead(t *testing.T) {
	t.Run("a restart cut after the push", func(t *testing.T) {
		r := newParentRig(t)
		r.git.set(func(g *fakeMergeGit) { g.behind = true })
		r.copies.mu.Lock()
		r.copies.fix.moveBlock = make(chan struct{}) // the push lands, the checkout's move hangs: the restart cuts it
		r.copies.mu.Unlock()
		r.fixes.handOver(shopPR)
		w := r.queueFix(shopPR, headA)
		r.fixTick()
		r.tick()
		// The step runs off the loop: its record, then its push, land on its
		// goroutine, so the test waits for the push to reach GitHub (the
		// record is written before it) before it reads either.
		waitFor(t, "the merge's push to reach GitHub", func() bool {
			r.gh.mu.Lock()
			defer r.gh.mu.Unlock()
			return r.gh.head == parentMerge
		})
		if rec, ok := r.e.readParent(w); !ok || rec.State != parentPushing || rec.Merge != parentMerge {
			t.Fatalf("the record before the restart: %+v, %v; want the merge recorded as pushing", rec, ok)
		}
		if got, _ := r.gh.ViewPR(r.ctx, "example/shop", 7); got.HeadSHA != parentMerge {
			t.Fatalf("GitHub's head = %s, want the merge pushed", got.HeadSHA)
		}
		r.restart()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute) // the old daemon's lease runs out
		r.copies.mu.Lock()
		r.copies.fix.moveBlock = nil
		r.copies.fix.claimed.Head = parentMerge // the claim fetches GitHub's head
		r.copies.mu.Unlock()
		for range 3 {
			r.fixTick()
		}
		commits, pushes := r.git.made()
		if len(commits) != 1 || len(pushes) != 1 {
			t.Fatalf("commits %v, pushes %v; want the one merge", commits, pushes)
		}
		if turn, ok, _ := r.e.readTurn(r.work(w.ID)); !ok || turn.HeadBefore != parentMerge {
			t.Fatalf("the fixer's turn %+v, %v; want it from the merge", turn, ok)
		}
		if in := r.input(); in.MergedSHA != parentTipSHA {
			t.Errorf("the prompt names merged %q, want magnum's merge", in.MergedSHA)
		}
		if got := r.work(w.ID); got.Head != parentMerge || !slices.ContainsFunc(got.Pushed, func(p fixwork.CIPush) bool { return p.Head == parentMerge }) {
			t.Errorf("the work at %s with pushed %+v, want the merge", got.Head, got.Pushed)
		}
	})
	t.Run("a restart cut before the push", func(t *testing.T) {
		r := newParentRig(t)
		started := make(chan string, 1)
		r.git.set(func(g *fakeMergeGit) {
			g.behind = true
			g.gates = map[string]chan struct{}{"push": make(chan struct{})}
			g.started = started
		})
		r.fixes.handOver(shopPR)
		w := r.queueFix(shopPR, headA)
		r.tick()
		r.e.waitBackground()
		r.tick() // the step starts, and its push hangs
		// The step runs off the loop: the restart cancels it at once, so the
		// test waits until its push has started (its record is written before
		// it) and the restart cuts the push, never the fetch or the merge.
		select {
		case got := <-started:
			if got != "push" {
				t.Fatalf("the step waits on %s, want push", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the step's push never started")
		}
		r.restart()
		r.clock.Add(r.e.fixLeaseFor() + time.Minute)
		if rec, ok := r.e.readParent(w); !ok || rec.State != parentPushing {
			t.Fatalf("the record before the restart: %+v, %v; want the merge recorded as pushing", rec, ok)
		}
		if _, pushes := r.git.made(); len(pushes) != 0 {
			t.Fatalf("pushes %v before the restart, want none landed", pushes)
		}
		r.git.set(func(g *fakeMergeGit) { g.gates = nil })
		for range 3 {
			r.fixTick()
		}
		commits, pushes := r.git.made()
		if len(commits) != 2 || len(pushes) != 1 {
			t.Fatalf("commits %v, pushes %v; want the merge made again and pushed once", commits, pushes)
		}
		if turn, ok, _ := r.e.readTurn(r.work(w.ID)); !ok || turn.HeadBefore != parentMerge {
			t.Fatalf("the fixer's turn %+v, %v; want it from the merge", turn, ok)
		}
	})
}

// The merge of the parent runs off the loop: while its fetch, then its
// push, wait on a slow remote, a tick ends and a request is answered, the
// fixer waits (fix.waits), and `factory install --drain` sees the merge in
// the work a restart would cut.
func TestAMergeOfTheParentRunsOffTheLoop(t *testing.T) {
	r := newParentRig(t)
	started := make(chan string, 4)
	r.git.set(func(g *fakeMergeGit) {
		g.behind = true
		g.gates = map[string]chan struct{}{"fetch": make(chan struct{}), "push": make(chan struct{})}
		g.started = started
	})
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	r.tick()
	r.e.waitBackground()
	for _, what := range []string{"fetch", "push"} {
		r.tick() // a tick while the step waits returns
		select {
		case got := <-started:
			if got != what {
				t.Fatalf("the step waits on %s, want %s", got, what)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the step's %s never started", what)
		}
		r.tick()
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR, DryRun: true}); q.State != registry.RequestFailed ||
			!strings.Contains(q.Result, "a fix loop is at work") {
			t.Fatalf("a request during the %s: %s %q, want it answered", what, q.State, q.Result)
		}
		if !slices.ContainsFunc(r.e.workItems(), func(i WorkItem) bool { return i.Kind == WorkMerge && i.What == "merge of the parent of example/shop#7" }) {
			t.Fatalf("the work a restart would cut: %+v, want the merge", r.e.workItems())
		}
		if n := len(r.rt.fixerStarts()); n != 0 {
			t.Fatalf("%d fixer starts during the %s", n, what)
		}
		r.git.mu.Lock()
		close(r.git.gates[what])
		r.git.mu.Unlock()
	}
	for range 3 {
		r.fixTick()
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts after the merge, want one", n)
	}
	if evs := r.eventsWith("fix.waits", "the merge of the parent runs off the loop"); len(evs) == 0 {
		t.Errorf("fix.waits %+v, want the wait said", r.events(0, "fix.waits"))
	}
	_ = w
}

// After the daemon's merge every head the factory compares is the merge,
// and magnum's registry, which shows the head the merge was made on until
// its next poll, is read as the loop's own either way (S3 of T4c.1's
// brief): a start refused for a retry after the merge (the key off, then
// on) is not dropped by J1's first-cycle check, whether the registry shows
// the old head or the merge; and the merge is no push of yours.
func TestAfterTheDaemonsMergeEveryHeadTheFactoryComparesIsTheMerge(t *testing.T) {
	for _, registryHead := range []string{headA, parentMerge} {
		t.Run("magnum's registry at "+registryHead[:7], func(t *testing.T) {
			r := newParentRig(t)
			r.git.set(func(g *fakeMergeGit) { g.behind = true })
			hold := func(err error) {
				r.rt.mu.Lock()
				defer r.rt.mu.Unlock()
				r.rt.fixer.startErr = err
			}
			hold(&runtime.WaitError{Who: "memory", What: "the Mac's memory is low"}) // the merge done, the fixer's start waits
			r.fixes.handOver(shopPR)
			w := r.queueFix(shopPR, headA)
			for range 3 {
				r.fixTick()
			}
			if got := r.work(w.ID); got.Head != parentMerge {
				t.Fatalf("after the merge the work is at %s, want the merge", got.Head)
			}
			r.cfg.Factory.Fix = config.FactoryFixOff // the key goes off before the fixer's turn
			r.tick()
			if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Head != parentMerge {
				t.Fatalf("with the key off the work is %s at %s, want queued at the merge", got.Phase, got.Head)
			}
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = registryHead })
			r.cfg.Factory.Fix = config.FactoryFixOn
			hold(nil)
			for range 3 {
				r.fixTick()
			}
			if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
				t.Fatalf("fix.dropped %+v: J1 took the merge for a move of the PR", evs)
			}
			if turn, ok, _ := r.e.readTurn(r.work(w.ID)); !ok || turn.HeadBefore != parentMerge {
				t.Fatalf("the turn %+v, %v; want the fixer from the merge", turn, ok)
			}
			if commits, _ := r.git.made(); len(commits) != 1 {
				t.Fatalf("commits %v, want one merge", commits)
			}
		})
	}
}

// daemonsMergeStartsCI is the row "the daemon's merge of the parent" of
// TestAPushMagnumMadeStartsTheCIWorkflowOnceAfterAGrace (S1 of T4c.1's
// brief): the daemon's merge is noted once git push returns, and while
// magnum's registry still shows the head it was made on the start waits for
// magnum's poll (S3), then starts at the merge, once, after the grace.
func daemonsMergeStartsCI(t *testing.T) {
	r := newParentRig(t)
	ci := r.withCIDispatch()
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	r.start()
	r.wantCIStartAt(ci, parentMerge, headA)
}

// handedMergeStartsCI is the row "the handed merge's push": the settle
// confirms the daemon's push of the fixer's merge and notes it as any push.
func handedMergeStartsCI(t *testing.T) {
	r := merging(t)
	ci := r.withCIDispatch()
	r.handedConflict(nil)
	r.fixTick()
	r.fixTick()
	if _, pushes := r.git.made(); len(pushes) != 1 {
		t.Fatalf("pushes %v, want the handed merge's", pushes)
	}
	r.wantCIStartAt(ci, fixerMerge, "")
}

// heldMergeStartsCI is the row "the held merge's push" (T4c.2): the push
// of a merge held for your y is noted once GitHub has it, and while
// magnum's registry still shows the head the merge was made on the start
// waits for magnum's poll, then starts at the merge, once, after the grace.
func heldMergeStartsCI(t *testing.T) {
	r := holdMerged(t)
	ci := r.withCIDispatch()
	if q := r.heldY(r.heldPlan().Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	if _, pushes := r.git.made(); len(pushes) != 1 {
		t.Fatalf("pushes %v, want the held merge's", pushes)
	}
	r.wantCIStartAt(ci, fixerMerge, headA)
}

// The CI workflow after the daemon's merge of the parent waits while
// magnum's registry still shows the head the merge moved the PR from
// (CIPush.From), for magnum's poll to record the push. That wait has a
// bound (P3-3 of T4c.1's review): before ciPushUnseen the record waits;
// past it, one fix.push_ci_unseen names the push and the wait, and the
// record drops, so a stalled poll of magnum's never leaves the merge's CI
// unstarted in silence.
func TestTheWaitForMagnumsPollOfAPushHasABound(t *testing.T) {
	r := newParentRig(t)
	ci := r.withCIDispatch()
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	r.start()
	pushed := filepath.Join(r.layout.FactoryPRWork("example/shop", 7), ciPushedFile)
	r.clock.Add(ciPushUnseen - time.Minute)
	r.fixTick()
	if _, err := os.Stat(pushed); err != nil {
		t.Fatalf("the push's record before the bound: %v, want it waiting", err)
	}
	if evs := r.events(0, "fix.push_ci_unseen"); len(evs) != 0 {
		t.Fatalf("fix.push_ci_unseen %+v before the bound", evs)
	}
	r.clock.Add(time.Minute)
	r.fixTick()
	r.fixTick()
	const want = "example/shop#7: the factory pushed e7e7e7e 30 minutes ago, and magnum's registry still shows the PR at aaaaaaa, the head the " +
		"push moved it from: magnum's poll did not record the push, so the factory starts no ci.yml for it"
	if evs := r.events(0, "fix.push_ci_unseen"); len(evs) != 1 || evs[0].Text != want {
		t.Errorf("fix.push_ci_unseen %+v, want one %q", evs, want)
	}
	if _, err := os.Stat(pushed); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the push's record past the bound: %v, want it dropped", err)
	}
	if calls := ci.callsOf("dispatch:"); len(calls) != 0 {
		t.Errorf("dispatched %q", calls)
	}
}

// withCIDispatch gives the shop PR's repository ci_dispatch = "ci.yml"
// and the rig a CI reader, which it returns.
func (r *parentRig) withCIDispatch() *fakeCI {
	ci := &fakeCI{}
	r.e.d.CI, r.deps.CI = ci, ci
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml"})
	return ci
}

// wantCIStartAt checks that the factory's push of head starts ci.yml on
// the PR's branch after the grace, once, and not while magnum's registry
// still shows from (the head the push moved the PR from; "" for none).
func (r *parentRig) wantCIStartAt(ci *fakeCI, head, from string) {
	r.t.Helper()
	r.fixTick()
	if calls := ci.callsOf("dispatch:"); len(calls) != 0 {
		r.t.Fatalf("dispatched %q within the grace", calls)
	}
	r.clock.Add(ciPushGrace)
	if from != "" {
		r.fixTick()
		if calls := ci.callsOf("dispatch:"); len(calls) != 0 {
			r.t.Fatalf("dispatched %q while magnum's registry shows the head the merge was made on", calls)
		}
	}
	r.fixes.setCI(func(c *FixCIPR) {
		c.PR.HeadSHA = head
		c.Files = store.PRFiles{HeadSHA: head, Paths: []string{"app/models/offer.rb"}}
		c.Listed = true
	})
	r.fixTick()
	r.fixTick()
	if calls := ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		r.t.Fatalf("dispatches = %q, want ci.yml at %s once", calls, head[:7])
	}
	if s := r.shopWork().CIDispatch; s.Head != head {
		r.t.Errorf("the start's record = %+v, want %s", s, head[:7])
	}
}

// workItems are the work a restart would cut, as work.json records it.
func (e *Engine) workItems() []WorkItem {
	e.workMu.Lock()
	defer e.workMu.Unlock()
	var out []WorkItem
	for _, k := range slices.Sorted(maps.Keys(e.work)) {
		out = append(out, e.work[k])
	}
	return out
}

// shopWork is the shop PR's fix work.
func (r *parentRig) shopWork() registry.PRWork {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}
