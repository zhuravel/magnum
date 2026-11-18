package factory

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// A call you decided stays a call until the fixer's turn reads it
// (fix_decided.go): the decide records the calls it planned against
// (decided.json) before its replies go out, and every start of a loop on
// the PR takes them into its loop's record, so a look that drops the look's
// call between your decide and the turn takes nothing from the fixer.

// decidedLookCall is the look raise's PR of the switch day (lookRaisedRig,
// the call from magnum's report) after your --decide of the call: your
// reply posted in the thread and the fix queued. It returns the rig and
// your reply's link.
func decidedLookCall(t *testing.T) (*lookRig, string) {
	t.Helper()
	r := lookRaisedRig(t, magnumsReport(flipAt.Add(-time.Hour).UTC()))
	r.clock.Add(time.Minute)
	q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{lookCallReply}})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "queued a fix of example/shop#7") {
		t.Fatalf("the decide %s %q, want your reply posted and the fix queued", q.State, q.Result)
	}
	posted := r.lastReply(lookCallThread)
	return r, posted
}

// lastReply is the link of the last comment GitHub shows in thread root of
// the shop PR: the reply the decide posted there.
func (r *lookRig) lastReply(root int64) string {
	r.t.Helper()
	r.threads.mu.Lock()
	defer r.threads.mu.Unlock()
	for _, th := range r.threads.threads[7] {
		if all := th.AllComments(); len(all) > 0 && all[0].ID == root {
			return all[len(all)-1].URL
		}
	}
	r.t.Fatalf("no thread %d on the shop PR", root)
	return ""
}

// raiseLeavesMagnum makes magnum's row of the shop PR show no attention, so
// the look's raise is no longer up, and runs a look: it drops every look
// call it recorded (SyncLookCalls), with no read of GitHub.
func (r *lookRig) raiseLeavesMagnum() {
	r.t.Helper()
	r.edit(shopPR, func(l *FixLook) { l.PR.State, l.PR.LastError, l.Attention = store.PRReviewed, nil, "" })
	r.clock.Add(time.Minute)
	r.look()
	if l := r.ledger(); len(l.LookCalls) != 0 {
		r.t.Fatalf("the look kept its calls %+v with its raise down", l.LookCalls)
	}
}

// turnExternal is the external file beside the report of the fixer's turn
// on the shop PR, which must be there.
func (r *lookRig) turnExternal() fixwork.ExternalItems {
	r.t.Helper()
	w := r.work(r.w.ID)
	turn, ok, err := r.e.readTurn(w)
	if err != nil || !ok || turn.Report == "" {
		r.t.Fatalf("the shop PR has no turn of its fixer (%s, cycle %d): %+v, %v, %v", w.Phase, w.Cycle, turn, ok, err)
	}
	x, ok := fixwork.ReadExternalFile(filepath.Dir(turn.Report))
	if !ok {
		r.t.Fatalf("no external file beside the report %s", turn.Report)
	}
	return x
}

// wantDecision fails unless x lists the thread of root under decisions,
// your decision there the comment at url.
func wantDecision(t *testing.T, x fixwork.ExternalItems, root int64, url string) {
	t.Helper()
	i := slices.IndexFunc(x.Decisions, func(th fixwork.ExternalThread) bool { return th.CommentID == root })
	if i < 0 || !x.Decisions[i].Decision || x.Decisions[i].DecisionURL != url {
		t.Fatalf("decisions %+v, want thread %d with your decision at %s", x.Decisions, root, url)
	}
}

// The live trial's shape (2026-11-18): you decided the call the look
// recorded with `magnum fix --decide`, the factory posted your reply and
// queued the fix, and before the fixer's turn a look dropped the look's
// call. The turn's calls came from the loop's record and the look's alone,
// so the fixer got no decision mark. The decide's record now reaches the
// turn: its external file lists the thread under decisions, your posted
// reply the decision. While the fix waits in line the look reads nothing
// of GitHub, and drops its calls once magnum's row no longer shows its
// raise (SyncLookCalls).
func TestADecidedCallReachesTheTurnAfterTheLookDroppedIt(t *testing.T) {
	r, posted := decidedLookCall(t)
	r.raiseLeavesMagnum()
	r.fixTick()
	wantDecision(t, r.turnExternal(), lookCallThread, posted)
}

// The record is in the PR work's folder, not in memory: a restart between
// your decide and the turn keeps it.
func TestADecidedCallReachesTheTurnAcrossARestart(t *testing.T) {
	r, posted := decidedLookCall(t)
	r.restart()
	r.raiseLeavesMagnum()
	r.fixTick()
	wantDecision(t, r.turnExternal(), lookCallThread, posted)
}

// A decide whose queue fails after its replies went out (magnum's owner row
// could not be read) still leaves the record: the reply is out, a look
// drops the look's call once the raise left magnum's row, the next look's
// whole read finds the thread answered (your reply, no call open there any
// more) and prunes its key, and the later start's turn lists your reply as
// your decision.
func TestADecidedCallReachesALaterStartAfterTheQueueFailed(t *testing.T) {
	r := lookRaisedRig(t, magnumsReport(flipAt.Add(-time.Hour).UTC()))
	replies := r.e.d.Replies.(*fakeReplies)
	replies.mu.Lock()
	replies.onPost = func() { // magnum's registry cannot be read for the queue after the post
		r.fixes.mu.Lock()
		r.fixes.ownerErr = errors.New("database is locked")
		r.fixes.mu.Unlock()
	}
	replies.mu.Unlock()
	r.clock.Add(time.Minute)
	q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{lookCallReply}})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "replied in 1 thread as zhuravel: ") ||
		!strings.Contains(q.Result, "but no loop was queued") {
		t.Fatalf("the decide %s %q, want your reply posted and no loop queued", q.State, q.Result)
	}
	posted := r.lastReply(lookCallThread)
	r.fixes.mu.Lock()
	r.fixes.ownerErr = nil
	r.fixes.mu.Unlock()
	r.touch(shopPR)
	r.raiseLeavesMagnum()
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	reads := r.threadReads()
	r.look()
	if l := r.ledger(); r.threadReads() == reads || slices.Contains(l.Raised, "rthread:4302866800") {
		t.Fatalf("the look read GitHub %d times and kept the raised keys %v, want the answered key pruned", r.threadReads()-reads, l.Raised)
	}
	if r.work(r.w.ID).Phase == registry.PRWorkIdle {
		if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
			t.Fatal(err)
		}
	}
	r.fixTick()
	wantDecision(t, r.turnExternal(), lookCallThread, posted)
}

// A decide that joins a fix already in line (the dry run: "the fix of …
// in line builds them") records its calls for that fix too: a look drops
// the look's call while it waits, and its turn lists your reply as your
// decision.
func TestADecideThatJoinsAQueuedFixCarriesItsCalls(t *testing.T) {
	r := lookRaisedRig(t, magnumsReport(flipAt.Add(-time.Hour).UTC()))
	r.clock.Add(time.Minute)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	dry := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{lookCallReply}, DryRun: true})
	plan, ok := ParseFixPlan(dry.Result)
	if !ok || !strings.HasSuffix(plan.Text, "then the fix of example/shop#7 in line builds them") {
		t.Fatalf("the dry run %s %q, want the fix in line to build them", dry.State, dry.Result)
	}
	if q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{lookCallReply}, Asked: &plan.Asked}); q.State != registry.RequestDone {
		t.Fatalf("the decide %s %q", q.State, q.Result)
	}
	posted := r.lastReply(lookCallThread)
	r.raiseLeavesMagnum()
	r.fixTick()
	wantDecision(t, r.turnExternal(), lookCallThread, posted)
}

// importThread is magnum's second thread on the shop PR the look raised
// with a call of the fixer's (TestTheLoopsOwnCallWinsOverTheDecidesRecord).
const importThread = 4302866810

// The loop's own record of a call wins over the decide's record: the PR's
// first loop since the handover, its cycle 2 in line, holds magnum's call
// in lookCallThread at t1 (as the import took it), the look recorded the
// same call at t2 > t1 and a second one in importThread, and your word in
// lookCallThread came between t1 and t2. You decide importThread: the
// decide's record holds both look calls at the look's times, and the next
// cycle's start takes the record into the loop's record with its own call
// kept at t1. A look drops the look's calls before the turn, whose external
// file lists both threads under decisions: your word between t1 and t2 in
// lookCallThread, your posted reply in importThread.
func TestTheLoopsOwnCallWinsOverTheDecidesRecord(t *testing.T) {
	t2 := flipAt.Add(-time.Hour).UTC()
	t1, said := t2.Add(-2*time.Hour), t2.Add(-time.Hour)
	r := lookRaisedRig(t, magnumsReport(t2))
	second := magnumsThread(importThread, "app/jobs/sync.rb", 8, r.clock.Now().Add(-3*time.Hour), false)
	second.Comments[0].ReviewID = 1
	r.threads.mu.Lock()
	first := youSay(r.threads.threads[7][0], 4302866805, "(a) Keep the nightly import as the one source.", said)
	r.threads.mu.Unlock()
	r.threads.set(7, first, second)
	l := r.ledger()
	call := l.LookCalls[0]
	call.Thread, call.URL, call.At = importThread, shopPage+"#discussion_r4302866810", t2.Add(-30*time.Minute)
	call.Entry = strings.Replace(call.Entry, "4302866800 P2 app/jobs/import.rb:12", "4302866810 P2 app/jobs/sync.rb:8", 1)
	l.Raised = append(l.Raised, "rthread:4302866810")
	l.LookCalls = append(l.LookCalls, call)
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Ledger(l)
		u.Set("cycle", 2)
		u.Set("cap", 5)
		u.Set("head", headA)
		u.Worked()
	}); err != nil {
		t.Fatal(err)
	}
	w := r.work(r.w.ID)
	if err := r.e.writeLoop(w, fixLoop{Work: w.ID, StartedAt: t2.Add(time.Hour), By: "magnum fix", Runs: 1,
		Calls: map[string]time.Time{"4302866800": t1}}); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	decide := FixDecision{Thread: importThread, Reply: "Keep the sync in the job."}
	if q := r.ask(ReqFixDecide, FixDecidePayload{PRRef: shopPR, Decide: []FixDecision{decide}}); q.State != registry.RequestDone ||
		!strings.Contains(q.Result, "a fix of example/shop#7 was queued") {
		t.Fatalf("the decide %s %q, want your reply posted and the cycle in line kept", q.State, q.Result)
	}
	posted := r.lastReply(importThread)
	r.raiseLeavesMagnum()
	r.fixTick()
	x := r.turnExternal()
	wantDecision(t, x, lookCallThread, shopPage+"#discussion_r4302866805")
	wantDecision(t, x, importThread, posted)
}
