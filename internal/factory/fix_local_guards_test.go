package factory

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The guards of a fix cycle's local rounds (fix_local.go, fix_escapes.go)
// whose mutants survived T5a's review (its P3-6), each with a row of its own.

// p3Only makes magnum's review the shop PR's fix fixes one a small fix may
// skip the local round for: two P3 findings, a comment, a verdict that does
// not block (the rig's default review has a P1 beside its P2).
func (r *localFixRig) p3Only() {
	r.fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.Review.Counts, pr.Review.Event, pr.Review.Verdict = [4]int{0, 0, 0, 2}, "COMMENT", store.VerdictNonBlocking
	})
}

// A fixer that committed nothing in its held turn has nothing to review:
// no local round runs, and its push turn pushes nothing and replies.
func TestAHeldTurnThatCommittedNothingRunsNoLocalRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headA) // the checkout's HEAD is still the head the cycle fixes
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds of a fixer that committed nothing", n)
	}
	if cs := r.workCycles(w.ID); len(cs) != 0 {
		t.Fatalf("the work's local rounds %+v, want none", cs)
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "skipped its local review of your commits: the fixer committed nothing") {
		t.Fatalf("the cycle's later turns %q, want the push turn", conts)
	}
}

// The skip rule's conditions, each alone, on a fix of 5 code lines that
// answers magnum's P3s alone, which skips the round: a P2 in magnum's
// review, an open problem, a blocking verdict, a Description ✗, another
// reviewer's unanswered item handed beside the turn's report, your
// decision handed so, and a measure git cannot make whole (a binary file
// of no type the measure knows, which git shows no line of) each run the
// round. The review's edits come before the fix starts, which reads it; the
// turn's before its end.
func TestEachConditionOfTheSkipRuleAloneRunsTheLocalRound(t *testing.T) {
	setReview := func(edit func(pr *FixPR)) func(r *localFixRig) {
		return func(r *localFixRig) { r.fixes.setFixPR(shopPR, edit) }
	}
	for _, tc := range []struct {
		name   string
		review func(r *localFixRig)
		turn   func(r *localFixRig, report string)
		skip   bool
	}{
		{name: "none: a P3 fix of 5 lines skips", skip: true},
		{name: "a P2", review: setReview(func(pr *FixPR) { pr.Review.Counts[2] = 1 })},
		{name: "an open problem", review: setReview(func(pr *FixPR) { pr.Review.Open, pr.Review.OpenCounts = 1, &[4]int{0, 0, 1, 0} })},
		{name: "a blocking verdict", review: setReview(func(pr *FixPR) { pr.Review.Verdict = store.VerdictBlocking })},
		{name: "a Description ✗", review: func(r *localFixRig) {
			writeReviewBody(r.t, r.layout.ReviewDir("example", "shop", 7, headA), "No problems found.\n\nDescription: ✗ the PR says it adds a test")
		}},
		{name: "another reviewer's item", turn: func(r *localFixRig, report string) {
			r.external(report, fixwork.ExternalItems{Author: "zhuravel", Threads: []fixwork.ExternalThread{{CommentID: 3101, Path: "app/models/offer.rb",
				Line: 12, Comments: []fixwork.ExternalComment{{ID: 3101, Author: "alice", Body: "Why a float here?"}}}}})
		}},
		{name: "your decision", turn: func(r *localFixRig, report string) {
			r.external(report, fixwork.ExternalItems{Author: "zhuravel", Decisions: []fixwork.ExternalThread{{CommentID: 2101, Path: "app/models/offer.rb",
				Line: 42, Answered: true, Decision: true}}})
		}},
		{name: "a binary file", turn: func(r *localFixRig, _ string) {
			r.mu.Lock()
			r.diff += "diff --git a/db/fixtures/rates.dat b/db/fixtures/rates.dat\nindex 1111111..2222222 100644\n" +
				"Binary files a/db/fixtures/rates.dat and b/db/fixtures/rates.dat differ\n"
			r.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			r.p3Only()
			if tc.review != nil {
				tc.review(r)
			}
			_, run := r.fixerAtWork(r.fixes, shopPR)
			if tc.turn != nil {
				tc.turn(r, r.reportOf(run))
			}
			r.heldTurn(run, headB)
			n, skipped := len(r.review.calls()), len(r.events(0, "fix.local_skipped"))
			if tc.skip && (n != 0 || skipped != 1) || !tc.skip && (n != 1 || skipped != 0) {
				t.Fatalf("%d local rounds, %d skips; want the round skipped %v", n, skipped, tc.skip)
			}
		})
	}
}

// external writes x as the other reviewers' file beside report, as the
// fixer's turn start writes it (fixwork.WriteExternalFile).
func (r *localFixRig) external(report string, x fixwork.ExternalItems) {
	r.t.Helper()
	if err := fixwork.WriteExternalFile(filepath.Join(filepath.Dir(report), fixwork.ExternalFile), x); err != nil {
		r.t.Fatal(err)
	}
}

// A local round that left the checkout at another head than the one it
// reviewed (a reviewer's pane that committed, or checked out) needs you:
// the fixer's commits are not pushed, no push turn goes out, and the
// round's cycle ends unavailable.
func TestALocalRoundThatMovedTheCheckoutNeedsYouUnpushed(t *testing.T) {
	var r *localFixRig
	moves := func(evalrun.LocalCase) evalrun.LocalResult {
		r.settleRig.mu.Lock()
		r.head = headC
		r.settleRig.mu.Unlock()
		return cleanRound(evalrun.LocalCase{})
	}
	r = newLocalFixRig(t, moves)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.wantStoppedUnpushed(w, "round 1 of the fix's local review left the checkout at ccccccc, not the fixer's bbbbbbb")
}

// wantStoppedUnpushed fails unless PR work w's loop ended needing you with
// words, its round's one cycle unavailable, with no push turn and no
// re-review asked.
func (r *localFixRig) wantStoppedUnpushed(w registry.PRWork, words string) {
	r.t.Helper()
	r.wantStoppedAfter(w, 1, words)
}

// wantStoppedAfter is wantStoppedUnpushed after n local rounds, each ended
// unavailable (a round and its run again: 2).
func (r *localFixRig) wantStoppedAfter(w registry.PRWork, n int, words string) {
	r.t.Helper()
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		r.t.Errorf("the loop is %s, want held for you", got.Phase)
	}
	if evs := r.eventsWith("fix.needs_you", words); len(evs) != 1 || !strings.Contains(evs[0].Text, "not pushed") {
		r.t.Errorf("fix.needs_you %+v, want %q, not pushed", r.events(0, "fix.needs_you"), words)
	}
	if conts := r.continues(); len(conts) != 0 {
		r.t.Errorf("the cycle's later turns %q, want no push turn", conts)
	}
	if cs := r.workCycles(w.ID); len(cs) != n || slices.ContainsFunc(cs, func(c registry.Cycle) bool { return c.Exit != registry.ExitUnavailable }) {
		r.t.Errorf("the work's local rounds %+v, want %d ended unavailable", cs, n)
	}
	for _, q := range r.reqs.reqs {
		if q.kind == "review" {
			r.t.Errorf("a re-review was asked of commits that were not pushed: %+v", q)
		}
	}
}

// A local round that did not finish (its review unavailable: an error, a
// timeout) never reads as clean: it runs again once, on the same head with
// the fixer's commits, the same roles, as the same round (DECISIONS "The
// factory resolves people's reviews"), and a run again that does not
// finish either needs you, the fixer's commits not pushed. The loop's end
// is a cause: its cycle hands nothing. Mutant: an endless rerun.
func TestALocalRoundThatDidNotFinishNeedsYouUnpushed(t *testing.T) {
	for _, outcome := range []string{pipeline.OutcomeError, pipeline.OutcomeTimeout} {
		t.Run(outcome, func(t *testing.T) {
			r := newLocalFixRig(t, func(evalrun.LocalCase) evalrun.LocalResult {
				return evalrun.LocalResult{Outcome: outcome, Error: "the judge's pane is gone"}
			})
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.heldTurn(run, headB)
			r.fixTick() // its run again
			r.wantStoppedAfter(w, 2, "round 1 of the fix's local review did not finish (review unavailable ("+outcome+")), and it had run again once already")
			calls := r.review.calls()
			if len(calls) != 2 || calls[1].HeadSHA != headB || !slices.Equal(calls[1].Roles, calls[0].Roles) {
				t.Fatalf("local rounds %+v, want the round and its run again on %s with the same roles", calls, headB[:7])
			}
			if evs := r.eventsWith("fix.local_again", "round 1 of the fix's local review runs again (review unavailable ("+outcome+"))"); len(evs) != 1 {
				t.Errorf("fix.local_again %+v, want the round's run again", r.events(0, "fix.local_again"))
			}
			if rec := r.shopCycles(); len(rec.Cycles) != 1 || rec.Cycles[0].End != cycleEndLocal {
				t.Errorf("the cycles record %+v, want the cycle ended for its local review", rec.Cycles)
			}
		})
	}
}

// A task's heavy stage waits while a fix cycle's local round holds the last
// heavy slot, and its wait names the fix's round (the slots count the fix
// rounds' with the tasks').
func TestATasksHeavyStageWaitsForAFixRoundsSlot(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.review.mu.Lock()
	r.review.block = make(chan struct{})
	r.review.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.tick() // the round launches, holding the heavy slot, and waits
	// The round's review call is made off the loop: wait for it before the check.
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	if got := r.work(w.ID); got.Phase != registry.PRWorkLocalReview || len(r.review.calls()) != 1 {
		t.Fatalf("the loop is %s with %d rounds, want its round at work", got.Phase, len(r.review.calls()))
	}
	task := r.task("PR-12430", registry.TaskActive, "local_review")
	if release, ok := r.e.heavy(r.ctx, task, heavyReview); ok {
		release()
		t.Fatal("the task took a heavy slot the fix's local round holds")
	}
	if got := r.reload(task.ID); got.WaitsWho != "heavy" || got.WaitsWhat != "example/shop#7's local review runs" {
		t.Errorf("the task waits %q: %q, want the fix's round named", got.WaitsWho, got.WaitsWhat)
	}
	r.review.mu.Lock()
	close(r.review.block)
	r.review.block = nil
	r.review.mu.Unlock()
	r.e.waitBackground()
}

// No fix round starts while the factory starts no new work (a drain, your
// pause), nor while magnum runs a real round: the round waits, saying why,
// and starts once that is over.
func TestAFixRoundWaitsForTheDrainThePauseAndMagnumsRounds(t *testing.T) {
	for _, tc := range []struct {
		name, wait string
		hold, lift func(r *localFixRig)
	}{
		{"your pause", "the factory starts no new work now (a drain or your pause)",
			func(r *localFixRig) { r.pause(time.Time{}, "lunch") },
			func(r *localFixRig) { r.resume() }},
		{"magnum's round", "magnum reviews example/shop#9; the fix's local round yields to it",
			func(r *localFixRig) { r.magnumBusy("magnum reviews example/shop#9") },
			func(r *localFixRig) { r.magnumBusy("") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			_, run := r.fixerAtWork(r.fixes, shopPR)
			tc.hold(r)
			r.heldTurn(run, headB)
			r.fixTick()
			if n := len(r.review.calls()); n != 0 {
				t.Fatalf("%d local rounds while %s holds them", n, tc.name)
			}
			if evs := r.eventsWith("fix.waits", tc.wait); len(evs) != 1 {
				t.Fatalf("fix.waits %+v, want %q", r.events(0, "fix.waits"), tc.wait)
			}
			tc.lift(r)
			r.fixTick()
			if n := len(r.review.calls()); n != 1 {
				t.Fatalf("%d local rounds once it is over, want one", n)
			}
		})
	}
}

// magnumBusy makes magnum's daemon busy with a real round, as why says
// ("": not busy).
func (r *localFixRig) magnumBusy(why string) {
	r.magnum.mu.Lock()
	defer r.magnum.mu.Unlock()
	r.magnum.busy = why
}

// resume lifts your pause of the factory (`magnum resume`), as the next
// tick reads it.
func (r *localFixRig) resume() {
	r.t.Helper()
	if err := RemovePause(r.layout); err != nil {
		r.t.Fatal(err)
	}
}

// A loop's end other than your stop (a failure, a needs-you) ends the
// local round that runs: the round writes no result, and its review cycle
// closes as the operator's end at the first tick after the round ended (a
// refusal it found would be marked first: TestAStopOfTheLoopKeepsItsRoundsRefusal).
func TestALoopsEndStopsItsLocalRound(t *testing.T) {
	for _, end := range []loopEnding{
		{kind: "fix.failed", cause: causeFailed, msg: "fix loop ended: the fixer's session is gone"},
		{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: the PR needs you"},
	} {
		t.Run(end.kind, func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			r.review.mu.Lock()
			r.review.block = make(chan struct{})
			r.review.mu.Unlock()
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.settleRig.mu.Lock()
			r.head = headB
			r.settleRig.mu.Unlock()
			r.report(run, []string{headB[:7]})
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.tick() // the round launches, and waits
			r.e.endFixLoop(r.ctx, r.work(w.ID), end)
			ended := make(chan struct{})
			go func() {
				r.e.waitBackground()
				close(ended)
			}()
			select {
			case <-ended:
			case <-time.After(30 * time.Second): // a round the end left running waits for its reviewer for good
				r.review.mu.Lock()
				close(r.review.block)
				r.review.mu.Unlock()
				<-ended
				t.Fatal("the loop's end left its local round running")
			}
			r.tick() // the cut round ended: the tick ends its cycle (markRefusedRounds)
			cs := r.workCycles(w.ID)
			if len(cs) != 1 || cs[0].Exit != registry.ExitOperator || cs[0].Ended.IsZero() {
				t.Fatalf("the ended loop's local rounds %+v, want its round closed as the operator's end", cs)
			}
			if _, ok, err := readRoundResult(r.e.workDir(w), cs[0].N); err != nil || ok {
				t.Fatalf("the stopped round left a result (%v, %v)", ok, err)
			}
		})
	}
}

// A second read of the same re-review (the next daemon after a restart
// between the record and the loop's end, or a tick the end did not finish)
// writes no second record and says the same end.
func TestASecondReadOfTheSameReReviewWritesNoSecondEscapeRecord(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.reReviewed(w, headC, PostedFinding{ID: 911, Path: "app/models/offer.rb", StartLine: 43, EndLine: 43, Priority: "P2",
		Title: "the total skips the first item"})
	first := r.escapeChecks(w)
	if len(first) != 1 || len(first[0].Reversals) != 1 {
		t.Fatalf("the escape checks %+v, want the reversal", first)
	}
	w = r.work(w.ID)
	tu, ok, err := r.e.readTurn(w)
	if err != nil || !ok {
		t.Fatalf("the turn: %v, %v", ok, err)
	}
	l := r.loop(w.ID)
	if l.ReReview == nil {
		t.Fatal("the loop's record names no re-review")
	}
	again := reversalWords(r.e.localEscapes(context.WithoutCancel(r.ctx), w, l.ReReview, tu))
	if !strings.Contains(again, "P2 app/models/offer.rb:43") || !strings.Contains(again, "oscillation") {
		t.Errorf("the second read says %q, want the same reversal's end", again)
	}
	if got := r.escapeChecks(w); !slices.EqualFunc(got, first, func(a, b fixEscapeCheck) bool { return a.Ref == b.Ref && a.At.Equal(b.At) }) {
		t.Errorf("the escape checks after a second read %+v, want the first's alone", got)
	}
}

// A posted finding near a local finding that was never handed to the fixer
// (the cap's round, whose safe stop pushed its P2 at :50 as it was) is
// caught: neither an escape nor a reversal, and the loop goes on to its next
// cycle.
func TestAPublicFindingNearALocalFindingNeverHandedIsNoReversal(t *testing.T) {
	r := newLocalFixRig(t, blockingRound("P2", 42, store.VerdictNonBlocking), blockingRound("P2", 50, store.VerdictNonBlocking))
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC) // round 2 blocks at the cap: its safe stop pushes, its P2 handed to nobody
	r.pushTurn(w, headC)
	w = r.work(w.ID)
	r.reReviewed(w, headC, PostedFinding{ID: 921, Path: "app/models/offer.rb", StartLine: 51, EndLine: 51, Priority: "P2",
		Title: "the total skips the last item"})
	cs := r.escapeChecks(w)
	if len(cs) != 1 || cs[0].Posted != 1 || len(cs[0].Escapes) != 0 || len(cs[0].Reversals) != 0 {
		t.Fatalf("the escape checks %+v, want the posted P2 caught: no escape, no reversal", cs)
	}
	if got := r.work(w.ID); got.Cycle != 2 || got.Phase != registry.PRWorkFixing {
		t.Fatalf("after the re-review the loop is %s at cycle %d, want cycle 2 fixing magnum's findings", got.Phase, got.Cycle)
	}
	if evs := r.eventsWith("fix.needs_you", "oscillation"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v over a finding no fixer was handed", evs)
	}
}
