package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// heldConflict is a local fix rig with the merge of the parent wired, whose
// first cycle's prompt names a conflict of the PR's head with master: the
// held fixer merges the base in its turn.
func heldConflict(t *testing.T) (*localFixRig, *fakeMergeGit) {
	t.Helper()
	r := newLocalFixRig(t, cleanRound)
	git := newFakeMergeGit(r.gh, func() string {
		r.settleRig.mu.Lock()
		defer r.settleRig.mu.Unlock()
		return r.head
	})
	git.conflicts = []string{"app/models/offer.rb"}
	details, pushes := &fakeDetails{base: "master", tip: parentTipSHA}, &fakePushes{}
	r.e.d.MergeGit, r.e.d.Details, r.e.d.Pushes = git, details, pushes
	r.deps.MergeGit, r.deps.Details, r.deps.Pushes = git, details, pushes
	r.copies.fix.claimed.MainClone = "/clones/shop"
	return r, git
}

// remergeOfFixer is the remerge diff of the fixer's merge: the conflict it
// resolved, two changed lines.
const remergeOfFixer = "diff --git a/app/models/offer.rb b/app/models/offer.rb\nremerge CONFLICT (content): Merge conflict in app/models/offer.rb\n" +
	"-<<<<<<< 1a2b3c4\n+    10\n"

// A held cycle whose prompt named a conflict, whose fixer merged the base
// in its turn, never reviews the base's side of that merge (S4, U1 of
// T4c.1's brief check, read from git in a repository of the factory's own):
// when the fixer's first-parent chain starts with one merge of the head and
// the tip the prompt named, the local round reviews the commits after the
// merge with the merge's remerge diff, and the skip rule counts the same
// lines (the fix and the conflicts it resolved, never the base's 500);
// anything else (here: a commit before the merge) reviews from the head the
// cycle started at, with no skip, and says why.
func TestAHeldTurnsLocalRoundReviewsTheFixersOwnChangeAfterItsMergeOfTheBase(t *testing.T) {
	fix, merge := fixerFix, fixerMerge
	fixOnMerge := []gitx.CommitIdentity{{SHA: fix, Parents: []string{merge}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail},
		{SHA: merge, Parents: []string{headA, parentTipSHA}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
	small := []gitx.FileLines{{Path: "app/models/offer.rb", Status: 'M', Removed: []string{"a"}, Added: []string{"b", "c"}}}
	baseSide := make([]gitx.FileLines, 0, 1)
	baseSide = append(baseSide, gitx.FileLines{Path: "lib/base.rb", Status: 'A', Added: make([]string, 500)})
	t.Run("a P2 fix after the merge", func(t *testing.T) {
		r, git := heldConflict(t)
		git.set(func(g *fakeMergeGit) {
			g.chain, g.remerge = fixOnMerge, map[string]string{merge: remergeOfFixer}
		})
		run := heldStart(r)
		for range 2 {
			r.fixTick()
		}
		r.heldTurn(run, fix)
		calls := r.review.calls()
		if len(calls) != 1 {
			t.Fatalf("local rounds %d, want one", len(calls))
		}
		if c := calls[0]; c.BaseSHA != merge || c.HeadSHA != fix || c.RemergeDiff != remergeOfFixer || c.Remerge {
			t.Fatalf("the round reviews %s..%s with remerge %q, want %s..%s with the merge's remerge diff", c.BaseSHA[:7], c.HeadSHA[:7], c.RemergeDiff,
				merge[:7], fix[:7])
		}
	})
	t.Run("a small P3 fix after the merge", func(t *testing.T) {
		r, git := heldConflict(t)
		p3Review(r)
		git.set(func(g *fakeMergeGit) {
			g.chain, g.remerge = fixOnMerge, map[string]string{merge: remergeOfFixer}
			g.lines = map[string][]gitx.FileLines{merge + ".." + fix: small, headA + ".." + fix: append(baseSide, small...)}
		})
		run := heldStart(r)
		for range 2 {
			r.fixTick()
		}
		r.heldTurn(run, fix)
		if n := len(r.review.calls()); n != 0 {
			t.Fatalf("%d local rounds, want the skip: the fix alone is 5 lines", n)
		}
		if evs := r.eventsWith("fix.local_skipped", "changes 5 code lines (at most 40)"); len(evs) != 1 {
			t.Fatalf("fix.local_skipped %+v, want the fix's 3 lines and the remerge's 2", r.events(0, "fix.local_skipped"))
		}
	})
	t.Run("a fixer that committed before its merge", func(t *testing.T) {
		r, git := heldConflict(t)
		p3Review(r)
		git.set(func(g *fakeMergeGit) {
			g.chain = []gitx.CommitIdentity{{SHA: merge, Parents: []string{fix, parentTipSHA}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail},
				{SHA: fix, Parents: []string{headA}, AuthorEmail: fixerAppEmail, CommitterEmail: fixerAppEmail}}
			g.remerge = map[string]string{merge: remergeOfFixer}
			g.lines = map[string][]gitx.FileLines{headA + ".." + merge: small}
		})
		run := heldStart(r)
		for range 2 {
			r.fixTick()
		}
		r.heldTurn(run, merge)
		calls := r.review.calls()
		if len(calls) != 1 || calls[0].BaseSHA != headA || calls[0].RemergeDiff != "" {
			t.Fatalf("local rounds %+v, want one from the cycle's head with no remerge diff and no skip", calls)
		}
		if evs := r.eventsWith("fix.local_full", "the base's side of its merge of master at c0c0c0c included, and nothing is skipped: the fixer's "+
			"first commit a9a9a9a since aaaaaaa is no merge"); len(evs) != 1 {
			t.Fatalf("fix.local_full %+v", r.events(0, "fix.local_full"))
		}
	})
}

// After the daemon's merge a held cycle's turn starts from the merge (S3 of
// T4c.1's brief): GitHub at the merge is no push of the held turn's
// (settleHeld's check of t.Pushed does not fail the loop), and the local
// round and the skip rule measure the fixer's commits after the merge
// alone; and a next cycle after the fixer's push starts, F2's end of a
// loop whose PR moved off its head not firing.
func TestAHeldCycleAfterTheDaemonsMergeReviewsTheFixAlone(t *testing.T) {
	r, git := heldConflict(t)
	git.set(func(g *fakeMergeGit) { g.conflicts, g.behind = nil, true })
	run := heldStart(r)
	r.heldTurn(run, fixerFix)
	calls := r.review.calls()
	if len(calls) != 1 || calls[0].BaseSHA != parentMerge || calls[0].HeadSHA != fixerFix {
		t.Fatalf("local rounds %+v, want one of the fixer's commits after the merge %s", calls, parentMerge[:7])
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v: the merge was taken for the held turn's push", evs)
	}

	p := newParentRig(t)
	p.git.set(func(g *fakeMergeGit) { g.behind = true })
	w := p.start()
	p.toNextCycle(w, 1, headB) // fails the test unless cycle 2 starts
	for range 2 {
		p.fixTick()
	}
	if evs := p.eventsWith("fix.ended", "the fix loop ends before cycle 2"); len(evs) != 0 {
		t.Fatalf("fix.ended %+v: F2 took the merge for a move of the PR", evs)
	}
}

// heldStart hands the shop PR over, queues its fix and runs the ticks until
// its fixer's held turn went out (the claim, the merge of the parent off
// the loop); it returns the turn's run.
func heldStart(r *localFixRig) string {
	r.t.Helper()
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	for range 3 {
		r.fixTick()
	}
	_, run := r.turnOf(w.ID)
	return run
}

// p3Review makes magnum's review of the shop PR a P3 alone, which a small
// fix skips the local round for.
func p3Review(r *localFixRig) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	fp := r.fixes.prs[shopPR]
	fp.Review.Counts, fp.Review.Event, fp.Review.Verdict = [4]int{0, 0, 0, 1}, "COMMENT", store.VerdictNonBlocking
	r.fixes.prs[shopPR] = fp
}

var _ = strings.Contains
