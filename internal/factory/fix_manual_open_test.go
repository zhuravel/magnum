package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// autofix = "open" in a manual repository (fix_manual.go, fixwork's
// Facts.Manual): the look settles without magnum's review there and starts
// a loop on the other reviewers' items, with every guard it has.

// manual makes the look rig's shop PR one of a manual repository (its
// watch's manual_repos) that magnum has not reviewed at its head aaaaaaa:
// ineligible for that alone, its head moved three hours ago, magnum's last
// review of an older head (headC) standing nowhere.
func (r *lookRig) manual() {
	r.t.Helper()
	r.cfg.Watches[len(r.cfg.Watches)-1].ManualRepos = []string{"shop"}
	r.edit(shopPR, func(l *FixLook) {
		moved := r.clock.Now().Add(-3 * time.Hour)
		l.PR.State, l.PR.SkipReason, l.PR.ReviewedSHA = store.PRIneligible, new(manualSkip), new(headC)
		l.PR.HeadChangedAt, l.PR.ActivityAt, l.PR.AuthorAssociation = moved, new(moved), new("OWNER")
		l.Review.SHA, l.Review.Counts, l.Review.Verdict = headC, [4]int{0, 1, 1, 0}, store.VerdictBlocking
		l.Stands = nil
	})
}

// wantNoReviewLoop fails unless the look's loop started on the shop PR
// with no review of magnum's: its fixer's prompt names none.
func (r *lookRig) wantNoReviewLoop() {
	r.t.Helper()
	r.wantAutofixLoop()
	starts := r.rt.fixerStarts()
	if in := starts[len(starts)-1].Input; !in.NoReview || in.ReviewURL != "" {
		r.t.Errorf("the fixer's prompt input %+v, want the turn without a review", in)
	}
}

// The look settles without magnum's review in a manual repository: a
// colleague's thread on your own PR starts the loop by itself, three hours
// after the head moved, and nothing is late (magnum_late_after never
// fires: no fix.open_magnum_late, no alert). A round of the head you asked
// for is waited for, never late. Mutants: the settle waits for magnum's
// review; magnum_late_after fires.
func TestAutofixOpenAnswersAColleaguesReviewInAManualRepository(t *testing.T) {
	r := newLookRig(t)
	r.manual()
	r.cfg.Pipeline.MagnumLateAfter.Duration = time.Hour
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixTick()
	r.wantNoReviewLoop()
	if evs := r.eventsWith("autofix.open", "autofix starts a fix loop on 1 thread of a person"); len(evs) != 1 {
		t.Errorf("autofix.open %+v", r.events(0, "autofix.open"))
	}
	if evs := append(r.events(0, "fix.open_magnum_late"), r.eventsWith("alert", "late")...); len(evs) != 0 {
		t.Errorf("%+v: nothing is late in a manual repository", evs)
	}

	q := newLookRig(t) // a round of the head you asked for (r), queued past magnum_late_after: waited for, never late
	q.manual()
	q.cfg.Pipeline.MagnumLateAfter.Duration = time.Hour
	q.threads.set(7, q.colleagueThread(4322458360))
	q.edit(shopPR, func(l *FixLook) {
		due := q.clock.Now().Add(-2 * time.Hour)
		l.PR.State, l.PR.NextEligibleAt, l.PR.Forced = store.PRQueued, &due, true
	})
	q.fixTick()
	v := q.wantOpen(fixwork.OpenWaits, "magnum reviews aaaaaaa (you asked)")
	if v.Late || len(q.events(0, "fix.open_magnum_late")) != 0 {
		t.Errorf("verdict %+v: the round you asked for is never late", v)
	}
	q.wantNothingQueued()
}

// The replies magnum has not re-decided wait for no reply round in a
// manual repository: the look reads GitHub and starts the loop. Mutant:
// rule 6's wait kept (the look reads nothing while replies are pending).
func TestAManualRepositorysLookStartsBesideRepliesMagnumHasNotReDecided(t *testing.T) {
	r := newLookRig(t)
	r.manual()
	r.edit(shopPR, func(l *FixLook) {
		l.PR.Replies = []store.Reply{{At: r.clock.Now().Add(-time.Hour), By: "zhuravel", Thread: true}} // after its older head's review
	})
	if n := len(r.fixes.looks[shopPR].PR.PendingReplies()); n != 1 {
		t.Fatalf("%d replies pending, want one", n)
	}
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixTick()
	r.wantNoReviewLoop()
}

// The guards autofix = "open" has hold on this path: a watch whose autofix
// is "own" starts nothing by itself there (the look covers "open" alone);
// your stop of the head holds autofix off it; someone else's PR and one
// with a skip_labels label stay off (Classify with the manual rule waived,
// never magnum's reason). Mutants: the look covers "own"; the stop skipped;
// no own check; the waiver skips the later rules.
func TestAManualRepositorysLookKeepsEveryGuard(t *testing.T) {
	t.Run("autofix own", func(t *testing.T) {
		r := newLookRig(t)
		r.manual()
		r.cfg.Pipeline.Autofix = config.AutofixOwn
		r.threads.set(7, r.colleagueThread(4322458360))
		r.fixTick()
		r.wantNothingQueued()
		if _, ok := r.verdictOf(shopPR); ok {
			t.Error("a verdict under autofix = \"own\"")
		}
	})
	t.Run("your stop", func(t *testing.T) {
		r := newLookRig(t)
		r.manual()
		r.seedLedger(fixwork.Ledger{Stopped: &fixwork.StopHold{Head: headA, At: r.clock.Now().Add(-time.Minute)}})
		r.threads.set(7, r.colleagueThread(4322458360))
		r.fixTick()
		r.wantOpen(fixwork.OpenWaits, "you stopped its fix loop at aaaaaaa")
		r.wantNothingQueued()
	})
	t.Run("not yours", func(t *testing.T) {
		r := newLookRig(t)
		r.manual()
		r.edit(shopPR, func(l *FixLook) { l.PR.AuthorLogin = new("rev-ann") })
		r.threads.set(7, r.colleagueThread(4322458360))
		r.fixTick()
		if v := r.wantOpen(fixwork.OpenOff, "magnum does not review it"); v.Off != fixwork.OpenOffIneligible {
			t.Errorf("off %q, want ineligible", v.Off)
		}
		r.wantNothingQueued()
	})
	t.Run("skip_labels", func(t *testing.T) {
		r := newLookRig(t)
		r.manual()
		r.cfg.Watches[len(r.cfg.Watches)-1].SkipLabels = []string{"wip"}
		r.edit(shopPR, func(l *FixLook) { l.PR.Labels = []string{"wip"} })
		r.threads.set(7, r.colleagueThread(4322458360))
		r.fixTick()
		r.wantOpen(fixwork.OpenOff, "magnum does not review it")
		r.wantNothingQueued()
	})
}

// A repository that is not manual stays as it is: the look waits for
// magnum's review of the head there, and starts nothing. Mutant: the
// manual rule applied to every repository.
func TestANonManualRepositoryStillWaitsForMagnumsReview(t *testing.T) {
	r := newLookRig(t)
	r.manual()
	r.cfg.Watches[len(r.cfg.Watches)-1].ManualRepos = nil
	r.edit(shopPR, func(l *FixLook) { l.PR.State = store.PRReviewed }) // reviewed at an older head: magnum's review of this one comes
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixTick()
	if v := r.wantOpen(fixwork.OpenWaits, "magnum reviews aaaaaaa"); strings.Contains(v.Why, "you asked") {
		t.Errorf("verdict %+v: the manual repository's wait", v)
	}
	r.wantNothingQueued()
	if n := r.threadReads(); n != 0 {
		t.Errorf("the look read GitHub %d times while magnum's review is due", n)
	}
}

// The answer under a colleague's change request and the new review request
// go out in a manual repository too, where magnum is never done at the
// head (HF5): the look reads the PR with no review of magnum's at it.
// Mutant: the summary's wait for magnum kept.
func TestTheSummaryAnswerGoesOutInAManualRepositoryWithoutMagnumsReview(t *testing.T) {
	r := newSummaryRig(t, "fixer-app")
	r.manual()
	r.judged(r.reviewAt)
	r.threads.set(7, r.reviewThread(4300000001, "app/models/offer.rb", fixedReply), r.reviewThread(4300000101, "app/models/cart.rb", wontFixReply))
	r.tick()
	if posts := r.sums.postsOf(); len(posts) != 1 || posts[0].identity != "fixer-app" || posts[0].what != wantAnswer {
		t.Fatalf("posts %+v, want the one answer as the fixer App:\n%s", posts, wantAnswer)
	}
	if asks := r.sums.asksOf(); len(asks) != 1 || asks[0] != (summaryPost{identity: "fixer-app", what: "alice"}) {
		t.Fatalf("review requests %+v, want alice asked once as the App", asks)
	}
}

// The factory's local review of the fixer's commits runs in a manual
// repository's loop as in any other (HF9): the held turn, a local round on
// the fixer's commits that names no review of magnum's, then the push,
// which gets no re-review.
func TestTheLocalReviewRunsInAManualRepositorysLoop(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.manual(nil)
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.HoldPush || !starts[0].Input.NoReview {
		t.Fatalf("starts %+v, want the held turn without a review", starts)
	}
	_, run := r.turnOf(w.ID)
	r.heldTurn(run, headB)
	calls := r.review.calls()
	if len(calls) != 1 || !strings.Contains(calls[0].Body, "answered the other reviewers' items") || strings.Contains(calls[0].Body, "review of") {
		t.Fatalf("local rounds %+v, want one on the fixer's commits naming no review of magnum's", calls)
	}
	r.pushTurn(w, headB)
	r.fixTick()
	if n := len(r.reqs.ofKind("review")); n != 0 {
		t.Fatalf("%d re-review requests in a manual repository", n)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want it ended after its push", got.Phase)
	}
}
