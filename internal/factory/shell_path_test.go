package factory

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// claimWithoutRedisCLI is the error of a copy's claim whose Redis flush finds
// redis-cli on no PATH, as the copies return it: its chain keeps execx's
// RunError and exec's not-found error, which pathPending reads.
func claimWithoutRedisCLI(t *testing.T) error {
	t.Helper()
	r := newCopiesRig(t, 1)
	r.noRedisCLI = true
	_, err := r.c.Claim(r.ctx, r.task("PR-12336"))
	if missing, ok := errors.AsType[*exec.Error](err); !ok || missing.Name != "redis-cli" || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("a claim without redis-cli = %v, want exec's not-found error for redis-cli in its chain", err)
	}
	return err
}

// A claim whose Redis flush finds no redis-cli while the daemon's read of the
// login shell's PATH is due again (it answered nothing in time) is the
// machine's fault: the task waits, at no cost, "copy: redis-cli is not on
// the daemon's PATH: no PATH from zsh yet (…)", and claims again after its
// backoff; a fix's claim waits so too, never ending its loop. Once a read
// gave the PATH, a redis-cli still missing fails the claim as before (no
// wait for good), as it does from the first while the read never failed.
func TestAFactoryClaimWaitsWhileRedisCliIsMissingAndThePATHReadFailed(t *testing.T) {
	missing := claimWithoutRedisCLI(t)
	var pending atomic.Value
	pending.Store("no PATH from zsh yet (1 try, the next at 23:24)")
	h := newHarness(t, func(d *Deps) { d.ShellPATHPending = func() string { return pending.Load().(string) } })
	h.copies.claimErr = missing
	task := h.task("PR-12336", registry.TaskActive, "investigate")
	const wait = "redis-cli is not on the daemon's PATH: no PATH from zsh yet (1 try, the next at 23:24)"
	h.claimNow(task)
	if _, err := h.e.claimCopy(h.ctx, h.reload(task.ID)); !errors.Is(err, ErrHeld) || err.Error() != "copy: "+wait {
		t.Fatalf("claimCopy once the claim found no redis-cli = %v, want the wait copy: %s", err, wait)
	}
	if w := h.reload(task.ID); w.State != registry.TaskActive || w.WaitsWho != "copy" || w.WaitsWhat != wait {
		t.Fatalf("the task is %s waiting %q: %q, want active waiting copy: %s", w.State, w.WaitsWho, w.WaitsWhat, wait)
	}
	if evs := h.events(task.ID, "claim"); len(evs) != 2 || !strings.Contains(evs[1].Text, "no copy yet: "+wait+"; claims again at") {
		t.Fatalf("claim events %+v, want the begin and the wait", evs)
	}
	if evs := h.events(task.ID, "advance"); len(evs) != 0 {
		t.Fatalf("the wait counted as the task's failure: %+v", evs)
	}

	work := harnessWork(h, 7)
	h.copies.mu.Lock()
	h.copies.fix.claimErr = missing
	h.copies.mu.Unlock()
	if _, err := h.e.claimFix(h.ctx, work); !errors.Is(err, ErrHeld) {
		t.Fatalf("the first claimFix = %v, want a wait while its claim runs", err)
	}
	h.e.waitBackground()
	if _, err := h.e.claimFix(h.ctx, work); !errors.Is(err, ErrHeld) || err.Error() != "copy: "+wait {
		t.Fatalf("claimFix once the claim found no redis-cli = %v, want the wait copy: %s", err, wait)
	}

	// A retry gave the PATH, and redis-cli is still on none: the next claim
	// fails, as it did before.
	pending.Store("")
	h.clock.Add(claimBackoff(1))
	if _, err := h.e.claimCopy(h.ctx, h.reload(task.ID)); !errors.Is(err, ErrHeld) {
		t.Fatalf("claimCopy after the backoff = %v, want the next claim to run", err)
	}
	h.e.waitBackground()
	if _, err := h.e.claimCopy(h.ctx, h.reload(task.ID)); err == nil || errors.Is(err, ErrHeld) || !strings.Contains(err.Error(), "executable file not found") {
		t.Fatalf("claimCopy once the PATH read succeeded = %v, want the task's failure", err)
	}

	h2 := newHarness(t, func(d *Deps) { d.ShellPATHPending = func() string { return "" } })
	h2.copies.claimErr = missing
	other := h2.task("PR-12337", registry.TaskActive, "investigate")
	h2.claimNow(other)
	if _, err := h2.e.claimCopy(h2.ctx, h2.reload(other.ID)); err == nil || errors.Is(err, ErrHeld) {
		t.Fatalf("a claim without redis-cli after a read that gave the PATH = %v, want the task's failure", err)
	}
}

// The factory daemon reads the login shell's PATH again off its loop: its
// startup starts the retry (Deps.ShellPATHRetry) on the engine's context,
// and the stop ends it and waits for it.
func TestTheFactoryReadsTheShellPATHAgainOffItsLoop(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	h := newHarness(t, func(d *Deps) {
		d.ShellPATHRetry = func(ctx context.Context) {
			if runs.Add(1) == 1 {
				close(started)
			}
			<-ctx.Done()
			close(ended)
		}
	})
	if err := h.e.startup(h.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the startup never started the retry of the login shell's PATH")
	}
	h.e.stopBackground()
	select {
	case <-ended:
	default:
		t.Fatal("the stop returned while the retry of the login shell's PATH still ran")
	}
	if n := runs.Load(); n != 1 {
		t.Fatalf("%d retries, want one", n)
	}
}
