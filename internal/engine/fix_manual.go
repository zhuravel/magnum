package engine

// Your own PR of a manual repository that magnum still fixes (DECISIONS "A
// person's review on your own PR in a manual repository"; the operator's
// decision of 2026-11-20, HF1 (a)): in a repository of its watch's
// manual_repos magnum reviews a PR only when you ask, and the factory
// answers the other reviewers of such a PR without magnum's review. That
// loop is the factory's alone (every own PR is handed over), so magnum's
// side changes only words: a PR it still holds (a handover that waits for
// its work in flight, or one handed back), with no review of magnum's at
// its head, is refused by `magnum fix` and left off by its look in words
// that name `magnum fix --handover <pr>`. Such a PR is ineligible for its
// manual repository, a reason that hides every later filter, so the words
// name the handover only where eligibility.Classify with the manual rule
// waived lets it through (a bot's PR, one with a skip_labels label, a
// draft, ...: the factory would leave it alone too), never by the reason's
// text.

import (
	"context"
	"fmt"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/store"
)

// manualHandover reports whether pr, of repo, is your own PR of a manual
// repository of its watch w that the watch's other filters let through
// (Classify with the manual rule waived: factsFor's Repo "" is never a
// manual repository; and with no review, since the factory leaves a draft
// alone whether magnum reviewed it or not).
func (e *Engine) manualHandover(ctx context.Context, repo store.Repo, pr store.PR, w config.Watch) bool {
	if !w.ManualRepo(repo.Name) || !e.ownPR(pr) {
		return false
	}
	f := e.factsFor(ctx, pr, w, e.now())
	f.Repo, f.ReviewedSHA = "", ""
	return eligibility.Classify(w, f).Eligible
}

// manualHandoverOf is manualHandover of pr with its repository read from
// the registry (a read that fails says no).
func (e *Engine) manualHandoverOf(ctx context.Context, pr store.PR, w config.Watch) bool {
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	return err == nil && e.manualHandover(ctx, repo, pr, w)
}

// handoverWords say, after a refusal, that the factory answers the other
// reviewers of PR label without magnum's review once it is handed over.
func handoverWords(label string) string {
	return fmt.Sprintf("%s is in a manual repository, which magnum reviews only when you ask: the factory answers its other reviewers' "+
		"items without magnum's review once `magnum fix --handover %s` hands it over", label, label)
}
