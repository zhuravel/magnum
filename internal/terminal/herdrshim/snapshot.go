package herdrshim

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// processWorkers bounds the Process calls a Snapshot has in flight at once:
// a pane's agent needs its foreground, and a backend that answers each call
// on its own (Rex) would otherwise take one round trip per pane in turn.
const processWorkers = 8

// Snapshot is the backend's List, each pane's Process and the agents they
// run: every group a workspace of one tab (its own id), every pane in its
// group's tab, and an agent wherever one runs (agentIn). A pane closed
// between the List and its Process is left out. Any other failure fails the
// whole snapshot, the Names source's too: a snapshot without an agent that
// runs would read as that agent lost.
func (s *Shim) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	v, err := s.b.List(ctx)
	if err != nil {
		return herdr.Snapshot{}, herdrError(onPane(mSnapshot), err)
	}
	procs, err := s.processes(ctx, v.Panes)
	if err != nil {
		return herdr.Snapshot{}, err
	}
	names, err := s.named(ctx)
	if err != nil {
		return herdr.Snapshot{}, err
	}
	count := map[string]int{}
	for _, p := range v.Panes {
		if _, ok := procs[p.ID]; ok {
			count[p.Group]++
		}
	}
	var snap herdr.Snapshot
	for i, g := range v.Groups {
		snap.Workspaces = append(snap.Workspaces, herdr.Workspace{ID: g.ID, Number: i + 1, Label: g.Label,
			PaneCount: count[g.ID], TabCount: 1, ActiveTabID: g.ID})
		snap.Tabs = append(snap.Tabs, herdr.Tab{ID: g.ID, WorkspaceID: g.ID, Number: 1, PaneCount: count[g.ID]})
	}
	for _, p := range v.Panes {
		pi, ok := procs[p.ID]
		if !ok {
			continue
		}
		a, runs := s.agentIn(p, pi, names)
		snap.Panes = append(snap.Panes, herdrPane(p, a, runs))
		if runs {
			snap.Agents = append(snap.Agents, a)
		}
	}
	return snap, nil
}

// PaneGet is the pane (Get) and the agent it runs, from its Process: an
// agent's kind and status, or none.
func (s *Shim) PaneGet(ctx context.Context, paneID string) (herdr.Pane, error) {
	p, err := s.b.Get(ctx, paneID)
	if err != nil {
		return herdr.Pane{}, herdrError(onPane(mGet), err)
	}
	pi, err := s.b.Process(ctx, paneID)
	if err != nil {
		return herdr.Pane{}, herdrError(onPane(mGet), err)
	}
	names, err := s.named(ctx)
	if err != nil {
		return herdr.Pane{}, err
	}
	a, runs := s.agentIn(p, pi, names)
	return herdrPane(p, a, runs), nil
}

// processes is the Process of each pane, at most processWorkers calls at
// once, by pane id; a pane gone by then is left out. The first other
// failure, in the panes' order, is the answer.
func (s *Shim) processes(ctx context.Context, panes []terminal.Pane) (map[string]terminal.Process, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make([]terminal.Process, len(panes))
	errs := make([]error, len(panes))
	slots := make(chan struct{}, processWorkers)
	var wg sync.WaitGroup
	for i, p := range panes {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			out[i], errs[i] = s.b.Process(ctx, p.ID)
			if errs[i] != nil && !errors.Is(errs[i], terminal.ErrGone) {
				cancel()
			}
		})
	}
	wg.Wait()
	got := make(map[string]terminal.Process, len(panes))
	var cut error
	for i, p := range panes {
		switch err := errs[i]; {
		case err == nil:
			got[p.ID] = out[i]
		case errors.Is(err, terminal.ErrGone):
		case errors.Is(err, context.Canceled) && ctx.Err() != nil:
			cut = err // the cancel of another pane's failure, or the caller's
		default:
			return nil, herdrError(onPane(mSnapshot), err)
		}
	}
	if cut != nil {
		return nil, herdrError(onPane(mSnapshot), cut)
	}
	return got, nil
}

// named is the registry's agents by pane: the first Named of a pane with a
// name; none without a Names source.
func (s *Shim) named(ctx context.Context) (map[string]Named, error) {
	if s.names == nil {
		return nil, nil
	}
	list, err := s.names(ctx)
	if err != nil {
		return nil, fmt.Errorf("herdrshim: the agents' names: %w", err)
	}
	out := make(map[string]Named, len(list))
	for _, n := range list {
		if _, ok := out[n.Pane]; !ok && n.Name != "" && n.Pane != "" {
			out[n.Pane] = n
		}
	}
	return out, nil
}

// agentIn is the agent pane p runs, false for none: none while its shell is
// in its foreground (pi, terminal.IdleShell), whatever its program last
// reported; else the agent names gives it, under that name and kind; else
// one nobody named, of the kind of p's program or of a process in its
// foreground (Options.Programs).
func (s *Shim) agentIn(p terminal.Pane, pi terminal.Process, names map[string]Named) (herdr.AgentInfo, bool) {
	if terminal.IdleShell(pi) {
		return herdr.AgentInfo{}, false
	}
	a := herdr.AgentInfo{PaneID: p.ID, WorkspaceID: p.Group, TabID: p.Group, AgentStatus: agentStatus(p.Status),
		Cwd: p.Cwd, ForegroundCwd: p.ForegroundCwd, TerminalTitleStripped: p.Title}
	if n, ok := names[p.ID]; ok {
		a.Name, a.Agent = n.Name, n.Kind
		return a, true
	}
	if k, ok := s.o.Programs[p.Program]; ok && p.Program != "" {
		a.Agent = k
		return a, true
	}
	for _, f := range pi.Foreground {
		if k, ok := s.o.Programs[f.Name]; ok && f.Name != "" {
			a.Agent = k
			return a, true
		}
	}
	return herdr.AgentInfo{}, false
}

// herdrPane is p as herdr lists it: its group its workspace and its tab,
// its title the terminal's stripped title, and the agent a it runs (its
// kind and status), else no agent and an unknown status.
func herdrPane(p terminal.Pane, a herdr.AgentInfo, runs bool) herdr.Pane {
	hp := shellPane(p)
	if runs {
		hp.Agent, hp.AgentStatus = a.Agent, a.AgentStatus
	}
	return hp
}

// shellPane is p as herdr lists a pane that runs no agent (a fresh shell).
func shellPane(p terminal.Pane) herdr.Pane {
	return herdr.Pane{ID: p.ID, WorkspaceID: p.Group, TabID: p.Group, Label: p.Label, Cwd: p.Cwd,
		ForegroundCwd: p.ForegroundCwd, TerminalTitleStripped: p.Title, AgentStatus: herdr.StatusUnknown}
}

// agentStatus is an agent's status from its pane's: idle, working, blocked
// and done as they are, an error as idle (the program ended its turn and
// waits), none and any other as unknown.
func agentStatus(st terminal.Status) herdr.Status {
	switch st {
	case terminal.StatusIdle, terminal.StatusWorking, terminal.StatusBlocked, terminal.StatusDone:
		return herdr.Status(st)
	case terminal.StatusError:
		return herdr.StatusIdle
	}
	return herdr.StatusUnknown
}
