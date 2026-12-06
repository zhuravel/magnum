package cli

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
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

// A dry run of the review daemon brings no server up, even where [panes]
// selects one: it changes nothing on the machine.
func TestADryRunDaemonBringsNoServerUp(t *testing.T) {
	dt := panesTest(t)
	dt.selectPanes("herdr-core", "herdr")
	starts := hcStarts(dt)
	c := loaded(t, dt.ctx)
	c.Config.Daemon.ShellPath = false
	daemonSys.Setenv = func(string, string) error { return nil }
	if err := c.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Layout.DB(), []byte("not a registry"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := runDaemonEngine(t.Context(), c, daemonOptions{Once: true, DryRun: true}); err == nil {
		t.Fatal("the dry run started on a registry it cannot open")
	}
	if n := starts(); n != 0 {
		t.Fatalf("%d starts of the core in a dry run, want none", n)
	}
	if strings.Contains(dt.stdout.String(), "bringing its server up") {
		t.Fatalf("the dry run spoke of a bring-up: %s", dt.stdout)
	}
}

// A daemon's start never rewrites the Rex LaunchAgent `magnum panes up`
// wrote (from your terminal's environment, the one writer): it loads the
// job as it is, byte for byte. Where none is, it writes one.
func TestADaemonsStartKeepsTheRexJobPanesUpWrote(t *testing.T) {
	dt := panesTest(t, notLoadedRules()...)
	dt.selectPanes("herdr", "rex")
	c := loaded(t, dt.ctx)
	path := launchd.AgentPath(dt.userHome, rexLabel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := []byte("<?xml version=\"1.0\"?>\n<plist><dict><key>Label</key><string>" + rexLabel + "</string>" +
		"<!-- panes up wrote this from your terminal's environment --></dict></plist>\n")
	if err := os.WriteFile(path, mine, 0o644); err != nil {
		t.Fatal(err)
	}

	paneServerAtStart(t.Context(), c, "factory daemon", c.Config.PanesFactory(), false)

	if b, err := os.ReadFile(path); err != nil || string(b) != string(mine) {
		t.Fatalf("the daemon's start rewrote the job panes up wrote (%v):\n%s", err, b)
	}
	if n := len(dt.fake.CallsWithPrefix("launchctl", "bootstrap", "gui/501", path)); n != 1 {
		t.Fatalf("%d bootstraps of %s, want the job loaded as it is", n, path)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	dt.fake.Rules = append(notLoadedRules(), dt.fake.Rules...)
	paneServerAtStart(t.Context(), c, "factory daemon", c.Config.PanesFactory(), false)
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), "<string>server</string>") {
		t.Fatalf("with no job the daemon's start wrote %q (%v), want the server's job", b, err)
	}
}

// While a move from magnum's own herdr-core core is owed, a daemon's start
// brings that core up too (after a reboot nothing else starts it, and the
// move parks what it restores there): only magnum's own server the config
// describes, never one on another socket, never herdr, never the server
// the config's own destination is on (paneServerAtStart's), and never in
// a dry run or with no move owed.
func TestADaemonsStartBringsUpOnlyMagnumsServerOfTheRecordedPlace(t *testing.T) {
	dt := panesTest(t)
	starts := hcStarts(dt)
	c := loaded(t, dt.ctx)
	hc := func(name, socket string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: name, Socket: socket}
	}
	herdrOld := config.HerdrPanes(herdr.Session{Name: "reviews", Socket: "/run/herdr/reviews.sock"})
	for _, tc := range []struct {
		name      string
		rec, want terminal.Endpoint
		dry       bool
	}{
		{"no move owed", hc("reviews", testHCSocket), hc("reviews", testHCSocket), false},
		{"a move within magnum's core", hc("reviews", testHCSocket), hc("next", testHCSocket), false},
		{"a core not magnum's", hc("reviews", "/run/user/501/herdr-core/yours.sock"), herdrOld, false},
		{"from herdr", herdrOld, hc("reviews", testHCSocket), false},
		{"a dry run", hc("reviews", testHCSocket), herdrOld, true},
	} {
		recordedServerAtStart(t.Context(), c, "daemon", tc.rec, tc.want, tc.dry)
		if n := starts(); n != 0 {
			t.Fatalf("%s: %d starts of the core, want none", tc.name, n)
		}
	}
	if dt.stdout.Len() != 0 {
		t.Fatalf("the start spoke of a server: %s", dt.stdout)
	}

	recordedServerAtStart(t.Context(), c, "daemon", hc("reviews", testHCSocket), herdrOld, false)
	if n := starts(); n != 1 {
		t.Fatalf("%d starts of magnum's core the record names, want 1", n)
	}
	actContains(t, dt.stdout.String(), "magnum daemon: its panes move from herdr-core space reviews, which the registry records: "+
		"bringing its server up", "herdr-core: the core answers on "+testHCSocket)
}

// The factory daemon's start with a move owed from magnum's herdr-core
// core (the agents store records it, rows hold its ids, the config moves
// the factory's panes to herdr) brings that core up, so the move goes on
// after a reboot.
func TestTheFactoryDaemonsStartBringsUpTheServerItsPanesMoveFrom(t *testing.T) {
	dt := panesTest(t)
	dt.selectPanes("herdr", "herdr")
	starts := hcStarts(dt)
	withFactoryBackends(t, (&movingFakes{fakes: map[terminal.Endpoint]*terminaltest.Fake{}}).open)
	c := loaded(t, dt.ctx)
	c.Config.Daemon.ShellPath = false
	daemonSys.Setenv = func(string, string) error { return nil }
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())
	from := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: c.Config.HerdrCore.FactorySpace, Socket: testHCSocket}
	recordFactoryPanesIn(t, c.Layout.FactoryAgentsDB(), from)
	rowWithIDs(t, c.agentsStore(t))

	d, err := startFactoryDaemon(t.Context(), c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not start: %v", err)
	}
	mv := d.deps.PanesMove
	d.Close()
	if mv == nil || !mv.From.Same(from) {
		t.Fatalf("the start owes %+v, want the move from %s", mv, from.Where())
	}
	if n := starts(); n != 1 {
		t.Fatalf("%d starts of the core the move leaves, want 1", n)
	}
	actContains(t, dt.stdout.String(), "magnum factory daemon: its panes move from "+from.Where()+", which the registry records: "+
		"bringing its server up")
}

// The review daemon's start with a move owed from magnum's herdr-core core
// (the registry records the review panes there, the config puts them on
// herdr) brings that core up once it opened the App, so the move parks what
// the core holds after a reboot; a dry run brings none up.
func TestTheReviewDaemonsStartBringsUpTheServerItsPanesMoveFrom(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(map[bool]string{false: "a start", true: "a dry run"}[dry], func(t *testing.T) {
			dt := panesTest(t)
			dt.selectPanes("herdr", "herdr")
			starts := hcStarts(dt)
			c := loaded(t, dt.ctx)
			from := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: testHCSocket}
			st := storetest.OpenFile(t, c.Layout.DB())
			rec, err := json.Marshal(from.Recorded())
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SetKV(context.Background(), store.KVHerdrPanes, string(rec)); err != nil {
				t.Fatal(err)
			}
			st.Close()
			o := daemonOptions{Once: true, DryRun: dry}
			aopts := daemonAppOptions(c, o)
			aopts.Backends = func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
				return terminaltest.NewFake(b, terminal.Traits{}), nil
			}

			a, err := daemonApp(t.Context(), c, o, aopts)
			if err != nil {
				t.Fatalf("the daemon's App: %v", err)
			}
			bound := a.Panes.Binding
			a.Close()

			if !bound.Same(from) {
				t.Fatalf("the App's panes are in %s, want the recorded %s", bound.Where(), from.Where())
			}
			want := map[bool]int{false: 1, true: 0}[dry]
			if n := starts(); n != want {
				t.Fatalf("%d starts of the core the move leaves, want %d", n, want)
			}
			if said := strings.Contains(dt.stdout.String(), "its panes move from "+from.Where()+", which the registry records: "+
				"bringing its server up"); said == dry {
				t.Fatalf("the start said %q", dt.stdout)
			}
		})
	}
}

// A watch whose review panes run on magnum's herdr-core core ([[watch]]
// panes, bridge S13) has the review daemon's start bring that core up, as
// [panes] backend's, and say which watch wants it; a routed place the
// registry still records that no watch selects any more (a watch sent back,
// whose move parks its PRs there) is brought up too. Only magnum's own
// server: a recorded core at another socket is never started. A dry run
// brings none up.
func TestTheReviewDaemonsStartBringsUpTheServersItsWatchesRunOn(t *testing.T) {
	hcPlace := func(socket string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: socket, Instance: "c1e3"}
	}
	for _, tc := range []struct {
		name   string
		watch  string
		rec    terminal.Endpoint
		dry    bool
		starts int
		said   string
	}{
		{"a watch selects it", terminal.BackendHerdrCore, terminal.Endpoint{}, false, 1, "runs its review panes on herdr-core: bringing its server up"},
		{"a dry run", terminal.BackendHerdrCore, terminal.Endpoint{}, true, 0, ""},
		{"the registry records it", "", hcPlace(testHCSocket), false, 1,
			"the review panes on herdr-core space reviews, which the registry records, move back: bringing its server up"},
		{"a core not magnum's", "", hcPlace("/run/user/501/herdr-core/yours.sock"), false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dt := panesTest(t)
			dt.selectPanes("herdr", "herdr")
			cfg := *dt.ctx.preset
			cfg.Watches = append(slices.Clone(cfg.Watches), config.Watch{Owner: "example", Include: []string{"*"}, Panes: tc.watch})
			dt.ctx.preset = &cfg
			starts := hcStarts(dt)
			c := loaded(t, dt.ctx)
			if tc.rec != (terminal.Endpoint{}) {
				st := storetest.OpenFile(t, c.Layout.DB())
				raw, err := json.Marshal(tc.rec.Recorded())
				if err != nil {
					t.Fatal(err)
				}
				if err := st.SetKV(context.Background(), store.KVRoutedPanes(terminal.BackendHerdrCore), string(raw)); err != nil {
					t.Fatal(err)
				}
				st.Close()
			}
			o := daemonOptions{Once: true, DryRun: tc.dry}
			aopts := daemonAppOptions(c, o)
			aopts.Backends = func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
				return terminaltest.NewFake(b, terminal.Traits{}), nil
			}
			a, err := daemonApp(t.Context(), c, o, aopts)
			if err != nil {
				t.Fatalf("the daemon's App: %v", err)
			}
			a.Close()
			if n := starts(); n != tc.starts {
				t.Fatalf("%d starts of the core, want %d: %s", n, tc.starts, dt.stdout)
			}
			if tc.said == "" && dt.stdout.Len() != 0 || tc.said != "" && !strings.Contains(dt.stdout.String(), tc.said) {
				t.Fatalf("the start said %q, want %q", dt.stdout, tc.said)
			}
		})
	}
}
