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
	for name, cause := range readCauses {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			_, p := r.open("talkable-1", 1)
			r.fake.Print(p[0], "reviewing\nMAGNUM_DONE_r-1 0\n$ ")
			shim, b := r.flaky(firstFail(3, cause.err))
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

// readCauses are the two ways a read of a pane fails while its server is slow
// or away, with words of each that a wait's error must keep.
var readCauses = map[string]struct {
	err   error
	words string
}{
	"a request that timed out": {errReadTimedOut, "no reply in 10s"},
	"a server that is away":    {errReadNoServer, "connection refused"},
}

// noTimeout fails the test unless err, a wait's error after reads that
// failed, is an unreachable pane server to its callers and no timeout: they
// read a timeout as a busy pane (a hard quit, a new pane, ErrBusy, a role
// that "timed out"), and no read said that the pane was busy. A read that
// timed out is herdr.ErrTimeout itself, so wrapping it kept the wait a
// timeout (the review of 2026-12-24).
func noTimeout(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err) || errors.Is(err, herdr.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%s = %v (a timeout: %v, unavailable: %v); want an unreachable pane server, no timeout",
			what, err, herdr.IsTimeout(err), errors.Is(err, herdr.ErrUnavailable))
	}
}

// A wait for output whose reads all fail gives up after ten minutes of them
// in a row, with an error that names those ten minutes and the last read's
// cause. It is an unreachable pane server to its callers whatever the reads
// failed with, never a timeout: the role does not end as timed out. Reads
// that answer in between start the count over, and a wait whose own bound is
// shorter ends at its bound, naming it, in the same class.
func TestAWaitForOutputGivesUpAfterTenMinutesOfFailedReads(t *testing.T) {
	for name, cause := range readCauses {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			_, p := r.open("talkable-1", 1)
			shim, _ := r.flaky(func(int) error { return cause.err })
			start := r.clock.Now()
			_, err := shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: 40 * time.Minute})
			noTimeout(t, "PaneWaitOutput", err)
			for _, want := range []string{"the wait for output", "10m0s of failed reads", cause.words} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error %q does not say %q", err, want)
				}
			}
			if took := r.clock.Now().Sub(start); took < 10*time.Minute || took > 10*time.Minute+10*time.Second {
				t.Fatalf("the wait took %s, want the ten minutes", took)
			}

			// A wait of 15 seconds (the bypass of a wrapper) ends at its bound.
			r = newRig(t)
			_, p = r.open("talkable-1", 1)
			shim, _ = r.flaky(func(int) error { return cause.err })
			start = r.clock.Now()
			_, err = shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: 15 * time.Second})
			noTimeout(t, "a wait of 15 seconds", err)
			if !strings.Contains(err.Error(), "ran out after 15s") || !strings.Contains(err.Error(), cause.words) {
				t.Fatalf("a wait of 15 seconds = %v, want its bound and the last read's cause named", err)
			}
			if took := r.clock.Now().Sub(start); took != 15*time.Second {
				t.Fatalf("the wait of 15 seconds took %s", took)
			}
		})
	}

	// Nine minutes of failed reads, one that answers, nine more, and then
	// the marker: no row of them lasted ten minutes.
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	start := r.clock.Now()
	answered := false
	shim, _ := r.flaky(func(int) error {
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

// A wait for an idle shell goes on after one read of the pane's process that
// failed, as a wait for output does: one slow answer of the pane's server is
// no reason to fail a start, a quit or a stop.
func TestAWaitForAnIdleShellGoesOnAfterARequestTimedOut(t *testing.T) {
	for name, cause := range readCauses {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			_, p := r.open("talkable-1", 1)
			shim, b := r.flaky(firstFail(1, cause.err))
			pi, err := shim.WaitIdleShell(r.ctx, p[0], time.Minute)
			if err != nil || !herdr.IdleShell(pi) {
				t.Fatalf("WaitIdleShell = %+v, %v; want the idle shell after one failed read", pi, err)
			}
			if n := b.asked(); n != 2 {
				t.Fatalf("%d reads, want the one that failed and the one that answered", n)
			}

			// A read that answers ends the row: failed, busy, failed, idle.
			r = newRig(t)
			_, p = r.open("talkable-1", 1)
			r.runs(p[0], "codex", 4001, terminal.StatusWorking)
			shim, b = r.flaky(func(n int) error {
				switch n {
				case 1, 3:
					return cause.err
				case 4:
					r.fake.SetForeground(p[0]) // the program ended: the shell alone
				}
				return nil
			})
			if pi, err := shim.WaitIdleShell(r.ctx, p[0], time.Minute); err != nil || !herdr.IdleShell(pi) {
				t.Fatalf("WaitIdleShell = %+v, %v; want the idle shell: no two reads in a row failed", pi, err)
			}
			if n := b.asked(); n != 4 {
				t.Fatalf("%d reads, want four", n)
			}
		})
	}
}

// A wait for an idle shell gives up at the second read in a row that fails:
// one blip is survived, an outage is not waited out. Its callers' bounds are
// a minute at most and some run on a daemon's loop (an agent's start), where
// a wait of its whole bound per call stalls every task. The error names the
// two reads and the last one's cause and is an unreachable pane server,
// never a timeout: a caller that reads a timeout as a busy pane (a new pane,
// a hard quit, ErrBusy) never reads an outage as one.
func TestAWaitForAnIdleShellGivesUpAfterTwoFailedReads(t *testing.T) {
	for name, cause := range readCauses {
		t.Run(name, func(t *testing.T) {
			for _, bound := range []time.Duration{10 * time.Second, time.Minute, 30 * time.Minute} {
				r := newRig(t)
				_, p := r.open("talkable-1", 1)
				r.runs(p[0], "codex", 4001, terminal.StatusWorking)
				shim, b := r.flaky(func(int) error { return cause.err })
				start := r.clock.Now()
				_, err := shim.WaitIdleShell(r.ctx, p[0], bound)
				noTimeout(t, "WaitIdleShell of "+bound.String(), err)
				for _, want := range []string{"the wait for an idle shell", "2 failed reads", cause.words} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the error %q does not say %q", err, want)
					}
				}
				if n, took := b.asked(), r.clock.Now().Sub(start); n != 2 || took != 2*time.Second {
					t.Fatalf("a wait of %s: %d reads in %s, want two reads, 2 seconds apart", bound, n, took)
				}
			}
		})
	}
}

// A wait whose bound ran out with no read answered is no timeout either: its
// one read hung until the bound (a quit's 10 seconds against a server whose
// requests time out after 10), so nothing says that the pane is busy. A wait
// whose reads answered and whose last one failed past the bound stays its
// timeout (TestAWaitThatRanOutDuringAFailedPollIsItsTimeout).
func TestAWaitWhoseOnlyReadFailedAtItsBoundIsNoTimeout(t *testing.T) {
	late := func(r *rig) func(int) error {
		return func(int) error {
			r.clock.advance(10 * time.Second) // the read ends at the wait's end
			return errReadTimedOut
		}
	}
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "codex", 4001, terminal.StatusWorking)
	shim, b := r.flaky(late(r))
	_, err := shim.WaitIdleShell(r.ctx, p[0], 10*time.Second)
	noTimeout(t, "WaitIdleShell", err)
	if n := b.asked(); n != 1 || !strings.Contains(err.Error(), "the wait for an idle shell ran out after 10s") || !strings.Contains(err.Error(), "no reply in 10s") {
		t.Fatalf("WaitIdleShell = %v after %d reads, want its bound and the read's cause named after the one read", err, n)
	}

	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	shim, b = r.flaky(late(r))
	_, err = shim.PaneWaitOutput(r.ctx, p[0], herdr.WaitOutputOptions{Match: "never", Timeout: 10 * time.Second})
	noTimeout(t, "PaneWaitOutput", err)
	if n := b.asked(); n != 1 || !strings.Contains(err.Error(), "the wait for output ran out after 10s") {
		t.Fatalf("PaneWaitOutput = %v after %d reads, want its bound named after the one read", err, n)
	}
}

// A pane that is gone ends the wait for its shell at once, also after reads
// that failed (a quit reads it as its agent quit), and so does the caller's
// cancel.
func TestAWaitForAnIdleShellStopsAtOnceWhenThePaneIsGone(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	shim, b := r.flaky(func(n int) error {
		if n <= 1 {
			return errReadTimedOut
		}
		return errReadGone
	})
	_, err := shim.WaitIdleShell(r.ctx, p[0], time.Minute)
	if !herdr.IsCode(err, herdr.CodePaneNotFound) || herdr.IsTimeout(err) {
		t.Fatalf("WaitIdleShell = %v, want the pane gone", err)
	}
	if n, slept := b.asked(), len(r.clock.sleeps()); n != 2 || slept != 1 {
		t.Fatalf("%d reads and %d sleeps, want the wait over at the second read", n, slept)
	}

	r = newRig(t)
	_, p = r.open("talkable-1", 1)
	shim, _ = r.flaky(func(int) error { return errReadTimedOut })
	ctx, cancel := context.WithCancel(r.ctx)
	r.clock.onSleep = func(n int) {
		if n == 1 {
			cancel()
		}
	}
	_, err = shim.WaitIdleShell(ctx, p[0], time.Minute)
	if !errors.Is(err, context.Canceled) || herdr.IsTimeout(err) {
		t.Fatalf("the caller's cancel = %v, want context.Canceled", err)
	}
	if slept := len(r.clock.sleeps()); slept != 1 {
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
