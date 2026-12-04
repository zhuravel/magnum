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
		return newTick(200, true), nil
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

// The real read of the review daemon's tick is the registry's: the new
// daemon's start writes daemon.started_at and daemon.pid, its first tick
// daemon.last_tick when it begins and daemon.tick_ended when it ends. A
// tick that only began may block inside its work, on the volume macOS
// holds; a tick that ended under the old daemon's pid is the old daemon's,
// and so is one that ended before the new daemon's start, whatever pid the
// new start wrote since (the old daemon can end a tick after the restart
// began, before launchd stops it): none of them counts.
func TestDaemonRestartReadsTheFirstTickFromTheRegistry(t *testing.T) {
	at := func(s int) string { return store.FormatTime(time.Now().Add(time.Duration(s) * time.Second)) }
	for _, c := range []struct {
		name string
		kv   func() map[string]string // what the daemons write as launchd restarts the job
		code int
		warn string // the warning of a 3: which part of the tick did not come
	}{
		{"a tick that ended", func() map[string]string {
			return map[string]string{store.KVDaemonStartedAt: at(1), store.KVDaemonPid: "200", store.KVDaemonLastTick: at(2), store.KVDaemonTickEnded: at(3)}
		}, 0, ""},
		{"a tick that only began", func() map[string]string {
			return map[string]string{store.KVDaemonStartedAt: at(1), store.KVDaemonPid: "200", store.KVDaemonLastTick: at(2)}
		}, exitNoTick, "began its first tick but has not ended it"},
		{"the old daemon's tick", func() map[string]string {
			return map[string]string{store.KVDaemonLastTick: at(1), store.KVDaemonTickEnded: at(2)}
		}, exitNoTick, "has not ticked in 90s"},
		{"the old daemon's tick, then the new daemon's start", func() map[string]string {
			return map[string]string{store.KVDaemonLastTick: at(1), store.KVDaemonTickEnded: at(2), store.KVDaemonStartedAt: at(3), store.KVDaemonPid: "200"}
		}, exitNoTick, "has not ticked in 90s"},
		// A pid row the restart does not know (a daemon run with --dry-run
		// writes none, so the row can be another's): only a start after the
		// restart began makes the tick the new daemon's.
		{"a tick under a stale pid row, with no new start", func() map[string]string {
			return map[string]string{store.KVDaemonPid: "300", store.KVDaemonLastTick: at(1), store.KVDaemonTickEnded: at(2)}
		}, exitNoTick, "has not ticked in 90s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var st *store.Store
			write := execx.Rule{Prefix: []string{"launchctl", "kickstart"}, Fn: func(execx.Cmd) (execx.Result, error) {
				for k, v := range c.kv() {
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
			for k, v := range map[string]string{store.KVDaemonPid: "100", store.KVDaemonStartedAt: old, store.KVDaemonLastTick: old, store.KVDaemonTickEnded: old} {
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
			if !strings.Contains(dt.stderr.String(), c.warn) {
				t.Fatalf("stderr lacks %q:\n%s", c.warn, dt.stderr)
			}
		})
	}
}

// newTick is a tick of the new review daemon pid that began, and ended
// when ended, after its start, all of them now (after the restart began).
func newTick(pid int, ended bool) reviewTick {
	now := time.Now()
	t := reviewTick{PID: pid, Started: now, Began: now.Add(time.Millisecond)}
	if ended {
		t.Ended = now.Add(2 * time.Millisecond)
	}
	return t
}

// tickShape is a restart's first tick on the wait's clock (its sleeps): the
// tick begins at begin and ends at end (never for 0).
type tickShape struct {
	name       string
	begin, end time.Duration
	code       int
	out, err   []string // what stdout and stderr must say
}

// tickShapes are the restarts in the daemon log of the month before the
// change, none of them blocked on a volume, and the edges around them: a
// first tick that begins within 90 s has the time a tick takes to end, the
// stall threshold from its start (5 minutes), and only no tick at all, or
// one that does not end in that time, is the warning and exit 3.
var tickShapes = []tickShape{
	{name: "2026-11-19: a 53 s startup, a first tick that ran to +120 s", begin: 53 * time.Second, end: 120 * time.Second,
		out: []string{"began its first tick; waiting for it to end", "daemon ticked"}},
	{name: "2026-11-27: an 11 s HTTP 502 in the first poll, the tick ended at +100 s", begin: 23 * time.Second, end: 100 * time.Second,
		out: []string{"began its first tick", "daemon ticked"}},
	{name: "2026-12-04 01:28: a 56 s startup, the tick ended at +95 s", begin: 56 * time.Second, end: 95 * time.Second,
		out: []string{"began its first tick", "daemon ticked"}},
	{name: "a tick that begins at the edge of the 90 s and takes 4m50s", begin: 89 * time.Second, end: 89*time.Second + 4*time.Minute + 50*time.Second,
		out: []string{"began its first tick", "daemon ticked"}},
	{name: "no tick within 90 s", begin: 91 * time.Second, end: 100 * time.Second, code: exitNoTick,
		err: []string{"warning: the new daemon has not ticked in 90s", "macOS may be waiting for you to allow magnum access to /Volumes/Work"}},
	{name: "a first tick that does not end in 5 minutes", begin: 30 * time.Second, code: exitNoTick,
		out: []string{"began its first tick"},
		err: []string{"warning: the new daemon began its first tick but has not ended it in 5 minutes",
			"macOS may be waiting for you to allow magnum access to /Volumes/Work", "`magnum doctor` says whether"}},
}

// check checks a run of the shape: its exit status, its words, and how long
// it waited (a tick that never ends: 5 minutes from its start, no more).
func (s tickShape) check(t *testing.T, dt *daemonGroupTest, code int, slept time.Duration) {
	t.Helper()
	if code != s.code {
		t.Fatalf("exit %d, want %d; stdout: %s\nstderr: %s", code, s.code, dt.stdout, dt.stderr)
	}
	for _, want := range s.out {
		if !strings.Contains(dt.stdout.String(), want) {
			t.Fatalf("stdout lacks %q:\n%s", want, dt.stdout)
		}
	}
	for _, want := range s.err {
		if !strings.Contains(dt.stderr.String(), want) {
			t.Fatalf("stderr lacks %q:\n%s", want, dt.stderr)
		}
	}
	if s.code == 0 && strings.Contains(dt.stderr.String(), "warning: the new daemon") {
		t.Fatalf("a warning for a daemon that ticked: %s", dt.stderr)
	}
	if s.end == 0 && (slept < s.begin+5*time.Minute || slept > s.begin+5*time.Minute+time.Second) {
		t.Fatalf("waited %s for a tick that began at %s, want 5m more", slept, s.begin)
	}
}

// TestDaemonRestartGivesABegunFirstTickTheTimeATickTakes: a first tick
// counts once it ended, but the 90 s are for it to begin (the incident's
// daemon blocked before it); once it began, it has the stall threshold
// from its start to end. Counting its end within the 90 s made the
// month's ordinary restarts warn of macOS and exit 3.
func TestDaemonRestartGivesABegunFirstTickTheTimeATickTakes(t *testing.T) {
	for _, s := range tickShapes {
		t.Run(s.name, func(t *testing.T) {
			dt := newDaemonGroupTest(t,
				launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
				daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""),
			)
			daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
			var slept time.Duration
			daemonSys.Sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
			var base time.Time // the new daemon's start, after the restart began
			daemonSys.ReviewTick = func(context.Context, *Context) (reviewTick, error) {
				if base.IsZero() {
					base = time.Now()
				}
				t := reviewTick{PID: 200, Started: base}
				if slept >= s.begin {
					t.Began = base.Add(time.Millisecond)
				}
				if s.end > 0 && slept >= s.end {
					t.Ended = base.Add(2 * time.Millisecond)
				}
				return t, nil
			}
			var asked [][]string
			onWork(t, dt, &asked)
			s.check(t, dt, dt.run("daemon-restart"), slept)
		})
	}
}

// The factory's first tick has the same time: 90 s to begin (tick.json's
// at under the new pid), then the stall threshold from its start to end.
func TestFactoryInstallGivesABegunFirstTickTheTimeATickTakes(t *testing.T) {
	for _, s := range tickShapes {
		t.Run(s.name, func(t *testing.T) {
			dt, _ := factoryInstallTest(t)
			writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
			var slept time.Duration
			daemonSys.Sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
			var base time.Time // the new daemon's first tick's start, after the install began
			daemonSys.FactoryTick = func(paths.Layout) (factory.TickRecord, bool, error) {
				if slept < s.begin {
					return factory.TickRecord{PID: 250, At: time.Now().Add(-time.Hour), Ended: time.Now().Add(-time.Hour)}, true, nil
				}
				if base.IsZero() {
					base = time.Now()
				}
				rec := factory.TickRecord{PID: 251, At: base}
				if s.end > 0 && slept >= s.end {
					rec.Ended = base.Add(time.Millisecond)
				}
				return rec, true, nil
			}
			var asked [][]string
			onWork(t, dt, &asked)
			s.check(t, dt, dt.run("factory", "install"), slept)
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
			var rec *factory.TickRecord // what the daemons wrote, after the install began
			daemonSys.FactoryTick = func(paths.Layout) (factory.TickRecord, bool, error) {
				if rec == nil {
					r := c.rec()
					rec = &r
				}
				return *rec, true, nil
			}
			if code := dt.run("factory", "install"); code != c.code {
				t.Fatalf("exit %d, want %d; stdout: %s\nstderr: %s", code, c.code, dt.stdout, dt.stderr)
			}
		})
	}
}

// tick.json holds the last tick alone: a wait that saw the first tick
// begin and next sees a later one begin, its end overwritten between two
// reads, counts the first one as ended.
func TestFactoryInstallCountsALaterTickAsTheFirstOnesEnd(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	var slept time.Duration
	daemonSys.Sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
	var base time.Time
	daemonSys.FactoryTick = func(paths.Layout) (factory.TickRecord, bool, error) {
		if base.IsZero() {
			base = time.Now()
		}
		if slept < 40*time.Second { // the first tick, begun
			return factory.TickRecord{PID: 251, At: base}, true, nil
		}
		return factory.TickRecord{PID: 251, At: base.Add(time.Minute)}, true, nil // the second, begun
	}
	if code := dt.run("factory", "install"); code != 0 || !strings.Contains(dt.stdout.String(), "the new factory daemon ticked") {
		t.Fatalf("exit %d; stdout: %s\nstderr: %s", code, dt.stdout, dt.stderr)
	}
	if slept > 41*time.Second {
		t.Fatalf("waited %s, want the wait to end at the second tick's begin", slept)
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
		return newTick(200, true), nil
	}
	if code := dt.run("daemon-restart", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if reads != 1 {
		t.Fatalf("%d reads of the first tick, want 1", reads)
	}
}
