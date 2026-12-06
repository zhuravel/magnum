package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// A watch's own destination of its review panes ([[watch]] panes, bridge
// S13): the router drives it beside the daemon's binding (Deps.Routes), and
// the watch's move takes its PRs alone there and back.

// rexScope is the full id of the Rex session a fake bind gives.
const rexScope = "session:01a2488a-22db-7e57-b58d-58eabe301c6d"

// fakeRoutes is the router as the engine sees it: its destinations, the
// rebinds asked of it, and each destination's restarts.
type fakeRoutes struct {
	mu       sync.Mutex
	own      app.Dest
	dests    map[string]app.Dest
	rebinds  []terminal.Endpoint
	restarts map[string]herdrshim.Restart
	down     map[string]error
}

func newFakeRoutes(own terminal.Endpoint) *fakeRoutes {
	return &fakeRoutes{own: app.Dest{Binding: own}, dests: map[string]app.Dest{}, restarts: map[string]herdrshim.Restart{},
		down: map[string]error{}}
}

func (f *fakeRoutes) Destinations() []app.Dest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []app.Dest{f.own}
	for _, b := range slices.Sorted(maps.Keys(f.dests)) {
		out = append(out, f.dests[b])
	}
	return out
}

func (f *fakeRoutes) Rebind(backend string, b terminal.Endpoint) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rebinds = append(f.rebinds, b)
	d := f.dests[backend]
	f.dests[backend] = app.Dest{Backend: backend, Binding: b, Gen: d.Gen + 1}
	delete(f.restarts, backend) // a new stack's bridge has counted none
	return nil
}

func (f *fakeRoutes) DestinationRestarts() []app.DestRestart {
	var out []app.DestRestart
	for _, d := range f.Destinations() {
		f.mu.Lock()
		r := f.restarts[d.Backend]
		f.mu.Unlock()
		out = append(out, app.DestRestart{Backend: d.Backend, Binding: d.Binding, Gen: d.Gen, Restart: r})
	}
	return out
}

func (f *fakeRoutes) Down() map[string]error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.down)
}

func (f *fakeRoutes) rebound() []terminal.Endpoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.rebinds)
}

// withRoutes gives the engine routes and a bind that binds a Rex place to
// rexScope, recording what it was asked (binds).
func withRoutes(routes **fakeRoutes, binds *[]terminal.Endpoint, bindErr *error) func(*harness) {
	return func(h *harness) {
		*routes = newFakeRoutes(yourPanes)
		h.d.Routes = *routes
		var mu sync.Mutex
		h.d.BindPanes = func(_ context.Context, b terminal.Endpoint) (terminal.Endpoint, error) {
			mu.Lock()
			defer mu.Unlock()
			*binds = append(*binds, b)
			if bindErr != nil && *bindErr != nil {
				return terminal.Endpoint{}, *bindErr
			}
			if b.BackendName() == terminal.BackendRex {
				b.Scope = rexScope
			}
			return b, nil
		}
	}
}

// layoutRepos are the repositories the layouts named on their context
// (app.ForRepo), as the router reads them.
func (m *moveAgents) layoutRepos() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.repos)
}

// EnsureWorkspace is the fake's, and records the repository the layout's
// context names; a repository whose watch is routed gets its ids with its
// destination's prefix, as the router gives them.
func (m *moveAgents) EnsureWorkspace(ctx context.Context, pr store.PR, slotPath string, env map[string]string, label string,
	roles []config.Role) (agents.Workspace, error) {
	ws, err := m.fakeAgents.EnsureWorkspace(ctx, pr, slotPath, env, label, roles)
	repo := app.RepoOf(ctx)
	m.mu.Lock()
	m.repos = append(m.repos, repo)
	m.mu.Unlock()
	if b := m.cfg.RepoPanesBackend(repo); b != "" && err == nil {
		ws.WorkspaceID, ws.TabID = terminal.Routed(b, ws.WorkspaceID), terminal.Routed(b, ws.TabID)
		for r, p := range ws.Panes {
			ws.Panes[r] = terminal.Routed(b, p)
		}
	}
	return ws, err
}

// sandboxPR registers zhuravel/sandbox#n, open, with a live session whose
// workspace and pane are ws and pane.
func (h *harness) sandboxPR(n int, ws, pane string) store.PR {
	h.t.Helper()
	repo, err := h.st.UpsertRepo(h.ctx, store.Repo{NodeID: "R_sandbox", Owner: "zhuravel", Name: "sandbox", Mode: store.RepoModePool,
		WatchOwner: "zhuravel"})
	if err != nil {
		h.t.Fatal(err)
	}
	res, err := h.st.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: repo.ID, NodeID: fmt.Sprintf("PR_sandbox_%d", n), Number: n,
		URL: fmt.Sprintf("https://github.com/zhuravel/sandbox/pull/%d", n), HeadSHA: "s1", AuthorLogin: new("alice"),
		AuthorType: new("User"), InitialState: store.PRReviewed, Identity: "zhuravel"})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: res.PR.ID, Role: store.RoleClaude, AgentName: new(fmt.Sprintf("mg-s-%d", n)),
		SessionID: new(fmt.Sprintf("conv-s-%d", n)), HerdrWorkspaceID: &ws, HerdrPaneID: &pane, State: store.SessionLive}); err != nil {
		h.t.Fatal(err)
	}
	return res.PR
}

// idsOf are PR id's sessions' herdr ids.
func (h *harness) idsOf(id int64) []string {
	h.t.Helper()
	byPR, err := h.st.HerdrIDsByPR(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return byPR[id]
}

// routedRecord is the place the registry records for the routed
// destination of backend (store.KVRoutedPanes); false for none.
func (h *harness) routedRecord(backend string) (terminal.Endpoint, bool) {
	h.t.Helper()
	v, ok := kvValue(h, store.KVRoutedPanes(backend))
	if !ok {
		return terminal.Endpoint{}, false
	}
	var b terminal.Endpoint
	if err := json.Unmarshal([]byte(v), &b); err != nil {
		h.t.Fatalf("kv %s = %q: %v", store.KVRoutedPanes(backend), v, err)
	}
	return b, true
}

// A watch moved to Rex takes its own PRs there and no other's: at the first
// tick its destination is bound at the config's place (Deps.BindPanes,
// once), the router opens it there and the registry records it; its PR,
// whose ids are the daemon's binding's, is parked where it is, then forgets
// them; the other watch's PR keeps its panes, never parked. The PR's next
// round lays its workspace out for its repository (the router's choice:
// Rex), resumes each conversation once and launches nothing twice, and the
// moves after it leave it there. Sent back (panes = ""), the move parks it
// on Rex through its prefixed ids and forgets them, and the record of a
// destination no row holds and no watch selects goes.
func TestAWatchsPanesMoveToItsDestinationAndBackAlone(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	shop := h.reviewedPR(2, "b1")
	other := h.sandboxPR(5, "w5", "w5:p1")
	h.cfg.Watches[0].Panes = terminal.BackendRex // as the daemon started on the new config reads it
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	want := h.cfg.ReviewPanesOn(terminal.BackendRex)
	bound := want
	bound.Scope = rexScope
	if len(binds) != 1 || binds[0] != want {
		t.Fatalf("binds %+v, want the config's Rex place %+v once", binds, want)
	}
	if rb := routes.rebound(); len(rb) != 1 || rb[0] != bound {
		t.Fatalf("the router rebound %+v, want the bound place %+v", rb, bound)
	}
	if rec, ok := h.routedRecord(terminal.BackendRex); !ok || rec != bound.Recorded() {
		t.Fatalf("record %+v, %v; want %+v", rec, ok, bound)
	}
	if seen, before := ma.parkedBefore(shop.ID); !seen || !before {
		t.Fatalf("the shop's PR parked %v, before its ids were forgotten %v: %v", seen, before, h.ag.all())
	}
	if seen, _ := ma.parkedBefore(other.ID); seen {
		t.Fatal("the other watch's PR was parked")
	}
	if ids := h.idsOf(shop.ID); len(ids) != 0 {
		t.Fatalf("the shop's PR keeps ids %v", ids)
	}
	if ids := h.idsOf(other.ID); !slices.Equal(ids, []string{"w5", "w5:p1"}) {
		t.Fatalf("the other watch's PR has ids %v, want its own", ids)
	}
	if ev := h.events("herdr.watch_panes_moved"); len(ev) != 1 || !strings.Contains(ev[0].Message, "watch talkable [talkable]:") ||
		!strings.Contains(ev[0].Message, "Rex") {
		t.Fatalf("moved events %+v, want one naming the watch by its name and Rex", ev)
	}
	if ev := h.events("herdr.watch_panes_bound"); len(ev) != 1 || !strings.Contains(ev[0].Message, "watch talkable [talkable] ") {
		t.Fatalf("bound events %+v, want one naming the watch by its name", ev)
	}

	h.ag.mu.Lock()
	h.ag.resumeIDs = map[agents.Role]string{}
	for _, r := range h.cfg.Roles {
		h.ag.resumeIDs[agents.Role(r.Name)] = "conv-" + r.Name
	}
	h.ag.mu.Unlock()
	calls, layouts := len(h.ag.all()), len(ma.layoutRepos())
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	h.wantState(2, store.PRReviewed)
	if repos := ma.layoutRepos()[layouts:]; len(repos) == 0 || slices.ContainsFunc(repos, func(r string) bool { return r != "talkable/talkable" }) {
		t.Fatalf("the round's layouts named %q, want the PR's repository", repos)
	}
	starts := map[string][]string{}
	for _, c := range h.ag.all()[calls:] {
		if rest, ok := strings.CutPrefix(c, fmt.Sprintf("start:%d:", shop.ID)); ok {
			role, resume, _ := strings.Cut(rest, ":")
			starts[role] = append(starts[role], resume)
		}
	}
	if len(starts) == 0 {
		t.Fatalf("the round started no agent: %v", h.ag.all()[calls:])
	}
	for role, resumes := range starts {
		if len(resumes) != 1 || resumes[0] != "conv-"+role {
			t.Fatalf("%s started %q, want its conversation resumed once", role, resumes)
		}
	}
	if ids := h.idsOf(shop.ID); len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return !strings.HasPrefix(id, "rex:") }) {
		t.Fatalf("the shop's PR after its round has ids %v, want Rex's alone", ids)
	}
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if seen, _ := ma.parkedBefore(shop.ID); seen || len(binds) != 1 {
		t.Fatalf("a tick after the move parked the PR again (%v) or bound again (%+v)", seen, binds)
	}

	h.cfg.Watches[0].Panes = ""
	ma.refuse(shop.ID, fmt.Errorf("agents: park pr 2: you are in its pane: %w", agents.ErrBusy))
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := h.idsOf(shop.ID); len(ids) == 0 {
		t.Fatal("sent back, its park refused: the shop's PR forgot its ids")
	}
	if _, ok := h.routedRecord(terminal.BackendRex); !ok {
		t.Fatal("sent back, its park refused: the record of Rex, whose ids a row still holds, went")
	}
	ma.refuse(shop.ID, nil)
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if seen, _ := ma.parkedBefore(shop.ID); !seen {
		t.Fatalf("sent back: the shop's PR was not parked on Rex: %v", h.ag.all())
	}
	if ids := h.idsOf(shop.ID); len(ids) != 0 {
		t.Fatalf("sent back: the shop's PR keeps ids %v", ids)
	}
	if _, ok := h.routedRecord(terminal.BackendRex); ok {
		t.Fatal("sent back: the record of Rex, which no row holds and no watch selects, stays")
	}
	if len(routes.rebound()) != 1 || len(binds) != 1 {
		t.Fatalf("sent back: binds %+v, rebinds %+v; the daemon's own binding needs none", binds, routes.rebound())
	}
	if ids := h.idsOf(other.ID); !slices.Equal(ids, []string{"w5", "w5:p1"}) {
		t.Fatalf("sent back: the other watch's PR has ids %v", ids)
	}
}

// A watch's move whose destination cannot be bound waits and says why: a
// Rex label two sessions share is refused, never guessed. Its PR stays
// where it is, never parked, and waits in dispatch, the wait recorded for
// status (KVWatchPanesMove) under the watch; the other watch goes on, a
// round reviewing its PR meanwhile.
func TestAWatchsMoveThatCannotBindWaitsAndTheOtherWatchGoesOn(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	refused := fmt.Errorf("two Rex sessions are labelled reviews (in any case): %w", errors.New("label shared"))
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, &refused))
	sandbox := h.sandboxPR(5, "w5", "w5:p1")
	h.cfg.Watches[1].Panes = terminal.BackendRex
	ma.since()
	h.reviewedPR(2, "b1") // three ticks, each trying the move
	if seen, _ := ma.parkedBefore(sandbox.ID); seen {
		t.Fatal("the sandbox's PR was parked though its destination could not be bound")
	}
	if ids := h.idsOf(sandbox.ID); !slices.Equal(ids, []string{"w5", "w5:p1"}) {
		t.Fatalf("the sandbox's PR has ids %v, want its own", ids)
	}
	mv, ok := ReadWatchPanesMove(h.ctx, h.st, h.cfg.WatchName(&h.cfg.Watches[1]))
	if !ok || !strings.Contains(mv.Reason, "labelled reviews") || mv.To.BackendName() != terminal.BackendRex {
		t.Fatalf("the watch's move record %+v, %v; want its wait naming the shared label", mv, ok)
	}
	if _, ok := ReadWatchPanesMove(h.ctx, h.st, h.cfg.WatchName(&h.cfg.Watches[0])); ok {
		t.Fatal("the other watch has a move recorded")
	}
	if len(routes.rebound()) != 0 {
		t.Fatalf("the router rebound %+v on a refused bind", routes.rebound())
	}
	repo, err := h.st.RepoByFullName(h.ctx, "zhuravel/sandbox")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := h.st.PRByID(h.ctx, sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	g := h.e.prGate(h.ctx, pr, repo, h.cfg.WatchFor("zhuravel/sandbox"), tickState{}, h.clock.Now())
	if !strings.Contains(g.text, "Rex") || !strings.Contains(g.text, "labelled reviews") || g.reason != WaitPanes {
		t.Fatalf("the sandbox's gate %+v, want it held for its watch's move", g)
	}
	h.e.noteGate(h.ctx, sandbox.ID, g)
	if w := h.e.gateWait(h.ctx, sandbox.ID, g.text); w.Reason != WaitPanes || w.Short(h.clock.Now()) != "review · panes moving" ||
		!strings.Contains(w.Sentence("zhuravel/sandbox#5", h.clock.Now()), "labelled reviews") {
		t.Fatalf("the sandbox's wait %+v (%q), want the board's short mark of a panes move", w, w.Short(h.clock.Now()))
	}
	if ev := h.events("herdr.watch_panes_move_waits"); len(ev) != 1 {
		t.Fatalf("wait events %+v, want one for the one reason", ev)
	}
	open := h.enqueue(ReqOpen, OpenPayload{PRTarget: PRTarget{Ref: "zhuravel/sandbox#5"}})
	h.tick()
	if r := h.request(open); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), "waits for its watch's move") {
		t.Fatalf("magnum open of the sandbox's PR = %s %q, want it refused while its watch's move waits", r.State, deref(r.Result))
	}
}

// A watch's move waits while the daemon's own move is due: that one takes
// every PR and restarts the daemon, so nothing is bound or parked for the
// watch meanwhile.
func TestAWatchsMoveWaitsWhileTheDaemonsOwnMoveIsDue(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	shop := h.reviewedPR(2, "b1")
	ma.refuse(shop.ID, fmt.Errorf("agents: park pr 2: pane w1:p9 runs make: %w", agents.ErrBusy))
	h.cfg.Watches[1].Panes = terminal.BackendRex
	h.moveToReviews()
	if err := h.moveTick(); err != nil {
		t.Fatalf("tick = %v, want the daemon's own move to wait", err)
	}
	if slices.ContainsFunc(binds, func(b terminal.Endpoint) bool { return b.BackendName() == terminal.BackendRex }) || len(routes.rebound()) != 0 {
		t.Fatalf("binds %+v, rebinds %+v while the daemon's own move is due; want none for the watch", binds, routes.rebound())
	}
	if _, ok := h.routedRecord(terminal.BackendRex); ok {
		t.Fatal("the watch's destination was recorded while the daemon's own move is due")
	}
}

// herdr's sidebar tokens are the daemon's own binding's alone: a routed
// destination's workspace (its prefix) gets none.
func TestTheSidebarSkipsARoutedWorkspace(t *testing.T) {
	var got []string
	h := newHarness(t, func(h *harness) {
		h.d.Sidebar = func(_ context.Context, ws string, _ map[string]string) error { got = append(got, ws); return nil }
	})
	h.e.sidebar(h.ctx, "rex:window:01a2", map[string]string{"magnum": "reviewing"})
	h.e.sidebar(h.ctx, "w3", map[string]string{"magnum": "reviewing"})
	if !slices.Equal(got, []string{"w3"}) {
		t.Fatalf("sidebar tokens went to %q, want the own binding's workspace alone", got)
	}
}

// A restart of one destination's server is said for it alone (S10 per
// destination): Rex's restart is a panes.restarted naming rex, once, and
// the daemon's own binding, whose bridge counted none, says nothing. One
// that may have taken Rex's place (its panes gone) asks at once whether
// the bound place is there; gone, the next tick 30 s on asks it once more and,
// gone still, forgets the ids of Rex's PRs alone, without parks, binds the
// config's place again and the router reopens it there; the own binding's
// PRs keep theirs.
func TestARestartOfOneDestinationIsItsAlone(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	shop := h.reviewedPR(2, "b1")
	h.cfg.Watches[1].Panes = terminal.BackendRex
	old := h.cfg.ReviewPanesOn(terminal.BackendRex)
	old.Scope = "session:0000-old"
	raw, _ := json.Marshal(old.Recorded())
	if err := h.st.SetKV(h.ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
		t.Fatal(err)
	}
	routes.dests[terminal.BackendRex] = app.Dest{Backend: terminal.BackendRex, Binding: old}
	sandbox := h.sandboxPR(5, "rex:g1", "rex:p1")
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if len(binds) != 0 || len(h.events(evPanesRestarted)) != 0 {
		t.Fatalf("no restart: binds %+v, restart events %+v", binds, h.events(evPanesRestarted))
	}

	gone := false
	h.d.BindPanes = nil
	h.e.d.BindPanes = func(_ context.Context, b terminal.Endpoint) (terminal.Endpoint, error) {
		binds = append(binds, b)
		if b.Scope == old.Scope {
			gone = true
			return terminal.Endpoint{}, fmt.Errorf("rex session %s: %w", old.Scope, terminal.ErrGone)
		}
		b.Scope = rexScope
		return b, nil
	}
	routes.mu.Lock()
	routes.restarts[terminal.BackendRex] = herdrshim.Restart{N: 1, At: h.clock.Now(), Why: herdrshim.WhyPanesGone}
	routes.mu.Unlock()
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	ev := h.events(evPanesRestarted)
	if len(ev) != 1 || !strings.Contains(ev[0].Message, "rex") {
		t.Fatalf("restart events %+v, want one naming rex", ev)
	}
	if !gone {
		t.Fatalf("binds %+v: the bound place was never asked after its panes went", binds)
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 2 || len(routes.rebound()) != 0 {
		t.Fatalf("the tick of the restart forgot Rex's PR's ids (%v) or reopened Rex (%+v): it asks once more first", ids, routes.rebound())
	}
	asked := len(binds)
	h.advance(goneAskAfter) // the second ask comes no sooner
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if len(binds) < asked+1 || binds[asked].Scope != old.Scope {
		t.Fatalf("binds %+v: the next tick did not ask the bound place once more first", binds[asked:])
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 0 {
		t.Fatalf("Rex's PR keeps ids %v after its place went", ids)
	}
	if seen, _ := ma.parkedBefore(sandbox.ID); seen {
		t.Fatal("Rex's PR was parked in a place that is gone")
	}
	if ids := h.idsOf(shop.ID); len(ids) == 0 {
		t.Fatal("the own binding's PR lost its ids to Rex's restart")
	}
	bound := h.cfg.ReviewPanesOn(terminal.BackendRex)
	bound.Scope = rexScope
	if rb := routes.rebound(); len(rb) != 1 || rb[0] != bound {
		t.Fatalf("rebinds %+v, want the config's place bound anew", rb)
	}
	if rec, ok := h.routedRecord(terminal.BackendRex); !ok || rec != bound.Recorded() {
		t.Fatalf("record %+v, %v; want the new place", rec, ok)
	}
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ev := h.events(evPanesRestarted); len(ev) != 1 {
		t.Fatalf("restart events %+v after a second tick, want still one", ev)
	}
	routes.mu.Lock() // the reopened stack's bridge counts its own first restart
	routes.restarts[terminal.BackendRex] = herdrshim.Restart{N: 1, At: h.clock.Now(), Why: herdrshim.WhyNewShells}
	routes.mu.Unlock()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ev := h.events(evPanesRestarted); len(ev) != 2 {
		t.Fatalf("restart events %+v, want the reopened stack's first restart said too", ev)
	}
}

// A record of the routed destination at another place than the config's
// (the Rex session renamed in [rex] review_session) is left: its PRs are
// parked there and forget their ids, and the config's place is bound and
// recorded.
func TestAWatchsDestinationMovesWhenTheConfigNamesAnotherPlace(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	h.cfg.Watches[1].Panes = terminal.BackendRex
	old := h.cfg.ReviewPanesOn(terminal.BackendRex)
	old.Name, old.Scope = "old-reviews", "session:0000-old"
	raw, _ := json.Marshal(old.Recorded())
	if err := h.st.SetKV(h.ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
		t.Fatal(err)
	}
	routes.dests[terminal.BackendRex] = app.Dest{Backend: terminal.BackendRex, Binding: old}
	sandbox := h.sandboxPR(5, "rex:g1", "rex:p1")
	h.startup() // records the daemon's binding, as a daemon's start does
	ma.since()
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if seen, before := ma.parkedBefore(sandbox.ID); !seen || !before {
		t.Fatalf("the sandbox's PR parked %v, before its ids were forgotten %v", seen, before)
	}
	want := h.cfg.ReviewPanesOn(terminal.BackendRex)
	if rec, ok := h.routedRecord(terminal.BackendRex); !ok || rec.Name != want.Name || rec.Scope != rexScope {
		t.Fatalf("record %+v, %v; want the config's place bound", rec, ok)
	}
}

// reveal_on_attention of a PR whose pane is on a watch's routed
// destination shows it there through its prefix (Deps.ShowRouted: the
// destination's Show by the id its server gave), never through herdr's
// focus of the daemon's binding, which a pane of the binding still gets.
func TestRevealOnAttentionShowsARoutedPaneOnItsDestination(t *testing.T) {
	var focused, shown []string
	h := newHarness(t, func(h *harness) {
		h.cfg.Terminal.RevealOnAttention = true
		h.d.Focus = func(_ context.Context, target string) error { focused = append(focused, target); return nil }
		h.d.ShowRouted = func(_ context.Context, pane string) (app.Shown, error) {
			shown = append(shown, pane)
			return app.Shown{Focused: true}, nil
		}
	})
	routed := h.sandboxPR(5, "rex:g1", "rex:p1")
	own := h.sandboxPR(6, "w6", "w6:p1")
	for i, pr := range []store.PR{routed, own} {
		ss, err := h.st.SessionsByPR(h.ctx, pr.ID)
		if err != nil || len(ss) != 1 {
			t.Fatalf("sessions %+v, %v", ss, err)
		}
		h.e.revealAttention(h.ctx, pr.ID, &ss[0], "", fmt.Sprintf("k%d", i))
	}
	if !slices.Equal(shown, []string{"rex:p1"}) || !slices.Equal(focused, []string{"mg-s-6"}) {
		t.Fatalf("shown %q, focused %q; want Rex's pane shown on its destination and the binding's agent focused", shown, focused)
	}
}

// A routed watch's layout that finds what it named gone asks its own
// destination's bound place at once, never the daemon's binding: Rex's
// session that a person closed is marked gone for Rex alone, and the
// round's failure is the place's (errPlaceRebinding: never charged). The
// next tries forget the ids of Rex's PRs without parks, but only once
// their rounds are done: a PR in flight keeps its ids and waits.
func TestARoutedLayoutThatFindsItsPlaceGoneAsksItsDestinationAtOnce(t *testing.T) {
	var ma *moveAgents
	var routes *fakeRoutes
	var binds []terminal.Endpoint
	h := newHarness(t, withPanesInYours, withMoveAgents(&ma), withRoutes(&routes, &binds, nil))
	h.cfg.Watches[1].Panes = terminal.BackendRex
	old := h.cfg.ReviewPanesOn(terminal.BackendRex)
	old.Scope = "session:0000-old"
	raw, _ := json.Marshal(old.Recorded())
	if err := h.st.SetKV(h.ctx, store.KVRoutedPanes(terminal.BackendRex), string(raw)); err != nil {
		t.Fatal(err)
	}
	routes.dests[terminal.BackendRex] = app.Dest{Backend: terminal.BackendRex, Binding: old}
	sandbox := h.sandboxPR(5, "rex:g1", "rex:p1")
	h.e.d.BindPanes = func(_ context.Context, b terminal.Endpoint) (terminal.Endpoint, error) {
		binds = append(binds, b)
		if b.Scope == old.Scope {
			return terminal.Endpoint{}, fmt.Errorf("rex session %s: %w", old.Scope, terminal.ErrGone)
		}
		b.Scope = rexScope
		return b, nil
	}
	h.ag.ensureErr = placeGone()
	_, err := h.e.ensureWorkspace(h.ctx, sandbox, "/slots/s1", nil, "sandbox#5", h.cfg.Roles)
	if !errors.Is(err, errPlaceRebinding) {
		t.Fatalf("the routed layout = %v, want the place's failure", err)
	}
	if len(binds) != 1 || binds[0].Scope != old.Scope {
		t.Fatalf("binds %+v, want Rex's bound place asked once", binds)
	}
	if why := h.e.routes.goneWhy(terminal.BackendRex); !strings.Contains(why, "is gone") {
		t.Fatalf("Rex's gone %q, want it marked", why)
	}
	if why := h.e.rebindWhy(); why != "" {
		t.Fatalf("the daemon's own binding is rebinding (%q) for Rex's place", why)
	}
	h.ag.ensureErr = nil

	if err := h.st.TransitionPR(h.ctx, sandbox.ID, nil, store.PRReviewing, nil); err != nil {
		t.Fatal(err)
	}
	ma.since()
	h.advance(goneAskAfter) // the second ask comes no sooner
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 2 {
		t.Fatalf("Rex's PR in flight has ids %v, want its own kept until its round ends", ids)
	}
	if len(routes.rebound()) != 0 {
		t.Fatalf("rebinds %+v while a PR in flight holds the gone place's ids", routes.rebound())
	}
	if err := h.st.TransitionPR(h.ctx, sandbox.ID, nil, store.PRReviewed, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.moveTick(); err != nil {
		t.Fatal(err)
	}
	if ids := h.idsOf(sandbox.ID); len(ids) != 0 {
		t.Fatalf("Rex's PR keeps ids %v once its round is done", ids)
	}
	if seen, _ := ma.parkedBefore(sandbox.ID); seen {
		t.Fatal("Rex's PR was parked in a place that is gone")
	}
	if rb := routes.rebound(); len(rb) != 1 || rb[0].Scope != rexScope {
		t.Fatalf("rebinds %+v, want the config's place bound anew", rb)
	}
}
