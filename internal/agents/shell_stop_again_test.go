package agents

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// stopRows counts the PR's begin and failed events of a stop.
func (e *env) stopRows() (begin, failed int) {
	e.t.Helper()
	return len(e.eventsOf(EventShellStopBegin)), len(e.eventsOf(EventShellStopFailed))
}

// A later look at a run whose stop proved nothing (StopShellAgain: a round
// looks every half minute to five minutes for as long as it goes on) repeats
// no event of the stop: a child of the command that outlives SIGKILL wrote
// pr.shell_stop_begin and pr.shell_stop_failed again at every look, about 90
// warn rows in a judge's turn of 30 minutes. The look still signals what is
// the run's own, and the stop that works writes its one pr.shell_stopped.
func TestStopShellAgainRepeatsNoBeginAndNoFailedEvent(t *testing.T) {
	e := newEnv(t)
	e.shellWorkspace()
	run, pane := e.shellRun(store.RunSubmitted)
	w := e.world(pane)
	w.job(e.dbLockArgv(RoleCodexReview, shellCheckout, run.ID))
	w.set(isSandbox, false, false, true) // the sandbox's child outlives SIGTERM and SIGKILL

	if err := e.m.StopShell(e.ctx, run); err == nil {
		t.Fatal("StopShell = nil with a child that outlives SIGKILL")
	}
	if begin, failed := e.stopRows(); begin != 1 || failed != 1 {
		t.Fatalf("the run's own stop wrote %d begin and %d failed events, want one of each", begin, failed)
	}
	kills := func() int {
		n := 0
		for _, s := range e.signalsTo() {
			if s == fmt.Sprintf("%d:KILL", sandboxPID) {
				n++
			}
		}
		return n
	}
	before := kills()
	for look := 1; look <= 3; look++ {
		if err := e.m.StopShellAgain(e.ctx, run); err == nil || !w.alive(sandboxPID) {
			t.Fatalf("look %d: StopShellAgain = %v with the child alive %t, want a failure while it runs", look, err, w.alive(sandboxPID))
		}
	}
	if got := kills(); got != before+3 {
		t.Errorf("%d SIGKILL to the child after three looks, %d before them: want one more per look", got, before)
	}
	if begin, failed := e.stopRows(); begin != 1 || failed != 1 {
		t.Fatalf("after three looks: %d begin and %d failed events, want the run's own stop's one of each", begin, failed)
	}
	if !e.m.ShellLaunched(run.ID) {
		t.Fatal("the run counts as stopped while its child runs")
	}

	w.set(isSandbox, false, true, true) // the child ends on the next SIGKILL
	if err := e.m.StopShellAgain(e.ctx, run); err != nil {
		t.Fatalf("StopShellAgain once the child can be killed = %v", err)
	}
	if stopped := e.eventsOf(EventShellStopped); len(stopped) != 1 || eventData(t, stopped[0])["run"] != run.ID {
		t.Errorf("stopped events = %+v, want the one of the look that stopped the run", stopped)
	}
	if begin, failed := e.stopRows(); begin != 1 || failed != 1 {
		t.Errorf("after the stop: %d begin and %d failed events, want one of each still", begin, failed)
	}
	if e.m.ShellLaunched(run.ID) {
		t.Error("the run still counts as launched after its proven stop")
	}
}

// A look that is the first to signal a run's job still says so, once: the
// run's own stop wrote nothing when herdr could not say what its pane ran,
// and a signal with no event before it would leave no trace of what magnum
// did. A failure of another cause is said once too (the pane runs something
// that is not the run's now), and neither is said again.
func TestStopShellAgainSaysABeginAndACauseTheRunHasNotSaidYet(t *testing.T) {
	e := newEnv(t)
	e.shellWorkspace()
	run, pane := e.shellRun(store.RunSubmitted)
	w := e.world(pane)
	w.job(e.dbLockArgv(RoleCodexReview, shellCheckout, run.ID))
	w.set(isSandbox, false, false, true)

	for look := 1; look <= 2; look++ {
		if err := e.m.StopShellAgain(e.ctx, run); err == nil {
			t.Fatalf("look %d: StopShellAgain = nil with a child that outlives SIGKILL", look)
		}
		if begin, failed := e.stopRows(); begin != 1 || failed != 1 {
			t.Fatalf("after look %d: %d begin and %d failed events, want the first look's one of each", look, begin, failed)
		}
	}
	if f := e.eventsOf(EventShellStopFailed); eventData(t, f[0])["cause"] != stopSignal {
		t.Fatalf("the failed event = %+v, want the cause signal", f[0])
	}

	// The pane runs something else now: not the run's, so nothing is sent,
	// and the new cause is said once.
	e.setProcs(pane, otherJob(pane))
	sent := len(e.signalsTo())
	for look := 3; look <= 4; look++ {
		if err := e.m.StopShellAgain(e.ctx, run); !errors.Is(err, ErrNotOwn) {
			t.Fatalf("look %d: StopShellAgain = %v, want ErrNotOwn", look, err)
		}
	}
	if got := len(e.signalsTo()); got != sent {
		t.Errorf("signals = %v, want none to a pane that runs another command", e.signalsTo()[sent:])
	}
	failed := e.eventsOf(EventShellStopFailed)
	var causes []any
	for _, f := range failed {
		causes = append(causes, eventData(t, f)["cause"])
	}
	if !slices.Equal(causes, []any{stopSignal, stopNotOwn}) {
		t.Fatalf("failed events' causes = %v, want signal and not_own, each once", causes)
	}
	if begin, _ := e.stopRows(); begin != 1 {
		t.Errorf("%d begin events, want one", begin)
	}
}

// StopShell itself says every stop, as before: the factory's watchdog and a
// restart call it once per decision, and each of their stops is its own.
func TestStopShellStillSaysEveryStop(t *testing.T) {
	e := newEnv(t)
	e.shellWorkspace()
	run, pane := e.shellRun(store.RunSubmitted)
	w := e.world(pane)
	w.job(e.dbLockArgv(RoleCodexReview, shellCheckout, run.ID))
	w.set(isSandbox, false, false, true)
	for range 2 {
		if err := e.m.StopShell(e.ctx, run); err == nil {
			t.Fatal("StopShell = nil with a child that outlives SIGKILL")
		}
	}
	if begin, failed := e.stopRows(); begin != 2 || failed != 2 {
		t.Fatalf("two stops wrote %d begin and %d failed events, want two of each", begin, failed)
	}
}
