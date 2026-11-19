package factory

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
)

// The fix loop goes on beside a reversal (DECISIONS "A fix loop goes on
// beside a reversal, and the look's raise keeps the loop's calls"): a
// public finding on the lines of a local finding the fixer fixed in the
// cycle (fix_escapes.go) holds only its own thread. When magnum's re-review
// leaves the fixer other work and the cap allows a cycle, the loop runs it,
// carrying the reversal as a call in magnum's thread and holding that
// thread for you (the next cycles' files name it, and the fixer leaves it
// alone); with nothing else left, or at the cap, it ends as before.

// reversed is magnum's posted P2 a line from the P2 the fixer fixed in
// cycle 1's local round (aCycleOfTwoRounds): a reversal of the local fix.
var reversed = PostedFinding{ID: 911, Path: "app/models/offer.rb", StartLine: 43, EndLine: 43, Priority: "P2",
	Title: "the total skips the first item"}

// aNewP1 is a P1 of magnum's re-review far from every local finding: work
// the fixer can do.
var aNewP1 = PostedFinding{ID: 912, Path: "app/models/cart.rb", StartLine: 7, EndLine: 7, Priority: "P1", Title: "the cart drops the tax"}

// reversedThread is the thread of magnum's own that the reversal starts on
// GitHub (postedOn: 4400000000 plus the finding's id).
const reversedThread = 4400000911

// postedOn ends magnum's re-review of PR work w's push of head as posted,
// review reviewID on GitHub (magnum's last review and its posted round
// alike), with its posted findings, each in a thread of magnum's own that
// review started (its first comment 4400000000 plus the finding's id),
// beside the threads GitHub showed before. The lane does not run.
func (r *localFixRig) postedOn(w registry.PRWork, head string, reviewID int64, posted ...PostedFinding) {
	r.t.Helper()
	var counts [4]int
	var ths []github.Thread
	for _, f := range posted {
		if i := slices.Index([]string{"P0", "P1", "P2", "P3"}, f.Priority); i >= 0 {
			counts[i]++
		}
		th := thread(4400000000+f.ID, f.Path, f.EndLine, r.clock.Now(), []string{"talkable"}, "**["+f.Priority+"] "+f.Title+"**")
		th.Comments[0].ReviewID = reviewID
		ths = append(ths, th)
	}
	r.magnum.mu.Lock()
	r.magnum.posted[shopPR] = append(r.magnum.posted[shopPR], PostedRound{RunID: "r-rereview", Round: 2, Head: head, ReviewID: reviewID,
		Start: r.clock.Now(), Findings: posted, Counts: counts, Counted: true})
	r.magnum.mu.Unlock()
	r.magnumReviews(head, counts)
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	fp.Review.ReviewID = reviewID
	r.fixes.prs[shopPR] = fp
	r.fixes.mu.Unlock()
	r.threads.mu.Lock()
	r.threads.threads[7] = append(r.threads.threads[7], ths...)
	r.threads.mu.Unlock()
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: w.Cycle, Head: head}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
}

// turnExternal is the external file beside the report of PR work w's turn,
// which must be there.
func (r *localFixRig) turnExternal(w registry.PRWork) fixwork.ExternalItems {
	r.t.Helper()
	turn, ok, err := r.e.readTurn(r.work(w.ID))
	if err != nil || !ok || turn.Report == "" {
		r.t.Fatalf("no turn of the fixer on the shop PR: %+v, %v, %v", turn, ok, err)
	}
	x, ok := fixwork.ReadExternalFile(filepath.Dir(turn.Report))
	if !ok {
		r.t.Fatalf("no external file beside the report %s", turn.Report)
	}
	return x
}

// claimsAt has the fix checkout's next claim answer head, the PR's head
// then (the re-review's, for a next cycle).
func (r *localFixRig) claimsAt(head string) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	r.copies.fix.claimed.Head = head
}

// wentOnBeside runs cycle 1 (aCycleOfTwoRounds) and magnum's re-review of
// its push, which posts the reversal and a new P1: the loop goes on.
func wentOnBeside(t *testing.T) (*localFixRig, registry.PRWork) {
	t.Helper()
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.claimsAt(headC)
	r.fixTick()
	w = r.work(w.ID)
	return r, w
}

// A re-review with a reversal and a new P1: the loop goes on to cycle 2 on
// the P1, the reversal carried as a call in magnum's thread (the words its
// carried calls use) and that thread held, which the next cycle's external
// file names (its first comment's id and its place) for the fixer to leave
// alone. fix.reversal says so, and no attention is raised while the loop
// runs (KG5). Today's code ended the loop on any reversal.
func TestAReversalBesideNewWorkGoesOnHoldingItsThread(t *testing.T) {
	r, w := wentOnBeside(t)
	if w.Cycle != 2 || w.Phase == registry.PRWorkHeld || w.Phase == registry.PRWorkIdle {
		t.Fatalf("after the re-review the loop is %s at cycle %d, want cycle 2 at work on the P1", w.Phase, w.Cycle)
	}
	if evs := r.eventsWith("fix.reversal", "the loop goes on with 1 finding; 1 reversal waits for you at P2 app/models/offer.rb:43"); len(evs) != 1 {
		t.Fatalf("fix.reversal %+v", r.events(0, "fix.reversal"))
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("the loop ended needing you: %+v", evs)
	}
	l := r.loop(w.ID)
	if len(l.Holds) != 1 || l.Holds[0].CommentID != reversedThread || l.Holds[0].Path != reversed.Path || l.Holds[0].Line != 43 ||
		l.Holds[0].Priority != "P2" {
		t.Fatalf("the loop holds %+v, want magnum's thread %d at app/models/offer.rb:43", l.Holds, reversedThread)
	}
	if _, ok := l.Calls["4400000911"]; !ok {
		t.Errorf("the loop's calls %v lack the reversal's thread", l.Calls)
	}
	calls := fixwork.FixCalls(l.state(), shopPage, "example/shop#7")
	if len(calls) != 1 || calls[0].Thread != "4400000911" ||
		!strings.HasPrefix(calls[0].Action, "decide magnum's P2 on app/models/offer.rb:43: ") {
		t.Fatalf("the loop's carried calls %+v, want the reversal's in magnum's thread", calls)
	}
	for _, a := range r.reqs.attentions(t) {
		if a.Raise {
			t.Errorf("an attention was raised while the loop runs: %+v", a)
		}
	}
	x := r.turnExternal(w)
	if len(x.Held) != 1 || x.Held[0].CommentID != reversedThread || x.Held[0].Path != reversed.Path || x.Held[0].Line != 43 ||
		!strings.HasSuffix(x.Held[0].URL, "#discussion_r4400000911") {
		t.Fatalf("the next cycle's file holds %+v, want the reversal's thread", x.Held)
	}
}

// The next cycle's read of the other reviewers' items fails: its fixer
// still gets the file that names the held thread, alone (no other
// reviewer's item), and fix.external says so; the loop records that it did
// not get the other reviewers' items.
func TestAFailedReadOfTheOthersStillNamesTheHeldThread(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.claimsAt(headC)
	r.threads.mu.Lock()
	r.threads.err, r.threads.errOn = errors.New("HTTP 502"), "reviews" // the loop end reads the threads alone
	r.threads.mu.Unlock()
	r.fixTick()
	w = r.work(w.ID)
	x := r.turnExternal(w)
	if len(x.Held) != 1 || x.Held[0].CommentID != reversedThread || len(x.Threads) != 0 || len(x.Conversation) != 0 {
		t.Fatalf("the next cycle's file %+v, want the held thread alone", x)
	}
	if evs := r.eventsWith("fix.external", "names only the 1 thread of magnum's the loop holds for you"); len(evs) != 1 {
		t.Errorf("fix.external %+v", r.events(0, "fix.external"))
	}
	if l := r.loop(w.ID); !strings.HasPrefix(l.OthersUnread, "not read (") {
		t.Errorf("the loop's record says the fixer got %q of the others' items, want not read", l.OthersUnread)
	}
}

// A re-review whose only finding is the reversal (counted in magnum's
// review, as live): the loop ends needing you in the reversal's words, as
// before; it never starts a cycle with no work.
func TestAReversalAloneEndsTheLoopAsBefore(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed)
	r.fixTick()
	got := r.work(w.ID)
	evs := r.eventsWith("fix.needs_you", "oscillation")
	if got.Phase != registry.PRWorkHeld || got.Cycle != 1 || len(evs) != 1 || !strings.Contains(evs[0].Text, "P2 app/models/offer.rb:43") {
		t.Fatalf("the loop is %s at cycle %d, needs you %+v; want held at cycle 1 in the reversal's words", got.Phase, got.Cycle,
			r.events(0, "fix.needs_you"))
	}
	if l := r.loop(w.ID); len(l.Holds) != 0 {
		t.Errorf("the ended loop holds %+v", l.Holds)
	}
}

// A reversal whose thread magnum's review does not show on GitHub (none of
// its threads is at the reversal's place): nothing could decide a call
// there, so the loop ends as before, needing you in the reversal's words.
func TestAReversalWhoseThreadIsNotFoundEndsTheLoopAsBefore(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.threads.mu.Lock()
	r.threads.threads[7] = slices.DeleteFunc(r.threads.threads[7], func(th github.Thread) bool { return th.Comments[0].ID == reversedThread })
	r.threads.mu.Unlock()
	r.fixTick()
	got := r.work(w.ID)
	if evs := r.eventsWith("fix.needs_you", "oscillation"); got.Phase != registry.PRWorkHeld || got.Cycle != 1 || len(evs) != 1 {
		t.Fatalf("the loop is %s at cycle %d, needs you %+v; want held in the reversal's words", got.Phase, got.Cycle, r.events(0, "fix.needs_you"))
	}
}

// At the cap: a reversal beside other work ends as capped, the cap's words
// first, then the reversal's, then the calls the loop has (the cap holds
// the look's start); a reversal alone at the cap ends as before, needing
// you in its words.
func TestAReversalAtTheCap(t *testing.T) {
	const call = "4322458360 lib/sandbox.rb:185: not fixed. keeping stderr is a product choice"
	for _, tc := range []struct {
		name   string
		posted []PostedFinding
		kind   string
		order  []string
	}{
		{"beside other work", []PostedFinding{reversed, aNewP1}, "fix.capped",
			[]string{"1 fix cycle, 1 finding left: ", "oscillation", "4322458360"}},
		{"alone", []PostedFinding{reversed}, "fix.needs_you", []string{"fix: magnum's re-review of", "oscillation", "4322458360"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w := aCycleOfTwoRounds(t)
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 1) }); err != nil {
				t.Fatal(err)
			}
			l := r.loop(w.ID)
			l.NeedsYou = []string{call}
			if err := r.e.writeLoop(w, l); err != nil {
				t.Fatal(err)
			}
			r.postedOn(r.work(w.ID), headC, 7001, tc.posted...)
			r.fixTick()
			evs := r.events(0, tc.kind)
			if len(evs) != 1 {
				t.Fatalf("%s %+v; the loop is %s", tc.kind, evs, r.work(w.ID).Phase)
			}
			at := -1
			for _, words := range tc.order {
				i := strings.Index(evs[0].Text, words)
				if i <= at {
					t.Fatalf("%s %q: %q missing or out of order (want %q)", tc.kind, evs[0].Text, words, tc.order)
				}
				at = i
			}
			if tc.kind == "fix.needs_you" && strings.Contains(evs[0].Text, "fix cycle") {
				t.Errorf("the reversal alone at the cap says the cap's words: %q", evs[0].Text)
			}
		})
	}
}

// The carried reversal is no work of the next cycle's: its fixer reports
// nothing of it, and the loop still carries it, so magnum's clean re-review
// of cycle 2's push ends the loop needing you for it (the call to decide
// magnum's P2 in its thread), never clean.
func TestTheHeldReversalStaysACallThroughTheNextCycle(t *testing.T) {
	r, w := wentOnBeside(t)
	_, run := r.turnOf(w.ID)
	r.heldTurn(run, headD)
	r.pushTurn(w, headD)
	w = r.work(w.ID)
	l := r.loop(w.ID)
	if w.Cycle != 2 || l.ReReview == nil || l.ReReview.Ref.Head != headD {
		t.Fatalf("cycle 2 is %s at cycle %d, re-review %+v; want magnum's re-review of its push asked", w.Phase, w.Cycle, l.ReReview)
	}
	if len(l.Holds) != 1 {
		t.Fatalf("after cycle 2's settle the loop holds %+v, want the reversal still", l.Holds)
	}
	r.postedOn(w, headD, 7002)
	r.fixTick()
	evs := r.eventsWith("fix.needs_you", "decide magnum's P2 on app/models/offer.rb:43: ")
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || len(evs) != 1 || !strings.Contains(evs[0].Text, "#discussion_r4400000911") {
		t.Fatalf("after the clean re-review the loop is %s, needs you %+v, done %+v; want held for the reversal's call", got.Phase,
			r.events(0, "fix.needs_you"), r.events(0, "fix.done"))
	}
}

// Your answer in the held thread while the loop runs (before the next
// cycle's prompt) is your decision: the next fixer's file lists the thread
// under decisions, never as held, and the loop holds it no more.
func TestYourAnswerInAHeldThreadIsADecisionTheNextFixerBuilds(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.claimsAt(headC)
	r.rt.mu.Lock()
	r.rt.fixer.promptErr = &runtime.WaitError{Who: "test", What: "the prompt waits for your answer"}
	r.rt.mu.Unlock()
	r.fixTick() // the re-review's end: cycle 2 starts, the reversal carried, and its prompt waits
	if got := r.work(w.ID); got.Cycle != 2 || got.Phase == registry.PRWorkHeld {
		t.Fatalf("after the re-review's end the loop is %s at cycle %d, want cycle 2 waiting to prompt its fixer", got.Phase, got.Cycle)
	}
	r.clock.Add(30 * time.Second)
	r.threads.mu.Lock()
	for i, th := range r.threads.threads[7] {
		if th.Comments[0].ID == reversedThread {
			r.threads.threads[7][i] = youSay(th, 4400000950, "Keep it as the local round left it.", r.clock.Now())
		}
	}
	r.threads.mu.Unlock()
	r.clock.Add(30 * time.Second)
	r.rt.mu.Lock()
	r.rt.fixer.promptErr = nil
	r.rt.mu.Unlock()
	r.fixTick()
	w = r.work(w.ID)
	r.rt.mu.Lock()
	n := len(r.rt.fixer.prompts)
	r.rt.mu.Unlock()
	if w.Cycle != 2 || n != 1 {
		t.Fatalf("cycle 2 is %s at cycle %d with %d prompts, want its fixer prompted once", w.Phase, w.Cycle, n)
	}
	x := r.turnExternal(w)
	if i := slices.IndexFunc(x.Decisions, func(th fixwork.ExternalThread) bool { return th.CommentID == reversedThread }); i < 0 {
		t.Fatalf("the next fixer's decisions %+v lack your answer in the held thread", x.Decisions)
	}
	if len(x.Held) != 0 {
		t.Errorf("the next fixer's file still holds %+v after your decision", x.Held)
	}
	if l := r.loop(w.ID); len(l.Holds) != 0 {
		t.Errorf("the loop still holds %+v after your decision", l.Holds)
	}
}

// `magnum fix --decide` on the thread a running loop holds is refused,
// with nothing posted, naming the step: wait for the loop's end, which asks
// you for it.
func TestDecideOnAThreadARunningLoopHoldsSaysToWaitForItsEnd(t *testing.T) {
	r, w := wentOnBeside(t)
	_, err := r.e.fixDecide(r.ctx, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{{Thread: reversedThread, Reply: "Keep it as it is."}}})
	if err == nil || !strings.Contains(err.Error(), "holds thread 4400000911 for you") ||
		!strings.Contains(err.Error(), "wait for the loop's end") || !strings.Contains(err.Error(), "nothing was posted") {
		t.Fatalf("the decide on the held thread: %v; want a refusal that names the loop's end", err)
	}
	if got := r.work(w.ID); got.Cycle != 2 {
		t.Errorf("the loop is at cycle %d after the refusal", got.Cycle)
	}
	if n := len(r.replies.postsOf()); n != 0 {
		t.Errorf("%d replies posted", n)
	}
}
