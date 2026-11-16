package factory

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's starts on your decisions, a review's Description line, the
// work beside a person's waiting item, an optional call, and the factory's
// drain of a loop's next cycle: the ports of the engine's fix_decide_test,
// fix_description_test, fix_open_waits_test, fix_optional_test and
// fix_loop_test drain tests, under their names.

// turnFile is the external file beside the report of the shop PR's fixer's
// turn.
func (r *lookRig) turnFile() fixwork.ExternalItems {
	r.t.Helper()
	t, ok, err := r.e.readTurn(r.work(r.w.ID))
	if err != nil || !ok {
		r.t.Fatalf("no turn of the fixer: %v, %v", ok, err)
	}
	x, ok := fixwork.ReadExternalFile(filepath.Dir(t.Report))
	if !ok {
		r.t.Fatalf("no external file beside the report %s", t.Report)
	}
	return x
}

// Autofix starts no loop over an attention whose call you did not decide:
// the look's read shows no decision of yours, and nothing else is open, so
// the attention still asks you.
func TestAutofixStartsNoLoopOverACallYouDidNotDecide(t *testing.T) {
	r := newLookRig(t)
	r.callBeside(r.callThread(false))
	r.edit(shopPR, func(l *FixLook) { // magnum's review found nothing new: the call is all that is open
		l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{}, store.VerdictClean, "COMMENT"
		sum := l.Review
		l.Stands = &sum
	})
	r.fixTick()
	r.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
	r.wantNothingQueued()
}

// Under autofix = "open" your decision is new work for the look: the
// thread's key changes with your reply, and an attention whose calls you
// all decided stops nothing, so the loop starts by itself once the PR
// settled, and its fixer gets the decision.
func TestTheLookStartsALoopOnYourDecisionAfterTheSettle(t *testing.T) {
	r := newLookRig(t)
	th := r.callThread(false)
	calls := r.callBeside(th)
	callAt := r.clock.Now().Add(-30 * time.Minute)
	msg := store.Deref(r.fixes.looks[shopPR].PR.LastError)
	if err := r.e.writeLoop(r.work(r.w.ID), fixLoop{Work: r.w.ID, StartedAt: callAt.Add(-time.Hour), By: "magnum fix", Ended: causeNeedsYou,
		Attention: &loopAttention{Why: strings.TrimPrefix(msg, "fix: "), Cause: causeNeedsYou, At: callAt},
		Calls:     map[string]time.Time{calls[0].Thread: callAt}}); err != nil {
		t.Fatal(err)
	}
	decided := youSay(th, besideThread+3, "Keep stderr: fix the drop.", r.clock.Now().Add(-10*time.Minute))
	r.threads.set(7, decided)
	r.edit(shopPR, func(l *FixLook) { // magnum's review found nothing new; your reply is the PR's activity
		l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{}, store.VerdictClean, "COMMENT"
		sum := l.Review
		l.Stands = &sum
		at := r.clock.Now().Add(-10 * time.Minute)
		l.PR.ActivityAt, l.PR.GHUpdatedAt = &at, &at
	})
	r.fixTick()
	r.wantAutofixLoop()
	if x := r.turnFile(); len(x.Threads) != 1 || !x.Threads[0].Decision {
		t.Errorf("external threads = %+v, want your decision", x.Threads)
	}
}

// Under autofix = "open" a clean review of the head whose body finds the
// description untrue is work: the look starts a loop on it, whose prompt
// hands the review as findings (P3-2 of T4d.1's review: the Description
// line is an item of the factory's look).
func TestTheLookStartsALoopOnAReviewsDescriptionLine(t *testing.T) {
	r := newLookRig(t)
	writeReviewBody(t, r.layout.ReviewDir("example", "shop", 7, headA), "No problems found.\n\nDescription: ✗ the Test Plan counts 21 checks")
	r.fixTick()
	r.wantAutofixLoop()
	if starts := r.rt.fixerStarts(); len(starts) != 1 || starts[0].Input.NoFindings {
		t.Errorf("fixer starts %+v, want one whose prompt hands the review's findings", starts)
	}
}

// The loop the look starts while a person's handed items wait is limited to
// the work never handed: its fixer's file marks each waiting item `waits`
// (the loop's Waits, the items' keys), which the skill leaves alone, so no
// push or reply answers a colleague's open question before the author did;
// the item it never had is not marked. The first loop's hand-off of the
// colleague's thread is seeded here (the engine's test ran that loop).
func TestTheLoopOverAPersonsWaitingItemLeavesItAlone(t *testing.T) {
	r := newLookRig(t)
	person := thread(4322458360, "lib/sandbox.rb", 185, r.clock.Now().Add(-time.Hour), []string{"rev-ann"}, "Why does it run twice?")
	lint := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now().Add(-10*time.Minute), []string{"lint-bot"}, "Repeated describe block")
	r.threads.set(7, person, lint)
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Starts: []time.Time{r.clock.Now().Add(-2 * time.Hour)},
		Handed: map[string]time.Time{fixwork.ThreadKey(4322458360, 4322458360): r.clock.Now().Add(-2 * time.Hour)}})
	r.fixTick()
	r.wantAutofixLoop()
	if l := r.ledger(); len(l.Starts) != 2 {
		t.Errorf("ledger starts = %v, want the second loop's", l.Starts)
	}
	waits := map[int64]bool{}
	for _, th := range r.turnFile().Threads {
		waits[th.CommentID] = th.Waits
	}
	if !waits[4322458360] || waits[4322458500] {
		t.Errorf("waits in the second loop's file = %v, want the colleague's thread alone", waits)
	}
}

// The fixer of the look's loop left an optional call (a P3 author's call
// it lists so): the look starts no other loop on it, the PR is idle, and
// its verdict names the call with its link, for the merge. The loop's end
// with the call is T4a.3a's (TestALoopEndsAsDoneWhenItsOptionalCallIsAllThatIsLeft);
// its record is seeded here.
func TestTheLookLeavesAnOptionalCallToTheMerge(t *testing.T) {
	r := newLookRig(t)
	const optional = 4302866759
	link := shopPage + "#discussion_r4302866759"
	r.edit(shopPR, func(l *FixLook) {
		l.Review.Counts, l.Review.Verdict = [4]int{0, 0, 0, 1}, store.VerdictBlocking
		sum := l.Review
		l.Stands = &sum
	})
	mine := thread(optional, "app/models/offer.rb", 42, r.clock.Now().Add(-2*time.Hour), []string{"talkable"}, "**[P3] Rename the total**")
	mine.Comments[0].ReviewID = 1
	r.threads.set(7, mine)
	if err := r.e.writeLoop(r.work(r.w.ID), fixLoop{Work: r.w.ID, StartedAt: r.clock.Now().Add(-90 * time.Minute), By: "autofix", Ended: "done",
		Optional: []fixwork.OptionalCall{{Thread: optional, URL: link, At: r.clock.Now().Add(-80 * time.Minute)}}}); err != nil {
		t.Fatal(err)
	}
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")},
		Handed: map[string]time.Time{fixwork.ReviewKey("r-review"): r.clock.Now().Add(-80 * time.Minute)}})
	for range 3 {
		r.clock.Add(31 * time.Minute)
		r.fixTick()
	}
	r.wantNothingQueued()
	v := r.wantOpen(fixwork.OpenIdle, "1 optional call: "+link)
	if !slices.Equal(v.Optional, []string{link}) {
		t.Errorf("verdict's optional calls = %q", v.Optional)
	}
}

// drainedAtCycle2 runs the shop PR's loop to its push's re-review with a
// P1, which magnum posts while the factory drains for a restart: its next
// cycle goes back in line and waits there.
func drainedAtCycle2(t *testing.T) (*settleRig, registry.PRWork) {
	t.Helper()
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.e.drainerAlive = func(Drain) bool { return true }
	r.installDrain(4242)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || got.Cycle != 2 || len(r.rt.fixerStarts()) != 1 {
		t.Fatalf("during the drain the loop is %s at cycle %d with %d fixer starts, want cycle 2 queued and no new start", got.Phase, got.Cycle,
			len(r.rt.fixerStarts()))
	}
	return r, w
}

// wantCycle2 fails unless the shop PR's loop went on to cycle 2's turn, with
// nothing failed.
func wantCycle2(t *testing.T, r *settleRig, w registry.PRWork) {
	t.Helper()
	r.fixTick()
	if turn, ok, err := r.e.readTurn(r.work(w.ID)); err != nil || !ok || turn.Cycle != 2 || turn.Run == "" {
		t.Fatalf("cycle 2's turn = %+v (%v, %v) after the drain, want it out", turn, ok, err)
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Errorf("fix.failed %+v", evs)
	}
}

// The factory's drain for a restart starts no fixer: a loop whose re-review
// posts during it waits with its next cycle in line, saying so, and the
// restart's daemon goes on with it.
func TestADrainStartsNoFixCycle(t *testing.T) {
	r, w := drainedAtCycle2(t)
	if evs := r.eventsWith("fix.waits", "the factory daemon is restarting"); len(evs) == 0 {
		t.Errorf("fix.waits %+v, want the drain named", r.events(0, "fix.waits"))
	}
	r.restartAfterTheDrain()
	wantCycle2(t, r, w)
}

// A drain lifted without a restart (its command gone) gives the loop it
// held its next cycle at the next tick: it is not stranded in line until
// the next start.
func TestALiftedDrainContinuesTheLoopItHeld(t *testing.T) {
	r, w := drainedAtCycle2(t)
	r.e.drainerAlive = func(Drain) bool { return false }
	r.tick() // the drainer is gone: the drain is lifted
	wantCycle2(t, r, w)
}

// A drain the CLI ends itself without a restart (`magnum factory install
// --drain` interrupted or timed out removes drain.json) also gives the loop
// it held its next cycle at the next tick.
func TestADrainEndedWithoutARestartContinuesTheLoopItHeld(t *testing.T) {
	r, w := drainedAtCycle2(t)
	if err := LiftDrain(r.layout, r.e.heldDrain()); err != nil {
		t.Fatal(err)
	}
	wantCycle2(t, r, w)
}
