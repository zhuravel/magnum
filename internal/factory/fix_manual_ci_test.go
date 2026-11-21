package factory

import (
	"testing"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// Red required CI on your own PR of a manual repository that magnum has not
// reviewed at its head: the look's verdict needs you for magnum's review,
// which a CI fix waits for, naming it by the PR's label as the factory's
// other words do (`magnum review example/shop#7`, the look's Facts.Ref),
// with the reason of that review (no_review: the factory screen's move is
// r, "r reviews it"), never ci_yours (whose move opens the CI) nor ci_fix
// (whose move, c, the CI fix refuses there). Mutants: the reason ci_yours;
// the look's Ref left out (the words name no PR).
func TestARedCIInAManualRepositoryWithNoReviewNamesItsReviewByThePRsLabel(t *testing.T) {
	r := newCIRig(t)
	lk := r.lookOn()
	r.cfg.Watches[len(r.cfg.Watches)-1].ManualRepos = []string{"shop"}
	lk.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.SkipReason, l.PR.ReviewedSHA = store.PRIneligible, new(manualSkip), nil
		l.HasReview, l.Review, l.Stands = false, store.ReviewSummary{}, nil
	})
	r.fixTick()
	v := lk.wantNeedsCI("required check Completion failed at aaaaaaa: the CI fix waits for magnum's review, which a manual repository gets " +
		"only when you ask: `magnum review example/shop#7` (r on the board) starts it")
	if v.Needs[0].Reason != fixwork.ReasonNoReview {
		t.Errorf("need %+v, want the reason of magnum's review (%s)", v.Needs[0], fixwork.ReasonNoReview)
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started: no CI fix runs on a head magnum has not reviewed", n)
	}
}
