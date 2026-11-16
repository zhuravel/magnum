package factory

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// The look's and the ask's starts on a conflict with the base, beside the
// other reviewers' items (fix_open_start.go, fix_others.go): the ports of
// the engine's conflict starts of fix_open_test.go and the other reviewers'
// half of fix_merge_test.go's rate-limit test (S5 of T4c.1's brief), the
// second of T4c and T4d.2 to land being T4d.2.

// A conflict with the PR's own base (a stacked PR's feature branch) is
// work: the look checks the base the PR merges into, never the default
// branch, and its start queues the loop for the conflict alone, with the
// conflict the look's check recorded (its base, tip and paths: no fetch of
// the start's own), whose fixer merges it (magnum's review found nothing).
func TestAutofixOpenStartsOnAConflictWithThePRsOwnBase(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.conflicts = []string{"app/models/offer.rb"}
	git.mu.Unlock()
	r.edit(shopPR, func(l *FixLook) { l.PR.BaseRef = new("feature") })
	r.lookAndFetch() // the look fetches feature off the loop, then checks the merge and queues the loop
	r.e.waitBackground()
	r.tick() // the claim taken, the fixer's turn
	r.wantAutofixLoop()
	if got := git.fetchesOf(); len(got) != 1 || !strings.HasSuffix(got[0], ":refs/remotes/origin/feature") {
		t.Errorf("fetches = %v, want the look's one of the PR's own base", got)
	}
	l, ok, err := r.e.readLoop(r.work(r.w.ID))
	if err != nil || !ok || l.ForMerge == nil || l.ForMerge.Base != "feature" || l.ForMerge.SHA != lookBaseTip ||
		!slices.Equal(l.ForMerge.Paths, []string{"app/models/offer.rb"}) {
		t.Errorf("the loop's conflict = %+v (%v, %v), want the look's: feature at its tip", l.ForMerge, ok, err)
	}
	if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.NoFindings {
		t.Errorf("fixer starts %+v, want one whose prompt says magnum's review found nothing", starts)
	}
}

// A start whose look at the base failed (the look's fetch of it failed
// once) never needs you: the merge is unknown, not gone, so the look
// starts nothing and checks again 5 minutes later, when the loop starts
// for the conflict (the engine's start fetched the base itself and waited
// on its failure; the factory's start takes the look's check alone).
func TestAConflictStartWhoseBaseFetchFailedOnceIsAskedAgain(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.conflicts = []string{"app/models/offer.rb"}
	git.fetchErr = errors.New("fatal: unable to access the remote")
	git.mu.Unlock()
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	r.wantNothingQueued()
	git.mu.Lock()
	git.fetchErr = nil
	git.mu.Unlock()
	r.clock.Add(5 * time.Minute)
	r.lookAndFetch()
	if v, _ := r.verdictOf(shopPR); v.Verdict == fixwork.OpenNeedsYou {
		t.Fatalf("verdict %s: %s, want no need of you for a fetch that failed once", v.Verdict, v.Why)
	}
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
}

// The engine's order (S5): on a review that found nothing, the other
// reviewers' items that wait come first, and the conflict with the base is
// asked for only when nothing else starts the fix. A conflicting PR with a
// colleague's thread waiting gets a fix of that thread, and nothing
// fetches its base for the ask. Mutant: othersOrMerge asking for the merge
// first.
func TestAFixOnAConflictingPRAnswersTheOtherReviewersFirst(t *testing.T) {
	r := conflicting(t)
	r.threads.set(7, r.colleaguesMinor())
	q := r.askFix(false)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "the fixer answers the other reviewers' 1 unanswered thread or comment") {
		t.Fatalf("magnum fix: %s %q, want the colleague's thread as the work", q.State, q.Result)
	}
	if f := r.git.fetched(); len(f) != 0 {
		t.Errorf("fetches = %v, want none: the ask asked for no merge", f)
	}
}

// The other reviewers' half of the engine's
// TestAConflictDoesNotStartAFixWhoseOtherReviewersReadHitTheRateLimit (S5
// of T4c.1's brief, the engine's order: the others read first, the
// conflict only when nothing else starts the fix): a conflicting PR whose
// review found nothing, and whose other reviewers' read GitHub refused for
// the rate limit, is held as the floor holds a fix, never started for the
// merge, and nothing fetches its base meanwhile.
func TestAConflictDoesNotStartAFixWhoseOtherReviewersReadHitTheRateLimit(t *testing.T) {
	r := conflicting(t)
	r.cfg.GitHub.BudgetFloor = 500
	r.rateLimitedThreads(r.clock.Now().Add(30 * time.Minute))
	q := r.askFix(false)
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "it starts once the GitHub budget recovers") ||
		!strings.Contains(q.Result, "the fixer answers the other reviewers' items that wait for an answer when the fix starts") {
		t.Fatalf("magnum fix: %s %q, want it held for the budget", q.State, q.Result)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers while the budget is spent, want none", n)
	}
	if f := r.git.fetched(); len(f) != 0 {
		t.Errorf("fetches = %v, want none: the held fix looks at the base when it starts", f)
	}
}
