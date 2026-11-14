package factory

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The interim rule while the settle is not built (T4a.1): the fixer's pane
// pushes and replies inside its turn, and when its turn ends the daemon
// pushes nothing itself and settles nothing: the loop waits in phase held
// with fix.settle_pending and an alert that says the settle lands with the
// next build of the fix lane. The lease goes, the checkout stays, and no
// fixer starts on the held loop.
func TestAFixersEndedTurnWaitsForTheSettleWithoutAPush(t *testing.T) {
	gh := &fixGitHub{head: headB}
	h, fixes := fixHarness(t, func(d *Deps) { d.GitHub = gh })
	w, run := h.fixerAtWork(fixes, shopPR)
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.fixTick()
	got := h.work(w.ID)
	if got.Phase != registry.PRWorkHeld || got.LeaseHolder != "" {
		t.Fatalf("after the fixer's turn: phase %s, lease %q; want held with no lease", got.Phase, got.LeaseHolder)
	}
	if evs := h.eventsWith("fix.settle_pending", "lands with the next build of the fix lane"); len(evs) != 1 {
		t.Fatalf("fix.settle_pending events %+v", h.events(0, "fix.settle_pending"))
	}
	if evs := h.eventsWith("alert", "its settle lands with the next build of the fix lane"); len(evs) != 1 {
		t.Fatalf("alerts %+v, want the held turn named", h.events(0, "alert"))
	}
	if released := h.copies.fix.released; len(released) != 0 {
		t.Fatalf("the checkout was let go (%v): the settle reads it", released)
	}
	for _, kind := range []string{"fix.pushed", "fix.done", "fix.rereview", "fix.replied"} {
		if evs := h.events(0, kind); len(evs) != 0 {
			t.Fatalf("%s %+v: the daemon pushed or settled", kind, evs)
		}
	}
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers started on a held loop", n)
	}
	if q := h.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestFailed || !strings.Contains(q.Result, "waits for its settle") {
		t.Fatalf("a fix asked on the held loop: %s %q", q.State, q.Result)
	}
}

// What a held loop that waits for its settle keeps (P3-b of the reviewer's
// T4a.1 brief), across a restart: turn.json in the PR work's folder names
// the run, its report, the head before the turn and the pushed head (the
// PR's head on GitHub after it), with the checkout; the row is held with
// no lease and its head is the head before; and it counts toward
// fix_max_active while it keeps its checkout.
func TestAHeldSettlePendingRowKeepsItsRunAndHeads(t *testing.T) {
	gh := &fixGitHub{head: headB}
	h, fixes := fixHarness(t, func(d *Deps) { d.GitHub = gh })
	h.cfg.Factory.FixMaxActive = 1
	w, run := h.fixerAtWork(fixes, shopPR)
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.fixTick()
	h.restart()
	h.copies.mu.Lock()
	h.copies.fix.reserved = []FixReservation{{WorkID: w.ID, Checkout: "fix-example/shop#7", PerPR: true, Repo: "example/shop", Number: 7}}
	h.copies.mu.Unlock()
	got := h.work(w.ID)
	turn, ok, err := h.e.readTurn(got)
	if err != nil || !ok {
		t.Fatalf("the held loop's turn record after a restart: %v, %v", ok, err)
	}
	if turn.Run != run || turn.Report == "" || turn.HeadBefore != headA || turn.Pushed != headB || turn.PRHead != headB ||
		turn.State != turnSettlePending || turn.Checkout != "fix-example/shop#7" {
		t.Fatalf("the held turn's record %+v, want run %s, its report, head before %s and pushed %s", turn, run, headA, headB)
	}
	if got.Phase != registry.PRWorkHeld || got.Head != headA || got.LeaseHolder != "" {
		t.Fatalf("the held row: phase %s, head %s, lease %q", got.Phase, got.Head, got.LeaseHolder)
	}
	other := PRRef{Repo: "example/shop", Number: 8}
	fixes.prs[other] = fixes.prs[shopPR]
	fixes.handOver(other)
	h.queueFix(other, headA)
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers started with fix_max_active 1 and a held loop keeping its checkout, want none more", n-1)
	}
}

// A busy row whose lease ran out (a daemon that stopped while it worked
// leaves its loop in fixing: R7 of the engine owner's review of T3a) is
// reconciled: while the other daemon's lease runs the factory leaves it,
// once it ran out this daemon takes the lease, says so, and goes on from
// the turn's record. A loop cut before its fixer's turn claims and starts
// it; `magnum factory install --drain` then counts a loop at work again,
// not one that waits for nobody.
func TestAStartReconcilesABusyRowWhoseLeaseRanOut(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	if err := h.reg.TakePRWorkLease(h.ctx, w.ID, "factory pid 1 #1 since earlier", h.clock.Now().Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) { u.Worked() }); err != nil {
		t.Fatal(err)
	}
	h.fixTick()
	if got := h.work(w.ID); got.LeaseHolder != "factory pid 1 #1 since earlier" || len(h.rt.fixerStarts()) != 0 {
		t.Fatalf("while the other daemon's lease runs: lease %q, %d fixers", got.LeaseHolder, len(h.rt.fixerStarts()))
	}
	h.clock.Add(4 * time.Minute)
	h.fixTick()
	got := h.work(w.ID)
	if got.LeaseHolder != h.e.fixHolder || !got.Leased(h.clock.Now()) {
		t.Fatalf("after the other lease ran out: lease %q until %v, want this daemon's", got.LeaseHolder, got.LeaseUntil)
	}
	if evs := h.eventsWith("fix.reconciled", "which ran out at"); len(evs) != 1 {
		t.Fatalf("fix.reconciled events %+v", h.events(0, "fix.reconciled"))
	}
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers after the reconcile, want the cut start resumed once", n)
	}
}

// A restart of the factory daemon during the fixer's turn keeps its pane:
// the restarted daemon parks nothing and starts no second fixer; once the
// old lease ran out it takes it and watches the same run from the turn's
// record, and the turn's end holds the loop as before.
func TestAFactoryRestartDuringTheFixersTurnKeepsItsPane(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.restart()
	h.fixTick()
	h.clock.Add(h.e.fixLeaseFor() + time.Minute)
	h.fixTick()
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers started across the restart, want the one at work", n)
	}
	if parks := h.rt.fixer.parks; len(parks) != 0 {
		t.Fatalf("the restart parked the fixer of %v", parks)
	}
	if got := h.work(w.ID); got.Phase != registry.PRWorkFixing || got.LeaseHolder != h.e.fixHolder {
		t.Fatalf("after the restart the loop is %s, lease %q; want fixing under the restarted daemon", got.Phase, got.LeaseHolder)
	}
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.fixTick()
	if got := h.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the run's end after the restart left the loop %s, want held", got)
	}
	if evs := h.eventsWith("fix.settle_pending", run); len(evs) != 1 {
		t.Fatalf("fix.settle_pending %+v, want the run %s's", h.events(0, "fix.settle_pending"), run)
	}
}

// A fixer stuck on a dialog the factory does not answer is told to you
// (the reviewer's condition 4 on T4a.2): the runtime's blocked event of the
// fix work (Event.Work) is a fix.blocked event naming the PR and the
// dialog's line, with an alert, once per blocked spell, as a task's role's
// is; nothing is typed into the pane and the loop stays at work.
func TestAFixerStuckOnADialogRaisesABlockedEvent(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.rt.mu.Lock()
	h.rt.events = []runtime.Event{{Work: w.ID, Role: "fx-fixer", RunID: run, Kind: runtime.EventBlocked, Reason: "dialog: Press enter to confirm"}}
	h.rt.mu.Unlock()
	h.e.observe(h.ctx)
	h.rt.mu.Lock()
	h.rt.events = nil
	h.rt.mu.Unlock()
	h.e.observe(h.ctx)
	if evs := h.eventsWith("fix.blocked", "example/shop#7"); len(evs) != 1 || !strings.Contains(evs[0].Text, "Press enter to confirm") {
		t.Fatalf("fix.blocked %+v, want one naming the PR and the dialog", h.events(0, "fix.blocked"))
	}
	if evs := h.eventsWith("alert", "a dialog the factory does not answer"); len(evs) != 1 {
		t.Fatalf("alerts %+v, want the fixer's dialog told once", h.events(0, "alert"))
	}
	if got := h.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the blocked fixer's loop is %s, want still at work", got)
	}
}

// refreshes records the RefreshIdentity calls: who and when.
type refreshes struct {
	mu    sync.Mutex
	names []string
	at    []time.Time
	now   func() time.Time
}

func (r *refreshes) refresh(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names, r.at = append(r.names, name), append(r.at, r.now())
	return nil
}

// The factory keeps the token of the fixer's identity fresh while its turn
// runs (the engine owner's ruling for T4a): an App's token lasts an hour,
// and a fixer's turn may run past it (its time-up comes at an hour, then a
// grace), so each tick of the turn refreshes it, the ticks past the hour
// too; a loop with no turn running refreshes nothing.
func TestTheFixersAppTokenIsRefreshedPastItsHour(t *testing.T) {
	var rf *refreshes
	h, fixes := fixHarness(t, func(d *Deps) {
		rf = &refreshes{now: d.Clock}
		d.RefreshIdentity = rf.refresh
	})
	start := h.clock.Now()
	h.fixerAtWork(fixes, shopPR)
	for range 13 {
		h.clock.Add(5 * time.Minute)
		h.tick()
	}
	rf.mu.Lock()
	names, at := slices.Clone(rf.names), slices.Clone(rf.at)
	rf.mu.Unlock()
	if len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return n != "fixer-app" }) {
		t.Fatalf("refreshed %v, want the fixer App alone", names)
	}
	if !slices.ContainsFunc(at, func(a time.Time) bool { return a.Sub(start) > 45*time.Minute && a.Sub(start) < time.Hour }) ||
		!slices.ContainsFunc(at, func(a time.Time) bool { return a.Sub(start) >= time.Hour }) {
		t.Fatalf("refreshed at %v after the start, want refreshes in the token's last quarter hour and past its hour", at)
	}
	n := len(at)
	h2, _ := fixHarness(t, func(d *Deps) { d.RefreshIdentity = rf.refresh })
	h2.tick()
	if len(rf.names) != n {
		t.Fatalf("a lane with no fixer at work refreshed %v", rf.names[n:])
	}
}

// A fixer that runs past its timeout is told to write its report now, once,
// and fails TimeUpGrace after it if its turn did not end: the loop then
// waits for you, held, with fix.failed and an alert (the port of the
// engine's TestAFixThatTimesOutIsAskedForItsReportThenFails).
func TestAFixThatTimesOutIsAskedForItsReportThenFails(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.clock.Add(time.Hour)
	h.tick()
	h.tick()
	if tells := h.rt.fixer.tells; len(tells) != 1 || !strings.HasPrefix(tells[0], run+": Time is up: this fix had 1 hour") {
		t.Fatalf("time-up lines %q, want one to run %s", tells, run)
	}
	if evs := h.eventsWith("fix.time_up", "ran out of its 1 hour"); len(evs) != 1 {
		t.Fatalf("fix.time_up %+v", h.events(0, "fix.time_up"))
	}
	h.clock.Add(pipeline.TimeUpGrace)
	h.tick()
	if got := h.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the timed-out loop is %s, want held for you", got)
	}
	if evs := h.eventsWith("fix.failed", "wrote no report in 5 minutes more"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v", h.events(0, "fix.failed"))
	}
	if evs := h.eventsWith("alert", "the fixer's turn failed"); len(evs) != 1 {
		t.Fatalf("alerts %+v", h.events(0, "alert"))
	}
}

// A fixer's run that fails, or whose session is lost, ends the turn as
// failed: held for you, with why, never retried by itself.
func TestAFixWhoseRunFailsWaitsForYou(t *testing.T) {
	for _, tc := range []struct {
		name, state, why string
		lost             bool
		want             string
	}{
		{"failed", store.RunFailed, "the prompt was rejected", false, "its run is failed: the prompt was rejected"},
		{"paused", store.RunAbandoned, "paused: usage: claude limit until 16:00", false, "paused: usage: claude limit until 16:00"},
		{"lost", store.RunWorking, "", true, "its session is gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			w, run := h.fixerAtWork(fixes, shopPR)
			h.rt.endFixer(run, tc.state, tc.why, tc.lost)
			h.fixTick()
			if got := h.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Fatalf("the loop is %s, want held", got)
			}
			if evs := h.eventsWith("fix.failed", tc.want); len(evs) != 1 {
				t.Fatalf("fix.failed %+v, want one that says %q", h.events(0, "fix.failed"), tc.want)
			}
			if n := len(h.rt.fixerStarts()); n != 1 {
				t.Fatalf("%d fixers: the failed turn was retried", n)
			}
		})
	}
}
