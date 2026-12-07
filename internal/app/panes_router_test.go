package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// routerRig is a Router over two fake destinations: the daemon's own
// binding (a herdr place, its ids as the backend gives them) and Rex,
// where the sandbox's watch is routed; holds says whether the registry
// holds ids of a destination.
type routerRig struct {
	own, rex *terminaltest.Fake
	r        *Router
	holds    map[string]bool
	holdsErr error
	names    []herdrshim.Named
	opened   []terminal.Endpoint
}

func newRouterRig(t *testing.T) *routerRig {
	t.Helper()
	dir := t.TempDir()
	ownEP := config.HerdrPanes(herdr.Session{Name: "reviews", Socket: filepath.Join(dir, "herdr.sock")})
	rexEP := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock")}
	g := &routerRig{own: terminaltest.NewFake(ownEP, terminal.Traits{Splits: true}),
		rex: terminaltest.NewFake(rexEP, terminal.Traits{Splits: true, IDsSurviveRestart: true}), holds: map[string]bool{}}
	stack := func(f *terminaltest.Fake) Panes {
		return Panes{Terminal: f, Agents: herdrshim.New(f, herdrshim.Options{}), Binding: f.Endpoint()}
	}
	repos := func(fullName string) string {
		if fullName == "zhuravel/sandbox" {
			return terminal.BackendRex
		}
		return ""
	}
	open := func(b terminal.Endpoint) (Panes, error) {
		g.opened = append(g.opened, b)
		return stack(g.rex), nil
	}
	held := func(_ context.Context, backend string) (bool, error) { return g.holds[backend], g.holdsErr }
	r := NewRouter(stack(g.own), map[string]terminal.Endpoint{terminal.BackendRex: rexEP}, RouterOptions{Repo: repos, Holds: held, Open: open})
	g.r = r.ForAgentNames(func(context.Context) ([]herdrshim.Named, error) { return g.names, nil }).(*Router)
	return g
}

// Two watches on two fake backends (bridge S13): each new workspace goes to
// its PR's watch's destination, the routed one's ids carrying its prefix;
// the snapshot merges both; every call on an id goes to the stack its id
// names, an id with no prefix to the daemon's own binding, an agent by its
// name to the stack the registry names its pane in; an unknown prefix, or
// one of no open destination, is an error and reaches no backend.
func TestARouterSendsEachWatchsPanesToItsDestination(t *testing.T) {
	g := newRouterRig(t)
	ctx := context.Background()
	shop, err := g.r.WorkspaceCreate(ForRepo(ctx, "example/shop"), herdr.WorkspaceCreateOptions{Label: "PR #1", Cwd: "/w/shop"})
	if err != nil {
		t.Fatal(err)
	}
	sandbox, err := g.r.WorkspaceCreate(ForRepo(ctx, "zhuravel/sandbox"), herdr.WorkspaceCreateOptions{Label: "PR #2", Cwd: "/w/sandbox"})
	if err != nil {
		t.Fatal(err)
	}
	if shop.Workspace.ID != "g1" || shop.RootPane.ID != "p1" || shop.RootPane.WorkspaceID != "g1" {
		t.Fatalf("the shop's workspace %+v, want the own binding's ids as its backend gave them", shop)
	}
	if sandbox.Workspace.ID != "rex:g1" || sandbox.Workspace.ActiveTabID != "rex:g1" || sandbox.Tab.ID != "rex:g1" ||
		sandbox.Tab.WorkspaceID != "rex:g1" || sandbox.RootPane.ID != "rex:p1" || sandbox.RootPane.WorkspaceID != "rex:g1" ||
		sandbox.RootPane.TabID != "rex:g1" {
		t.Fatalf("the sandbox's workspace %+v, want Rex's ids prefixed", sandbox)
	}
	if n := len(g.own.Calls()); n == 0 || len(g.rex.Calls()) == 0 {
		t.Fatalf("calls: own %v, rex %v; want one open on each", g.own.Calls(), g.rex.Calls())
	}

	split, err := g.r.PaneSplit(ctx, "rex:p1", herdr.SplitOptions{Direction: herdr.SplitRight, Cwd: "/w/sandbox"})
	if err != nil || split.ID != "rex:p2" || split.WorkspaceID != "rex:g1" {
		t.Fatalf("a split of the sandbox's pane = %+v, %v; want rex:p2 in rex:g1", split, err)
	}
	snap, err := g.r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var panes, workspaces []string
	for _, p := range snap.Panes {
		panes = append(panes, p.ID+"@"+p.WorkspaceID)
	}
	for _, w := range snap.Workspaces {
		workspaces = append(workspaces, w.ID)
	}
	if want := []string{"p1@g1", "rex:p1@rex:g1", "rex:p2@rex:g1"}; !slices.Equal(panes, want) {
		t.Fatalf("the merged snapshot's panes %v, want %v", panes, want)
	}
	if want := []string{"g1", "rex:g1"}; !slices.Equal(workspaces, want) {
		t.Fatalf("the merged snapshot's workspaces %v, want %v", workspaces, want)
	}

	if err := g.r.PaneRun(ctx, "rex:p1", "echo sandbox"); err != nil {
		t.Fatal(err)
	}
	if err := g.r.PaneRun(ctx, "p1", "echo shop"); err != nil {
		t.Fatal(err)
	}
	if got := g.rex.Typed("p1"); !slices.Equal(got, []string{"run:echo sandbox"}) {
		t.Fatalf("typed in Rex's p1 %q, want the sandbox's line alone", got)
	}
	if got := g.own.Typed("p1"); !slices.Equal(got, []string{"run:echo shop"}) {
		t.Fatalf("typed in the own binding's p1 %q, want the shop's line alone", got)
	}
	pi, err := g.r.PaneProcessInfo(ctx, "rex:p2")
	if err != nil || pi.PaneID != "rex:p2" {
		t.Fatalf("the process of rex:p2 = %+v, %v; want it under its routed id", pi, err)
	}
	if got := g.r.HintBackendOf("rex:p2"); got != terminal.BackendRex {
		t.Fatalf("the hint of rex:p2 = %q, want rex", got)
	}
	if got := g.r.HintBackendOf("p1"); got != "" {
		t.Fatalf("the hint of the own binding's p1 = %q, want herdr's (none)", got)
	}

	// An agent by its name goes to the stack the registry names its pane
	// in; the routed stack's bridge reads the name with its own id.
	g.names = []herdrshim.Named{{Name: "judge-sandbox", Kind: "codex", Pane: "rex:p1"}, {Name: "judge-shop", Kind: "codex", Pane: "p1"}}
	if err := g.r.AgentSendKeys(ctx, "judge-sandbox", "enter"); err != nil {
		t.Fatalf("keys to the sandbox's judge by its name: %v", err)
	}
	if !slices.ContainsFunc(g.rex.Calls(), func(c terminaltest.Call) bool { return c.Method == "Keys" && c.Target == "p1" }) {
		t.Fatalf("Rex's calls %+v, want the keys on p1", g.rex.Calls())
	}
	if slices.ContainsFunc(g.own.Calls(), func(c terminaltest.Call) bool { return c.Method == "Keys" }) {
		t.Fatalf("the own binding got keys: %+v", g.own.Calls())
	}

	before := len(g.own.Calls()) + len(g.rex.Calls())
	for _, id := range []string{"yours:p1", "review:p1", "tmux:p1", "hc:p1", "rex:"} {
		if err := g.r.PaneRun(ctx, id, "echo no"); !errors.Is(err, terminal.ErrRoute) {
			t.Errorf("a line to %q: %v, want ErrRoute", id, err)
		}
	}
	if after := len(g.own.Calls()) + len(g.rex.Calls()); after != before {
		t.Fatalf("an id of no open destination reached a backend: %d calls, want %d", after, before)
	}
}

// A park's and a quit's keys to a leader (PaneSendKeysToLeader) go to the
// stack the pane's id names, under the id its backend gave, and that
// stack's own check of the leader decides (the bridge's: Rex's process
// read right before them); a pane whose foreground another process leads
// gets no key.
func TestARouterSendsALeadersKeysToItsPanesStack(t *testing.T) {
	g := newRouterRig(t)
	ctx := context.Background()
	if _, err := g.r.WorkspaceCreate(ForRepo(ctx, "zhuravel/sandbox"), herdr.WorkspaceCreateOptions{Label: "PR #2", Cwd: "/w/sandbox"}); err != nil {
		t.Fatal(err)
	}
	g.rex.SetForeground("p1", terminal.Proc{PID: 7311, Name: "claude", Argv: []string{"claude"}})
	if err := g.r.PaneSendKeysToLeader(ctx, "rex:p1", 7311, "ctrl+c"); err != nil {
		t.Fatalf("keys to the leader of rex:p1: %v", err)
	}
	if err := g.r.PaneSendKeysToLeader(ctx, "rex:p1", 7312, "ctrl+c"); !herdr.IsCode(err, herdr.CodeAgentNotReady) {
		t.Fatalf("keys to another leader of rex:p1 = %v, want agent_not_ready", err)
	}
	if got := g.rex.Typed("p1"); !slices.Equal(got, []string{"key:ctrl+c"}) {
		t.Fatalf("typed in Rex's p1 %q, want one ctrl+c", got)
	}
	if slices.ContainsFunc(g.own.Calls(), func(c terminaltest.Call) bool { return c.Method == "Keys" || c.Method == "Process" }) {
		t.Fatalf("the own binding got the keys or their look: %+v", g.own.Calls())
	}
	if err := g.r.PaneSendKeysToLeader(ctx, "tmux:p1", 7311, "ctrl+c"); !errors.Is(err, terminal.ErrRoute) {
		t.Fatalf("keys to an id of no destination = %v, want ErrRoute", err)
	}

	// A stack that cannot check a leader (herdr's own client) gets no key,
	// and its server is never reached.
	ep := config.HerdrPanes(herdr.Session{Name: "reviews", Socket: filepath.Join(t.TempDir(), "herdr.sock")})
	plain := NewRouter(Panes{Agents: &herdr.Client{Socket: ep.Socket}, Binding: ep}, nil, RouterOptions{})
	if err := plain.PaneSendKeysToLeader(ctx, "p1", 7311, "ctrl+c"); !herdr.IsCode(err, herdr.CodeAgentNotReady) {
		t.Fatalf("keys to a leader over herdr's client = %v, want agent_not_ready", err)
	}
}

// A routed destination whose server does not run adds nothing to the
// merged snapshot while no row of the registry holds an id of it (a
// watch's move that waits for it starts nothing there). While a row does,
// it adds the last snapshot it gave, its panes neither gone nor new, and
// says it is down; with no snapshot of it to give (a cold start), it adds
// nothing. Either way its prefix is unlisted, so the snapshot's readers
// read none of its panes as gone or as news, and the snapshot never fails
// for it: the other watches go on (the S13 review's P3-2). The own
// binding's failure is the snapshot's, as before.
func TestARoutedDestinationThatIsDownIsNeverReadAsGone(t *testing.T) {
	g := newRouterRig(t)
	ctx := context.Background()
	if _, err := g.r.WorkspaceCreate(ForRepo(ctx, "example/shop"), herdr.WorkspaceCreateOptions{Label: "PR #1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.WorkspaceCreate(ForRepo(ctx, "zhuravel/sandbox"), herdr.WorkspaceCreateOptions{Label: "PR #2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	g.rex.Stop()
	snap, err := g.r.Snapshot(ctx)
	if err != nil || len(snap.Panes) != 1 || snap.Panes[0].ID != "p1" {
		t.Fatalf("Rex down, no row of its: %+v, %v; want the own binding's pane alone", snap.Panes, err)
	}
	if !slices.Equal(snap.Unlisted, []string{"rex:"}) {
		t.Fatalf("Rex down, no row of its: unlisted %q, want Rex's prefix", snap.Unlisted)
	}
	g.holds[terminal.BackendRex] = true
	snap, err = g.r.Snapshot(ctx)
	if err != nil || len(snap.Panes) != 2 || snap.Panes[1].ID != "rex:p1" {
		t.Fatalf("Rex down while rows hold its ids: %+v, %v; want its last panes beside the own binding's", snap.Panes, err)
	}
	if !snap.Unknown("rex:p1") || snap.Unknown("p1") {
		t.Fatalf("Rex down: unlisted %q; want its panes neither there nor gone, the own binding's listed", snap.Unlisted)
	}
	if down := g.r.Down(); down[terminal.BackendRex] == nil || len(down) != 1 {
		t.Fatalf("down %v, want Rex alone", down)
	}
	g.holds[terminal.BackendRex], g.holdsErr = false, errors.New("the registry is locked")
	snap, err = g.r.Snapshot(ctx)
	if err != nil || len(snap.Panes) != 2 {
		t.Fatalf("Rex down while the registry cannot say whether rows hold its ids: %+v, %v; want them held", snap.Panes, err)
	}
	g.holds[terminal.BackendRex], g.holdsErr = true, nil
	if err := g.r.PaneRun(ctx, "rex:p1", "echo"); err == nil {
		t.Fatal("a line to a pane of Rex while it is down was taken")
	}
	g.rex.Restart()
	if _, err := g.r.Snapshot(ctx); err != nil || len(g.r.Down()) != 0 {
		t.Fatalf("Rex back: %v, down %v; want it listed again", err, g.r.Down())
	}

	cold := newRouterRig(t)
	if _, err := cold.r.WorkspaceCreate(ForRepo(ctx, "example/shop"), herdr.WorkspaceCreateOptions{Label: "PR #1"}); err != nil {
		t.Fatal(err)
	}
	cold.rex.Stop()
	cold.holds[terminal.BackendRex] = true
	snap, err = cold.r.Snapshot(ctx)
	if err != nil || len(snap.Panes) != 1 || snap.Panes[0].ID != "p1" || !snap.Unknown("rex:p1") {
		t.Fatalf("Rex down from the start while rows hold its ids: %+v (unlisted %q), %v; want the own binding's panes, Rex's "+
			"unlisted: the other watches go on", snap.Panes, snap.Unlisted, err)
	}
	if down := cold.r.Down()[terminal.BackendRex]; down == nil || !errors.Is(down, terminal.ErrNoServer) && !herdr.NoServer(down) {
		t.Fatalf("Rex down from the start: down %v, want its error, of no server", down)
	}
	cold.rex.Restart()
	cold.own.Stop()
	if _, err := cold.r.Snapshot(ctx); err == nil || !herdr.NoServer(err) {
		t.Fatalf("the own binding down: %v, want its error as herdr's (no server)", err)
	}
}

// Each destination's restarts are its own: Rex's restart counts for Rex's
// panes and in Rex's line of DestinationRestarts, never for the own
// binding's; a rebind opens the destination anew on its bound place, its
// generation the next, and its ids still route there.
func TestARoutedDestinationsRestartsAndRebindAreItsOwn(t *testing.T) {
	g := newRouterRig(t)
	ctx := context.Background()
	if _, err := g.r.WorkspaceCreate(ForRepo(ctx, "zhuravel/sandbox"), herdr.WorkspaceCreateOptions{Label: "PR #2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	g.rex.Restart()
	if _, err := g.r.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if r := g.r.RestartsOf("rex:p1"); r.N != 1 || r.Why != herdrshim.WhyNewShells {
		t.Fatalf("Rex's pane's restarts %+v, want one, new shells", r)
	}
	if r := g.r.RestartsOf("p9"); r.N != 0 {
		t.Fatalf("the own binding's restarts %+v, want none", r)
	}
	var rex DestRestart
	for _, d := range g.r.DestinationRestarts() {
		if d.Backend == terminal.BackendRex {
			rex = d
		} else if d.Restart.N != 0 {
			t.Fatalf("the own binding's line %+v, want no restart", d)
		}
	}
	if rex.Restart.N != 1 || rex.Binding.Backend != terminal.BackendRex {
		t.Fatalf("Rex's line %+v, want its restart and place", rex)
	}

	bound := g.rex.Endpoint()
	bound.Scope = "session:01a2488a-22db-7e57-b58d-58eabe301c6d"
	if err := g.r.Rebind(terminal.BackendRex, bound); err != nil {
		t.Fatal(err)
	}
	var dests []string
	for _, d := range g.r.Destinations() {
		dests = append(dests, d.Backend+"="+d.Binding.WhereBound())
		if d.Backend == terminal.BackendRex && (d.Gen != rex.Gen+1 || d.Binding != bound) {
			t.Fatalf("Rex after the rebind %+v, want the bound place, generation %d", d, rex.Gen+1)
		}
	}
	if len(g.opened) != 2 || g.opened[1] != bound {
		t.Fatalf("opened %+v, want the config's place, then the bound one", g.opened)
	}
	if err := g.r.PaneRun(ctx, "rex:p1", "echo again"); err != nil {
		t.Fatalf("Rex's pane after the rebind: %v (destinations %v)", err, dests)
	}
	if err := g.r.Rebind(terminal.BackendHerdrCore, bound); err == nil {
		t.Fatal("a rebind of a destination the router does not drive was taken")
	}
	// The stack the rebind opened has no snapshot of its own yet: down while
	// rows hold its ids, it adds nothing, its prefix unlisted, never giving
	// the old place's panes as its own.
	g.rex.Stop()
	g.holds[terminal.BackendRex] = true
	snap, err := g.r.Snapshot(ctx)
	if err != nil || slices.ContainsFunc(snap.Panes, func(p herdr.Pane) bool { return strings.HasPrefix(p.ID, "rex:") }) ||
		!snap.Unknown("rex:p1") {
		t.Fatalf("Rex down after a rebind: %+v (unlisted %q), %v; want none of the place before it, Rex unlisted",
			snap.Panes, snap.Unlisted, err)
	}
	var _ agents.Herdr = g.r
}

// Each destination's bridge names its agents from the registry's rows of
// its own panes alone: two panes whose servers gave them one id ("p1" on
// both) keep their own agents' names, the routed row's never naming the
// own binding's pane.
func TestEachDestinationNamesItsAgentsFromItsOwnRows(t *testing.T) {
	g := newRouterRig(t)
	ctx := context.Background()
	if _, err := g.r.WorkspaceCreate(ForRepo(ctx, "example/shop"), herdr.WorkspaceCreateOptions{Label: "PR #1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.WorkspaceCreate(ForRepo(ctx, "zhuravel/sandbox"), herdr.WorkspaceCreateOptions{Label: "PR #2"}); err != nil {
		t.Fatal(err)
	}
	g.names = []herdrshim.Named{{Name: "judge-sandbox", Kind: "codex", Pane: "rex:p1"}, {Name: "judge-shop", Kind: "codex", Pane: "p1"}}
	for _, f := range []*terminaltest.Fake{g.own, g.rex} {
		f.SetForeground("p1", terminal.Proc{PID: 9, Name: "codex", Argv: []string{"codex"}})
		f.SetStatus("p1", "codex", terminal.StatusWorking)
	}
	snap, err := g.r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range snap.Agents {
		got[a.PaneID] = a.Name
	}
	if got["p1"] != "judge-shop" || got["rex:p1"] != "judge-sandbox" {
		t.Fatalf("agents by pane %v, want each destination's own name", got)
	}
}

// recordRouted returns a seed for testAppSeeded that records, as a watch's
// move does, the bound place of the routed destination of b's backend.
func recordRouted(b terminal.Endpoint) func(t *testing.T, layout paths.Layout) {
	return func(t *testing.T, layout paths.Layout) {
		t.Helper()
		st := storetest.OpenFile(t, layout.DB())
		raw, err := json.Marshal(b.Recorded())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(context.Background(), store.KVRoutedPanes(b.BackendName()), string(raw)); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// An untagged App whose config routes a watch's panes to Rex drives them
// beside its own binding through the Router (bridge S13): the manager, the
// rounds' keys and the guard read the Router; the routed destination opens
// at the place the registry records for it, else at the config's; one the
// registry still records that no watch selects any longer opens too (its
// rows' move back parks them there); and with no watch routed there is no
// Router, the panes as every build drove them.
func TestAnAppRoutesAWatchsPanesBesideItsOwnBinding(t *testing.T) {
	yours := newHerdrServer(t, herdr.Snapshot{})
	var opened []terminal.Endpoint
	fakes := map[string]*terminaltest.Fake{}
	open := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		opened = append(opened, b)
		f := terminaltest.NewFake(b, terminal.Traits{Splits: true})
		fakes[b.BackendName()] = f
		return f, nil
	}
	plain, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{Backends: open}, nil)
	if plain.Router != nil || plain.Panes.Agents != plain.Herdr || len(opened) != 0 {
		t.Fatalf("no watch routed: router %v, agents %T, opened %+v; want herdr's client alone", plain.Router, plain.Panes.Agents, opened)
	}

	routedCfg := strings.Replace(herdrConfig(yours.socket, ""), "include = [\"*\"]\n", "include = [\"*\"]\npanes = \"rex\"\n", 1) +
		"\n[rex]\nsocket = \"/nonexistent/rex.sock\"\n" // the fakes reach no server
	hcRec := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: filepath.Join(t.TempDir(), "hc.sock"), Instance: "core-1"}
	a, _ := testAppSeeded(t, routedCfg, Options{Backends: open}, recordRouted(hcRec))
	if a.Router == nil {
		t.Fatal("a watch routed to Rex: no router")
	}
	if a.Panes.Agents != a.Agents.Herdr() || a.Guard.Own != a.Panes.Agents {
		t.Fatalf("the panes' agents %T, the guard's %T; want the router bound to the App's manager", a.Panes.Agents, a.Guard.Own)
	}
	if _, ok := a.Panes.Agents.(*Router); !ok {
		t.Fatalf("the panes' agents are %T, want the router", a.Panes.Agents)
	}
	for name, r := range a.Pipeline {
		if r.Keys != a.Panes.Agents {
			t.Fatalf("the %s rounds' keys go to %v, want the router", name, r.Keys)
		}
	}
	want := []terminal.Endpoint{hcRec, a.Config.ReviewPanesOn(terminal.BackendRex)}
	slices.SortFunc(opened, func(x, y terminal.Endpoint) int { return strings.Compare(x.Backend, y.Backend) })
	if !slices.Equal(opened, want) {
		t.Fatalf("opened %+v, want herdr-core's recorded place and Rex's config place %+v", opened, want)
	}
	w, err := a.Panes.Agents.WorkspaceCreate(ForRepo(context.Background(), "zhuravel/sandbox"), herdr.WorkspaceCreateOptions{Label: "PR #2"})
	if err != nil || w.RootPane.ID != "rex:p1" {
		t.Fatalf("the sandbox's workspace = %+v, %v; want Rex's pane rex:p1", w.RootPane, err)
	}
	if calls := fakes[terminal.BackendHerdrCore].Calls(); len(calls) != 0 {
		t.Fatalf("herdr-core got %+v, want nothing: no watch selects it", calls)
	}
}

// Whether an agent at work stops before a note is its pane's stack's
// (agents.PaneRouter): Rex's stack whose Send types only at rest stops it,
// the own binding's herdr never does.
func TestARoutedPanesStopRuleIsItsStacks(t *testing.T) {
	dir := t.TempDir()
	ownEP := config.HerdrPanes(herdr.Session{Name: "reviews", Socket: filepath.Join(dir, "herdr.sock")})
	rexEP := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock")}
	own := terminaltest.NewFake(ownEP, terminal.Traits{Splits: true})
	rex := terminaltest.NewFake(rexEP, terminal.Traits{Splits: true, SendsOnlyAtRest: true})
	stack := func(f *terminaltest.Fake) Panes {
		return Panes{Terminal: f, Agents: herdrshim.New(f, herdrshim.Options{}), Binding: f.Endpoint()}
	}
	r := NewRouter(stack(own), map[string]terminal.Endpoint{terminal.BackendRex: rexEP},
		RouterOptions{Open: func(terminal.Endpoint) (Panes, error) { return stack(rex), nil }})
	if !r.StopsToTellAt("rex:p1") || r.StopsToTellAt("p1") || r.StopsToTell() {
		t.Fatalf("stops on rex:p1 %v, on p1 %v, own %v; want Rex's stack alone to stop", r.StopsToTellAt("rex:p1"),
			r.StopsToTellAt("p1"), r.StopsToTell())
	}
}
