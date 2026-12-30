package agents

// The agents' scratch folders (DECISIONS "Agents' scratch work goes to a
// folder on the checkout's volume that magnum removes"; internal/scratch):
// every pane the Manager makes gets the folder of its checkout and role in
// the daemon's space (Deps.Scratch) as TMPDIR, and a Claude pane as
// CLAUDE_CODE_TMPDIR too; the end of a round or a fix cycle empties the
// folders of the PR's live panes whose agents are not at work and removes
// those no live session owns (TidyScratch); a retired session's folder goes
// with its retire; and the daemons' sweep removes the folders no starting,
// live or lost session owns (SweepScratch). Each of them first ends the
// Docker stacks an agent started in a folder it empties or removes
// (scratch_stacks.go).

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
)

// The events of the scratch folders: one removal's begin, its end, its
// failure and its end with the folder kept (a session took it since the
// removal decided on it, or another removal of it ran), and a path refused
// before anything was removed (info, info, warn, info, warn), each with the
// path, its size in bytes and what the removal did (empty, remove, sweep),
// never its contents; and a pane that gets no folder (warn: its agent writes
// its scratch where it did before).
const (
	EventScratchBegin   = "scratch.begin"
	EventScratchOK      = "scratch.ok"
	EventScratchFail    = "scratch.fail"
	EventScratchKept    = "scratch.kept"
	EventScratchRefused = "scratch.refused"
	EventScratchNone    = "scratch.none"
)

// scratchRetired are the states of a session whose agent no longer runs:
// its folder goes whole once no other session owns it.
var scratchRetired = []string{store.SessionParked, store.SessionClosed}

// scratchOwnerStates are the states of a session whose pane may still run:
// a sweep never removes its folder, whatever its age.
var scratchOwnerStates = []string{store.SessionStarting, store.SessionLive, store.SessionLost}

// withScratch is env with role's scratch folder in slotPath (Deps.Scratch's
// Dir, made there: Ensure) named as scratch.EnvDir and TMPDIR, and for a
// Claude pane as CLAUDE_CODE_TMPDIR; a variable the role's or its kind's env
// sets (Config.RoleEnv) keeps the operator's value, and scratch.EnvDir is
// always set. Without a space env is as it is; a folder that cannot be made
// leaves env as it is with one EventScratchNone warning, so the pane starts
// all the same. env itself is never changed.
func (m *Manager) withScratch(ctx context.Context, pr store.PR, role config.Role, slotPath string, env map[string]string) map[string]string {
	sp := m.d.Scratch
	if sp == nil {
		return env
	}
	dir, err := sp.Dir(slotPath, role.Name)
	if err == nil {
		err = sp.Ensure(dir)
	}
	if err != nil {
		m.event(ctx, m.prSubject(ctx, pr.ID), "warn", EventScratchNone,
			fmt.Sprintf("%s's pane gets no scratch folder, so its agent writes its scratch where it did before: %v", role.Name, err),
			map[string]any{"role": role.Name, "path": dir})
		return env
	}
	var own map[string]string
	if m.d.Config != nil {
		own = m.d.Config.RoleEnv(role)
	}
	out := make(map[string]string, len(env)+3)
	maps.Copy(out, env)
	for k, v := range scratch.Env(dir, role.AgentKind() == KindClaude) {
		if _, set := own[k]; !set || k == scratch.EnvDir {
			out[k] = v
		}
	}
	return out
}

// scratchDir is the scratch folder of session s: the one its pane env names
// (scratch.EnvDir), else the one its checkout and role give (a row StartAgent
// made for a pane whose env it did not record); "" without a space or a
// checkout.
func (m *Manager) scratchDir(s store.Session) string {
	sp := m.d.Scratch
	if sp == nil {
		return ""
	}
	if d := s.Env[scratch.EnvDir]; d != "" {
		return filepath.Clean(d)
	}
	cwd := store.Deref(s.Cwd)
	if cwd == "" {
		return ""
	}
	d, err := sp.Dir(cwd, s.Role)
	if err != nil {
		return ""
	}
	return d
}

// ensureScratch makes session s's folder when its row names one of the
// space's: a start in a pane whose folder an earlier session's retire
// removed finds it again. A failure is logged; the start goes on.
func (m *Manager) ensureScratch(ctx context.Context, s store.Session) {
	dir := m.scratchDir(s)
	if dir == "" || !m.d.Scratch.Owns(dir) {
		return
	}
	if err := m.d.Scratch.Ensure(dir); err != nil {
		m.logErr(ctx, err, "agents: the scratch folder of session %d: %v", s.ID, err)
	}
}

// scratchSteps records each step of a removal of pr's role's folder as an
// event of subject.
func (m *Manager) scratchSteps(ctx context.Context, subject, role string) scratch.Steps {
	return func(st scratch.Step) {
		data := map[string]any{"path": st.Path, "bytes": st.Bytes, "what": st.What}
		if role != "" {
			data["role"] = role
		}
		size := scratch.Human(st.Bytes)
		switch st.Phase {
		case scratch.PhaseBegin:
			m.event(ctx, subject, "info", EventScratchBegin, fmt.Sprintf("scratch %s of %s (%s)", st.What, st.Path, size), data)
		case scratch.PhaseOK:
			m.event(ctx, subject, "info", EventScratchOK, fmt.Sprintf("scratch %s of %s: %s freed", st.What, st.Path, size), data)
		case scratch.PhaseFail:
			data["error"] = st.Err.Error()
			m.event(ctx, subject, "warn", EventScratchFail, fmt.Sprintf("scratch %s of %s failed: %v", st.What, st.Path, st.Err), data)
		case scratch.PhaseKept:
			data["why"] = st.Err.Error()
			m.event(ctx, subject, "info", EventScratchKept, fmt.Sprintf("scratch %s of %s kept the folder: %v", st.What, st.Path, st.Err), data)
		case scratch.PhaseRefused:
			data["error"] = st.Err.Error()
			m.event(ctx, subject, "warn", EventScratchRefused, fmt.Sprintf("scratch %s of %s refused: %v", st.What, st.Path, st.Err), data)
		}
	}
}

// scratchOwners maps each folder of the space's to the sessions that own
// it: the starting, live and lost sessions of every PR, whose panes may
// still run (scratchOwnerStates).
func (m *Manager) scratchOwners(ctx context.Context) (map[string][]store.Session, error) {
	sessions, err := m.d.Store.SessionsInStates(ctx, scratchOwnerStates...)
	if err != nil {
		return nil, err
	}
	out := map[string][]store.Session{}
	for _, s := range sessions {
		if d := m.scratchDir(s); d != "" {
			out[d] = append(out[d], s)
		}
	}
	return out, nil
}

// scratchBusy reports, for a session, whether its agent is at work: a run
// of it pending, submitted or working, or herdr's last status of it working
// or blocked.
func (m *Manager) scratchBusy(ctx context.Context) (func(store.Session) bool, error) {
	runs, err := m.d.Store.ActiveRuns(ctx)
	if err != nil {
		return nil, err
	}
	at := map[int64]bool{}
	for _, r := range runs {
		if r.State != store.RunEnded && r.SessionID != nil {
			at[*r.SessionID] = true
		}
	}
	return func(s store.Session) bool {
		st := herdr.Status(store.Deref(s.AgentStatus))
		return at[s.ID] || st == herdr.StatusWorking || st == herdr.StatusBlocked
	}, nil
}

// TidyScratch tidies the scratch folders of pr's sessions at the end of a
// round, a local review round or a fix cycle: a folder whose owner (a
// starting, live or lost session of any PR) is at work stays as it is; one
// whose owners are all idle is emptied, keeping the directories a live
// process holds (scratch.Space.Empty), so the next round starts with an
// empty folder; one no such session owns (its sessions parked or closed) is
// removed whole. Each removal is a step with its begin and its end or
// failure (EventScratchBegin ...). The folders' generations are read before
// their owners: a folder a session takes after that read (scratch.Space.
// Ensure: a fresh session of the role in the same checkout) is kept
// (EventScratchKept). Without a space it does nothing.
func (m *Manager) TidyScratch(ctx context.Context, pr store.PR) error {
	sp := m.d.Scratch
	if sp == nil {
		return nil
	}
	sessions, err := m.d.Store.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return fmt.Errorf("agents: scratch of pr %d: %w", pr.Number, err)
	}
	gens := map[string]uint64{}
	for _, s := range sessions {
		if dir := m.scratchDir(s); dir != "" {
			gens[dir] = sp.Gen(dir)
		}
	}
	owners, err := m.scratchOwners(ctx)
	if err != nil {
		return fmt.Errorf("agents: scratch of pr %d: %w", pr.Number, err)
	}
	busy, err := m.scratchBusy(ctx)
	if err != nil {
		return fmt.Errorf("agents: scratch of pr %d: %w", pr.Number, err)
	}
	subject := m.prSubject(ctx, pr.ID)
	var errs []error
	var stacks stackPass
	seen := map[string]bool{}
	for _, s := range sessions {
		dir := m.scratchDir(s)
		if dir == "" || seen[dir] || !sp.Owns(dir) {
			continue
		}
		seen[dir] = true
		live := owners[dir]
		if slices.ContainsFunc(live, busy) {
			continue
		}
		m.endStacks(ctx, &stacks, subject, s.Role, dir) // scratch_stacks.go: before the files go
		if len(live) > 0 {
			errs = append(errs, sp.Empty(dir, gens[dir], m.scratchSteps(ctx, subject, s.Role)))
		} else {
			errs = append(errs, sp.Remove(dir, gens[dir], m.scratchSteps(ctx, subject, s.Role)))
		}
	}
	return errors.Join(errs...)
}

// KeepScratch copies what session id's agent wrote by hand since since in its
// scratch folder to the folder name of report folder reports (scratch.Space.Keep:
// the newest small text files, their secrets masked), for another agent to read once the
// folder is emptied. The session's folder is only read. Without a space, or
// for a session with no folder of it, or one that another session took since
// (a retired session's pool slot), it copies nothing.
func (m *Manager) KeepScratch(ctx context.Context, id int64, since time.Time, reports, name string) (scratch.Kept, error) {
	sp := m.d.Scratch
	if sp == nil {
		return scratch.Kept{}, nil
	}
	s, err := m.d.Store.SessionByID(ctx, id)
	if err != nil {
		return scratch.Kept{}, fmt.Errorf("agents: keep the scratch of session %d: %w", id, err)
	}
	dir := m.scratchDir(s)
	if dir == "" || !sp.Owns(dir) {
		return scratch.Kept{}, nil
	}
	owners, err := m.scratchOwners(ctx)
	if err != nil {
		return scratch.Kept{}, fmt.Errorf("agents: keep the scratch of session %d: %w", id, err)
	}
	if own := owners[dir]; len(own) != 1 || own[0].ID != id {
		return scratch.Kept{}, nil
	}
	kept, err := sp.Keep(dir, reports, name, since, scrub.Secrets)
	if err != nil {
		return kept, fmt.Errorf("agents: keep the scratch of session %d: %w", id, err)
	}
	return kept, nil
}

// dropScratch removes the folder of session s, which its retire just parked
// or closed, unless another starting, live or lost session owns it, or one
// takes it after the owners were read (its generation, read before them,
// moved: the removal keeps it). A failure is an event and a log line; the
// retire stands.
func (m *Manager) dropScratch(ctx context.Context, s store.Session) {
	sp := m.d.Scratch
	dir := m.scratchDir(s)
	if sp == nil || dir == "" || !sp.Owns(dir) {
		return
	}
	gen := sp.Gen(dir)
	owners, err := m.scratchOwners(ctx)
	if err != nil {
		m.logErr(ctx, err, "agents: the scratch folder of session %d stays: %v", s.ID, err)
		return
	}
	if slices.ContainsFunc(owners[dir], func(o store.Session) bool { return o.ID != s.ID }) {
		return
	}
	subject := m.prSubject(ctx, s.PRID)
	m.endStacks(ctx, &stackPass{}, subject, s.Role, dir) // scratch_stacks.go: before the files go
	if err := sp.Remove(dir, gen, m.scratchSteps(ctx, subject, s.Role)); err != nil {
		m.logErr(ctx, err, "agents: remove the scratch folder of session %d: %v", s.ID, err)
	}
}

// SweepScratch removes, in the space's roots (those of the folders of the
// starting, live and lost sessions and those of checkouts, the configured
// checkouts the caller lists), every folder no such session owns, this
// process does not hold and that is at least scratch.MinAge old: a folder
// left by a crash, a pane of a daemon before this one, a session retired
// while its removal failed. The daemons run it off their loops after their
// reconcile read the live panes, at their start and daily, on their own
// context: once ctx ended it removes no folder more, and a removal it began
// still records its end (its events are written past ctx). Nothing outside
// the roots is touched (a folder under the system's temp directory, a
// Claude temp folder outside them). Without a space it does nothing.
func (m *Manager) SweepScratch(ctx context.Context, checkouts []string) error {
	sp := m.d.Scratch
	if sp == nil {
		return nil
	}
	owners, err := m.scratchOwners(ctx)
	if err != nil {
		return fmt.Errorf("agents: scratch sweep: %w", err)
	}
	dirs := slices.Collect(maps.Keys(owners))
	slices.Sort(dirs)
	roots := sp.Roots(dirs)
	for _, c := range checkouts {
		if root, err := sp.Root(c); err == nil && !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	m.endOrphanStacks(ctx, roots, owners) // scratch_stacks.go: before the folders go
	keep := func(dir string) bool { return ctx.Err() != nil || len(owners[dir]) > 0 }
	return sp.Sweep(roots, keep, m.now(), m.scratchSteps(context.WithoutCancel(ctx), "", ""))
}

// ScratchSpace is the Manager's scratch space (Deps.Scratch; nil for none).
func (m *Manager) ScratchSpace() *scratch.Space { return m.d.Scratch }
