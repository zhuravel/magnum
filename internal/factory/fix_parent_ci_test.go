package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// ciMergeRig is the CI rig with the merge of the parent wired, as the
// parent rig wires it.
type ciMergeRig struct {
	*ciRig
	git     *fakeMergeGit
	details *fakeDetails
	pushes  *fakePushes
}

func newCIMergeRig(t *testing.T) *ciMergeRig {
	t.Helper()
	r := &ciMergeRig{ciRig: newCIRig(t), details: &fakeDetails{base: "master", tip: parentTipSHA}, pushes: &fakePushes{}}
	r.git = newFakeMergeGit(r.gh, func() string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.head
	})
	r.e.d.MergeGit, r.e.d.Details, r.e.d.Pushes = r.git, r.details, r.pushes
	r.deps.MergeGit, r.deps.Details, r.deps.Pushes = r.git, r.details, r.pushes
	r.copies.fix.claimed.MainClone = "/clones/shop"
	return r
}

// ciFixAtWork asks the CI fix and runs the ticks until its fixer's turn
// went out (its claim, the merge of the parent off the loop).
func (r *ciMergeRig) ciFixAtWork() (registry.PRWork, string) {
	r.t.Helper()
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		r.t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	for range 3 {
		r.fixTick()
	}
	return r.turnOf(r.shopWork().ID)
}

// A CI fix's first cycle merges a base tip the head lacks before its
// fixer starts, as every loop's first cycle does (N2 of T4b's brief
// check): the daemon's merge, then the fixer in CI-only mode, its CI file
// beside its report and `magnum push --ci`, the prompt naming magnum's
// merge.
func TestACIFixMergesTheParentFirstThenNamesCIFailuresInThePrompt(t *testing.T) {
	r := newCIMergeRig(t)
	r.git.set(func(g *fakeMergeGit) { g.behind = true })
	r.ciFixAtWork()
	if commits, pushes := r.git.made(); len(commits) != 1 || len(pushes) != 1 {
		t.Fatalf("commits %v, pushes %v; want the daemon's merge first", commits, pushes)
	}
	s := r.rt.fixerStarts()
	if len(s) != 1 {
		t.Fatalf("%d fixer starts", len(s))
	}
	in := s[0].Input
	if !in.CIOnly || s[0].CI != fixwork.CIFailuresFile || !strings.HasSuffix(in.PushCommand, " --ci") || in.MergedSHA != parentTipSHA ||
		in.MergedBase != "master" {
		t.Fatalf("the CI fix's prompt: CI-only %v, file %q, push %q, merged %q at %q", in.CIOnly, s[0].CI, in.PushCommand, in.MergedBase, in.MergedSHA)
	}
}

// A CI fixer that says it cannot on the daemon's merge of the parent keeps
// its class word beside the merge: the CI record's start takes the merged
// outcome (Pushed, the merge) with the class, and the loop ends quietly
// naming both. A merge the daemon could not push goes to you as any
// loop's does, though the CI fix ends quietly.
func TestACIFixThatCannotOnTheParentsMergeKeepsItsClass(t *testing.T) {
	t.Run("merged", func(t *testing.T) {
		r := newCIMergeRig(t)
		r.git.set(func(g *fakeMergeGit) { g.behind = true })
		w, run := r.ciFixAtWork()
		r.report(run, nil, "101 ci: not fixed. flaky: rspec passes when run again")
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		s := r.shopWork().CIFix.AtHead(headA)
		if s.Outcome != fixwork.CIOutcomeMerged || s.Why != "flaky" || s.Pushed != parentMerge {
			t.Fatalf("the CI fix's record %+v, want merged with its class and the merge", s)
		}
		if evs := r.eventsWith("fix.ended", "on magnum's merge of the parent e7e7e7e"); len(evs) != 1 {
			t.Fatalf("fix.ended %+v", r.events(0, "fix.ended"))
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
			t.Fatalf("the CI fix's loop is %s, want ended quietly", got.Phase)
		}
	})
	t.Run("the merge refused", func(t *testing.T) {
		r := newCIMergeRig(t)
		r.onBranch("main", "main")
		r.git.set(func(g *fakeMergeGit) { g.behind = true })
		w, run := r.ciFixAtWork()
		r.report(run, nil, "101 ci: not fixed. flaky: rspec passes when run again")
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		if evs := r.eventsWith("fix.ended", "the CI fix ends: the CI fix found"); len(evs) != 1 {
			t.Fatalf("fix.ended %+v, want the CI fix's quiet end said", r.events(0, "fix.ended"))
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
			t.Fatalf("the loop is %s, want held for the parent", got.Phase)
		}
		if a := r.reqs.attentions(t); len(a) != 1 || !strings.Contains(a[0].Why, "magnum did not merge the parent of example/shop#7: magnum never pushes to main") {
			t.Fatalf("attention %+v", a)
		}
	})
}

// onBranch makes the shop PR's head branch head and its repository's
// default branch def in magnum's registry.
func (r *ciMergeRig) onBranch(head, def string) {
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.HeadRef, pr.DefaultBranch = head, def })
	r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadRef, c.Repo.DefaultBranch = new(head), def })
}
