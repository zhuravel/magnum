package config

import (
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// [daemon]'s guards against the agents' test runs are on by default, in
// Defaults() and in config.defaults.toml loaded alone (the sweep, a 10m
// memory hold that still runs 1 round at a time at warn, 2 test workers),
// and a user config turns each off.
func TestTheMachineGuardsAreOnByDefault(t *testing.T) {
	root := repoRoot(t)
	standalone, err := LoadWithOptions(paths.Layout{Home: root}, filepath.Join(root, "config.defaults.toml"), LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatalf("config.defaults.toml does not load standalone: %v", err)
	}
	for name, d := range map[string]Daemon{"Defaults()": Defaults().Daemon, "config.defaults.toml": standalone.Daemon} {
		if !d.StraySweep || d.MemoryHoldAfter.Duration != 10*time.Minute || d.MemoryHoldRounds != 1 || d.MemoryHoldParkAfter.Duration != 2*time.Minute ||
			d.TestWorkers != 2 || d.RunawayProcs != 400 || d.RunawayMemoryPercent != 50 {
			t.Errorf("%s: stray_sweep %v, memory_hold_after %v, memory_hold_rounds %d, memory_hold_park_after %v, test_workers %d, runaway_procs %d, runaway_memory_percent %d; want true, 10m, 1, 2m, 2, 400, 50",
				name, d.StraySweep, d.MemoryHoldAfter, d.MemoryHoldRounds, d.MemoryHoldParkAfter, d.TestWorkers, d.RunawayProcs, d.RunawayMemoryPercent)
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+"\n[daemon]\nstray_sweep = false\nmemory_hold_after = \"0\"\nmemory_hold_rounds = 0\nmemory_hold_park_after = \"0\"\ntest_workers = 0\nrunaway_procs = 0\nrunaway_memory_percent = 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if d := cfg.Daemon; d.StraySweep || d.MemoryHoldAfter.Duration != 0 || d.MemoryHoldRounds != 0 || d.MemoryHoldParkAfter.Duration != 0 ||
		d.TestWorkers != 0 || d.TestWorkerEnv() != nil || d.RunawayProcs != 0 || d.RunawayMemoryPercent != 0 {
		t.Fatalf("the overlay that turns them off: %+v", d)
	}
}

// memory_hold_after, memory_hold_rounds and test_workers are 0 (off) or
// positive, and memory_hold_park_after is 0 (the hold parks no sooner) or at
// least 1m, as park_idle_after is.
func TestValidateMachineGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Daemon)
		want string
	}{
		{"defaults", func(*Daemon) {}, ""},
		{"off", func(d *Daemon) {
			d.MemoryHoldAfter.Duration, d.MemoryHoldRounds, d.MemoryHoldParkAfter.Duration, d.TestWorkers = 0, 0, 0, 0
		}, ""},
		{"negative hold", func(d *Daemon) { d.MemoryHoldAfter.Duration = -time.Minute }, "daemon.memory_hold_after must be 0 (no hold) or positive, got -1m0s"},
		{"negative hold rounds", func(d *Daemon) { d.MemoryHoldRounds = -1 },
			"daemon.memory_hold_rounds must be 0 (the hold holds every automatic round) or positive, got -1"},
		{"hold park after under a minute", func(d *Daemon) { d.MemoryHoldParkAfter.Duration = 30 * time.Second },
			"daemon.memory_hold_park_after must be 0 (the hold parks no sooner) or at least 1m, got 30s"},
		{"negative hold park after", func(d *Daemon) { d.MemoryHoldParkAfter.Duration = -time.Minute },
			"daemon.memory_hold_park_after must be 0 (the hold parks no sooner) or at least 1m, got -1m0s"},
		{"negative workers", func(d *Daemon) { d.TestWorkers = -1 }, "daemon.test_workers must be 0 (no cap) or positive, got -1"},
		{"runaway limits off", func(d *Daemon) { d.RunawayProcs, d.RunawayMemoryPercent = 0, 0 }, ""},
		{"runaway limits at their lowest", func(d *Daemon) { d.RunawayProcs, d.RunawayMemoryPercent = 100, 20 }, ""},
		{"runaway memory at its highest", func(d *Daemon) { d.RunawayMemoryPercent = 95 }, ""},
		{"runaway procs 1", func(d *Daemon) { d.RunawayProcs = 1 }, "daemon.runaway_procs must be 0 (off) or at least 100, got 1"},
		{"runaway procs 99", func(d *Daemon) { d.RunawayProcs = 99 }, "daemon.runaway_procs must be 0 (off) or at least 100, got 99"},
		{"runaway procs negative", func(d *Daemon) { d.RunawayProcs = -1 }, "daemon.runaway_procs must be 0 (off) or at least 100, got -1"},
		{"runaway memory 1", func(d *Daemon) { d.RunawayMemoryPercent = 1 }, "daemon.runaway_memory_percent must be 0 (off) or 20 to 95, got 1"},
		{"runaway memory 19", func(d *Daemon) { d.RunawayMemoryPercent = 19 }, "daemon.runaway_memory_percent must be 0 (off) or 20 to 95, got 19"},
		{"runaway memory 96", func(d *Daemon) { d.RunawayMemoryPercent = 96 }, "daemon.runaway_memory_percent must be 0 (off) or 20 to 95, got 96"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validPipelineConfig()
			tc.set(&cfg.Daemon)
			err := cfg.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("valid: %v", err)
				}
				return
			}
			wantError(t, err, tc.want)
		})
	}
}

// The cap's env names every variable the installed vitest versions read for
// their workers, the minimums at 1 so that tinypool never sees a minimum
// above the cap; 0 sets none.
func TestTheTestWorkerEnvCapsEveryVitestPool(t *testing.T) {
	want := map[string]string{"VITEST_MAX_WORKERS": "3", "VITEST_MAX_THREADS": "3", "VITEST_MAX_FORKS": "3",
		"VITEST_MIN_THREADS": "1", "VITEST_MIN_FORKS": "1"}
	if got := (Daemon{TestWorkers: 3}).TestWorkerEnv(); !maps.Equal(got, want) {
		t.Fatalf("TestWorkerEnv(3) = %v, want %v", got, want)
	}
	if got := (Daemon{}).TestWorkerEnv(); got != nil {
		t.Fatalf("TestWorkerEnv(0) = %v, want none", got)
	}
}
