package factory

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's raise keeps the calls of a fix loop held for you (DECISIONS
// "A fix loop goes on beside a reversal, and the look's raise keeps the
// loop's calls"): the loop's end raised its calls on magnum's row, your
// push and magnum's re-review of it put the row back to reviewed, and the
// look then raised a colleague's item the loop left. That raise replaced
// the row's words, and the calls the held loop still waited on were on no
// screen. Now the raise names them after its items, and its lift puts the
// loop's own attention back.

// heldLoopCall is the call the held loop's end asked you: magnum's P2 at
// app/models/offer.rb:43, in magnum's thread, the review leaving the
// choice to you.
var heldLoopCall = attention.AuthorsCall("4400000911", shopPage+"#discussion_r4400000911", "P2", "app/models/offer.rb:43", "example/shop#7", true)

// heldLoopWhy is the held loop's end's attention, its fixer's report last.
const heldLoopReport = "/reviews/example/shop/7/aaaaaaa/fx-fixer.md"

var heldLoopWhy = "fix: " + attention.FixCallsText([]attention.FixCall{heldLoopCall}, "", heldLoopReport)

// heldLoop makes the shop PR's work a loop held for you at cycle 2 of 5 by
// its end's attention (heldLoopWhy, which magnum took ten minutes ago), with its
// call's thread among the loop's calls; magnum's row stays as it is.
func (r *lookRig) heldLoop() {
	r.t.Helper()
	r.heldLoopOn(heldLoopWhy, heldLoopCall)
}

// heldLoopOn is heldLoop with why its end's attention, asking calls.
func (r *lookRig) heldLoopOn(why string, calls ...attention.FixCall) {
	r.t.Helper()
	asked := r.clock.Now().Add(-10 * time.Minute).UTC()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 2)
		u.Set("cap", 5)
	}); err != nil {
		r.t.Fatal(err)
	}
	r.w = r.work(r.w.ID)
	asks := map[string]time.Time{}
	for _, c := range calls {
		asks[c.Thread] = asked
	}
	if err := r.e.writeLoop(r.w, fixLoop{Work: r.w.ID, StartedAt: asked.Add(-time.Hour), By: "autofix", Report: heldLoopReport,
		Ended: causeNeedsYou, Calls: asks, Attention: &loopAttention{Why: why, Cause: causeNeedsYou, Request: 1, At: asked, Answered: asked}}); err != nil {
		r.t.Fatal(err)
	}
}

// heldCallThread is magnum's thread of heldLoopCall, from an earlier review of
// magnum's, which nobody answered since the call.
func (r *lookRig) heldCallThread() github.Thread {
	return r.heldThreadAt(4400000911, 43)
}

// heldThreadAt is magnum's thread id at app/models/offer.rb:line, from an
// earlier review of magnum's, which nobody answered since.
func (r *lookRig) heldThreadAt(id int64, line int) github.Thread {
	th := thread(id, "app/models/offer.rb", line, r.clock.Now().Add(-3*time.Hour), []string{"talkable"}, "**[P2] the total skips the first item**")
	th.ID, th.Comments[0].ReviewID = "PRRT_"+itoa(id), 7001
	return th
}

// heldCalls are n calls of a loop held for you on magnum's P2s at
// app/models/offer.rb:43 and on (threads 4400000911 and on), with the
// attention its end raised for them, its report last, and magnum's threads.
func (r *lookRig) heldCalls(n int) (string, []attention.FixCall, []github.Thread) {
	var calls []attention.FixCall
	var threads []github.Thread
	for i := range n {
		id := int64(4400000911 + i)
		calls = append(calls, attention.AuthorsCall(itoa(id), shopPage+"#discussion_r"+itoa(id), "P2", fmt.Sprintf("app/models/offer.rb:%d", 43+i),
			"example/shop#7", true))
		threads = append(threads, r.heldThreadAt(id, 43+i))
	}
	return "fix: " + attention.FixCallsText(calls, "", heldLoopReport), calls, threads
}

// heldOnCallsBesideTheLook is heldBesideTheLook with the loop held for n
// calls: the look raises rev-ann's thread beside them, and reads magnum's
// answer.
func heldOnCallsBesideTheLook(t *testing.T, n int) (*lookRig, github.Thread, []attention.FixCall) {
	t.Helper()
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick()
	r.clock.Add(time.Minute)
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	why, calls, threads := r.heldCalls(n)
	r.threads.set(7, append([]github.Thread{th}, threads...)...)
	r.heldLoopOn(why, calls...)
	r.touch(shopPR)
	r.tick()
	r.clock.Add(time.Minute)
	r.tick()
	return r, th, calls
}

// The look's raise beside a loop held for five calls: magnum keeps one line
// of 500 runes, which would cut the calls after the first and the report, so
// the board and `magnum status` (attention.Explain of magnum's row) would
// say fewer calls than the loop waits on. The raise names the calls that fit
// whole and counts the rest, the report last: magnum keeps it whole, and its
// cause says how many calls wait. Before, the raise joined every call and
// magnum clipped it.
func TestTheLooksRaiseBesideManyCallsCountsThoseItCannotName(t *testing.T) {
	r, _, _ := heldOnCallsBesideTheLook(t, 5)
	raises := r.raises()
	if len(raises) != 1 || fixwork.AttentionMessage(raises[0].Why) != raises[0].Why {
		t.Fatalf("raises = %+v, want one raise magnum keeps whole", raises)
	}
	row := r.wantRow(store.PRNeedsAttention)
	why := attention.Explain(r.attentionKind(), store.Deref(row.LastError), "example/shop#7")
	k := len(why.NeedsYou)
	if want := fmt.Sprintf("decide %d %s, %d more need your call", k, map[bool]string{true: "finding", false: "findings"}[k == 1], 5-k); k == 0 ||
		k == 5 || !strings.Contains(why.Cause, want) {
		t.Fatalf("magnum's row reads %q (cause %q, %d calls named), want the calls it names and the rest counted to 5", store.Deref(row.LastError),
			why.Cause, k)
	}
	if !strings.HasSuffix(why.Fix, "details: "+heldLoopReport) || !strings.HasPrefix(why.Fix, attention.LookLift+"; ") {
		t.Errorf("magnum's row's remedy %q, want the look's lift first and the report last", why.Fix)
	}
}

// heldBesideTheLook is the shop PR whose loop is held for heldLoopCall while
// magnum's row is reviewed (your push, and magnum's re-review of it,
// replaced the loop's raise), and a cycle of the loop left rev-ann's thread
// unanswered: the look raises that thread, and reads magnum's answer.
func heldBesideTheLook(t *testing.T) (*lookRig, github.Thread) {
	t.Helper()
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick() // the look's first look: its ledger begins
	r.clock.Add(time.Minute)
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th, r.heldCallThread())
	r.heldLoop()
	r.touch(shopPR)
	r.tick() // the look raises what the loop left
	r.clock.Add(time.Minute)
	r.tick() // the look reads magnum's answer
	return r, th
}

// The look raises a colleague's item beside a loop held for its call: the
// raise names the item, then the loop's call, so magnum's row (the board,
// `magnum status`, the factory screen) still shows the call, with the
// look's lift first in its remedy. Once you answer the item, the look's
// lift puts the loop's own attention back in place of its raise (a raise
// in the loop's words and cause), so the call still needs you there, and
// forgets its raise. The look before raised the item alone, and lifted
// the row to reviewed.
func TestTheLooksRaiseBesideAHeldLoopKeepsItsCalls(t *testing.T) {
	r, th := heldBesideTheLook(t)
	raises := r.raises()
	if len(raises) != 1 || !strings.HasPrefix(raises[0].Why, attention.LookRaiseText(1, []string{th.Comments[0].URL})+"; ") ||
		!strings.Contains(raises[0].Why, heldLoopCall.Action) {
		t.Fatalf("raises = %+v, want the look's item, then the held loop's call", raises)
	}
	row := r.wantRow(store.PRNeedsAttention)
	why := attention.Explain(r.attentionKind(), store.Deref(row.LastError), "example/shop#7")
	if len(why.NeedsYou) != 1 || why.NeedsYou[0] != heldLoopCall || !strings.HasPrefix(why.Fix, attention.LookLift+"; ") {
		t.Fatalf("magnum's row reads %+v (%q), want the held loop's call beside the look's lift", why, store.Deref(row.LastError))
	}
	if l := r.ledger(); l.RaisedMsg != store.Deref(row.LastError) || !l.RaisedHere(row, r.attentionKind()) {
		t.Fatalf("the ledger %q does not hold magnum's row %q as its raise", l.RaisedMsg, store.Deref(row.LastError))
	}

	r.threads.set(7, answerIn(th, 4322458400), r.heldCallThread())
	r.readAgain() // the look reads your answer: its lift puts the loop's attention back
	if n := len(r.lifts()); n != 0 {
		t.Errorf("lifts = %d: the look lifted the row past the held loop's call", n)
	}
	raises = r.raises()
	if len(raises) != 2 || raises[1].Why != heldLoopWhy || raises[1].Cause != causeNeedsYou {
		t.Fatalf("raises = %+v, want the held loop's attention raised again in its words and cause", raises)
	}
	r.clock.Add(time.Minute)
	r.tick() // the look reads magnum's answer
	row = r.wantRow(store.PRNeedsAttention)
	if got := store.Deref(row.LastError); got != fixwork.AttentionMessage(heldLoopWhy) {
		t.Fatalf("magnum's row after the lift says %q, want the held loop's call %q", got, fixwork.AttentionMessage(heldLoopWhy))
	}
	if l := r.ledger(); len(l.Raised) > 0 || l.RaisedMsg != "" || l.Asked != nil {
		t.Errorf("the ledger keeps raised %v %q, asked %+v after the lift", l.Raised, l.RaisedMsg, l.Asked)
	}
	if ev, ok := r.eventOf("fix.open_answered"); !ok || !strings.HasSuffix(ev, "you answered what the fixer left; the fix loop's calls still "+
		"need you, as its end asked them") {
		t.Errorf("fix.open_answered = %q, %v", ev, ok)
	}
}

// The look raised rev-ann's item beside a loop held for two calls; a later
// push settled one (its thread of magnum's is resolved now), and you
// answered the item. The lift puts the loop's attention back with the call
// still open alone, as the look's whole read shows the calls (freshCalls'
// rule), and the loop's record takes those words, so `magnum fix --done` on
// what magnum's row then says lifts it. Before, the lift raised the end's
// words again, the settled call with them.
func TestTheLooksLiftLeavesOutACallSettledSinceTheRaise(t *testing.T) {
	r, th, calls := heldOnCallsBesideTheLook(t, 2)
	settled := r.heldThreadAt(4400000912, 44)
	settled.Resolved = true
	r.threads.set(7, answerIn(th, 4322458400), r.heldCallThread(), settled)
	r.readAgain() // the look reads your answer, and the resolved thread
	raises := r.raises()
	if len(raises) != 2 || raises[1].Cause != causeNeedsYou || !strings.Contains(raises[1].Why, calls[0].Action) ||
		strings.Contains(raises[1].Why, calls[1].Thread) {
		t.Fatalf("raises = %+v, want the held loop's attention raised again with the open call alone", raises)
	}
	if l, ok, err := r.e.readLoop(r.work(r.w.ID)); err != nil || !ok || l.Attention == nil || l.Attention.Why != raises[1].Why {
		t.Fatalf("the loop's record %+v (%v, %v), want the restored words as its end's attention", l.Attention, ok, err)
	}
	r.clock.Add(time.Minute)
	r.tick() // the look reads magnum's answer
	seen := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	if _, err := r.e.doneFix(r.ctx, FixDonePayload{PRRef: shopPR, Seen: seen}); err != nil {
		t.Fatalf("--done on the restored attention %q: %v", seen, err)
	}
	if w := r.work(r.w.ID); w.Phase != registry.PRWorkIdle {
		t.Errorf("the loop is %s after --done, want idle", w.Phase)
	}
}

// After the look's lift put the held loop's attention back, `magnum fix
// --done` on what you saw lifts it, as it lifts any of the loop's: the loop
// goes idle, and magnum is asked to lift the attention in its words.
func TestDoneAfterTheLooksLiftLiftsTheLoopsOwnAttention(t *testing.T) {
	r, th := heldBesideTheLook(t)
	r.threads.set(7, answerIn(th, 4322458400), r.heldCallThread())
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	seen := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	if _, err := r.e.doneFix(r.ctx, FixDonePayload{PRRef: shopPR, Seen: seen}); err != nil {
		t.Fatalf("--done on the held loop's attention: %v", err)
	}
	if w := r.work(r.w.ID); w.Phase != registry.PRWorkIdle {
		t.Errorf("the loop is %s after --done, want idle", w.Phase)
	}
	lifts := r.lifts()
	if len(lifts) != 1 || lifts[0].Why != heldLoopWhy || lifts[0].Cause != causeNeedsYou {
		t.Errorf("lifts = %+v, want one in the held loop's words", lifts)
	}
	r.clock.Add(time.Minute)
	r.tick()
	r.wantRow(store.PRReviewed)
}

// `magnum fix --decide` on the held loop's call while the look's raise
// (carrying it) holds magnum's row: your reply goes out in its thread, and a
// fix is queued to build it.
func TestDecideOnAHeldLoopsCallWhileTheLooksRaiseHoldsPostsIt(t *testing.T) {
	replies := &fakeReplies{}
	r := newLookRig(t, func(d *Deps) { d.Replies = replies })
	replies.threads, replies.cfg, replies.now = r.threads, r.cfg, r.clock.Now
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	msg := fixwork.AttentionMessage(attention.LookRaiseText(1, []string{th.Comments[0].URL}) + "; " +
		attention.FixCallsText([]attention.FixCall{heldLoopCall}, "", heldLoopReport))
	r.edit(shopPR, func(l *FixLook) {
		l.Review.Counts, l.Review.Verdict = [4]int{0, 0, 1, 0}, store.VerdictBlocking
		sum := l.Review
		l.Stands = &sum
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new(msg), attention.KindFix
	})
	r.threads.set(7, th, r.heldCallThread())
	r.heldLoop()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Ledger(fixwork.Ledger{Since: flipAt.Add(-4 * time.Hour), Raised: []string{fixwork.ThreadKey(4322458360, 4322458360)}, RaisedMsg: msg})
	}); err != nil {
		t.Fatal(err)
	}
	q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{{Thread: 4400000911, Reply: "Keep the first item out."}}})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "queued a fix of example/shop#7") {
		t.Fatalf("the decide %s %q, want your reply posted and the fix queued", q.State, q.Result)
	}
	if posts := replies.postsOf(); len(posts) != 1 || posts[0].thread != 4400000911 {
		t.Errorf("posts = %+v, want your reply in the held loop's call's thread", posts)
	}
}
