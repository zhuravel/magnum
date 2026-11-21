package factory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The guards of a manual repository's loop that no other row holds
// (fix_manual.go; the reviewer's P3-1 on humanfix 3f27ee5c): each row fails
// on the guard's cut.

// rebuttalThread is magnum's thread of an older head's review on the shop
// PR, open, where its judge answered your reply after the review: a
// rebuttal that waits for your answer while that review stands.
func rebuttalThread(at time.Time) github.Thread {
	th := magnumsThread(4300000501, "app/models/offer.rb", 42, at, false, "it cannot be nil here")
	th.Comments = append(th.Comments, github.ThreadComment{ID: 4300000503, AuthorLogin: "talkable", AuthorType: "Bot",
		Body: "It can, when the cart is empty.\n\n<!-- magnum:reply run=r-old kind=rebuttal -->", URL: shopPage + "#discussion_r4300000503",
		CreatedAt: at.Add(30 * time.Minute)})
	return th
}

// The look in a manual repository counts no item of an older head's review
// of magnum's: its open thread, where magnum's rebuttal waits for your
// answer, is neither work nor a need, and the loop starts on the
// colleague's thread alone. Mutant: the look keeps the older review's
// threads (look-mine-cut).
func TestAManualRepositorysLookCountsNoItemOfAnOlderReviewOfMagnums(t *testing.T) {
	r := newLookRig(t)
	r.manual()
	r.threads.set(7, r.colleagueThread(4322458360), rebuttalThread(r.clock.Now().Add(-2*time.Hour)))
	r.fixTick()
	evs := r.events(0, "autofix.open")
	if len(evs) != 1 || !strings.HasSuffix(evs[0].Text, "autofix starts a fix loop on 1 thread of a person") {
		v, _ := r.verdictOf(shopPR)
		t.Fatalf("autofix.open %+v (verdict %+v), want a loop on the colleague's thread alone", evs, v)
	}
	r.wantNoReviewLoop()
	if v, ok := r.verdictOf(shopPR); !ok || len(v.Needs) != 0 {
		t.Errorf("verdict %+v, %v: magnum's older thread needs you for nothing", v, ok)
	}
}

// A fixer's turn of a loop with no review of magnum's that its daemon's
// restart builds again (fixRunOf) places no file of magnum's older review
// beside its report: that review is none of the loop's work. Mutant: the
// run's PR keeps the older review (session-without-cut).
func TestATurnWithNoReviewPlacesNoFileOfAnOlderReview(t *testing.T) {
	r := newSettleRig(t)
	r.manual(olderReview())
	r.magnumThreads(headC, 4300000101) // magnum's files of its review of headC
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.tick() // the start: the claim begins
	r.e.waitBackground()
	delete(r.e.fixRuns, w.ID) // the turn's run is built again from the loop's record, as after a restart
	r.tick()
	r.wantAloneLoop(w.ID)
	_, run := r.turnOf(w.ID)
	report := r.reportOf(run)
	if _, err := os.Stat(filepath.Join(filepath.Dir(report), pipeline.ThreadsFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("magnum's %s of its older review is beside the report (%v): the turn has no review", pipeline.ThreadsFile, err)
	}
}

// A queued fix on a head no review of magnum's stood at starts only while
// that holds: magnum reviewed the head since (you asked with r), the
// repository left its watch's manual_repos, or the factory no longer
// covers the PR there (a skip_labels label came) each drop it with words
// that say so, and no fixer starts. Mutants: each of unreviewedStands'
// three checks cut (start-stands-cut, start-manual-cut,
// start-refusal-cut).
func TestAQueuedFixOnAHeadMagnumHasNotReviewedIsDroppedOnceThatChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(r *settleRig)
		why    string
	}{
		{"magnum reviewed the head", func(r *settleRig) {
			r.editLook(func(l *FixLook) {
				sum := store.ReviewSummary{RunID: "r-review", SHA: headA, URL: shopPage + "#pullrequestreview-1", Counts: [4]int{0, 1, 0, 0},
					Event: "REQUEST_CHANGES"}
				l.PR.State, l.PR.ReviewedSHA, l.HasReview, l.Review, l.Stands = store.PRReviewed, new(headA), true, sum, &sum
			})
		}, "the fix on a head magnum had not reviewed is dropped: magnum reviewed aaaaaaa since; `magnum fix example/shop#7` asks a fix of its review"},
		{"the repository is no longer manual", func(r *settleRig) {
			r.cfg.Watches[len(r.cfg.Watches)-1].ManualRepos = nil
		}, "the fix on a head magnum had not reviewed is dropped: example/shop is no longer in its watch's manual_repos"},
		{"a skip_labels label came", func(r *settleRig) {
			r.cfg.Watches[len(r.cfg.Watches)-1].SkipLabels = []string{"wip"}
			r.editLook(func(l *FixLook) { l.PR.Labels = []string{"wip"} })
		}, `the fix on a head magnum had not reviewed is dropped: example/shop#7: its watch leaves it out (label "wip" is in skip_labels)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.manual(nil)
			r.threads.set(7, r.colleaguesMinor())
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("magnum fix: %s %q", q.State, q.Result)
			}
			tc.change(r)
			r.fixTick()
			if n := len(r.rt.fixerStarts()); n != 0 {
				t.Errorf("%d fixers started on a dropped fix", n)
			}
			if evs := r.eventsWith("fix.dropped", tc.why); len(evs) != 1 {
				t.Errorf("fix.dropped %+v, want one saying %q", r.events(0, "fix.dropped"), tc.why)
			}
			if w := r.shopWork(); w.Phase != registry.PRWorkIdle {
				t.Errorf("the PR's work is %s, want the fix dropped", w.Phase)
			}
		})
	}
}

// `magnum fix --decide` on your own PR of a manual repository with no
// review of magnum's at its head answers the fixer's call you decide in the
// colleague's thread and queues a loop on the other reviewers' items, with
// no review. Mutant: the decide takes no fix on a head magnum has not
// reviewed and refuses it, nothing posted (decide-unreviewed-cut).
func TestDecideOnAManualRepositorysPRWithNoReviewQueuesALoopOnTheOthers(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	w := r.heldForACall() // the fixer left you the call in the colleague's thread
	r.clock.Add(time.Minute)
	q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{{Thread: 4322458360, Reply: "Keep stderr: the caller owns it."}}})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "queued a fix of example/shop#7 at aaaaaaa") ||
		!strings.Contains(q.Result, "the fixer answers the other reviewers' ") || strings.Contains(q.Result, "magnum's review") {
		t.Fatalf("the decide %s %q, want your reply posted and a loop on the other reviewers' items queued", q.State, q.Result)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued {
		t.Fatalf("the PR's work is %s, want the loop queued", got.Phase)
	}
	if ask, ok := r.e.queuedAsk(r.work(w.ID)); !ok || !ask.NoReview {
		t.Errorf("the queued ask %+v, %v: want it on a head no review of magnum's stands at", ask, ok)
	}
}

// The drop of a queued fix on a head no review of magnum's stood at, once a
// push moved the head, names no review that is not there (the reviewer's
// P3-2). Mutant: today's words ("where magnum's review was").
func TestTheDropOfAQueuedFixWithNoReviewAfterAPushNamesNoReview(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB }) // your push
	r.editLook(func(l *FixLook) { l.PR.HeadSHA = headB })
	r.fixTick()
	const want = "the queued fix is dropped: the head moved to bbbbbbb since it was asked on aaaaaaa, where no review of magnum's stood; " +
		"`magnum fix example/shop#7` asks one at the new head"
	if evs := r.eventsWith("fix.dropped", want); len(evs) != 1 {
		t.Errorf("fix.dropped %+v, want one saying %q", r.events(0, "fix.dropped"), want)
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on a dropped fix", n)
	}
}
