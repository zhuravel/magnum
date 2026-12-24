package herdrshim_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// flakyBackend is a fake whose Process and Read ask fail first, with the
// count of the call among the two (from 1): an error it gives is the
// call's, and the fake is not asked.
type flakyBackend struct {
	*terminaltest.Fake
	mu    sync.Mutex
	calls int
	fail  func(n int) error
}

func (b *flakyBackend) failed() error {
	b.mu.Lock()
	b.calls++
	n := b.calls
	b.mu.Unlock()
	return b.fail(n)
}

func (b *flakyBackend) asked() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func (b *flakyBackend) Process(ctx context.Context, id string) (terminal.Process, error) {
	if err := b.failed(); err != nil {
		return terminal.Process{}, err
	}
	return b.Fake.Process(ctx, id)
}

func (b *flakyBackend) Read(ctx context.Context, id string, spec terminal.ReadSpec) (terminal.Screen, error) {
	if err := b.failed(); err != nil {
		return terminal.Screen{}, err
	}
	return b.Fake.Read(ctx, id, spec)
}

// The errors a read of a pane fails with while its server is slow or away,
// as herdr-core's adapter classes them, and a pane that is gone.
var (
	errReadTimedOut = fmt.Errorf("hc terminal.read: hello: no reply in 10s: %w", terminal.ErrTimeout)
	errReadNoServer = fmt.Errorf("hc terminal.get: dial unix hc.sock: connection refused: %w: %w", terminal.ErrNoServer, terminal.ErrUnavailable)
	errReadGone     = fmt.Errorf("hc terminal.get: no terminal: %w", terminal.ErrGone)
)

// flaky is r's shim over a backend whose reads fail as fail says.
func (r *rig) flaky(fail func(n int) error) (*herdrshim.Shim, *flakyBackend) {
	b := &flakyBackend{Fake: r.fake, fail: fail}
	return herdrshim.New(b, herdrshim.Options{Programs: programs, Clock: r.clock}), b
}

// firstFail fails the first n calls with err.
func firstFail(n int, err error) func(int) error {
	return func(i int) error {
		if i <= n {
			return err
		}
		return nil
	}
}

// A wait for a pane's output goes on after a read that failed while the
// pane's server was slow or away. On 2026-12-24 one read of a shell
// reviewer's pane timed out 12 minutes into its 40: the wait ended there,
// the run failed as timed out and the review lost that reviewer's findings,
// though the command ran on and the server answered again.
func TestAWaitForOutputGoesOnAfterARequestTimedOut(t *testing.T) {
	for name, cause := range map[string]error{"a request that timed out": errReadTimedOut, "a server that is away": errReadNoServer} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			_, p := r.open("talkable-1", 1)
			r.fake.Print(p[0], "reviewing\nMAGNUM_DONE_r-1 0\n$ ")
			shim, b := r.flaky(firstFail(3, cause))
			m, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "MAGNUM_DONE_r-1", Timeout: 40 * time.Minute})
			if err != nil || m.MatchedLine != "MAGNUM_DONE_r-1 0" {
				t.Fatalf("PaneWaitOutput = %+v, %v; want the marker's line after three failed reads", m, err)
			}
			if n := b.asked(); n != 4 {
				t.Fatalf("%d reads, want the three that failed and the one that answered", n)
			}
		})
	}
}

// A wait whose reads all fail gives up after ten minutes of them in a row,
// with an error that names those ten minutes and the last read's cause and
// keeps its class (an outage is no timeout of the command). Reads that
// answer in between start the count over, and a wait whose own bound is
// shorter ends at its bound, naming it.
func TestAWaitForOutputGivesUpAfterTenMinutesOfFailedReads(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	shim, _ := r.flaky(func(int) error { return errReadNoServer })
	start := r.clock.Now()
	_, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: 40 * time.Minute})
	if !errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err) {
		t.Fatalf("PaneWaitOutput = %v, want the outage its reads failed with, no timeout", err)
	}
	for _, want := range []string{"the wait for output", "10m0s of failed reads", "connection refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not say %q", err, want)
		}
	}
	if took := r.clock.Now().Sub(start); took < 10*time.Minute || took > 10*time.Minute+10*time.Second {
		t.Fatalf("the wait took %s, want the ten minutes", took)
	}

	// Nine minutes of failed reads, one that answers, nine more, and then
	// the marker: no row of them lasted ten minutes.
	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	start = r.clock.Now()
	answered := false
	shim, _ = r.flaky(func(int) error {
		switch since := r.clock.Now().Sub(start); {
		case since < 9*time.Minute:
			return errReadTimedOut
		case !answered:
			answered = true
			return nil
		case since < 18*time.Minute:
			return errReadTimedOut
		}
		r.fake.Print(p[0], "MAGNUM_DONE_r-1 0\n$ ")
		return nil
	})
	if m, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "MAGNUM_DONE_r-1", Timeout: 40 * time.Minute}); err != nil {
		t.Fatalf("PaneWaitOutput = %+v, %v; want the marker: a read answered between the two rows of failed ones", m, err)
	}

	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	shim, _ = r.flaky(func(int) error { return errReadNoServer })
	start = r.clock.Now()
	_, err = shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: time.Minute})
	if !errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err) || !strings.Contains(err.Error(), "ran out after 1m0s") {
		t.Fatalf("a wait of one minute = %v, want the outage, at the wait's own bound", err)
	}
	if took := r.clock.Now().Sub(start); took != time.Minute {
		t.Fatalf("the wait of one minute took %s", took)
	}
}

// A pane that is gone ends the wait at once, also after reads that failed:
// nothing prints there any more. So does the caller's cancel.
func TestAWaitForOutputStopsAtOnceWhenThePaneIsGone(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	shim, b := r.flaky(func(n int) error {
		if n <= 2 {
			return errReadTimedOut
		}
		return errReadGone
	})
	_, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: 40 * time.Minute})
	if !herdr.IsCode(err, herdr.CodePaneNotFound) || herdr.IsTimeout(err) {
		t.Fatalf("PaneWaitOutput = %v, want the pane gone", err)
	}
	if n, slept := b.asked(), len(r.clock.sleeps()); n != 3 || slept != 2 {
		t.Fatalf("%d reads and %d sleeps, want the wait over at the third read", n, slept)
	}

	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	shim, _ = r.flaky(func(int) error { return errReadTimedOut })
	ctx, cancel := context.WithCancel(r.ctx)
	r.clock.onSleep = func(n int) {
		if n == 3 {
			cancel()
		}
	}
	_, err = shim.PaneWaitOutput(ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: 40 * time.Minute})
	if !errors.Is(err, context.Canceled) || herdr.IsTimeout(err) {
		t.Fatalf("the caller's cancel = %v, want context.Canceled", err)
	}
	if slept := len(r.clock.sleeps()); slept != 3 {
		t.Fatalf("%d sleeps, want the wait over at the cancel", slept)
	}
}

// A wait for an idle shell goes on after a read of the pane's process that
// failed, as a wait for output does.
func TestAWaitForAnIdleShellGoesOnAfterARequestTimedOut(t *testing.T) {
	for name, cause := range map[string]error{"a request that timed out": errReadTimedOut, "a server that is away": errReadNoServer} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			_, p := r.open("talkable-1", 1)
			shim, b := r.flaky(firstFail(3, cause))
			pi, err := shim.WaitIdleShell(r.ctx, p[0], time.Minute)
			if err != nil || !herdr.IdleShell(pi) {
				t.Fatalf("WaitIdleShell = %+v, %v; want the idle shell after three failed reads", pi, err)
			}
			if n := b.asked(); n != 4 {
				t.Fatalf("%d reads, want the three that failed and the one that answered", n)
			}
		})
	}
}

// A wait for an idle shell whose reads all fail gives up after ten minutes
// of them, naming the ten minutes and the last cause, in that cause's class;
// one whose own bound is shorter ends there with the same class, so a caller
// that reads a timeout as a busy pane (a new pane, a hard quit) never reads
// an outage as one.
func TestAWaitForAnIdleShellGivesUpAfterTenMinutesOfFailedReads(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "codex", 4001, terminal.StatusWorking)
	shim, _ := r.flaky(func(int) error { return errReadNoServer })
	start := r.clock.Now()
	_, err := shim.WaitIdleShell(r.ctx, p[0], 30*time.Minute)
	if !errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err) {
		t.Fatalf("WaitIdleShell = %v, want the outage its reads failed with, no timeout", err)
	}
	for _, want := range []string{"the wait for an idle shell", "10m0s of failed reads", "connection refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not say %q", err, want)
		}
	}
	if took := r.clock.Now().Sub(start); took < 10*time.Minute || took > 10*time.Minute+10*time.Second {
		t.Fatalf("the wait took %s, want the ten minutes", took)
	}

	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	shim, _ = r.flaky(func(int) error { return errReadNoServer })
	start = r.clock.Now()
	_, err = shim.WaitIdleShell(r.ctx, p[0], 10*time.Second)
	if !errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err) || !strings.Contains(err.Error(), "ran out after 10s") {
		t.Fatalf("a wait of ten seconds = %v, want the outage, at the wait's own bound", err)
	}
	if took := r.clock.Now().Sub(start); took != 10*time.Second {
		t.Fatalf("the wait of ten seconds took %s", took)
	}
}

// A pane that is gone ends the wait for its shell at once, also after reads
// that failed (a quit reads it as its agent quit), and so does the caller's
// cancel.
func TestAWaitForAnIdleShellStopsAtOnceWhenThePaneIsGone(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	shim, b := r.flaky(func(n int) error {
		if n <= 2 {
			return errReadTimedOut
		}
		return errReadGone
	})
	_, err := shim.WaitIdleShell(r.ctx, p[0], time.Minute)
	if !herdr.IsCode(err, herdr.CodePaneNotFound) || herdr.IsTimeout(err) {
		t.Fatalf("WaitIdleShell = %v, want the pane gone", err)
	}
	if n, slept := b.asked(), len(r.clock.sleeps()); n != 3 || slept != 2 {
		t.Fatalf("%d reads and %d sleeps, want the wait over at the third read", n, slept)
	}

	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	shim, _ = r.flaky(func(int) error { return errReadTimedOut })
	ctx, cancel := context.WithCancel(r.ctx)
	r.clock.onSleep = func(n int) {
		if n == 3 {
			cancel()
		}
	}
	_, err = shim.WaitIdleShell(ctx, p[0], time.Minute)
	if !errors.Is(err, context.Canceled) || herdr.IsTimeout(err) {
		t.Fatalf("the caller's cancel = %v, want context.Canceled", err)
	}
	if slept := len(r.clock.sleeps()); slept != 3 {
		t.Fatalf("%d sleeps, want the wait over at the cancel", slept)
	}
}

// A wait for an idle shell that ran out says so: it names the wait, its
// bound and the foreground. Its error ended in "herdr request timed out",
// herdr.ErrTimeout's words, which read as a request herdr was slow to answer
// when every request had been answered. It still is herdr's timeout to
// errors.Is and herdr.IsTimeout.
func TestAnIdleShellWaitThatRanOutNamesTheWaitAndItsBound(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "codex", 4001, terminal.StatusWorking)
	_, err := r.shim.WaitIdleShell(r.ctx, p[0], 10*time.Second)
	if !herdr.IsTimeout(err) || !errors.Is(err, herdr.ErrTimeout) {
		t.Fatalf("WaitIdleShell = %v, want herdr's timeout", err)
	}
	if want := "herdr pane " + p[0] + ": the wait for an idle shell ran out after 10s (foreground: codex)"; err.Error() != want {
		t.Fatalf("the error is %q, want %q", err, want)
	}
}
