package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// A new loop after a held end keeps the reversal's hold while it still
// asks the reversal's call (P2-1 of the review of the keepgoing branch):
// the usual way out of a held loop is `magnum fix --decide` on some of its
// calls, and the loop that decide queues asks the held end's calls
// (nextLoop, while that attention is not lifted). Without the hold its
// fixer was handed the reversed finding as this review's own, and could
// flip the code either way.

// reversedCall is the call the loop carries for the reversal, as its end
// names it.
const reversedCall = "decide magnum's P2 on app/models/offer.rb:43: "

// heldEnd records loop l of PR work w as ended held for you with its
// calls, its attention not lifted (lifted: `magnum fix --done` lifted it).
func (r *localFixRig) heldEnd(w registry.PRWork, l fixLoop, lifted bool) {
	r.t.Helper()
	l.Attention = &loopAttention{Why: "fix: 1 call needs you", Cause: causeNeedsYou, At: r.clock.Now()}
	if lifted {
		l.Attention.Lifted = r.clock.Now()
	}
	if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
		r.t.Fatal(err)
	}
}

// The probe of the review, as a row: the loop went on beside the reversal,
// its end is held for you, and the next loop (a decide's) still asks the
// reversal's call, so it still holds the reversal's thread, and carries its
// call, which its end asks again if you have not decided it by then.
func TestANewLoopAfterAHeldEndKeepsTheReversalsHold(t *testing.T) {
	r, w := wentOnBeside(t)
	l := r.loop(w.ID)
	if len(l.Holds) != 1 {
		t.Fatalf("the loop holds %+v, want the reversal's thread", l.Holds)
	}
	r.heldEnd(w, l, false)
	next, err := r.e.nextLoop(r.work(w.ID), fixDecideBy, r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := next.Calls["4400000911"]; !ok {
		t.Fatalf("the next loop's calls %v lack the reversal's", next.Calls)
	}
	if len(next.Holds) != 1 || next.Holds[0].CommentID != reversedThread {
		t.Fatalf("the next loop still asks the reversal's call (calls %v) but holds %+v: its fixer is handed the reversed finding",
			next.Calls, next.Holds)
	}
	calls := fixwork.FixCalls(next.state(), shopPage, "example/shop#7")
	if len(calls) != 1 || calls[0].Thread != "4400000911" || !strings.HasPrefix(calls[0].Action, reversedCall) {
		t.Fatalf("the next loop carries %+v, want the reversal's call, which its end asks again", calls)
	}
}

// `magnum fix --done` lifted the held end's attention: the next loop asks
// none of its calls, and holds no thread.
func TestANewLoopAfterDoneHoldsNoThread(t *testing.T) {
	r, w := wentOnBeside(t)
	r.heldEnd(w, r.loop(w.ID), true)
	next, err := r.e.nextLoop(r.work(w.ID), "magnum fix", r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Calls) != 0 || len(next.Holds) != 0 || len(next.Carried) != 0 {
		t.Fatalf("after --done the next loop asks %v, holds %+v, carries %+v; want none", next.Calls, next.Holds, next.Carried)
	}
}

// aP1Call is cycle 2's fixer's author's call on magnum's new P1 (aNewP1's
// thread), which it leaves you beside the reversal its loop holds.
const aP1Call = "4400000912 P1 app/models/cart.rb:7: not fixed. This is the author's call: keep the tax on the cart, or drop it"

// postedThreads writes magnum's threads file of its review at head, which
// places each posted finding's thread (postedOn's: 4400000000 plus its id)
// as magnum's own, beside the next fixer's report (placeReview).
func (r *localFixRig) postedThreads(head string, posted ...PostedFinding) {
	r.t.Helper()
	var threads []agents.ReviewThread
	for _, f := range posted {
		threads = append(threads, agents.ReviewThread{CommentID: 4400000000 + f.ID, Location: fmt.Sprintf("%s:%d", f.Path, f.EndLine)})
	}
	b, err := json.Marshal(threads)
	if err != nil {
		r.t.Fatal(err)
	}
	dir := r.layout.ReviewDir("example", "shop", 7, head)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pipeline.ThreadsFile), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// heldBesideTheReversal runs the loop beside the reversal through cycle 2,
// whose fixer leaves magnum's new P1 to you as the author's call and
// pushes headD, to magnum's re-review of headD, which finds nothing new and
// keeps both earlier findings open: the loop ends held for you, asking the
// reversal's call and the P1's, ten minutes ago.
func heldBesideTheReversal(t *testing.T) (*localFixRig, registry.PRWork) {
	t.Helper()
	r, w := aCycleOfTwoRounds(t)
	r.postedThreads(headC, reversed, aNewP1)
	r.postedOn(w, headC, 7001, reversed, aNewP1)
	r.claimsAt(headC)
	r.fixTick() // cycle 2 at work on the P1, the reversal held
	w = r.work(w.ID)
	_, run := r.turnOf(w.ID)
	r.heldTurn(run, headD) // its local round
	_, run = r.turnOf(w.ID)
	r.report(run, []string{headD[:7]}, aP1Call)
	r.setPRHead(headD, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick() // the settle: magnum's re-review of headD is asked
	w = r.work(w.ID)
	r.postedOn(w, headD, 7002)
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	fp.Review.Open = 2 // the reversal and the P1, still open
	r.fixes.prs[shopPR] = fp
	r.fixes.mu.Unlock()
	r.fixTick()
	w = r.work(w.ID)
	l := r.loop(w.ID)
	if w.Phase != registry.PRWorkHeld || l.Attention == nil || !strings.Contains(l.Attention.Why, reversedCall) ||
		!strings.Contains(l.Attention.Why, "decide magnum's P1 on app/models/cart.rb:7: ") || len(l.Holds) != 1 {
		t.Fatalf("after cycle 2 the loop is %s, attention %+v, holds %+v; want it held for the reversal's call and the P1's", w.Phase,
			l.Attention, l.Holds)
	}
	r.clock.Add(10 * time.Minute)
	return r, w
}

// The live way out of the held end: `magnum fix --decide` on the P1's call
// alone. The loop it queues still asks the reversal's call, so its first
// cycle's external file names the reversal's thread under held, for its
// fixer to leave alone, and the P1's thread under decisions, your reply
// there the decision it builds.
func TestADecideOnAnotherCallKeepsTheReversalHeldInTheNextLoop(t *testing.T) {
	r, w := heldBesideTheReversal(t)
	q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{{Thread: 4400000912, Reply: "Drop the tax on the cart."}}})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "queued a fix of example/shop#7") {
		t.Fatalf("the decide %s %q, want your reply posted and the fix queued", q.State, q.Result)
	}
	r.claimsAt(headD)
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 1 || got.Phase != registry.PRWorkFixing {
		t.Fatalf("after the decide the loop is %s at cycle %d, want the new loop's first cycle at work", got.Phase, got.Cycle)
	}
	x := r.turnExternal(w)
	if len(x.Held) != 1 || x.Held[0].CommentID != reversedThread {
		t.Fatalf("the new loop's file holds %+v, want the reversal's thread", x.Held)
	}
	if i := slices.IndexFunc(x.Decisions, func(th fixwork.ExternalThread) bool { return th.CommentID == 4400000912 }); i < 0 ||
		!x.Decisions[i].Decision {
		t.Fatalf("the new loop's decisions %+v, want your reply in the P1's thread", x.Decisions)
	}
	if slices.ContainsFunc(x.Decisions, func(th fixwork.ExternalThread) bool { return th.CommentID == reversedThread }) {
		t.Errorf("the new loop's decisions %+v list the reversal's thread, which you did not decide", x.Decisions)
	}
}

// The look's start on other work, its ask's waits what waits for you (a
// colleague's change request), of a PR work held beside the reversal whose
// end's attention the factory's record does not lift: the look starts such
// a loop once your push and magnum's re-review took that attention off
// magnum's row (a held work is no loop to the look, and fixWorkAskable
// takes it). The new loop keeps the reversal's hold, and the call it carries
// for it beside the look's waits, so its end asks that call again. Mutant:
// beginLoop's look-start branch replaces the carried calls with the ask's
// (the reversal's call dropped and its hold kept: a hold no attention
// names).
func TestTheLooksStartAfterAHeldEndKeepsTheReversalsCall(t *testing.T) {
	r, w := heldBesideTheReversal(t)
	waits := []string{fixwork.ThreadKey(4322458360, 4322458361)}
	// what the look's queue leaves (lookQueue): its ask, and the work queued at the head's first cycle
	if err := r.e.writeAsk(w, fixAsk{Head: headD, At: r.clock.Now().UTC(), By: engine.AutofixBy, Look: true, Waits: waits}); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", headD)
		u.Set("cycle", 1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.e.beginLoop(r.work(w.ID), engine.AutofixBy, nil); err != nil {
		t.Fatal(err)
	}
	l := r.loop(w.ID)
	if !l.Look || !slices.Equal(l.Waits, waits) {
		t.Fatalf("the new loop is the look's: %v, with waits %v; want the look's start with %v", l.Look, l.Waits, waits)
	}
	if len(l.Holds) != 1 || l.Holds[0].CommentID != reversedThread {
		t.Fatalf("the new loop holds %+v, want the reversal's thread", l.Holds)
	}
	calls := fixwork.FixCalls(l.state(), shopPage, "example/shop#7")
	reversal := func(c attention.FixCall) bool {
		return c.Thread == "4400000911" && strings.HasPrefix(c.Action, reversedCall)
	}
	if !slices.ContainsFunc(calls, reversal) {
		t.Fatalf("the new loop carries %+v beside the look's waits, want the reversal's call, which its end asks again", calls)
	}
}
