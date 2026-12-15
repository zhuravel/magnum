package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// EventLeftoversEnd (warn) is recorded before EndLeftovers' first signal:
// the role, the pane, the run and the processes it ends (pid, pgid and
// name of each, never argv). The round that asked records what came of it
// (the pipeline's round.leftovers_ended, or its warning).
const EventLeftoversEnd = "pr.leftovers_end"

// leftoverShells are the shells (ps's comm, a login shell's "-" left out)
// whose processes under an agent EndLeftovers ends: what a claude agent's
// Bash tool runs its commands in, background ones included. Any other
// child of the agent (an MCP server, a helper) is left alone.
var leftoverShells = []string{"sh", "bash", "zsh", "dash", "fish", "ksh", "tcsh", "csh"}

// EndLeftovers ends the processes the agent of run's session left running
// in its pane once its round could not stop its background work (the
// pipeline's round.endLeftovers): the shells the agent's own process
// started (its children named in leftoverShells) and every process under
// them. The agent is the pane's foreground leader, which must run under
// the pane's shell. Never the agent itself, its other children, the pane's
// shell or a process outside the pane's tree: SIGTERM goes to the process
// group such a shell leads when every process of that group is one to end,
// else to each process alone (EventLeftoversEnd first). It returns how
// many processes it signalled.
//
// It ends nothing (0, nil) for a run without a live agent session, a pane
// herdr no longer shows (or shows with another agent: beforeKeys), an idle
// shell, or a session with another run in flight; and nothing, with the
// error, when herdr or the process table cannot say.
func (m *Manager) EndLeftovers(ctx context.Context, run store.Run) (int, error) {
	if run.SessionID == nil {
		return 0, nil
	}
	s, err := m.d.Store.SessionByID(ctx, *run.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("agents: end the leftovers of %s: %w", run.ID, err)
	}
	pane := store.Deref(s.HerdrPaneID)
	if s.State != store.SessionLive || !m.isAgentSession(s) || pane == "" {
		return 0, nil
	}
	if busy, err := m.otherRunInFlight(ctx, s.ID, run.ID); err != nil || busy {
		return 0, err
	}
	if gone, err := m.beforeKeys(ctx, s, pane); gone || err != nil {
		return 0, err
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	switch {
	case isGone(err):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("agents: end the leftovers of %s: read pane %s: %w", s.Role, pane, err)
	case pi.ShellPID <= 1: // pid 1 would make every process the pane's
		return 0, nil
	}
	table, err := m.processTable(ctx, 0)
	if err != nil {
		return 0, fmt.Errorf("agents: end the leftovers of %s: %w", s.Role, err)
	}
	agent, ok := leader(table, pi)
	if !ok {
		return 0, nil // an idle shell, or a leader not under it
	}
	ends := leftovers(table, agent)
	if len(ends) == 0 {
		return 0, nil
	}
	m.event(ctx, m.prSubject(ctx, s.PRID), "warn", EventLeftoversEnd,
		fmt.Sprintf("%s: its agent (pid %d) left %d processes running after run %s in pane %s (the shells it started and what runs under them): "+
			"SIGTERM to them, never the agent", s.Role, agent.PID, len(ends), run.ID, pane),
		map[string]any{"role": s.Role, "pane": pane, "run": run.ID, "agent": agent.PID, "tree": ends})
	return len(ends), m.endProcesses(table, ends)
}

// otherRunInFlight reports whether a run of session sessionID other than
// runID is in flight (pending, submitted or working): its processes are
// that run's.
func (m *Manager) otherRunInFlight(ctx context.Context, sessionID int64, runID string) (bool, error) {
	runs, err := m.d.Store.ActiveRuns(ctx)
	if err != nil {
		return false, fmt.Errorf("agents: end leftovers: the runs in flight: %w", err)
	}
	return slices.ContainsFunc(runs, func(r store.Run) bool {
		return r.ID != runID && r.SessionID != nil && *r.SessionID == sessionID && r.State != store.RunEnded
	}), nil
}

// leader is the pane's foreground leader in table (pi.ForegroundPGID, the
// group's own process), when it runs under the pane's shell.
func leader(table []execx.Process, pi herdr.ProcessInfo) (execx.Process, bool) {
	i := slices.IndexFunc(table, func(p execx.Process) bool { return p.PID == pi.ForegroundPGID && p.PGID == p.PID && !p.Zombie })
	if i < 0 || !slices.ContainsFunc(execx.Descendants(table, pi.ShellPID), func(p execx.Process) bool { return p.PID == table[i].PID }) {
		return execx.Process{}, false
	}
	return table[i], true
}

// leftovers are the processes of table to end under agent: its children
// that are shells (leftoverShells) and everything under them (none of
// them the agent or its parent), no zombie, no row without its start.
func leftovers(table []execx.Process, agent execx.Process) []execx.Process {
	var out []execx.Process
	add := func(p execx.Process) {
		if p.Zombie || p.Start == "" || slices.ContainsFunc(out, p.Same) {
			return
		}
		out = append(out, p)
	}
	for _, c := range table {
		if c.PPID != agent.PID || !slices.Contains(leftoverShells, strings.TrimPrefix(c.Name, "-")) {
			continue
		}
		add(c)
		for _, d := range execx.Descendants(table, c.PID) {
			add(d)
		}
	}
	return out
}

// endProcesses sends SIGTERM to ends: to each process group every running
// process of which is among ends (so never the agent's group, the agent
// being no end; never group 0 or 1, whose signal reaches every process),
// and to each other process alone. A process already gone (ESRCH) is no
// failure.
func (m *Manager) endProcesses(table, ends []execx.Process) error {
	var errs []error
	grouped := map[int]bool{}
	for _, p := range ends {
		g := p.PGID
		if grouped[g] || g <= 1 || slices.ContainsFunc(table, func(q execx.Process) bool {
			return q.PGID == g && !q.Zombie && !slices.ContainsFunc(ends, q.Same)
		}) {
			continue
		}
		grouped[g] = true
		if err := m.signal(-g, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, fmt.Errorf("signal process group %d: %w", g, err))
		}
	}
	for _, p := range ends {
		if grouped[p.PGID] {
			continue
		}
		if err := m.signal(p.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, fmt.Errorf("signal %s (pid %d): %w", p.Name, p.PID, err))
		}
	}
	return errors.Join(errs...)
}
