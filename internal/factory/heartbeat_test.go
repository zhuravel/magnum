package factory

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
)

// The heartbeat (heartbeat.go; DECISIONS "The factory's heartbeat rechecks
// what holds the fix loops each tick").

// deadPID is the pid of a process that ran and ended.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// leasedBy puts h's shop PR's fix at work (fixing) under holder's lease,
// which runs three minutes more; it returns the work.
func leasedBy(h *harness, holder string) registry.PRWork {
	h.t.Helper()
	w := h.queueFix(shopPR, headA)
	if err := h.reg.TakePRWorkLease(h.ctx, w.ID, holder, h.clock.Now().Add(3*time.Minute)); err != nil {
		h.t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) { u.Worked() }); err != nil {
		h.t.Fatal(err)
	}
	return h.work(w.ID)
}

// heartbeatEvents are h's heartbeat events of act whose text has words.
func (h *harness) heartbeatEvents(act, words string) []registry.Event {
	h.t.Helper()
	return h.eventsWith("heartbeat."+act, words)
}

// On 2026-12-10 `magnum factory install --drain` restarted the factory
// while a fix loop was at work, and the new daemon waited 5m21s for the
// old one's lease to run out (fix.reconciled). The heartbeat frees a lease
// whose holder's process is gone (no process has its pid), so the fix lane
// takes the loop in the same tick, and says why.
func TestTheHeartbeatFreesTheLeaseOfADaemonThatIsGone(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	pid := deadPID(t)
	holder := "factory pid " + strconv.Itoa(pid) + " #1 since " + h.clock.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	w := leasedBy(h, holder)
	h.fixTick()
	if got := h.work(w.ID); got.LeaseHolder != h.e.fixHolder {
		t.Fatalf("lease %q after the tick, want this daemon's at once", got.LeaseHolder)
	}
	want := "example/shop#7: dead_lease: its loop (fixing, cycle 1) has the lease of " + holder
	if evs := h.heartbeatEvents("free", want); len(evs) != 1 || !strings.Contains(evs[0].Text, "no process has pid "+strconv.Itoa(pid)) {
		t.Errorf("heartbeat.free %+v, want %q and the fact checked", h.events(0, "heartbeat.free"), want)
	}
}

// A holder whose pid runs keeps its lease, unless that pid's process
// started after the holder did (the pid was taken again); a holder of this
// process (another engine, as in a test) and one whose name the heartbeat
// cannot read keep theirs too. tendFix takes each once it runs out.
func TestTheHeartbeatLeavesALeaseWhoseHolderMayStillRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holder func(since time.Time) string
		start  func(since time.Time) time.Time
		freed  bool
	}{
		{"its holder runs", func(since time.Time) string { return holderOf(os.Getppid(), since) },
			func(since time.Time) time.Time { return since.Add(-time.Minute) }, false},
		{"its pid was taken again", func(since time.Time) string { return holderOf(os.Getppid(), since) },
			func(since time.Time) time.Time { return since.Add(time.Minute) }, true},
		{"this process", func(since time.Time) string { return holderOf(os.Getpid(), since) }, nil, false},
		{"no name it reads", func(time.Time) string { return "factory pid 1 #1 since earlier" }, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			fixes.handOver(shopPR)
			since := h.clock.Now().Add(-time.Hour).UTC().Truncate(time.Second)
			if tc.start != nil {
				h.e.procStart = func(int) (string, error) { return tc.start(since).UTC().Format(psStart), nil }
			}
			holder := tc.holder(since)
			w := leasedBy(h, holder)
			h.e.heartbeat(h.ctx)
			if freed := h.work(w.ID).LeaseHolder == ""; freed != tc.freed {
				t.Errorf("freed = %v, want %v (events %+v)", freed, tc.freed, h.events(0, "heartbeat.free"))
			}
		})
	}
}

// holderOf is a lease holder's name for pid, whose engine started at since.
func holderOf(pid int, since time.Time) string {
	return "factory pid " + strconv.Itoa(pid) + " #1 since " + since.Format(time.RFC3339)
}

// mirrorCI gives magnum's CI read of the shop PR (FixCI, which the fix
// lane's held paths read) the PR row the look reads.
func (r *lookRig) mirrorCI() {
	r.fixes.mu.Lock()
	pr := r.fixes.looks[shopPR].FixCIPR
	r.fixes.mu.Unlock()
	r.fixes.setCI(func(ci *FixCIPR) { *ci = pr })
}

// heldOnRereview makes the shop PR's work a loop that ended because
// magnum's re-review of headA did not post (its attention raised and
// answered, as magnum's row holds it); it returns the attention's why.
func (r *lookRig) heldOnRereview() string {
	r.t.Helper()
	ended := r.clock.Now().Add(-30 * time.Minute).UTC()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 5)
	}); err != nil {
		r.t.Fatal(err)
	}
	r.w = r.work(r.w.ID)
	why := rereviewUnpostedLead + "(error)"
	if err := r.e.writeLoop(r.w, fixLoop{Work: r.w.ID, StartedAt: ended.Add(-time.Hour), By: "autofix", Report: heldLoopReport, Ended: causeFailed,
		ReReview:  &fixReReview{Ref: fixwork.FixRef{Work: r.w.ID, Cycle: 1, Head: headA}, Request: 9, Asked: ended.Add(-5 * time.Minute)},
		Attention: &loopAttention{Why: why, Cause: causeFailed, Request: 1, At: ended, Answered: ended}}); err != nil {
		r.t.Fatal(err)
	}
	msg := fixwork.AttentionMessage(why)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, &msg, attention.KindFix
		l.Review.At = ended.Add(-time.Hour) // magnum's last review is the one before the loop's push
	})
	return why
}

// wantLifted fails unless the shop PR's held loop was lifted: its work
// idle, its record's attention lifted, magnum asked to lift why (ask) or
// asked nothing, and one heartbeat.lift event of rule.
func (r *lookRig) wantLifted(why, rule string, ask bool, before int) {
	r.t.Helper()
	l := r.loop(r.w.ID)
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkIdle || l.Attention == nil || l.Attention.Lifted.IsZero() {
		r.t.Fatalf("the work is %s with attention %+v, want it idle and lifted", got.Phase, l.Attention)
	}
	as := r.reqs.attentions(r.t)
	switch {
	case ask && (len(as) != before+1 || as[len(as)-1].Raise || as[len(as)-1].Why != why):
		r.t.Errorf("attention requests %+v, want the lift of %q", as[before:], why)
	case !ask && len(as) != before:
		r.t.Errorf("attention requests %+v, want none: magnum's row holds nothing", as[before:])
	}
	if evs := r.heartbeatEvents("lift", "example/shop#7: "+rule+": "); len(evs) != 1 {
		r.t.Errorf("heartbeat.lift %+v, want one of %s", r.events(0, "heartbeat.lift"), rule)
	}
}

// On 2026-12-10 a fix loop ended because magnum's re-review of its push did
// not post (GitHub refused it), and magnum's own retry posted that review
// ten minutes later, at the same head; the attention "the re-review did not
// post (error)" held the PR until a new head. The heartbeat lifts it once
// magnum's registry shows the re-review posted after the end, and the look
// reads the review; before that, it leaves it and says why.
func TestTheHeartbeatLiftsALoopWhoseReReviewPostedAfterAll(t *testing.T) {
	r := newLookRig(t)
	why := r.heldOnRereview()
	before := len(r.reqs.attentions(t))
	r.e.heartbeat(r.ctx)
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkHeld || len(r.reqs.attentions(t)) != before {
		t.Fatalf("the work is %s after a sweep before the review posted, want it held and nothing asked", got.Phase)
	}
	dry, err := r.e.heartbeatRequest(r.ctx, HeartbeatPayload{DryRun: true})
	if err != nil || !strings.Contains(dry, "example/shop#7: rereview_posted: leave: magnum's re-review of "+headA[:7]+" has not posted") {
		t.Errorf("dry run = %q, %v; want the leave and why", dry, err)
	}
	r.edit(shopPR, func(l *FixLook) {
		l.Review = store.ReviewSummary{RunID: "r-retry", ReviewID: 2, SHA: headA, At: r.clock.Now().Add(-20 * time.Minute), Verdict: store.VerdictClean}
	})
	r.e.heartbeat(r.ctx)
	r.wantLifted(why, config.BeatRereviewPosted, true, before)
	if evs := r.heartbeatEvents("lift", "its review 2 of "+headA[:7]+" posted at"); len(evs) != 1 {
		t.Errorf("heartbeat.lift %+v, want the facts it checked", r.events(0, "heartbeat.lift"))
	}
}

// A loop that ended for want of its re-review but carries calls for you is
// left: a lift would drop them from the PR's attention.
func TestTheHeartbeatLeavesAFailedLoopThatCarriesCalls(t *testing.T) {
	r := newLookRig(t)
	r.heldOnRereview()
	l := r.loop(r.w.ID)
	l.NeedsYou = []string{besideEntry}
	if err := r.e.writeLoop(r.w, l); err != nil {
		t.Fatal(err)
	}
	r.edit(shopPR, func(l *FixLook) {
		l.Review = store.ReviewSummary{RunID: "r-retry", ReviewID: 2, SHA: headA, At: r.clock.Now().Add(-20 * time.Minute)}
	})
	r.e.heartbeat(r.ctx)
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkHeld {
		t.Errorf("the work is %s, want it held with its calls", got.Phase)
	}
}

// A loop held for you whose PR's head moved after the hold, and whose
// attention magnum's row no longer holds (magnum moved its row on at the
// new head), is lifted by the factory alone: nothing of it asks you any
// more, so its alert stops standing. While magnum's row still holds the
// attention, the hold stays.
func TestTheHeartbeatLiftsAHoldWhosePRMovedOn(t *testing.T) {
	r := newLookRig(t)
	msg := r.heldOnLeft(leftLocal)
	before := len(r.reqs.attentions(t))
	r.edit(shopPR, func(l *FixLook) { l.PR.HeadSHA, l.PR.HeadChangedAt = headB, r.clock.Now().Add(-time.Minute) })
	r.mirrorCI()
	r.e.heartbeat(r.ctx)
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the work is %s while magnum's row holds the attention, want it held", got.Phase)
	}
	r.edit(shopPR, func(l *FixLook) { l.PR.State, l.PR.LastError, l.Attention = store.PRRereviewPending, nil, "" })
	r.mirrorCI()
	r.e.heartbeat(r.ctx)
	r.wantLifted(msg, config.BeatMovedOn, false, before)
}

// A loop held for you only on a default the fixer took on a local review's
// finding is lifted once the round the cycle handed the fixer proves it the
// author's call, as the settle proves such a default now: the hold an older
// build made (it read the author's call in one case alone) needs no
// `magnum fix --done`. While the round does not prove it, the hold stays.
func TestTheHeartbeatLiftsADefaultTheHandedRoundProves(t *testing.T) {
	r, w, _ := localDefaultCycle(t, findingRound("P2", 19, localFixBody), nil, localDefault)
	r.reReviewed(w, headC)
	l := r.loop(w.ID)
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || l.Attention == nil || l.Attention.Cause != causeNeedsYou {
		t.Fatalf("the work is %s with attention %+v, want it held for you on F1", got.Phase, l.Attention)
	}
	if l.Attention.Answered.IsZero() { // magnum took the raise
		l.Attention.Answered = r.clock.Now().UTC()
		if err := r.e.writeLoop(w, l); err != nil {
			t.Fatal(err)
		}
	}
	before := len(r.reqs.attentions(t))
	r.e.heartbeat(r.ctx)
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the work is %s while the round does not prove the default, want it held", got.Phase)
	}
	rf, ok, err := readReviewFile(r.e.workDir(w), 1)
	if err != nil || !ok {
		t.Fatalf("review-1.json: %v, %v", ok, err)
	}
	rf.Findings[0].Body = localCallBody
	b, err := json.Marshal(rf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.e.workDir(w), reviewFile(1)), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.e.heartbeat(r.ctx)
	l = r.loop(w.ID)
	as := r.reqs.attentions(t)
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle || l.Attention.Lifted.IsZero() || len(as) != before+1 || as[len(as)-1].Raise {
		t.Fatalf("the work is %s, attention %+v, requests %+v: want it lifted by request", got.Phase, l.Attention, as[before:])
	}
	if evs := r.eventsWith("heartbeat.lift", "default_proven: the loop is held for you on local finding F1 P2 app/models/offer.rb:19 alone"); len(evs) != 1 {
		t.Errorf("heartbeat.lift %+v", r.events(0, "heartbeat.lift"))
	}
}

// unmatchedEnd is the attention of a loop that the re-review's unmatched
// defaults ended (fix_rereview.go), held for you with the last cycle's
// calls after its own words (withCalls): its words name another cause, so
// its end records no calls alone (loopAttention.Calls). The review of the
// heartbeat (B1, B2) found both sides acting on it.
func unmatchedEnd(t *testing.T, l *fixLoop) {
	t.Helper()
	l.Attention.Why = "fix: magnum's re-review of ccccccc keeps 1 earlier finding open at the priority of 1 default taken (x), and magnum's " +
		"review could not be matched to the default taken (y): the loop counts none of them out and starts no cycle on them; " + l.Attention.Why
	l.Attention.Calls = false
}

// A loop held for you on the re-review's unmatched defaults, with a local
// default of its last cycle after them, stays held when the round proves
// that default: default_proven lifts only a hold on the calls alone
// (heldOnCalls), and the unmatched findings still wait on you. Mutant: the
// rule reading the cause alone (the work goes idle, and the look starts a
// cycle on findings the loop refused to guess about).
func TestTheHeartbeatLeavesAHoldOnTheUnmatchedDefaultsWhenItsDefaultIsProven(t *testing.T) {
	r, w, _ := localDefaultCycle(t, findingRound("P2", 19, localFixBody), nil, localDefault)
	r.reReviewed(w, headC)
	l := r.loop(w.ID)
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || l.Attention == nil || !l.heldOnCalls() {
		t.Fatalf("the work is %s with attention %+v, want it held for you on F1 alone", got.Phase, l.Attention)
	}
	l.Attention.Answered = r.clock.Now().UTC()
	unmatchedEnd(t, &l)
	if err := r.e.writeLoop(w, l); err != nil {
		t.Fatal(err)
	}
	rf, ok, err := readReviewFile(r.e.workDir(w), 1)
	if err != nil || !ok {
		t.Fatalf("review-1.json: %v, %v", ok, err)
	}
	rf.Findings[0].Body = localCallBody
	b, err := json.Marshal(rf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.e.workDir(w), reviewFile(1)), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.e.heartbeat(r.ctx)
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || !r.loop(w.ID).Attention.Lifted.IsZero() {
		t.Errorf("the work is %s: default_proven lifted a hold on the unmatched defaults", got.Phase)
	}
	if evs := r.events(0, "heartbeat.lift"); len(evs) != 0 {
		t.Errorf("heartbeat.lift %+v", evs)
	}
}

// A person's change request that waits behind the PR's attention (a call
// in magnum's own thread holds the start, as rule 2 says) is asked about
// once, in the factory's alerts, worded as what you do, while [factory]
// fix is "on"; the ask stands while the look's verdict still names that
// review, and a sweep after it asks nothing more.
func TestTheHeartbeatAsksOnceAboutAPersonsReviewBehindAHold(t *testing.T) {
	r, look := newLookSettle(t)
	look.heldOnLeft("4400000911 P2 app/models/offer.rb:43: not fixed. The author's call.")
	look.reviewsAre(lookChangeRequest(9001, r.clock.Now().Add(-20*time.Minute)))
	look.mirrorCI()
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.fixTick()
	v := look.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
	if len(v.Behind) != 1 {
		t.Fatalf("the verdict names %v behind the attention, want the change request", v.Behind)
	}
	if evs := r.events(0, "heartbeat.ask"); len(evs) != 0 {
		t.Fatalf("heartbeat.ask %+v with [factory] fix off, want none", evs)
	}
	r.cfg.Factory.Fix = config.FactoryFixOn
	r.e.heartbeat(r.ctx)
	ask := r.eventsWith("alert", behindLead)
	if len(ask) != 1 || !strings.HasPrefix(ask[0].Text, scrub.Text("example/shop#7 needs you: "+behindLead+"the PR's attention: "+v.Behind[0])) ||
		!strings.Contains(ask[0].Text, "answer the attention") || !strings.Contains(ask[0].Text, "`magnum fix example/shop#7` starts one now") {
		t.Fatalf("the asks %+v, want one naming the review and what you do", ask)
	}
	a, ok := readFixAlert(ask[0].Text)
	if !ok || a.kind != fixAlertBehind || a.short != "review waits" {
		t.Errorf("the ask reads as %+v, %v", a, ok)
	}
	if !r.e.fixAlertStandsOn(r.ctx, a, ask[0], look.work(look.w.ID)) {
		t.Errorf("the ask does not stand while the review waits")
	}
	r.e.heartbeat(r.ctx)
	if evs := r.heartbeatEvents("ask", "example/shop#7: review_waits: "); len(evs) != 1 {
		t.Errorf("heartbeat.ask %+v, want one ask", r.events(0, "heartbeat.ask"))
	}
}

// On 2026-12-10 a person's two change requests on an own PR started no loop
// for two hours: the PR's third loop of the day had started, and the day's
// cap held the start. The look's verdict needed you, but nothing asked you.
// The heartbeat now asks once, names the cap, and says that `magnum fix`
// starts the loop (no attention waits for an answer).
func TestTheHeartbeatAsksAboutAPersonsReviewTheDaysCapHolds(t *testing.T) {
	r, look := newLookSettle(t)
	r.cfg.Pipeline.AutofixMaxLoops = 1
	l := look.ledger()
	l.Starts = []time.Time{r.clock.Now().Add(-time.Hour)}
	look.seedLedger(l)
	look.reviewsAre(lookChangeRequest(9001, r.clock.Now().Add(-20*time.Minute)))
	look.mirrorCI()
	r.fixTick()
	v := look.wantOpen(fixwork.OpenNeedsYou, "1 loop today: f starts another")
	look.wantNothingQueued()
	if len(v.Behind) != 1 {
		t.Fatalf("the verdict names %v behind the cap, want the change request", v.Behind)
	}
	r.e.heartbeat(r.ctx)
	ask := r.eventsWith("alert", behindLead)
	if len(ask) != 1 || !strings.HasPrefix(ask[0].Text, scrub.Text("example/shop#7 needs you: "+behindLead+"the day's cap of fix loops: "+v.Behind[0])) ||
		!strings.HasSuffix(ask[0].Text, "; `magnum fix example/shop#7` starts one now") {
		t.Fatalf("the asks %+v, want one naming the cap and `magnum fix`", ask)
	}
	if a, ok := readFixAlert(ask[0].Text); !ok || !r.e.fixAlertStandsOn(r.ctx, a, ask[0], look.work(look.w.ID)) {
		t.Errorf("the ask reads as %+v, %v, or does not stand while the review waits", a, ok)
	}
}

// [factory.heartbeat] enabled = false runs no rule, and off skips the
// rules it names; the dry run says what the next sweep would do, marks a
// rule that is off, and changes nothing.
func TestTheHeartbeatsSwitchesAndItsDryRun(t *testing.T) {
	r := newLookRig(t)
	r.heldOnRereview()
	r.edit(shopPR, func(l *FixLook) {
		l.Review = store.ReviewSummary{RunID: "r-retry", ReviewID: 2, SHA: headA, At: r.clock.Now().Add(-20 * time.Minute)}
	})
	r.cfg.Factory.Heartbeat.Off = []string{config.BeatRereviewPosted}
	dry, err := r.e.heartbeatRequest(r.ctx, HeartbeatPayload{DryRun: true})
	if err != nil || !strings.Contains(dry, "example/shop#7: rereview_posted: lift: ") || !strings.Contains(dry, "(the rule is off: it does nothing)") {
		t.Errorf("dry run = %q, %v", dry, err)
	}
	r.e.heartbeat(r.ctx)
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the work is %s with the rule off, want it held", got.Phase)
	}
	r.cfg.Factory.Heartbeat = config.FactoryHeartbeat{}
	if _, err := r.e.heartbeatRequest(r.ctx, HeartbeatPayload{}); err == nil || !strings.Contains(err.Error(), "enabled = false") {
		t.Errorf("a sweep asked with the heartbeat off: %v", err)
	}
	r.e.heartbeat(r.ctx)
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("the work is %s with the heartbeat off, want it held", got.Phase)
	}
	r.cfg.Factory.Heartbeat.Enabled = true
	if out, err := r.e.heartbeatRequest(r.ctx, HeartbeatPayload{}); err != nil || !strings.Contains(out, "swept") {
		t.Errorf("a sweep asked = %q, %v", out, err)
	}
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkIdle {
		t.Errorf("the work is %s after the sweep asked, want it lifted", got.Phase)
	}
}

// staleRaise makes the shop PR's work stand as a PR of the operator's did
// on 2026-12-10 for 504 minutes: idle, its ledger holding the look's raise
// of it, an item a finished loop was handed; the look's latest read at the
// head still lists it, the look's verdict there is idle with nothing open,
// and magnum's row is reviewed (the raise's attention left it). The raise
// still counted in every toast.
func (r *lookRig) staleRaise(it fixwork.Item) fixwork.Ledger {
	r.t.Helper()
	now := r.clock.Now()
	l := r.ledger()
	l.Raised, l.RaisedMsg = []string{it.Key}, fixwork.AttentionMessage("fix: 1 item the fixer left needs you: "+it.URL)
	l.Handed = map[string]time.Time{it.Key: now.Add(-20 * time.Hour)}
	l.Read = fixwork.LedgerRead{Print: "p1", At: now.Add(-time.Minute), Head: headA, Others: []fixwork.Item{it}}
	r.seedLedger(l)
	r.verdictIs(fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at " + headA[:7], Head: headA, At: now.Add(-time.Minute)})
	r.mirrorCI()
	return r.ledger()
}

// verdictIs writes v as the shop PR's verdict (open.json).
func (r *lookRig) verdictIs(v fixwork.OpenVerdict) {
	r.t.Helper()
	b, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(r.e.openPath(r.w)), 0o700)
	}
	if err == nil {
		err = os.WriteFile(r.e.openPath(r.w), b, 0o600)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// botRemark is a bot's conversation comment on the shop PR, which a
// finished loop was handed: a receipt that holds nothing (fixwork.SortOpen).
var botRemark = fixwork.Item{Key: "remark:7001@1796859943", Class: fixwork.ClassBot, Kind: fixwork.ItemComment,
	URL: "https://github.com/example/shop/pull/7#issuecomment-7001", By: "ci-bot"}

// The look's raise outlived its cause: magnum's row no longer holds its
// attention, the look's verdict at the head is idle with nothing open, and
// none of the raised items is open in the look's latest read. The look
// lifts only a raise magnum's row still holds, so the raise stayed in the
// ledger for 504 minutes and every toast counted it. The heartbeat clears
// it and says what it checked.
func TestTheHeartbeatClearsALookRaiseThatOutlivedItsCause(t *testing.T) {
	r := newLookRig(t)
	r.staleRaise(botRemark)
	dry, err := r.e.heartbeatRequest(r.ctx, HeartbeatPayload{DryRun: true})
	if err != nil || !strings.Contains(dry, "example/shop#7: raise_gone: lift: ") {
		t.Errorf("dry run = %q, %v; want the lift", dry, err)
	}
	if l := r.ledger(); len(l.Raised) != 1 {
		t.Fatalf("the dry run changed the raise: %v", l.Raised)
	}
	r.e.heartbeat(r.ctx)
	if l := r.ledger(); len(l.Raised) != 0 || l.RaisedMsg != "" {
		t.Fatalf("raised %v %q after the sweep, want the raise cleared", l.Raised, l.RaisedMsg)
	}
	if got := r.work(r.w.ID); got.Phase != registry.PRWorkIdle {
		t.Errorf("the work is %s, want it idle", got.Phase)
	}
	evs := r.heartbeatEvents("lift", "example/shop#7: raise_gone: ")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, botRemark.Key) || !strings.Contains(evs[0].Text, "idle with nothing open") {
		t.Errorf("heartbeat.lift %+v, want one naming the raised key and the facts", r.events(0, "heartbeat.lift"))
	}
}

// The heartbeat keeps the look's raise while any of its facts fails:
// magnum's row still holds the raise's attention, the look's verdict at the
// head is not idle with nothing open (or is of another head), or a raised
// item is still open in the look's latest read (a person's comment the
// loop left, a thread of magnum's not answered), or that read is not of the
// head. It drops nothing you have not handled.
func TestTheHeartbeatKeepsALookRaiseWhileItsCauseMayStand(t *testing.T) {
	person := fixwork.Item{Key: "remark:7002@1796859944", Class: fixwork.ClassPerson, Kind: fixwork.ItemComment,
		URL: "https://github.com/example/shop/pull/7#issuecomment-7002", By: "rev-ann"}
	for _, tc := range []struct {
		name string
		item fixwork.Item
		edit func(r *lookRig, l fixwork.Ledger)
		why  string
	}{
		{"magnum's row holds the raise", botRemark, func(r *lookRig, l fixwork.Ledger) {
			r.edit(shopPR, func(f *FixLook) {
				f.PR.State, f.PR.LastError, f.Attention = store.PRNeedsAttention, new(l.RaisedMsg), attention.KindFix
			})
			r.mirrorCI()
		}, "magnum's row still holds the raise's attention"},
		{"the verdict needs you", botRemark, func(r *lookRig, _ fixwork.Ledger) {
			r.verdictIs(fixwork.OpenVerdict{Verdict: fixwork.OpenNeedsYou, Why: "needs your attention (review)", Head: headA, At: r.clock.Now()})
		}, "the look's verdict on " + headA[:7] + " is needs_you"},
		{"the verdict is idle with an item open", botRemark, func(r *lookRig, _ fixwork.Ledger) {
			r.verdictIs(fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Head: headA, At: r.clock.Now(), Open: 1})
		}, "with 1 open"},
		{"the verdict is of another head", botRemark, func(r *lookRig, _ fixwork.Ledger) {
			r.verdictIs(fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Head: headB, At: r.clock.Now()})
		}, "the look's verdict is of " + headB[:7]},
		{"a person's raised comment is open", person, func(*lookRig, fixwork.Ledger) {}, person.Key + " is still open"},
		{"magnum's raised thread is not answered", fixwork.Item{Key: "mthread:4400000911@4400000990"}, func(r *lookRig, l fixwork.Ledger) {
			l.Read.Others = nil
			l.Read.Mine = []fixwork.MagnumThread{{RootID: 4400000911, LatestID: 4400000990, Rebuttal: true}}
			r.seedLedger(l)
		}, "mthread:4400000911@4400000990 is still open"},
		{"the look asked magnum to lift it", botRemark, func(r *lookRig, l fixwork.Ledger) {
			l.Asked = &fixwork.LookAsk{Request: 5, Lift: true, Keys: l.Raised, Why: l.RaisedMsg}
			r.seedLedger(l)
		}, "the look's request to magnum waits for its answer"},
		{"the PR is closed", botRemark, func(r *lookRig, _ fixwork.Ledger) {
			r.edit(shopPR, func(f *FixLook) { f.PR.GHState = store.GHClosed })
			r.mirrorCI()
		}, "the PR is not open in magnum's registry"},
		{"the read is of another head", botRemark, func(r *lookRig, l fixwork.Ledger) {
			l.Read.Head = headB
			r.seedLedger(l)
		}, "the look's latest read is not of the PR's head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLookRig(t)
			l := r.staleRaise(tc.item)
			tc.edit(r, l)
			dry, err := r.e.heartbeatRequest(r.ctx, HeartbeatPayload{DryRun: true})
			if err != nil || !strings.Contains(dry, "example/shop#7: raise_gone: leave: ") || !strings.Contains(dry, tc.why) {
				t.Errorf("dry run = %q, %v; want the leave and %q", dry, err, tc.why)
			}
			r.e.heartbeat(r.ctx)
			if got := r.ledger(); !slices.Equal(got.Raised, []string{tc.item.Key}) || got.RaisedMsg != l.RaisedMsg {
				t.Errorf("raised %v %q after the sweep, want the raise kept", got.Raised, got.RaisedMsg)
			}
			if evs := r.heartbeatEvents("lift", "raise_gone"); len(evs) != 0 {
				t.Errorf("heartbeat.lift %+v, want none", evs)
			}
		})
	}
}
