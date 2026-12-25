package factory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const (
	identityDownText = "identity fixer-app: its GitHub env cannot be made now"
	paneDownText     = "it does not answer, so the fixer cannot be resumed"
)

// outages are the outages that hold a fixer's turn, by the wait's Who, with
// the words every try's cause has.
var outages = map[string]string{runtime.WaitIdentity: identityDownText, runtime.WaitPaneServer: paneDownText}

// turnsWait makes the fake fixer's next turns wait for who, each try with
// other words after what (a socket's port changes in them); lift ends it.
func (r *settleRig) turnsWait(who, what string) (lift func()) {
	tries := 0
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	r.rt.fixer.mayStart = func() (string, string, bool) {
		tries++
		return who, fmt.Sprintf("%s: read tcp 192.0.2.1:%d: timed out", what, 50000+tries), false
	}
	return func() {
		r.rt.mu.Lock()
		defer r.rt.mu.Unlock()
		r.rt.fixer.mayStart = nil
	}
}

// pushDue is a loop whose local round ended clean while who holds its push
// turn, which is due.
func pushDue(t *testing.T, who, what string) (r *localFixRig, w registry.PRWork, lift func()) {
	t.Helper()
	storetest.Parallel(t)
	r = newLocalFixRig(t, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	lift = r.turnsWait(who, what)
	r.heldTurn(run, headB)
	return r, w, lift
}

// waits lets d pass and runs a tick.
func (r *localFixRig) waits(d time.Duration) {
	r.t.Helper()
	r.clock.Add(d)
	r.fixTick()
}

// The token request that fails when the fixer's next turn is due costs the
// loop a tick, not its work: the wait is said once, and the next tick sends
// the turn.
func TestALoopWaitsOutTheOutageOfItsFixersIdentity(t *testing.T) {
	r, w, up := pushDue(t, runtime.WaitIdentity, identityDownText)
	r.waits(time.Minute)
	if got := r.work(w.ID); !registry.PRWorkBusy(got.Phase) || len(r.events(0, "fix.failed")) != 0 {
		t.Fatalf("the loop is %s, failed %+v; want it at work", got.Phase, r.events(0, "fix.failed"))
	}
	if evs := r.eventsWith("fix.waits", identityDownText); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the wait said once, whatever the cause's words", evs)
	}
	up()
	r.waits(time.Minute)
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "push once with `") {
		t.Fatalf("the fixer's later turns %q, want its push turn", conts)
	}
	if evs := r.eventsWith("alert", identityDownText); len(evs) != 0 {
		t.Fatalf("a short outage alerted: %+v", evs)
	}
}

// An outage of 30 minutes, of the fixer's identity or of the pane server,
// alerts once, naming its cause, across a drain and a restart too; the turn still goes
// out when the outage ends, and nothing waits on you then.
func TestALongOutageOfAFixersTurnAlertsOnce(t *testing.T) {
	for who, what := range outages {
		t.Run(who, func(t *testing.T) {
			r, w, lift := pushDue(t, who, what)
			r.waits(29 * time.Minute)
			if evs := r.eventsWith("alert", what); len(evs) != 0 {
				t.Fatalf("alerts before 30 minutes: %+v", evs)
			}
			r.waits(2 * time.Minute)
			r.waits(40 * time.Minute)
			r.turnsWait(holdRestart, "the factory drains for an install")
			r.waits(time.Minute)
			r.turnsWait(who, what)
			r.restart()
			r.waits(40 * time.Minute)
			evs := r.eventsWith("alert", what)
			if len(evs) != 1 {
				t.Fatalf("alerts of the outage %+v, want one", evs)
			}
			for _, want := range []string{"example/shop#7 needs you: ", "waited 31m", who, "timed out", "`magnum fix --stop example/shop#7`"} {
				if !strings.Contains(evs[0].Text, want) {
					t.Errorf("the alert %q lacks %q", evs[0].Text, want)
				}
			}
			a, ok := readFixAlert(evs[0].Text)
			if !ok || a.news() || a.line() != "example/shop#7 outage" || !r.e.fixAlertStandsOn(r.ctx, a, evs[0], r.work(w.ID)) {
				t.Errorf("the alert reads %+v (%v), want a wait on you that stands", a, ok)
			}
			lift()
			r.waits(time.Minute)
			if conts := r.continues(); len(conts) != 1 {
				t.Fatalf("the fixer's later turns %q, want its push turn", conts)
			}
			if r.e.fixAlertStandsOn(r.ctx, a, evs[0], r.work(w.ID)) {
				t.Error("the alert still stands once the turn went out")
			}
		})
	}
}

// A wait that has a hold or a bound of its own (a drain, the Mac's memory,
// a pause, a daemon that stops) never alerts as an outage.
func TestAHeldFixersTurnNeverAlertsAsAnOutage(t *testing.T) {
	for _, who := range []string{holdRestart, HoldMemory, HoldPause, waitUsage, "daemon"} {
		t.Run(who, func(t *testing.T) {
			r, w, _ := pushDue(t, who, "it is held")
			for range 3 {
				r.waits(40 * time.Minute)
			}
			if evs := r.eventsWith("alert", "it is held"); len(evs) != 0 || r.loop(w.ID).Outage != nil {
				t.Fatalf("alerts of a hold %+v, outage %+v; want none", evs, r.loop(w.ID).Outage)
			}
		})
	}
}

// Another wait between two outages ends the first: the next one counts anew.
func TestTheNextOutageOfTheFixersIdentityCountsAnew(t *testing.T) {
	r, _, _ := pushDue(t, runtime.WaitIdentity, identityDownText)
	r.waits(20 * time.Minute)
	r.turnsWait(HoldMemory, "the Mac's memory is critical")
	r.waits(20 * time.Minute)
	r.turnsWait(runtime.WaitIdentity, identityDownText)
	r.waits(time.Minute)
	r.waits(20 * time.Minute)
	if evs := r.eventsWith("alert", identityDownText); len(evs) != 0 {
		t.Fatalf("alerts 20 minutes into the second outage: %+v", evs)
	}
	r.waits(11 * time.Minute)
	if evs := r.eventsWith("alert", identityDownText); len(evs) != 1 {
		t.Fatalf("alerts 31 minutes into the second outage: %+v, want one", evs)
	}
}

// A next cycle's fixer is brought back before its prompt, and each tick
// refreshes its token first: while both fail, each says so once.
func TestACyclesPromptWaitsOutTheOutageOfItsIdentity(t *testing.T) {
	storetest.Parallel(t)
	down := errors.New("connection timed out")
	r := newSettleRig(t, func(d *Deps) {
		d.RefreshIdentity = func(context.Context, string) error { return down }
	})
	r.rt.fixer.promptErr = &runtime.WaitError{Who: runtime.WaitIdentity, What: identityDownText + ": connection timed out"}
	w := r.loopAtCycle2(3)
	for range 4 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	if got := r.work(w.ID); !registry.PRWorkBusy(got.Phase) {
		t.Fatalf("the loop is %s, want it at work", got.Phase)
	}
	if evs := r.eventsWith("fix.waits", identityDownText); len(evs) != 1 {
		t.Fatalf("fix.waits of the prompt %+v, want one", evs)
	}
	if evs := r.eventsWith("fix.waits", "could not be refreshed"); len(evs) > 1 {
		t.Fatalf("fix.waits of the refresh %+v, want one at most", evs)
	}
	r.rt.mu.Lock()
	r.rt.fixer.promptErr = nil
	r.rt.mu.Unlock()
	r.clock.Add(time.Minute)
	r.fixTick()
	if n := len(r.rt.fixerTurns()); n != 2 {
		t.Fatalf("%d turns, want cycle 2's prompt out", n)
	}
}

// A next turn that fails (GitHub refused the credential) ends the loop in
// its own tick, held for you, with the cause: its work's phase moved to
// fixing just before, and the end is compared against that one.
func TestALoopWhoseFixersCredentialIsRefusedEndsWithTheCause(t *testing.T) {
	storetest.Parallel(t)
	r := newLocalFixRig(t, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.mu.Lock()
	r.rt.fixer.markErr = errors.New("identity fixer-app does not resolve: 401 Bad credentials")
	r.rt.mu.Unlock()
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, "ended", "", false)
	for range 6 { // the tick that fails the turn is the one that ends the loop
		r.tick()
		r.e.waitBackground()
		if tr := r.turnNow(w.ID); tr.State == turnSettled {
			break
		}
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || len(r.eventsWith("fix.failed", "401 Bad credentials")) != 1 {
		t.Fatalf("the loop is %s, failed %+v; want it held with the cause", got.Phase, r.events(0, "fix.failed"))
	}
}
