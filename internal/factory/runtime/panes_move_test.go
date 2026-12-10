package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// resumedOnce reports whether starts hold exactly one start that resumes
// conversation sid.
func resumedOnce(starts []herdr.AgentStartOptions, sid string) bool {
	n := 0
	for _, s := range starts {
		if strings.Contains(strings.Join(s.Args, " "), "--resume "+sid) {
			n++
		}
	}
	return n == 1
}

// idsLeft are the agents store's rows that still record a herdr id.
func (g *rig) idsLeft() []int64 {
	g.t.Helper()
	ids, err := g.st.PRsWithHerdrIDs(g.ctx)
	if err != nil {
		g.t.Fatal(err)
	}
	return ids
}

// A move of the factory's panes parks, in the panes the runtime drives (the
// old destination), the sessions of every row that records an id there: a
// task's role, its liaison and a fixer. Their ids are forgotten, and the
// runtime the next daemon builds on the new panes resumes each conversation
// there once, when its stage, a talk or the fix lane needs it: no agent
// starts on the old panes, and none starts twice.
func TestAMoveParksEveryRowAndTheNewPanesResumeEachConversationOnce(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	g.idleAfterATurn("fx-repro", "sid-repro")
	g.talk()
	g.h.setSession(g.liaisonAgent(), "sid-liaison")
	g.endLiaisonTurn()
	g.startFixerTurn(5, 7)
	g.endFixerTurn(5, "sid-fixer")
	g.clock.Add(g.cfg.Factory.HumanCooldown.Duration + time.Minute)
	old := g.h
	oldStarts := len(old.startCalls())

	held, err := g.r.ParkForMove(g.ctx)
	if err != nil || held != "" {
		t.Fatalf("ParkForMove = %q, %v; want every row parked", held, err)
	}
	old.mu.Lock()
	ws, live := len(old.workspaces), len(old.agents)
	old.mu.Unlock()
	if ws != 0 || live != 0 {
		t.Fatalf("the old panes keep %d workspaces and %d agents, want none", ws, live)
	}
	for _, pr := range []store.PR{g.owner(), g.liaisonRowOf(), g.fixRowOf(5)} {
		ss, err := g.st.SessionsByPR(g.ctx, pr.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range ss {
			if s.State != store.SessionParked && s.State != store.SessionClosed {
				t.Fatalf("%s's %s session is %s after the move's park, want it parked", pr.NodeID, s.Role, s.State)
			}
		}
	}
	n, err := g.r.ForgetPanes(g.ctx)
	if err != nil || n == 0 {
		t.Fatalf("ForgetPanes = %d, %v; want the parked sessions' ids forgotten", n, err)
	}
	if left := g.idsLeft(); len(left) != 0 {
		t.Fatalf("rows %v still record ids of the old panes", left)
	}

	// The next daemon, on the new panes.
	g.h = newFakeHerdr()
	g.binding = terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "factory", Socket: "/run/hc/magnum.sock"}
	g.restart()
	g.send("fx-repro", "go on")
	g.send("fx-repro", "and on") // live now: no second start
	if _, err := g.r.Talk(g.ctx, g.task, talkPrompt, ""); err != nil {
		t.Fatalf("Talk on the new panes: %v", err)
	}
	if _, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, nil, g.fixerRole("fixer-app"))); err != nil {
		t.Fatalf("ResumeFixer on the new panes: %v", err)
	}
	starts := g.h.startCalls()
	for _, sid := range []string{"sid-repro", "sid-liaison", "sid-fixer"} {
		if !resumedOnce(starts, sid) {
			t.Errorf("starts on the new panes %+v, want %s resumed once", starts, sid)
		}
	}
	if len(starts) != 3 {
		t.Errorf("%d starts on the new panes, want the three conversations resumed and nothing else", len(starts))
	}
	if n := len(old.startCalls()); n != oldStarts {
		t.Fatalf("%d agents started on the old panes after the move", n-oldStarts)
	}
}

// fixRowOf is the owner row of PR work id.
func (g *rig) fixRowOf(id int64) store.PR {
	g.t.Helper()
	pr, err := fixRowIn(g.ctx, g.st, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return pr
}

// The move parks no session you are in, and none whose agent is at work: it
// says whose and why, parks nothing of that row, and the rows it could park
// are parked all the same; a talk at work keeps its liaison too. The next
// try, once you left and the turn ended, parks the rest.
func TestAMoveWaitsForYouInAPaneAndForAnAgentAtWork(t *testing.T) {
	g := newRig(t)
	g.idleAfterATurn("fx-repro", "sid-repro")
	g.talk()
	g.endLiaisonTurn()
	g.clock.Add(2 * time.Minute)
	g.h.focus(g.liaisonAgent()) // you in the liaison's pane
	g.h.setStatus(g.liaisonAgent(), herdr.StatusWorking)
	g.observe()
	g.h.setStatus(g.liaisonAgent(), herdr.StatusIdle)

	held, err := g.r.ParkForMove(g.ctx)
	if err != nil || !strings.Contains(held, "PR-12345's liaison: you are in its pane") {
		t.Fatalf("ParkForMove = %q, %v; want it held on you in the liaison's pane", held, err)
	}
	if !g.liaisonLive() {
		t.Fatal("the move parked the liaison you are in")
	}
	if s, err := g.st.SessionsByPR(g.ctx, g.owner().ID); err != nil || slices.ContainsFunc(s, func(s store.Session) bool {
		return s.State == store.SessionLive
	}) {
		t.Fatalf("the task's sessions %+v (%v), want them parked beside the liaison you are in", s, err)
	}
	if len(g.idsLeft()) == 0 {
		t.Fatal("no row records an id while the liaison is live")
	}

	g.h.focus("")
	g.h.setStatus(g.liaisonAgent(), herdr.StatusWorking) // its agent at work
	g.clock.Add(g.cfg.Factory.HumanCooldown.Duration + time.Minute)
	held, err = g.r.ParkForMove(g.ctx)
	if err != nil || !strings.Contains(held, "PR-12345's liaison: ") || !strings.Contains(held, "working") {
		t.Fatalf("ParkForMove = %q, %v; want it held on the liaison at work", held, err)
	}

	g.h.setStatus(g.liaisonAgent(), herdr.StatusIdle)
	tl := g.r.talkLock(g.task.ID)
	tl.Lock() // a talk at work on it
	held, err = g.r.ParkForMove(g.ctx)
	tl.Unlock()
	if err != nil || held != "PR-12345's liaison: a talk is at work in its pane" {
		t.Fatalf("ParkForMove = %q, %v; want it held on the talk", held, err)
	}

	if held, err = g.r.ParkForMove(g.ctx); err != nil || held != "" {
		t.Fatalf("ParkForMove = %q, %v; want the rest parked", held, err)
	}
}

// The move parks nothing while the old panes' server does not run (herdr
// restores their agents when it starts, and the move parks them then): the
// error says so, as herdr.NoServer, and no row is touched. With no id
// recorded there is nothing to park, and the panes are never asked.
func TestAMoveParksNothingWhileTheOldServerIsDown(t *testing.T) {
	g := newRig(t)
	g.h.mu.Lock()
	g.h.snapErr = fmt.Errorf("herdr session.snapshot: %w: %w", herdr.ErrUnavailable, syscall.ENOENT)
	g.h.mu.Unlock()
	if held, err := g.r.ParkForMove(g.ctx); err != nil || held != "" {
		t.Fatalf("ParkForMove with no id recorded = %q, %v; want nothing to park and no question to the panes", held, err)
	}

	g.h.mu.Lock()
	g.h.snapErr = nil
	g.h.mu.Unlock()
	g.idleAfterATurn("fx-repro", "sid-repro")
	g.h.mu.Lock()
	g.h.snapErr = fmt.Errorf("herdr session.snapshot: %w: %w", herdr.ErrUnavailable, syscall.ENOENT)
	g.h.mu.Unlock()
	held, err := g.r.ParkForMove(g.ctx)
	if !herdr.NoServer(err) || held != "" {
		t.Fatalf("ParkForMove with the old server down = %q, %v; want its NoServer", held, err)
	}
	if s := g.session("fx-repro"); s.State != store.SessionLive {
		t.Fatalf("the repro's session is %s, want it untouched", s.State)
	}

	// The server stops while the move parks: its NoServer, which says to
	// start it, never a row held as if you were in its pane.
	g.h.mu.Lock()
	g.h.snapErr = nil
	g.h.closeErr = fmt.Errorf("herdr workspace.close: %w: %w", herdr.ErrUnavailable, syscall.ENOENT)
	g.h.mu.Unlock()
	held, err = g.r.ParkForMove(g.ctx)
	if !herdr.NoServer(err) || held != "" {
		t.Fatalf("ParkForMove with the server gone mid-park = %q, %v; want its NoServer, never a held row", held, err)
	}
}

// Off herdr the move parks through the bridge in the factory's own
// destination alone: it closes the groups its rows record there and asks
// nothing of the review panes that share the server (one herdr-core core
// session holds both daemons' spaces, D5); the runtime's panes offer no
// server stop, so nothing of the factory's can stop or restart that shared
// server.
func TestAMoveOffHerdrClosesOnlyTheFactorysGroups(t *testing.T) {
	storetest.Parallel(t)
	ctx := context.Background()
	sock := "/nonexistent/hc/magnum.sock"
	own := terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "factory", Socket: sock},
		terminal.Traits{Splits: true, StatusTimes: true})
	review := terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: sock},
		terminal.Traits{Splits: true, StatusTimes: true})
	if _, _, err := review.Open(ctx, terminal.GroupSpec{Label: "PR #7"}); err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "agents.db"))
	r, err := New(Deps{Config: config.Defaults(), Herdr: herdrshim.New(own, herdrshim.Options{}), Store: st,
		Registry: registrytest.Open(t), Runner: &execx.Fake{}, Binding: own.Endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.d.Herdr.(serverStopper); ok {
		t.Fatal("the runtime's panes off herdr offer a server stop")
	}
	g, root, err := own.Open(ctx, terminal.GroupSpec{Label: "PR-1 a1"})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "factory:talkable/talkable", Owner: ownerRepo, Name: "talkable", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: ownerNodePrefix + "1", Number: 1, URL: "factory://1",
		HeadSHA: "a1", InitialState: store.PRClaiming, Identity: Tag})
	if err != nil {
		t.Fatal(err)
	}
	// Its agent idles in its pane, and quits on the park's keys.
	own.SetForeground(root.ID, terminal.Proc{PID: 9, Name: "claude", Argv: []string{"claude"}})
	own.SetStatus(root.ID, "claude", terminal.StatusIdle)
	own.OnInput(func(pane string, typed []string) {
		if pane == root.ID && slices.ContainsFunc(typed, func(k string) bool { return strings.HasPrefix(k, "key:") }) {
			own.SetForeground(pane)
		}
	})
	if _, err := st.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "fx-repro", AgentName: new("mf-pr-1-claude-fx-repro"),
		HerdrWorkspaceID: new(g.ID), HerdrPaneID: new(root.ID), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}

	held, err := r.ParkForMove(ctx)
	if err != nil || held != "" {
		t.Fatalf("ParkForMove = %q, %v; want the row's pane closed", held, err)
	}
	if v, err := own.List(ctx); err != nil || len(v.Groups) != 0 {
		t.Fatalf("the factory's space keeps %+v (%v), want its group closed", v.Groups, err)
	}
	if v, err := review.List(ctx); err != nil || len(v.Groups) != 1 {
		t.Fatalf("the review space holds %+v (%v), want its group kept", v.Groups, err)
	}
	for _, c := range review.Calls() {
		if c.Method != "List" && c.Method != "Open" {
			t.Fatalf("the factory's move called %s on the review space", c.Method)
		}
	}
	if _, err := r.ForgetPanes(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.PRsWithHerdrIDs(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("rows %v (%v) still record ids of the old space", ids, err)
	}
}

// restoreUnnamed is a server that started again and restored the agent
// named name with its conversation in a new pane of a new workspace, under
// new ids and without magnum's name (as herdr restores one): it returns
// the new pane.
func (f *fakeHerdr) restoreUnnamed(name string) string {
	pane := f.moveAgent(name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if i, ok := f.agentLocked(pane); ok {
		f.agents[i].Name = f.agents[i].Agent
	}
	return pane
}

// splitYours opens a pane of yours beside pane, in its workspace, running
// cmd, and returns its id.
func (f *fakeHerdr) splitYours(pane, cmd string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ws := ""
	for _, p := range f.panes {
		if p.ID == pane {
			ws = p.WorkspaceID
		}
	}
	p := f.newPaneLocked(ws, "/tmp")
	if f.procs == nil {
		f.procs = map[string]herdr.ProcessInfo{}
	}
	f.procs[p.ID] = herdr.ProcessInfo{PaneID: p.ID, ShellPID: 10, ForegroundPGID: 20,
		Foreground: []herdr.Process{{PID: 20, Name: strings.Fields(cmd)[0], Argv: strings.Fields(cmd), Cmdline: cmd}}}
	return p.ID
}

// A move's park first binds each row's sessions again to the panes that
// hold their conversations (Recover): a server that started again since
// restored the agent in a new pane, under new ids and without magnum's
// name, and a park by the recorded ids alone would leave it running in the
// old place while the new one resumes its conversation, one conversation in
// two panes. It then closes the row's retired panes: the restored pane, an
// idle shell once parked, in a workspace a pane of yours keeps open; your
// pane stays.
func TestAMoveParksAnAgentTheOldServerRestoredUnnamedAndClosesItsRetiredPane(t *testing.T) {
	g := newRig(t)
	g.idleAfterATurn("fx-repro", "sid-repro")
	pane := g.h.restoreUnnamed(g.agent("fx-repro"))
	yours := g.h.splitYours(pane, "vim notes.txt")

	held, err := g.r.ParkForMove(g.ctx)
	if err != nil || held != "" {
		t.Fatalf("ParkForMove = %q, %v; want the row parked", held, err)
	}
	g.h.mu.Lock()
	running := slices.ContainsFunc(g.h.agents, func(a herdr.AgentInfo) bool {
		return a.AgentSession != nil && a.AgentSession.Value == "sid-repro"
	})
	open := slices.ContainsFunc(g.h.panes, func(p herdr.Pane) bool { return p.ID == pane })
	kept := slices.ContainsFunc(g.h.panes, func(p herdr.Pane) bool { return p.ID == yours })
	g.h.mu.Unlock()
	if running {
		t.Fatal("the agent the old server restored unnamed still runs after the move's park")
	}
	ss, err := g.st.SessionsByPR(g.ctx, g.owner().ID)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(ss, func(s store.Session) bool { return s.Role == "fx-repro" }); i < 0 || ss[i].State != store.SessionParked {
		t.Fatalf("the repro's sessions %+v after the move's park, want it parked", ss)
	}
	if open {
		t.Fatalf("the parked session's pane %s stays open in the old place", pane)
	}
	if !kept {
		t.Fatalf("the move closed your pane %s", yours)
	}
}
