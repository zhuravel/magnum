package app

// The review daemon's router of magnum's panes (bridge S13): a [[watch]]
// panes that names a backend other than [panes] backend sends that watch's
// PRs to a destination of their own (config.Config.WatchPanes), while the
// rest stay on the daemon's binding. The Router drives one pane stack per
// destination in use, the daemon's own binding and one per routed backend,
// as the one agents.Herdr and herdr.View the layers know: a new workspace
// goes to the destination of its PR's watch (ForRepo, which the engine's
// layout puts on the context), every call on an id goes to the stack its id
// names, and the snapshots merge. Each server numbers its own ids, so a
// routed destination's ids carry its backend's prefix (terminal.Routed:
// rex:, hc:, herdr:) in the registry and everywhere the layers see them; the
// own binding's carry none, as every build wrote them, and an id with a
// prefix no open destination has is an error (terminal.ErrRoute), never the
// own binding's. With no watch routed there is no Router: the App drives
// its one stack as before.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// repoKey is the context key of ForRepo.
type repoKey struct{}

// ForRepo is ctx naming repository fullName (owner/name) as the one whose PR
// a layout opens a workspace for: the Router opens it in that repository's
// watch's destination. A context that names none opens it on the daemon's
// own binding (a retro's, a curation's workspace).
func ForRepo(ctx context.Context, fullName string) context.Context {
	return context.WithValue(ctx, repoKey{}, fullName)
}

// RepoOf is the repository ForRepo put on ctx, "" for none.
func RepoOf(ctx context.Context) string {
	s, _ := ctx.Value(repoKey{}).(string)
	return s
}

// Dest is one destination of magnum's panes a Router drives: its backend
// ("" for the daemon's own binding, whose ids carry no prefix), where it is,
// its generation (one more at each Rebind) and its stack; Err when the
// stack could not be opened, every call on it then failing with it.
type Dest struct {
	Backend string
	Binding terminal.Endpoint
	Gen     int
	Panes   Panes
	Err     error
}

// Routed reports whether d is a routed destination, not the own binding.
func (d Dest) Routed() bool { return d.Backend != "" }

// DestRestart is the last restart of a destination's server its bridge
// counted (herdrshim.Shim.Restarts; none on herdr), for the engine's notice
// per destination.
type DestRestart struct {
	Backend string
	Binding terminal.Endpoint
	Gen     int
	Restart herdrshim.Restart
}

// RouterOptions are a Router's settings.
type RouterOptions struct {
	// Repo is the backend of a repository's watch when it is routed (the
	// config's RepoPanesBackend), "" for the own binding.
	Repo func(fullName string) string
	// Holds reports whether a row of the registry holds an id of the routed
	// destination of backend: a destination down that holds none adds
	// nothing to the snapshot, so the other watches go on.
	Holds func(ctx context.Context, backend string) (bool, error)
	// Open opens a routed destination's stack at a binding (Rebind).
	Open func(b terminal.Endpoint) (Panes, error)
}

// Router is the review daemon's agents.Herdr and herdr.View over more than
// one destination of magnum's panes. Copies made by ForAgentNames share its
// destinations.
type Router struct {
	rt    *routes
	names herdrshim.Names
}

type routes struct {
	mu    sync.Mutex
	own   Dest
	dests map[string]*Dest
	last  map[string]lastSeen
	down  map[string]error
	o     RouterOptions
}

var (
	_ agents.Herdr       = (*Router)(nil)
	_ agents.NamedRouter = (*Router)(nil)
	_ agents.PaneRouter  = (*Router)(nil)
	_ agents.LeaderKeys  = (*Router)(nil)
	_ herdr.View         = (*Router)(nil)
)

// NewRouter is the Router over own, the daemon's binding, and the routed
// destination of each backend in routed at its place, which o.Open opens: one
// that cannot be opened is a Dest whose Err every call on it fails with, and
// the others go on.
func NewRouter(own Panes, routed map[string]terminal.Endpoint, o RouterOptions) *Router {
	rt := &routes{own: Dest{Binding: own.Binding, Panes: own}, dests: map[string]*Dest{}, last: map[string]lastSeen{},
		down: map[string]error{}, o: o}
	for b, at := range routed {
		d := &Dest{Backend: b, Binding: at, Err: errors.New("no stack opens it")}
		if o.Open != nil {
			d.Panes, d.Err = o.Open(at)
		}
		rt.dests[b] = d
	}
	return &Router{rt: rt}
}

// ForAgentNames is a copy of r whose stacks take their agents' names from n
// (agents.NamedRouter): each stack that names its agents from a registry
// (the bridge) gets the rows of its own panes, their ids as its server
// gives them.
func (r *Router) ForAgentNames(n herdrshim.Names) agents.Herdr {
	return &Router{rt: r.rt, names: n}
}

// Destinations are the destinations r drives, the own binding first, then
// the routed ones by backend.
func (r *Router) Destinations() []Dest {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	out := []Dest{r.rt.own}
	for _, b := range slices.Sorted(maps.Keys(r.rt.dests)) {
		out = append(out, *r.rt.dests[b])
	}
	return out
}

// Rebind opens the routed destination of backend anew at b (its stack's
// generation the next): a watch's move binds it before the registry
// records it, and a bound place that is gone is bound again.
func (r *Router) Rebind(backend string, b terminal.Endpoint) error {
	r.rt.mu.Lock()
	d, ok := r.rt.dests[backend]
	r.rt.mu.Unlock()
	if !ok || r.rt.o.Open == nil {
		return fmt.Errorf("magnum's panes are routed to no %s destination to bind again", backend)
	}
	p, err := r.rt.o.Open(b)
	nd := &Dest{Backend: backend, Binding: b, Gen: d.Gen + 1, Panes: p, Err: err}
	r.rt.mu.Lock()
	r.rt.dests[backend] = nd
	r.rt.mu.Unlock()
	return err
}

// dest is the destination of backend ("" the own binding).
func (r *Router) dest(backend string) (Dest, error) {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	if backend == "" {
		return r.rt.own, nil
	}
	d, ok := r.rt.dests[backend]
	if !ok {
		return Dest{}, fmt.Errorf("%w: magnum's panes are routed to no %s destination", terminal.ErrRoute, backend)
	}
	if d.Err != nil {
		return Dest{}, fmt.Errorf("the panes in %s: %w", d.Binding.Where(), d.Err)
	}
	return *d, nil
}

// PanesOf is the destination whose stack id names and the id as its server
// gives it (o, open, a reveal: their stack's Focuser and Locate).
func (r *Router) PanesOf(id string) (Dest, string, error) {
	backend, rest, err := terminal.Route(id)
	if err != nil {
		return Dest{}, "", err
	}
	d, err := r.dest(backend)
	return d, rest, err
}

// at is PanesOf with the stack bound to the router's names.
func (r *Router) at(id string) (agents.Herdr, Dest, string, error) {
	d, rest, err := r.PanesOf(id)
	if err != nil {
		return nil, Dest{}, "", err
	}
	return r.agentsOf(d), d, rest, nil
}

// forTarget is at for an agent's target: its pane's id, or its name, whose
// pane the registry's names give (a name is the own binding's when no row
// names it).
func (r *Router) forTarget(ctx context.Context, target string) (agents.Herdr, Dest, string, error) {
	if r.names != nil && !strings.Contains(target, ":") { // a name has none
		named, err := r.names(ctx)
		if err != nil {
			return nil, Dest{}, "", err
		}
		if i := slices.IndexFunc(named, func(n herdrshim.Named) bool { return n.Name == target }); i >= 0 {
			h, d, _, err := r.at(named[i].Pane)
			return h, d, target, err
		}
	}
	return r.at(target)
}

// namedHerdr is a stack that names its agents from a registry (the bridge).
type namedHerdr interface {
	ForNames(herdrshim.Names) *herdrshim.Shim
}

// agentsOf is d's stack bound to the router's names, the rows of d's panes
// alone, their ids as d's server gives them.
func (r *Router) agentsOf(d Dest) agents.Herdr {
	h := d.Panes.Agents
	nh, ok := h.(namedHerdr)
	if !ok || r.names == nil {
		return h
	}
	names := r.names
	return nh.ForNames(func(ctx context.Context) ([]herdrshim.Named, error) {
		all, err := names(ctx)
		if err != nil {
			return nil, err
		}
		var out []herdrshim.Named
		for _, n := range all {
			if b, rest, err := terminal.Route(n.Pane); err == nil && b == d.Backend {
				n.Pane = rest
				out = append(out, n)
			}
		}
		return out, nil
	})
}

// prefixer is the id d's ids carry in the layers.
func prefixer(d Dest) func(string) string {
	return func(id string) string { return terminal.Routed(d.Backend, id) }
}

func prefixPane(p herdr.Pane, at func(string) string) herdr.Pane {
	p.ID, p.WorkspaceID, p.TabID = at(p.ID), at(p.WorkspaceID), at(p.TabID)
	return p
}

func prefixAgent(a herdr.AgentInfo, at func(string) string) herdr.AgentInfo {
	a.PaneID, a.WorkspaceID, a.TabID = at(a.PaneID), at(a.WorkspaceID), at(a.TabID)
	return a
}

func prefixRead(rr herdr.ReadResult, at func(string) string) herdr.ReadResult {
	rr.PaneID, rr.WorkspaceID, rr.TabID = at(rr.PaneID), at(rr.WorkspaceID), at(rr.TabID)
	return rr
}

// addSnapshot adds s's workspaces, tabs, panes and agents to out, each id
// as at gives it.
func addSnapshot(out *herdr.Snapshot, s herdr.Snapshot, at func(string) string) {
	for _, w := range s.Workspaces {
		w.ID, w.ActiveTabID = at(w.ID), at(w.ActiveTabID)
		out.Workspaces = append(out.Workspaces, w)
	}
	for _, t := range s.Tabs {
		t.ID, t.WorkspaceID = at(t.ID), at(t.WorkspaceID)
		out.Tabs = append(out.Tabs, t)
	}
	for _, p := range s.Panes {
		out.Panes = append(out.Panes, prefixPane(p, at))
	}
	for _, a := range s.Agents {
		out.Agents = append(out.Agents, prefixAgent(a, at))
	}
}

// Snapshot is the own binding's snapshot, its error as it is, with each
// routed destination's added, its ids prefixed. A routed destination that
// cannot be listed never fails it: its prefix goes into the snapshot's
// Unlisted, so a pane of it is neither there nor gone to the snapshot's
// readers (herdr.Snapshot.Unknown), and the other destinations' watches go
// on (routedSnapshot).
func (r *Router) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	dests := r.Destinations()
	out, err := r.agentsOf(dests[0]).Snapshot(ctx)
	if err != nil {
		return herdr.Snapshot{}, err
	}
	for _, d := range dests[1:] {
		s, listed := r.routedSnapshot(ctx, d)
		if !listed {
			out.Unlisted = append(out.Unlisted, terminal.RoutePrefix(d.Backend))
		}
		addSnapshot(&out, s, prefixer(d))
	}
	return out, nil
}

// routedSnapshot is routed destination d's snapshot for Snapshot, and
// whether it could be listed. One that cannot adds nothing while no row of
// the registry holds an id of it: nothing of the daemon's is there. While a
// row does, it adds the last snapshot it gave since it was opened, if any,
// its panes neither gone nor new, for the counts and guards that read the
// snapshot as it was; its own PRs' calls fail and wait (Down says it), and
// the snapshot's readers leave its panes alone (Unlisted). A pane it could
// not list is never read as gone: when it answers again its bridge sees
// what changed (a restart: herdrshim.Shim.Restarts).
func (r *Router) routedSnapshot(ctx context.Context, d Dest) (herdr.Snapshot, bool) {
	err := d.Err
	var s herdr.Snapshot
	if err == nil {
		s, err = r.agentsOf(d).Snapshot(ctx)
	}
	if err == nil {
		r.rt.saw(d, s, nil)
		return s, true
	}
	last, ok := r.rt.saw(d, s, err)
	held := true
	if r.rt.o.Holds != nil {
		h, herr := r.rt.o.Holds(ctx, d.Backend)
		held = h || herr != nil
	}
	if !held || !ok {
		return herdr.Snapshot{}, false
	}
	return last, false
}

// lastSeen is a routed destination's last snapshot, of its generation gen.
type lastSeen struct {
	gen  int
	snap herdr.Snapshot
}

// saw records what d's list gave: its snapshot (err nil), or the error it
// is down with, and then the last snapshot of its generation, if any.
func (rt *routes) saw(d Dest, s herdr.Snapshot, err error) (herdr.Snapshot, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if err == nil {
		rt.last[d.Backend] = lastSeen{gen: d.Gen, snap: s}
		delete(rt.down, d.Backend)
		return s, true
	}
	rt.down[d.Backend] = err
	l, ok := rt.last[d.Backend]
	return l.snap, ok && l.gen == d.Gen
}

// Down is why each routed destination that could not be listed at the last
// snapshot is down, by backend: status and doctor say it.
func (r *Router) Down() map[string]error {
	r.rt.mu.Lock()
	defer r.rt.mu.Unlock()
	return maps.Clone(r.rt.down)
}

// WorkspaceCreate opens the workspace in the destination of the watch of
// the repository ctx names (ForRepo), the own binding's when it names none
// or its watch is not routed.
func (r *Router) WorkspaceCreate(ctx context.Context, o herdr.WorkspaceCreateOptions) (herdr.WorkspaceCreated, error) {
	var backend string
	if repo := RepoOf(ctx); repo != "" && r.rt.o.Repo != nil {
		backend = r.rt.o.Repo(repo)
	}
	d, err := r.dest(backend)
	if err != nil {
		return herdr.WorkspaceCreated{}, err
	}
	w, err := r.agentsOf(d).WorkspaceCreate(ctx, o)
	if err != nil {
		return w, err
	}
	at := prefixer(d)
	w.Workspace.ID, w.Workspace.ActiveTabID = at(w.Workspace.ID), at(w.Workspace.ActiveTabID)
	w.Tab.ID, w.Tab.WorkspaceID = at(w.Tab.ID), at(w.Tab.WorkspaceID)
	w.RootPane = prefixPane(w.RootPane, at)
	return w, nil
}

// WorkspaceClose closes the workspace in the stack its id names.
func (r *Router) WorkspaceClose(ctx context.Context, workspaceID string) error {
	h, _, id, err := r.at(workspaceID)
	if err != nil {
		return err
	}
	return h.WorkspaceClose(ctx, id)
}

// PaneSplit splits the pane in the stack its id names.
func (r *Router) PaneSplit(ctx context.Context, paneID string, o herdr.SplitOptions) (herdr.Pane, error) {
	h, d, id, err := r.at(paneID)
	if err != nil {
		return herdr.Pane{}, err
	}
	p, err := h.PaneSplit(ctx, id, o)
	return prefixPane(p, prefixer(d)), err
}

// PaneRename labels the pane in the stack its id names.
func (r *Router) PaneRename(ctx context.Context, paneID, label string) error {
	h, _, id, err := r.at(paneID)
	if err != nil {
		return err
	}
	return h.PaneRename(ctx, id, label)
}

// PaneRun types a line in the pane in the stack its id names.
func (r *Router) PaneRun(ctx context.Context, paneID, command string) error {
	h, _, id, err := r.at(paneID)
	if err != nil {
		return err
	}
	return h.PaneRun(ctx, id, command)
}

// PaneWaitOutput waits for output of the pane in the stack its id names.
func (r *Router) PaneWaitOutput(ctx context.Context, paneID string, o herdr.WaitOutputOptions) (herdr.OutputMatch, error) {
	h, d, id, err := r.at(paneID)
	if err != nil {
		return herdr.OutputMatch{}, err
	}
	m, err := h.PaneWaitOutput(ctx, id, o)
	at := prefixer(d)
	m.PaneID, m.Read = at(m.PaneID), prefixRead(m.Read, at)
	return m, err
}

// PaneRead reads the pane in the stack its id names.
func (r *Router) PaneRead(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	h, d, id, err := r.at(paneID)
	if err != nil {
		return herdr.ReadResult{}, err
	}
	rr, err := h.PaneRead(ctx, id, o)
	return prefixRead(rr, prefixer(d)), err
}

// PaneGet is the pane in the stack its id names.
func (r *Router) PaneGet(ctx context.Context, paneID string) (herdr.Pane, error) {
	h, d, id, err := r.at(paneID)
	if err != nil {
		return herdr.Pane{}, err
	}
	p, err := h.PaneGet(ctx, id)
	return prefixPane(p, prefixer(d)), err
}

// PaneSendKeys presses keys in the pane in the stack its id names.
func (r *Router) PaneSendKeys(ctx context.Context, paneID string, keys ...string) error {
	h, _, id, err := r.at(paneID)
	if err != nil {
		return err
	}
	return h.PaneSendKeys(ctx, id, keys...)
}

// PaneSendKeysToLeader presses keys in the pane in the stack its id names
// while process leader leads the pane's foreground right before them, as
// that stack checks it (agents.LeaderKeys: the bridge's); a stack that
// cannot check it (herdr's own client) gets no key, and the error is
// herdr's agent_not_ready.
func (r *Router) PaneSendKeysToLeader(ctx context.Context, paneID string, leader int, keys ...string) error {
	h, _, id, err := r.at(paneID)
	if err != nil {
		return err
	}
	lk, ok := h.(agents.LeaderKeys)
	if !ok {
		return &herdr.Error{Method: "pane.send_keys", Code: herdr.CodeAgentNotReady,
			Message: fmt.Sprintf("pane %s: its stack cannot check the leader of its foreground; no key pressed", paneID)}
	}
	return lk.PaneSendKeysToLeader(ctx, id, leader, keys...)
}

// PaneClose closes the pane in the stack its id names.
func (r *Router) PaneClose(ctx context.Context, paneID string) error {
	h, _, id, err := r.at(paneID)
	if err != nil {
		return err
	}
	return h.PaneClose(ctx, id)
}

// PaneProcessInfo is the processes of the pane in the stack its id names
// (herdr.View).
func (r *Router) PaneProcessInfo(ctx context.Context, paneID string) (herdr.ProcessInfo, error) {
	h, d, id, err := r.at(paneID)
	if err != nil {
		return herdr.ProcessInfo{}, err
	}
	pi, err := h.PaneProcessInfo(ctx, id)
	pi.PaneID = prefixer(d)(pi.PaneID)
	return pi, err
}

// WaitIdleShell waits for the shell of the pane in the stack its id names.
func (r *Router) WaitIdleShell(ctx context.Context, paneID string, timeout time.Duration) (herdr.ProcessInfo, error) {
	h, d, id, err := r.at(paneID)
	if err != nil {
		return herdr.ProcessInfo{}, err
	}
	pi, err := h.WaitIdleShell(ctx, id, timeout)
	pi.PaneID = prefixer(d)(pi.PaneID)
	return pi, err
}

// AgentStart starts the agent in the pane in the stack its id names.
func (r *Router) AgentStart(ctx context.Context, o herdr.AgentStartOptions) (herdr.AgentStarted, error) {
	h, d, id, err := r.at(o.PaneID)
	if err != nil {
		return herdr.AgentStarted{}, err
	}
	o.PaneID = id
	a, err := h.AgentStart(ctx, o)
	a.Agent = prefixAgent(a.Agent, prefixer(d))
	return a, err
}

// AgentPrompt prompts the agent target names (its pane or its name) in its
// stack.
func (r *Router) AgentPrompt(ctx context.Context, target, text string, wait *herdr.PromptWait) (herdr.AgentInfo, error) {
	h, d, t, err := r.forTarget(ctx, target)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	a, err := h.AgentPrompt(ctx, t, text, wait)
	return prefixAgent(a, prefixer(d)), err
}

// AgentRead reads the agent target names in its stack.
func (r *Router) AgentRead(ctx context.Context, target string, o herdr.ReadOptions) (herdr.ReadResult, error) {
	h, d, t, err := r.forTarget(ctx, target)
	if err != nil {
		return herdr.ReadResult{}, err
	}
	rr, err := h.AgentRead(ctx, t, o)
	return prefixRead(rr, prefixer(d)), err
}

// AgentRename names the agent target names in its stack.
func (r *Router) AgentRename(ctx context.Context, target, name string) error {
	h, _, t, err := r.forTarget(ctx, target)
	if err != nil {
		return err
	}
	return h.AgentRename(ctx, t, name)
}

// AgentSendKeys presses keys in the agent target names in its stack.
func (r *Router) AgentSendKeys(ctx context.Context, target string, keys ...string) error {
	h, _, t, err := r.forTarget(ctx, target)
	if err != nil {
		return err
	}
	return h.AgentSendKeys(ctx, t, keys...)
}

// phased is a stack whose prompts say when the text is sent (the bridge).
type phased interface {
	AgentPromptPhased(ctx context.Context, target, text string, wait *herdr.PromptWait, sent func()) (herdr.AgentInfo, error)
	AgentStopPromptPhased(ctx context.Context, target, text string, n herdrshim.StopNote) (stopped bool, err error)
}

// stopper is a stack whose agent at work stops its turn before a note.
type stopper interface {
	StopsToTell() bool
	AgentStopPrompt(ctx context.Context, target, text string) (stopped bool, err error)
}

// AgentPromptPhased is AgentPrompt that says when the text is sent, on a
// stack that does; on one that does not (herdr) the plain prompt, whose
// success the Manager takes as sent.
func (r *Router) AgentPromptPhased(ctx context.Context, target, text string, wait *herdr.PromptWait, sent func()) (herdr.AgentInfo, error) {
	h, d, t, err := r.forTarget(ctx, target)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	var a herdr.AgentInfo
	if p, ok := h.(phased); ok {
		a, err = p.AgentPromptPhased(ctx, t, text, wait, sent)
	} else {
		a, err = h.AgentPrompt(ctx, t, text, wait)
	}
	return prefixAgent(a, prefixer(d)), err
}

// StopsToTell is the own binding's: whether its agent at work stops before
// a note. The Manager asks each session's (StopsToTellAt).
func (r *Router) StopsToTell() bool {
	s, ok := r.agentsOf(r.Destinations()[0]).(stopper)
	return ok && s.StopsToTell()
}

// StopsToTellAt reports whether an agent at work in pane stops its turn
// before a note on its stack (agents.PaneRouter).
func (r *Router) StopsToTellAt(pane string) bool {
	h, _, _, err := r.at(pane)
	s, ok := h.(stopper)
	return err == nil && ok && s.StopsToTell()
}

// AgentStopPrompt is the stack's stop and note where its agent stops before
// one, else its plain prompt (nothing stopped).
func (r *Router) AgentStopPrompt(ctx context.Context, target, text string) (bool, error) {
	h, _, t, err := r.forTarget(ctx, target)
	if err != nil {
		return false, err
	}
	if s, ok := h.(stopper); ok {
		return s.AgentStopPrompt(ctx, t, text)
	}
	_, err = h.AgentPrompt(ctx, t, text, nil)
	return false, err
}

// AgentStopPromptPhased is AgentStopPrompt as n says (which background work
// it stops, when the note is sent), on a stack that does.
func (r *Router) AgentStopPromptPhased(ctx context.Context, target, text string, n herdrshim.StopNote) (bool, error) {
	h, _, t, err := r.forTarget(ctx, target)
	if err != nil {
		return false, err
	}
	if p, ok := h.(phased); ok {
		return p.AgentStopPromptPhased(ctx, t, text, n)
	}
	if s, ok := h.(stopper); ok {
		return s.AgentStopPrompt(ctx, t, text)
	}
	_, err = h.AgentPrompt(ctx, t, text, nil)
	return false, err
}

// hinter is a stack whose agents report their status through the pane.
type hinter interface{ HintBackend() string }

// HintBackendOf is the hint backend of the stack pane is in ("" on herdr
// and for an id no destination has: agents.PaneRouter).
func (r *Router) HintBackendOf(pane string) string {
	h, _, _, err := r.at(pane)
	if hb, ok := h.(hinter); err == nil && ok {
		return hb.HintBackend()
	}
	return ""
}

// counter is a stack that counts the restarts of its server.
type counter interface{ Restarts() herdrshim.Restart }

// RestartsOf is the last restart of the server of the stack pane is in
// that its bridge counted (agents.PaneRouter): none on herdr.
func (r *Router) RestartsOf(pane string) herdrshim.Restart {
	h, _, _, err := r.at(pane)
	if c, ok := h.(counter); err == nil && ok {
		return c.Restarts()
	}
	return herdrshim.Restart{}
}

// DestinationRestarts is the last restart each destination's bridge
// counted, the own binding's first: the engine says each once.
func (r *Router) DestinationRestarts() []DestRestart {
	var out []DestRestart
	for _, d := range r.Destinations() {
		dr := DestRestart{Backend: d.Backend, Binding: d.Binding, Gen: d.Gen}
		if c, ok := d.Panes.Agents.(counter); ok && d.Err == nil {
			dr.Restart = c.Restarts()
		}
		out = append(out, dr)
	}
	return out
}

// BackendName is the name of destination d's backend.
func (d Dest) BackendName() string { return cmp.Or(d.Backend, d.Binding.BackendName()) }

// route builds the untagged App's Router when a watch routes its review
// panes apart from the daemon's binding, or the registry still records a
// routed destination (routedPlaces): Panes.Agents is then the Router, which
// the agents manager binds to its names (wire). A routed destination that
// does not open is said, and its watch's rounds wait; the other watches go
// on.
func (a *App) route(ctx context.Context, log execx.Logger) error {
	places, err := routedPlaces(ctx, a.Store, a.Config)
	if err != nil || len(places) == 0 {
		return err
	}
	cfg, backends, st := a.Config, a.backends, a.Store
	a.Router = NewRouter(a.Panes, places, RouterOptions{
		Repo:  cfg.RepoPanesBackend,
		Holds: func(ctx context.Context, backend string) (bool, error) { return HoldsRouted(ctx, st, backend) },
		Open:  func(b terminal.Endpoint) (Panes, error) { return OpenPanesWith(cfg, b, log, backends) },
	})
	for _, d := range a.Router.Destinations()[1:] {
		if d.Err != nil {
			a.Logger.Warn("a routed destination of magnum's panes does not open: its watch's rounds wait", "where", d.Binding.Where(), "err", d.Err)
		}
	}
	a.Panes.Agents = a.Router
	return nil
}

// routedPlaces are the routed destinations an untagged App drives beside
// its own binding, by backend: each one a watch routes its panes to
// (config RoutedBackends), at the place the registry records for it
// (RecordedRouted: a watch's move binds it), else at the config's
// (ReviewPanesOn); and each one the registry still records that no watch
// selects any longer (a watch sent back: its move parks its rows there).
func routedPlaces(ctx context.Context, st *store.Store, cfg *config.Config) (map[string]terminal.Endpoint, error) {
	out := map[string]terminal.Endpoint{}
	for _, b := range []string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore} {
		rec, ok, err := RecordedRouted(ctx, st, b)
		if err != nil {
			return nil, err
		}
		if ok {
			out[b] = rec
		}
	}
	for _, b := range cfg.RoutedBackends() {
		if _, ok := out[b]; !ok {
			out[b] = cfg.ReviewPanesOn(b)
		}
	}
	return out, nil
}

// RecordedRouted is the bound place the registry records for the routed
// destination of backend (store.KVRoutedPanes): where its prefixed ids came
// from. False when it records none; a record that names no destination, or
// one of another backend, is an error: the ids could be any server's.
func RecordedRouted(ctx context.Context, st *store.Store, backend string) (terminal.Endpoint, bool, error) {
	key := store.KVRoutedPanes(backend)
	v, ok, err := st.GetKV(ctx, key)
	if err != nil || !ok {
		return terminal.Endpoint{}, false, err
	}
	b, err := ParsePanes(v)
	if err == nil && b.BackendName() != backend {
		err = fmt.Errorf("names backend %s", b.BackendName())
	}
	if err != nil {
		return terminal.Endpoint{}, false, fmt.Errorf("kv %s: %w", key, err)
	}
	return b, true, nil
}

// HoldsRouted reports whether a row of the registry holds an id of the
// routed destination of backend: one that carries its prefix
// (terminal.Route).
func HoldsRouted(ctx context.Context, st *store.Store, backend string) (bool, error) {
	byPR, err := st.HerdrIDsByPR(ctx)
	if err != nil {
		return false, err
	}
	for _, ids := range byPR {
		for _, id := range ids {
			if b, _, err := terminal.Route(id); err == nil && b == backend {
				return true, nil
			}
		}
	}
	return false, nil
}
