package cli

import (
	"testing"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The board marks a PR of a manual repository (its watch's manual_repos),
// where f leaves your own PR with no review of magnum's at its head to the
// daemon, which answers its other reviewers through the factory; a PR of
// any other repository is not marked. Mutant: the mark not filled.
func TestTheBoardMarksAManualRepositorysPRs(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	inspSeedPR(t, st, trialRepo, 1, store.PRIneligible, func(u *store.PRUpdate) { u.Set("skip_reason", "manual repository (manual_repos)") })
	w := d.Config.WatchFor(trialRepo)
	if w == nil {
		t.Fatalf("no watch covers %s", trialRepo)
	}
	if r := boardAt(t, d, now, trialRepo)[1]; r.Manual {
		t.Error("the row is marked manual before manual_repos names its repository")
	}
	w.ManualRepos = []string{"trial"}
	if r := boardAt(t, d, now, trialRepo)[1]; !r.Manual {
		t.Error("the row of a manual repository's PR is not marked manual")
	}
}
