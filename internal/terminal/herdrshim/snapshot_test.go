package herdrshim_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

func snapshot(t *testing.T, ctx context.Context, s *herdrshim.Shim) herdr.Snapshot {
	t.Helper()
	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	return snap
}

func agentIn(snap herdr.Snapshot, pane string) (herdr.AgentInfo, bool) {
	i := slices.IndexFunc(snap.Agents, func(a herdr.AgentInfo) bool { return a.PaneID == pane })
	if i < 0 {
		return herdr.AgentInfo{}, false
	}
	return snap.Agents[i], true
}

func paneIn(t *testing.T, snap herdr.Snapshot, id string) herdr.Pane {
	t.Helper()
	i := slices.IndexFunc(snap.Panes, func(p herdr.Pane) bool { return p.ID == id })
	if i < 0 {
		t.Fatalf("the snapshot has no pane %s: %+v", id, snap.Panes)
	}
	return snap.Panes[i]
}

func namesOf(list ...herdrshim.Named) herdrshim.Names {
	return func(context.Context) ([]herdrshim.Named, error) { return list, nil }
}

// A pane runs an agent only while its foreground is not its shell: one the
// registry names (its name and kind), one whose program reports a known
// kind, or one whose foreground process is of a known kind, nobody's. A
// shell back in the foreground ends the agent at once, whatever its
// program's last status said, and the pane shows no agent and an unknown
// status (herdr's for a pane without one); so does a pane that runs some
// other program. The shim reads a foreground from List and Get where the
// backend shows it, else from Process: the agents are the same.
func TestAnAgentIsListedOnlyWhileItsProgramRuns(t *testing.T) {
	eachForeground(t, anAgentIsListedOnlyWhileItsProgramRuns)
}

func anAgentIsListedOnlyWhileItsProgramRuns(t *testing.T, r *rig) {
	t.Helper()
	g, p := r.open("talkable-11920", 6)
	judge, review, foreign, byProgram, stale, vim := p[0], p[1], p[2], p[3], p[4], p[5]
	s := r.shim.ForNames(namesOf(
		herdrshim.Named{Name: "mg-talkable-11920-judge", Kind: "codex", Pane: judge},
		herdrshim.Named{Name: "mg-talkable-11920-claude-review", Kind: "claude", Pane: review},
	))
	if snap := snapshot(t, r.ctx, s); len(snap.Agents) != 0 {
		t.Fatalf("idle shells list agents %+v, want none: no program runs yet", snap.Agents)
	}

	r.runs(judge, "codex", 5001, terminal.StatusWorking)
	r.fake.SetForeground(review, terminal.Proc{PID: 5002, Name: "node"})
	r.fake.SetStatus(review, "claude", terminal.StatusIdle)
	r.fake.SetForeground(foreign, terminal.Proc{PID: 5003, Name: "codex"})
	r.fake.SetForeground(byProgram, terminal.Proc{PID: 5004, Name: "node"})
	r.fake.SetStatus(byProgram, "claude", terminal.StatusBlocked)
	r.fake.SetStatus(stale, "claude", terminal.StatusWorking) // its program reported, and its shell is in the foreground
	r.fake.SetForeground(vim, terminal.Proc{PID: 5006, Name: "vim"})
	snap := snapshot(t, r.ctx, s)
	for _, want := range []herdr.AgentInfo{
		{PaneID: judge, Name: "mg-talkable-11920-judge", Agent: "codex", AgentStatus: herdr.StatusWorking},
		{PaneID: review, Name: "mg-talkable-11920-claude-review", Agent: "claude", AgentStatus: herdr.StatusIdle},
		{PaneID: foreign, Agent: "codex", AgentStatus: herdr.StatusUnknown},
		{PaneID: byProgram, Agent: "claude", AgentStatus: herdr.StatusBlocked},
	} {
		a, ok := agentIn(snap, want.PaneID)
		if !ok || a.Name != want.Name || a.Agent != want.Agent || a.AgentStatus != want.AgentStatus || a.WorkspaceID != g || a.TabID != g {
			t.Errorf("the agent in %s = %+v (listed %v), want %s of kind %s, %s, in %s", want.PaneID, a, ok, want.Name, want.Agent, want.AgentStatus, g)
		}
		if hp := paneIn(t, snap, want.PaneID); hp.Agent != want.Agent || hp.AgentStatus != want.AgentStatus {
			t.Errorf("pane %s shows agent %q %s, want %q %s", want.PaneID, hp.Agent, hp.AgentStatus, want.Agent, want.AgentStatus)
		}
	}
	for _, none := range []string{stale, vim} {
		if a, ok := agentIn(snap, none); ok {
			t.Errorf("pane %s lists the agent %+v, want none", none, a)
		}
		if hp := paneIn(t, snap, none); hp.Agent != "" || hp.AgentStatus != herdr.StatusUnknown {
			t.Errorf("pane %s shows agent %q %s, want none and unknown", none, hp.Agent, hp.AgentStatus)
		}
	}
	if len(snap.Agents) != 4 {
		t.Errorf("agents %+v, want the four", snap.Agents)
	}
	if got, err := s.PaneGet(r.ctx, judge); err != nil || got.Agent != "codex" || got.AgentStatus != herdr.StatusWorking {
		t.Errorf("PaneGet(judge) = %+v, %v; want its codex, working", got, err)
	}

	r.fake.SetForeground(judge) // codex ended; its last report still says working
	snap = snapshot(t, r.ctx, s)
	if a, ok := agentIn(snap, judge); ok {
		t.Fatalf("the judge's pane lists %+v after its program ended, want no agent", a)
	}
	if hp := paneIn(t, snap, judge); hp.Agent != "" || hp.AgentStatus != herdr.StatusUnknown {
		t.Fatalf("the judge's pane shows %q %s after its program ended, want none and unknown", hp.Agent, hp.AgentStatus)
	}
	if got, err := s.PaneGet(r.ctx, judge); err != nil || got.Agent != "" || got.AgentStatus != herdr.StatusUnknown {
		t.Fatalf("PaneGet(judge) = %+v, %v after its program ended; want no agent", got, err)
	}

	// Without names (New's own shim) an agent is listed by its program
	// alone, under no name.
	snap = snapshot(t, r.ctx, r.shim)
	if a, ok := agentIn(snap, review); !ok || a.Name != "" || a.Agent != "claude" {
		t.Fatalf("without names, review's pane lists %+v (%v), want claude under no name", a, ok)
	}
}

// An agent's status is its pane's, its program's own report: idle, working,
// blocked and done as they are, an error as idle, none or any other as
// unknown; in the snapshot's agent, its pane and PaneGet alike.
func TestAnAgentsStatusIsItsPanesStatus(t *testing.T) {
	for st, want := range map[terminal.Status]herdr.Status{
		terminal.StatusIdle: herdr.StatusIdle, terminal.StatusWorking: herdr.StatusWorking,
		terminal.StatusBlocked: herdr.StatusBlocked, terminal.StatusDone: herdr.StatusDone,
		terminal.StatusError: herdr.StatusIdle, "": herdr.StatusUnknown, terminal.StatusUnknown: herdr.StatusUnknown,
		"starting": herdr.StatusUnknown,
	} {
		r := newRig(t)
		_, p := r.open("talkable-1", 1)
		r.runs(p[0], "claude", 6001, st)
		snap := snapshot(t, r.ctx, r.shim)
		a, ok := agentIn(snap, p[0])
		got, err := r.shim.PaneGet(r.ctx, p[0])
		if !ok || a.AgentStatus != want || paneIn(t, snap, p[0]).AgentStatus != want || err != nil || got.AgentStatus != want {
			t.Errorf("status %q: agent %+v (%v), pane %s, PaneGet %s (%v); want %s", st, a, ok, paneIn(t, snap, p[0]).AgentStatus, got.AgentStatus, err, want)
		}
	}
}

// An agent carries the time of its pane's report (StatusAt), which the
// agents' manager reads against a prompt on a hint backend: the report that
// changed the status, a later one with it; zero on a backend that stamps
// none, as on herdr.
func TestAnAgentCarriesItsPanesReportTime(t *testing.T) {
	r := newRigWith(t, terminal.Traits{Splits: true, StatusTimes: true})
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "claude", 6001, terminal.StatusWorking)
	first, ok := agentIn(snapshot(t, r.ctx, r.shim), p[0])
	if !ok || first.StatusAt.IsZero() {
		t.Fatalf("agent %+v (%v), want its report's time", first, ok)
	}
	r.fake.SetStatus(p[0], "claude", terminal.StatusIdle)
	pane, err := r.fake.Get(r.ctx, p[0])
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := agentIn(snapshot(t, r.ctx, r.shim), p[0]); !a.StatusAt.Equal(pane.StatusAt) || !a.StatusAt.After(first.StatusAt) {
		t.Fatalf("agent's report time %s after the idle, want its pane's %s, past %s", a.StatusAt, pane.StatusAt, first.StatusAt)
	}

	plain := newRig(t)
	_, q := plain.open("talkable-2", 1)
	plain.runs(q[0], "claude", 6002, terminal.StatusWorking)
	if a, ok := agentIn(snapshot(t, plain.ctx, plain.shim), q[0]); !ok || !a.StatusAt.IsZero() {
		t.Fatalf("agent %+v (%v) on a backend that stamps no report, want no time", a, ok)
	}
}

// A blocked agent carries what its pane says it waits for, in the snapshot
// and in PaneGet, so its reader tells a lost login from a dialog; an agent
// that is no longer blocked carries none.
func TestABlockedAgentCarriesWhatItsPaneWaitsFor(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "claude", 6001, terminal.StatusWorking)
	look := func(want string) {
		t.Helper()
		snap := snapshot(t, r.ctx, r.shim)
		a, _ := agentIn(snap, p[0])
		got, err := r.shim.PaneGet(r.ctx, p[0])
		if err != nil || a.BlockKind != want || paneIn(t, snap, p[0]).BlockKind != want || got.BlockKind != want {
			t.Fatalf("block kind: agent %q, pane %q, PaneGet %q (%v); want %q", a.BlockKind, paneIn(t, snap, p[0]).BlockKind, got.BlockKind, err, want)
		}
	}
	r.fake.SetBlocked(p[0], "claude", herdr.BlockAuth)
	look(herdr.BlockAuth)
	r.fake.SetBlocked(p[0], "claude", "permission")
	look("permission")
	r.fake.SetStatus(p[0], "claude", terminal.StatusIdle)
	look("")
}

// A snapshot of 30 panes in 3 groups is one backend call, its List, where
// the List shows each pane's foreground (Rex, herdr-core); where it does not
// (herdr), it is 31: the List and one Process per pane, since an agent needs
// its foreground. The Names source is the registry, no backend call.
func TestASnapshotOfThirtyPanesIsOneListOrAProcessPerPaneMore(t *testing.T) {
	for _, c := range []struct {
		name   string
		hidden bool
		want   int
	}{{"the list shows the foreground", false, 0}, {"only Process shows the foreground", true, 30}} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			if c.hidden {
				r.readsNoForeground()
			}
			snapshotOfThirtyPanes(t, r, c.want)
		})
	}
}

func snapshotOfThirtyPanes(t *testing.T, r *rig, wantProcs int) {
	t.Helper()
	var all []string
	for i := range 3 {
		_, p := r.open(fmt.Sprintf("talkable-%d", i+1), 10)
		all = append(all, p...)
	}
	var named []herdrshim.Named
	for i, id := range all {
		if i%3 == 0 {
			r.runs(id, "claude", 7000+i, terminal.StatusWorking)
			named = append(named, herdrshim.Named{Name: fmt.Sprintf("mg-%d", i), Kind: "claude", Pane: id})
		}
	}
	s := r.shim.ForNames(namesOf(named...))
	n := len(r.fake.Calls())
	snap := snapshot(t, r.ctx, s)
	calls := methods(r.callsSince(n))
	lists, procs := 0, 0
	for _, m := range calls {
		switch m {
		case "List":
			lists++
		case "Process":
			procs++
		}
	}
	t.Logf("a snapshot of %d panes: %d backend calls (%d List, %d Process)", len(all), len(calls), lists, procs)
	if lists != 1 || procs != wantProcs || len(calls) != 1+wantProcs {
		t.Fatalf("a snapshot of 30 panes made the calls %v, want one List and %d Process", calls, wantProcs)
	}
	if len(snap.Panes) != 30 || len(snap.Workspaces) != 3 || len(snap.Tabs) != 3 || len(snap.Agents) != 10 {
		t.Fatalf("snapshot: %d panes, %d workspaces, %d tabs, %d agents; want 30, 3, 3, 10", len(snap.Panes), len(snap.Workspaces), len(snap.Tabs), len(snap.Agents))
	}
	for _, w := range snap.Workspaces {
		if w.PaneCount != 10 || w.TabCount != 1 || w.ActiveTabID != w.ID {
			t.Errorf("workspace %+v, want 10 panes in its one tab, its own id", w)
		}
	}
}

// Where the List shows some panes' foreground and not others', the shim
// asks Process of the others alone; PaneGet is one Get where the Get shows
// the pane's foreground, else a Get and its Process.
func TestTheShimAsksProcessOnlyOfAPaneWhoseForegroundTheListDoesNotShow(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 4)
	r.runs(p[1], "claude", 7101, terminal.StatusWorking)
	r.runs(p[2], "codex", 7102, terminal.StatusIdle)
	r.readsNoForeground(p[2], p[3])
	n := len(r.fake.Calls())
	snap := snapshot(t, r.ctx, r.shim)
	var asked []string
	for _, c := range r.callsSince(n) {
		asked = append(asked, c.Method+" "+c.Target)
	}
	slices.Sort(asked) // the Process calls run at once, in any order
	if want := []string{"List ", "Process " + p[2], "Process " + p[3]}; !slices.Equal(asked, want) {
		t.Fatalf("a snapshot whose list hides two foregrounds asked %q, want %q", asked, want)
	}
	if a, ok := agentIn(snap, p[1]); !ok || a.Agent != "claude" {
		t.Errorf("the pane whose list shows claude lists %+v (%v), want claude", a, ok)
	}
	if a, ok := agentIn(snap, p[2]); !ok || a.Agent != "codex" {
		t.Errorf("the pane whose Process shows codex lists %+v (%v), want codex", a, ok)
	}
	if len(snap.Agents) != 2 {
		t.Errorf("agents %+v, want two", snap.Agents)
	}
	for pane, want := range map[string][]string{p[1]: {"Get"}, p[2]: {"Get", "Process"}} {
		n := len(r.fake.Calls())
		if _, err := r.shim.PaneGet(r.ctx, pane); err != nil {
			t.Fatal(err)
		}
		if got := methods(r.callsSince(n)); !slices.Equal(got, want) {
			t.Errorf("PaneGet(%s) asked %v, want %v", pane, got, want)
		}
	}
}

// Ids are the backend's and labels only labels: two groups of one label are
// two workspaces, a pane labeled with another pane's id is not that pane,
// and the registry names an agent by its pane's id, never by a label.
func TestIdsAreTheBackendsAndLabelsOnlyLabels(t *testing.T) {
	r := newRig(t)
	g1, p1 := r.open("talkable-1", 1)
	g2, p2 := r.open("talkable-1", 1)
	for _, id := range []string{p1[0], p2[0]} {
		if err := r.fake.Label(r.ctx, id, "PR #1 judge"); err != nil {
			t.Fatal(err)
		}
	}
	_, p3 := r.open("other", 1)
	if err := r.fake.Label(r.ctx, p3[0], p1[0]); err != nil { // a label that reads as p1's id
		t.Fatal(err)
	}
	r.runs(p1[0], "codex", 8001, terminal.StatusIdle)
	r.runs(p3[0], "vim", 8003, terminal.StatusIdle)
	s := r.shim.ForNames(namesOf(herdrshim.Named{Name: "mg-judge", Kind: "codex", Pane: p1[0]}))
	snap := snapshot(t, r.ctx, s)
	ws := make([]string, 0, len(snap.Workspaces))
	for _, w := range snap.Workspaces {
		ws = append(ws, w.ID+"="+w.Label)
	}
	if want := []string{g1 + "=talkable-1", g2 + "=talkable-1", "g3=other"}; !slices.Equal(ws, want) {
		t.Fatalf("workspaces %v, want %v", ws, want)
	}
	ids := make([]string, 0, len(snap.Panes))
	for _, p := range snap.Panes {
		ids = append(ids, p.ID)
	}
	if want := []string{p1[0], p2[0], p3[0]}; !slices.Equal(ids, want) {
		t.Fatalf("pane ids %v, want the backend's %v", ids, want)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].PaneID != p1[0] || snap.Agents[0].Name != "mg-judge" {
		t.Fatalf("agents %+v, want mg-judge in %s alone", snap.Agents, p1[0])
	}
	created, err := r.shim.WorkspaceCreate(r.ctx, herdr.WorkspaceCreateOptions{Label: "talkable-1", Cwd: "/w"})
	if err != nil || created.Workspace.ID != "g4" || created.Tab.ID != "g4" || created.RootPane.ID != "p4" || created.RootPane.WorkspaceID != "g4" {
		t.Fatalf("WorkspaceCreate = %+v, %v; want the backend's ids g4 and p4", created, err)
	}
}

// A pane's title is the terminal's title, stripped of escapes (the namer
// reads TerminalTitleStripped), in the pane, its agent and PaneGet.
func TestATitleIsTheStrippedTerminalTitle(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 1)
	r.runs(p[0], "claude", 9001, terminal.StatusIdle)
	b := &titled{Fake: r.fake, title: "✳ Review the retry loop"}
	s := herdrshim.New(b, herdrshim.Options{Programs: programs, Clock: r.clock})
	snap := snapshot(t, r.ctx, s)
	a, _ := agentIn(snap, p[0])
	got, err := s.PaneGet(r.ctx, p[0])
	if paneIn(t, snap, p[0]).TerminalTitleStripped != b.title || a.TerminalTitleStripped != b.title || err != nil || got.TerminalTitleStripped != b.title {
		t.Fatalf("titles: pane %q, agent %q, PaneGet %q (%v); want %q", paneIn(t, snap, p[0]).TerminalTitleStripped, a.TerminalTitleStripped, got.TerminalTitleStripped, err, b.title)
	}
}

// A pane closed between the List and its Process is left out, and its
// workspace counts it no more; any other failure fails the snapshot, as a
// Names source that fails does (PaneGet too): an agent missing from a
// snapshot would read as lost.
func TestASnapshotFailsRatherThanLoseAnAgent(t *testing.T) {
	r := newRig(t)
	g, p := r.open("talkable-1", 2)
	r.readsNoForeground()
	ghost := &ghostPane{Fake: r.fake, pane: terminal.Pane{ID: "p99", Group: g}}
	snap := snapshot(t, r.ctx, herdrshim.New(ghost, herdrshim.Options{Clock: r.clock}))
	if len(snap.Panes) != 2 || snap.Workspaces[0].PaneCount != 2 {
		t.Fatalf("a pane gone before its Process: panes %+v, workspace %+v; want the two that are there", snap.Panes, snap.Workspaces[0])
	}

	r.fake.Fail("Process", fmt.Errorf("rex: %w", terminal.ErrTimeout))
	if _, err := r.shim.Snapshot(r.ctx); !herdr.IsTimeout(err) {
		t.Fatalf("a Process that timed out: Snapshot err = %v, want herdr's timeout", err)
	}
	r.fake.Fail("Process", nil)
	broken := errors.New("registry: database is locked")
	s := r.shim.ForNames(func(context.Context) ([]herdrshim.Named, error) { return nil, broken })
	if _, err := s.Snapshot(r.ctx); !errors.Is(err, broken) {
		t.Fatalf("names that fail: Snapshot err = %v, want the names' error", err)
	}
	if _, err := s.PaneGet(r.ctx, p[0]); !errors.Is(err, broken) {
		t.Fatalf("names that fail: PaneGet err = %v, want the names' error", err)
	}
}

// One pane's failure fails the snapshot in its own class, though the cancel
// it makes cuts the other panes' Process calls first in the panes' order: a
// stopped server reads as no server, never as a cancel.
func TestAnotherPanesFailureIsNotHiddenByTheCancelItMakes(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 3)
	b := &failsOne{unknownForeground: unknownForeground{Fake: r.fake}, pane: p[2],
		err: fmt.Errorf("rex: %w: %w: the server went", terminal.ErrUnavailable, terminal.ErrNoServer)}
	_, err := herdrshim.New(b, herdrshim.Options{Clock: r.clock}).Snapshot(r.ctx)
	if !herdr.NoServer(err) || errors.Is(err, context.Canceled) {
		t.Fatalf("Snapshot with %s's server gone and the others cut = %v, want no server and no cancel", p[2], err)
	}
	if got := b.cut.Load(); got != 2 {
		t.Fatalf("%d Process calls were cut by the cancel, want the other two: the test proves nothing", got)
	}
}

// A pane the registry names twice is named by its first Named.
func TestTheFirstNamedOfAPaneNamesIt(t *testing.T) {
	eachForeground(t, func(t *testing.T, r *rig) {
		t.Helper()
		_, p := r.open("talkable-1", 1)
		r.runs(p[0], "claude", 7201, terminal.StatusWorking)
		s := r.shim.ForNames(namesOf(herdrshim.Named{Name: "mg-talkable-1-judge", Kind: "claude", Pane: p[0]},
			herdrshim.Named{Name: "mg-talkable-1-review", Kind: "codex", Pane: p[0]}))
		if a, ok := agentIn(snapshot(t, r.ctx, s), p[0]); !ok || a.Name != "mg-talkable-1-judge" || a.Agent != "claude" {
			t.Fatalf("the agent of a pane named twice = %+v (%v), want its first name, mg-talkable-1-judge, a claude", a, ok)
		}
		if got, err := s.PaneGet(r.ctx, p[0]); err != nil || got.Agent != "claude" {
			t.Fatalf("PaneGet of a pane named twice = %+v, %v; want its first kind, claude", got, err)
		}
	})
}

// failsOne is a backend that reads no foreground with its List and whose
// Process of pane fails with err, at once, while every other pane's waits
// for its context to end (counted in cut).
type failsOne struct {
	unknownForeground
	pane string
	err  error
	cut  atomic.Int32
}

func (b *failsOne) Process(ctx context.Context, pane string) (terminal.Process, error) {
	if pane == b.pane {
		return terminal.Process{}, b.err
	}
	<-ctx.Done()
	b.cut.Add(1)
	return terminal.Process{}, fmt.Errorf("rex: %w", ctx.Err())
}

// ForNames gives a copy: the shim it was made from names no agent, and a
// Named without a name or a pane names nothing.
func TestForNamesLeavesItsShimAlone(t *testing.T) {
	r := newRig(t)
	_, p := r.open("talkable-1", 3)
	for i, id := range p {
		r.runs(id, "vim", 9100+i, terminal.StatusIdle)
	}
	s := r.shim.ForNames(namesOf(herdrshim.Named{Name: "mg-a", Kind: "claude", Pane: p[0]},
		herdrshim.Named{Kind: "shell", Pane: p[1]}, herdrshim.Named{Name: "mg-c", Kind: "codex"}))
	if snap := snapshot(t, r.ctx, s); len(snap.Agents) != 1 || snap.Agents[0].Name != "mg-a" {
		t.Fatalf("agents %+v, want mg-a alone", snap.Agents)
	}
	if snap := snapshot(t, r.ctx, r.shim); len(snap.Agents) != 0 {
		t.Fatalf("the shim ForNames copied lists %+v, want no agent", snap.Agents)
	}
}

// titled is a backend whose panes all have one title.
type titled struct {
	*terminaltest.Fake
	title string
}

// ghostPane is a backend whose List also lists a pane it no longer has.
type ghostPane struct {
	*terminaltest.Fake
	pane terminal.Pane
}

func (b *titled) List(ctx context.Context) (terminal.View, error) {
	v, err := b.Fake.List(ctx)
	for i := range v.Panes {
		v.Panes[i].Title = b.title
	}
	return v, err
}

func (b *titled) Get(ctx context.Context, pane string) (terminal.Pane, error) {
	p, err := b.Fake.Get(ctx, pane)
	p.Title = b.title
	return p, err
}

func (b *ghostPane) List(ctx context.Context) (terminal.View, error) {
	v, err := b.Fake.List(ctx)
	v.Panes = append(v.Panes, b.pane)
	return v, err
}
