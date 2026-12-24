package cli

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// The guard runs on after the daemon was told to stop, while the engine
// ends its rounds, and ends with its own stop.
func TestTheRunawayGuardOutlivesTheEnginesStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		ended := false
		stop := guardBeside(ctx, daemonOptions{}, func(ctx context.Context) { <-ctx.Done(); ended = true })
		cancel()
		time.Sleep(time.Minute)
		if synctest.Wait(); ended {
			t.Fatal("the guard ended with the daemon's context")
		}
		if stop(); !ended {
			t.Fatal("the stop did not wait for the guard's end")
		}
	})
}

// A guard that hangs holds up the daemon's stop for guardStopWait at most.
func TestAGuardThatHangsDoesNotHoldUpTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hung := make(chan struct{})
		stop := guardBeside(t.Context(), daemonOptions{}, func(context.Context) { <-hung })
		at := time.Now()
		if stop(); time.Since(at) != guardStopWait {
			t.Fatalf("the stop took %s, want %s", time.Since(at), guardStopWait)
		}
		close(hung)
	})
}

func TestADryRunAndOneTickRunNoGuard(t *testing.T) {
	for _, o := range []daemonOptions{{DryRun: true}, {Once: true}} {
		synctest.Test(t, func(t *testing.T) {
			stop := guardBeside(t.Context(), o, func(context.Context) { t.Errorf("a guard ran with %+v", o) })
			synctest.Wait()
			stop()
		})
	}
}

// The guard knows the roles of both daemons: with a checkout each names a
// pane's scratch folder.
func TestTheRunawayGuardKnowsTheRolesOfBothDaemons(t *testing.T) {
	cfg := config.Defaults()
	got := runawayRoles(cfg)
	for _, r := range slices.Concat(cfg.AllRoles(), cfg.Factory.Roles) {
		if n := len(slices.DeleteFunc(slices.Clone(got), func(s string) bool { return s != r.Name })); n != 1 {
			t.Errorf("role %s is there %d times, want once", r.Name, n)
		}
	}
	if len(cfg.AllRoles()) == 0 || len(cfg.Factory.Roles) == 0 || slices.Contains(got, "") {
		t.Errorf("roles %q", got)
	}
}
