package factory

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// claimWithoutRedisCLI is the error of a copy's claim whose Redis flush finds
// redis-cli on no PATH, as the copies return it: its chain keeps execx's
// RunError and exec's not-found error, which pathPending reads.
func claimWithoutRedisCLI(t *testing.T) error {
	t.Helper()
	r := newCopiesRig(t, 1)
	r.redisLook = &exec.Error{Name: "redis-cli", Err: exec.ErrNotFound}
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

// redisCLIOnlyInARelativeDirectory is the error exec gives for redis-cli
// when the first directory of the PATH that holds it is relative (an empty
// element, "." or "bin" in the shell's exports): exec.LookPath's
// exec.ErrDot in an *exec.Error, which exec.Command keeps as the command's
// Err and its Start returns, so execx.Real returns it in a RunError, as it
// does a missing redis-cli's exec.ErrNotFound. The lookup is exec's own, in
// a subtest of t that sets the PATH and the working directory and restores
// both when it ends; t must be serial.
func redisCLIOnlyInARelativeDirectory(t *testing.T) *exec.Error {
	t.Helper()
	var looked *exec.Error
	t.Run("lookup", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bin", "redis-cli"), []byte("#!/bin/sh\n"), 0o700); err != nil { // never run
			t.Fatal(err)
		}
		t.Chdir(dir)
		t.Setenv("PATH", "bin")
		_, err := exec.LookPath("redis-cli")
		e, ok := errors.AsType[*exec.Error](err)
		if !ok || e.Name != "redis-cli" || !errors.Is(err, exec.ErrDot) {
			t.Fatalf("exec.LookPath of redis-cli in a relative directory = %v, want exec.ErrDot in an *exec.Error", err)
		}
		looked = e
	})
	if looked == nil {
		t.FailNow()
	}
	return looked
}

// A claim whose command's lookup failed for another reason than a missing
// executable fails the task while the daemon's read of the login shell's
// PATH is due again, as it does with the read done: only exec.ErrNotFound is
// the machine's wait (pathPending). Here redis-cli is found only in a
// relative directory of the PATH (exec's own exec.ErrDot), which no retry of
// the shell's read cures.
func TestALookupErrorOtherThanNotFoundFailsTheClaimWhileAPATHReadIsDue(t *testing.T) {
	storetest.Serial(t) // the lookup sets the PATH and the working directory
	looked := redisCLIOnlyInARelativeDirectory(t)
	r := newCopiesRig(t, 1)
	r.redisLook = looked
	_, refused := r.c.Claim(r.ctx, r.task("PR-12338"))
	if e, ok := errors.AsType[*exec.Error](refused); !ok || e.Name != "redis-cli" || !errors.Is(refused, exec.ErrDot) || errors.Is(refused, exec.ErrNotFound) {
		t.Fatalf("a claim whose redis-cli is only in a relative directory = %v, want exec.ErrDot for redis-cli in its chain", refused)
	}

	h := newHarness(t, func(d *Deps) {
		d.ShellPATHPending = func() string { return "no PATH from zsh yet (1 try, the next at 23:24)" }
	})
	h.copies.claimErr = refused
	task := h.task("PR-12338", registry.TaskActive, "investigate")
	h.claimNow(task)
	if _, err := h.e.claimCopy(h.ctx, h.reload(task.ID)); err == nil || errors.Is(err, ErrHeld) || !errors.Is(err, exec.ErrDot) {
		t.Fatalf("claimCopy once the claim met exec.ErrDot while a PATH read is due = %v, want the task's failure", err)
	}
	if evs := h.events(task.ID, "claim"); len(evs) != 2 || strings.Contains(evs[1].Text, "no copy yet") || !strings.Contains(evs[1].Text, "redis-cli") {
		t.Fatalf("claim events %+v, want the begin and the claim's failure, naming redis-cli", evs)
	}
	if w := h.reload(task.ID); strings.Contains(w.WaitsWhat, "is not on the daemon's PATH") {
		t.Fatalf("the task waits %s: %q, want no wait on the PATH", w.WaitsWho, w.WaitsWhat)
	}
}
