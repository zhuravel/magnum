package cli

import (
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// What the PR card's fix lines say of a loop your opt-out did not stop and
// of the commits the factory kept (DECISIONS "`magnum fix --off` on a loop
// at work says what still runs and names the stop" and "A stop names the
// commit it kept").

// statusFixAfter is that part of the card's fix loop (statusFixLoop).
type statusFixAfter struct {
	// OffRuns is what the card's off line adds while a loop at work runs
	// on to its cycle boundary after your opt-out (statusOffRuns): what
	// still finishes, and the stop that ends it now; "" otherwise.
	OffRuns string `json:"off_runs,omitempty"`
	// Kept are the commits the factory kept of the PR's fix checkout under
	// refs of the repository's main clone and has not pruned
	// (factoryread.FixLoop.Look.Kept): the card names each with the git
	// command that takes it (statusKeptLine).
	Kept []fixwork.KeptCommit `json:"kept,omitempty"`
}

// statusOffRuns sets on view, the card's fix loop of PR number of repo
// (owner/name), what its off line adds while the loop is at work and your
// opt-out off ends it only at its next cycle boundary (fixwork.FixOff.EndsLoop:
// an opt-out made after the loop started): before the push is done the cycle
// still finishes and pushes, after it the re-review still finishes, and
// `magnum abort` with the PR stops it now. A loop that started after the
// opt-out keeps its cycles, and a loop that is not at work (held for you,
// a cycle in line) has nothing to run on: neither adds anything.
func statusOffRuns(view *statusFixLoop, off *engine.FixOff, repo string, number int) {
	if view == nil || view.FixState == nil || repo == "" || !off.EndsLoop(view.StartedAt) {
		return
	}
	var still string
	switch view.Phase {
	case engine.FixPhaseFixing, registry.PRWorkLocalReview, registry.PRWorkPushing:
		still = "the loop at work still finishes this cycle and pushes"
	case engine.FixPhaseReviewing:
		still = "the loop at work still finishes this cycle's re-review"
	default:
		return
	}
	view.OffRuns = fmt.Sprintf("%s; `magnum abort %s#%d` stops it now", still, repo, number)
}

// statusKept is view (a new one for none) with the commits the factory kept
// of the PR's fix checkout; view as it is when it kept none.
func statusKept(view *statusFixLoop, kept []fixwork.KeptCommit) *statusFixLoop {
	if len(kept) == 0 {
		return view
	}
	if view == nil {
		view = &statusFixLoop{}
	}
	view.Kept = kept
	return view
}

// statusKeptLine is the card's line of one kept commit: "kept: 1 commit on
// no remote as refs/magnum/factory-kept/7/<sha> since 16:28, for at least
// 14 days and until 14 days after the PR closes: `git -C ~/Projects/shop cherry-pick <sha>` takes it"
// (the clone as keptClone names it, factory_kept.go; for a merge, `git
// merge`: fixwork.KeptCommit.Take). A commit the factory found in the clone
// with no record has no time, and its line no "since".
func statusKeptLine(k fixwork.KeptCommit, now time.Time) string {
	since := ""
	if !k.At.IsZero() {
		since = " since " + inspClock(now, k.At)
	}
	return fmt.Sprintf("kept: %s as %s%s, %s: %s", k.Count(), k.Ref, since, fixwork.KeptUntil, k.Take(keptClone(k.Clone)))
}
