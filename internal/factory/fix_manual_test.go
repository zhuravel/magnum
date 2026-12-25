package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// A person's review on your own PR in a manual repository (fix_manual.go;
// DECISIONS "A person's review on your own PR in a manual repository"):
// `magnum fix` and the board's f answer the other reviewers' items with no
// review of magnum's, and the loop asks no re-review.

// manualSkip is magnum's reason of a manual repository's PR.
const manualSkip = "manual repository (manual_repos)"

// manual makes the rig's shop PR one of a manual repository (its watch's
// manual_repos), handed over and imported, that magnum has not reviewed at
// its head aaaaaaa: ineligible for that alone, with magnum's last review an
// older head's (review; nil: none), which stands nowhere.
func (r *settleRig) manual(review *store.ReviewSummary) {
	r.t.Helper()
	r.cfg.Watches[len(r.cfg.Watches)-1].ManualRepos = []string{"shop"}
	r.fixes.handOver(shopPR)
	r.tick() // the import
	r.fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.HasReview, pr.Review = review != nil, store.ReviewSummary{}
		if review != nil {
			pr.Review = *review
		}
	})
	fp := r.fixes.prs[shopPR]
	pr := store.PR{ID: 70, RepoID: 1, Number: 7, URL: shopPage, HeadSHA: headA, State: store.PRIneligible, SkipReason: new(manualSkip),
		GHState: store.GHOpen, AuthorLogin: new("zhuravel"), AuthorType: new("User"), AuthorAssociation: new("OWNER"), Identity: "talkable-app",
		BaseRef: new("master"), HeadRef: new("fix-totals"), HeadChangedAt: r.clock.Now().Add(-3 * time.Hour)}
	if review != nil {
		pr.ReviewedSHA = new(review.SHA)
	}
	r.fixes.mu.Lock()
	r.fixes.looks[shopPR] = FixLook{FixCIPR: FixCIPR{Found: true, Repo: store.Repo{ID: 1, Owner: "example", Name: "shop", DefaultBranch: "master"},
		PR: pr, HasReview: fp.HasReview, Review: fp.Review}}
	r.fixes.mu.Unlock()
}

// editLook changes magnum's facts of the shop PR as the ask reads them.
func (r *settleRig) editLook(fn func(l *FixLook)) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	l := r.fixes.looks[shopPR]
	fn(&l)
	r.fixes.looks[shopPR] = l
}

// olderReview is magnum's review of an older head (headC) of the shop PR,
// with 2 findings, which the head kept no verdict of.
func olderReview() *store.ReviewSummary {
	return &store.ReviewSummary{RunID: "r-old", ReviewID: 9, SHA: headC, URL: shopPage + "#pullrequestreview-9", Counts: [4]int{0, 1, 1, 0},
		Event: "REQUEST_CHANGES"}
}

// wantAloneLoop fails unless one fixer started on the shop PR's work id, on
// the other reviewers' items alone with no review of magnum's (its prompt
// names none), its loop's record saying so.
func (r *settleRig) wantAloneLoop(id int64) {
	r.t.Helper()
	starts := r.rt.fixerStarts()
	if len(starts) != 1 {
		r.t.Fatalf("fixer starts %+v, want one", starts)
	}
	in := starts[0].Input
	if !in.NoReview || in.NoFindings || in.ReviewURL != "" || in.ReviewFile != "" || in.ReviewerLogin != "" {
		r.t.Errorf("the fixer's prompt input %+v, want the turn without a review: no review, file or reviewer", in)
	}
	if l := r.loop(id); !l.NoReview || !l.Others {
		r.t.Errorf("the loop's record (no review %v, others %v), want the other reviewers' items alone with no review", l.NoReview, l.Others)
	}
	x := r.externalOf(id)
	if len(x.Threads) != 1 || x.Threads[0].CommentID != 4322458360 || x.Threads[0].Answered {
		r.t.Errorf("external threads = %+v, want the colleague's thread unanswered", x.Threads)
	}
}

// On a manual repository's own PR that magnum has not reviewed (the live
// case of 2026-11-20: a colleague's change request with threads, and f
// refused "magnum has not reviewed this PR"), `magnum fix` starts a loop on
// the other reviewers' items alone: the answer names them and no review,
// the fixer's turn gets the other reviewers' file and no review of
// magnum's, and every event names no review. Mutant: today's refusal
// ("magnum has posted no review").
func TestFixOnAnOwnPRInAManualRepositoryAnswersAColleaguesReviewWithoutMagnumsReview(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.threads.set(7, r.colleaguesMinor())
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	const what = "the fixer answers the other reviewers' 1 unanswered thread or comment: magnum has not reviewed aaaaaaa: a manual repository"
	if q.State != registry.RequestDone || !strings.Contains(q.Result, what) || strings.Contains(q.Result, "found nothing") {
		t.Fatalf("magnum fix: %s %q, want it to say %q", q.State, q.Result, what)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.wantAloneLoop(w.ID)
	if evs := r.eventsWith("fix.start", "the other reviewers' items (magnum has not reviewed aaaaaaa"); len(evs) != 1 {
		t.Errorf("fix.start %+v", r.events(0, "fix.start"))
	}
	if evs := r.eventsWith("fix.claim", "the factory answers the other reviewers at aaaaaaa"); len(evs) != 1 {
		t.Errorf("fix.claim %+v", r.events(0, "fix.claim"))
	}
	for _, kind := range []string{"fix.queued", "fix.claim", "fix.start"} {
		for _, ev := range r.events(0, kind) {
			if strings.Contains(ev.Text, "magnum's review") || strings.Contains(ev.Text, "found nothing") {
				t.Errorf("%s names a review that is not there: %q", kind, ev.Text)
			}
		}
	}
}

// The same with nothing waiting: refused, in words that say no other
// reviewer waits, and no fixer starts. Mutant: a loop started.
func TestFixInAManualRepositoryWithNoOtherReviewerWaitingIsRefused(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	const want = "nothing to fix: no other reviewer's thread or comment waits for an answer at aaaaaaa (a manual repository, which magnum " +
		"reviews only when you ask)"
	for _, dry := range []bool{false, true} {
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR, DryRun: dry}); q.State != registry.RequestFailed || q.Result != want {
			t.Errorf("dry run %v: %s %q, want failed %q", dry, q.State, q.Result, want)
		}
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on a refused fix", n)
	}
}

// A review of magnum's of an older head counts as no review of the head in
// a manual repository: the loop answers the other reviewers alone, its old
// findings neither work nor named, and the answer names no review SHA (HF3,
// HF8). Mutant: the older review taken as the head's (the fix of its
// findings).
func TestAnOlderHeadsReviewInAManualRepositoryIsNoReviewOfTheHead(t *testing.T) {
	r := newSettleRig(t)
	r.manual(olderReview())
	r.threads.set(7, r.colleaguesMinor())
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "the fixer answers the other reviewers' 1 unanswered thread or comment") ||
		strings.Contains(q.Result, headC[:7]) || strings.Contains(q.Result, "review of") {
		t.Fatalf("magnum fix: %s %q, want the other reviewers' items and no review SHA", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.wantAloneLoop(w.ID)
}

// A review of magnum's that stands at the head in a manual repository (you
// asked with r) makes the fix today's, on its findings, with no word of the
// manual repository.
func TestAReviewOfTheHeadInAManualRepositoryIsFixedAsToday(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.HasReview, pr.Review = true, store.ReviewSummary{RunID: "r-review", SHA: headA, URL: shopPage + "#pullrequestreview-1",
			Counts: [4]int{0, 1, 1, 0}, Event: "REQUEST_CHANGES"}
	})
	r.editLook(func(l *FixLook) {
		l.PR.State, l.PR.ReviewedSHA = store.PRReviewed, new(headA)
		sum := r.fixes.prs[shopPR].Review
		l.HasReview, l.Review, l.Stands = true, sum, &sum
	})
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
	if q.State != registry.RequestDone || strings.Contains(q.Result, "manual") || strings.Contains(q.Result, "other reviewers") {
		t.Fatalf("magnum fix: %s %q, want a fix of magnum's review", q.State, q.Result)
	}
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 1 || starts[0].Input.NoReview || starts[0].Input.ReviewURL != shopPage+"#pullrequestreview-1" {
		t.Fatalf("fixer starts %+v, want one on magnum's review", starts)
	}
}

// lookReadsOf counts the reads of magnum's facts of a PR (FixLook).
func (f *fakeMagnumFixes) lookReadsOf() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookReads
}

// After the fixer's cycle in a manual repository the loop ends: its push
// gets no review round of magnum's, the pushed head joins the factory's
// pushes, and the loop ends quietly, saying why. Mutant: the re-review
// asked.
func TestTheLoopInAManualRepositoryAsksNoMagnumReReview(t *testing.T) {
	r := newSettleRig(t)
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
	_, run := r.turnOf(w.ID)
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	for range 3 {
		r.fixTick()
	}
	if reqs := r.reqs.ofKind(engine.ReqReview); len(reqs) != 0 {
		t.Fatalf("review requests %+v: no re-review of magnum's in a manual repository", reqs)
	}
	got := r.work(w.ID)
	if got.Phase != registry.PRWorkIdle || len(got.Pushed) != 1 || got.Pushed[0].Head != headB {
		t.Fatalf("the loop is %s with pushes %+v, want it ended with the fixer's push of %s", got.Phase, got.Pushed, headB[:7])
	}
	if evs := r.eventsWith("fix.ended", "no re-review of magnum's follows in a manual repository"); len(evs) != 1 {
		t.Errorf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if evs := r.events(0, "fix.reviewing"); len(evs) != 0 {
		t.Errorf("fix.reviewing %+v: the loop waits for no re-review", evs)
	}
}

// A call the fixer leaves you in a manual repository's loop ends it needing
// you, as any loop's end does, with no re-review in between.
func TestTheLoopInAManualRepositoryEndsNeedingYouForItsCalls(t *testing.T) {
	r := newSettleRig(t)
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
	_, run := r.turnOf(w.ID)
	r.report(run, []string{headB[:7]}, "4322458360 lib/sandbox.rb:185: whether stderr is the caller's: a product choice")
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	for range 3 {
		r.fixTick()
	}
	if reqs := r.reqs.ofKind(engine.ReqReview); len(reqs) != 0 {
		t.Fatalf("review requests %+v: no re-review of magnum's in a manual repository", reqs)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || len(r.events(0, "fix.needs_you")) != 1 {
		t.Fatalf("the loop is %s, fix.needs_you %+v: want it held for your call once", got.Phase, r.events(0, "fix.needs_you"))
	}
}

// The ask covers your own PR alone in a manual repository with no review of
// magnum's (a PR the factory fixes that is someone else's is refused, with
// no read of GitHub), and only one its watch's other filters let through:
// a label in skip_labels keeps it out, though magnum's reason names only
// the manual repository (Classify with the manual rule waived). Mutants:
// no own check; the waiver skips the later rules.
func TestAManualRepositoryCoversYourOwnPRsItsWatchsOtherFiltersLetThrough(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.threads.set(7, r.colleaguesMinor())
	r.editLook(func(l *FixLook) { l.PR.AuthorLogin = new("rev-ann") })
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || !strings.Contains(q.Result, "is rev-ann's, not yours") {
		t.Errorf("magnum fix on rev-ann's PR: %s %q, want it refused as not yours", q.State, q.Result)
	}
	r.editLook(func(l *FixLook) { l.PR.AuthorLogin, l.PR.Labels = new("zhuravel"), []string{"wip"} })
	r.cfg.Watches[len(r.cfg.Watches)-1].SkipLabels = []string{"wip"}
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, `its watch leaves it out (label "wip" is in skip_labels)`) {
		t.Errorf("magnum fix on a PR with a skip_labels label: %s %q, want it refused by that filter", q.State, q.Result)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on refused fixes", n)
	}
}

// A fix you ask by hand of your own draft in a manual repository, with a
// colleague's open thread, runs as a hand fix of a reviewed draft runs in
// any other repository: `magnum fix` queues a loop on the other reviewers'
// items alone and its fixer starts (its start's check waives the draft
// rule as its ask did, HY2), while the look still leaves the draft off.
// Mutants: the draft rule kept on the hand path (the ask refuses it); the
// waiver at the ask alone (the start drops it).
func TestAHandFixOfYourOwnDraftInAManualRepositoryAnswersTheOthers(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.editLook(func(l *FixLook) { l.PR.IsDraft = true })
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone ||
		!strings.Contains(q.Result, "the fixer answers the other reviewers' 1 unanswered thread or comment") {
		t.Fatalf("magnum fix on your draft: %s %q, want a loop on the other reviewers' items", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
		t.Errorf("fix.dropped %+v: the start covers your draft as its ask did", evs)
	}
	r.wantAloneLoop(w.ID)

	l := newLookRig(t) // the look: the same draft stays off
	l.manual()
	l.edit(shopPR, func(f *FixLook) { f.PR.IsDraft = true })
	l.threads.set(7, l.colleagueThread(4322458360))
	l.fixTick()
	if v := l.wantOpen(fixwork.OpenOff, "a draft"); v.Off != fixwork.OpenOffDraft {
		t.Errorf("off %q, want the draft's", v.Off)
	}
	l.wantNothingQueued()
}

// A repository that is not manual stays as it is: a PR magnum has posted no
// review on is refused there, and the fixer's turn of a review that found
// nothing names it as before. Mutant: the manual rule applied to every
// repository.
func TestANonManualRepositoryStillNeedsMagnumsReview(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Watches[len(r.cfg.Watches)-1].ManualRepos = nil
	r.threads.set(7, r.colleaguesMinor())
	before := r.fixes.lookReadsOf() // the setup's tick (the push notes' pass)
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed ||
		q.Result != "magnum has posted no review on example/shop#7: nothing to fix" {
		t.Errorf("magnum fix: %s %q, want today's refusal", q.State, q.Result)
	}
	if n := r.fixes.lookReadsOf() - before; n != 0 {
		t.Errorf("the ask read magnum's look %d times on a repository that is not manual", n)
	}
}

// After the cycle, a colleague's thread the fixer left you under Needs you
// stays handed: the look says the PR needs you and starts no second loop on
// it, and a new comment of the colleague's after the cycle starts one
// (HF7). Mutant: the handed rule skipped in a manual repository.
func TestAManualRepositorysHandedThreadNeedsYouAndANewCommentStartsALoop(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.threads.set(7, r.colleaguesMinor())
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	_, run := r.turnOf(w.ID)
	r.head = headA
	r.report(run, nil, "4322458360 lib/sandbox.rb:185: whether stderr is the caller's: a product choice")
	r.rt.endFixer(run, store.RunEnded, "", false)
	for range 3 {
		r.fixTick()
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the loop is %s, want it held for your call", got.Phase)
	}
	r.clock.Add(time.Hour) // past the settle and the hands off
	r.editLook(func(l *FixLook) { l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(r.clock.Now()), r.clock.Now() })
	r.fixTick()
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || v.Verdict != "needs_you" || !strings.Contains(v.Why, "1 item needs you: 1 thread of a person") {
		t.Fatalf("verdict %+v, %v: want the handed thread to need you", v, ok)
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers started: the handed thread starts no second loop", n)
	}
	r.clock.Add(time.Minute)
	r.threads.mu.Lock()
	r.threads.comments[7] = append(r.threads.comments[7], github.PRComment{ID: 4400000801, URL: shopPage + "#issuecomment-4400000801",
		Body: "One more: the README needs the new flag", CreatedAt: r.clock.Now(), AuthorLogin: "rev-ann", AuthorType: "User",
		AuthorAssociation: "MEMBER"})
	r.threads.mu.Unlock()
	r.editLook(func(l *FixLook) {
		now := r.clock.Now()
		l.PR.GHUpdatedAt, l.PR.UpdatedAt, l.PR.ActivityAt = new(now), now, new(now)
	})
	r.clock.Add(10 * time.Minute) // the settle's quiet
	r.fixTick()
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 2 {
		v, _ := readOpenFile(r.e.openPath(r.work(w.ID)))
		t.Fatalf("%d fixers started (verdict %+v), want a second loop on the new comment", n, v)
	}
}
