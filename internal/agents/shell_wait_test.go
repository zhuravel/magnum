package agents

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// errPaneReadTimedOut is a read of a pane that herdr-core's server did not
// answer in time.
var errPaneReadTimedOut = fmt.Errorf("hc terminal.read: hello: no reply in 10s: %w", terminal.ErrTimeout)

// The case of 2026-12-24: a shell reviewer's command ran for its role's 40
// minutes at most, and 12 minutes in, one read of its pane timed out while
// the pane's server was slow. The wait for the done marker ended at that
// read, RunShell said the command timed out, and the review lost the
// reviewer's findings. The wait goes on: the command ends at minute 25 and
// RunShell returns its status.
func TestAShellRunGoesOnAfterOnePaneReadTimedOut(t *testing.T) {
	e, b := newShimEnv(t)
	role := e.spec(RoleCodexReview)
	pane := e.workspace().Panes[RoleCodexReview]
	marker := DoneMarker("r-1")
	start := e.clock.Now()
	timedOut, done := 0, false
	b.onRead = func(string) {
		b.Fail("Read", nil)
		switch since := e.clock.Now().Sub(start); {
		case since >= 12*time.Minute && timedOut == 0:
			timedOut++
			b.Fail("Read", fmt.Errorf("hc terminal.read: hello: no reply in 10s: %w", terminal.ErrTimeout))
		case since >= 25*time.Minute && !done:
			done = true
			b.Print(pane, "codex review: done\n"+marker+" 0")
		}
	}
	status, err := e.m.RunShell(e.ctx, e.pr, role, pane, "codex review", marker, 40*time.Minute)
	if err != nil || status != 0 {
		t.Fatalf("RunShell = %d, %v; want the command's status 0 once it ended", status, err)
	}
	if took := e.clock.Now().Sub(start); timedOut != 1 || took < 25*time.Minute || took >= 26*time.Minute {
		t.Fatalf("%d reads timed out and the run took %s, want one and the command's 25 minutes", timedOut, took)
	}
}

// A shell run whose pane's reads keep timing out fails after ten minutes of
// them, and not as a timeout of its command: the round ends a role whose
// RunShell is agents.ErrTimeout as timed out (pipeline's runReviewer), and
// nothing here says that the command ran too long. A read that timed out is
// herdr's timeout itself, and the wait's error wrapped it, so the role still
// "timed out" (the review of 2026-12-24).
func TestAShellRunWhosePaneReadsKeepTimingOutIsNoTimeoutOfItsCommand(t *testing.T) {
	e, b := newShimEnv(t)
	role := e.spec(RoleCodexReview)
	pane := e.workspace().Panes[RoleCodexReview]
	marker := DoneMarker("r-1")
	start := e.clock.Now()
	b.onRead = func(string) {
		b.Fail("Read", nil)
		if e.clock.Now().Sub(start) >= 12*time.Minute {
			b.Fail("Read", errPaneReadTimedOut)
		}
	}
	_, err := e.m.RunShell(e.ctx, e.pr, role, pane, "codex review", marker, 40*time.Minute)
	if err == nil || errors.Is(err, ErrTimeout) || errors.Is(err, ErrBusy) {
		t.Fatalf("RunShell = %v, want a failure that is no timeout and no busy pane", err)
	}
	for _, want := range []string{"the wait for output gave up after 10m0s of failed reads", "no reply in 10s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not say %q", err, want)
		}
	}
	if took := e.clock.Now().Sub(start); took < 22*time.Minute || took >= 23*time.Minute {
		t.Fatalf("the run took %s, want the 12 minutes and the 10 of failed reads", took)
	}
}

// A shell run into a pane whose process cannot be read (two reads in a row
// time out) types nothing and moves nowhere: RunShell reads a wait's timeout
// as a pane something else keeps busy and moves the role to a new pane, and
// an outage is no busy pane. The run fails with the outage, after the two
// reads, not after the wait's minute.
func TestAShellRunIntoAPaneThatCannotBeReadMovesTheRoleNowhere(t *testing.T) {
	e, b := newShimEnv(t)
	role := e.spec(RoleCodexReview)
	pane := e.workspace().Panes[RoleCodexReview]
	b.mu.Lock()
	b.processErr = func(p string) error {
		if p == pane {
			return errPaneReadTimedOut
		}
		return nil
	}
	b.mu.Unlock()
	calls := len(b.Calls())
	start := e.clock.Now()
	_, err := e.m.RunShell(e.ctx, e.pr, role, pane, "codex review", DoneMarker("r-1"), 40*time.Minute)
	if err == nil || errors.Is(err, ErrBusy) || errors.Is(err, ErrTimeout) {
		t.Fatalf("RunShell = %v, want a failure that is no busy pane and no timeout", err)
	}
	if !strings.Contains(err.Error(), "the wait for an idle shell gave up after 2 failed reads") {
		t.Errorf("the error %q does not name the wait and its two failed reads", err)
	}
	made := b.Calls()[calls:]
	if slices.ContainsFunc(made, func(c terminaltest.Call) bool {
		return c.Method == "Split" || c.Method == "Run" || c.Method == "Keys" || c.Method == "ClosePane"
	}) {
		t.Errorf("calls %v, want only reads: no new pane, no line, no key", backendCalls(b, calls))
	}
	if took := e.clock.Now().Sub(start); took > 5*time.Second {
		t.Errorf("the run took %s, want the two reads 2 seconds apart, not the wait's minute", took)
	}
}
