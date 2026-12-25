package factory

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const heldMoveText = "could not be parked yet"

// heldMoveRig is a carry rig whose cycle's carry made its merge, and whose
// move the fixer holds: it reloads the project config and has a text in its
// composer. The first try to move is made.
func heldMoveRig(t *testing.T) (*carryRig, registry.PRWork) {
	t.Helper()
	r := newCarryRig(t, cleanRound)
	r.git.set(func(g *fakeMergeGit) { g.merged = []string{carryMerge} })
	r.moveFails(heldByComposer())
	w, run := r.start()
	r.setPRHead(theirHead, nil)
	r.heldTurn(run, headB)
	return r, w
}

// heldByComposer is the answer of a move whose fixer cannot be parked.
func heldByComposer() error {
	return fmt.Errorf("move pr-7 for example/shop#7 to 6d6d6d6: %w: its fixer reloads the checkout's project config while it runs and %s (%w)",
		ErrPaneInCopy, heldMoveText, fmt.Errorf("fixer has a text in its composer: %w", agents.ErrBusy))
}

// moveFails makes the fake copies' moves answer err (nil: they go).
func (r *carryRig) moveFails(err error) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	r.copies.fix.moveErr = err
}

// waits lets d pass and runs two ticks: a try of the carry's job, and the
// tick that takes its end.
func (r *carryRig) waits(d time.Duration) {
	r.t.Helper()
	r.clock.Add(d)
	for range 2 {
		r.fixTick()
		r.e.waitBackground()
	}
}

// heldMoveAlerts are the alerts of a held move.
func (r *carryRig) heldMoveAlerts() []registry.Event {
	r.t.Helper()
	return r.eventsWith("alert", heldMoveText)
}

// A move that the fixer's pane holds alerts once after 30 minutes, with
// what holds it and what to do, and goes on waiting; once the fixer can be
// parked the cycle goes on, and nothing waits on you.
func TestAHeldMoveAlertsOnceAfterThirtyMinutes(t *testing.T) {
	storetest.Parallel(t)
	r, w := heldMoveRig(t)
	r.waits(29 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 0 {
		t.Fatalf("alerts before 30 minutes: %+v", evs)
	}
	r.waits(2 * time.Minute)
	for range 3 {
		r.waits(40 * time.Minute)
	}
	evs := r.heldMoveAlerts()
	if len(evs) != 1 {
		t.Fatalf("alerts of the held move %+v, want one", evs)
	}
	for _, want := range []string{"example/shop#7 needs you: ", "waited 31m", "clear a text left in its prompt", "`magnum fix --stop example/shop#7`"} {
		if !strings.Contains(evs[0].Text, want) {
			t.Errorf("the alert %q lacks %q", evs[0].Text, want)
		}
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 || r.work(w.ID).Phase == registry.PRWorkHeld {
		t.Fatalf("the wait ended the cycle: %s, %+v", r.work(w.ID).Phase, evs)
	}
	a, ok := readFixAlert(evs[0].Text)
	if !ok || a.news() || a.line() != "example/shop#7 fix held up" || !r.e.fixAlertStandsOn(r.ctx, a, evs[0], r.work(w.ID)) {
		t.Errorf("the alert reads %+v (%v) as %q, want a wait on you that stands", a, ok, a.line())
	}
	r.moveFails(nil)
	r.waits(time.Minute)
	if tr := r.turn(w); tr.Local.Carried != carryMerge {
		t.Fatalf("local %+v, want the carry ended at the merge", tr.Local)
	}
	if r.e.fixAlertStandsOn(r.ctx, a, evs[0], r.work(w.ID)) {
		t.Error("the alert still stands once the move went")
	}
}

// A move that goes after 20 minutes never alerts, however long the cycle
// goes on.
func TestAMoveHeldForTwentyMinutesNeverAlerts(t *testing.T) {
	storetest.Parallel(t)
	r, w := heldMoveRig(t)
	r.waits(20 * time.Minute)
	r.moveFails(nil)
	r.waits(time.Minute)
	r.waits(30 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 0 || r.turn(w).Local.Carried != carryMerge {
		t.Fatalf("alerts %+v, local %+v; want none and the carry ended", evs, r.turn(w).Local)
	}
}

// The wait's first moment is in the carry's record: a restart counts on
// from it, and one after the alert says nothing again.
func TestAHeldMovesWaitSurvivesARestart(t *testing.T) {
	storetest.Parallel(t)
	r, _ := heldMoveRig(t)
	r.waits(20 * time.Minute)
	r.restart()
	r.waits(11 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 1 {
		t.Fatalf("alerts 31 minutes after the first try, with a restart between: %+v, want one", evs)
	}
	r.restart()
	r.waits(40 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 1 {
		t.Fatalf("alerts after a second restart: %+v, want the one", evs)
	}
}

// A wait that ended (the move was tried and failed for another reason) and
// starts again counts anew, and alerts again.
func TestAHeldMovesNextWaitCountsAnew(t *testing.T) {
	storetest.Parallel(t)
	r, _ := heldMoveRig(t)
	r.waits(31 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 1 {
		t.Fatalf("alerts of the first wait: %+v, want one", evs)
	}
	r.moveFails(errors.New("reset_db: exit status 1"))
	r.waits(time.Minute)
	r.moveFails(heldByComposer())
	r.waits(5 * time.Minute)
	r.waits(25 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 1 {
		t.Fatalf("alerts 25 minutes into the second wait: %+v, want the first's alone", evs)
	}
	r.waits(10 * time.Minute)
	if evs := r.heldMoveAlerts(); len(evs) != 2 {
		t.Fatalf("alerts 35 minutes into the second wait: %+v, want one for each wait", evs)
	}
}
