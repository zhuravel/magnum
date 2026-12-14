package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// The recorded answers of rex 1.0.1's server.version and of hc 0.1.23's
// `hc server start --json` (probed on 2026-12-05; the machine's name made
// example).
const (
	rexServerVersionJSON = `{"rex_version":"1.0.1","platform":"darwin_arm64","commit":"abc","built_at":"2026-11-30T00:00:00Z","dirty":false,"api_revision":31}`
	hcStartJSON          = `{"core":{"id":"c1e3f02ebe44f889e3427b1959685ef9","name":"example"},"finished":0,"holder":null,"holders":[],` +
		`"installed_by":null,"keeps_running_after_logout":null,"live":0,"logout_linger_user":null,"pid":6300,"uptime_ms":6,"version":"0.1.23"}`
	testRexSocket = "/tmp/magnum-test-rex.sock"
	testHCSocket  = "/tmp/magnum-test-hc.sock"
)

// panesTest is the daemon group's harness with a rex and an hc CLI on disk
// ([rex] binary, [herdr_core] binary), [rex]'s state in a temporary
// directory and both sockets at short paths no test binds: the fakes
// answer for the servers. rules come first; then launchd's (installRules:
// a job that is loaded until a bootout) and rex's server.version.
func panesTest(t *testing.T, rules ...execx.Rule) *daemonGroupTest {
	t.Helper()
	storetest.Serial(t) // newDaemonGroupTest swaps daemonSys
	bin := t.TempDir()
	rex, hc := filepath.Join(bin, "rex"), filepath.Join(bin, "hc")
	for _, p := range []string{rex, hc} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rules = append(rules, daemonRuleOK([]string{rex, "-S", testRexSocket, "api", "call", "server.version"}, rexServerVersionJSON))
	dt := newDaemonGroupTest(t, append(rules, installRules(herdrPluginListEmpty)...)...)
	cfg := *dt.ctx.preset
	cfg.Rex.Binary, cfg.Rex.StateDir, cfg.Rex.Socket = rex, filepath.Join(t.TempDir(), "rex"), testRexSocket
	cfg.HerdrCore.Binary, cfg.HerdrCore.Socket = hc, testHCSocket
	dt.ctx.preset = &cfg
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		return hcterm.Hello{}, errors.New("hc hello: no core")
	}
	cgroups := hcCgroupDir
	hcCgroupDir = t.TempDir() // a cgroup tree of its own, empty: never the machine's /sys/fs/cgroup
	t.Cleanup(func() { hcCgroupDir = cgroups })
	return dt
}

// rexBin and hcBin are the harness's CLIs.
func (dt *daemonGroupTest) rexBin() string { return dt.ctx.preset.Rex.Binary }
func (dt *daemonGroupTest) hcBin() string  { return dt.ctx.preset.HerdrCore.Binary }

// selectPanes makes the config run the review panes on backend and the
// factory's on factory ("" = the same), as S11's switch will let it.
func (dt *daemonGroupTest) selectPanes(backend, factory string) {
	cfg := *dt.ctx.preset
	cfg.Panes.Backend, cfg.Panes.Factory = backend, factory
	dt.ctx.preset = &cfg
}

// notLoaded makes launchd not know the Rex job until a bootstrap.
func notLoadedRules() []execx.Rule {
	loaded := false
	return []execx.Rule{
		{Prefix: []string{"launchctl", "bootstrap"}, Fn: func(execx.Cmd) (execx.Result, error) {
			loaded = true
			return execx.Result{}, nil
		}},
		{Prefix: []string{"launchctl", "print"}, Fn: func(c execx.Cmd) (execx.Result, error) {
			if !loaded {
				return execx.Result{Code: 113}, &execx.ExitError{Cmd: c, Code: 113, Stderr: "Could not find service"}
			}
			return execx.Result{Stdout: []byte(launchctlPrint("running", 4242))}, nil
		}},
	}
}

// argv is a call's argv.
func argv(c execx.Cmd) []string { return append([]string{c.Name}, c.Args...) }

// `magnum panes up rex` brings magnum's own Rex server up before any config
// selects it (S7's trial): init.lua with the resume rules off, and the
// LaunchAgent running `rex server run` on [rex]'s socket and state, loaded
// because launchd does not know it; it waits for the server to answer and
// prints what it wrote and started.
func TestPanesUpRexWritesTheConfigAndTheJobAndLoadsIt(t *testing.T) {
	dt := panesTest(t, notLoadedRules()...)
	cfg := dt.ctx.preset
	if code := dt.run("panes", "up", "rex"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Rex.StateDir, "init.lua")); err != nil || string(b) != rexterm.InitLua {
		t.Fatalf("init.lua = %q (%v), want %q", b, err, rexterm.InitLua)
	}
	path := launchd.AgentPath(dt.userHome, rexLabel)
	plist, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>" + rexLabel + "</string>",
		"<string>" + dt.rexBin() + "</string>\n\t\t<string>server</string>\n\t\t<string>run</string>\n\t\t<string>--listen</string>\n" +
			"\t\t<string>unix://" + testRexSocket + "</string>\n\t\t<string>--state-dir</string>\n\t\t<string>" + cfg.Rex.StateDir + "</string>\n" +
			"\t\t<string>--config</string>\n\t\t<string>" + filepath.Join(cfg.Rex.StateDir, "init.lua") + "</string>\n" +
			"\t\t<string>--max-windows</string>\n\t\t<string>256</string>",
		"<key>KeepAlive</key>", "<string>Interactive</string>", filepath.Join(dt.ctx.Layout.Logs(), "rex-launchd.log"),
	} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("the plist lacks %q:\n%s", want, plist)
		}
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout")); n != 0 {
		t.Errorf("%d bootouts: a bring-up never unloads a job", n)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootstrap", "gui/501", path)); n != 1 {
		t.Errorf("%d bootstraps of %s, want 1", n, path)
	}
	actContains(t, dt.stdout.String(), "rex: wrote "+inspTilde(filepath.Join(cfg.Rex.StateDir, "init.lua"))+" (resume rules off)",
		"rex: wrote "+inspTilde(path), "rex: launchd loaded zhuravel.magnum.rex, running "+dt.rexBin()+" server run --listen unix://",
		"rex: magnum's server answers on "+testRexSocket+": rex 1.0.1, API revision 31")
}

// A job launchd runs is never restarted by a bring-up, which would end
// every program in magnum's Rex panes: a changed plist is written and left
// for `magnum panes restart rex --drain`, which the output names.
func TestPanesUpRexLeavesARunningServerRunning(t *testing.T) {
	dt := panesTest(t)
	path := launchd.AgentPath(dt.userHome, rexLabel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("an older plist"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("panes", "up", "rex"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	for _, verb := range []string{"bootout", "bootstrap", "kickstart"} {
		if n := len(dt.fake.CallsWithPrefix("launchctl", verb)); n != 0 {
			t.Errorf("launchctl %s ran %d times on a running job", verb, n)
		}
	}
	actContains(t, dt.stdout.String(), "rex: zhuravel.magnum.rex runs, on what it was started with: `magnum panes restart rex --drain` "+
		"restarts it on what was written now")
}

// --dry-run prints the files and the launchctl calls and changes nothing.
func TestPanesUpRexDryRunChangesNothing(t *testing.T) {
	dt := panesTest(t, notLoadedRules()...)
	if code := dt.run("panes", "up", "rex", "--dry-run"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if _, err := os.Stat(dt.ctx.preset.Rex.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dry run created the state: %v", err)
	}
	if _, err := os.Stat(launchd.AgentPath(dt.userHome, rexLabel)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dry run wrote the plist: %v", err)
	}
	if len(dt.fake.Calls) != 0 {
		t.Errorf("the dry run ran %v", dt.fake.Calls)
	}
	actContains(t, dt.stdout.String(), "dry-run: would write", rexterm.InitLua, "<string>"+rexLabel+"</string>", "dry-run: would load gui/501/"+rexLabel)
}

// A socket path a unix socket cannot hold is refused before anything is
// written, with the key to change.
func TestPanesUpRefusesASocketPathTooLongToBind(t *testing.T) {
	for _, b := range []string{"rex", "herdr-core"} {
		t.Run(b, func(t *testing.T) {
			dt := panesTest(t)
			cfg := *dt.ctx.preset
			long := "/tmp/" + strings.Repeat("s", rexterm.SocketMax-len("/tmp/")+1)
			cfg.Rex.Socket, cfg.HerdrCore.Socket = long, long
			dt.ctx.preset = &cfg
			if code := dt.run("panes", "up", b); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			actContains(t, dt.stderr.String(), "is 104 bytes, and a unix socket's path holds at most 103")
			if len(dt.fake.Calls) != 0 {
				t.Errorf("ran %v", dt.fake.Calls)
			}
		})
	}
	dt := panesTest(t)
	cfg := *dt.ctx.preset
	cfg.Rex.Socket = "/tmp/" + strings.Repeat("s", rexterm.SocketMax-len("/tmp/"))
	if err := socketTooLong("[rex] socket", cfg.Rex.Socket); err != nil {
		t.Errorf("a socket of %d bytes refused: %v", len(cfg.Rex.Socket), err)
	}
}

// `magnum panes up herdr-core` starts the core of [herdr_core] session when
// none answers on its socket, through `env -i` with the pane servers'
// environment and HC_SESSION alone: no HC_*, REX_*, XDG_* or CLAUDECODE of
// the shell it runs in reaches the core and every agent in its terminals
// (on macOS not even XDG_RUNTIME_DIR, which would move hc's socket).
func TestPanesUpHerdrCoreStartsTheCoreInAnEnvironmentOfItsOwn(t *testing.T) {
	dt := panesTest(t)
	started := false
	dt.fake.Rules = append([]execx.Rule{{Prefix: []string{"/usr/bin/env", "-i"}, Fn: func(execx.Cmd) (execx.Result, error) {
		started = true
		return execx.Result{Stdout: []byte(hcStartJSON)}, nil
	}}}, dt.fake.Rules...)
	daemonSys.HCHello = func(_ context.Context, socket string) (hcterm.Hello, error) {
		if !started || socket != testHCSocket {
			return hcterm.Hello{}, errors.New("hc hello: no core")
		}
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
	shell := map[string]string{"SHELL": "/bin/zsh", "USER": "alice", "HC_SESSION": "default", "HC_SOCKET": "/tmp/x.sock",
		"REX_SERVER": "/tmp/r.sock", "XDG_STATE_HOME": "/tmp/state", "XDG_RUNTIME_DIR": "/tmp/run", "CLAUDECODE": "1", "TMPDIR": "/var/folders/xx/T/"}
	daemonSys.Getenv = func(k string) string { return shell[k] }

	if code := dt.run("panes", "up", "herdr-core"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	calls := dt.fake.CallsWithPrefix("/usr/bin/env", "-i")
	if len(calls) != 1 {
		t.Fatalf("%d starts, want 1", len(calls))
	}
	got := argv(calls[0])
	want := []string{"/usr/bin/env", "-i", "HC_SESSION=magnum", "HOME=" + dt.userHome, "PATH=" + launchdPATH(dt.userHome),
		"SHELL=/bin/zsh", "TMPDIR=/var/folders/xx/T/", "USER=alice", dt.hcBin(), "server", "start", "--json"}
	if !slices.Equal(got, want) {
		t.Fatalf("the start ran\n%q\nwant\n%q", got, want)
	}
	if !calls[0].NoTTY {
		t.Error("the start shares the terminal: the core must start in a session of its own")
	}
	if n := len(dt.fake.CallsWithPrefix("systemctl")); n != 0 {
		t.Errorf("macOS ran systemctl %d times", n)
	}
	actContains(t, dt.stdout.String(), "herdr-core: started the core of session magnum (pid 6300, hc 0.1.23)",
		"herdr-core: the core answers on "+testHCSocket+" (core c1e3)")
}

// Off macOS the core starts with the user's runtime directory too:
// XDG_RUNTIME_DIR, else /run/user/<uid> for a caller without the variable
// (a cron job, a sudo -u). hc keeps its sockets under it there
// (<runtime dir>/herdr-core/<session>.sock), and the agents in its
// terminals reach the user's systemd and bus through it. The shell's
// MISE_TRUSTED_CONFIG_PATHS goes in too, which the user unit's core has.
func TestPanesUpHerdrCoreOffMacOSPassesTheRuntimeDirectory(t *testing.T) {
	for _, xdg := range []string{"/run/user/1001", ""} {
		t.Run("XDG_RUNTIME_DIR="+xdg, func(t *testing.T) {
			dt := panesTest(t, hcUnitRules("not-found", "inactive", new(bool))...)
			t.Cleanup(execx.SetHostOS("linux"))
			daemonSys.UID = func() int { return 1001 }
			daemonSys.IsDir = func(p string) bool { return p == "/run/user/1001" }
			dt.fake.Rules = append([]execx.Rule{daemonRuleOK([]string{"/usr/bin/env", "-i"}, hcStartJSON)}, dt.fake.Rules...)
			shell := map[string]string{"SHELL": "/bin/bash", "USER": "magnum", "XDG_RUNTIME_DIR": xdg, "XDG_STATE_HOME": "/tmp/state",
				"MISE_TRUSTED_CONFIG_PATHS": "/home/magnum/src"}
			daemonSys.Getenv = func(k string) string { return shell[k] }
			_ = dt.run("panes", "up", "herdr-core")
			calls := dt.fake.CallsWithPrefix("/usr/bin/env", "-i")
			if len(calls) != 1 {
				t.Fatalf("%d starts, want 1", len(calls))
			}
			want := []string{"/usr/bin/env", "-i", "HC_SESSION=magnum", "HOME=" + dt.userHome, "MISE_TRUSTED_CONFIG_PATHS=/home/magnum/src",
				"PATH=" + launchdPATH(dt.userHome), "SHELL=/bin/bash", "USER=magnum", "XDG_RUNTIME_DIR=/run/user/1001", dt.hcBin(), "server",
				"start", "--json"}
			if got := argv(calls[0]); !slices.Equal(got, want) {
				t.Fatalf("the start ran\n%q\nwant\n%q", got, want)
			}
			if show := dt.fake.CallsWithPrefix("systemctl", "--user", "show"); len(show) != 1 || show[0].Env["XDG_RUNTIME_DIR"] != "/run/user/1001" {
				t.Fatalf("the unit's look ran %+v, want one with the runtime directory", show)
			}
		})
	}
}

// hcUnitRules are the fake systemctl of a user unit hc-session@magnum.service
// in the states show gives (load, active; load "" fails the show, as with no
// user manager to ask), as today's unit is: no ExecStop (systemctl prints
// no line for it then) and no process in its cgroup once its `hc server
// start` ended (TasksCurrent [not set]); its restart sets *restarted.
func hcUnitRules(load, active string, restarted *bool) []execx.Rule {
	rules := hcUnitRulesShowing("TasksCurrent=[not set]\nLoadState="+load+"\nActiveState="+active+"\n", restarted)
	if load == "" {
		rules[0].Err = errors.New("Failed to connect to bus: No medium found")
	}
	return rules
}

// hcUnitRulesShowing is hcUnitRules with show's output as given.
func hcUnitRulesShowing(show string, restarted *bool) []execx.Rule {
	return []execx.Rule{{Prefix: []string{"systemctl", "--user", "show"}, Result: execx.Result{Stdout: []byte(show)}},
		{Prefix: []string{"systemctl", "--user", "restart"}, Fn: func(execx.Cmd) (execx.Result, error) {
			*restarted = true
			return execx.Result{}, nil
		}}}
}

// hcAnswering makes the core answer every hello.
func hcAnswering() {
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
}

// hcAnswersOnceTrue makes the core answer once *up is true.
func hcAnswersOnceTrue(up *bool) {
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		if !*up {
			return hcterm.Hello{}, errors.New("hc hello: no core")
		}
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
}

// Off macOS a missing core starts through the session's user unit whenever
// systemd has it loaded, whoever brings it up: a daemon under systemd
// (MAGNUM_SUPERVISOR=systemd) and an operator's ssh shell alike, so the core
// always gets the unit's environment (MISE_TRUSTED_CONFIG_PATHS among it)
// and never runs in a daemon unit's cgroup. The unit is a oneshot that stays
// "active (exited)" once its core died, where a start does nothing: magnum
// restarts it, which runs `hc server start` again (the unit has no stop),
// then waits for the core to answer. A dry run prints the restart and runs
// nothing that changes.
func TestPanesUpHerdrCoreOffMacOSRestartsTheSessionsLoadedUserUnit(t *testing.T) {
	for _, supervisor := range []string{"", "systemd"} {
		t.Run("supervisor="+supervisor, func(t *testing.T) {
			restarted := false
			dt := panesTest(t, hcUnitRules("loaded", "active", &restarted)...)
			t.Cleanup(execx.SetHostOS("linux"))
			hcAnswersOnceTrue(&restarted)
			env := map[string]string{"MAGNUM_SUPERVISOR": supervisor, "SHELL": "/bin/bash", "XDG_RUNTIME_DIR": "/run/user/1001"}
			daemonSys.Getenv = func(k string) string { return env[k] }

			if code := dt.run("panes", "up", "herdr-core", "--dry-run"); code != 0 || restarted {
				t.Fatalf("dry run: exit %d, restarted %v, stderr: %s", code, restarted, dt.stderr)
			}
			actContains(t, dt.stdout.String(), "dry-run: would run systemctl --user restart hc-session@magnum.service")
			if code := dt.run("panes", "up", "herdr-core"); code != 0 {
				t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
			}
			calls := dt.fake.CallsWithPrefix("systemctl")
			if len(calls) != 3 {
				t.Fatalf("systemctl ran %v, want a show in each run and one restart", calls)
			}
			show, restart := calls[1], calls[2]
			if !slices.Equal(show.Args, []string{"--user", "show",
				"--property=LoadState,ActiveState,ExecStop,ExecStopPost,ConsistsOf,BoundBy,TasksCurrent,ControlGroup",
				"hc-session@magnum.service"}) || show.Mutates {
				t.Errorf("the look ran %+v, want a read of the unit's load and active states, its stops, the units a restart "+
					"reaches, its tasks and its cgroup", show)
			}
			if !slices.Equal(restart.Args, []string{"--user", "restart", "hc-session@magnum.service"}) || !restart.Mutates {
				t.Errorf("the start ran %+v, want systemctl --user restart hc-session@magnum.service", restart)
			}
			for _, c := range calls {
				if c.Env["XDG_RUNTIME_DIR"] != "/run/user/1001" {
					t.Errorf("%s ran without the runtime directory, where it reaches the user's manager: %v", c.String(), c.Env)
				}
			}
			if n := len(dt.fake.CallsWithPrefix("/usr/bin/env")) + len(dt.fake.CallsWithPrefix(dt.hcBin())); n != 0 {
				t.Fatalf("hc ran %d times as magnum's child beside a loaded unit", n)
			}
			actContains(t, dt.stdout.String(), "herdr-core: restarted the user unit hc-session@magnum.service (systemd)",
				"herdr-core: the core answers on "+testHCSocket+" (core c1e3)")
			unlock, held, err := engine.AcquireLock(dt.ctx.Layout.HerdrCoreUpLock())
			if err != nil || held {
				t.Fatalf("the bring-up's lock after it: held %v, %v; want it let go", held, err)
			}
			unlock()
		})
	}
}

// A unit still starting its core (activating, as at boot) is waited for,
// never restarted: a restart would kill the `hc server start` it runs.
func TestPanesUpHerdrCoreWaitsForAUserUnitThatIsStartingItsCore(t *testing.T) {
	restarted := false
	dt := panesTest(t, hcUnitRules("loaded", "activating", &restarted)...)
	t.Cleanup(execx.SetHostOS("linux"))
	looks := 0
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		if looks++; looks < 3 {
			return hcterm.Hello{}, errors.New("hc hello: no core")
		}
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
	if code := dt.run("panes", "up", "herdr-core"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if restarted || len(dt.fake.CallsWithPrefix("systemctl", "--user", "restart")) != 0 {
		t.Fatal("restarted a unit that was starting its core")
	}
	actContains(t, dt.stdout.String(), "herdr-core: the user unit hc-session@magnum.service is starting the core already (systemd); waiting for it",
		"herdr-core: the core answers on "+testHCSocket+" (core c1e3)")
}

// A unit that ran but whose core does not answer is "not started", with
// the unit's status and journal as the places to look, at the daemon's
// start too; when [herdr_core] socket is not where hc keeps the session's
// socket (a Mac's path in the server's config), the likely cause, the fix
// names hc's path as the start without a unit does: the journal then shows
// a start that went well.
func TestPanesUpHerdrCoreSaysNotStartedWhenTheUnitsCoreDoesNotAnswer(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run("hc's socket "+strconv.FormatBool(own), func(t *testing.T) {
			restarted := false
			dt := panesTest(t, hcUnitRules("loaded", "active", &restarted)...)
			t.Cleanup(execx.SetHostOS("linux"))
			t.Setenv("XDG_RUNTIME_DIR", "/run/user/1001") // where hc keeps the session's socket (config.HerdrCoreSocket)
			socket, hcs := testHCSocket, config.HerdrCoreSocket("magnum")
			if own {
				cfg := *dt.ctx.preset
				cfg.HerdrCore.Socket, socket = hcs, hcs
				dt.ctx.preset = &cfg
			}
			if code := dt.run("panes", "up", "herdr-core"); code != 1 || !restarted {
				t.Fatalf("exit %d (want 1), restarted %v; stderr: %s", code, restarted, dt.stderr)
			}
			actContains(t, dt.stderr.String(), "not started: the user unit hc-session@magnum.service ran, but no core of session magnum "+
				"answers on "+inspTilde(socket)+" within 20s", "fix: `systemctl --user status hc-session@magnum.service` and "+
				"`journalctl --user -u hc-session@magnum.service` say why")
			hint := "hc keeps session magnum's socket at " + inspTilde(hcs) + "; set [herdr_core] socket to it, or leave it empty"
			if got := strings.Contains(dt.stderr.String(), hint); got == own {
				t.Errorf("the socket's hint shown %v, want %v: %s", got, !own, dt.stderr)
			}
			if strings.Contains(dt.stdout.String(), "the core answers") {
				t.Fatalf("said the core answers: %s", dt.stdout)
			}
		})
	}
}

// A unit that is still starting its core when the wait ends says so, and
// names the cure of a start that hangs: a oneshot has no start timeout, so
// the unit would stay "activating" for good, and each daemon's start would
// wait for it and give up.
func TestPanesUpHerdrCoreNamesTheCureOfAUnitWhoseStartHangs(t *testing.T) {
	restarted := false
	dt := panesTest(t, hcUnitRules("loaded", "activating", &restarted)...)
	t.Cleanup(execx.SetHostOS("linux"))
	if code := dt.run("panes", "up", "herdr-core"); code != 1 || restarted {
		t.Fatalf("exit %d (want 1), restarted %v", code, restarted)
	}
	actContains(t, dt.stderr.String(), "not started: the user unit hc-session@magnum.service is still starting the core of session "+
		"magnum after 20s, and none answers on "+testHCSocket,
		"fix: `systemctl --user status hc-session@magnum.service` and `journalctl --user -u hc-session@magnum.service` say why; "+
			"a start that hangs (a oneshot has no start timeout) ends with `systemctl --user restart hc-session@magnum.service`")
}

// Off macOS with no loaded unit (none installed, or no user manager to
// ask) the core starts as today, `hc server start` in the pane servers'
// environment; under systemd that is an error instead, since a daemon
// never starts a core of its own in its unit's cgroup.
func TestPanesUpHerdrCoreOffMacOSWithoutAUnit(t *testing.T) {
	for _, load := range []string{"not-found", ""} {
		t.Run("load="+load, func(t *testing.T) {
			restarted, started := false, false
			dt := panesTest(t, append(hcUnitRules(load, "inactive", &restarted), execx.Rule{Prefix: []string{"/usr/bin/env", "-i"},
				Fn: func(execx.Cmd) (execx.Result, error) {
					started = true
					return execx.Result{Stdout: []byte(hcStartJSON)}, nil
				}})...)
			t.Cleanup(execx.SetHostOS("linux"))
			hcAnswersOnceTrue(&started)
			if code := dt.run("panes", "up", "herdr-core"); code != 0 {
				t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
			}
			if restarted || len(dt.fake.CallsWithPrefix("/usr/bin/env", "-i")) != 1 {
				t.Fatalf("restarted %v, starts %v: want today's start alone", restarted, dt.fake.CallsWithPrefix("/usr/bin/env"))
			}
			actContains(t, dt.stdout.String(), "herdr-core: started the core of session magnum (pid 6300, hc 0.1.23)")

			started = false
			env := map[string]string{"MAGNUM_SUPERVISOR": "systemd"}
			daemonSys.Getenv = func(k string) string { return env[k] }
			before := len(dt.fake.Calls)
			if code := dt.run("panes", "up", "herdr-core"); code != 1 {
				t.Fatalf("under systemd with no unit: exit %d, want 1", code)
			}
			for _, c := range dt.fake.Calls[before:] {
				if c.Name != "systemctl" || c.Mutates {
					t.Fatalf("under systemd with no unit ran %s", c.String())
				}
			}
			actContains(t, dt.stderr.String(), "the user unit hc-session@magnum.service is not loaded",
				"under systemd magnum starts no core of its own", "fix: install hc-session@.service")
		})
	}
}

// Under systemd a core that answers is left running before the unit is
// read at all: a show that fails (its timeout on a loaded machine, a bus
// error) or a unit that is not installed never reports a core that works
// as not up, and its panes never wait for nothing.
func TestPanesUpHerdrCoreUnderSystemdAsksTheCoreBeforeTheUnit(t *testing.T) {
	for _, load := range []string{"", "not-found"} {
		t.Run("load="+load, func(t *testing.T) {
			restarted := false
			dt := panesTest(t, hcUnitRules(load, "inactive", &restarted)...)
			t.Cleanup(execx.SetHostOS("linux"))
			env := map[string]string{"MAGNUM_SUPERVISOR": "systemd"}
			daemonSys.Getenv = func(k string) string { return env[k] }
			hcAnswering()
			if code := dt.run("panes", "up", "herdr-core"); code != 0 {
				t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
			}
			if len(dt.fake.Calls) != 0 {
				t.Fatalf("ran %v beside a core that answers", dt.fake.Calls)
			}
			actContains(t, dt.stdout.String(), "the core of session magnum answers on "+testHCSocket+" already")
			if _, err := os.Stat(dt.ctx.Layout.HerdrCoreUpLock()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("took the bring-up's lock beside a core that answers: %v", err)
			}
		})
	}
}

// A restart of the loaded unit is harmless only while nothing it stops,
// runs or reaches can hold the core: the core and its holder run in units
// of their own, so the oneshot's cgroup is empty once its `hc server start`
// ended. The bring-up reads it all in the same show and restarts nothing,
// saying why, when anything could end a core that runs and its agents: an
// ExecStop or an ExecStopPost (a restart runs both), a unit that is PartOf
// it or BindsTo it (ConsistsOf, BoundBy: a restart reaches them, so hc's
// serve and holder units must be neither), processes in its cgroup (an hc
// that leaves the core there, which still reads "active (exited)"), or a
// count systemd does not give: a dry run too. TasksCurrent [not set] is no
// cgroup, or no task accounting: then the cgroup's own cgroup.events says
// whether a process runs in it (populated 1), and one that does not read
// (no cgroup, cgroup v1) keeps the restart. No process and no stop restart
// it.
func TestPanesUpHerdrCoreRestartsTheUnitOnlyWhereNoCoreCanRunInIt(t *testing.T) {
	const (
		unit   = "LoadState=loaded\nActiveState=active\n"
		cgroup = "/user.slice/user-1001.slice/user@1001.service/app.slice/hc-session@magnum.service"
		fix    = "fix: `systemctl --user status hc-session@magnum.service` shows what runs in it; once no core runs, " +
			"`systemctl --user restart hc-session@magnum.service` starts one"
		linkedFix = "fix: `systemctl --user list-dependencies --reverse hc-session@magnum.service` names them; no unit that runs " +
			"the core or its holder may be PartOf or BindsTo hc-session@magnum.service: drop that from its unit file, then run " +
			"`magnum panes up herdr-core` again"
	)
	for _, tc := range []struct {
		name, show string
		events     string // the cgroup's cgroup.events, "" for none
		why, fix   string
	}{
		{name: "an ExecStop", show: "ExecStop={ path=/usr/bin/hc ; argv[]=/usr/bin/hc server stop ; ignore_errors=no ; start_time=[n/a] ; " +
			"stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\nTasksCurrent=[not set]\n" + unit,
			why: "has an ExecStop, which a restart runs", fix: fix},
		{name: "an ExecStopPost", show: "ExecStopPost={ path=/usr/bin/hc ; argv[]=/usr/bin/hc server stop ; ignore_errors=no ; " +
			"start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\nTasksCurrent=0\n" + unit,
			why: "has an ExecStopPost, which a restart runs", fix: fix},
		{name: "a unit PartOf it", show: "ConsistsOf=hc-serve-c1e3.service\nTasksCurrent=0\n" + unit,
			why: "has units that are PartOf it (ConsistsOf=hc-serve-c1e3.service), which a restart stops or restarts too", fix: linkedFix},
		{name: "a unit that BindsTo it", show: "BoundBy=hc-hold-c1e3.service hc-serve-c1e3.service\nTasksCurrent=0\n" + unit,
			why: "has units bound to it (BoundBy=hc-hold-c1e3.service hc-serve-c1e3.service), which a restart stops or restarts too",
			fix: linkedFix},
		{name: "processes in its cgroup", show: "TasksCurrent=3\n" + unit,
			why: "holds 3 processes in its cgroup (TasksCurrent), which a restart ends", fix: fix},
		{name: "no count, a cgroup that holds processes", show: "TasksCurrent=[not set]\nControlGroup=" + cgroup + "\n" + unit,
			events: "populated 1\nfrozen 0\n",
			why:    "holds processes in its cgroup (populated 1 in its cgroup.events; TasksCurrent [not set]), which a restart ends", fix: fix},
		{name: "no count of its processes", show: unit, why: "has no count of the processes in its cgroup (TasksCurrent)", fix: fix},
		{name: "a count that does not read", show: "TasksCurrent=many\n" + unit,
			why: "has a count of the processes in its cgroup magnum cannot read (TasksCurrent=many)", fix: fix},
		{name: "no process", show: "TasksCurrent=0\n" + unit},
		{name: "no cgroup", show: "ExecStop=\nTasksCurrent=[not set]\n" + unit},
		{name: "no count, an empty cgroup", show: "TasksCurrent=[not set]\nControlGroup=" + cgroup + "\n" + unit,
			events: "populated 0\nfrozen 0\n"},
		{name: "no count, a cgroup that does not read", show: "TasksCurrent=[not set]\nControlGroup=" + cgroup + "\n" + unit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restarted := false
			dt := panesTest(t, hcUnitRulesShowing(tc.show, &restarted)...)
			t.Cleanup(execx.SetHostOS("linux"))
			if tc.events != "" {
				dir := filepath.Join(hcCgroupDir, filepath.FromSlash(cgroup))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(tc.events), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			hcAnswersOnceTrue(&restarted)
			want := 0
			if tc.why != "" {
				want = 1
			}
			for _, args := range [][]string{{"panes", "up", "herdr-core", "--dry-run"}, {"panes", "up", "herdr-core"}} {
				if code := dt.run(args[0], args[1:]...); code != want {
					t.Fatalf("%v: exit %d, want %d; stderr: %s", args, code, want, dt.stderr)
				}
			}
			if restarted != (tc.why == "") {
				t.Fatalf("restarted %v, want %v", restarted, tc.why == "")
			}
			if tc.why != "" {
				actContains(t, dt.stderr.String(), "not restarted: the user unit hc-session@magnum.service "+tc.why+
					": it could end a core that runs there and every agent in it", tc.fix)
			}
		})
	}
}

// Two magnum processes that bring the core up at once (both daemons'
// units started together while the core is down) take turns on a lock in
// the state dir: the second waits for the first's restart and its wait,
// then finds the core answering and restarts nothing, so it never cuts the
// first's `hc server start` (systemd runs a restart job again when a
// second restart merges into it, which stops the start under way). One that
// waits past its bound, longer than any bring-up takes, says that the other
// bring-up hangs (never that no core answers) and starts nothing.
func TestPanesUpHerdrCoreOffMacOSTakesTurnsBringingTheCoreUp(t *testing.T) {
	restarted := false
	dt := panesTest(t, hcUnitRules("loaded", "active", &restarted)...)
	t.Cleanup(execx.SetHostOS("linux"))
	lock := dt.ctx.Layout.HerdrCoreUpLock()
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, held, err := engine.AcquireLock(lock) // the other process's bring-up
	if err != nil || held {
		t.Fatalf("lock: held %v, %v", held, err)
	}
	up := false
	hcAnswersOnceTrue(&up)
	sleeps := 0
	daemonSys.Sleep = func(ctx context.Context, _ time.Duration) error {
		if sleeps++; sleeps == 3 { // the other's restart and wait end
			up = true
			unlock()
		}
		return ctx.Err()
	}
	if code := dt.run("panes", "up", "herdr-core"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if restarted || len(dt.fake.CallsWithPrefix("systemctl")) != 0 {
		t.Fatalf("restarted %v, systemctl ran %v: want the other's core found answering", restarted, dt.fake.CallsWithPrefix("systemctl"))
	}
	actContains(t, dt.stdout.String(), "herdr-core: another magnum process brings the core up (it holds "+inspTilde(lock)+"); waiting for it",
		"the core of session magnum answers on "+testHCSocket+" already")

	unlock, held, err = engine.AcquireLock(lock) // held for good
	if err != nil || held {
		t.Fatalf("lock: held %v, %v", held, err)
	}
	defer unlock()
	up = false
	daemonSys.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	if code := dt.run("panes", "up", "herdr-core"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if restarted || len(dt.fake.CallsWithPrefix("systemctl")) != 0 {
		t.Fatalf("restarted %v, systemctl ran %v under another's lock", restarted, dt.fake.CallsWithPrefix("systemctl"))
	}
	actContains(t, dt.stderr.String(), "not started: another magnum process's bring-up of the core still runs after "+hcUpWait.String()+
		" (it holds "+inspTilde(lock)+"), and one takes "+hcUpHoldMax.String()+" at most, so it hangs",
		"fix: `lsof "+lock+"` names that process; once it ends, run `magnum panes up herdr-core`")
	if strings.Contains(dt.stderr.String(), "no core") {
		t.Errorf("a waiter blamed the core: %s", dt.stderr)
	}
}

// A core that takes the connection but never answers (it hangs: each hello
// runs out its bound) ends the bring-up's wait for it at its deadline by
// the clock (paneServerWait), not after 40 looks, about 7 minutes: so the
// bring-up lets its lock go within the most a bring-up takes
// (hcUpHoldMax), and another process waits for the lock longer than that
// (hcUpWait), giving up only on a bring-up that hangs. Here each hello and
// each systemctl takes its whole timeout.
func TestPanesUpHerdrCoreWaitsForAHungCoreByTheClock(t *testing.T) {
	clock := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	start, restarted := clock, false
	dt := panesTest(t,
		execx.Rule{Prefix: []string{"systemctl", "--user", "show"}, Fn: func(cmd execx.Cmd) (execx.Result, error) {
			clock = clock.Add(cmd.Timeout)
			return execx.Result{Stdout: []byte("TasksCurrent=0\nLoadState=loaded\nActiveState=active\n")}, nil
		}},
		execx.Rule{Prefix: []string{"systemctl", "--user", "restart"}, Fn: func(cmd execx.Cmd) (execx.Result, error) {
			clock, restarted = clock.Add(cmd.Timeout), true
			return execx.Result{}, nil
		}})
	t.Cleanup(execx.SetHostOS("linux"))
	daemonSys.Now = func() time.Time { return clock }
	daemonSys.Sleep = func(ctx context.Context, d time.Duration) error {
		clock = clock.Add(d)
		return ctx.Err()
	}
	hellos := 0
	daemonSys.HCHello = func(ctx context.Context, _ string) (hcterm.Hello, error) {
		hellos++
		if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > hcHelloTimeout {
			t.Errorf("a hello's context has no deadline within %s (%v, %v)", hcHelloTimeout, dl, ok)
		}
		clock = clock.Add(hcHelloTimeout)
		return hcterm.Hello{}, fmt.Errorf("hc hello: %w", context.DeadlineExceeded)
	}
	if code := dt.run("panes", "up", "herdr-core"); code != 1 || !restarted {
		t.Fatalf("exit %d (want 1), restarted %v; stderr: %s", code, restarted, dt.stderr)
	}
	actContains(t, dt.stderr.String(), "not started: the user unit hc-session@magnum.service ran, but no core of session magnum "+
		"answers on "+testHCSocket+" within 20s")
	// The look before the lock, then the bring-up under it.
	if took := clock.Sub(start); took > hcHelloTimeout+hcUpHoldMax || hellos > 4 {
		t.Errorf("the bring-up took %s and %d hellos, want at most %s (a look, then hcUpHoldMax)", took, hellos,
			hcHelloTimeout+hcUpHoldMax)
	}
	if hcUpHoldMax+30*time.Second > hcUpWait { // a margin for a loaded machine's slow commands
		t.Errorf("a waiter gives up after %s, too soon after a bring-up that holds the lock ends (%s at most)", hcUpWait, hcUpHoldMax)
	}
}

// A core that answers is left as it is: the bring-up starts nothing.
func TestPanesUpHerdrCoreLeavesACoreThatAnswers(t *testing.T) {
	dt := panesTest(t)
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
	if code := dt.run("panes", "up", "herdr-core"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if len(dt.fake.Calls) != 0 {
		t.Errorf("ran %v", dt.fake.Calls)
	}
	actContains(t, dt.stdout.String(), "the core of session magnum answers on "+testHCSocket+" already (hc 0.1.23, core c1e3); left running")
}

// A core that starts but answers on another socket than [herdr_core]'s is
// an error that names hc's own path for the session.
func TestPanesUpHerdrCoreNamesTheSocketACoreDidNotAnswerOn(t *testing.T) {
	dt := panesTest(t, daemonRuleOK([]string{"/usr/bin/env", "-i"}, hcStartJSON))
	if code := dt.run("panes", "up", "herdr-core"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	actContains(t, dt.stderr.String(), "no core answers on "+testHCSocket+" ([herdr_core] socket) within 20s",
		"hc keeps session magnum's socket at ~/.local/state/herdr-core/magnum/magnum.sock")
}

// [herdr_core] session "default" is the Herdr app's own core session, the
// operator's: panes up and panes restart refuse it before any call, also
// in another case (macOS's file names ignore case, and hc keeps a
// session's state in a folder of its name), so a restart of magnum's core
// never restarts the one behind his Herdr window (the S6 review's P3-4).
func TestPanesUpAndRestartRefuseTheHerdrAppsOwnSession(t *testing.T) {
	for _, session := range []string{"default", "Default"} {
		for _, args := range [][]string{{"panes", "up", "herdr-core"}, {"panes", "restart", "herdr-core", "--now"}} {
			t.Run(session+"/"+args[1], func(t *testing.T) {
				dt := panesTest(t, daemonRuleOK([]string{"/usr/bin/env", "-i"}, hcStartJSON))
				cfg := *dt.ctx.preset
				cfg.HerdrCore.Session = session
				dt.ctx.preset = &cfg
				daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
					t.Error("a core was looked at")
					return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
				}
				if code := dt.run(args[0], args[1:]...); code != 1 {
					t.Fatalf("exit %d, want 1; stdout %s", code, dt.stdout)
				}
				actContains(t, dt.stderr.String(), `herdr_core.session "`+session+`" is the Herdr app's own session`)
				if len(dt.fake.Calls) != 0 {
					t.Errorf("ran %v", dt.fake.Calls)
				}
			})
		}
	}
}

// panes up, panes restart and eval run --panes refuse a [herdr_core] socket
// of another core session, the Herdr app's own above all, and a [rex]
// socket that is Rex for Mac's own server's, before they look at a server
// or run anything (the S7 review's P3-3): a hand-set socket would reach the
// core behind your Herdr window, another session's core or your Rex
// sessions, which magnum would take for its own.
func TestThePanesCommandsRefuseASocketThatIsNotMagnums(t *testing.T) {
	corpus := evalCorpusOf(t, "geo", "example/widgets#3")
	for _, c := range []struct {
		name, backend, want string
		socket              func(dt *daemonGroupTest) (hc, rex string)
	}{
		{"the Herdr app's core", "herdr-core", "is the socket of the Herdr app's own core session",
			func(*daemonGroupTest) (string, string) { return "/tmp/hc/Default/Default.sock", testRexSocket }},
		{"another core session", "herdr-core", `is the socket of core session "reviews"`,
			func(*daemonGroupTest) (string, string) { return "/tmp/hc/reviews/reviews.sock", testRexSocket }},
		{"Rex for Mac's server", "rex", "is the socket of Rex for Mac's own server",
			func(dt *daemonGroupTest) (string, string) {
				return testHCSocket, filepath.Join(dt.userHome, rexterm.MacSocket)
			}},
	} {
		for _, args := range [][]string{{"panes", "up", c.backend}, {"panes", "restart", c.backend, "--now"},
			{"eval", "run", "--panes", c.backend, "--corpus", corpus}} {
			t.Run(c.name+"/"+args[0]+" "+args[1], func(t *testing.T) {
				dt := evalPanesTest(t)
				cfg := *dt.ctx.preset
				cfg.HerdrCore.Socket, cfg.Rex.Socket = c.socket(dt)
				dt.ctx.preset = &cfg
				daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
					t.Error("a core was looked at")
					return hcterm.Hello{Generation: 1, Version: hcterm.MinVersion, CoreID: "c1e3"}, nil
				}
				if code := dt.run(args[0], args[1:]...); code != 1 {
					t.Fatalf("exit %d, want 1; stdout %s", code, dt.stdout)
				}
				actContains(t, dt.stderr.String(), c.want)
				for _, call := range dt.fake.Calls {
					if call.Name == dt.rexBin() || call.Name == dt.hcBin() || call.Name == "launchctl" || call.Name == "/usr/bin/env" {
						t.Errorf("ran %v", argv(call))
					}
				}
				if runs, _ := eval.ListRuns(evalRunsRoot(dt.ctx.Layout)); len(runs) != 0 {
					t.Errorf("runs %+v, want none", runs)
				}
			})
		}
	}
}

// up needs one server named, and only magnum's.
func TestPanesUpNeedsOneOfMagnumsServers(t *testing.T) {
	dt := panesTest(t)
	for _, args := range [][]string{{"panes", "up"}, {"panes", "up", "herdr"}, {"panes", "up", "rex", "herdr-core"}} {
		dt.stderr.Reset()
		if code := dt.run(args[0], args[1:]...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if len(dt.fake.Calls) != 0 {
		t.Errorf("ran %v", dt.fake.Calls)
	}
}

// panes restart needs --drain or --now, as daemon-restart does: a restart
// of Rex ends every program in its panes.
func TestPanesRestartNeedsDrainOrNow(t *testing.T) {
	dt := panesTest(t)
	dt.selectPanes("rex", "")
	if code := dt.run("panes", "restart"); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	actContains(t, dt.stderr.String(), "pass --drain", "or --now")
	if len(dt.fake.Calls) != 0 {
		t.Errorf("ran %v", dt.fake.Calls)
	}
}

// On herdr magnum has no server of its own: herdr is the operator's, so a
// restart restarts nothing, drains nothing, and says so.
func TestPanesRestartOnHerdrSaysThereIsNothingOfMagnumsToRestart(t *testing.T) {
	dt := panesTest(t)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { t.Error("a daemon was looked at"); return 0, nil }
	if code := dt.run("panes", "restart", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "nothing of magnum's to restart: its panes run in herdr")
	if len(dt.fake.Calls) != 0 {
		t.Errorf("ran %v", dt.fake.Calls)
	}
}

// A server that was never brought up is refused before any drain starts:
// a Rex job with no plist, a herdr-core session no core answers for (a
// restart through hc would start one).
func TestPanesRestartRefusesAServerThatIsNotSetUp(t *testing.T) {
	for _, c := range []struct{ backend, why, fix string }{
		{"rex", "magnum's Rex server is not set up", "`magnum panes up rex` brings it up"},
		{"herdr-core", "no core of session magnum answers on " + testHCSocket, "`magnum panes up herdr-core` starts it"},
	} {
		t.Run(c.backend, func(t *testing.T) {
			dt := panesTest(t)
			dt.selectPanes(c.backend, "")
			daemonSys.FactoryPID = func(paths.Layout) (int, error) { t.Error("the factory was drained"); return 0, nil }
			if code := dt.run("panes", "restart", "--drain"); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			actContains(t, dt.stderr.String(), c.why, c.fix)
			if len(dt.fake.Calls) != 0 {
				t.Errorf("ran %v", dt.fake.Calls)
			}
		})
	}
}

// writeRexPlist puts a plist of magnum's Rex job where launchd keeps it.
func (dt *daemonGroupTest) writeRexPlist(t *testing.T) string {
	t.Helper()
	path := launchd.AgentPath(dt.userHome, rexLabel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("an older plist"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// panes restart --drain drains the factory daemon (and the review daemon,
// as daemon-restart --drain does) before it reloads the Rex job, and lifts
// the factory's drain after it: no restart of the factory daemon ends it
// here, as one does after factory install.
func TestPanesRestartDrainsTheFactoryReloadsRexAndLiftsTheDrain(t *testing.T) {
	dt := panesTest(t, factoryPS()...)
	dt.selectPanes("rex", "")
	path := dt.writeRexPlist(t)
	seedIdleRegistry(t, dt) // the review daemon runs (launchd says so), so it has a registry to drain
	l := dt.ctx.Layout
	daemonSys.FactoryPID = func(paths.Layout) (int, error) { return 250, nil }
	daemonSys.FactoryKick = func(paths.Layout) (int, error) { return 250, nil }
	writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{factoryRound}})
	sleeps := 0
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		sleeps++
		v, _ := factory.ReadDrain(l)
		if v != "" { // the factory's tick takes the drain; the round ends
			writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v, Work: []factory.WorkItem{factoryRepair}})
		}
		if v != "" && len(dt.fake.CallsWithPrefix("launchctl", "bootout")) != 0 {
			t.Errorf("sleep %d: the Rex job was reloaded while the drain held", sleeps)
		}
		return nil
	}
	if code := dt.run("panes", "restart", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout", "gui/501/"+rexLabel)); n != 1 {
		t.Errorf("%d bootouts of the Rex job, want 1", n)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootstrap", "gui/501", path)); n != 1 {
		t.Errorf("%d bootstraps of the Rex job, want 1", n)
	}
	if v, err := factory.ReadDrain(l); err != nil || v != "" {
		t.Errorf("drain.json holds %q (%v) after the restart, want the drain lifted", v, err)
	}
	actContains(t, dt.stdout.String(), "nothing new starts in the factory", "rex: restarted zhuravel.magnum.rex",
		"rex: magnum's server answers on "+testRexSocket+": rex 1.0.1")
	if strings.Contains(dt.stdout.String(), "restarted factory daemon") || strings.Contains(dt.stdout.String(), "cuts the") {
		t.Errorf("the restart speaks of a restarted factory daemon, or of a repair it cuts:\n%s", dt.stdout)
	}
}

// panes restart --drain drains the review daemon as daemon-restart --drain
// does: the Rex job is reloaded only once its rounds ended, and the drain
// is lifted after.
func TestPanesRestartDrainsTheReviewDaemonFirst(t *testing.T) {
	dt := panesTest(t)
	dt.selectPanes("rex", "")
	dt.writeRexPlist(t)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	seedRoundInFlight(t, dt)
	sleeps := 0
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		sleeps++
		if _, ok := draining(t, dt); ok && len(dt.fake.CallsWithPrefix("launchctl", "bootout")) != 0 {
			t.Errorf("sleep %d: the Rex job was reloaded while the review drain held", sleeps)
		}
		if sleeps == 3 {
			finishRound(t, dt)
		}
		return nil
	}
	if code := dt.run("panes", "restart", "rex", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "no new rounds start; waiting for 1 round(s) in flight", "drained after",
		"rex: restarted zhuravel.magnum.rex")
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout", "gui/501/"+rexLabel)); n != 1 {
		t.Errorf("%d bootouts of the Rex job, want 1", n)
	}
	if _, ok := draining(t, dt); ok {
		t.Error("the review drain was kept after the restart")
	}
}

// factoryPS answers the factory daemon's pid 250 as `magnum factory
// daemon`, and this command's start (its drain's).
func factoryPS() []execx.Rule {
	comm, args := daemonRulePS("/opt/bin/magnum", "/opt/bin/magnum factory daemon")
	start := daemonRuleOK([]string{"ps", "-p", strconv.Itoa(os.Getpid()), "-o", "lstart="}, "Sat Nov  7 15:04:05 2026\n")
	return []execx.Rule{comm, args, start}
}

// atBootout is launchd's rules (installRules) with fn run at each bootout,
// after the job is unloaded.
func atBootout(fn func()) []execx.Rule {
	rules := installRules(herdrPluginListEmpty)
	for i, r := range rules {
		if slices.Equal(r.Prefix, []string{"launchctl", "bootout"}) {
			unload := r.Fn
			rules[i].Fn = func(c execx.Cmd) (execx.Result, error) {
				res, err := unload(c)
				fn()
				return res, err
			}
		}
	}
	return rules
}

// seedIdleRegistry writes the review daemon's registry with no round in
// flight.
func seedIdleRegistry(t *testing.T, dt *daemonGroupTest) {
	t.Helper()
	if err := dt.ctx.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	storetest.Seed(t, dt.ctx.Layout.DB())
}

// panes restart --drain holds the review daemon's drain from its start to
// its end, also when no round is in flight at its start: while it waits
// for the factory's work, an idle review daemon would otherwise start a
// round on the server the restart then stops (the S6 review's P3-1).
func TestPanesRestartHoldsAnIdleReviewDaemonsDrainWhileItWaitsForTheFactory(t *testing.T) {
	var dt *daemonGroupTest
	drainedAtBootout := false
	dt = panesTest(t, append(factoryPS(), atBootout(func() { _, drainedAtBootout = draining(t, dt) })...)...)
	dt.selectPanes("rex", "")
	dt.writeRexPlist(t)
	seedIdleRegistry(t, dt)
	l := dt.ctx.Layout
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	daemonSys.FactoryPID = func(paths.Layout) (int, error) { return 250, nil }
	daemonSys.FactoryKick = func(paths.Layout) (int, error) { return 250, nil }
	writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Work: []factory.WorkItem{factoryRound}})
	waits, held := 0, 0
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		waits++
		if _, ok := draining(t, dt); ok {
			held++
		}
		if v, _ := factory.ReadDrain(l); v != "" && waits >= 3 { // the factory's round ends
			writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v})
		}
		return nil
	}
	if code := dt.run("panes", "restart", "rex", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if waits < 3 || held != waits {
		t.Errorf("the factory was waited for %d times, of which the review daemon was drained in %d", waits, held)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout", "gui/501/"+rexLabel)); n != 1 || !drainedAtBootout {
		t.Errorf("%d bootouts of the Rex job, the review daemon drained at it: %v; want 1, drained", n, drainedAtBootout)
	}
	if _, ok := draining(t, dt); ok {
		t.Error("the review drain was kept after the restart")
	}
}

// A factory guard that gives up after the review drain began lifts the
// review drain too: no drain of panes restart outlives it (the S6 review's
// P3-3).
func TestPanesRestartLiftsTheReviewDrainWhenTheFactoryCannotBeDrained(t *testing.T) {
	dt := panesTest(t, factoryPS()...)
	dt.selectPanes("rex", "")
	dt.writeRexPlist(t)
	seedIdleRegistry(t, dt)
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	reviewHeld := false
	daemonSys.FactoryPID = func(paths.Layout) (int, error) {
		_, reviewHeld = draining(t, dt)
		return 0, errors.New("factory.pid: permission denied")
	}
	if code := dt.run("panes", "restart", "rex", "--drain"); code != 1 {
		t.Fatalf("exit %d, want 1; stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stderr.String(), "cannot tell whether the factory daemon runs")
	if !reviewHeld {
		t.Fatal("the review daemon was not drained when the factory was looked at")
	}
	if _, ok := draining(t, dt); ok {
		t.Error("the review drain was kept after the factory guard gave up")
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout")); n != 0 {
		t.Errorf("%d bootouts after the factory guard gave up", n)
	}
}

// panes restart --drain takes the review daemon's drain first and reads the
// rounds in flight after it: a round the daemon claimed in the moment before
// the drain began (here, as the drain is written) is waited for, never cut
// by the restart (the S7 review's P3-4).
func TestPanesRestartWaitsForARoundClaimedAsItsDrainBegins(t *testing.T) {
	var dt *daemonGroupTest
	inFlightAtBootout := true
	dt = panesTest(t, atBootout(func() {
		rounds, err := dt.ctx.activeRounds(context.Background())
		inFlightAtBootout = err != nil || !rounds.none()
	})...)
	dt.selectPanes("rex", "")
	dt.writeRexPlist(t)
	seedIdleRegistry(t, dt)
	st, err := store.Open(dt.ctx.Layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	inspSeedPR(t, st, "talkable/talkable", 42, store.PRQueued, nil)
	// The daemon's tick claims #42 in the same moment as the drain begins.
	if _, err := st.DB().Exec(`CREATE TRIGGER claim_at_drain AFTER INSERT ON kv WHEN NEW.key = '` + engine.KVDaemonDraining + `'
BEGIN UPDATE prs SET state = '` + store.PRReviewing + `' WHERE number = 42; END`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	waits := 0
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		if waits++; waits == 2 {
			finishRound(t, dt)
		}
		return nil
	}
	if code := dt.run("panes", "restart", "rex", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "waiting for 1 round(s) in flight", "talkable/talkable#42 (reviewing)", "drained after 10s")
	if inFlightAtBootout {
		t.Error("the Rex job was booted out under a review round in flight")
	}
	if _, ok := draining(t, dt); ok {
		t.Error("the review drain was kept after the restart")
	}
}

// A panes restart whose read of the rounds in flight fails after it took the
// review drain lifts the drain and restarts nothing.
func TestPanesRestartLiftsItsDrainWhenItCannotReadTheRoundsAfterIt(t *testing.T) {
	dt := panesTest(t)
	dt.selectPanes("rex", "")
	dt.writeRexPlist(t)
	seedIdleRegistry(t, dt)
	st, err := store.Open(dt.ctx.Layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	inspSeedPR(t, st, "talkable/talkable", 42, store.PRQueued, nil)
	// As the drain is written, #42's row turns into one the read cannot scan.
	if _, err := st.DB().Exec(`CREATE TRIGGER unreadable_at_drain AFTER INSERT ON kv WHEN NEW.key = '` + engine.KVDaemonDraining + `'
BEGIN UPDATE prs SET state = '` + store.PRReviewing + `', number = 'x' WHERE number = 42; END`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	daemonSys.DaemonPID = func(paths.Layout) (int, error) { return 100, nil }
	if code := dt.run("panes", "restart", "rex", "--drain"); code != 1 {
		t.Fatalf("exit %d, want 1; stdout: %s", code, dt.stdout)
	}
	actContains(t, dt.stderr.String(), "cannot tell whether review rounds are in flight")
	if _, ok := draining(t, dt); ok {
		t.Error("the review drain was kept after the read failed")
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout")); n != 0 {
		t.Errorf("%d bootouts after the read failed", n)
	}
}

// startsNothingOnceDone is a runner that, as a real one does, starts no
// command under a context that ended.
type startsNothingOnceDone struct{ execx.Runner }

func (r startsNothingOnceDone) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	if err := ctx.Err(); err != nil {
		return execx.Result{}, err
	}
	return r.Runner.Run(ctx, c)
}

// An interrupt that arrives while the Rex job is reloaded does not cut the
// reload: the job is loaded again after its bootout, so ctrl+c never
// leaves magnum's server down (the S6 review's P3-3).
func TestPanesRestartLoadsTheRexJobAgainAfterAnInterruptAtItsBootout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dt := panesTest(t, atBootout(cancel)...) // ctrl+c, right after the stop
	dt.selectPanes("rex", "")
	path := dt.writeRexPlist(t)
	daemonSys.Runner = startsNothingOnceDone{dt.fake}
	daemonSys.Signals = func() (context.Context, context.CancelFunc) { return ctx, func() {} }
	if code := dt.run("panes", "restart", "rex", "--now"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if ctx.Err() == nil {
		t.Fatal("the bootout never ran")
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootstrap", "gui/501", path)); n != 1 {
		t.Errorf("%d bootstraps of the Rex job after an interrupt at its bootout, want 1", n)
	}
}

// install --no-launchd leaves the Rex job alone, as it leaves the daemon's:
// a config that selects Rex gets no plist and no launchctl call for it
// (the S6 review's P3-3).
func TestInstallWithoutLaunchdWritesNoRexJob(t *testing.T) {
	dt := panesTest(t)
	dt.writeBinary(t)
	dt.selectPanes("rex", "")
	if code := dt.run("install", "--no-launchd"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if _, err := os.Stat(launchd.AgentPath(dt.userHome, rexLabel)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install --no-launchd wrote the Rex job: %v", err)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl")); n != 0 {
		t.Fatalf("install --no-launchd ran launchctl %d times: %v", n, dt.fake.CallsWithPrefix("launchctl"))
	}
}

// Off macOS panes restart herdr-core stays `hc server restart`, whose new
// core takes the environment of the command: the user's runtime directory
// (XDG_RUNTIME_DIR, else /run/user/<uid>, where hc finds the core) and the
// shell's MISE_TRUSTED_CONFIG_PATHS go in, and one line says the core has
// this command's environment, not the user unit's.
func TestPanesRestartHerdrCoreOffMacOSSaysTheCoreHasTheCallersEnvironment(t *testing.T) {
	dt := panesTest(t, daemonRuleOK([]string{"/usr/bin/env", "-i"}, hcStartJSON))
	t.Cleanup(execx.SetHostOS("linux"))
	daemonSys.UID = func() int { return 1001 }
	daemonSys.IsDir = func(p string) bool { return p == "/run/user/1001" }
	shell := map[string]string{"SHELL": "/bin/bash", "MISE_TRUSTED_CONFIG_PATHS": "/home/magnum/src"}
	daemonSys.Getenv = func(k string) string { return shell[k] }
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
	if code := dt.run("panes", "restart", "herdr-core", "--now"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	calls := dt.fake.CallsWithPrefix("/usr/bin/env", "-i")
	if len(calls) != 1 || !slices.Contains(argv(calls[0]), "XDG_RUNTIME_DIR=/run/user/1001") ||
		!slices.Contains(argv(calls[0]), "MISE_TRUSTED_CONFIG_PATHS=/home/magnum/src") {
		t.Fatalf("ran %v, want hc server restart with the runtime directory and the trusted mise paths", calls)
	}
	if n := len(dt.fake.CallsWithPrefix("systemctl")); n != 0 {
		t.Fatalf("the restart ran systemctl %d times", n)
	}
	actContains(t, dt.stdout.String(), "herdr-core: a core restarted this way has the environment of this command, "+
		"not the one of the user unit hc-session@magnum.service",
		"herdr-core: restarted the core of session magnum (pid 6300, hc 0.1.23)")
}

// panes restart herdr-core is `hc server restart` of the session, in the
// same clean environment, then the wait for the core to answer.
func TestPanesRestartHerdrCoreRestartsTheCoreOfTheSession(t *testing.T) {
	dt := panesTest(t, daemonRuleOK([]string{"/usr/bin/env", "-i"}, hcStartJSON))
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
	if code := dt.run("panes", "restart", "herdr-core", "--now"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	calls := dt.fake.CallsWithPrefix("/usr/bin/env", "-i")
	if len(calls) != 1 || !slices.Equal(argv(calls[0])[len(argv(calls[0]))-4:], []string{dt.hcBin(), "server", "restart", "--json"}) ||
		!slices.Contains(argv(calls[0]), "HC_SESSION=magnum") {
		t.Fatalf("ran %v, want one hc server restart of session magnum", calls)
	}
	actContains(t, dt.stdout.String(), "herdr-core: restarted the core of session magnum (pid 6300, hc 0.1.23)")
	if strings.Contains(dt.stdout.String(), "user unit") {
		t.Fatalf("on macOS the restart spoke of a user unit: %s", dt.stdout)
	}
}

// magnum install brings up the server the config selects, and none while
// the config runs magnum's panes in herdr: nothing starts live before S11.
func TestInstallBringsUpOnlyTheServerTheConfigSelects(t *testing.T) {
	dt := panesTest(t)
	dt.writeBinary(t)
	if code := dt.run("install"); code != 0 {
		t.Fatalf("herdr: exit %d, stderr: %s", code, dt.stderr)
	}
	if _, err := os.Stat(launchd.AgentPath(dt.userHome, rexLabel)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install on herdr wrote the Rex job: %v", err)
	}
	if strings.Contains(dt.stdout.String(), "rex:") || strings.Contains(dt.stdout.String(), "herdr-core:") {
		t.Fatalf("install on herdr spoke of a pane server:\n%s", dt.stdout)
	}

	dt.selectPanes("herdr", "rex")
	dt.stdout.Reset()
	if code := dt.run("install"); code != 0 {
		t.Fatalf("rex: exit %d, stderr: %s", code, dt.stderr)
	}
	if _, err := os.Stat(launchd.AgentPath(dt.userHome, rexLabel)); err != nil {
		t.Fatalf("install with the factory on rex wrote no Rex job: %v", err)
	}
	actContains(t, dt.stdout.String(), "rex: wrote", "rex: magnum's server answers on")
}

// The pane servers' environment holds the basics and nothing else of the
// shell's; for launchd, macOS's own ssh-agent socket stays out.
func TestThePaneServersEnvironmentHoldsOnlyTheBasics(t *testing.T) {
	shell := map[string]string{"SHELL": "/bin/bash", "LANG": "en_US.UTF-8", "SSH_AUTH_SOCK": "/private/tmp/com.apple.launchd.x/Listeners",
		"REX_SESSION": "s", "HC_TERMINAL_ID": "t1", "MAGNUM_HOME": "/x", "HERDR_SOCKET_PATH": "/h", "CLAUDECODE": "1",
		"MISE_TRUSTED_CONFIG_PATHS": "/Users/alice/src"}
	get := func(k string) string { return shell[k] }
	env := paneServerEnv("/Users/alice", get, false)
	if want := []string{"HOME", "LANG", "PATH", "SHELL", "SSH_AUTH_SOCK"}; !slices.Equal(sortedKeys(env), want) {
		t.Fatalf("environment %v, want the names %v", sortedKeys(env), want)
	}
	if env["SHELL"] != "/bin/bash" || env["HOME"] != "/Users/alice" {
		t.Fatalf("environment %v", env)
	}
	if _, ok := paneServerEnv("/Users/alice", get, true)["SSH_AUTH_SOCK"]; ok {
		t.Fatal("launchd's environment keeps macOS's own ssh-agent socket, which goes stale at the next login")
	}
	shell["SSH_AUTH_SOCK"] = "/Users/alice/.agent.sock"
	if paneServerEnv("/Users/alice", get, true)["SSH_AUTH_SOCK"] != "/Users/alice/.agent.sock" {
		t.Fatal("launchd's environment drops the shell's own ssh-agent socket")
	}
	if paneServerEnv("/Users/alice", func(string) string { return "" }, false)["SHELL"] != "/bin/zsh" {
		t.Fatal("no SHELL is not zsh")
	}
}

// Off macOS a missing SHELL is the user's login shell (execx.LoginShellOf:
// the passwd entry's, else /bin/sh), never zsh, which a server may lack;
// the user's runtime directory goes in (XDG_RUNTIME_DIR, else
// /run/user/<uid> when it exists), and MISE_TRUSTED_CONFIG_PATHS when the
// environment has it.
func TestThePaneServersEnvironmentOffMacOS(t *testing.T) {
	storetest.Serial(t) // swaps the host's system and daemonSys
	t.Cleanup(execx.SetHostOS("linux"))
	old := daemonSys
	t.Cleanup(func() { daemonSys = old })
	daemonSys.UID = func() int { return 1001 }
	daemonSys.IsDir = func(string) bool { return false }
	none := func(string) string { return "" }
	if env := paneServerEnv("/home/magnum", none, false); env["XDG_RUNTIME_DIR"] != "" || env["MISE_TRUSTED_CONFIG_PATHS"] != "" {
		t.Fatalf("environment %v, want no runtime directory where none is", env)
	}
	daemonSys.IsDir = func(p string) bool { return p == "/run/user/1001" }
	if got := paneServerEnv("/home/magnum", none, false)["XDG_RUNTIME_DIR"]; got != "/run/user/1001" {
		t.Fatalf("XDG_RUNTIME_DIR with none set = %q, want the user's /run/user/1001", got)
	}
	if got := paneServerEnv("/home/magnum", func(k string) string {
		return map[string]string{"MISE_TRUSTED_CONFIG_PATHS": "/home/magnum/src"}[k]
	}, false)["MISE_TRUSTED_CONFIG_PATHS"]; got != "/home/magnum/src" {
		t.Fatalf("MISE_TRUSTED_CONFIG_PATHS = %q, want the shell's", got)
	}
	if got, want := paneServerEnv("/home/magnum", none, false)["SHELL"], execx.LoginShellOf("linux", none); got != want {
		t.Fatalf("SHELL with none set = %q, want the login shell %q", got, want)
	}
	env := paneServerEnv("/home/magnum", func(k string) string {
		return map[string]string{"SHELL": "/bin/bash", "XDG_RUNTIME_DIR": "/run/user/1001"}[k]
	}, false)
	if env["SHELL"] != "/bin/bash" || env["XDG_RUNTIME_DIR"] != "/run/user/1001" {
		t.Fatalf("environment %v, want SHELL and XDG_RUNTIME_DIR kept", env)
	}
}

// sortedKeys are m's keys in order.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// magnum status shows magnum's servers, one line each, only when the
// config runs panes on one: on herdr there is none to show.
func TestStatusShowsMagnumsServersOnlyWhenTheConfigSelectsOne(t *testing.T) {
	dt := panesTest(t)
	cfg := dt.ctx.preset
	if f := statusServersOf(cfg, dt.fake, 501, dt.userHome); f != nil {
		t.Fatal("status reads a pane server while the config runs every pane in herdr")
	}
	dt.selectPanes("rex", "herdr-core")
	f := statusServersOf(dt.ctx.preset, dt.fake, 501, dt.userHome)
	if f == nil {
		t.Fatal("status reads no pane server with the panes on rex and herdr-core")
	}
	got := f(t.Context())
	if len(got) != 2 || got[0].Backend != terminal.BackendRex || got[1].Backend != terminal.BackendHerdrCore {
		t.Fatalf("servers %+v, want rex then herdr-core", got)
	}
	var w strings.Builder
	statusRender(&w, statusReport{Servers: got})
	actContains(t, w.String(),
		"server:   rex (magnum's server) answers on "+testRexSocket+": rex 1.0.1, launchd running, pid 4242\n",
		"server:   herdr-core (session magnum) does not answer on "+testHCSocket+" (hc hello: no core): `magnum panes up herdr-core` brings it up\n")
	if n := len(dt.fake.CallsWithPrefix("/usr/bin/env")); n != 0 {
		t.Fatalf("status ran hc %d times: a look never starts a core", n)
	}
}

// panes restart --drain does not wait for a factory stage's turn, which can
// run for hours (the drain's work record never names one): the Rex job is
// reloaded while the stage is mid-turn, which ends its agent, and the
// command says that each daemon resumes its agents' conversations in their
// panes after it, a stage cut mid-turn included: the restart ends the cut
// run, and the factory's recovery resumes the stage as soon as it sees the
// restart, while this drain still holds new starts (runtime's
// TestUnderThePanesRestartDrainAStageARestartCutResumesOnceTheFactorySeesIt).
func TestPanesRestartDrainCutsAStageMidTurnAndSaysItResumes(t *testing.T) {
	dt := panesTest(t, factoryPS()...)
	dt.selectPanes("rex", "")
	dt.writeRexPlist(t)
	seedIdleRegistry(t, dt)
	l := dt.ctx.Layout
	daemonSys.FactoryPID = func(paths.Layout) (int, error) { return 250, nil }
	daemonSys.FactoryKick = func(paths.Layout) (int, error) { return 250, nil }
	writeFactoryWork(t, l, factory.WorkRecord{PID: 250}) // a stage's turn runs: no drain work
	daemonSys.Sleep = func(context.Context, time.Duration) error {
		if v, _ := factory.ReadDrain(l); v != "" {
			writeFactoryWork(t, l, factory.WorkRecord{PID: 250, Drain: v})
		}
		return nil
	}
	if code := dt.run("panes", "restart", "rex", "--drain"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootout", "gui/501/"+rexLabel)); n != 1 {
		t.Errorf("%d bootouts of the Rex job, want 1", n)
	}
	actContains(t, dt.stdout.String(), "rex: restarted zhuravel.magnum.rex (every program in magnum's Rex panes ended with it)",
		"rex: each daemon resumes its agents' conversations in their panes once it sees the restart, a factory stage cut "+
			"mid-turn included: the drain waits for no stage's turn, which can run for hours")
}
