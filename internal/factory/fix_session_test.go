package factory

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// A fix asked while its fixer's kind is paused (a usage limit, a logout, an
// overload) waits the pause out in line (the engine's held paused fix; the
// reviewer's P2-3 on T4a.2): no lease, which would hold magnum's rounds for
// the pause's hours, no claim and no fixer, fix.waits naming the pause
// once; once the pause is over, the fix starts.
func TestAFixStartWaitsOutItsFixersPause(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	h.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	h.fixTick()
	got := h.work(w.ID)
	if got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" || len(h.rt.fixerStarts()) != 0 || h.copies.fixClaims() != 0 {
		t.Fatalf("under the fixer's pause: phase %s, lease %q, %d fixers, %d claims; want queued with nothing taken", got.Phase,
			got.LeaseHolder, len(h.rt.fixerStarts()), h.copies.fixClaims())
	}
	if evs := h.eventsWith("fix.waits", "waits out its fixer's pause"); len(evs) != 1 || !strings.Contains(evs[0].Text, "claude limit until 16:00") {
		t.Fatalf("fix.waits %+v, want the pause named once", h.events(0, "fix.waits"))
	}
	h.rt.setPaused("claude", nil)
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers once the pause was over, want one", n)
	}
}

// A fixer's turn its kind's pause cuts short partway (the runtime abandons
// its run as paused) waits, in phase fixing with its lease renewed so
// magnum's rounds stay held, and its time does not run: no time-up line
// however long the pause. Once the pause is over it goes on in the same
// session (Runtime.ContinueFixer), its prompt naming the new run's report
// and marker, the turn's record naming the new run, and its time counts on
// from where the pause stopped it.
func TestAFixersTurnPausedPartwayContinuesWithoutItsTimeoutRunning(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.clock.Add(10 * time.Minute)
	h.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	h.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	h.tick()
	for range 8 {
		h.clock.Add(15 * time.Minute)
		h.tick()
	}
	got := h.work(w.ID)
	if got.Phase != registry.PRWorkFixing || !got.Leased(h.clock.Now()) {
		t.Fatalf("while its fixer is paused the loop is %s, lease %q until %v; want fixing under a lease that runs", got.Phase,
			got.LeaseHolder, got.LeaseUntil)
	}
	if tells := h.rt.fixer.tells; len(tells) != 0 {
		t.Fatalf("time-up lines %q during a pause of 2 hours: its time ran", tells)
	}
	if evs := h.eventsWith("fix.paused", "claude limit until 16:00"); len(evs) != 1 {
		t.Fatalf("fix.paused %+v, want one", h.events(0, "fix.paused"))
	}
	if evs := h.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("the paused turn failed: %+v", evs)
	}
	h.rt.setPaused("claude", nil)
	h.tick()
	h.rt.mu.Lock()
	continues := slices.Clone(h.rt.fixer.continues)
	h.rt.mu.Unlock()
	turn, ok, err := h.e.readTurn(h.work(w.ID))
	if err != nil || !ok || turn.Run == run || !slices.Contains(turn.Runs, run) || turn.State != turnRunning {
		t.Fatalf("the turn after its pause %+v (%v, %v), want a new run after %s", turn, ok, err, run)
	}
	if len(continues) != 1 || !strings.Contains(continues[0], "Your turn stopped (usage: claude limit until 16:00)") ||
		!strings.Contains(continues[0], turn.Report) || !strings.Contains(continues[0], agents.ReportMarker(turn.Run)) {
		t.Fatalf("the continue prompts %q, want one naming the pause, the new report and its marker", continues)
	}
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts, want the paused one gone on in its session", n)
	}
	h.clock.Add(45 * time.Minute) // 55 minutes of its hour in all
	h.tick()
	if tells := h.rt.fixer.tells; len(tells) != 0 {
		t.Fatalf("time-up lines %q before its hour ran, its pause not counted", tells)
	}
	h.clock.Add(10 * time.Minute)
	h.tick()
	if tells := h.rt.fixer.tells; len(tells) != 1 || !strings.HasPrefix(tells[0], turn.Run+": Time is up") {
		t.Fatalf("time-up lines %q, want one to %s once its hour ran", tells, turn.Run)
	}
}

// A fixer's turn whose session is gone ends as failed (the engine's "fix
// run lost in a daemon restart"; the reviewer's P2-3 on T4a.2): "its
// session is gone", the loop held for you with the PR's attention raised,
// and no new turn; so does a paused turn whose session is gone once its
// pause is over.
func TestALostFixersSessionEndsTheTurnAsFailed(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.endFixer(run, store.RunWorking, "", true)
	r.fixTick()
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the loop of a lost fixer is %s, want held for you", got)
	}
	if evs := r.eventsWith("fix.failed", "its session is gone"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v", r.events(0, "fix.failed"))
	}
	if a := r.reqs.attentions(t); len(a) != 1 || a[0].Cause != causeFailed || !strings.Contains(a[0].Why, "its session is gone") {
		t.Fatalf("attention requests %+v", a)
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers: the lost turn was started again", n)
	}

	r = newSettleRig(t)
	w, run = r.fixerAtWork(r.fixes, shopPR)
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.tick()
	r.rt.mu.Lock()
	r.rt.fixer.continueGone = true
	r.rt.mu.Unlock()
	r.rt.setPaused("claude", nil)
	r.tick()
	if evs := r.eventsWith("fix.failed", "its session is gone"); len(evs) != 1 || r.work(w.ID).Phase != registry.PRWorkHeld {
		t.Fatalf("a paused turn whose session is gone: fix.failed %+v, phase %s", r.events(0, "fix.failed"), r.work(w.ID).Phase)
	}
}

// A fixer's turn that fails ends the loop as the engine's does (the
// reviewer's P2-3 on T4a.2): fix.failed naming why, the loop held for you
// with the PR's attention raised by request, and no new turn, however many
// ticks follow.
func TestAFailedFixersTurnEndsTheLoopWithWhy(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.endFixer(run, store.RunFailed, "the prompt was rejected", false)
	for range 4 {
		r.fixTick()
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || got.LeaseHolder != "" {
		t.Fatalf("after the failed turn: phase %s, lease %q; want held, no lease", got.Phase, got.LeaseHolder)
	}
	if evs := r.eventsWith("fix.failed", "its run is failed: the prompt was rejected"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want one naming why", r.events(0, "fix.failed"))
	}
	if a := r.reqs.attentions(t); len(a) != 1 || !a[0].Raise || a[0].Cause != causeFailed || !strings.Contains(a[0].Why, "the prompt was rejected") {
		t.Fatalf("attention requests %+v", a)
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers: the failed turn was started again", n)
	}
	if parks := r.rt.fixer.parks; !slices.Contains(parks, w.ID) {
		t.Fatalf("parks %v: the failed loop's fixer was not parked", parks)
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
	writeFixReport(t, h.rt.fixer.reportDir+"/reviews/factory-fix/fix/"+run+"/fix-report.md", run)
	h.rt.endFixer(run, store.RunEnded, "", false)
	h.fixTick()
	if got := h.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the run's end after the restart left the loop %s, want it settled and ended", got)
	}
	if evs := h.eventsWith("fix.replied", "the fixer replied in 2 threads"); len(evs) != 1 {
		t.Fatalf("fix.replied %+v, want the run %s settled once", h.events(0, "fix.replied"), run)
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

// The time-up line's own wait counts against its grace, as a round's does:
// a line that took 2 m 30 s to go (a text typed before held it, then the
// stop of an agent at work) leaves the rest of the grace, which
// fix.time_up says, and the turn fails TimeUpGrace after the ask.
func TestAFixTimeUpLinesWaitCountsAgainstItsGrace(t *testing.T) {
	h, fixes := fixHarness(t)
	w, _ := h.fixerAtWork(fixes, shopPR)
	h.rt.mu.Lock()
	h.rt.fixer.onTell = func() { h.clock.Add(2*time.Minute + 30*time.Second) }
	h.rt.mu.Unlock()
	h.clock.Add(time.Hour)
	asked := h.clock.Now()
	h.tick()
	if evs := h.eventsWith("fix.time_up", "waiting 2 minutes more"); len(evs) != 1 {
		t.Fatalf("fix.time_up %+v, want the grace's rest", h.events(0, "fix.time_up"))
	}
	h.clock.Set(asked.Add(pipeline.TimeUpGrace - time.Second))
	h.tick()
	if got := h.work(w.ID).Phase; got == registry.PRWorkHeld {
		t.Fatal("the turn failed within its grace")
	}
	h.clock.Set(asked.Add(pipeline.TimeUpGrace))
	h.tick()
	if got := h.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("the loop is %s TimeUpGrace after the ask, want held for you", got)
	}
}

// A fixer's run that fails, or whose session is lost, ends the turn as
// failed: held for you, with why, never retried by itself. A run its kind's
// pause cut short goes on instead
// (TestAFixersTurnPausedPartwayContinuesWithoutItsTimeoutRunning).
func TestAFixWhoseRunFailsWaitsForYou(t *testing.T) {
	for _, tc := range []struct {
		name, state, why string
		lost             bool
		want             string
	}{
		{"failed", store.RunFailed, "the prompt was rejected", false, "its run is failed: the prompt was rejected"},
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

// writeFixReport writes the report of the fixer's run at path: nothing
// pushed, two threads replied, nothing left.
func writeFixReport(t *testing.T, path, run string) {
	t.Helper()
	text := agents.ReportMarker(run) + "\n## Pushed\nnothing\n## Replied\n2 threads (2 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n" +
		"## Needs you\nnone\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A second loop on a PR starts its own fixer, whatever turn the first one
// left in the PR work's folder at its cycle 1 (the reviewer's P1-1 on
// T4a.2): turn.json is keyed by cycle and run alone, and a new loop starts
// at cycle 1, so the record of a first loop that ended clean, ended
// needing you (marked done), failed, or was stopped while its fixer ran
// must not be taken as the new loop's turn. Each row ends a first loop at
// its cycle 1, asks a fix again, and wants a second fixer's start with the
// new loop at work on it, no fix.failed or fix.needs_you from the old turn
// and no attention request beyond the first loop's.
func TestASecondLoopOnAPRStartsItsOwnFixer(t *testing.T) {
	headC := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name  string
		first func(r *settleRig) registry.PRWork
	}{
		{"a clean end", func(r *settleRig) registry.PRWork {
			w, _ := r.pushedTurn()
			ref := r.inReview(w)
			r.magnumReviews(headB, [4]int{})
			r.fixes.endReReview(ref, "posted", "")
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
				t.Fatalf("the first loop is %s, want idle after its clean end", got)
			}
			r.magnumReviews(headC, [4]int{0, 1, 0, 0}) // a later review with a finding: something to fix again
			return w
		}},
		{"a needs-you end marked done", func(r *settleRig) registry.PRWork {
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			raised := r.reqs.attentions(t)
			if len(raised) != 1 || raised[0].Cause != causeNeedsYou {
				t.Fatalf("the first loop's attention requests %+v, want one needs_you", raised)
			}
			if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: fixwork.AttentionMessage(raised[0].Why)}); q.State != registry.RequestDone {
				t.Fatalf("fix --done: %s %q", q.State, q.Result)
			}
			return w
		}},
		{"a failed run", func(r *settleRig) registry.PRWork {
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.rt.endFixer(run, store.RunFailed, "the prompt was rejected", false)
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Fatalf("the first loop is %s, want held after its failed run", got)
			}
			return w
		}},
		{"a stop while the fixer ran", func(r *settleRig) registry.PRWork {
			w, _ := r.fixerAtWork(r.fixes, shopPR)
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("stop: %s %q", q.State, q.Result)
			}
			return w
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w := tc.first(r)
			first := r.rt.fixerStarts()
			failed, needs, attentions := len(r.events(0, "fix.failed")), len(r.events(0, "fix.needs_you")), len(r.reqs.attentions(t))
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("the second fix: %s %q", q.State, q.Result)
			}
			r.fixTick()
			r.fixTick()
			starts := r.rt.fixerStarts()
			if len(first) != 1 || len(starts) != 2 {
				t.Fatalf("%d fixer starts after the first loop, %d after the second fix: want the second loop's own fixer (the work is %s; "+
					"fix.failed %+v)", len(first), len(starts), r.work(w.ID).Phase, r.events(0, "fix.failed"))
			}
			if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || got.Cycle != 1 || got.LeaseHolder != r.e.fixHolder {
				t.Fatalf("the second loop: phase %s, cycle %d, lease %q; want fixing at cycle 1 under this daemon's lease", got.Phase, got.Cycle,
					got.LeaseHolder)
			}
			if turn, ok, err := r.e.readTurn(r.work(w.ID)); err != nil || !ok || turn.Run != "r-fix-2" || turn.Cycle != 1 || turn.State != turnRunning {
				t.Fatalf("the turn record %+v (%v, %v), want the second fixer's run at cycle 1", turn, ok, err)
			}
			if n := len(r.events(0, "fix.failed")); n != failed {
				t.Fatalf("fix.failed %+v: the old turn ended the new loop", r.events(0, "fix.failed"))
			}
			if n := len(r.events(0, "fix.needs_you")); n != needs {
				t.Fatalf("fix.needs_you %+v: the old turn ended the new loop", r.events(0, "fix.needs_you"))
			}
			if a := r.reqs.attentions(t); len(a) != attentions {
				t.Fatalf("attention requests %+v, want only the first loop's %d", a, attentions)
			}
		})
	}
}

// A new loop whose last loop's turn record cannot be retired starts no
// fixer (beginLoop, the reviewer's P1-1 on T4a.2): the start is refused and
// tried again, back in line with its lease released, saying why once, and
// it starts once the record can go.
func TestALoopWhoseLastTurnCannotBeRetiredStartsNoFixer(t *testing.T) {
	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	if err := os.MkdirAll(filepath.Join(h.e.turnPath(w), "kept"), 0o700); err != nil { // a turn.json os.Remove cannot remove
		t.Fatal(err)
	}
	h.fixTick()
	h.fixTick()
	if got := h.work(w.ID); got.Phase != registry.PRWorkQueued || got.LeaseHolder != "" || len(h.rt.fixerStarts()) != 0 {
		t.Fatalf("phase %s, lease %q, %d fixers; want the start back in line, no lease, no fixer", got.Phase, got.LeaseHolder,
			len(h.rt.fixerStarts()))
	}
	if evs := h.eventsWith("fix.refused", "the last loop's turn record cannot be retired"); len(evs) != 1 {
		t.Fatalf("fix.refused %+v, want one naming the turn record", h.events(0, "fix.refused"))
	}
	if err := os.RemoveAll(h.e.turnPath(w)); err != nil {
		t.Fatal(err)
	}
	h.fixTick()
	if n := len(h.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers once the record could go, want 1", n)
	}
}

// Every way a fixer's run starts places magnum's review beside its report
// (the review of T4a.2, its P3-1; the reviewer's B2 on T4a.2b): the settle
// and the loop's end name each call by the threads file and the review file
// beside the run's report, so a turn that went on in its session after a
// pause, and a next cycle's prompt to the fixer it resumed, settle their
// calls as a loop's first turn does, the call named by its thread's link.
func TestAResumedTurnPlacesItsCalls(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(r *settleRig, w registry.PRWork, run string) string // the run whose report names the call
	}{
		{"a continue after a pause", func(r *settleRig, w registry.PRWork, run string) string {
			r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
			r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
			r.tick()
			r.rt.setPaused("claude", nil)
			r.tick()
			turn, _, _ := r.e.readTurn(r.work(w.ID))
			if turn.Run == run {
				r.t.Fatalf("no new run after the pause: %+v", turn)
			}
			return turn.Run
		}},
		{"a next cycle's resumed fixer", func(r *settleRig, w registry.PRWork, _ string) string {
			r.magnumThreads(headB, 2101) // magnum's threads file of its re-review of the push, which cycle 2 fixes
			r.toNextCycle(w, 1, headB)
			turn, _, _ := r.e.readTurn(r.work(w.ID))
			if turn.Cycle != 2 || turn.Run == "" || len(r.rt.fixerStarts()) != 1 {
				r.t.Fatalf("cycle 2's turn %+v (%d fresh starts), want the resumed fixer's run", turn, len(r.rt.fixerStarts()))
			}
			return turn.Run
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			next := tc.run(r, w, run)
			r.report(next, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
			r.rt.endFixer(next, store.RunEnded, "", false)
			r.fixTick()
			a := r.reqs.attentions(t)
			if len(a) != 1 || !strings.Contains(a[0].Why, "#discussion_r2101") {
				t.Fatalf("attention requests %+v, want the call named by its thread's link (report %s)", a, r.reportOf(next))
			}
		})
	}
}

// A pause that comes after the time-up line keeps the turn's grace (the
// review of T4a.2, its P3-2): the fixer was told to write its report now,
// then its kind paused for 2 hours; once the pause is over the turn goes on
// in its session with a prompt that asks for the report now, and its grace
// runs pipeline.TimeUpGrace from the resume, never from the time-up line
// before the pause: no fix.failed at the first ticks after the resume, and
// the turn fails only once the grace after the resume ran out.
func TestAPauseAfterTheTimeUpLineKeepsItsGrace(t *testing.T) {
	h, fixes := fixHarness(t)
	w, run := h.fixerAtWork(fixes, shopPR)
	h.clock.Add(time.Hour)
	h.tick()
	if tells := h.rt.fixer.tells; len(tells) != 1 || !strings.HasPrefix(tells[0], run+": Time is up") {
		t.Fatalf("time-up lines %q, want one", tells)
	}
	h.clock.Add(time.Minute)
	h.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	h.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	h.tick()
	for range 8 {
		h.clock.Add(15 * time.Minute)
		h.tick()
	}
	h.rt.setPaused("claude", nil)
	h.tick()
	resumed := h.clock.Now()
	h.tick()
	if evs := h.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("the turn failed at the first ticks after its resume: %+v", evs)
	}
	turn, ok, err := h.e.readTurn(h.work(w.ID))
	if err != nil || !ok || turn.Run == run || turn.State != turnRunning {
		t.Fatalf("the turn after its pause %+v (%v, %v), want a new run at work", turn, ok, err)
	}
	h.rt.mu.Lock()
	continues := slices.Clone(h.rt.fixer.continues)
	h.rt.mu.Unlock()
	if len(continues) != 1 || !strings.Contains(continues[0], "its time was up before it stopped") ||
		!strings.Contains(continues[0], "Write your report to "+turn.Report+" now") || !strings.Contains(continues[0], agents.ReportMarker(turn.Run)) {
		t.Fatalf("the continue prompts %q, want one that asks for the new run's report now", continues)
	}
	h.clock.Set(resumed.Add(pipeline.TimeUpGrace - time.Second))
	h.tick()
	if evs := h.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("the turn failed within its grace after the resume: %+v", evs)
	}
	h.clock.Set(resumed.Add(pipeline.TimeUpGrace))
	h.tick()
	if evs := h.eventsWith("fix.failed", "wrote no report in 5 minutes more"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want the turn failed once its grace after the resume ran out", h.events(0, "fix.failed"))
	}
}

// A paused turn goes on with the external file its first prompt named
// (carryExternal): the file is copied beside the report of the run after
// the pause, so the settle reads the decision it handed the fixer there,
// and a decision the fixer did not build goes back to you (decisionsLeft;
// the review of T4a.3a, its P3-9).
func TestAPausedTurnKeepsItsExternalFile(t *testing.T) {
	r := newSettleRig(t)
	root := thread(4322458360, "lib/sandbox.rb", 185, t0.Add(-3*time.Hour), []string{"rev-ann"}, "Should this keep stderr?")
	r.threads.set(7, root)
	w, _ := r.unpushedTurn("4322458360 lib/sandbox.rb:185: not fixed. Keep stderr, or drop it?")
	r.fixTick() // held: the call recorded
	r.clock.Add(time.Hour)
	r.threads.set(7, youSay(root, 4322458361, "Keep it, and fix the drop.", r.clock.Now()))
	r.clock.Add(time.Minute)
	if _, err := r.e.fixQueue(r.ctx, shopPR); err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	_, paused := r.turnOf(w.ID)
	if x := r.externalOf(w.ID); len(x.Threads) != 1 || !x.Threads[0].Decision {
		t.Fatalf("the turn's file %+v, want your decision handed", x.Threads)
	}
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.rt.endFixer(paused, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.fixTick()
	r.clock.Add(15 * time.Minute)
	r.rt.setPaused("claude", nil)
	r.fixTick()
	_, run := r.turnOf(w.ID)
	if run == paused {
		t.Fatalf("the turn did not go on after its pause (run %s)", run)
	}
	if x := r.externalOf(w.ID); len(x.Threads) != 1 || !x.Threads[0].Decision {
		t.Fatalf("the file beside the report after the pause %+v, want the one the first prompt named", x.Threads)
	}
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.clock.Add(2 * time.Minute)
	r.fixTick()
	if evs := r.eventsWith("fix.decisions", "the fixer built none of your decisions; 1 decision goes back to you"); len(evs) != 1 {
		t.Fatalf("fix.decisions %+v, want your decision the fixer did not build back to you", r.events(0, "fix.decisions"))
	}
	if l := r.loop(w.ID); len(l.NeedsYou) != 1 || !strings.HasPrefix(l.NeedsYou[0], "4322458360 ") {
		t.Fatalf("the loop keeps %q, want your decision back for you", l.NeedsYou)
	}
}

// A paused turn that goes on has the runtime mark the run its pause ended
// as continued (FixerContinue.Paused, the turn's run), at each of its
// pauses, so the readers of the factory's fix runs (`magnum stats` FIX
// CYCLES, the improvement loop's Fixer trial) count the turn once (F1 of
// T4a.3b's review). A mark that cannot be written holds the continue to the
// next tick, as a wait does, and never fails the turn. A turn stopped during
// its pause asks for no mark: its paused run is its cycle's, and a new
// loop's first cycle is another.
func TestAPausedTurnThatGoesOnMarksTheRunItsPauseEnded(t *testing.T) {
	pause := func(r *settleRig, run string) {
		r.t.Helper()
		r.pauseClaude()
		r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
		r.fixTick()
		r.clock.Add(15 * time.Minute)
	}
	marked := func(r *settleRig) []string {
		r.rt.mu.Lock()
		defer r.rt.mu.Unlock()
		return slices.Clone(r.rt.fixer.marked)
	}
	t.Run("a turn paused twice goes on", func(t *testing.T) {
		r := newSettleRig(t)
		w, first := r.fixerAtWork(r.fixes, shopPR)
		pause(r, first)
		cannot := &runtime.WaitError{Who: "agents store", What: "the run its pause ended (" + first + ") cannot be marked as continued (disk I/O error)"}
		r.rt.mu.Lock()
		r.rt.fixer.markErr = cannot
		r.rt.mu.Unlock()
		r.rt.setPaused("claude", nil)
		r.fixTick()
		r.fixTick()
		if turn := r.turnNow(w.ID); turn.State != turnPaused || turn.Run != first || len(marked(r)) != 0 {
			t.Fatalf("a continue whose mark did not land left the turn %s on run %s, marks %v; want it paused on %s", turn.State, turn.Run,
				marked(r), first)
		}
		if evs := r.events(0, "fix.failed"); len(evs) != 0 {
			t.Fatalf("a mark that did not land failed the turn: %+v", evs)
		}
		if evs := r.eventsWith("fix.waits", "the fixer's turn waits to go on: "+cannot.Error()); len(evs) != 1 {
			t.Fatalf("fix.waits %+v, want the held continue said once", r.events(0, "fix.waits"))
		}
		r.rt.mu.Lock()
		r.rt.fixer.markErr = nil
		r.rt.mu.Unlock()
		r.fixTick()
		_, second := r.turnOf(w.ID)
		if second == first || !slices.Equal(marked(r), []string{first}) {
			t.Fatalf("after its pause the turn is on run %s, marks %v; want a new run, %s marked", second, marked(r), first)
		}
		pause(r, second)
		r.rt.setPaused("claude", nil)
		r.fixTick()
		_, third := r.turnOf(w.ID)
		if third == second || !slices.Equal(marked(r), []string{first, second}) {
			t.Fatalf("after its second pause the turn is on run %s, marks %v; want a new run, %s and %s marked", third, marked(r), first,
				second)
		}
	})
	t.Run("a turn stopped during its pause", func(t *testing.T) {
		r := newSettleRig(t)
		_, first := r.fixerAtWork(r.fixes, shopPR)
		pause(r, first)
		if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("stop: %s %q", q.State, q.Result)
		}
		r.rt.setPaused("claude", nil)
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("fix: %s %q", q.State, q.Result)
		}
		r.fixTick()
		if n, m := len(r.rt.fixerStarts()), marked(r); n != 2 || len(m) != 0 {
			t.Fatalf("after the stop and a new fix: %d fixer starts, marks %v; want the new loop's start and no mark", n, m)
		}
	})
}
