package runtime

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// Off herdr the factory's panes are the terminal bridge, which names an
// agent only from a registry: the runtime reads its agents through the view
// its manager bound to the agents store (Runtime.Herdr), so an agent the
// store names is found by its name, and the copies' guard reads the same.
func TestTheRuntimeReadsItsAgentsThroughItsManagersNamesOffHerdr(t *testing.T) {
	storetest.Parallel(t)
	ctx := context.Background()
	fake := terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendRex, Name: "factory", Socket: "/nonexistent/rex.sock"},
		terminal.Traits{Splits: true, StatusTimes: true})
	raw := herdrshim.New(fake, herdrshim.Options{})
	st := storetest.Open(t, filepath.Join(t.TempDir(), "agents.db"))
	r, err := New(Deps{Config: config.Defaults(), Herdr: raw, Store: st, Registry: registrytest.Open(t), Runner: &execx.Fake{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Herdr().(*herdrshim.Shim); !ok || r.Herdr() == raw || r.Herdr() != r.mgr.Herdr() {
		t.Fatalf("the runtime reads %T %p, want its manager's view %p, not the daemon's bridge %p", r.Herdr(), r.Herdr(), r.mgr.Herdr(), raw)
	}

	_, root, err := fake.Open(ctx, terminal.GroupSpec{Label: "PR-1"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetForeground(root.ID, terminal.Proc{PID: 9, Name: "codex", Argv: []string{"codex"}})
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "factory:talkable/talkable", Owner: "talkable", Name: "talkable", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "task:1", Number: 1, URL: "factory://1",
		HeadSHA: "a1", InitialState: store.PRClaiming, Identity: Tag})
	if err != nil {
		t.Fatal(err)
	}
	const name = "mf-pr-1-codex-fixer"
	if _, err := st.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "fixer", AgentName: new(name),
		HerdrWorkspaceID: new(root.Group), HerdrPaneID: new(root.ID), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	snap, err := r.Herdr().Snapshot(ctx)
	if a, ok := snap.AgentByName(name); err != nil || !ok || a.PaneID != root.ID {
		t.Fatalf("the runtime's snapshot = %+v, %v; want its agent by its name in %s", snap.Agents, err, root.ID)
	}
}

// On herdr the runtime reads its agents through the client it was given, as
// every build did.
func TestTheRuntimeOnHerdrReadsTheClientItWasGiven(t *testing.T) {
	g := newRig(t)
	if g.r.Herdr() != g.h {
		t.Fatalf("the runtime reads %v, want the herdr it was given", g.r.Herdr())
	}
}
