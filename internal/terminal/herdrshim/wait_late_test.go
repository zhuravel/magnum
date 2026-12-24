package herdrshim_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// lateBackend is a fake whose Process and Read run hook first: a test moves
// the clock past a wait's end there, as a poll that ends after the wait's
// own deadline does.
type lateBackend struct {
	*terminaltest.Fake
	hook func()
}

func (b lateBackend) Process(ctx context.Context, id string) (terminal.Process, error) {
	b.hook()
	return b.Fake.Process(ctx, id)
}

func (b lateBackend) Read(ctx context.Context, id string, spec terminal.ReadSpec) (terminal.Screen, error) {
	b.hook()
	return b.Fake.Read(ctx, id, spec)
}

// A wait whose own bound ran out during a poll that failed is its timeout,
// whatever class the poll's error has: on 2026-12-09 herdr-core's dial at a
// wait's end failed with net's "i/o timeout" classed unavailable, and every
// quit whose agent stayed in its pane failed as an outage of herdr. An
// outage while the wait still has time stays the outage.
func TestAWaitThatRanOutDuringAFailedPollIsItsTimeout(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "claude", 4001, terminal.StatusIdle)
	unavailable := fmt.Errorf("hc terminal.get: dial unix hc.sock: i/o timeout: %w", terminal.ErrUnavailable)
	polls := 0
	late := lateBackend{Fake: r.fake, hook: func() {
		if polls++; polls == 3 {
			r.clock.advance(2 * time.Second) // the poll ends past the wait's end
			r.fake.Fail("Process", unavailable)
			r.fake.Fail("Read", unavailable)
		}
	}}
	shim := herdrshim.New(late, herdrshim.Options{Programs: programs, Clock: r.clock})
	if _, err := shim.WaitIdleShell(r.ctx, p[0], time.Second); !herdr.IsTimeout(err) || errors.Is(err, herdr.ErrUnavailable) ||
		!strings.Contains(err.Error(), "the wait for an idle shell ran out after 1s (foreground: claude)") {
		t.Fatalf("WaitIdleShell = %v, want its timeout naming claude, no outage", err)
	}
	r.fake.Fail("Process", nil)
	r.fake.Fail("Read", nil)
	polls = 0
	if _, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: time.Second}); !herdr.IsCode(err, herdr.CodeTimeout) {
		t.Fatalf("PaneWaitOutput = %v, want herdr's timeout code", err)
	}

	r.fake.Fail("Process", unavailable)
	if _, err := r.shim.WaitIdleShell(r.ctx, p[0], time.Minute); herdr.IsTimeout(err) || !errors.Is(err, herdr.ErrUnavailable) {
		t.Fatalf("WaitIdleShell in an outage = %v, want herdr unavailable", err)
	}
}

// A pane that went away in the poll that ended past a wait's bound is gone,
// never the wait's timeout: a quit reads a pane gone as its agent quit and
// parks the session, where a timeout went on to the hard quit, which then
// closed the session (EventParkForced) instead of parking it.
func TestAPaneGoneInAWaitsLastPollIsGoneNotItsTimeout(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "claude", 4001, terminal.StatusIdle)
	gone := fmt.Errorf("hc terminal.get: no terminal %s: %w", p[0], terminal.ErrGone)
	polls := 0
	late := lateBackend{Fake: r.fake, hook: func() {
		if polls++; polls == 3 {
			r.clock.advance(2 * time.Second) // the poll ends past the wait's end
			r.fake.Fail("Process", gone)
			r.fake.Fail("Read", gone)
		}
	}}
	shim := herdrshim.New(late, herdrshim.Options{Programs: programs, Clock: r.clock})
	if _, err := shim.WaitIdleShell(r.ctx, p[0], time.Second); herdr.IsTimeout(err) || !herdr.IsCode(err, herdr.CodePaneNotFound) {
		t.Fatalf("WaitIdleShell = %v, want the pane gone", err)
	}
	r.fake.Fail("Process", nil)
	r.fake.Fail("Read", nil)
	polls = 0
	if _, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: time.Second}); herdr.IsCode(err, herdr.CodeTimeout) ||
		!herdr.IsCode(err, herdr.CodePaneNotFound) {
		t.Fatalf("PaneWaitOutput = %v, want the pane gone", err)
	}
}
