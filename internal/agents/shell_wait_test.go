package agents

import (
	"fmt"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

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
