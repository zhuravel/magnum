package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
)

// nudgeJob is launchd's view of the nudges' agent: a kickstart leaves a
// job of a rebuilt binary unable to spawn (as macOS's launch constraint
// does), and a bootstrap starts it, unless stuck; the first badBoots
// bootstraps fail and leave it unloaded.
type nudgeJob struct {
	loaded, stuck bool
	pid           int
	badBoots      int
	calls         []string // the changing calls, in order
	onBoot        func()   // runs as a bootstrap starts
}

const nudgeSpawnFailed = "job = {\n\tstate = spawn scheduled\n\truns = 9\n\tjob state = spawn failed\n\tlast exit code = 78: EX_CONFIG\n}\n"

func (j *nudgeJob) rules() []execx.Rule {
	on := func(fn func(execx.Cmd) (execx.Result, error), prefix ...string) execx.Rule {
		return execx.Rule{Prefix: append([]string{"launchctl"}, prefix...), Fn: fn}
	}
	const target = "gui/501/" + nudgeLabel
	did := func(call string) { j.calls = append(j.calls, call) }
	return []execx.Rule{
		on(func(c execx.Cmd) (execx.Result, error) {
			switch {
			case !j.loaded:
				return execx.Result{Code: 113}, &execx.ExitError{Cmd: c, Code: 113, Stderr: "Could not find service"}
			case j.pid > 0:
				return execx.Result{Stdout: []byte(launchctlPrint("running", j.pid))}, nil
			}
			return execx.Result{Stdout: []byte(nudgeSpawnFailed)}, nil
		}, "print", target),
		on(func(execx.Cmd) (execx.Result, error) {
			did("kickstart")
			j.pid = 0
			return execx.Result{}, nil
		}, "kickstart", "-k", target),
		on(func(execx.Cmd) (execx.Result, error) {
			did("bootout")
			j.loaded, j.pid = false, 0
			return execx.Result{}, nil
		}, "bootout", target),
		on(func(execx.Cmd) (execx.Result, error) { return execx.Result{}, nil }, "enable", target),
		on(func(c execx.Cmd) (execx.Result, error) {
			if !strings.HasSuffix(c.Args[2], nudgeLabel+".plist") {
				return execx.Result{}, nil // the factory's own job
			}
			did("bootstrap")
			if j.onBoot != nil {
				j.onBoot()
			}
			if j.badBoots > 0 {
				j.badBoots--
				return execx.Result{Code: 1}, &execx.ExitError{Cmd: c, Code: 1, Stderr: "Bootstrap failed: 1: Operation not permitted"}
			}
			if j.loaded = true; !j.stuck {
				j.pid = 61
			}
			return execx.Result{}, nil
		}, "bootstrap", "gui/501"),
	}
}

// restartedNudges runs restartNudges for daemon-restart with [nudge] on,
// the agent's plist installed when plist says so, and returns the events it
// wrote ("warn nudge.restart_failed").
func restartedNudges(t *testing.T, j *nudgeJob, plist bool) (*daemonGroupTest, []string) {
	t.Helper()
	return restartedNudgesOn(t.Context(), t, j, plist)
}

func restartedNudgesOn(ctx context.Context, t *testing.T, j *nudgeJob, plist bool) (*daemonGroupTest, []string) {
	t.Helper()
	dt := newDaemonGroupTest(t, j.rules()...)
	nudgeOn(dt)
	if plist {
		writeNudgePlist(t, dt)
	}
	var events []string
	daemonSys.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	daemonSys.RestartEvent = func(ctx context.Context, _ *Context, level, kind, _ string) {
		if ctx.Err() != nil {
			t.Error("the event is written on a cancelled context")
		}
		events = append(events, level+" "+kind)
	}
	restartNudges(ctx, loaded(t, dt.ctx), dt.fake, 501, "daemon-restart")
	return dt, events
}

func writeNudgePlist(t *testing.T, dt *daemonGroupTest) {
	t.Helper()
	path := launchd.AgentPath(dt.userHome, nudgeLabel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, launchd.Plist(launchd.Options{Label: nudgeLabel}), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A kickstart of a rebuilt binary can leave the job unable to spawn, for
// good. A restart unloads and loads the job instead, and says "restarted"
// of a job that runs.
func TestARestartReloadsTheNudgesAgentInsteadOfKickstartingIt(t *testing.T) {
	j := &nudgeJob{loaded: true, pid: 60}
	dt, events := restartedNudges(t, j, true)
	if want := []string{"bootout", "bootstrap"}; !slices.Equal(j.calls, want) {
		t.Errorf("launchctl calls %q, want %q", j.calls, want)
	}
	if out := dt.stdout.String(); !strings.Contains(out, "restarted "+nudgeLabel+" on this build (running, pid 61)") {
		t.Errorf("stdout: %s", out)
	}
	if dt.stderr.Len() != 0 || len(events) != 0 {
		t.Errorf("stderr %q, events %q; want none", dt.stderr, events)
	}
}

// A job that launchd cannot spawn after the reload is not "restarted": the
// command warns, names the exit code and the fix, and writes one event.
func TestARestartSaysWhenTheNudgesAgentCannotSpawn(t *testing.T) {
	dt, events := restartedNudges(t, &nudgeJob{loaded: true, pid: 60, stuck: true}, true)
	if strings.Contains(dt.stdout.String(), "restarted") {
		t.Errorf("stdout: %s", dt.stdout)
	}
	actContains(t, dt.stderr.String(), "warning", "the nudges do not run", "last exit code 78", "fix: run `magnum nudge install`")
	if want := []string{"warn nudge.restart_failed"}; !slices.Equal(events, want) {
		t.Errorf("events %q, want %q", events, want)
	}
}

// A bootstrap that fails leaves the job unloaded, with nothing to start it:
// it is loaded once more, and a second failure is said and recorded. The
// next restart loads a job that is unloaded while its plist is installed.
func TestARestartLeavesNoNudgesAgentUnloaded(t *testing.T) {
	j := &nudgeJob{loaded: true, pid: 60, badBoots: 1}
	if dt, events := restartedNudges(t, j, true); !j.loaded || j.pid == 0 || len(events) != 0 || !strings.Contains(dt.stdout.String(), "restarted") {
		t.Errorf("one failed bootstrap: loaded %v, events %q, stdout %s", j.loaded, events, dt.stdout)
	}
	j = &nudgeJob{loaded: true, pid: 60, badBoots: 9}
	dt, events := restartedNudges(t, j, true)
	actContains(t, dt.stderr.String(), "the nudges do not run", "not loaded", "fix: run `magnum nudge install`")
	if len(events) != 1 || strings.Contains(dt.stdout.String(), "restarted") {
		t.Errorf("events %q, stdout %s", events, dt.stdout)
	}
	j = &nudgeJob{}
	if restartedNudges(t, j, true); j.pid == 0 {
		t.Errorf("an installed job that is not loaded stayed so: %q", j.calls)
	}
	j = &nudgeJob{}
	if dt, events := restartedNudges(t, j, false); len(j.calls) != 0 || dt.stderr.Len() != 0 || len(events) != 0 {
		t.Errorf("a job never installed: calls %q, stderr %s, events %q", j.calls, dt.stderr, events)
	}
}

// A ctrl+c during the load does not leave the job unloaded either: the
// second load runs to its end, and what is still unloaded then is said and
// recorded.
func TestACancelledRestartLeavesNoNudgesAgentUnloaded(t *testing.T) {
	for _, badBoots := range []int{0, 1, 9} {
		ctx, cancel := context.WithCancel(t.Context())
		j := &nudgeJob{loaded: true, pid: 60, badBoots: badBoots, onBoot: cancel}
		dt, events := restartedNudgesOn(ctx, t, j, true)
		if badBoots < 9 {
			if !j.loaded || j.pid == 0 || len(events) != 0 || !strings.Contains(dt.stdout.String(), "restarted "+nudgeLabel) {
				t.Errorf("%d failed loads: loaded %v, pid %d, events %q, stdout %s", badBoots, j.loaded, j.pid, events, dt.stdout)
			}
			continue
		}
		if want := []string{"warn nudge.restart_failed"}; !slices.Equal(events, want) {
			t.Errorf("events %q, want %q", events, want)
		}
		actContains(t, dt.stderr.String(), "not loaded", "fix: run `magnum nudge install`")
	}
}

// Without its plist the job cannot be loaded again, so it is never
// unloaded: a kickstart restarts it.
func TestARestartKickstartsANudgesAgentWithoutItsPlist(t *testing.T) {
	j := &nudgeJob{loaded: true, pid: 60}
	dt, _ := restartedNudges(t, j, false)
	if want := []string{"kickstart"}; !slices.Equal(j.calls, want) || !j.loaded {
		t.Errorf("launchctl calls %q, want %q", j.calls, want)
	}
	actContains(t, dt.stderr.String(), "the nudges do not run", "fix: run `magnum nudge install`")
}

// daemon-restart and factory install restart the nudges' agent too, when
// [nudge] is on, so that it runs the build just installed (which may have
// migrated the registry); with [nudge] off they do not look for it.
func TestDaemonRestartRestartsTheNudges(t *testing.T) {
	for _, on := range []bool{true, false} {
		j := &nudgeJob{loaded: true, pid: 60}
		dt := newDaemonGroupTest(t, append(j.rules(),
			launchctlPrintSequence(launchctlPrint("running", 100), launchctlPrint("running", 100), launchctlPrint("running", 200)),
			daemonRuleOK([]string{"launchctl", "kickstart", "-k", "gui/501/zhuravel.magnum"}, ""))...)
		writeNudgePlist(t, dt)
		if on {
			nudgeOn(dt)
		}
		daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
		if code := dt.run("daemon-restart"); code != 0 {
			t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
		}
		looked := len(dt.fake.CallsWithPrefix("launchctl", "print", "gui/501/"+nudgeLabel))
		switch {
		case on && (len(j.calls) != 2 || !strings.Contains(dt.stdout.String(), "restarted "+nudgeLabel)):
			t.Errorf("nudges on: %q, stdout %s", j.calls, dt.stdout)
		case !on && len(j.calls)+looked != 0:
			t.Errorf("nudges off: %q, %d looks", j.calls, looked)
		}
	}
}

func TestFactoryInstallRestartsTheNudges(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	j := &nudgeJob{loaded: true, pid: 60}
	dt.fake.Rules = append(j.rules(), dt.fake.Rules...)
	nudgeOn(dt)
	writeNudgePlist(t, dt)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{}})
	if code := dt.run("factory", "install"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if want := []string{"bootout", "bootstrap"}; !slices.Equal(j.calls, want) {
		t.Errorf("%q of the nudges' agent, want %q; stdout %s", j.calls, want, dt.stdout)
	}
}

// Doctor warns of a nudges' agent that is loaded with no process, by its
// last exit code, and of one that is not loaded: neither says anything of
// what waits on you.
func TestDoctorWarnsOfANudgeAgentLaunchdCannotSpawn(t *testing.T) {
	for _, tc := range []struct {
		info launchd.Info
		want string
		says string
	}{
		{launchd.Info{State: launchd.Running, PID: 61}, doctorPass, "the nudges are on"},
		{launchd.Info{State: "spawn scheduled", SpawnFailed: true, Exited: true, LastExitCode: 78}, doctorWarn, "last exit code 78"},
		{launchd.Info{State: launchd.NotLoaded}, doctorWarn, "not loaded"},
	} {
		n := config.DefaultNudge()
		n.Enabled, n.Notifier = true, "/opt/bin/terminal-notifier"
		cs := doctorNudge(t.Context(), doctorDeps{Config: &config.Config{Nudge: n}, Layout: paths.Layout{Home: t.TempDir()},
			Executable: func(string) bool { return true },
			NudgeJob:   func(context.Context) (launchd.Info, error) { return tc.info, nil }})
		c := cs[0]
		if c.Status != tc.want || !strings.Contains(c.Detail, tc.says) {
			t.Errorf("%+v: %+v, want %v saying %q", tc.info, c, tc.want, tc.says)
		}
		if tc.want == doctorWarn && !strings.Contains(c.Fix, "magnum nudge install") {
			t.Errorf("fix: %q", c.Fix)
		}
	}
}
