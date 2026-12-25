package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// A main clone moved to another path takes its kept refs with it: the
// record names the present clone from the next pass on (status named `git
// -C <old path>`, a command that fails), with its time and no second
// fix.kept (real git: the clone's folder renamed, found by its origin).
func TestAKeptCommitOfAMovedCloneNamesThePresentClone(t *testing.T) {
	k := newKeptRig(t)
	k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	if _, err := k.h.e.stopFix(k.h.ctx, k.pr); err != nil {
		t.Fatal(err)
	}
	before := k.kept()
	if len(before) != 1 || before[0].Clone != k.clone {
		t.Fatalf("the ledger's kept commits after the stop = %+v, want one in %s", before, k.clone)
	}
	moved := filepath.Join(k.r.root, "example-shop")
	if err := os.Rename(k.clone, moved); err != nil {
		t.Fatal(err)
	}
	k.r.origins[moved] = k.r.origins[k.clone]
	k.prune()
	want := before[0]
	want.Clone = moved
	if got := k.kept(); len(got) != 1 || got[0] != want {
		t.Fatalf("the ledger's kept commits after the clone moved = %+v, want %+v", got, want)
	}
	if n := len(k.h.events(0, "fix.kept")); n != 1 {
		t.Errorf("%d fix.kept events, want the stop's alone", n)
	}
}

// Only a record whose clone is gone, and whose ref the present clone has,
// moves: one of a clone that is there or does not read, and one whose ref
// the present clone lacks (its drive unplugged), stay as they are.
func TestAKeptCommitMovesOnlyFromAGoneCloneToOneThatHasItsRef(t *testing.T) {
	h := newHarness(t, func(d *Deps) { d.Magnum = &fakeMagnum{} })
	w, err := h.reg.EnsurePRWork(h.ctx, "example/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	gone := fixwork.KeptCommit{Ref: fixKeptRef(7, headA), SHA: headA, Commits: 1, Clone: "/clones/old", At: t0}
	there := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: "/clones/other", At: t0}
	away := fixwork.KeptCommit{Ref: fixKeptRef(7, headC), SHA: headC, Commits: 1, Clone: "/Volumes/Away/shop", At: t0}
	unread := fixwork.KeptCommit{Ref: fixKeptRef(7, headD), SHA: headD, Commits: 1, Clone: "/clones/unread", At: t0}
	h.e.noteKept(h.ctx, w, []fixwork.KeptCommit{gone, there, away, unread})
	h.copies.mu.Lock()
	h.copies.fix.clone = "/clones/new"
	h.copies.fix.keptRefs = map[string][]string{
		"/clones/new":   {gone.Ref, there.Ref, unread.Ref},
		"/clones/other": {there.Ref},
	}
	h.copies.mu.Unlock()
	h.e.d.Copies = unreadClone{Copies: h.copies, clone: unread.Clone}
	h.e.pruneKept(h.ctx, h.clock.Now())
	gone.Clone = "/clones/new"
	cur, err := h.reg.PRWorkByID(h.ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []fixwork.KeptCommit{gone, there, away, unread}
	if len(cur.Ledger.Kept) != len(want) {
		t.Fatalf("the ledger's kept commits = %+v, want %+v", cur.Ledger.Kept, want)
	}
	for i := range want {
		if cur.Ledger.Kept[i] != want[i] {
			t.Errorf("kept commit %d = %+v, want %+v", i, cur.Ledger.Kept[i], want[i])
		}
	}
}

// unreadClone is copies whose clone does not read: it is there, and git
// fails on it.
type unreadClone struct {
	Copies
	clone string
}

func (u unreadClone) FixKeptRefs(ctx context.Context, clone string) ([]string, bool, error) {
	if clone == u.clone {
		return nil, false, errors.New("git: exit status 128")
	}
	return u.Copies.FixKeptRefs(ctx, clone)
}

// The hourly pass leaves a PR alone while its claim runs off the loop: the
// claim made the ref and has not said it yet, and the pass said it first,
// with git's count and no time, which the claim's note then replaced
// without a word.
func TestTheKeptPassLeavesAPRAloneWhileItsClaimRuns(t *testing.T) {
	r := newSettleRig(t)
	r.e.d.Magnum = &fakeMagnum{}
	r.fixes.handOver(shopPR)
	block := make(chan struct{})
	kept := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: shopClone, At: t0}
	r.copies.mu.Lock()
	r.copies.fix.block = block
	r.copies.fix.claimed.Kept = []fixwork.KeptCommit{kept}
	r.copies.fix.clone = shopClone
	r.copies.fix.keptRefs = map[string][]string{shopClone: {kept.Ref}}
	r.copies.fix.keptRead = map[string]fixwork.KeptCommit{kept.Ref: {Ref: kept.Ref, SHA: headB, Commits: 3, Clone: shopClone}}
	r.copies.mu.Unlock()
	w := r.queueFix(shopPR, headA)
	r.tick()
	r.e.keptPruned = r.clock.Now().Add(-pruneEvery)
	r.e.pruneKept(r.ctx, r.clock.Now())
	if got := r.work(w.ID).Ledger.Kept; len(got) != 0 {
		t.Errorf("the pass recorded %+v while the claim ran, want nothing", got)
	}
	close(block)
	r.e.waitBackground()
	r.e.keptPruned = r.clock.Now().Add(-pruneEvery)
	r.e.pruneKept(r.ctx, r.clock.Now()) // the claim ended, and the loop has not taken its answer
	r.fixTick()
	wantKeptOnce(t, r, w, kept)
}

// So it does while a move of the checkout runs off the loop, one whose loop
// ended meanwhile included, and until what the move kept is recorded.
func TestTheKeptPassLeavesAPRAloneWhileAMoveRuns(t *testing.T) {
	for name, ended := range map[string]bool{"the loop at work": false, "its loop ended": true} {
		t.Run(name, func(t *testing.T) {
			r := newSettleRig(t)
			r.e.d.Magnum = &fakeMagnum{}
			w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			kept := fixwork.KeptCommit{Ref: fixKeptRef(7, headB), SHA: headB, Commits: 1, Clone: shopClone, At: t0}
			r.copies.mu.Lock()
			r.copies.fix.clone = shopClone
			r.copies.fix.keptRefs = map[string][]string{shopClone: {kept.Ref}}
			r.copies.fix.keptRead = map[string]fixwork.KeptCommit{kept.Ref: {Ref: kept.Ref, SHA: headB, Commits: 3, Clone: shopClone}}
			r.copies.mu.Unlock()
			block := make(chan struct{})
			r.e.goParent(w, jobCarry, headA, "moves the checkout", func(context.Context, *parentJob) error {
				<-block
				r.e.keptAfter(w, []fixwork.KeptCommit{kept})
				return nil
			})
			if ended {
				r.e.dropParent(w)
			}
			r.e.pruneKept(r.ctx, r.clock.Now())
			if got := r.work(w.ID).Ledger.Kept; len(got) != 0 {
				t.Errorf("the pass recorded %+v while the move ran, want nothing", got)
			}
			close(block)
			r.e.waitBackground()
			r.e.keptPruned = r.clock.Now().Add(-pruneEvery)
			r.e.pruneKept(r.ctx, r.clock.Now()) // the move's note waits for the next tick
			r.e.noteKeptAfter(r.ctx)
			wantKeptOnce(t, r, w, kept)
			r.e.keptPruned = r.clock.Now().Add(-pruneEvery)
			r.e.pruneKept(r.ctx, r.clock.Now()) // and the pass reads the PR again
			wantKeptOnce(t, r, w, kept)
		})
	}
}

// wantKeptOnce checks that PR work w's ledger lists kept alone, said once in
// its own words.
func wantKeptOnce(t *testing.T, r *settleRig, w registry.PRWork, kept fixwork.KeptCommit) {
	t.Helper()
	if got := r.work(w.ID).Ledger.Kept; len(got) != 1 || got[0] != kept {
		t.Errorf("the ledger's kept commits = %+v, want the keep's own %+v", got, kept)
	}
	if evs := r.events(0, "fix.kept"); len(evs) != 1 || evs[0].Text != workKey(w)+": "+kept.Words() {
		t.Errorf("fix.kept %+v, want one that says %q", evs, kept.Words())
	}
}
