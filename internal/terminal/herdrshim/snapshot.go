package herdrshim

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sync"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// processWorkers bounds the Process calls a Snapshot has in flight at once:
// a pane's agent needs its foreground, and a backend that answers each call
// on its own would otherwise take one round trip per pane in turn.
const processWorkers = 8

// Snapshot is the backend's List and the agents its panes run: every group
// a workspace of one tab (its own id), every pane in its group's tab, and an
// agent wherever one runs (agentIn). A pane's foreground is the List's where
// the backend reads it there (Rex, herdr-core: terminal.Foreground.Known),
// else its Process (herdr), so a List that shows every foreground is the
// one backend call. A pane closed between the List and its Process is left
// out. Any other failure fails the whole snapshot, the Names source's too: a
// snapshot without an agent that runs would read as that agent lost.
func (s *Shim) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	from := s.listing()
	v, err := s.b.List(ctx)
	if err != nil {
		return herdr.Snapshot{}, herdrError(onPane(mSnapshot), err)
	}
	procs, err := s.foregrounds(ctx, v.Panes)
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
	s.see(v, namedPanes(snap.Agents), from, s.o.Clock.Now()) // restart.go: a restart this List shows counts
	return snap, nil
}

// PaneGet is the pane (Get) and the agent it runs, from its foreground (the
// Get's where the backend reads it there, else its Process): an agent's kind
// and status, or none. It alone says that an agent reports no status where
// Send needs one (herdr.Pane.NoStatus).
func (s *Shim) PaneGet(ctx context.Context, paneID string) (herdr.Pane, error) {
	p, err := s.b.Get(ctx, paneID)
	if err != nil {
		return herdr.Pane{}, herdrError(onPane(mGet), err)
	}
	fg := listed(p.Foreground)
	if !p.Foreground.Known {
		pi, err := s.b.Process(ctx, paneID)
		if err != nil {
			return herdr.Pane{}, herdrError(onPane(mGet), err)
		}
		fg = processed(pi)
	}
	names, err := s.named(ctx)
	if err != nil {
		return herdr.Pane{}, err
	}
	a, runs := s.agentIn(p, fg, names)
	hp := herdrPane(p, a, runs)
	hp.NoStatus = runs && p.Status == "" && s.b.Traits().SendsOnlyAtRest
	return hp, nil
}

// foreground is what the shim knows of a pane's foreground: whether the
// backend showed one at all (herdr-core shows none for a moment after a
// terminal starts), whether its shell alone runs there
// (terminal.IdleShell), and the names of what runs: each process's name as
// the system has it, and the base name of the first argument each was
// started with (a native Claude Code's process is named by its version,
// 2.1.336, and started as claude).
type foreground struct {
	known bool
	shell bool
	names []string
}

// listed is the foreground a List or a Get shows: its leader's name and its
// argv0's base name.
func listed(f terminal.Foreground) foreground {
	return foreground{known: f.Known, shell: f.Shell, names: []string{f.Name, argv0Name(f.Argv0)}}
}

// processed is the foreground a Process shows: every process's name and its
// argv0's base name.
func processed(pi terminal.Process) foreground {
	f := foreground{shell: terminal.IdleShell(pi), known: len(pi.Foreground) > 0}
	for _, q := range pi.Foreground {
		f.names = append(f.names, q.Name)
		if len(q.Argv) > 0 {
			f.names = append(f.names, argv0Name(q.Argv[0]))
		}
	}
	return f
}

// argv0Name is the base name of a process's first argument ("" for none).
func argv0Name(argv0 string) string {
	if argv0 == "" {
		return ""
	}
	return path.Base(argv0)
}

// runs reports whether a program of kind runs in foreground fg: a process
// there has kind as its name or its argv0's base name (isKind).
func (s *Shim) runs(fg foreground, kind string) bool {
	if !fg.known || fg.shell {
		return false
	}
	return slices.ContainsFunc(fg.names, func(n string) bool { return s.isKind(n, kind) })
}

// isKind reports whether name, a process's or a program's, is of kind: the
// kind itself, or a name Options.Programs maps to it.
func (s *Shim) isKind(name, kind string) bool {
	return name != "" && kind != "" && (name == kind || s.o.Programs[name] == kind)
}

// foregrounds is each pane's foreground by pane id: the List's where it
// shows it, else the pane's Process (processes), asked of those panes
// alone; a pane gone by its Process is left out.
func (s *Shim) foregrounds(ctx context.Context, panes []terminal.Pane) (map[string]foreground, error) {
	out := make(map[string]foreground, len(panes))
	var ask []terminal.Pane
	for _, p := range panes {
		if p.Foreground.Known {
			out[p.ID] = listed(p.Foreground)
		} else {
			ask = append(ask, p)
		}
	}
	if len(ask) == 0 {
		return out, nil
	}
	procs, err := s.processes(ctx, ask)
	if err != nil {
		return nil, err
	}
	for id, pi := range procs {
		out[id] = processed(pi)
	}
	return out, nil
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

// agentIn is the agent pane p runs, false for none, its status and the
// time of the report that set it (StatusAt) the pane's: none while its
// shell is in its foreground (fg), whatever its program last reported; else the
// agent names gives it, under that name and kind (a row still starting only
// where its kind runs in a foreground the backend showed: a fresh pane whose
// foreground is not known yet, or one that runs another program, is not the
// agent a start launched); else one nobody named, of the kind of p's program
// or of a process in its foreground (Options.Programs).
func (s *Shim) agentIn(p terminal.Pane, fg foreground, names map[string]Named) (herdr.AgentInfo, bool) {
	if fg.shell {
		return herdr.AgentInfo{}, false
	}
	a := herdr.AgentInfo{PaneID: p.ID, WorkspaceID: p.Group, TabID: p.Group, AgentStatus: agentStatus(p.Status),
		StatusAt: p.StatusAt, Cwd: p.Cwd, ForegroundCwd: p.ForegroundCwd, TerminalTitleStripped: p.Title}
	if p.Status == terminal.StatusBlocked {
		a.BlockKind = p.Kind
	}
	if n, ok := names[p.ID]; ok && (!n.Starting || s.runs(fg, n.Kind)) {
		a.Name, a.Agent = n.Name, n.Kind
		return a, true
	}
	if k, ok := s.o.Programs[p.Program]; ok && p.Program != "" {
		a.Agent = k
		return a, true
	}
	for _, name := range fg.names {
		if k, ok := s.o.Programs[name]; ok && name != "" {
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
		hp.Agent, hp.AgentStatus, hp.BlockKind = a.Agent, a.AgentStatus, a.BlockKind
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
