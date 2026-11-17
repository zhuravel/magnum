package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/github"
)

// `magnum factory fix --fault confirm <pr>` (fix_fault.go): on a PR of the
// sandbox watch alone, the settle's confirmation of the PR's next push
// fails as GitHub's HTTP 502 at each read, through fixConfirmCap; the fix
// fails unconfirmed and keeps its push, and the late settle, whose read is
// never faulted, confirms it once GitHub answers; the fault then disarms.

// sandboxed marks the rig's watch (example's) as the sandbox.
func (r *settleRig) sandboxed(on bool) {
	r.t.Helper()
	for i := range r.cfg.Watches {
		if r.cfg.Watches[i].Owner == "example" {
			r.cfg.Watches[i].Sandbox = on
		}
	}
}

// armed asks the factory to arm the confirm fault on the shop PR, which
// must be answered done.
func (r *settleRig) armed() {
	r.t.Helper()
	if q := r.ask(ReqFixFault, FixFaultPayload{PRRef: shopPR, Fault: FaultConfirm, Surface: "cli"}); q.State != registry.RequestDone {
		r.t.Fatalf("the confirm fault was not armed: %s %q", q.State, q.Result)
	}
}

// faultFile is the shop PR's fault.json, and whether it is there.
func (r *settleRig) faultFile() (string, bool) {
	path := filepath.Join(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), fixFaultFile)
	_, err := os.Stat(path)
	return path, err == nil
}

// views is how often the settle's GitHub was asked for the PR.
func (r *settleRig) views() int {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	return r.gh.views
}

// The factory daemon checks the fault's request with its own config, as
// the CLI does with its own: it refuses a PR whose watch is not marked as
// a sandbox (example/shop, a watch of real work), one no watch covers, a
// fault other than confirm, a PR the factory does not fix, a second arm
// while one is armed, and, with [factory] fix off, as every fix request is
// answered; none of them arms anything.
func TestTheConfirmFaultRefusesAPROutsideASandboxWatch(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	refused := func(p FixFaultPayload, want string) {
		t.Helper()
		q := r.ask(ReqFixFault, p)
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, want) {
			t.Errorf("%+v: %s %q, want refused naming %q", p, q.State, q.Result, want)
		}
		if _, ok := r.faultFile(); ok {
			t.Fatalf("%+v armed a fault", p)
		}
	}
	refused(FixFaultPayload{PRRef: shopPR, Fault: FaultConfirm}, "not marked as a sandbox")
	refused(FixFaultPayload{PRRef: PRRef{Repo: "talkable/talkable", Number: 7}, Fault: FaultConfirm}, "not marked as a sandbox")
	r.sandboxed(true)
	refused(FixFaultPayload{PRRef: shopPR, Fault: "merge"}, `no fault "merge"`)
	refused(FixFaultPayload{PRRef: PRRef{Repo: "example/shop", Number: 8}, Fault: FaultConfirm}, "the factory does not fix")
	r.cfg.Factory.Fix = config.FactoryFixOff
	refused(FixFaultPayload{PRRef: shopPR, Fault: FaultConfirm}, "the factory fixes no PR while it is off")
	r.cfg.Factory.Fix = config.FactoryFixOn
	r.armed()
	if evs := r.eventsWith("fix.fault_armed", "the confirm fault is armed"); len(evs) != 1 {
		t.Fatalf("fix.fault_armed %+v, want the arm said once", r.events(0, "fix.fault_armed"))
	}
	if q := r.ask(ReqFixFault, FixFaultPayload{PRRef: shopPR, Fault: FaultConfirm}); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, "already armed") {
		t.Fatalf("a second arm: %s %q, want it refused: one fault at a time", q.State, q.Result)
	}
}

// Armed, the fault fails the settle's read of the PR's head as GitHub's
// HTTP 502 at each read (one fix.fault each, counted on, no read of
// GitHub), through fixConfirmCap: the loop stays fixing under the lease,
// then fails unconfirmed with its push kept (fix.failed, the attention
// raised). The late settle's read is never faulted: GitHub shows the push,
// so the next tick settles it late, once (the attention lifted with the
// failure's words); the fault then disarms (its file gone,
// fix.fault_disarmed), and the re-review of the push is asked as after any
// late settle.
func TestTheConfirmFaultFakesTheBlipUntilTheLateSettle(t *testing.T) {
	r := newSettleRig(t)
	r.sandboxed(true)
	r.fixes.handOver(shopPR)
	r.armed()
	w, _ := r.pushedTurn() // GitHub shows the push: only the fault keeps it unconfirmed
	r.fixTick()            // the turn's end reads the PR's head once (endTurn, the fault's no business); the settle's read is faulted
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || !got.Leased(r.clock.Now()) {
		t.Fatalf("while the fault fakes GitHub's silence the loop is %s, lease %q; want fixing under the lease", got.Phase, got.LeaseHolder)
	}
	before := r.views()
	for range 3 {
		r.clock.Add(8 * time.Minute)
		r.fixTick()
	}
	if n := r.views() - before; n != 0 || len(r.events(0, "fix.failed")) != 0 {
		t.Fatalf("within the cap the settle read the PR on GitHub %d times, failed %+v; want neither", n, r.events(0, "fix.failed"))
	}
	r.clock.Add(8 * time.Minute) // past the cap: the fix fails unconfirmed, and the late settle's read, GitHub's, finds the push
	r.fixTick()
	fired := r.events(0, "fix.fault")
	if len(fired) < 5 || !strings.Contains(fired[len(fired)-1].Text, "(read "+itoa(int64(len(fired)))+" of") {
		t.Fatalf("fix.fault %+v: want one event per faulted read, at least one a tick, counted on", fired)
	}
	failed, late := r.eventsWith("fix.failed", "push not confirmed on GitHub"), r.eventsWith("fix.push_confirmed_late", "after the fix failed for want of it")
	if len(failed) != 1 || len(late) != 1 || late[0].ID < failed[0].ID {
		t.Fatalf("fix.failed %+v, fix.push_confirmed_late %+v: want the unconfirmed failure, then one late settle", failed, late)
	}
	if n := r.views() - before; n != 1 {
		t.Fatalf("GitHub read %d times past the cap, want the late settle's read alone: it is never faulted", n)
	}
	if a := r.reqs.attentions(t); len(a) != 2 || !a[0].Raise || a[1].Raise || a[1].Why != a[0].Why {
		t.Fatalf("attention requests %+v, want the failure raised, then lifted with its words", a)
	}
	if _, ok := r.faultFile(); ok || len(r.events(0, "fix.fault_disarmed")) != 1 {
		t.Fatalf("after the late settle the fault is still armed (%v), disarmed %+v", ok, r.events(0, "fix.fault_disarmed"))
	}
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if n := len(r.reqs.ofKind(engine.ReqReview)); n != 1 {
		t.Fatalf("%d re-reviews asked after the late settle, want one", n)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkReviewing || got.Head != headB {
		t.Fatalf("after the late settle the loop is %s at %s, want reviewing at the push", got.Phase, got.Head)
	}
	if n := len(r.events(0, "fix.fault")); n != len(fired) {
		t.Fatalf("after the disarm: %d fix.fault, want the %d before it", n, len(fired))
	}
}

// The fault is armed in the PR work's folder: a factory restart during the
// confirmation keeps it, and the next read after the restart is faulted
// too, with the confirmation's clock from its first failure.
func TestTheConfirmFaultOutlivesAFactoryRestart(t *testing.T) {
	r := newSettleRig(t)
	r.sandboxed(true)
	r.fixes.handOver(shopPR)
	r.armed()
	w, _ := r.pushedTurn()
	r.fixTick()
	before := len(r.events(0, "fix.fault"))
	r.restart()
	r.clock.Add(8 * time.Minute)
	r.fixTick()
	after := r.events(0, "fix.fault")
	if before == 0 || len(after) <= before || !strings.Contains(after[len(after)-1].Text, "(read "+itoa(int64(len(after)))+" of") {
		t.Fatalf("fix.fault %+v (%d before the restart), want the reads after the restart faulted too, counted on", after, before)
	}
	if evs := r.events(0, "fix.push_confirming"); len(evs) != 1 {
		t.Fatalf("fix.push_confirming %+v, want it said once across the restart", evs)
	}
	if _, ok := r.faultFile(); !ok {
		t.Fatal("the restart lost the fault")
	}
	for range 3 { // 32 minutes from the first faulted read, 24 from the restart
		r.clock.Add(8 * time.Minute)
		r.fixTick()
	}
	if evs := r.eventsWith("fix.failed", "push not confirmed on GitHub"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v: want the cap counted from the first faulted read, before the restart", r.events(0, "fix.failed"))
	}
	if evs := r.events(0, "fix.push_confirmed_late"); len(evs) != 1 {
		t.Fatalf("after the cap: late settles %+v; want the push settled late, once", evs)
	}
	if turn, _, _ := r.e.readTurn(r.work(w.ID)); turn.Confirmed != headB {
		t.Fatalf("the turn's record confirms %q, want the push", turn.Confirmed)
	}
}

// Every event the fault causes says so in its words, and its data says so
// too (the turn's record names the fault, and the attention the failure
// raises in magnum's registry says it), so stats, evidence.sh and the retro
// never take it for a GitHub blip. A real GitHub error is said in
// readFailed's words: its status, never GitHub's message.
func TestEveryEventTheFaultCausesSaysItIsAFault(t *testing.T) {
	r := newSettleRig(t)
	r.sandboxed(true)
	r.fixes.handOver(shopPR)
	r.armed()
	w, _ := r.pushedTurn()
	for range 5 {
		r.fixTick()
		r.clock.Add(8 * time.Minute)
	}
	if turn, ok, err := r.e.readTurn(r.work(w.ID)); err != nil || !ok || turn.Fault != FaultConfirm {
		t.Fatalf("the turn's record %+v (%v, %v): want it to name the confirm fault", turn, ok, err)
	}
	if a := r.reqs.attentions(t); len(a) == 0 || !a[0].Raise || !strings.Contains(a[0].Why, "fault: the confirm fault") {
		t.Fatalf("the attentions %+v, want the failure's raise to name the fault in magnum's registry", a)
	}
	for _, kind := range []string{"fix.fault_armed", "fix.fault", "fix.push_confirming", "fix.failed", "fix.push_confirmed_late", "fix.fault_disarmed"} {
		evs := r.events(0, kind)
		if len(evs) == 0 {
			t.Errorf("no %s event", kind)
		}
		for _, ev := range evs {
			if !strings.Contains(ev.Text, "fault: ") || !strings.Contains(ev.Text, "no GitHub blip") {
				t.Errorf("%s %q does not say it is the fault and no GitHub blip", kind, ev.Text)
			}
		}
	}

	outage := newSettleRig(t)
	outage.fixes.handOver(shopPR)
	outage.pushedTurn()
	outage.setPRHead("", &github.APIError{Status: 502, Message: "Bad Gateway: upstream backend-7 timed out"})
	outage.fixTick()
	evs := outage.events(0, "fix.push_confirming")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "GitHub answered HTTP 502") || strings.Contains(evs[0].Text, "backend-7") ||
		strings.Contains(evs[0].Text, "fault") {
		t.Fatalf("a real 502: fix.push_confirming %+v, want GitHub's status alone, no fault", evs)
	}
}

// The fault fires on a PR of a sandbox watch alone, read again at each
// read: a watch that is no longer marked so (its config changed since the
// arm) gets GitHub's read, and the fault disarms, saying why.
func TestAConfirmFaultFiresOnASandboxWatchAlone(t *testing.T) {
	r := newSettleRig(t)
	r.sandboxed(true)
	r.fixes.handOver(shopPR)
	r.armed()
	r.sandboxed(false)
	w, _ := r.pushedTurn()
	r.fixTick()
	if n := len(r.events(0, "fix.fault")); n != 0 {
		t.Fatalf("fix.fault %+v on a watch that is no longer a sandbox", r.events(0, "fix.fault"))
	}
	if _, ok := r.faultFile(); ok || len(r.eventsWith("fix.fault_disarmed", "no longer marked as a sandbox")) != 1 {
		t.Fatalf("the fault is still armed (%v) or its disarm unsaid: %+v", ok, r.events(0, "fix.fault_disarmed"))
	}
	if got := r.work(w.ID); got.Phase == registry.PRWorkHeld || len(r.eventsWith("fix.pushed", "the head is bbbbbbb")) != 1 {
		t.Fatalf("the push was not confirmed from GitHub's read: %s, %+v", got.Phase, r.events(0, "fix.pushed"))
	}
}

// A push the fault kept unconfirmed whose late settle is dropped (the PR's
// head moved on past it) disarms the fault too, the drop saying it was the
// fault's: no fault is left armed on a PR with no push to settle late.
func TestAConfirmFaultDisarmsWhenItsLateSettleIsDropped(t *testing.T) {
	r := newSettleRig(t)
	r.sandboxed(true)
	r.fixes.handOver(shopPR)
	r.armed()
	r.pushedTurn()
	r.fixTick()
	for range 3 {
		r.clock.Add(8 * time.Minute)
		r.fixTick()
	}
	r.setPRHead(headC, nil) // you pushed past the fixer's push meanwhile
	r.clock.Add(8 * time.Minute)
	r.fixTick()
	if evs := r.eventsWith("fix.late_dropped", "the PR's head moved on to ccccccc"); len(evs) != 1 || !strings.Contains(evs[0].Text, "no GitHub blip") {
		t.Fatalf("fix.late_dropped %+v, want the drop, saying it was the fault's", r.events(0, "fix.late_dropped"))
	}
	if _, ok := r.faultFile(); ok || len(r.eventsWith("fix.fault_disarmed", "the late settle of the push it kept unconfirmed is dropped")) != 1 {
		t.Fatalf("the fault is still armed (%v) after the drop; disarmed %+v", ok, r.events(0, "fix.fault_disarmed"))
	}
}
