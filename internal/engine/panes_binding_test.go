package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// Magnum's panes off herdr (S5; [panes] backend selects Rex or herdr-core
// since S11, and the App opens the binding its registry records): the engine drives
// the terminal bridge the App bound to its agents manager, and what only
// herdr has skips.

// An engine on a registry whose ids a Rex server numbered reads its agents
// through the App's bound bridge, knows the binding, and has no focus, no
// reveal, no window on the panes' session and no sidebar tokens; the pane
// jobs are wired over the bridge all the same.
func TestAnEngineOnARexBindingDrivesTheBridgeAndSkipsHerdrsOwnFeatures(t *testing.T) {
	rec := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/nonexistent/rex/server.sock", Scope: "session:1"}
	fake := terminaltest.NewFake(rec, terminal.Traits{Splits: true, StatusTimes: true})
	open := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		if b != rec {
			t.Errorf("the panes opened on %+v, want the recorded %+v", b, rec)
		}
		return fake, nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	e, a, _ := appEngineRecorded(t, raw, app.Options{Backends: open}, nil)
	if _, ok := e.d.Herdr.(*herdrshim.Shim); !ok || e.d.Herdr != a.Panes.Agents || a.Panes.Agents != a.Agents.Herdr() {
		t.Fatalf("the engine reads %T %v, want the App's bridge bound to its manager %v", e.d.Herdr, e.d.Herdr, a.Agents.Herdr())
	}
	if e.d.Binding != rec {
		t.Fatalf("the engine's binding = %+v, want the recorded %+v", e.d.Binding, rec)
	}
	if e.d.Focus != nil || e.d.Reveal != nil || e.d.OpenHerdr != nil || e.d.Sidebar != nil {
		t.Fatalf("herdr's own features off herdr: focus %t, reveal %t, open %t, sidebar %t",
			e.d.Focus != nil, e.d.Reveal != nil, e.d.OpenHerdr != nil, e.d.Sidebar != nil)
	}
	if e.d.Show == nil {
		t.Fatal("off herdr reveal_on_attention has no way to show a pane (Deps.Show)")
	}
	if e.d.Classifier == nil || e.d.Curator == nil || e.d.Critic == nil || e.d.Editor == nil || e.d.stagingAgents == nil {
		t.Fatal("the pane jobs are not wired over the bridge")
	}

	// What reaches for them skips without an error: a sidebar token, an
	// attention's reveal.
	ctx := context.Background()
	e.sidebar(ctx, "g1", map[string]string{"magnum": "reviewing"})
	if calls := fake.Calls(); len(calls) != 0 {
		t.Fatalf("the skipped features reached the backend: %+v", calls)
	}
}

// reveal_on_attention off herdr shows the attention's pane through the
// App's backend, by its pane id: focused there (Rex's focus) and Rex for Mac
// raised with `open -a`, once per attention as on herdr; a new attention
// shows it again, and a session with no pane recorded shows nothing. Only
// a pane it focused is logged as revealed.
func TestRevealOnAttentionOffHerdrFocusesThePaneAndRaisesTheApp(t *testing.T) {
	rec := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/nonexistent/rex/server.sock", Scope: "session:1"}
	fake := terminaltest.NewFake(rec, terminal.Traits{Splits: true})
	ctx := context.Background()
	_, p, err := fake.Open(ctx, terminal.GroupSpec{Label: "talkable#1", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"/usr/bin/open"}}, rexForMacRuns(func() bool { return true })}}
	e, _, _ := appEngineRecorded(t, raw, app.Options{Runner: run, Backends: func(*config.Config, terminal.Endpoint) (terminal.Backend, error) {
		return fake, nil
	}}, func(cfg *config.Config) { cfg.Terminal.RevealOnAttention = true })
	var logs bytes.Buffer
	e.log = slog.New(slog.NewTextHandler(&logs, nil))
	focused := func() []string {
		var out []string
		for _, c := range fake.Calls() {
			if c.Method == "Focus" {
				out = append(out, c.Target)
			}
		}
		return out
	}
	opens := func() []string {
		var out []string
		for _, c := range run.CallsWithPrefix("/usr/bin/open") {
			out = append(out, c.Name+" "+strings.Join(c.Args, " "))
		}
		return out
	}
	sess := &store.Session{AgentName: new("mg-talkable-1-codex-judge"), HerdrPaneID: new(p.ID)}
	e.revealAttention(ctx, 1, sess, "", "attention:1")
	e.revealAttention(ctx, 1, sess, "", "attention:1") // the same attention: no second steal
	if got := focused(); !slices.Equal(got, []string{p.ID}) {
		t.Fatalf("focused %q, want the pane once", got)
	}
	if got := opens(); !slices.Equal(got, []string{"/usr/bin/open -a Rex"}) {
		t.Fatalf("raised %q, want Rex for Mac once", got)
	}
	e.revealAttention(ctx, 1, sess, "", "attention:2")
	if got := focused(); len(got) != 2 {
		t.Fatalf("a new attention focused %q, want the pane again", got)
	}
	e.revealAttention(ctx, 1, &store.Session{AgentName: new("mg-talkable-1-codex-judge")}, "", "attention:3")
	if got := focused(); len(got) != 2 || len(opens()) != 2 {
		t.Fatalf("a session with no pane recorded: focused %q, raised %q", got, opens())
	}
	if n := strings.Count(logs.String(), "revealed a PR that needs attention"); n != 2 {
		t.Fatalf("%d reveals logged, want the 2 focused:\n%s", n, logs.String())
	}
	// A focus that fails raises nothing: the app's window in front, or one
	// `open -a` would launch, need not show magnum's panes. Nothing was
	// revealed, and the log says so.
	logs.Reset()
	fake.Fail("Focus", fmt.Errorf("rex do: no window: %w", terminal.ErrUnavailable))
	e.revealAttention(ctx, 1, sess, "", "attention:4")
	if got := focused(); len(got) != 3 || len(opens()) != 2 {
		t.Fatalf("a failed focus: focused %q, raised %q; want no raise", got, opens())
	}
	if strings.Contains(logs.String(), "revealed") || !strings.Contains(logs.String(), "reveal on attention: shown where it is, not focused") ||
		!strings.Contains(logs.String(), "rex do: no window") {
		t.Fatalf("a failed focus logged:\n%s", logs.String())
	}
	if typed := fake.Typed(p.ID); len(typed) != 0 {
		t.Fatalf("the reveal typed %q", typed)
	}
}

// rexForMacRuns is the runner's answer to lsappinfo's read of Rex for Mac's
// pid: a pid while runs says it runs, nothing otherwise.
func rexForMacRuns(runs func() bool) execx.Rule {
	return execx.Rule{Prefix: []string{"/usr/bin/lsappinfo", "info", "-only", "pid", "Rex"}, Fn: func(execx.Cmd) (execx.Result, error) {
		if runs() {
			return execx.Result{Stdout: []byte(`"pid"=4242` + "\n")}, nil
		}
		return execx.Result{}, nil
	}}
}

// The daemon's reveal_on_attention, which no one asked to show anything,
// raises Rex for Mac only when it already runs (lsappinfo, through the
// App's runner), never launches it: `open -a Rex` would start Rex for Mac
// on its own server, which shows nothing of magnum's until you add
// magnum's as a host. The pane is focused all the same.
func TestRevealOnAttentionRaisesRexForMacOnlyWhenItRuns(t *testing.T) {
	rec := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/nonexistent/rex/server.sock", Scope: "session:1"}
	fake := terminaltest.NewFake(rec, terminal.Traits{Splits: true})
	ctx := context.Background()
	_, p, err := fake.Open(ctx, terminal.GroupSpec{Label: "talkable#1", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	runs := false
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"/usr/bin/open"}}, rexForMacRuns(func() bool { return runs })}}
	e, _, _ := appEngineRecorded(t, raw, app.Options{Runner: run, Backends: func(*config.Config, terminal.Endpoint) (terminal.Backend, error) {
		return fake, nil
	}}, func(cfg *config.Config) { cfg.Terminal.RevealOnAttention = true })
	var logs bytes.Buffer
	e.log = slog.New(slog.NewTextHandler(&logs, nil))
	sess := &store.Session{AgentName: new("mg-talkable-1-codex-judge"), HerdrPaneID: new(p.ID)}

	e.revealAttention(ctx, 1, sess, "", "attention:1")
	if opens := run.CallsWithPrefix("/usr/bin/open"); len(opens) != 0 || len(run.CallsWithPrefix("/usr/bin/lsappinfo")) != 1 {
		t.Fatalf("Rex for Mac not running: opened %+v after %d reads of its pid; want none after one", opens, len(run.CallsWithPrefix("/usr/bin/lsappinfo")))
	}
	if n := len(fake.Calls()); n == 0 || !strings.Contains(logs.String(), "Rex not raised: ") {
		t.Fatalf("Rex for Mac not running: %d backend calls, logged:\n%s", n, logs.String())
	}
	runs = true
	e.revealAttention(ctx, 1, sess, "", "attention:2")
	if opens := run.CallsWithPrefix("/usr/bin/open"); len(opens) != 1 || strings.Join(opens[0].Args, " ") != "-a Rex" {
		t.Fatalf("Rex for Mac running: opened %+v, want it raised once", opens)
	}
}

// On herdr nothing moved: the engine reads the App's client, and focus,
// reveal and sidebar tokens are wired as before.
func TestAnEngineOnHerdrKeepsHerdrsOwnFeatures(t *testing.T) {
	e, a, _ := appEngine(t, &herdr.Session{Name: "reviews", Socket: "/nonexistent/reviews/herdr.sock"}, app.Options{}, nil)
	if a.Herdr == nil || e.d.Herdr != Herdr(a.Herdr) || a.Panes.Agents != agents.Herdr(a.Herdr) {
		t.Fatalf("the engine reads %v, want the App's herdr client %v", e.d.Herdr, a.Herdr)
	}
	if e.d.Focus == nil || e.d.Reveal == nil || e.d.OpenHerdr == nil || e.d.Sidebar == nil {
		t.Fatalf("herdr's own features on herdr: focus %t, reveal %t, open %t, sidebar %t",
			e.d.Focus != nil, e.d.Reveal != nil, e.d.OpenHerdr != nil, e.d.Sidebar != nil)
	}
	if e.d.Show != nil {
		t.Fatal("on herdr reveal_on_attention shows a pane through the backend seam, not herdr's focus and reveal")
	}
	want := terminal.Endpoint{Name: "reviews", Socket: "/nonexistent/reviews/herdr.sock"}
	if !e.d.Binding.Same(want) || e.d.Binding.Name != want.Name {
		t.Fatalf("the engine's binding = %+v, want %+v", e.d.Binding, want)
	}
}

// Off macOS no herdr client opens on a screen (reveal.Reveal runs nothing
// there), so the engine wires no opener of its panes' session: a server
// that is down gives only the panes' hold, which names the cure, and no
// warning every 30 minutes that names a command for the Mac. The reveal on
// attention does nothing and logs nothing there, even when it is on.
func TestAnEngineOffMacOSOpensNoHerdrClientAndRevealsNothingOnAttention(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	e, _, _ := appEngine(t, &herdr.Session{Name: "reviews", Socket: "/nonexistent/reviews/herdr.sock"}, app.Options{},
		func(cfg *config.Config) { cfg.Terminal.RevealOnAttention = true })
	if e.d.OpenHerdr != nil {
		t.Fatal("off macOS the engine opens a herdr client of its panes' session")
	}
	var called []string
	e.d.Focus = func(context.Context, string) error { called = append(called, "focus"); return nil }
	e.d.Reveal = func(context.Context) error { called = append(called, "reveal"); return nil }
	e.d.Show = func(context.Context, string) (app.Shown, error) {
		called = append(called, "show")
		return app.Shown{}, nil
	}
	var logs bytes.Buffer
	e.log = slog.New(slog.NewTextHandler(&logs, nil))
	sess := &store.Session{AgentName: new("mg-talkable-1-codex-judge"), HerdrPaneID: new("w1:p1")}
	e.revealAttention(context.Background(), 1, sess, "", "attention:1")
	if len(called) != 0 || logs.Len() != 0 {
		t.Fatalf("off macOS the reveal on attention called %v and logged %q", called, logs.String())
	}
}

// A pane job's snapshots, keys and closes go through its own manager's
// names off herdr (paneAgent.bindNames, at its setup): the bridge the daemon
// hands it names no agent, so the job and its observer read its agent
// through the view its scratch manager bound. A herdr client, which names
// its agents itself, stays.
func TestAPaneJobReadsItsAgentsThroughItsManagersNamesOffHerdr(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	fake := terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/nonexistent/rex.sock"},
		terminal.Traits{Splits: true, StatusTimes: true})
	raw := herdrshim.New(fake, herdrshim.Options{})
	c := &paneAgent{d: paneDeps{Config: h.cfg, Layout: h.layout, Logger: h.d.Logger, Now: h.clock.Now, OpenScratch: openScratch,
		Herdr: raw, Keys: raw.AgentSendKeys, CloseWorkspace: raw.WorkspaceClose,
		Agents: func(st *store.Store, _ *config.Config, _ paths.Layout, refusals agents.WorkReader) paneAgents {
			return agents.New(agents.Deps{Herdr: raw, Store: st, Refusals: agents.RegistryReader(st)})
		}}, spec: retroPane, dir: t.TempDir(), id: "r1"}
	if err := c.setup(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.st.Close() })
	mgr, st := c.mgr.(*agents.Manager), c.st
	if c.d.Herdr != Herdr(mgr.Herdr()) || c.d.Herdr == Herdr(raw) || c.obs.d.Herdr != c.d.Herdr {
		t.Fatalf("the job reads %p and its observer %p, want its manager's view %p (the daemon's bridge is %p)",
			c.d.Herdr, c.obs.d.Herdr, mgr.Herdr(), raw)
	}

	// The scratch registry's agent is listed and keyed by its name.
	_, root, err := fake.Open(ctx, terminal.GroupSpec{Label: "learn retro"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetForeground(root.ID, terminal.Proc{PID: 9, Name: "claude", Argv: []string{"claude"}})
	const name = "mg-learn-claude-retro"
	if _, err := st.CreateSession(ctx, store.Session{PRID: c.pr.ID, Role: config.LearnRoleName, AgentName: new(name),
		HerdrWorkspaceID: new(root.Group), HerdrPaneID: new(root.ID), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	snap, err := c.d.Herdr.Snapshot(ctx)
	if a, ok := snap.AgentByName(name); err != nil || !ok || a.PaneID != root.ID {
		t.Fatalf("the job's snapshot = %+v, %v; want its agent by its name in %s", snap.Agents, err, root.ID)
	}
	if err := c.d.Keys(ctx, name, "esc"); err != nil {
		t.Fatalf("the job's keys to its agent: %v", err)
	}
	if typed := fake.Typed(root.ID); !slices.Contains(typed, "key:esc") {
		t.Fatalf("the agent's pane got %q, want esc", typed)
	}

	// On herdr the job keeps the client it was given.
	hd := newEvalHerdr()
	keys := func(context.Context, string, ...string) error { return nil }
	j := &paneAgent{d: paneDeps{Herdr: hd, Keys: keys}, mgr: agents.New(agents.Deps{Herdr: hd, Store: st, Refusals: agents.RegistryReader(st)})}
	j.bindNames()
	if j.d.Herdr != Herdr(hd) || j.d.CloseWorkspace != nil {
		t.Fatalf("on herdr the job reads %v (close %t), want the client it was given", j.d.Herdr, j.d.CloseWorkspace != nil)
	}
}

// A move of magnum's panes is due when the binding the registry records and
// where the config puts the review panes differ as bindings
// (terminal.Endpoint.Same): on herdr a socket is a server, so a renamed
// session on one socket is no move; on herdr-core one core holds both
// daemons' spaces, so two spaces on one socket are; on Rex the recorded
// session's id, which the config cannot know, does not make one.
func TestAMoveIsDueBetweenBindingsNotSockets(t *testing.T) {
	storetest.Parallel(t)
	const core = "/run/hc/magnum/magnum.sock"
	hc := func(c *config.Config) {
		c.Panes.Backend, c.HerdrCore.Socket, c.HerdrCore.ReviewSpace = terminal.BackendHerdrCore, core, "reviews"
	}
	rex := func(name string) func(c *config.Config) {
		return func(c *config.Config) {
			c.Panes.Backend, c.Rex.Socket, c.Rex.ReviewSession = terminal.BackendRex, "/run/rex/server.sock", name
		}
	}
	for _, tc := range []struct {
		name    string
		binding terminal.Endpoint
		config  func(*config.Config)
		due     bool
	}{
		{"herdr, a renamed session on one socket", terminal.Endpoint{Name: "default", Socket: yourPanes.Socket},
			func(c *config.Config) { c.Terminal.Session = "work" }, false},
		{"herdr, another session's socket", yourPanes,
			func(c *config.Config) {
				c.Herdr.ReviewSession, c.Herdr.ReviewSocket = reviewsPanes.Name, reviewsPanes.Socket
			}, true},
		{"herdr-core, the factory's space of one core", terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "factory", Socket: core}, hc, true},
		{"herdr-core, the review space", terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: core, Instance: "core-1"}, hc, false},
		{"rex, the recorded session by its id", terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/run/rex/server.sock",
			Scope: "session:7"}, rex("reviews"), false},
		{"rex, another session of one server", terminal.Endpoint{Backend: terminal.BackendRex, Name: "factory", Socket: "/run/rex/server.sock"},
			rex("reviews"), true},
		{"herdr to rex on the same path", terminal.Endpoint{Name: "default", Socket: "/run/rex/server.sock"}, rex("default"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withPanesInYours, func(h *harness) {
				h.d.Binding = tc.binding
				tc.config(h.cfg)
			})
			from, to, due := h.e.panesMoveDue()
			if due != tc.due {
				t.Fatalf("a move from %+v to %+v due = %t, want %t", from, to, due, tc.due)
			}
		})
	}
}

// Your session is yours however its socket is spelled: the binding compares
// cleaned paths, so a registry recorded at your socket, with the config's
// path spelled otherwise, gets no opener of a session of its own.
func TestYourSessionSpelledOtherwiseIsNeverOpened(t *testing.T) {
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"/bin/sh"}}}}
	e, a, _ := appEngine(t, &herdr.Session{Name: "default", Socket: "/nonexistent/yours/herdr.sock"}, app.Options{Runner: run},
		func(c *config.Config) {
			openWiring(run, "")(c)
			c.Herdr.Socket = "/nonexistent/yours/./herdr.sock"
		})
	if e.d.OpenHerdr != nil || a.Yours != nil {
		t.Fatalf("panes in your session spelled otherwise: opener %t, a second client of yours %v", e.d.OpenHerdr != nil, a.Yours)
	}
}
