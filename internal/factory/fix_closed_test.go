package factory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// closes makes shopPR read state (GHMerged, GHClosed) in magnum's registry,
// with the work's checkout reserved as its claim left it.
func (r *localFixRig) closes(w registry.PRWork, state string) {
	r.magnum.mu.Lock()
	r.magnum.prs = map[PRRef]PRState{shopPR: {Ref: shopPR, Found: true, DaemonUp: true, GHState: state, Head: headA}}
	r.magnum.mu.Unlock()
	r.copies.mu.Lock()
	r.copies.fix.reserved = []FixReservation{{WorkID: w.ID, Checkout: "fix-example/shop#7", PerPR: true, Repo: w.Repo, Number: w.Number}}
	r.copies.mu.Unlock()
}

// asksOf are the kinds of the requests the lane wrote to magnum.
func (r *localFixRig) asksOf() (kinds []string) {
	r.reqs.mu.Lock()
	defer r.reqs.mu.Unlock()
	for _, q := range r.reqs.reqs {
		kinds = append(kinds, q.kind)
	}
	return kinds
}

// parksOf are the works whose fixer was parked.
func (r *localFixRig) parksOf() []int64 {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	return slices.Clone(r.rt.fixer.parks)
}

// wantEnded checks that PR work w's loop ended with its PR (why): idle, its
// record ended, no lease, no live fixer, its checkout let go, and one
// fix.ended that begins with why and the phase it ended in.
func (r *localFixRig) wantEnded(w registry.PRWork, why, phase string) {
	r.t.Helper()
	got := r.work(w.ID)
	if got.Phase != registry.PRWorkIdle || got.LeaseHolder != "" {
		r.t.Errorf("the loop is %s with the lease of %q, want idle and none", got.Phase, got.LeaseHolder)
	}
	if l := r.loop(w.ID); l.Ended != "ended" {
		r.t.Errorf("the loop record ended %q, want ended", l.Ended)
	}
	r.rt.mu.Lock()
	run, live := r.rt.fixer.live[w.ID]
	r.rt.mu.Unlock()
	if live {
		r.t.Errorf("the fixer's pane lives on (run %s)", run)
	}
	r.copies.mu.Lock()
	released := slices.Contains(r.copies.fix.released, w.ID)
	r.copies.mu.Unlock()
	if !released {
		r.t.Error("the checkout was not let go")
	}
	want := fmt.Sprintf("example/shop#7: the fix loop ends: %s (%s, cycle 1 of 3)", why, phase)
	if evs := r.events(0, "fix.ended"); len(evs) != 1 || !strings.HasPrefix(evs[0].Text, want) {
		r.t.Errorf("fix.ended events %+v, want one that begins with %q", evs, want)
	}
}

// A loop at work ends when its PR merges or closes (a PR merged at 15:40
// and its loop ran a local round, a 33 minute fixer turn, another round and
// a failed push until 16:48): the fixer at work is interrupted and parked,
// the local round in flight is cancelled, the re-review asked of magnum is
// taken back, and the checkout goes.
func TestALoopAtWorkEndsWhenItsPRMerges(t *testing.T) {
	for state, why := range map[string]string{store.GHMerged: "the PR merged", store.GHClosed: "the PR closed"} {
		t.Run(state+", the fixer at work", func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.e.d.Runtime = &busyFixer{fakeRuntime: r.rt}
			r.closes(w, state)
			r.tick()
			if st, err := r.rt.FixerRun(r.ctx, run); err != nil || st.State != store.RunAbandoned {
				t.Errorf("the fixer's run is %+v, %v; want abandoned", st, err)
			}
			r.wantEnded(w, why, registry.PRWorkFixing)
		})
		t.Run(state+", a local round at work", func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			block := make(chan struct{})
			r.review.block = block
			t.Cleanup(func() { close(block) }) // a round nothing cancelled fails the test, never hangs it
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.head = headB
			r.report(run, []string{headB[:7]})
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.tick()
			r.tick()
			if n := len(r.review.calls()); n > 1 || r.work(w.ID).Phase != registry.PRWorkLocalReview {
				t.Fatalf("%d local rounds in phase %s, want the first at work", n, r.work(w.ID).Phase)
			}
			r.closes(w, state)
			r.tick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
				t.Fatalf("the loop is %s after its PR's end, want idle", got)
			}
			r.e.waitBackground() // the round ends by its cancel: nothing frees its block
			r.tick()
			if n := len(r.review.calls()); n > 1 {
				t.Errorf("%d local rounds, want no second", n)
			}
			r.wantEnded(w, why, registry.PRWorkLocalReview)
		})
		t.Run(state+", magnum's re-review asked", func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			w, _ := r.pushedTurnOf()
			r.inReview(w)
			r.closes(w, state)
			r.tick()
			r.wantEnded(w, why, registry.PRWorkReviewing)
			if kinds := r.asksOf(); !slices.Equal(kinds, []string{"review", "abort"}) {
				t.Errorf("magnum was asked %v, want the re-review and its abort", kinds)
			}
			if evs := r.eventsWith("fix.ended", "magnum is asked to take back its re-review"); len(evs) != 1 {
				t.Errorf("fix.ended %+v does not say the re-review is taken back", r.events(0, "fix.ended"))
			}
		})
	}
}

// pushedTurnOf is a loop with no local round whose fixer pushed headB.
func (r *localFixRig) pushedTurnOf() (registry.PRWork, string) {
	r.t.Helper()
	r.e.d.Review = nil
	return r.pushedTurn()
}

// A re-review whose round ended already is not taken back: magnum would
// refuse the abort, a failed request for nothing.
func TestALoopEndedByAMergeTakesBackNoReReviewThatEnded(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, _ := r.pushedTurnOf()
	ref := r.inReview(w)
	r.fixes.endReReview(ref, pipeline.OutcomeClosed, "")
	r.closes(w, store.GHMerged)
	r.tick()
	r.wantEnded(w, "the PR merged", registry.PRWorkReviewing)
	if kinds := r.asksOf(); !slices.Equal(kinds, []string{"review"}) {
		t.Errorf("magnum was asked %v, want no abort of a round that ended", kinds)
	}
}

// Nothing of a loop a merge ended waits on you: no alert, no attention
// raised on the PR, no autofix hold (a closed PR may open again), in the
// tick it ends and in the hour after.
func TestALoopEndedByAMergeRaisesNoAlertAndSetsNoHold(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	r.e.d.Runtime = &busyFixer{fakeRuntime: r.rt}
	r.closes(w, store.GHMerged)
	r.tick()
	r.wantEnded(w, "the PR merged", registry.PRWorkFixing)
	r.copies.mu.Lock()
	r.copies.fix.reserved = nil
	r.copies.mu.Unlock()
	for range 13 {
		r.clock.Add(5 * time.Minute)
		r.fixTick()
	}
	if evs := r.events(0, "alert"); len(evs) != 0 {
		t.Errorf("alerts %+v, want none", evs)
	}
	for _, kind := range []string{"fix.failed", "fix.stopped", "fix.needs_you", "fix.attention"} {
		if evs := r.events(0, kind); len(evs) != 0 {
			t.Errorf("%s %+v, want none", kind, evs)
		}
	}
	if h := r.work(w.ID).Ledger.Stopped; h != nil {
		t.Errorf("autofix is held: %+v", h)
	}
	if kinds := r.asksOf(); len(kinds) != 0 {
		t.Errorf("magnum was asked %v, want nothing", kinds)
	}
	if evs := r.events(0, "fix.ended"); len(evs) != 1 {
		t.Errorf("fix.ended %+v, want one", evs)
	}
}

// A fixer still at work after the interrupt keeps its loop, untended (its
// cut run is no failure to tell you of), and is stopped again at the
// release debt's backoff, not at each tick: the stop waits for the agent,
// and the loop with it.
func TestALoopWhoseFixerStaysAtWorkAfterTheMergeIsStoppedAgain(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	busy := &busyFixer{fakeRuntime: r.rt, still: true}
	r.e.d.Runtime = busy
	r.closes(w, store.GHMerged)
	r.tick()
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s while its fixer works on, want fixing", got)
	}
	r.copies.mu.Lock()
	released := len(r.copies.fix.released)
	r.copies.mu.Unlock()
	if released != 0 {
		t.Errorf("%d releases of a checkout its fixer works in, want none", released)
	}
	if evs := r.events(0, "fix.release"); len(evs) != 1 || !strings.Contains(evs[0].Text, "its loop is stopped again") {
		t.Errorf("fix.release %+v, want one that says the stop is tried again", evs)
	}
	busy.still = false
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Errorf("the loop is %s before the next try is due, want fixing", got)
	}
	r.clock.Add(2 * time.Minute)
	r.tick()
	r.wantEnded(w, "the PR merged", registry.PRWorkFixing)
	if evs := r.events(0, "alert"); len(evs) != 0 {
		t.Errorf("alerts %+v, want none", evs)
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Errorf("fix.failed %+v, want none", evs)
	}
}

// You in the fixer's pane between two turns are not thrown out of it: the
// loop ends, and the park waits until you left, as at any end of a loop.
func TestALoopEndedByAMergeWaitsToParkThePaneYouAreIn(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.rt.mu.Lock()
	r.rt.fixer.you = true
	r.rt.mu.Unlock()
	r.closes(w, store.GHMerged)
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want idle", got)
	}
	if n := r.parksOf(); len(n) != 0 {
		t.Fatalf("parks %v while you are in the pane, want none", n)
	}
	r.rt.mu.Lock()
	r.rt.fixer.you = false
	r.rt.mu.Unlock()
	r.tick()
	if n := r.parksOf(); !slices.Equal(n, []int64{w.ID}) {
		t.Errorf("parks %v once you left, want the fixer's", n)
	}
	r.wantEnded(w, "the PR merged", registry.PRWorkFixing)
}

// A merge while the loop's claim still runs cancels the claim; the
// checkout goes once it ended.
func TestALoopEndedByAMergeCancelsItsClaim(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.fixes.handOver(shopPR)
	r.copies.mu.Lock()
	block := make(chan struct{})
	r.copies.fix.block = block
	r.copies.mu.Unlock()
	t.Cleanup(func() { close(block) }) // a claim nothing cancelled fails the test, never hangs it
	w := r.queueFix(shopPR, headA)
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s, want fixing with its claim at work", got)
	}
	r.closes(w, store.GHMerged)
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the loop is %s after its PR merged, want idle", got)
	}
	r.e.waitBackground() // the claim ends by its cancel: nothing frees its block
	r.tick()
	r.wantEnded(w, "the PR merged", registry.PRWorkFixing)
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on a merged PR", n)
	}
}

// A PR magnum's registry has open, or cannot say, keeps its loop.
func TestALoopOfAnOpenPRRunsOn(t *testing.T) {
	for name, state := range map[string]string{"open": store.GHOpen, "not said": ""} {
		t.Run(name, func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			w, _ := r.fixerAtWork(r.fixes, shopPR)
			r.closes(w, state)
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
				t.Errorf("the loop is %s, want fixing", got)
			}
		})
	}
	t.Run("the read fails", func(t *testing.T) {
		r := newLocalFixRig(t, cleanRound)
		w, _ := r.fixerAtWork(r.fixes, shopPR)
		r.closes(w, store.GHMerged)
		r.magnum.mu.Lock()
		r.magnum.prErr = fmt.Errorf("the registry is locked")
		r.magnum.mu.Unlock()
		r.fixTick()
		if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
			t.Errorf("the loop is %s, want fixing", got)
		}
	})
}

// The commits the fixer of a merged PR made and did not push are kept as
// the stop keeps them: under a ref of the main clone, on the PR's ledger,
// and named by fix.ended with the command that takes them (real git).
func TestALoopEndedByAMergeKeepsItsUnpushedCommits(t *testing.T) {
	k := newKeptRig(t)
	k.h.e.d.Fixes = newFakeMagnumFixes(k.r.reg)
	k.h.e.d.Magnum = &fakeMagnum{prs: map[PRRef]PRState{k.pr: {Ref: k.pr, Found: true, GHState: store.GHMerged}}}
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	k.h.e.payFixDebts(k.h.ctx) // the tick's release pass comes before the lane: it leaves the loop to it
	if got := k.r.keptRefs(k.clone); got != "" {
		t.Fatalf("the release pass kept %q of a loop at work, want it left to the lane", got)
	}
	k.h.e.fixLane(k.h.ctx)
	ref := fixKeptRef(5, mine)
	words := fmt.Sprintf("; 1 commit on no remote is kept as %s in %s for at least 14 days and until 14 days after the PR closes: `git -C %s cherry-pick %s` takes it",
		ref, k.clone, k.clone, mine)
	if evs := k.h.events(0, "fix.ended"); len(evs) != 1 || !strings.HasSuffix(evs[0].Text, words) {
		t.Fatalf("fix.ended %+v\nwant one that ends with %q", evs, words)
	}
	if got := k.r.ref(k.clone, ref); got != mine {
		t.Errorf("%s = %q, want the fixer's commit %s", ref, got, mine)
	}
	want := fixwork.KeptCommit{Ref: ref, SHA: mine, Commits: 1, Clone: k.clone, At: k.r.clock.Now().UTC()}
	if got := k.kept(); len(got) != 1 || got[0] != want {
		t.Errorf("the ledger's kept commits = %+v, want %+v", got, want)
	}
	if got := k.r.work(k.w.ID).Phase; got != registry.PRWorkIdle {
		t.Errorf("the loop is %s, want idle", got)
	}
	if res, err := k.r.c.FixReserved(k.r.ctx); err != nil || len(res) != 0 {
		t.Errorf("checkouts reserved %+v, %v; want none", res, err)
	}
}

// keepsOnCancel answers a claim cut short with the commit it kept before
// its switch, as copySet.ClaimFix does.
type keepsOnCancel struct {
	*fakeCopies
	kept fixwork.KeptCommit
}

func (k keepsOnCancel) ClaimFix(ctx context.Context, w registry.PRWork) (FixCheckout, error) {
	fc, err := k.fakeCopies.ClaimFix(ctx, w)
	if err != nil {
		fc.Kept = []fixwork.KeptCommit{k.kept}
	}
	return fc, err
}

// A claim the loop's end cancelled is taken once it ended, with no checkout
// reserved for the PR too (it let its old one go and had none yet): what it
// kept is recorded and said at the next tick. Nobody took it, and the
// hourly pass left the PR alone for good, waiting for it.
func TestAClaimCancelledWithNoCheckoutStillSaysWhatItKept(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.fixes.handOver(shopPR)
	kept := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: shopClone, At: t0}
	block := make(chan struct{})
	t.Cleanup(func() { close(block) }) // a claim nothing cancelled fails the test, never hangs it
	r.copies.mu.Lock()
	r.copies.fix.block = block
	r.copies.fix.clone = shopClone
	r.copies.fix.keptRefs = map[string][]string{shopClone: {kept.Ref}}
	r.copies.mu.Unlock()
	r.e.d.Copies = keepsOnCancel{r.copies, kept}
	w := r.queueFix(shopPR, headA)
	r.tick()
	r.closes(w, store.GHMerged)
	r.copies.mu.Lock()
	r.copies.fix.reserved = nil
	r.copies.mu.Unlock()
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the loop is %s after its PR merged, want idle", got)
	}
	r.e.waitBackground() // the claim ends by its cancel
	r.tick()
	if got := r.work(w.ID).Ledger.Kept; len(got) != 1 || got[0] != kept {
		t.Errorf("the ledger's kept commits = %+v, want %+v", got, kept)
	}
	if n := len(r.events(0, "fix.kept")); n != 1 {
		t.Errorf("%d fix.kept events, want one", n)
	}
	if r.e.keptAsideNow(w.ID) {
		t.Error("the hourly pass still leaves the PR alone")
	}
}

// A loop whose stop is owed (its fixer worked on past the interrupt) is not
// tended while magnum's registry does not read, and the debt keeps its
// backoff: its cut run would read as the fixer's failure and alert you.
func TestAFailedReadTendsNoLoopWhoseStopIsOwed(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	busy := &busyFixer{fakeRuntime: r.rt, still: true}
	r.e.d.Runtime = busy
	r.closes(w, store.GHMerged)
	r.tick()
	owed := r.e.fixDebts[w.ID]
	if owed == nil {
		t.Fatal("no stop is owed after a stop that failed")
	}
	reads := func(err error) {
		r.magnum.mu.Lock()
		defer r.magnum.mu.Unlock()
		r.magnum.prErr = err
	}
	reads(fmt.Errorf("the registry is locked"))
	r.tick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the loop is %s after a failed read, want fixing, untended", got)
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Errorf("fix.failed %+v, want none", evs)
	}
	if r.e.fixDebts[w.ID] != owed {
		t.Error("a failed read dropped the owed stop and its backoff")
	}
	reads(nil)
	busy.still = false
	r.clock.Add(2 * time.Minute)
	r.tick()
	r.wantEnded(w, "the PR merged", registry.PRWorkFixing)
	if evs := r.events(0, "alert"); len(evs) != 0 {
		t.Errorf("alerts %+v, want none", evs)
	}
	if r.e.fixDebts[w.ID] != nil {
		t.Error("the stop is still owed after the loop ended")
	}
}

// A release owed of an ended loop's checkout keeps its backoff over a
// failed read of magnum's registry too.
func TestAFailedReadKeepsAnOwedRelease(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	r.closes(w, store.GHMerged)
	r.copies.mu.Lock()
	r.copies.fix.releaseErr = fmt.Errorf("a pane works in it")
	r.copies.mu.Unlock()
	r.tick()
	owed := r.e.fixDebts[w.ID]
	if owed == nil {
		t.Fatal("no release is owed after one that failed")
	}
	r.magnum.mu.Lock()
	r.magnum.prErr = fmt.Errorf("the registry is locked")
	r.magnum.mu.Unlock()
	r.tick()
	if r.e.fixDebts[w.ID] != owed {
		t.Error("a failed read dropped the owed release and its backoff")
	}
}
