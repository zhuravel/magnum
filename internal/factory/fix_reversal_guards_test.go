package factory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
)

// The guards of the reversal's hold and of the look's raise beside a held
// loop (P3-1 of the review of the keepgoing branch: each one's mutant
// passed the whole factory package).

// reversalThreads edits, under the fake's lock, the shop PR's threads that
// postedOn put on GitHub.
func (r *localFixRig) reversalThreads(edit func(ths []github.Thread) []github.Thread) {
	r.threads.mu.Lock()
	defer r.threads.mu.Unlock()
	r.threads.threads[7] = edit(r.threads.threads[7])
}

// endedAsBefore fails unless PR work w's loop ended at cycle 1, held for you
// in the reversal's words, holding no thread.
func (r *localFixRig) endedAsBefore(w registry.PRWork) {
	r.t.Helper()
	got := r.work(w.ID)
	if evs := r.eventsWith("fix.needs_you", "oscillation"); got.Phase != registry.PRWorkHeld || got.Cycle != 1 || len(evs) != 1 {
		r.t.Fatalf("the loop is %s at cycle %d, needs you %+v, reversal %+v; want it held at cycle 1 in the reversal's words", got.Phase,
			got.Cycle, r.events(0, "fix.needs_you"), r.events(0, "fix.reversal"))
	}
	if l := r.loop(w.ID); len(l.Holds) != 0 {
		r.t.Errorf("the ended loop holds %+v", l.Holds)
	}
}

// The thread at the reversal's place whose first comment, of the posted
// review, is rev-ann's is no thread of magnum's: nothing could decide a call
// of magnum's there, so the loop ends as before. Mutant: the check that the
// thread is magnum's own cut (the loop went on, holding rev-ann's thread).
func TestAThreadOfAnotherReviewerAtTheReversalsPlaceIsNotHeld(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.reversalThreads(func(ths []github.Thread) []github.Thread {
		for i, th := range ths {
			if th.Comments[0].ID == reversedThread {
				ths[i].Comments[0].AuthorLogin, ths[i].Comments[0].AuthorType = "rev-ann", "User"
			}
		}
		return ths
	})
	r.claimsAt(headC)
	r.fixTick()
	r.endedAsBefore(w)
}

// magnum's older thread at the reversal's place (an earlier review's, of
// another review id) beside the one the posted review started: the loop
// holds the posted review's alone. Mutant: the review id's check cut (two
// threads matched, and the loop ended as before).
func TestMagnumsOlderThreadAtTheReversalsPlaceIsNotHeld(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	older := thread(4400000800, reversed.Path, reversed.EndLine, r.clock.Now().Add(-3*time.Hour), []string{"talkable"},
		"**[P2] the total skips the tax**")
	older.ID, older.Comments[0].ReviewID = "PRRT_older", 7000
	r.reversalThreads(func(ths []github.Thread) []github.Thread { return append(ths, older) })
	r.claimsAt(headC)
	r.fixTick()
	w = r.work(w.ID)
	if l := r.loop(w.ID); w.Cycle != 2 || len(l.Holds) != 1 || l.Holds[0].CommentID != reversedThread {
		t.Fatalf("the loop is %s at cycle %d, holding %+v; want cycle 2 holding the posted review's thread %d", w.Phase, w.Cycle, l.Holds,
			reversedThread)
	}
}

// Two threads of the posted review at the reversal's place: the loop cannot
// tell which one the call is in, and ends as before. Mutant: the check of
// exactly one match cut (the loop went on, holding the first).
func TestTwoThreadsAtTheReversalsPlaceEndTheLoopAsBefore(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	twin := thread(4400000990, reversed.Path, reversed.EndLine, r.clock.Now(), []string{"talkable"}, "**[P2] the total skips the first item**")
	twin.ID, twin.Comments[0].ReviewID = "PRRT_twin", 7001
	r.reversalThreads(func(ths []github.Thread) []github.Thread { return append(ths, twin) })
	r.claimsAt(headC)
	r.fixTick()
	r.endedAsBefore(w)
}

// magnum's last review is another review on GitHub than the posted round's
// (its review id is not the round's): its counts are not that round's
// findings, so nothing says what work is left beside the reversal, and the
// loop ends as before. Mutant: foundBeside's match of the last review to
// the posted round by review id cut (the loop went on with the other
// review's counts, holding the reversal's thread).
func TestALastReviewThatIsNotThePostedRoundsEndsTheLoopAsBefore(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	fp.Review.ReviewID = 7002 // another review on GitHub than the posted round's 7001
	r.fixes.prs[shopPR] = fp
	r.fixes.mu.Unlock()
	r.claimsAt(headC)
	r.fixTick()
	r.endedAsBefore(w)
}

// The next cycle's read of the other reviewers' items fails, and the file
// that would name the held thread alone cannot be written either: the
// fixer's prompt waits (no turn goes out), saying why, and fix.external says
// the file could not be written. Mutant: the wait cut (the prompt went out
// with no file naming the held thread).
func TestAHeldThreadTheFileCannotNameHoldsThePrompt(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.claimsAt(headC)
	r.threads.mu.Lock()
	r.threads.err, r.threads.errOn = errors.New("HTTP 502"), "reviews" // the loop end reads the threads alone
	r.threads.mu.Unlock()
	r.rt.mu.Lock()
	seq, turns, dir := r.rt.fixer.seq, len(r.rt.fixer.turns), r.rt.fixer.reportDir
	r.rt.mu.Unlock()
	for n := seq + 1; n <= seq+2; n++ { // the next runs' external files are directories: no file can be written there
		if err := os.MkdirAll(filepath.Join(dir, "reviews", "factory-fix", "fix", fmt.Sprintf("r-fix-%d", n), fixwork.ExternalFile, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.fixTick()
	r.rt.mu.Lock()
	n := len(r.rt.fixer.turns)
	r.rt.mu.Unlock()
	if got := r.work(w.ID); got.Cycle != 2 || n != turns {
		t.Fatalf("the loop is %s at cycle %d with %d turns out (%d before); want cycle 2 waiting to prompt its fixer", got.Phase, got.Cycle, n,
			turns)
	}
	if evs := r.eventsWith("fix.waits", "the threads the loop holds: the file that names them to the fixer could not be written"); len(evs) != 1 {
		t.Errorf("fix.waits %+v, want the prompt's wait for the held thread's file", r.events(0, "fix.waits"))
	}
	if evs := r.eventsWith("fix.external", "the 1 thread the loop holds for you could not be written either"); len(evs) == 0 {
		t.Errorf("fix.external %+v", r.events(0, "fix.external"))
	}
}

// A loop's record whose end's attention still stands while its work is no
// longer held for you (idle: a closed PR's, or a start of yours since) asks
// you nothing through the look: the look's raise names its items alone.
// Mutant: the check of the held phase (heldWhy, once heldCalls) cut (the
// raise named the loop's call).
func TestALoopNoLongerHeldGivesTheLooksRaiseNoCalls(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick()
	r.clock.Add(time.Minute)
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th, r.heldCallThread())
	r.heldLoop()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, []string{registry.PRWorkHeld}, registry.PRWorkIdle, nil); err != nil {
		t.Fatal(err)
	}
	r.touch(shopPR)
	r.tick() // the look raises what the loop left
	raises := r.raises()
	if len(raises) != 1 || raises[0].Why != attention.LookRaiseText(1, []string{th.Comments[0].URL}) {
		t.Fatalf("raises = %+v, want the look's item alone", raises)
	}
	if strings.Contains(raises[0].Why, heldLoopCall.Action) {
		t.Errorf("the raise names the call of a loop that is not held: %q", raises[0].Why)
	}
}
