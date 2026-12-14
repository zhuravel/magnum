package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/systemd"
)

// doctorUnits makes d read units as systemd's (any other unit is
// not-found) in place of launchd, doctor running as alice.
func doctorUnits(d *doctorDeps, units ...systemd.Unit) {
	d.Launchd, d.RunUser = nil, "alice"
	d.Systemd = func(_ context.Context, name string) (systemd.Unit, error) {
		for _, u := range units {
			if u.Name == name {
				return u, nil
			}
		}
		return systemd.Unit{Name: name, LoadState: "not-found", ActiveState: "inactive", SubState: "dead"}, nil
	}
}

// serverUnit is a running unit with the server's options.
func serverUnit(name string, pid int) systemd.Unit {
	u := activeUnit(name, pid)
	u.User, u.KillMode, u.OOMPolicy, u.Restart, u.Supervisor = "alice", "process", "continue", "always", "systemd"
	return u
}

// doctorChecksNamed are the checks of cs named name, in order.
func doctorChecksNamed(cs []doctorCheck, name string) []doctorCheck {
	return slices.DeleteFunc(slices.Clone(cs), func(c doctorCheck) bool { return c.Name != name })
}

// TestDoctorChecksTheSystemdUnitsOffMacOS: off macOS doctor reads the
// daemons' systemd units in place of launchd's job and the plists: the
// review daemon's unit runs, a factory with no unit is a SKIP, and the
// loaded unit runs as doctor's account with the options magnum needs; no
// launchd check runs.
func TestDoctorChecksTheSystemdUnitsOffMacOS(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	doctorUnits(&d, serverUnit(systemd.DefaultReviewUnit, 77))
	cs := doctorRun(context.Background(), d)
	for _, name := range []string{"launchd", "launchd class", "launchd mise"} {
		if got := doctorChecksNamed(cs, name); len(got) > 0 {
			t.Errorf("a launchd check off macOS: %+v", got)
		}
	}
	m := doctorByName(cs)
	if c := m["systemd"]; c.Status != doctorPass || !strings.Contains(c.Detail, "the review daemon's systemd unit magnum-review.service is active (running), pid 77") {
		t.Errorf("systemd = %+v", c)
	}
	if c := m["systemd factory"]; c.Status != doctorSkip || !strings.Contains(c.Detail, "systemd loads no unit magnum-factory.service (not loaded (not-found))") {
		t.Errorf("systemd factory = %+v", c)
	}
	units := doctorChecksNamed(cs, "systemd unit")
	if len(units) != 1 || units[0].Status != doctorPass ||
		units[0].Detail != "magnum-review.service runs as alice with KillMode=process, OOMPolicy=continue, Restart=always and MAGNUM_SUPERVISOR=systemd in its Environment" {
		t.Errorf("systemd unit = %+v", units)
	}
}

// TestDoctorNamesEachWrongUnitOptionAsAChangeInTheInfrastructure: a unit
// that runs as another account, kills the daemon's children, stops on one
// child's OOM death or does not start again after every exit gets a WARN
// naming each wrong option, and its fix is a change in the server's
// infrastructure repository, never a command.
func TestDoctorNamesEachWrongUnitOptionAsAChangeInTheInfrastructure(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	factory := serverUnit(systemd.DefaultFactoryUnit, 88)
	factory.User, factory.KillMode, factory.OOMPolicy, factory.Restart, factory.Supervisor = "", "control-group", "stop", "on-failure", ""
	doctorUnits(&d, serverUnit(systemd.DefaultReviewUnit, 77), factory)
	units := doctorChecksNamed(doctorSystemd(context.Background(), d), "systemd unit")
	if len(units) != 2 || units[0].Status != doctorPass {
		t.Fatalf("systemd unit = %+v", units)
	}
	c := units[1]
	for _, want := range []string{"magnum-factory.service: it runs as root (no User=), not as alice", "KillMode=control-group", "OOMPolicy=stop", "Restart=on-failure",
		"its Environment has no MAGNUM_SUPERVISOR=systemd: the daemon never restarts by itself (for a new build, a saved config, a landed skill or a move of its panes), while status says it does"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("detail misses %q: %s", want, c.Detail)
		}
	}
	if c.Status != doctorWarn || c.Fix != doctorUnitInfra+": set User=alice, KillMode=process, OOMPolicy=continue, Restart=always, Environment=MAGNUM_SUPERVISOR=systemd in magnum-factory.service there and apply it" {
		t.Errorf("check = %+v", c)
	}
	if strings.Contains(c.Fix, "sudo") || strings.Contains(c.Fix, "systemctl") {
		t.Errorf("the fix names a command: %s", c.Fix)
	}

	// Only what is wrong is named.
	factory = serverUnit(systemd.DefaultFactoryUnit, 88)
	factory.Restart = "on-failure"
	doctorUnits(&d, serverUnit(systemd.DefaultReviewUnit, 77), factory)
	c = doctorChecksNamed(doctorSystemd(context.Background(), d), "systemd unit")[1]
	if strings.Contains(c.Detail, "KillMode") || !strings.HasSuffix(c.Fix, ": set Restart=always in magnum-factory.service there and apply it") {
		t.Errorf("check = %+v", c)
	}

	// A unit whose Environment does not mark it: the daemon never counts as
	// supervised, while its pid is the unit's main process.
	review := serverUnit(systemd.DefaultReviewUnit, 77)
	review.Supervisor = ""
	doctorUnits(&d, review)
	c = doctorChecksNamed(doctorSystemd(context.Background(), d), "systemd unit")[0]
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "magnum-review.service: its Environment has no MAGNUM_SUPERVISOR=systemd") ||
		!strings.HasSuffix(c.Fix, ": set Environment=MAGNUM_SUPERVISOR=systemd in magnum-review.service there and apply it") {
		t.Errorf("check = %+v", c)
	}
}

// TestDoctorSaysWhatAReviewUnitThatDoesNotRunNeeds: a review unit systemd
// does not load is a change in the infrastructure, a stopped one the admin
// helper's start verb and nothing more, one that keeps restarting its
// journal and magnum's log, and a systemctl that cannot tell a WARN of its
// own.
func TestDoctorSaysWhatAReviewUnitThatDoesNotRunNeeds(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	ctx := context.Background()
	review := func(u systemd.Unit) doctorCheck {
		t.Helper()
		doctorUnits(&d, u)
		return doctorByName(doctorSystemd(ctx, d))["systemd"]
	}

	c := review(systemd.Unit{Name: "other.service"}) // no magnum-review.service
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "systemd loads no unit magnum-review.service (not loaded (not-found)): the review daemon does not run in the background") ||
		!strings.HasPrefix(c.Fix, doctorUnitInfra+": add magnum-review.service there and apply it") {
		t.Errorf("not loaded = %+v", c)
	}

	stopped := serverUnit(systemd.DefaultReviewUnit, 0)
	stopped.ActiveState, stopped.SubState = "inactive", "dead"
	c = review(stopped)
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "is inactive (dead): nothing runs the review daemon") {
		t.Errorf("stopped = %+v", c)
	}
	if got := adminLines(c.Fix); !slices.Equal(got, []string{"`sudo magnum-units start review`"}) || strings.Count(c.Fix, "sudo") != 1 {
		t.Errorf("stopped fix names %q: %s", got, c.Fix)
	}

	looping := serverUnit(systemd.DefaultReviewUnit, 0)
	looping.ActiveState, looping.SubState, looping.Result, looping.NRestarts = "activating", "auto-restart", "exit-code", 3
	c = review(looping)
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "is activating (auto-restart), result exit-code; systemd restarted it 3 times") ||
		c.Fix != "read `magnum logs` and `journalctl _SYSTEMD_UNIT=magnum-review.service` (systemd's capture of its output)" {
		t.Errorf("restarting = %+v", c)
	}

	d.Systemd = func(_ context.Context, name string) (systemd.Unit, error) {
		return systemd.Unit{Name: name}, errors.New("systemctl show " + name + ": no bus")
	}
	cs := doctorSystemd(ctx, d)
	if c := doctorByName(cs)["systemd"]; c.Status != doctorWarn || c.Detail != "could not ask systemctl about magnum-review.service: systemctl show magnum-review.service: no bus" {
		t.Errorf("unknown = %+v", c)
	}
	if units := doctorChecksNamed(cs, "systemd unit"); len(units) != 0 {
		t.Errorf("options checked of a unit systemctl did not read: %+v", units)
	}
}

// TestDoctorReadsTheUnitsStateAndOptionsFromSystemctlShow: doctor asks
// systemctl show for the unit's state and its options at once, the units
// [daemon] and [factory] systemd_unit name.
func TestDoctorReadsTheUnitsStateAndOptionsFromSystemctlShow(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	d.Config.Daemon.SystemdUnit, d.Config.Factory.SystemdUnit = "review-example.service", "factory-example.service"
	f := &execx.Fake{Rules: []execx.Rule{systemctlUnits(runningUnit("review-example.service", 77, 0))}}
	d.Launchd, d.RunUser, d.Systemd = nil, "alice", doctorUnitShow(f)
	cs := doctorSystemd(context.Background(), d)
	if c := doctorByName(cs)["systemd"]; c.Status != doctorPass || !strings.Contains(c.Detail, "review-example.service is active (running), pid 77") {
		t.Errorf("systemd = %+v", c)
	}
	if units := doctorChecksNamed(cs, "systemd unit"); len(units) != 1 || units[0].Status != doctorPass {
		t.Errorf("systemd unit = %+v", units)
	}
	calls := f.CallsWithPrefix("systemctl", "show")
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []string{"show", "--no-pager", "-p",
		"LoadState,ActiveState,SubState,MainPID,NRestarts,Result,User,KillMode,OOMPolicy,Restart,Environment", "--", "review-example.service"}) ||
		calls[1].Args[len(calls[1].Args)-1] != "factory-example.service" {
		t.Errorf("systemctl calls = %+v", calls)
	}
}

// TestNoRexJobIsReadOrNamedOffMacOS: off macOS no launchd job runs a Rex
// server, so status reads none (launchctl never runs) and doctor's fix of
// a Rex server that does not answer names no launchctl.
func TestNoRexJobIsReadOrNamedOffMacOS(t *testing.T) {
	t.Run("status", func(t *testing.T) {
		dt := panesTest(t)
		dt.selectPanes("rex", "herdr-core")
		t.Cleanup(execx.SetHostOS("linux"))
		got := statusServersOf(dt.ctx.preset, dt.fake, 501, dt.userHome)(t.Context())
		if len(got) != 2 || got[0].Backend != "rex" || got[0].Launchd != "" || strings.Contains(got[0].text(), "launchd") {
			t.Fatalf("servers %+v", got)
		}
		if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
			t.Fatalf("launchctl ran %d times off macOS", n)
		}
	})
	t.Run("doctor", func(t *testing.T) {
		d, f := doctorPanesFixture(t)
		f.Rules = append([]execx.Rule{daemonRuleExit([]string{d.Config.Rex.Binary, "-S", testRexSocket, "api", "call"}, 1,
			"error: no server at "+testRexSocket)}, f.Rules...)
		doctorUnits(&d, serverUnit(systemd.DefaultReviewUnit, 77))
		got := paneRows(d)["rex server"]
		if got.Status != doctorFail || strings.Contains(got.Fix, "launchctl") ||
			got.Fix != "point [rex] socket at a Rex server that runs on this server, or set [panes] backend to herdr-core" {
			t.Fatalf("rex server = %+v", got)
		}
	})
}

// Off macOS no line of doctor names launchd or a LaunchAgent: what runs
// the daemons there is their systemd units, so a line that runs on both
// systems (the shell PATH's, the login shell's, the PATH a redis-cli is
// looked up on) names the supervisor of the system it runs on.
func TestDoctorOffMacOSNamesTheRealSupervisor(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	_, d, _, _ := doctorFixture(t)
	t.Cleanup(execx.SetHostOS("linux"))
	doctorUnits(&d, serverUnit(systemd.DefaultReviewUnit, 77))
	cfg := *d.Config
	cfg.Daemon.ShellPath = false
	cfg.Pools = nil
	d.Config = &cfg
	cs := doctorRun(context.Background(), d)
	for _, c := range cs {
		if text := strings.ToLower(c.Name + " " + c.Detail + " " + c.Fix); strings.Contains(text, "launchd") || strings.Contains(text, "launchagent") {
			t.Errorf("off macOS doctor says %+v", c)
		}
	}
	// The fixture's file system stands for the machine's: the run read its
	// /proc, not this machine's.
	if c := doctorByName(cs)["process cwds"]; c.Status != doctorPass {
		t.Errorf("process cwds off macOS = %+v, want the fixture's /proc read", c)
	}
}
