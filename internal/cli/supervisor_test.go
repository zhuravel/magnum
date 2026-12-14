package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// fakeUnit is a systemd unit as `systemctl show` reads it. A SIGTERM to its
// main process ends that process: its pidfile empties, the unit shows
// Restart=always's wait for restartPolls reads, then runs next (0: no
// process starts again).
type fakeUnit struct {
	name                string
	load, active, sub   string
	pid, next           int
	restartPolls, shown int
	user, killMode      string
	oomPolicy, restart  string
	env                 string // its Environment= line
}

// runningUnit is a loaded unit that runs pid and starts next after a
// SIGTERM, with the server's options.
func runningUnit(name string, pid, next int) *fakeUnit {
	return &fakeUnit{name: name, load: "loaded", active: "active", sub: "running", pid: pid, next: next, restartPolls: 2,
		user: "alice", killMode: "process", oomPolicy: "continue", restart: "always", env: "MAGNUM_SUPERVISOR=systemd"}
}

func (u *fakeUnit) show() string {
	if u.active == "activating" && u.sub == "auto-restart" {
		if u.shown >= u.restartPolls && u.next > 0 {
			u.active, u.sub, u.pid, u.next = "active", "running", u.next, 0
		}
		u.shown++
	}
	return fmt.Sprintf("LoadState=%s\nActiveState=%s\nSubState=%s\nMainPID=%d\nNRestarts=0\nResult=success\n"+
		"User=%s\nKillMode=%s\nOOMPolicy=%s\nRestart=%s\nEnvironment=%s\n", u.load, u.active, u.sub, u.pid, u.user, u.killMode, u.oomPolicy,
		u.restart, u.env)
}

// term is a SIGTERM to pid: the unit's main process ends and Restart=always
// waits to start it again.
func (u *fakeUnit) term(pid int) bool {
	if pid != u.pid || pid == 0 {
		return false
	}
	u.active, u.sub, u.pid, u.shown = "activating", "auto-restart", 0, 0
	return true
}

// systemctlUnits answers `systemctl show` for units; any other unit is
// not-found.
func systemctlUnits(units ...*fakeUnit) execx.Rule {
	return execx.Rule{Prefix: []string{"systemctl", "show"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		name := c.Args[len(c.Args)-1]
		for _, u := range units {
			if u.name == name {
				return execx.Result{Stdout: []byte(u.show())}, nil
			}
		}
		return execx.Result{Stdout: []byte("LoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\n")}, nil
	}}
}

// psAt answers ps for pid with comm and the command line args.
func psAt(pid int, comm, args string) (execx.Rule, execx.Rule) {
	p := fmt.Sprint(pid)
	return daemonRuleOK([]string{"ps", "-p", p, "-o", "comm="}, comm+"\n"), daemonRuleOK([]string{"ps", "-p", p, "-o", "args="}, args+"\n")
}

const serverBin = "/home/alice/Projects/magnum/bin/magnum"

// onLinux makes dt's commands run on Linux, under systemd, with u's SIGTERM
// delivered to the units and the pidfiles following them (review: the
// review daemon's, factory: the factory daemon's).
func onLinux(dt *daemonGroupTest, review, factory *fakeUnit) {
	daemonSys.GOOS = func() string { return "linux" }
	pidOf := func(u *fakeUnit) func(paths.Layout) (int, error) {
		return func(paths.Layout) (int, error) {
			if u == nil {
				return 0, nil
			}
			return u.pid, nil
		}
	}
	daemonSys.DaemonPID, daemonSys.FactoryPID = pidOf(review), pidOf(factory)
	daemonSys.Kill = func(pid int, sig syscall.Signal) error {
		dt.killed = append(dt.killed, fmt.Sprintf("%s %d", sig, pid))
		for _, u := range []*fakeUnit{review, factory} {
			if u != nil && sig == syscall.SIGTERM && u.term(pid) {
				return nil
			}
		}
		return nil
	}
}

// newSystemdTest is the daemon group's harness on Linux with the review
// and the factory daemon's units (nil: systemd does not load it) and rules.
func newSystemdTest(t *testing.T, review, factory *fakeUnit, rules ...execx.Rule) *daemonGroupTest {
	t.Helper()
	storetest.Serial(t) // newDaemonGroupTest swaps daemonSys
	var units []*fakeUnit
	for _, u := range []*fakeUnit{review, factory} {
		if u != nil {
			units = append(units, u)
		}
	}
	dt := newDaemonGroupTest(t, append([]execx.Rule{systemctlUnits(units...)}, rules...)...)
	onLinux(dt, review, factory)
	return dt
}

// adminLines are the backquoted sudo lines of out: what magnum asks the
// admin to type.
func adminLines(out string) []string {
	return regexp.MustCompile("`sudo [^`]*`").FindAllString(out, -1)
}

// Under systemd daemon-restart sends SIGTERM to the unit's main process,
// once ps shows it is the review daemon, and waits for the new main process
// Restart=always starts, then for its first tick: no launchctl, no
// systemctl that changes anything.
func TestDaemonRestartUnderSystemdTermsTheUnitsMainProcessAndWaitsForTheNewOne(t *testing.T) {
	unit := runningUnit("magnum-review.service", 100, 200)
	comm, args := psAt(100, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, unit, nil, comm, args)
	if code := dt.run("daemon-restart"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if strings.Join(dt.killed, ",") != "terminated 100" {
		t.Fatalf("signals = %v, want one SIGTERM to the unit's main process", dt.killed)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
		t.Fatalf("launchctl ran %d times under systemd", n)
	}
	for _, call := range dt.fake.CallsWithPrefix("systemctl") {
		if call.Args[0] != "show" {
			t.Fatalf("systemctl %v: magnum only reads units", call.Args)
		}
	}
	out := dt.stdout.String()
	actContains(t, out, "restarted magnum-review.service via systemd (active (running), pid 200)")
	actContains(t, out, "the new review daemon ticked")
}

// A unit the admin stopped runs no daemon, and magnum starts no unit: the
// restart is refused before any signal, naming only the admin helper's
// verb.
func TestDaemonRestartUnderSystemdRefusesAStoppedUnitNamingOnlyTheAdminsVerb(t *testing.T) {
	unit := &fakeUnit{name: "magnum-review.service", load: "loaded", active: "inactive", sub: "dead"}
	dt := newSystemdTest(t, unit, nil)
	if code := dt.run("daemon-restart"); code != 1 {
		t.Fatalf("exit %d, want 1; stderr: %s", code, dt.stderr)
	}
	if len(dt.killed) != 0 {
		t.Fatalf("signalled %v", dt.killed)
	}
	if got := adminLines(dt.stderr.String()); len(got) != 1 || got[0] != "`sudo magnum-units start review`" {
		t.Fatalf("admin lines = %q, want only the start verb; stderr: %s", got, dt.stderr)
	}
}

// A daemon started by hand holds the lock, so the unit's copy would exit at
// once: it is stopped first, then the unit gets its restart.
func TestDaemonRestartUnderSystemdStopsADaemonRunByHandFirst(t *testing.T) {
	unit := &fakeUnit{name: "magnum-review.service", load: "loaded", active: "activating", sub: "auto-restart", next: 300, restartPolls: 2} // daemon-restart reads it twice before its wait
	comm, args := psAt(250, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, unit, nil, comm, args)
	hand := 250
	daemonSys.DaemonPID = func(paths.Layout) (int, error) {
		if hand > 0 {
			return hand, nil
		}
		return unit.pid, nil
	}
	daemonSys.Kill = func(pid int, sig syscall.Signal) error {
		dt.killed = append(dt.killed, fmt.Sprintf("%s %d", sig, pid))
		if pid == hand {
			hand = 0
		}
		return nil
	}
	if code := dt.run("daemon-restart"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if strings.Join(dt.killed, ",") != "terminated 250" {
		t.Fatalf("signals = %v, want one SIGTERM to the daemon run by hand", dt.killed)
	}
	actContains(t, dt.stdout.String(), "stopped the daemon running outside systemd (pid 250)")
	actContains(t, dt.stdout.String(), "pid 300")
}

// When no new main process comes, the command says so with the unit's
// state and where to read why, and exits 1.
func TestDaemonRestartUnderSystemdSaysWhenNoNewDaemonStarts(t *testing.T) {
	unit := runningUnit("magnum-review.service", 100, 0)
	comm, args := psAt(100, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, unit, nil, comm, args)
	if code := dt.run("daemon-restart"); code != 1 {
		t.Fatalf("exit %d, want 1; stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stderr.String(), "no new daemon was running after")
	actContains(t, dt.stderr.String(), "activating (auto-restart)")
	actContains(t, dt.stderr.String(), "journalctl _SYSTEMD_UNIT=magnum-review.service")
}

// A main process that ps does not show as the review daemon is never
// signalled.
func TestDaemonRestartUnderSystemdRefusesToSignalAMainProcessThatIsNoDaemon(t *testing.T) {
	unit := runningUnit("magnum-review.service", 100, 200)
	comm, args := psAt(100, "/usr/bin/vim", "/usr/bin/vim notes")
	dt := newSystemdTest(t, unit, nil, comm, args)
	if code := dt.run("daemon-restart"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if len(dt.killed) != 0 {
		t.Fatalf("signalled %v", dt.killed)
	}
	actContains(t, dt.stderr.String(), "not a magnum daemon; refusing to signal it")
}

// Without a unit systemd loads, a daemon run by hand is stopped and the
// command says nothing starts it again, as the Mac's does without launchd.
func TestDaemonRestartUnderSystemdWithoutTheUnitStopsTheDaemonAndSaysNothingStartsIt(t *testing.T) {
	comm, args := psAt(250, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, nil, nil, comm, args)
	hand := 250
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return hand, nil }
	daemonSys.Kill = func(pid int, sig syscall.Signal) error {
		dt.killed = append(dt.killed, fmt.Sprintf("%s %d", sig, pid))
		hand = 0
		return nil
	}
	if code := dt.run("daemon-restart"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, dt.stderr.String(), "systemd does not run magnum (magnum-review.service is not loaded (not-found)), so nothing starts it again")
}

// [daemon] systemd_unit names the unit the commands read.
func TestDaemonRestartUnderSystemdReadsTheConfiguredUnit(t *testing.T) {
	unit := runningUnit("magnum@review.service", 100, 200)
	comm, args := psAt(100, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, unit, nil, comm, args)
	cfg := *dt.ctx.preset
	cfg.Daemon.SystemdUnit = "magnum@review.service"
	dt.ctx.preset = &cfg
	if code := dt.run("daemon-restart"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "restarted magnum@review.service via systemd")
}

// install under systemd writes no LaunchAgent and runs no launchctl: it
// restarts the unit on the new build as daemon-restart does.
func TestInstallUnderSystemdRestartsTheUnitAndWritesNoPlist(t *testing.T) {
	unit := runningUnit("magnum-review.service", 100, 200)
	comm, args := psAt(100, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, unit, nil, comm, args)
	dt.writeBinary(t)
	if code := dt.run("install"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if strings.Join(dt.killed, ",") != "terminated 100" {
		t.Fatalf("signals = %v", dt.killed)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
		t.Fatalf("launchctl ran %d times", n)
	}
	if _, err := os.Stat(filepath.Join(dt.userHome, "Library", "LaunchAgents")); !os.IsNotExist(err) {
		t.Fatalf("install made the LaunchAgents folder under systemd: %v", err)
	}
	actContains(t, dt.stdout.String(), "restarted magnum-review.service via systemd (active (running), pid 200)")
}

// install's dry run under systemd says what it would signal and changes
// nothing.
func TestInstallDryRunUnderSystemdSignalsNothing(t *testing.T) {
	unit := runningUnit("magnum-review.service", 100, 200)
	dt := newSystemdTest(t, unit, nil)
	if code := dt.run("install", "--dry-run"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if len(dt.killed) != 0 {
		t.Fatalf("signalled %v", dt.killed)
	}
	actContains(t, dt.stdout.String(), "dry-run: would send SIGTERM to pid 100, the main process of magnum-review.service")
}

// install cannot make a unit: without one systemd loads it refuses and
// stops nothing.
func TestInstallUnderSystemdWithoutTheUnitRefuses(t *testing.T) {
	dt := newSystemdTest(t, nil, nil)
	dt.writeBinary(t)
	if code := dt.run("install"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, dt.stderr.String(), "systemd does not load magnum-review.service")
	actContains(t, dt.stderr.String(), "magnum never writes a unit")
}

// factory install under systemd restarts the factory's unit and waits for
// the new factory daemon's first tick.
func TestFactoryInstallUnderSystemdRestartsTheFactoryUnitAndWaitsForItsFirstTick(t *testing.T) {
	unit := runningUnit("magnum-factory.service", 400, 500)
	comm, args := psAt(400, serverBin, serverBin+" factory daemon")
	dt := newSystemdTest(t, nil, unit, comm, args)
	dt.writeBinary(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 400, Work: []factory.WorkItem{}})
	if code := dt.run("factory", "install"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if strings.Join(dt.killed, ",") != "terminated 400" {
		t.Fatalf("signals = %v", dt.killed)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
		t.Fatalf("launchctl ran %d times", n)
	}
	out := dt.stdout.String()
	actContains(t, out, "restarted magnum-factory.service via systemd (active (running), pid 500)")
	actContains(t, out, "the new factory daemon ticked")
}

// Only the admin stops a unit: daemon-stop, uninstall and factory uninstall
// refuse under systemd, signal nothing and name only the helper's verb.
func TestStopAndUninstallUnderSystemdRefuseNamingOnlyTheAdminsVerb(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"daemon-stop"}, "`sudo magnum-units stop review`"},
		{[]string{"uninstall"}, "`sudo magnum-units stop review`"},
		{[]string{"factory", "uninstall"}, "`sudo magnum-units stop factory`"},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			review := runningUnit("magnum-review.service", 100, 200)
			fact := runningUnit("magnum-factory.service", 400, 500)
			dt := newSystemdTest(t, review, fact)
			if code := dt.run(c.args[0], c.args[1:]...); code != 1 {
				t.Fatalf("exit %d, want 1; stdout %s", code, dt.stdout)
			}
			if len(dt.killed) != 0 {
				t.Fatalf("signalled %v", dt.killed)
			}
			if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
				t.Fatalf("launchctl ran %d times", n)
			}
			if got := adminLines(dt.stderr.String() + dt.stdout.String()); len(got) != 1 || got[0] != c.want {
				t.Fatalf("admin lines = %q, want only %s; stderr: %s", got, c.want, dt.stderr)
			}
		})
	}
}

// A daemon run by hand while the unit runs nothing is the account's own:
// daemon-stop stops it as on the Mac.
func TestDaemonStopUnderSystemdStopsADaemonRunByHandWhileTheUnitIsStopped(t *testing.T) {
	unit := &fakeUnit{name: "magnum-review.service", load: "loaded", active: "inactive", sub: "dead"}
	comm, args := psAt(250, serverBin, serverBin+" daemon")
	dt := newSystemdTest(t, unit, nil, comm, args)
	hand := 250
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return hand, nil }
	daemonSys.Kill = func(pid int, sig syscall.Signal) error {
		dt.killed = append(dt.killed, fmt.Sprintf("%s %d", sig, pid))
		hand = 0
		return nil
	}
	if code := dt.run("daemon-stop"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if strings.Join(dt.killed, ",") != "terminated 250" {
		t.Fatalf("signals = %v", dt.killed)
	}
	actContains(t, dt.stdout.String(), "stopped the daemon running outside systemd (pid 250)")
}

// While the unit runs, daemon-stop names the admin's verb before any word
// of the rounds in flight (--now would not help); a daemon run by hand
// while the unit is stopped keeps the rounds' guard.
func TestDaemonStopUnderSystemdNamesTheAdminBeforeTheRoundsInFlight(t *testing.T) {
	dt := newSystemdTest(t, runningUnit("magnum-review.service", 100, 200), nil)
	seedRoundInFlight(t, dt)
	if code := dt.run("daemon-stop"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got := adminLines(dt.stderr.String()); len(got) != 1 || got[0] != "`sudo magnum-units stop review`" || strings.Contains(dt.stderr.String(), "--now") {
		t.Fatalf("stderr names %q:\n%s", got, dt.stderr)
	}

	unit := &fakeUnit{name: "magnum-review.service", load: "loaded", active: "inactive", sub: "dead"}
	comm, args := psAt(250, serverBin, serverBin+" daemon")
	dt = newSystemdTest(t, unit, nil, comm, args)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 250, nil }
	seedRoundInFlight(t, dt)
	if code := dt.run("daemon-stop"); code != 1 {
		t.Fatalf("hand-run daemon with a round in flight: exit %d, want 1", code)
	}
	actContains(t, dt.stderr.String(), "talkable/talkable#42 (reviewing)", "--now")
	if len(dt.killed) != 0 || len(adminLines(dt.stderr.String())) != 0 {
		t.Fatalf("signalled %v or named the admin:\n%s", dt.killed, dt.stderr)
	}
}

// A daemon counts as supervised, so it may exit for a new build, a saved
// config, a landed skill or a move of its panes, under launchd (its job's
// label in XPC_SERVICE_NAME) and, off macOS, under a systemd unit
// (MAGNUM_SUPERVISOR=systemd with systemd's INVOCATION_ID), and not in a
// terminal.
func TestADaemonCountsAsSupervisedUnderLaunchdAndUnderASystemdUnit(t *testing.T) {
	storetest.Serial(t) // newDaemonGroupTest swaps daemonSys
	dt := newDaemonGroupTest(t)
	daemonSys.GOOS = func() string { return "linux" }
	for _, c := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"launchd", map[string]string{"XPC_SERVICE_NAME": "zhuravel.magnum"}, true},
		{"systemd", map[string]string{"MAGNUM_SUPERVISOR": "systemd", "INVOCATION_ID": "9f8e7d6c"}, true},
		{"the unit's variable alone", map[string]string{"MAGNUM_SUPERVISOR": "systemd"}, false},
		{"another job's label", map[string]string{"XPC_SERVICE_NAME": "0"}, false},
		{"a terminal", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := supervisedBy(func(k string) string { return c.env[k] }, "zhuravel.magnum"); got != c.want {
				t.Fatalf("supervisedBy = %v, want %v", got, c.want)
			}
		})
	}
	daemonSys.Getenv = func(k string) string {
		return map[string]string{"MAGNUM_SUPERVISOR": "systemd", "INVOCATION_ID": "9f8e7d6c"}[k]
	}
	if o := daemonEngineOptions(dt.ctx, daemonOptions{DryRun: true}); !o.Supervised {
		t.Fatalf("the review daemon under its systemd unit: %+v", o)
	}
}

// On macOS the systemd variables change nothing, as on master: a shell
// that exported MAGNUM_SUPERVISOR=systemd (and an INVOCATION_ID) leaves the
// daemon unsupervised and the commands on launchd's path.
func TestTheMacIgnoresTheSystemdVariables(t *testing.T) {
	storetest.Serial(t) // newDaemonGroupTest swaps daemonSys
	dt := newDaemonGroupTest(t,
		daemonRuleOK([]string{"launchctl", "print"}, launchctlPrint("running", 100)),
		daemonRuleOK([]string{"launchctl", "bootout"}, ""),
	)
	env := map[string]string{"MAGNUM_SUPERVISOR": "systemd", "INVOCATION_ID": "9f8e7d6c"}
	daemonSys.Getenv = func(k string) string { return env[k] }
	if daemonSys.underSystemd() {
		t.Fatal("the Mac takes the systemd path for the variables alone")
	}
	if supervisedBy(func(k string) string { return env[k] }, "zhuravel.magnum") {
		t.Fatal("a daemon on the Mac counts as supervised for the systemd variables")
	}
	if o := daemonEngineOptions(dt.ctx, daemonOptions{DryRun: true}); o.Supervised {
		t.Fatalf("the review daemon on the Mac: %+v", o)
	}
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	if code := dt.run("daemon-stop"); code != 0 {
		t.Fatalf("daemon-stop: exit %d, stderr %s", code, dt.stderr)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout")); n != 1 || len(dt.fake.CallsWithPrefix("systemctl")) != 0 {
		t.Fatalf("bootout %d, systemctl %d: the Mac's daemon-stop left launchd", n, len(dt.fake.CallsWithPrefix("systemctl")))
	}
}

// After install --drain's wait the unit is read again: when systemd
// started a new main process during the drain (the old daemon exited for
// the new build), that process gets no SIGTERM, neither as the unit's nor
// as "a daemon run by hand", since it runs the binary install checked; a
// build that came during the drain restarts the new process as the unit's
// main process. A daemon run by hand that holds the lock while the unit
// restarts copies that exit at once is stopped first, as on the Mac: the
// unit's new main process is then no proof of the build. A unit the admin
// stopped meanwhile is refused with the helper's start verb, and one
// systemd no longer loads with the infrastructure's fix.
func TestInstallDrainUnderSystemdReadsTheUnitAgainAfterTheDrain(t *testing.T) {
	setup := func(t *testing.T, during func(dt *daemonGroupTest, unit *fakeUnit)) (*daemonGroupTest, *fakeUnit) {
		t.Helper()
		unit := runningUnit("magnum-review.service", 100, 200)
		c100, a100 := psAt(100, serverBin, serverBin+" daemon")
		c300, a300 := psAt(300, serverBin, serverBin+" daemon")
		c250, a250 := psAt(250, serverBin, serverBin+" daemon")
		dt := newSystemdTest(t, unit, nil, c100, a100, c300, a300, c250, a250)
		dt.writeBinary(t)
		seedRoundInFlight(t, dt)
		sleeps := 0
		daemonSys.Sleep = func(context.Context, time.Duration) error {
			sleeps++
			if sleeps == 1 {
				during(dt, unit)
				finishRound(t, dt)
			}
			return nil
		}
		return dt, unit
	}
	newBuild := func(_ *daemonGroupTest, unit *fakeUnit) {
		unit.pid = 300 // the old daemon exited for the new build; Restart=always started 300
	}

	t.Run("a restart during the drain", func(t *testing.T) {
		dt, _ := setup(t, newBuild)
		if code := dt.run("install", "--drain"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		if len(dt.killed) != 0 {
			t.Fatalf("signals = %v, want none: the unit's new main process runs the build install checked", dt.killed)
		}
		out := dt.stdout.String()
		if strings.Contains(out, "outside systemd") {
			t.Fatalf("the unit's own new daemon was taken for one run by hand:\n%s", out)
		}
		actContains(t, out, "systemd restarted magnum-review.service during the wait (pid 100, now pid 300) after the binary on disk was built: "+
			"it runs that build, so nothing is restarted again")
	})

	t.Run("a build during the drain", func(t *testing.T) {
		dt, _ := setup(t, func(dt *daemonGroupTest, unit *fakeUnit) {
			newBuild(dt, unit)
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(dt.ctx.Layout.Binary(), later, later); err != nil {
				t.Fatal(err)
			}
		})
		if code := dt.run("install", "--drain"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		if strings.Join(dt.killed, ",") != "terminated 300" {
			t.Fatalf("signals = %v, want one SIGTERM to the unit's main process now", dt.killed)
		}
		out := dt.stdout.String()
		if strings.Contains(out, "outside systemd") {
			t.Fatalf("the unit's own new daemon was taken for one run by hand:\n%s", out)
		}
		actContains(t, out, "systemd's unit magnum-review.service runs pid 300 now (pid 100 before the wait)",
			"restarted magnum-review.service via systemd (active (running), pid 200)")
		if n := len(dt.fake.CallsWithPrefix(dt.ctx.Layout.Binary(), "config")); n != 2 {
			t.Fatalf("the build was checked %d times, want again after the drain", n)
		}
	})

	t.Run("a daemon run by hand beside the unit's copies", func(t *testing.T) {
		dt, _ := setup(t, newBuild) // the unit's copy 300 exits "already running" in a moment
		hand := 250
		daemonSys.DaemonPID = func(paths.Layout) (int, error) { return hand, nil }
		kill := daemonSys.Kill
		daemonSys.Kill = func(pid int, sig syscall.Signal) error {
			if pid != hand {
				return kill(pid, sig)
			}
			dt.killed = append(dt.killed, fmt.Sprintf("%s %d", sig, pid))
			hand = 0
			return nil
		}
		if code := dt.run("install", "--drain"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		if strings.Join(dt.killed, ",") != "terminated 250,terminated 300" {
			t.Fatalf("signals = %v, want the daemon run by hand stopped first, then the unit's main process", dt.killed)
		}
		out := dt.stdout.String()
		if strings.Contains(out, "nothing is restarted again") {
			t.Fatalf("the restart was skipped while a daemon run by hand held the lock:\n%s", out)
		}
		actContains(t, out, "stopped the daemon running outside systemd (pid 250)",
			"restarted magnum-review.service via systemd (active (running), pid 200)")
	})

	t.Run("a stop during the drain", func(t *testing.T) {
		dt, _ := setup(t, func(_ *daemonGroupTest, unit *fakeUnit) {
			unit.active, unit.sub, unit.pid = "inactive", "dead", 0
		})
		if code := dt.run("install", "--drain"); code != 1 {
			t.Fatalf("exit %d, want 1; stdout: %s", code, dt.stdout)
		}
		if len(dt.killed) != 0 {
			t.Fatalf("signals = %v", dt.killed)
		}
		if got := adminLines(dt.stderr.String()); len(got) != 1 || got[0] != "`sudo magnum-units start review`" {
			t.Fatalf("admin lines = %q:\n%s", got, dt.stderr)
		}
	})

	t.Run("a unit gone during the drain", func(t *testing.T) {
		dt, _ := setup(t, func(_ *daemonGroupTest, unit *fakeUnit) {
			unit.load, unit.active, unit.sub, unit.pid = "not-found", "inactive", "dead", 0
		})
		if code := dt.run("install", "--drain"); code != 1 {
			t.Fatalf("exit %d, want 1; stdout: %s", code, dt.stdout)
		}
		if len(dt.killed) != 0 {
			t.Fatalf("signals = %v", dt.killed)
		}
		if got := adminLines(dt.stderr.String()); len(got) != 0 {
			t.Fatalf("admin lines = %q, want none: the admin's start verb cannot start a unit systemd does not load:\n%s", got, dt.stderr)
		}
		actContains(t, dt.stderr.String(), "systemd does not load magnum-review.service (not loaded (not-found))",
			"fix: install the unit from the infrastructure repository, then re-run magnum install")
	})
}

// The restart knows a daemon by Linux's ps too: procps prints comm as the
// bare name (magnum) and the path only in args.
func TestTheRestartKnowsTheDaemonsByLinuxsPs(t *testing.T) {
	t.Run("review", func(t *testing.T) {
		unit := runningUnit("magnum-review.service", 100, 200)
		comm, args := psAt(100, "magnum", serverBin+" daemon")
		dt := newSystemdTest(t, unit, nil, comm, args)
		if code := dt.run("daemon-restart"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		if strings.Join(dt.killed, ",") != "terminated 100" {
			t.Fatalf("signals = %v", dt.killed)
		}
	})
	t.Run("factory", func(t *testing.T) {
		unit := runningUnit("magnum-factory.service", 400, 500)
		comm, args := psAt(400, "magnum", serverBin+" factory daemon")
		dt := newSystemdTest(t, nil, unit, comm, args)
		dt.writeBinary(t)
		writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 400, Work: []factory.WorkItem{}})
		if code := dt.run("factory", "install"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		if strings.Join(dt.killed, ",") != "terminated 400" {
			t.Fatalf("signals = %v", dt.killed)
		}
	})
	t.Run("not a daemon", func(t *testing.T) {
		unit := runningUnit("magnum-review.service", 100, 200)
		comm, args := psAt(100, "magnum", serverBin+" status --watch")
		dt := newSystemdTest(t, unit, nil, comm, args)
		if code := dt.run("daemon-restart"); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		if len(dt.killed) != 0 {
			t.Fatalf("signalled %v a magnum that is no daemon", dt.killed)
		}
	})
}

// When systemctl cannot tell whether systemd loads the factory's unit, the
// controls keep the factory while its daemon runs and say why; with no
// factory daemon running they leave it out and say so, naming --factory.
func TestTheFactoryStaysInTheControlsWhenSystemctlCannotTell(t *testing.T) {
	failing := execx.Rule{Prefix: []string{"systemctl", "show"}, Err: errors.New("Failed to connect to bus: No such file or directory")}
	for _, c := range []struct {
		name    string
		pid     int
		factory bool
		words   string
	}{
		{"a factory daemon runs", 400, true, "the factory daemon runs (pid 400), so it is in"},
		{"none runs", 0, false, "no factory daemon runs, so it is left out (--factory includes it)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			storetest.Serial(t) // newDaemonGroupTest swaps daemonSys
			dt := newDaemonGroupTest(t, failing)
			daemonSys.GOOS = func() string { return "linux" }
			old := controlSys
			t.Cleanup(func() { controlSys = old })
			controlSys.FactoryPID = func(context.Context, paths.Layout) (int, error) { return c.pid, nil }
			got := (controlScope{}).resolve(dt.ctx)
			if !got.review || got.factory != c.factory {
				t.Fatalf("scope = %+v, want the factory %v", got, c.factory)
			}
			actContains(t, dt.stderr.String(), "cannot tell whether systemd loads magnum-factory.service", "Failed to connect to bus", c.words)
		})
	}
}

// Off macOS the drain's boot and each daemon's start read Linux's boot id
// and btime from /proc, and run no sysctl.
func TestTheControlsReadTheBootFromProcOffMacOS(t *testing.T) {
	storetest.Serial(t) // newDaemonGroupTest swaps daemonSys
	dt := newDaemonGroupTest(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sys", "kernel", "random"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sys", "kernel", "random", "boot_id"), []byte("6f3c2a1e-9b8d-4c7e-a5f4-3e2d1c0b9a87\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("cpu  1 2 3\nbtime 1765200000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	daemonSys.GOOS, daemonSys.ProcRoot = func() string { return "linux" }, root
	b, err := controlSys.Boot(t.Context())
	if err != nil || b.Session != "6f3c2a1e-9b8d-4c7e-a5f4-3e2d1c0b9a87" || b.Time.Unix() != 1765200000 {
		t.Fatalf("boot = %+v, %v", b, err)
	}
	if n := len(dt.fake.Calls); n != 0 {
		t.Fatalf("ran %d commands, want none", n)
	}
}

// Off macOS "the factory is installed" is its unit loaded in systemd, not a
// plist: drain, pause and resume reach the factory with no flag while it
// is, and leave it out while systemd does not know the unit.
func TestTheFactoryCountsAsInstalledWhileSystemdLoadsItsUnit(t *testing.T) {
	unit := runningUnit("magnum-factory.service", 400, 0)
	dt := newSystemdTest(t, nil, unit)
	old := controlSys
	t.Cleanup(func() { controlSys = old })
	controlSys.FactoryInstalled = func(paths.Layout) bool {
		t.Error("looked for the factory's plist under systemd")
		return false
	}
	if got := (controlScope{}).resolve(dt.ctx); !got.review || !got.factory {
		t.Fatalf("scope = %+v, want both daemons while systemd loads the factory's unit", got)
	}
	unit.load = "not-found"
	if got := (controlScope{}).resolve(dt.ctx); !got.review || got.factory {
		t.Fatalf("scope = %+v, want the review daemon alone without the unit", got)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
		t.Fatalf("launchctl ran %d times", n)
	}
}

// TestTheSettingsScreenAsksTheSystemdUnitWhetherTheDaemonRestartsByItself:
// off macOS a saved config restarts the daemon by itself only while the
// daemon is its systemd unit's main process, and the screen says so
// without naming launchd; launchctl is never run.
func TestTheSettingsScreenAsksTheSystemdUnitWhetherTheDaemonRestartsByItself(t *testing.T) {
	dt := newSystemdTest(t, runningUnit("review-example.service", 4242, 0), nil)
	cfg := config.Defaults()
	cfg.Daemon.SystemdUnit = "review-example.service"
	ctx := context.Background()
	if !daemonSupervised(ctx, dt.fake, cfg, 4242) {
		t.Error("the unit's main process is not supervised")
	}
	if daemonSupervised(ctx, dt.fake, cfg, 999) {
		t.Error("a daemon run beside the unit counts as supervised")
	}
	if daemonSupervised(ctx, dt.fake, config.Defaults(), 4242) {
		t.Error("a daemon counts as the main process of a unit systemd does not load")
	}
	if got := notSupervisedText(); got != "the daemon is not its systemd unit's main process, so it cannot restart by itself: run `magnum daemon-restart --when-idle`" {
		t.Errorf("text = %q", got)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
		t.Errorf("launchctl ran %d times", n)
	}
}
