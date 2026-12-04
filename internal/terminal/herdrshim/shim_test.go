package herdrshim_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// recorder is the fake, with the specs Open, Split and Read were given (the
// fake's calls show no env or focus).
type recorder struct {
	*terminaltest.Fake
	groups []terminal.GroupSpec
	splits []terminal.PaneSpec
	reads  []terminal.ReadSpec
}

func (b *recorder) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	b.groups = append(b.groups, g)
	return b.Fake.Open(ctx, g)
}

func (b *recorder) Split(ctx context.Context, anchor string, p terminal.PaneSpec) (terminal.Pane, error) {
	b.splits = append(b.splits, p)
	return b.Fake.Split(ctx, anchor, p)
}

func (b *recorder) Read(ctx context.Context, pane string, r terminal.ReadSpec) (terminal.Screen, error) {
	b.reads = append(b.reads, r)
	return b.Fake.Read(ctx, pane, r)
}

// Each of agents.Herdr's pane methods is the one backend call of its
// meaning, with the caller's arguments in the contract's words: a
// workspace is a group whose one tab is itself and whose root pane is a
// fresh shell, herdr's right and down are Right and Below, its read source
// and format the contract's, its process info the backend's; PaneGet is
// the Get alone where the Get shows the pane's foreground (the fake's), as
// TestTheShimAsksProcessOnlyOfAPaneWhoseForegroundTheListDoesNotShow holds
// for one that does not. What the contract cannot say (a split left,
// herdr's detection read) is refused before any call.
func TestEachPaneMethodIsItsBackendCall(t *testing.T) {
	r := newRig(t)
	b := &recorder{Fake: r.fake}
	s := herdrshim.New(b, herdrshim.Options{Programs: programs, Clock: r.clock})
	ctx := r.ctx
	since := func(do func() error) []string {
		t.Helper()
		n := len(r.fake.Calls())
		if err := do(); err != nil {
			t.Fatal(err)
		}
		return methods(r.callsSince(n))
	}
	want := func(got []string, calls ...string) {
		t.Helper()
		if !slices.Equal(got, calls) {
			t.Fatalf("backend calls %v, want %v", got, calls)
		}
	}
	env := map[string]string{"MAGNUM_PR_URL": "https://github.com/talkable/talkable/pull/1"}

	var created herdr.WorkspaceCreated
	want(since(func() (err error) {
		created, err = s.WorkspaceCreate(ctx, herdr.WorkspaceCreateOptions{Cwd: "/w/r1", Label: "talkable#1", Env: env, Focus: true})
		return err
	}), "Open")
	if g := b.groups[0]; g.Label != "talkable#1" || g.Cwd != "/w/r1" || !maps.Equal(g.Env, env) || !g.Focus {
		t.Fatalf("Open got %+v", g)
	}
	root := created.RootPane
	if created.Workspace.ID != "g1" || created.Workspace.Label != "talkable#1" || created.Tab.ID != "g1" || created.Tab.WorkspaceID != "g1" ||
		root.ID != "p1" || root.WorkspaceID != "g1" || root.TabID != "g1" || root.Cwd != "/w/r1" || root.Agent != "" || root.AgentStatus != herdr.StatusUnknown {
		t.Fatalf("WorkspaceCreate = %+v", created)
	}

	for _, c := range []struct {
		dir   string
		place terminal.Place
	}{{herdr.SplitRight, terminal.Right}, {herdr.SplitDown, terminal.Below}} {
		var p herdr.Pane
		want(since(func() (err error) {
			p, err = s.PaneSplit(ctx, root.ID, herdr.SplitOptions{Direction: c.dir, Cwd: "/w/r1", Env: env})
			return err
		}), "Split")
		if sp := b.splits[len(b.splits)-1]; sp.Place != c.place || sp.Cwd != "/w/r1" || !maps.Equal(sp.Env, env) || sp.Focus {
			t.Fatalf("PaneSplit %s: Split got %+v, want %s", c.dir, sp, c.place)
		}
		if p.WorkspaceID != "g1" || p.TabID != "g1" || p.AgentStatus != herdr.StatusUnknown {
			t.Fatalf("PaneSplit %s = %+v", c.dir, p)
		}
	}
	n := len(r.fake.Calls())
	if _, err := s.PaneSplit(ctx, root.ID, herdr.SplitOptions{Direction: "left"}); !herdr.IsCode(err, herdr.CodeInvalidRequest) || len(r.fake.Calls()) != n {
		t.Fatalf("a split left: %v, want invalid_request before any call", err)
	}

	want(since(func() error { return s.PaneRename(ctx, "p2", "PR #1 claude-review") }), "Label")
	want(since(func() error { return s.PaneRun(ctx, "p2", "echo hi") }), "Run")
	want(since(func() error { return s.PaneSendKeys(ctx, "p2", "ctrl+u", "enter") }), "Keys")
	if got := r.fake.Typed("p2"); !slices.Equal(got, []string{"run:echo hi", "key:ctrl+u", "key:enter"}) {
		t.Fatalf("typed %q", got)
	}

	r.fake.Print("p2", "one\ntwo")
	for _, c := range []struct {
		o    herdr.ReadOptions
		spec terminal.ReadSpec
	}{
		{herdr.ReadOptions{}, terminal.ReadSpec{Source: terminal.RecentUnwrapped}},
		{herdr.ReadOptions{Source: herdr.SourceRecent, Lines: 80}, terminal.ReadSpec{Source: terminal.Recent, Lines: 80}},
		{herdr.ReadOptions{Source: herdr.SourceVisible, Format: herdr.FormatANSI}, terminal.ReadSpec{Source: terminal.Visible, ANSI: true}},
	} {
		var res herdr.ReadResult
		want(since(func() (err error) { res, err = s.PaneRead(ctx, "p2", c.o); return err }), "Read")
		if got := b.reads[len(b.reads)-1]; got != c.spec || res.Text != "one\ntwo" || res.PaneID != "p2" || res.Source != string(c.spec.Source) {
			t.Fatalf("PaneRead(%+v): Read got %+v and gave %+v; want %+v", c.o, got, res, c.spec)
		}
	}
	for _, o := range []herdr.ReadOptions{{Source: herdr.SourceDetection}, {Format: "html"}} {
		n := len(r.fake.Calls())
		if _, err := s.PaneRead(ctx, "p2", o); !herdr.IsCode(err, herdr.CodeInvalidRequest) || len(r.fake.Calls()) != n {
			t.Fatalf("PaneRead(%+v): %v, want invalid_request before any call", o, err)
		}
	}

	r.fake.SetForeground("p2", terminal.Proc{PID: 3101, Name: "codex", Argv: []string{"codex", "review", "--base", "master"}, Cwd: "/w/r1"})
	var pi herdr.ProcessInfo
	want(since(func() (err error) { pi, err = s.PaneProcessInfo(ctx, "p2"); return err }), "Process")
	if pi.PaneID != "p2" || pi.ShellPID == 0 || pi.ForegroundPGID != 3101 || pi.TTY == "" || len(pi.Foreground) != 1 ||
		pi.Foreground[0].Argv0 != "codex" || pi.Foreground[0].Cmdline != "codex review --base master" || pi.Foreground[0].Cwd != "/w/r1" {
		t.Fatalf("PaneProcessInfo = %+v", pi)
	}
	var got herdr.Pane
	want(since(func() (err error) { got, err = s.PaneGet(ctx, "p2"); return err }), "Get")
	if got.ID != "p2" || got.Label != "PR #1 claude-review" || got.Agent != "codex" {
		t.Fatalf("PaneGet = %+v", got)
	}
	want(since(func() error { return s.PaneClose(ctx, "p3") }), "ClosePane")
	want(since(func() error { return s.WorkspaceClose(ctx, "g1") }), "CloseGroup")
	if v, _ := r.fake.List(ctx); len(v.Groups) != 0 || len(v.Panes) != 0 {
		t.Fatalf("after WorkspaceClose: %+v", v)
	}
}

// The agent calls are not built yet: each is herdr's unknown_method, the
// answer of a server without the method, and calls no backend method (no
// prompt is typed, no key pressed).
func TestTheAgentCallsAreHerdrsUnknownMethod(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	n := len(r.fake.Calls())
	_, start := r.shim.AgentStart(r.ctx, herdr.AgentStartOptions{Name: "mg-a", Kind: "claude", PaneID: p[0]})
	_, prompt := r.shim.AgentPrompt(r.ctx, "mg-a", "review", &herdr.PromptWait{Until: []herdr.Status{herdr.StatusWorking}})
	_, read := r.shim.AgentRead(r.ctx, "mg-a", herdr.ReadOptions{})
	for name, err := range map[string]error{
		"AgentStart": start, "AgentPrompt": prompt, "AgentRead": read,
		"AgentRename": r.shim.AgentRename(r.ctx, "mg-a", "mg-b"), "AgentSendKeys": r.shim.AgentSendKeys(r.ctx, "mg-a", "esc"),
	} {
		if !herdr.IsCode(err, herdr.CodeUnknownMethod) || herdr.IsTimeout(err) {
			t.Errorf("%s = %v, want unknown_method", name, err)
		}
	}
	if calls := r.callsSince(n); len(calls) != 0 {
		t.Fatalf("the agent calls made backend calls %+v", calls)
	}
}

// The shim is a herdr.View, so a slot guard reads it through GuardView. A
// side that runs no server holds the guard off: its programs may outlive
// their server (herdr-core's holder) or come back with it (Rex's resume),
// and the shim has no saved state to read them from (Saved fails), so no
// server is never no panes. A side that may be up and does not answer
// holds it off too. With every side up the guard reads them all.
func TestTheShimIsAGuardsView(t *testing.T) {
	own, yours := newRig(t), newRig(t)
	_, p := own.open("talkable-1", 1)
	own.runs(p[0], "claude", 2001, terminal.StatusWorking)
	yours.open("mine", 1)
	g := herdr.GuardView{Own: own.shim, Yours: yours.shim}
	snap, err := g.Snapshot(own.ctx)
	if err != nil || len(snap.Panes) != 2 || len(snap.Agents) != 1 || snap.Agents[0].Agent != "claude" {
		t.Fatalf("GuardView with both servers up = %+v, %v; want both panes and the own agent", snap, err)
	}
	if pi, err := g.ProcessInfo(own.ctx, p[0]); err != nil || pi.ForegroundPGID != 2001 {
		t.Fatalf("GuardView.ProcessInfo = %+v, %v", pi, err)
	}
	if _, err := yours.shim.Saved(); err == nil {
		t.Fatal("the shim's Saved = nil error, want an error: it keeps no saved state that holds a guard")
	}
	yours.fake.Stop()
	if snap, err := g.Snapshot(own.ctx); err == nil || !strings.Contains(err.Error(), "your herdr session, which runs no server") {
		t.Fatalf("GuardView with your server stopped = %+v, %v; want an error: its programs may still run", snap, err)
	}
	yours.fake.Restart()
	yours.fake.Fail("List", fmt.Errorf("hc: %w: the holder answers nothing", terminal.ErrUnavailable))
	if _, err := g.Snapshot(own.ctx); err == nil || !strings.Contains(err.Error(), "your herdr session") {
		t.Fatalf("GuardView with your server unreachable = %v, want an error: the guard holds off", err)
	}
}

// The poll interval and the clock are the shim's options: a wait polls at
// Options.Poll, on Options.Clock.
func TestThePollIntervalIsAnOption(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "codex", 4001, terminal.StatusWorking)
	s := herdrshim.New(r.fake, herdrshim.Options{Poll: time.Second, Clock: r.clock})
	if _, err := s.WaitIdleShell(r.ctx, p[0], 3*time.Second); !herdr.IsTimeout(err) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if got := r.clock.sleeps(); !slices.Equal(got, slices.Repeat([]time.Duration{time.Second}, 3)) {
		t.Fatalf("slept %v, want three of 1s", got)
	}
}
