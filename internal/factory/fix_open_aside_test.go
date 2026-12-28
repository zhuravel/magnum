package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// DECISIONS "One open question holds no other work of a PR".

// raisedOverItsCall brings the shop PR to where an own PR stood for three
// days: a fixer left you a call in rev-ann's thread, its loop is held for
// you, and the look's raise of that same thread took the place of the call's
// own attention on magnum's row. magnum's review of the head is clean. It
// returns the held loop's attention.
func (r *lookRig) raisedOverItsCall() string {
	r.t.Helper()
	calls := r.callBeside(r.callThread(false))
	why := store.Deref(r.fixes.looks[shopPR].PR.LastError)
	r.heldLoopOn(why, calls...)
	msg := fixwork.AttentionMessage(attention.LookRaiseBeside(1, []string{besideLink}, why, fixwork.AttentionKept))
	r.edit(shopPR, func(l *FixLook) {
		l.PR.LastError = &msg
		l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{}, store.VerdictNonBlocking, "COMMENT"
		sum := l.Review
		l.Stands = &sum
	})
	key := fixwork.ThreadKey(besideThread, besideThread)
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")},
		Handed: map[string]time.Time{key: r.clock.Now().Add(-2 * time.Hour)}, Raised: []string{key}, RaisedMsg: msg})
	return why
}

// markRaised has magnum's fake (magnumTakesAttention) take the shop PR's
// attention as one the factory raised, which its next raise may replace: it
// is raised again on a reviewed row, in the same words.
func (r *lookRig) markRaised() {
	r.t.Helper()
	msg := store.Deref(r.fixes.looks[shopPR].PR.LastError)
	r.loopsOwnLifted()
	r.reqs.mu.Lock()
	take := r.reqs.attention
	r.reqs.mu.Unlock()
	take(fixwork.AttentionPayload{Repo: shopPR.Repo, Number: shopPR.Number, Raise: true, Cause: causeOpen,
		Why: strings.TrimPrefix(msg, attention.KindFix+": ")})
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != msg {
		r.t.Fatalf("magnum's row says %q, want %q", got, msg)
	}
}

// The live case: the branch conflicts with its base while the call waits.
// The look starts the merge, the loop's file marks the call's thread
// waiting, and the loop carries the call.
func TestAConflictIsMergedWhileAQuestionWaitsForYou(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.conflicts = []string{"app/models/offer.rb"}
	git.mu.Unlock()
	r.raisedOverItsCall()
	r.lookAndFetch()
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
	l := r.e.loopOf(r.work(r.w.ID))
	if l.ForMerge == nil || l.Others || !slices.Contains(l.Waits, "call:4322458360") {
		t.Errorf("the loop merges %+v (others %v) and leaves %v alone, want the conflict merged and the call's thread left", l.ForMerge, l.Others, l.Waits)
	}
	if len(l.Carried) != 1 || !slices.Equal(l.Carried[0].NeedsYou, []string{besideEntry}) {
		t.Errorf("the loop carries %+v, want the call", l.Carried)
	}
	r.readAgain()
	if v, _ := r.verdictOf(shopPR); v.Verdict != fixwork.OpenFixing {
		t.Errorf("the look says %s (%s) of the loop at work beside the call", v.Verdict, v.Why)
	}
}

// The loop beside the call asks it again at its end as it was asked: with
// the held loop's own words and the details of its options.
func TestALoopBesideAQuestionCarriesItsOwnWords(t *testing.T) {
	r, look := newLookSettle(t)
	why := look.raisedOverItsCall()
	l := r.e.loopOf(look.work(look.w.ID))
	entry := besideEntry + " rev-ann asks whether both jobs build from this repository."
	l.Report, l.NeedsYou = attention.FixReport(why), []string{entry}
	l.Details = map[string]fixwork.CallDetail{"4322458360": {Question: "Do both jobs build from here?"}}
	if err := r.e.writeLoop(look.w, l); err != nil {
		t.Fatal(err)
	}
	look.threads.set(7, look.callThread(false), thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now().Add(-time.Hour), []string{"lint-bot"}, "Repeated describe block"))
	r.fixTick()
	look.wantAutofixLoop()
	got := r.e.loopOf(look.work(look.w.ID)).Carried
	if len(got) != 1 || !slices.Equal(got[0].NeedsYou, []string{entry}) || got[0].Details["4322458360"].Question == "" {
		t.Errorf("the loop carries %+v, want the held loop's entry with its details", got)
	}
}

// A loop that failed holds the look until magnum's row takes that end: the
// row still shows the look's raise, beside which the look would start the
// same loop again.
func TestALoopThatFailedIsNotStartedAgainBesideTheRaise(t *testing.T) {
	r := newLookRig(t)
	r.raisedOverItsCall()
	l := r.e.loopOf(r.work(r.w.ID))
	l.Ended, l.Attention.Cause, l.Attention.Why = causeFailed, causeFailed, "the fixer stopped without a report"
	if err := r.e.writeLoop(r.w, l); err != nil {
		t.Fatal(err)
	}
	r.threads.set(7, r.callThread(false), thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now().Add(-time.Hour), []string{"lint-bot"}, "Repeated describe block"))
	r.readAgain()
	if evs := r.events(0, "fix.queued"); len(evs) > 0 {
		t.Errorf("%+v: a loop starts over one that just failed", evs)
	}
}

// A loop that ended at its cap with calls holds the start as well, also when
// the threads of those calls are resolved since.
func TestALoopAtItsCapIsNotStartedAgainBesideTheRaise(t *testing.T) {
	r := newLookRig(t)
	why := r.raisedOverItsCall()
	l := r.e.loopOf(r.work(r.w.ID))
	l.Ended, l.Attention.Cause = causeCapped, causeCapped
	l.Attention.Why = "the fix loop ends after 3 fix cycles, its cap; " + why
	if err := r.e.writeLoop(r.w, l); err != nil {
		t.Fatal(err)
	}
	s := &lookStep{c: &openCand{in: lookInput{w: r.work(r.w.ID), loop: l, hasLoop: true}}}
	if !endsElse(s) {
		t.Error("the cap's end reads as calls alone")
	}
	l.Attention.Why = why
	s.c.in.loop = l
	if endsElse(s) {
		t.Error("an end that asks calls alone reads as another")
	}
}

// A fix the look queued beside the raise and dropped at its start leaves the
// PR held for what the earlier loop left you, as it was; one with nothing
// left leaves it idle.
func TestADroppedStartKeepsTheHeldLoopsCall(t *testing.T) {
	for name, tc := range map[string]struct {
		lifted time.Time
		want   string
	}{"the call stands": {want: registry.PRWorkHeld}, "the call was lifted": {lifted: time.Unix(1, 0), want: registry.PRWorkIdle}} {
		t.Run(name, func(t *testing.T) {
			r := newLookRig(t)
			why := r.raisedOverItsCall()
			l := r.e.loopOf(r.work(r.w.ID))
			l.Attention.Lifted = tc.lifted
			if err := r.e.writeLoop(r.w, l); err != nil {
				t.Fatal(err)
			}
			if err := r.e.writeAsk(r.w, fixAsk{Head: headA, At: r.clock.Now().UTC(), By: engine.AutofixBy, Look: true}); err != nil {
				t.Fatal(err)
			}
			if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, []string{registry.PRWorkHeld}, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) {
				u.Set("cycle", 1)
				u.Set("head", headA)
			}); err != nil {
				t.Fatal(err)
			}
			r.e.dropStart(r.ctx, r.work(r.w.ID), "the head moved")
			w := r.work(r.w.ID)
			if w.Phase != tc.want {
				t.Fatalf("the PR is %s, want %s", w.Phase, tc.want)
			}
			s := &lookStep{c: &openCand{in: lookInput{w: w, loop: r.e.loopOf(w), hasLoop: true}}}
			if got := heldWhy(s); tc.want == registry.PRWorkHeld && got != why {
				t.Errorf("the call left = %q, want %q", got, why)
			}
		})
	}
}

// Beside a conflict, a comment of a quiet bot is no one's work, nor is a
// bot's that an earlier loop was handed; a person's is.
func TestAQuietBotsCommentIsNoWorkBesideAConflict(t *testing.T) {
	read := externalRead{items: fixwork.ExternalItems{Conversation: []fixwork.ExternalRemark{{ID: 1, Author: "ci-report[bot]"}}}}
	if allWait(read, fixwork.Ledger{}, nil, fixwork.QuietRules{}) {
		t.Error("a bot's comment waits for no one")
	}
	if !allWait(read, fixwork.Ledger{}, nil, fixwork.QuietRules{Logins: []string{"ci-report[bot]"}}) {
		t.Error("a quiet bot's comment is the loop's work")
	}
	seen := fixwork.Ledger{Handed: map[string]time.Time{"remark:1": time.Unix(1, 0)}}
	if !allWait(read, seen, nil, fixwork.QuietRules{}) {
		t.Error("a bot's comment an earlier loop had is the loop's work")
	}
	read.items.Conversation[0].Author = "rev-ann"
	if allWait(read, seen, nil, fixwork.QuietRules{}) {
		t.Error("a person's comment waits for no one")
	}
}

// Another thread beside the question starts a loop too, and that loop's end
// asks the question again, once.
func TestAnotherFindingIsFixedWhileAQuestionWaitsForYou(t *testing.T) {
	for name, bot := range map[string]bool{"a person's question": false, "a bot's question": true} {
		t.Run(name, func(t *testing.T) {
			r, look := newLookSettle(t)
			look.raisedOverItsCall()
			lint := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now().Add(-time.Hour), []string{"lint-bot"}, "Repeated describe block")
			look.threads.set(7, look.callThread(bot), lint)
			r.fixTick()
			look.wantAutofixLoop()
			r.endTurnWith("")
			r.wantCallOnce()
		})
	}
}

// With nothing else open, the look gives magnum's row the call's own words
// back: its raise of the same thread says only that an item is left.
func TestTheLookGivesTheCallItsOwnWordsBack(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	why := r.raisedOverItsCall()
	r.markRaised()
	r.tick()
	r.clock.Add(time.Minute)
	r.tick()
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != fixwork.AttentionMessage(why) {
		t.Errorf("magnum's row says %q, want the call %q", got, why)
	}
	if l := r.ledger(); len(l.Raised) != 0 || l.RaisedMsg != "" {
		t.Errorf("the ledger still raises %v %q", l.Raised, l.RaisedMsg)
	}
	if evs := r.events(0, "fix.queued"); len(evs) > 0 {
		t.Errorf("%+v: the look queues nothing", evs)
	}
	if v, _ := r.verdictOf(shopPR); !v.Aside {
		t.Errorf("verdict %+v, want one that says the call is all that is open", v)
	}
}

// The loop's end asked its call, and magnum has not answered yet: its row
// still says reviewed. The look does not raise the call's thread over it.
func TestTheLookRaisesNoThreadWhoseCallIsOnItsWay(t *testing.T) {
	r := newLookRig(t)
	calls := r.callBeside(r.callThread(false))
	why := store.Deref(r.fixes.looks[shopPR].PR.LastError)
	r.heldLoopOn(why, calls...)
	l := r.e.loopOf(r.work(r.w.ID))
	l.Attention.Answered = time.Time{}
	if err := r.e.writeLoop(r.w, l); err != nil {
		t.Fatal(err)
	}
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRReviewed, nil, ""
		l.Review.Counts, l.Review.Verdict, l.Review.Event = [4]int{}, store.VerdictNonBlocking, "COMMENT"
		sum := l.Review
		l.Stands = &sum
	})
	key := fixwork.ThreadKey(besideThread, besideThread)
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")},
		Handed: map[string]time.Time{key: r.clock.Now().Add(-2 * time.Hour)}})
	r.tick()
	if n := len(r.raises()); n != 0 {
		t.Errorf("%d raises over the call's own attention", n)
	}
	l.Attention.Answered = r.clock.Now()
	if err := r.e.writeLoop(r.w, l); err != nil {
		t.Fatal(err)
	}
	r.readAgain() // magnum answered, and its row shows no call: the thread is raised, with the call
	if as := r.raises(); len(as) != 1 || !strings.Contains(as[0].Why, calls[0].Action) {
		t.Errorf("raises = %+v, want the thread with its call", as)
	}
}

// An item the look raised still waits after a loop beside it pushed and
// magnum reviewed the push: its row is reviewed again, so the item is raised
// again at the new head.
func TestAnItemStillOpenAtANewHeadIsRaisedAgain(t *testing.T) {
	r := lookLeaves(t, colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr"))
	r.wantRow(store.PRNeedsAttention)
	r.loopsOwnLifted()
	r.edit(shopPR, func(l *FixLook) {
		l.PR.HeadSHA, l.PR.ReviewedSHA, l.PR.HeadChangedAt = headB, new(headB), r.clock.Now().Add(-time.Hour)
		l.Review.SHA = headB
		sum := l.Review
		l.Stands = &sum
	})
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	if n := len(r.raises()); n != 2 {
		v, _ := r.verdictOf(shopPR)
		t.Errorf("raises = %d (verdict %s: %s), want the item raised again at the new head", n, v.Verdict, v.Why)
	}
}

// A finding judged worth a fix is fixed while the call the loop is held for
// waits, when nothing else is open; before, it got "Not fixed yet, but worth
// fixing" and no loop.
func TestAFindingWorthAFixIsFixedWhileAQuestionWaitsForYou(t *testing.T) {
	r := falloutRig(t, 501)
	r.state(r.w, registry.PRWorkHeld, heldForCall(599, r.clock.Now()))
	r.model.verdicts[501] = verdictFix
	held := fixwork.OpenVerdict{Verdict: fixwork.OpenNeedsYou}
	rec := seenNotesRecord{}
	if r.e.canPolish(r.w, held, rec, seenNoteDecision) {
		t.Error("a finding becomes work beside a wait that holds the PR")
	}
	held.Aside = true
	if !r.e.canPolish(r.w, held, rec, seenNoteDecision) {
		t.Error("a finding worth a fix waits behind a question that is all that is open")
	}
	for _, st := range []seenNoteState{seenNoteCapped, seenNoteFailed, seenNoteAborted, seenNoteOff} {
		if r.e.canPolish(r.w, held, rec, st) {
			t.Errorf("a finding becomes work in state %d", st)
		}
	}
}
