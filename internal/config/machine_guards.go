package config

import (
	"fmt"
	"strconv"
	"time"
)

// The defaults of [daemon]'s guards against the agents' test runs
// (Daemon.StraySweep, MemoryHoldAfter, MemoryHoldRounds, MemoryHoldParkAfter,
// TestWorkers, RunawayProcs, RunawayMemoryPercent).
const (
	DefaultMemoryHoldAfter     = 10 * time.Minute
	DefaultMemoryHoldRounds    = 1
	DefaultMemoryHoldParkAfter = 2 * time.Minute
	DefaultTestWorkers         = 2
	// A normal parallel test run stays far below both.
	DefaultRunawayProcs         = 400
	DefaultRunawayMemoryPercent = 50
)

// The bounds of the runaway guard's limits that are not 0 (off).
const (
	minRunawayProcs         = 100
	minRunawayMemoryPercent = 20
	maxRunawayMemoryPercent = 95
)

// validateMachineGuards checks [daemon] memory_hold_after,
// memory_hold_rounds, memory_hold_park_after and test_workers: none may be
// negative (0 turns the hold, the rounds it lets run at warn, its early
// park and the cap off), and the early park's idle time is at least 1m, as
// park_idle_after's is. runaway_procs is 0 (off) or at least 100, and
// runaway_memory_percent 0 (off) or 20 to 95: a lower limit would reach a
// normal test run.
func (d Daemon) validateMachineGuards() []error {
	var errs []error
	if d.MemoryHoldAfter.Duration < 0 {
		errs = append(errs, fmt.Errorf("daemon.memory_hold_after must be 0 (no hold) or positive, got %s", d.MemoryHoldAfter.Duration))
	}
	if d.MemoryHoldRounds < 0 {
		errs = append(errs, fmt.Errorf("daemon.memory_hold_rounds must be 0 (the hold holds every automatic round) or positive, got %d", d.MemoryHoldRounds))
	}
	if p := d.MemoryHoldParkAfter.Duration; p != 0 && p < time.Minute {
		errs = append(errs, fmt.Errorf("daemon.memory_hold_park_after must be 0 (the hold parks no sooner) or at least 1m, got %s", p))
	}
	if d.TestWorkers < 0 {
		errs = append(errs, fmt.Errorf("daemon.test_workers must be 0 (no cap) or positive, got %d", d.TestWorkers))
	}
	if n := d.RunawayProcs; n != 0 && n < minRunawayProcs {
		errs = append(errs, fmt.Errorf("daemon.runaway_procs must be 0 (off) or at least %d, got %d", minRunawayProcs, n))
	}
	if n := d.RunawayMemoryPercent; n != 0 && (n < minRunawayMemoryPercent || n > maxRunawayMemoryPercent) {
		errs = append(errs, fmt.Errorf("daemon.runaway_memory_percent must be 0 (off) or %d to %d, got %d", minRunawayMemoryPercent, maxRunawayMemoryPercent, n))
	}
	return errs
}

// TestWorkerEnv is the env that caps the workers of the test runners a
// review pane starts at TestWorkers (nil for 0: no cap). Each variable is
// one the installed runners read (DECISIONS "Review panes cap the test
// runners' workers"): vitest 4 reads VITEST_MAX_WORKERS, vitest 2 and 3
// read VITEST_MAX_THREADS and VITEST_MAX_FORKS, and their VITEST_MIN_THREADS
// and VITEST_MIN_FORKS go to 1, since tinypool refuses a minimum above the
// maximum and vitest 2 defaults the minimum to the CPUs less one. jest 29
// reads no such variable.
func (d Daemon) TestWorkerEnv() map[string]string {
	if d.TestWorkers <= 0 {
		return nil
	}
	n := strconv.Itoa(d.TestWorkers)
	return map[string]string{
		"VITEST_MAX_WORKERS": n,
		"VITEST_MAX_THREADS": n,
		"VITEST_MAX_FORKS":   n,
		"VITEST_MIN_THREADS": "1",
		"VITEST_MIN_FORKS":   "1",
	}
}
