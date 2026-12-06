package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// hcStarts has the harness's hc start a core, which then answers on
// [herdr_core] socket, and returns the count of starts so far.
func hcStarts(dt *daemonGroupTest) func() int {
	started := 0
	dt.fake.Rules = append([]execx.Rule{{Prefix: []string{"/usr/bin/env", "-i"}, Fn: func(execx.Cmd) (execx.Result, error) {
		started++
		return execx.Result{Stdout: []byte(hcStartJSON)}, nil
	}}}, dt.fake.Rules...)
	daemonSys.HCHello = func(_ context.Context, socket string) (hcterm.Hello, error) {
		if started == 0 || socket != testHCSocket {
			return hcterm.Hello{}, errors.New("hc hello: no core")
		}
		return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3"}, nil
	}
	return func() int { return started }
}

// After a reboot nothing starts herdr-core's core: the review daemon's
// start brings up the server [panes] backend selects, as `magnum panes up`
// does (the core in an environment of its own), says so, and only then
// builds the daemon, which here stops at a registry it cannot open.
func TestTheReviewDaemonsStartBringsUpTheServerItsPanesRunOn(t *testing.T) {
	dt := panesTest(t)
	dt.selectPanes("herdr-core", "herdr")
	starts := hcStarts(dt)
	c := loaded(t, dt.ctx)
	c.Config.Daemon.ShellPath = false
	daemonSys.Setenv = func(string, string) error { return nil } // no LANG reaches the test process
	if err := c.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Layout.DB(), []byte("not a registry"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := runDaemonEngine(t.Context(), c, daemonOptions{Once: true})

	if err == nil {
		t.Fatal("the daemon started on a registry it cannot open")
	}
	if n := starts(); n != 1 {
		t.Fatalf("%d starts of the core, want 1 before the daemon is built", n)
	}
	if calls := dt.fake.CallsWithPrefix("/usr/bin/env", "-i", "HC_SESSION=magnum"); len(calls) != 1 {
		t.Fatalf("the start ran %v, want hc's in the pane servers' environment", dt.fake.Calls)
	}
	actContains(t, dt.stdout.String(), "magnum daemon: [panes] runs magnum's panes on herdr-core: bringing its server up",
		"herdr-core: started the core of session magnum (pid 6300, hc 0.1.23)", "herdr-core: the core answers on "+testHCSocket)
}

// The factory daemon's start brings up the server [panes] factory selects:
// on Rex, init.lua and the LaunchAgent, loaded when launchd does not know
// it (after a reboot launchd loads it by itself), and says so.
func TestTheFactoryDaemonsStartBringsUpTheServerItsPanesRunOn(t *testing.T) {
	dt := panesTest(t, notLoadedRules()...)
	dt.selectPanes("herdr", "rex")
	c := loaded(t, dt.ctx)
	c.Config.Daemon.ShellPath = false
	daemonSys.Setenv = func(string, string) error { return nil } // no LANG reaches the test process
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())

	d, err := startFactoryDaemon(t.Context(), c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not start: %v", err)
	}
	d.Close()

	path := launchd.AgentPath(dt.userHome, rexLabel)
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootstrap", "gui/501", path)); n != 1 {
		t.Fatalf("%d bootstraps of %s, want 1", n, path)
	}
	actContains(t, dt.stdout.String(), "magnum factory daemon: [panes] runs magnum's panes on rex: bringing its server up",
		"rex: wrote "+inspTilde(filepath.Join(c.Config.Rex.StateDir, "init.lua")), "rex: magnum's server answers on "+testRexSocket)
}

// While [panes] selects herdr, a daemon's start brings no server up and
// says nothing of one; a dry run brings none up either.
func TestADaemonsStartOnHerdrBringsNoServerUp(t *testing.T) {
	dt := panesTest(t)
	starts := hcStarts(dt)
	c := loaded(t, dt.ctx)
	paneServerAtStart(t.Context(), c, "daemon", c.Config.PanesBackend(), false)
	dt.selectPanes("herdr-core", "rex")
	dt.ctx.Config = nil
	c = loaded(t, dt.ctx)
	paneServerAtStart(t.Context(), c, "daemon", c.Config.PanesBackend(), true)
	paneServerAtStart(t.Context(), c, "factory daemon", c.Config.PanesFactory(), true)
	if n := starts(); n != 0 || len(dt.fake.Calls) != 0 {
		t.Fatalf("%d core starts, calls %v: want none", n, dt.fake.Calls)
	}
	if dt.stdout.Len() != 0 || dt.stderr.Len() != 0 {
		t.Fatalf("the start spoke of a server: %s%s", dt.stdout, dt.stderr)
	}
}
