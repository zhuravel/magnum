package cli

// The runaway guard (internal/runaway) in the review daemon: it stops a
// process group the agents of either daemon started once it runs away. It
// runs beside the engine on a goroutine of its own, until after the
// engine's stop, so a loop that stalls does not hold it up. The factory
// daemon runs none: two guards would freeze and thaw the same group under
// each other.

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/runaway"
)

// guardStopWait is how long the daemon's stop waits for the guard to end:
// its last kill takes up to 3 s. It comes after the engine's own stop, which
// can take 62 s (30 s for the rounds, 22 s for the toasts, 10 s for staging)
// and so more than launchd's exit timeout of 45 s: a daemon that launchd
// kills then leaves a group frozen that the guard had just stopped. The next
// daemon's guard kills it if it is still over a limit.
const guardStopWait = 4 * time.Second

// startRunawayGuard starts the guard and returns its stop (guardBeside). A
// test binary starts none: it signals real processes.
func startRunawayGuard(ctx context.Context, o daemonOptions, ro runaway.Options) (stop func()) {
	if testing.Testing() {
		return func() {}
	}
	return guardBeside(ctx, o, runaway.New(ro).Run)
}

// guardBeside runs guard on a goroutine until the stop it returns, not until
// ctx ends: that is where the engine's stop begins, while agents still run.
// The stop waits guardStopWait at most. A dry run and one tick (--once) run
// none.
func guardBeside(ctx context.Context, o daemonOptions, guard func(context.Context)) (stop func()) {
	if o.DryRun || o.Once {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		guard(ctx)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(guardStopWait):
		}
	}
}

// runawayRoles are the names of every role a pane of either daemon may run:
// each names the scratch folder of its pane in a checkout.
func runawayRoles(cfg *config.Config) []string {
	var out []string
	for _, r := range slices.Concat(cfg.AllRoles(), cfg.Factory.Roles) {
		if !slices.Contains(out, r.Name) {
			out = append(out, r.Name)
		}
	}
	return out
}

// runawayOptions are the guard's options: [daemon]'s two limits, the roles'
// names, the record file and ps's resident memory, which the memory rule alone reads.
func runawayOptions(cfg *config.Config, l paths.Layout, run execx.Runner, log *slog.Logger) runaway.Options {
	return runaway.Options{Procs: cfg.Daemon.RunawayProcs, MemoryPercent: cfg.Daemon.RunawayMemoryPercent, Roles: runawayRoles(cfg), File: l.Runaways(), Log: log,
		RSS: func(ctx context.Context) (map[int]int64, error) {
			table, err := execx.ProcessTableRSS(ctx, run)
			if err != nil {
				return nil, err
			}
			out := make(map[int]int64, len(table))
			for _, p := range table {
				out[p.PID] = p.RSS
			}
			return out, nil
		}}
}
