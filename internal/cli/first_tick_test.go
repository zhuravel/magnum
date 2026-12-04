package cli

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// onWork configures the test's pools and factory repositories on an
// external drive, and makes the volumes seam name /Volumes/Work for the
// paths it is given when they are those (recorded in asked).
func onWork(t *testing.T, dt *daemonGroupTest, asked *[][]string) {
	t.Helper()
	cfg := *dt.ctx.preset
	cfg.Pools = slices.Clone(cfg.Pools)
	if len(cfg.Pools) == 0 {
		cfg.Pools = []config.Pool{{Repo: "example/shop", SlotName: "review{n}", MainClone: "/Users/alice/Projects/shop"}}
	}
	cfg.Pools[0].SlotPath = "/Volumes/Work/shop.review{n}"
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Copies: "/Volumes/Work/shop.factory{n}", MainClone: "/Users/alice/Projects/shop"}}
	dt.ctx.preset = &cfg
	daemonSys.Volumes = func(paths []string) []string {
		*asked = append(*asked, slices.Clone(paths))
		for _, p := range paths {
			if strings.HasPrefix(p, "/Volumes/Work/") {
				return []string{"/Volumes/Work"}
			}
		}
		return nil
	}
}

// A restart whose new daemon never ticks (this morning's: the daemon
// blocked in an open() on /Volumes/Work while macOS waited for an answer
// nobody gave) says so after 90 s, names the volume macOS may be holding,
// keeps the restart, and exits with its own status, in every mode.
func TestDaemonRestartWarnsWhenTheNewDaemonDoesNotTick(t *testing.T) {
	for _, mode := range [][]string{nil, {"--now"}, {"--drain"}, {"--when-idle"}} {
		t.Run(strings.Join(append([]string{"mode"}, mode...), " "), func(t *testing.T) {
			dt := newDaemonGroupTest(t,
				launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
				daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""),
			)
			daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
			old := time.Now().Add(-2 * time.Hour)
			reads := 0
			daemonSys.ReviewTick = func(context.Context, *Context) (reviewTick, error) {
				reads++
				return reviewTick{Ended: old, PID: 100}, nil
			}
			slept := time.Duration(0)
			daemonSys.Sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
			var asked [][]string
			onWork(t, dt, &asked)

			code := dt.run("daemon-restart", mode...)
			if code != exitNoTick {
				t.Fatalf("exit %d, want %d; stdout: %s\nstderr: %s", code, exitNoTick, dt.stdout, dt.stderr)
			}
			errOut := dt.stderr.String()
			for _, want := range []string{"warning: the new daemon has not ticked in 90s",
				"macOS may be waiting for you to allow magnum access to /Volumes/Work: look for a prompt, or System Settings > Privacy & Security > Files and Folders",
				"`magnum doctor` says whether bin/magnum's signature keeps that access across rebuilds"} {
				if !strings.Contains(errOut, want) {
					t.Fatalf("stderr lacks %q:\n%s", want, errOut)
				}
			}
			if !strings.Contains(dt.stdout.String(), "restarted zhuravel.magnum via launchd") {
				t.Fatalf("the restart is not reported as done: %s", dt.stdout)
			}
			if slept < 90*time.Second || reads < 2 {
				t.Fatalf("waited %s over %d reads, want 90s of reads", slept, reads)
			}
			if n := len(dt.fake.CallsWithPrefix("launchctl", "kickstart")); n != 1 {
				t.Fatalf("kickstart calls = %d, want 1: a restart is never rolled back or tried again", n)
			}
			if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout")); n != 0 {
				t.Fatalf("bootout calls = %d, want none", n)
			}
			if len(asked) != 1 || !slices.Contains(asked[0], "/Volumes/Work/shop.review1") || slices.Contains(asked[0], "/Volumes/Work/shop.factory1") {
				t.Fatalf("volumes asked for %v, want the review daemon's slots", asked)
			}
		})
	}
}

// The wait ends at the first tick after the restart began: one before it
// is the old daemon's.
func TestDaemonRestartWaitsForTheNewDaemonsFirstTick(t *testing.T) {
	dt := newDaemonGroupTest(t,
		launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
		daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""),
	)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	reads := 0
	daemonSys.ReviewTick = func(context.Context, *Context) (reviewTick, error) {
		reads++
		if reads < 4 {
			return reviewTick{Ended: time.Now().Add(-time.Minute), PID: 100}, nil // the old daemon's
		}
		return reviewTick{Ended: time.Now(), PID: 200}, nil
	}
	if code := dt.run("daemon-restart"); code != 0 {
		t.Fatalf("exit %d; stderr: %s", code, dt.stderr)
	}
	if reads != 4 || !strings.Contains(dt.stdout.String(), "the new review daemon ticked") {
		t.Fatalf("%d reads; stdout: %s", reads, dt.stdout)
	}
	if strings.Contains(dt.stderr.String(), "has not ticked") {
		t.Fatalf("a warning for a daemon that ticked: %s", dt.stderr)
	}
}

// The real read of the review daemon's tick is the registry's
// daemon.tick_ended, which the new daemon's first tick writes when it ends,
// beside the daemon.pid its start wrote. A tick that only began
// (daemon.last_tick) may block inside its work, on the volume macOS holds,
// and one that ended under the old daemon's pid is the old daemon's: neither
// counts.
func TestDaemonRestartReadsTheFirstTickFromTheRegistry(t *testing.T) {
	soon := func() string { return store.FormatTime(time.Now().Add(time.Second)) }
	for _, c := range []struct {
		name string
		kv   map[string]string // what the new daemon writes as launchd starts it
		code int
	}{
		{"a tick that ended", map[string]string{store.KVDaemonPid: "200", store.KVDaemonTickEnded: soon()}, 0},
		{"a tick that only began", map[string]string{store.KVDaemonPid: "200", store.KVDaemonLastTick: soon()}, exitNoTick},
		{"the old daemon's tick", map[string]string{store.KVDaemonTickEnded: soon()}, exitNoTick},
	} {
		t.Run(c.name, func(t *testing.T) {
			var st *store.Store
			write := execx.Rule{Prefix: []string{"launchctl", "kickstart"}, Fn: func(execx.Cmd) (execx.Result, error) {
				for k, v := range c.kv {
					if err := st.SetKV(context.Background(), k, v); err != nil {
						return execx.Result{}, err
					}
				}
				return execx.Result{}, nil
			}}
			dt := newDaemonGroupTest(t,
				launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)), write)
			daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
			daemonSys.ReviewTick = nil
			st = storetest.OpenFile(t, dt.ctx.Layout.DB())
			old := store.FormatTime(time.Now().Add(-time.Hour))
			for k, v := range map[string]string{store.KVDaemonPid: "100", store.KVDaemonLastTick: old, store.KVDaemonTickEnded: old} {
				if err := st.SetKV(context.Background(), k, v); err != nil {
					t.Fatal(err)
				}
			}
			if code := dt.run("daemon-restart"); code != c.code {
				t.Fatalf("exit %d, want %d; stdout: %s\nstderr: %s", code, c.code, dt.stdout, dt.stderr)
			}
			if ticked := strings.Contains(dt.stdout.String(), "the new review daemon ticked"); ticked != (c.code == 0) {
				t.Fatalf("stdout: %s", dt.stdout)
			}
		})
	}
}

// factory install counts a tick of tick.json that ended after the install
// began, under a pid other than the old daemon's (250): one that only began
// may block inside its stages, and the old daemon's may end a tick after
// the install began, before launchd stops it.
func TestFactoryInstallCountsATickThatTheNewDaemonEnded(t *testing.T) {
	for _, c := range []struct {
		name string
		rec  func() factory.TickRecord
		code int
	}{
		{"ended", func() factory.TickRecord { return factory.TickRecord{PID: 251, At: time.Now(), Ended: time.Now()} }, 0},
		{"only began", func() factory.TickRecord { return factory.TickRecord{PID: 251, At: time.Now()} }, exitNoTick},
		{"the old daemon's", func() factory.TickRecord { return factory.TickRecord{PID: 250, At: time.Now(), Ended: time.Now()} }, exitNoTick},
	} {
		t.Run(c.name, func(t *testing.T) {
			dt, _ := factoryInstallTest(t)
			writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
			daemonSys.FactoryTick = func(paths.Layout) (factory.TickRecord, bool, error) { return c.rec(), true, nil }
			if code := dt.run("factory", "install"); code != c.code {
				t.Fatalf("exit %d, want %d; stdout: %s\nstderr: %s", code, c.code, dt.stdout, dt.stderr)
			}
		})
	}
}

// factory install waits for the new factory daemon's first tick the same
// way: tick.json's time after the install began, else the warning and
// exitNoTick, naming the volume of the factory's copies.
func TestFactoryInstallWarnsWhenTheNewDaemonDoesNotTick(t *testing.T) {
	for _, mode := range [][]string{nil, {"--now"}, {"--drain"}} {
		t.Run(strings.Join(append([]string{"mode"}, mode...), " "), func(t *testing.T) {
			dt, kicks := factoryInstallTest(t)
			writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
			if slices.Contains(mode, "--drain") { // the daemon holds the drain at its next tick
				daemonSys.FactoryKick = func(l paths.Layout) (int, error) {
					*kicks++
					v, _ := factory.ReadDrain(l)
					writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: []factory.WorkItem{}})
					return 250, nil
				}
			}
			daemonSys.FactoryTick = func(paths.Layout) (factory.TickRecord, bool, error) {
				return factory.TickRecord{PID: 250, At: time.Now().Add(-2 * time.Hour)}, true, nil
			}
			var asked [][]string
			onWork(t, dt, &asked)

			code := dt.run("factory", append([]string{"install"}, mode...)...)
			if code != exitNoTick {
				t.Fatalf("exit %d, want %d; stdout: %s\nstderr: %s", code, exitNoTick, dt.stdout, dt.stderr)
			}
			for _, want := range []string{"warning: the new daemon has not ticked in 90s",
				"macOS may be waiting for you to allow magnum access to /Volumes/Work"} {
				if !strings.Contains(dt.stderr.String(), want) {
					t.Fatalf("stderr lacks %q:\n%s", want, dt.stderr)
				}
			}
			if reloads(dt) != 1 {
				t.Fatalf("bootstrap calls %d, want the job loaded once and left so", reloads(dt))
			}
			if len(asked) != 1 || !slices.Contains(asked[0], "/Volumes/Work/shop.factory1") || slices.Contains(asked[0], "/Volumes/Work/shop.review1") {
				t.Fatalf("volumes asked for %v, want the factory's copies", asked)
			}
		})
	}
}

func TestFactoryInstallWaitsForTheNewDaemonsFirstTick(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	reads := 0
	daemonSys.FactoryTick = func(paths.Layout) (factory.TickRecord, bool, error) {
		reads++
		if reads < 3 {
			return factory.TickRecord{}, false, nil
		}
		return factory.TickRecord{PID: os.Getpid(), At: time.Now(), Ended: time.Now()}, true, nil
	}
	if code := dt.run("factory", "install"); code != 0 {
		t.Fatalf("exit %d; stderr: %s", code, dt.stderr)
	}
	if reads != 3 || !strings.Contains(dt.stdout.String(), "the new factory daemon ticked") {
		t.Fatalf("%d reads; stdout: %s", reads, dt.stdout)
	}
}

// With no slot or copy on another volume the warning names no cause it
// cannot know, and the exit status is the same.
func TestTheNoTickWarningNamesNoVolumeWhenNoneIsUsed(t *testing.T) {
	dt := newDaemonGroupTest(t,
		launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
		daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""),
	)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	daemonSys.ReviewTick = func(context.Context, *Context) (reviewTick, error) { return reviewTick{}, nil }
	if code := dt.run("daemon-restart"); code != exitNoTick {
		t.Fatalf("exit %d, want %d", code, exitNoTick)
	}
	if strings.Contains(dt.stderr.String(), "macOS may be waiting") || strings.Contains(dt.stderr.String(), "magnum doctor") ||
		!strings.Contains(dt.stderr.String(), "has not ticked in 90s") {
		t.Fatalf("stderr: %s", dt.stderr)
	}
}

// A drain of --drain is lifted before the wait for the first tick: the new
// daemon must start rounds at once, not once the wait ends.
func TestDaemonRestartLiftsItsDrainBeforeItWaitsForTheFirstTick(t *testing.T) {
	dt := newDaemonGroupTest(t,
		launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
		daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""),
	)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	seedRoundInFlight(t, dt)
	sleeps := 0
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		if sleeps++; sleeps == 2 {
			finishRound(t, dt)
		}
		return nil
	}
	reads := 0
	daemonSys.ReviewTick = func(context.Context, *Context) (reviewTick, error) {
		reads++
		if v, held := draining(t, dt); held {
			t.Errorf("read %d of the first tick: the drain %q still holds", reads, v)
		}
		return reviewTick{Ended: time.Now(), PID: 200}, nil
	}
	if code := dt.run("daemon-restart", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if reads != 1 {
		t.Fatalf("%d reads of the first tick, want 1", reads)
	}
}
