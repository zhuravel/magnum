package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// rex 1.0.1's `rex version` (probed on 2026-12-05) and the header of `rex
// config check`.
const (
	rexVersionText = "rex 1.0.1\ncommit: abc\nbuilt: 2026-11-30T00:00:00Z\napi: revision 31 (supports 0 to 31)\n"
	rexConfigCheck = "generation: 1\npath: %s\nexists: true\nbindings: 0\nresume rules: %d\n"
)

// rexAPIList is `rex api list`'s two tables holding methods: the server's,
// then the block methods (CREATOR, METHOD, DESCRIPTION).
func rexAPIList(methods []string) string {
	var server, block strings.Builder
	server.WriteString("METHOD  DESCRIPTION\n")
	block.WriteString("Block methods:\nCREATOR  METHOD  DESCRIPTION\n")
	for _, m := range methods {
		if strings.HasPrefix(m, "com.superlogical.terminal.") {
			fmt.Fprintf(&block, "com.superlogical.terminal  %s  a block method\n", m)
			continue
		}
		fmt.Fprintf(&server, "%s  a server method\n", m)
	}
	return server.String() + "\n" + block.String()
}

// soundHello is the hello of a core magnum's adapter speaks to: hc 0.1.23,
// generation 1, every method and feature it needs.
func soundHello() hcterm.Hello {
	return hcterm.Hello{Generation: 1, Version: "0.1.23", CoreID: "c1e3", CoreName: "example",
		Methods: append(hcterm.Methods(), "server.status"), Features: append(hcterm.Features(), "framed")}
}

// doctorPanesFixture is doctor's fixture with magnum's two pane servers
// sound and checked (PaneServers): a rex CLI on disk ([rex] binary) whose
// server on [rex] socket answers rex 1.0.1 at API revision 31 with every
// method rexterm calls, init.lua in [rex] state_dir with no resume rules,
// and a core of hc 0.1.23 on [herdr_core] socket. The sockets are short
// paths no test binds; the fakes answer for the servers.
func doctorPanesFixture(t *testing.T) (doctorDeps, *execx.Fake) {
	t.Helper()
	storetest.Serial(t) // swaps daemonSys.HCHello and doctorGOOS
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	rex := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(rex, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Rex.Binary, cfg.Rex.Socket, cfg.Rex.StateDir = rex, testRexSocket, filepath.Join(t.TempDir(), "rex")
	cfg.HerdrCore.Socket = testHCSocket
	if err := os.MkdirAll(cfg.Rex.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rexInitPath(&cfg), []byte(rexterm.InitLua), 0o644); err != nil {
		t.Fatal(err)
	}
	d.Config = &cfg
	d.PaneServers = []string{terminal.BackendRex, terminal.BackendHerdrCore}
	f := d.Run.(*execx.Fake)
	f.Rules = append([]execx.Rule{
		daemonRuleOK([]string{rex, "version"}, rexVersionText),
		daemonRuleOK([]string{rex, "-S", testRexSocket, "api", "call", "server.version"}, rexServerVersionJSON),
		daemonRuleOK([]string{rex, "-S", testRexSocket, "api", "list"}, rexAPIList(rexterm.Methods())),
		daemonRuleOK([]string{rex, "config", "check"}, fmt.Sprintf(rexConfigCheck, rexInitPath(&cfg), 0)),
	}, f.Rules...)
	oldHello, oldGOOS := daemonSys.HCHello, doctorGOOS
	t.Cleanup(func() { daemonSys.HCHello, doctorGOOS = oldHello, oldGOOS })
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) { return soundHello(), nil }
	doctorGOOS = "linux" // no Rex for Mac bundle unless a test asks for it
	return d, f
}

// paneRows are the checks of doctor's pane server group, by name.
func paneRows(d doctorDeps) map[string]doctorCheck {
	return doctorByName(doctorPaneServers(context.Background(), d))
}

// A config that runs every pane in herdr gets no pane server rows, and
// doctor runs no rex: the rows are for a backend the config selects or
// --panes names.
func TestDoctorChecksNoPaneServerWhileHerdrRunsEveryPane(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	for _, c := range doctorRun(context.Background(), d) {
		if strings.HasPrefix(c.Name, "rex") || strings.HasPrefix(c.Name, "herdr-core") || c.Name == "factory panes" ||
			strings.HasSuffix(c.Name, " version") && c.Name != "herdr version" {
			t.Errorf("herdr alone, doctor checks %+v", c)
		}
	}
	if got := doctorPaneServerList(d.Config, ""); len(got) != 0 {
		t.Fatalf("herdr alone checks %v", got)
	}
	if got := doctorPaneServerList(d.Config, "herdr-core"); !slices.Equal(got, []string{"herdr-core"}) {
		t.Fatalf("--panes herdr-core checks %v", got)
	}
	cfg := *d.Config
	cfg.Panes.Backend, cfg.Panes.Factory = "rex", "herdr-core"
	if got := doctorPaneServerList(&cfg, "rex"); !slices.Equal(got, []string{"rex", "herdr-core"}) {
		t.Fatalf("rex and herdr-core selected, --panes rex: checks %v, want each once", got)
	}
}

// --panes takes magnum's servers alone: anything else is a usage error.
func TestDoctorPanesFlagTakesRexOrHerdrCore(t *testing.T) {
	c, _, errb := bareContext(t)
	if code := execute(c, []string{"doctor", "--panes", "herdr"}); code != 2 {
		t.Fatalf("doctor --panes herdr: exit %d, want 2", code)
	}
	actContains(t, errb.String(), "--panes takes rex or herdr-core")
}

// A sound Rex server and herdr-core core pass every row, and doctor never
// runs hc to look: a run of hc starts a core.
func TestDoctorPassesSoundPaneServers(t *testing.T) {
	d, f := doctorPanesFixture(t)
	m := paneRows(d)
	for _, name := range []string{"rex socket", "rex cli", "rex resume", "rex server", "rex api", "rex version", "rex methods",
		"herdr-core socket", "herdr-core core", "herdr-core version", "herdr-core methods", "herdr-core features"} {
		if c, ok := m[name]; !ok || c.Status != doctorPass {
			t.Errorf("%s = %+v, want a pass", name, c)
		}
	}
	if _, ok := m["rex for mac"]; ok {
		t.Errorf("rex for mac = %+v off macOS", m["rex for mac"])
	}
	for _, c := range f.Calls {
		if filepath.Base(c.Name) == "hc" || slices.Contains(c.Args, "hc") {
			t.Errorf("doctor ran %s", c.String())
		}
	}
	for _, c := range f.CallsWithPrefix(d.Config.Rex.Binary) {
		if c.Env["REX_AUTOSTART"] != "0" {
			t.Errorf("%s runs without REX_AUTOSTART=0: a look at a server that is down would start one", c.String())
		}
	}
}

// Each Rex row fails or warns on its own fault, with the fix that mends it.
func TestDoctorRexRowsNameEachFault(t *testing.T) {
	for _, c := range []struct {
		name   string
		break_ func(t *testing.T, d *doctorDeps, f *execx.Fake)
		row    string
		status string
		words  []string
		fix    string
	}{
		{"no CLI", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			d.Config.Rex.Binary = filepath.Join(t.TempDir(), "rex")
		}, "rex cli", doctorFail, []string{"no rex CLI"}, "set [rex] binary"},
		{"the server is down", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			f.Rules = append([]execx.Rule{daemonRuleExit([]string{d.Config.Rex.Binary, "-S", testRexSocket, "api", "call"}, 1,
				"error: no server at "+testRexSocket)}, f.Rules...)
		}, "rex server", doctorFail, []string{"does not answer on " + testRexSocket}, "`magnum panes up rex`"},
		{"a CLI other than the server", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			f.Rules = append([]execx.Rule{daemonRuleOK([]string{d.Config.Rex.Binary, "version"}, strings.Replace(rexVersionText, "1.0.1", "1.0.2", 1))}, f.Rules...)
		}, "rex version", doctorWarn, []string{"rex CLI is 1.0.2", "server runs 1.0.1"}, "`magnum panes restart rex --drain`"},
		{"an old API", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			f.Rules = append([]execx.Rule{daemonRuleOK([]string{d.Config.Rex.Binary, "-S", testRexSocket, "api", "call"},
				strings.Replace(rexServerVersionJSON, `"api_revision":31`, `"api_revision":30`, 1))}, f.Rules...)
		}, "rex api", doctorFail, []string{"API revision 30", "31 or later"}, "`magnum panes restart rex --drain`"},
		{"a method missing", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			less := slices.DeleteFunc(rexterm.Methods(), func(m string) bool { return m == "com.superlogical.terminal.write" || m == "session.attach" })
			f.Rules = append([]execx.Rule{daemonRuleOK([]string{d.Config.Rex.Binary, "-S", testRexSocket, "api", "list"}, rexAPIList(less))}, f.Rules...)
		}, "rex methods", doctorFail, []string{"com.superlogical.terminal.write, session.attach"}, "update Rex"},
		{"resume rules", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			f.Rules = append([]execx.Rule{daemonRuleOK([]string{d.Config.Rex.Binary, "config", "check"},
				fmt.Sprintf(rexConfigCheck, rexInitPath(d.Config), 1))}, f.Rules...)
		}, "rex resume", doctorFail, []string{"1 resume rule:"}, "`magnum panes up rex`"},
		{"no init.lua", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			if err := os.Remove(rexInitPath(d.Config)); err != nil {
				t.Fatal(err)
			}
		}, "rex resume", doctorFail, []string{"is missing"}, "`magnum panes up rex`"},
		{"a socket too long", func(t *testing.T, d *doctorDeps, f *execx.Fake) {
			t.Helper()
			d.Config.Rex.Socket = "/tmp/" + strings.Repeat("s", rexterm.SocketMax-len("/tmp/")+1)
		}, "rex socket", doctorFail, []string{"104 bytes"}, "set [rex] socket"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, f := doctorPanesFixture(t)
			c.break_(t, &d, f)
			got, ok := paneRows(d)[c.row]
			if !ok || got.Status != c.status || !strings.Contains(got.Fix, c.fix) {
				t.Fatalf("%s = %+v, want %s with the fix %q", c.row, got, c.status, c.fix)
			}
			actContains(t, got.Detail, c.words...)
		})
	}
}

// A server that does not answer is one failure: no row reads an API
// revision, a version, methods or features it never sent.
func TestDoctorSaysNothingMoreOfAServerThatDoesNotAnswer(t *testing.T) {
	d, f := doctorPanesFixture(t)
	f.Rules = append([]execx.Rule{daemonRuleExit([]string{d.Config.Rex.Binary, "-S", testRexSocket, "api", "call"}, 1,
		"error: no server at "+testRexSocket)}, f.Rules...)
	daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) {
		return hcterm.Hello{}, errors.New("hc hello: no core")
	}
	m := paneRows(d)
	for _, row := range []string{"rex server", "herdr-core core"} {
		if m[row].Status != doctorFail {
			t.Errorf("%s = %+v, want a failure", row, m[row])
		}
	}
	for _, row := range []string{"rex api", "rex version", "rex methods", "herdr-core version", "herdr-core methods", "herdr-core features"} {
		if c, ok := m[row]; ok {
			t.Errorf("a server that does not answer, %s = %+v, want no row", row, c)
		}
	}
	if n := len(f.CallsWithPrefix(d.Config.Rex.Binary, "-S", testRexSocket, "api", "list")); n != 0 {
		t.Errorf("doctor listed the API of a server that does not answer %d times", n)
	}
}

// The init.lua check reads the file magnum writes, with REX_CONFIG naming
// it and no REX_* of this environment.
func TestDoctorChecksTheResumeRulesOfMagnumsOwnInitLua(t *testing.T) {
	d, f := doctorPanesFixture(t)
	paneRows(d)
	calls := f.CallsWithPrefix(d.Config.Rex.Binary, "config", "check")
	if len(calls) != 1 || calls[0].Env["REX_CONFIG"] != rexInitPath(d.Config) {
		t.Fatalf("config check calls %v, want one with REX_CONFIG=%s", calls, rexInitPath(d.Config))
	}
}

// On macOS a server older than Rex for Mac's own bundle warns: the CLI the
// app keeps up to date is newer than what magnum's server runs.
func TestDoctorWarnsOfAServerOlderThanRexForMac(t *testing.T) {
	d, f := doctorPanesFixture(t)
	doctorGOOS = "darwin"
	if c, ok := paneRows(d)["rex for mac"]; ok {
		t.Fatalf("rex for mac without the app = %+v, want no row", c)
	}
	bundle := filepath.Join(d.UserHome, rexterm.MacCLI)
	if err := os.MkdirAll(filepath.Dir(bundle), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.Rules = append([]execx.Rule{daemonRuleOK([]string{bundle, "version"}, strings.Replace(rexVersionText, "1.0.1", "1.0.2", 1))}, f.Rules...)
	c := paneRows(d)["rex for mac"]
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "1.0.2") || !strings.Contains(c.Fix, "`magnum panes restart rex --drain`") {
		t.Fatalf("rex for mac = %+v, want a warning naming the bundle's 1.0.2", c)
	}
	f.Rules = append([]execx.Rule{daemonRuleOK([]string{bundle, "version"}, rexVersionText)}, f.Rules...)
	if c := paneRows(d)["rex for mac"]; c.Status != doctorPass {
		t.Fatalf("rex for mac at the server's version = %+v, want a pass", c)
	}
	doctorGOOS = "linux" // Rex for Mac is macOS's alone: the same bundle elsewhere is no row
	if c, ok := paneRows(d)["rex for mac"]; ok {
		t.Fatalf("rex for mac off macOS = %+v, want no row", c)
	}
}

// Each herdr-core row fails on its own fault; none of them runs hc.
func TestDoctorHerdrCoreRowsNameEachFault(t *testing.T) {
	for _, c := range []struct {
		name   string
		hello  func() (hcterm.Hello, error)
		socket string
		row    string
		words  []string
		fix    string
	}{
		{"no core", func() (hcterm.Hello, error) { return hcterm.Hello{}, errors.New("hc hello: no core") }, "",
			"herdr-core core", []string{"no core of session magnum answers on " + testHCSocket}, "`magnum panes up herdr-core`"},
		{"another generation", func() (hcterm.Hello, error) {
			return hcterm.Hello{}, fmt.Errorf("hc hello: %w: generation 2", terminal.ErrUnsupported)
		}, "", "herdr-core core", []string{"another protocol generation"}, "hc update"},
		{"an old hc", func() (hcterm.Hello, error) { h := soundHello(); h.Version = "0.1.22"; return h, nil }, "",
			"herdr-core version", []string{"hc 0.1.22", "0.1.23 or later"}, "hc update"},
		{"a generation the hello let through", func() (hcterm.Hello, error) { h := soundHello(); h.Generation = 2; return h, nil }, "",
			"herdr-core version", []string{"protocol generation 2", "generation 1"}, "hc update"},
		{"no version", func() (hcterm.Hello, error) { h := soundHello(); h.Version = ""; return h, nil }, "",
			"herdr-core version", []string{"hc (unknown version)"}, "hc update"},
		{"a method missing", func() (hcterm.Hello, error) {
			h := soundHello()
			h.Methods = slices.DeleteFunc(slices.Clone(h.Methods), func(m string) bool { return m == "terminal.keys" })
			return h, nil
		}, "", "herdr-core methods", []string{"terminal.keys"}, "hc update"},
		{"no status feature", func() (hcterm.Hello, error) { h := soundHello(); h.Features = []string{"framed"}; return h, nil }, "",
			"herdr-core features", []string{"status"}, "hc update"},
		{"a socket too long", func() (hcterm.Hello, error) { return soundHello(), nil }, "/tmp/" + strings.Repeat("s", rexterm.SocketMax-len("/tmp/")+1),
			"herdr-core socket", []string{"104 bytes"}, "set [herdr_core] socket"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, f := doctorPanesFixture(t)
			daemonSys.HCHello = func(context.Context, string) (hcterm.Hello, error) { return c.hello() }
			if c.socket != "" {
				d.Config.HerdrCore.Socket = c.socket
			}
			got, ok := paneRows(d)[c.row]
			if !ok || got.Status != doctorFail || !strings.Contains(got.Fix, c.fix) {
				t.Fatalf("%s = %+v, want a failure with the fix %q", c.row, got, c.fix)
			}
			actContains(t, got.Detail, c.words...)
			if n := len(f.CallsWithPrefix("hc")) + len(f.CallsWithPrefix("/usr/bin/env")); n != 0 {
				t.Fatalf("doctor ran hc %d times", n)
			}
		})
	}
}

// Magnum's own panes read an agent's turn from its hook events, which
// Claude Code has from 2.1.295 and Codex from 0.163.0: an older CLI warns
// when a pane server of magnum's is checked, from the version the CLI row
// reads (no second run), and nothing is said on herdr alone.
func TestDoctorWarnsOfAgentCLIsTooOldForMagnumsOwnPanes(t *testing.T) {
	_, d, _, _ := doctorFixture(t) // claude 2.1.287, codex-cli 0.160.0
	m := doctorByName(doctorAgentChecks(context.Background(), d))
	for _, n := range []string{"claude version", "codex version"} {
		if c, ok := m[n]; ok {
			t.Fatalf("herdr alone: %s = %+v", n, c)
		}
	}
	d.PaneServers = []string{terminal.BackendRex}
	m = doctorByName(doctorAgentChecks(context.Background(), d))
	if c := m["claude version"]; c.Status != doctorWarn || !strings.Contains(c.Detail, "Claude Code 2.1.287") || !strings.Contains(c.Detail, "2.1.295") {
		t.Fatalf("claude version = %+v", c)
	}
	if c := m["codex version"]; c.Status != doctorWarn || !strings.Contains(c.Detail, "Codex 0.160.0") || !strings.Contains(c.Detail, "0.163.0") {
		t.Fatalf("codex version = %+v", c)
	}
	f := d.Run.(*execx.Fake)
	if n := len(f.CallsWithPrefix("claude", "--version")); n != 2 {
		t.Fatalf("claude --version ran %d times in two passes, want once each", n)
	}
	f.Rules = append([]execx.Rule{
		daemonRuleOK([]string{"claude", "--version"}, "2.1.336 (Claude Code)\n"),
		daemonRuleOK([]string{"codex", "--version"}, "codex-cli 0.163.0\n"),
	}, f.Rules...)
	m = doctorByName(doctorAgentChecks(context.Background(), d))
	for _, n := range []string{"claude version", "codex version"} {
		if c := m[n]; c.Status != doctorPass {
			t.Fatalf("%s = %+v, want a pass", n, c)
		}
	}
}

// Off herdr magnum's own panes have no other report of an agent's turn than
// its hooks: one that is not current fails there, and only warns on herdr.
func TestDoctorFailsMagnumsHooksWhenItsOwnPanesNeedThem(t *testing.T) {
	_, d, _, ag := doctorFixture(t)
	if c := doctorHookCheck(t, d, "claude hooks"); c.Status != doctorWarn {
		t.Fatalf("herdr alone, missing = %+v, want a warning", c)
	}
	d.PaneServers = []string{terminal.BackendHerdrCore}
	c := doctorHookCheck(t, d, "claude hooks")
	if c.Status != doctorFail || c.Fix != "magnum hooks install claude" || !strings.Contains(c.Detail, "herdr-core") {
		t.Fatalf("with herdr-core, missing = %+v, want a failure naming the server", c)
	}
	ag.codexHome = "" // a home doctor cannot find is not checked, wherever the panes are
	if c := doctorHookCheck(t, d, "codex hooks"); c.Status != doctorSkip {
		t.Fatalf("with herdr-core, an unknown Codex home = %+v, want a skip", c)
	}
}

// herdr's Codex session hook is herdr's own way to learn session ids: it is
// checked while herdr runs either daemon's panes, and not when neither does.
// The registry's session ids are checked everywhere (magnum's own hooks
// report them off herdr).
func TestDoctorChecksHerdrsSessionHookOnlyWhereHerdrRunsPanes(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	rows := func() map[string]doctorCheck {
		t.Helper()
		m := doctorByName(doctorSessionHooks(context.Background(), d))
		if _, ok := m["codex session ids"]; !ok {
			t.Fatalf("no codex session ids row: %+v", m)
		}
		return m
	}
	if _, ok := rows()["codex session hook"]; !ok {
		t.Fatal("herdr alone: no codex session hook row")
	}
	cfg := *d.Config
	cfg.Panes.Backend = "rex"
	d.Config = &cfg
	if c, ok := rows()["codex session hook"]; ok {
		t.Fatalf("every pane on rex: %+v", c)
	}
	cfg.Panes.Factory = "herdr"
	if _, ok := rows()["codex session hook"]; !ok {
		t.Fatal("the factory's panes in herdr: no codex session hook row")
	}
	cfg.Panes.Backend, cfg.Panes.Factory = "herdr", "rex"
	if _, ok := rows()["codex session hook"]; !ok {
		t.Fatal("the review panes in herdr: no codex session hook row")
	}
}

// Off herdr doctor still checks your herdr session (the S5 review): the
// toasts and the slot guards read it wherever magnum's panes are.
func TestDoctorChecksYourHerdrWhileThePanesAreOffHerdr(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	d.Herdr = nil
	d.Binding = terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: testRexSocket}
	d.Yours = &fakeDoctorHerdr{pingErr: doctorNoServer()}
	m := doctorByName(doctorHerdrChecks(context.Background(), d))
	if c, ok := m["your herdr"]; !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "no herdr server runs in your session") {
		t.Fatalf("your herdr = %+v (present %v), want the warning of your session", c, ok)
	}
	if c := m["panes"]; c.Status != doctorWarn || !strings.Contains(c.Fix, "magnum doctor --panes rex") {
		t.Fatalf("panes = %+v, want the flag that checks rex", c)
	}
	d.PaneServers = []string{terminal.BackendHerdrCore} // another server checked is not the panes' server
	if c := doctorByName(doctorHerdrChecks(context.Background(), d))["panes"]; c.Status != doctorWarn {
		t.Fatalf("panes with herdr-core checked = %+v, want the warning", c)
	}
	d.PaneServers = []string{terminal.BackendRex}
	if c := doctorByName(doctorHerdrChecks(context.Background(), d))["panes"]; c.Status != doctorPass {
		t.Fatalf("panes with rex checked = %+v, want a pass", c)
	}
}

// The factory's agents store records where its panes are; one that names
// another place than the config warns with S14's rule: the factory's next
// start moves them there (parks their sessions where they are, forgets
// their ids, records the config's place and restarts there), which
// `magnum factory install --drain` starts; a move that waits says why
// (holds.json). It never says the agents are left behind.
func TestDoctorWarnsWhenTheFactorysPanesAreRecordedElsewhere(t *testing.T) {
	d, _ := doctorPanesFixture(t)
	if _, ok := paneRows(d)["factory panes"]; ok {
		t.Fatal("a factory row with no record")
	}
	st := storetest.OpenFile(t, d.Layout.FactoryAgentsDB())
	rec, err := json.Marshal(config.HerdrPanes(herdr.Session{Name: "factory", Socket: "/run/herdr/factory.sock"}).Recorded())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), store.KVHerdrPanes, string(rec)); err != nil {
		t.Fatal(err)
	}
	d.Config.Panes.Backend = terminal.BackendRex
	c := paneRows(d)["factory panes"]
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "herdr session factory") || !strings.Contains(c.Detail, "Rex session factory") ||
		!strings.Contains(c.Detail, "its next start moves them") || strings.Contains(c.Detail, "behind") ||
		!strings.Contains(c.Fix, "magnum factory install --drain") {
		t.Fatalf("factory panes = %+v, want a warning naming both places and the move", c)
	}
	hold, err := json.Marshal([]factory.Hold{{Kind: factory.HoldPanes, Since: time.Now(),
		Reason: "moving the factory's panes to Rex session factory since Dec 6 10:00: nothing new starts; a park waits: PR-1: you are in its pane"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(d.Layout.FactoryHolds()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.Layout.FactoryHolds(), hold, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := paneRows(d)["factory panes"]; c.Status != doctorWarn || !strings.Contains(c.Detail, "the move waits: a park waits: PR-1: you are in its pane") {
		t.Fatalf("factory panes with a move that waits = %+v, want why it waits", c)
	}
	d.Config.Panes.Backend = terminal.BackendHerdr
	d.Config.Factory.HerdrSession = "factory"
	d.Config.Factory.HerdrSocket = "/run/herdr/factory.sock"
	if c := paneRows(d)["factory panes"]; c.Status != doctorPass {
		t.Fatalf("factory panes where the config puts them = %+v (config %s), want a pass", c, d.Config.FactoryPanes().Where())
	}
	d.PaneServers = nil // herdr alone: the pane server rows, this one too, are not shown
	if c, ok := paneRows(d)["factory panes"]; ok {
		t.Fatalf("herdr alone, factory panes = %+v, want no row", c)
	}
}
