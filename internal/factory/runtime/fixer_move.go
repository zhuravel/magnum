package runtime

// The fixer whose checkout the factory moves (a carry's merge, the daemon's
// merge of the parent: the copies' MoveFix). Claude Code reloads the
// checkout's project config while it runs, and the new head may bring
// another one, which a PR controls, so a live session that loaded it is
// parked before the checkout moves and resumed for the cycle's next turn,
// whose start decides again whether the config loads (AGENTS.md; DECISIONS
// "The factory parks a fixer that reloads the project config before its
// checkout moves").

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// kvMovedUnder marks a session (by id) that ParkReloading parked: its turn's
// next prompt resumes it (backAfterMove). Any other session that is gone
// ends its loop.
func kvMovedUnder(session int64) string {
	return "factory.fix.session." + strconv.FormatInt(session, 10) + ".moved_under"
}

// reloading are the live sessions of PR work work's fix row whose agent
// reloads the project config it loaded from the checkout while it runs
// (agents.Manager.ReloadsProject), with the row; none for a work whose row
// was never made.
func (r *Runtime) reloading(ctx context.Context, work int64) (store.PR, []store.Session, error) {
	pr, err := fixRowIn(ctx, r.st, work)
	if errors.Is(err, store.ErrNotFound) {
		return store.PR{}, nil, nil
	}
	if err != nil {
		return store.PR{}, nil, err
	}
	all, err := r.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return store.PR{}, nil, fmt.Errorf("the sessions of %s: %w", FixNode(work), err)
	}
	var out []store.Session
	for _, s := range all {
		if s.State == store.SessionLive && store.Deref(s.AgentName) != "" && r.mgr.ReloadsProject(ctx, s) {
			out = append(out, s)
		}
	}
	return pr, out, nil
}

// FixReloads are the agent kinds of PR work work's live sessions that reload
// the checkout's project config while they run.
func (r *Runtime) FixReloads(ctx context.Context, work int64) (kinds []string, err error) {
	_, sessions, err := r.reloading(ctx, work)
	for _, s := range sessions {
		kinds = append(kinds, store.Deref(s.AgentKind))
	}
	return kinds, err
}

// ParkReloading parks, before the checkout of PR work work moves to another
// head, its live sessions that reload the project config (reloading), their
// conversations kept (agents.Manager.ParkSessions), and answers their roles.
// A session at work, or one that does not quit, is agents.ErrBusy: the
// checkout must not move under it. ContinueFixer resumes a fixer parked so.
func (r *Runtime) ParkReloading(ctx context.Context, work int64) (roles []string, err error) {
	pr, sessions, err := r.reloading(ctx, work)
	if err != nil || len(sessions) == 0 {
		return nil, err
	}
	ids := make([]int64, len(sessions))
	for i, s := range sessions {
		ids[i] = s.ID
		if err := r.st.SetKV(ctx, kvMovedUnder(s.ID), "1"); err != nil { // before the park: a crash after it still resumes
			return nil, fmt.Errorf("the sessions of %s: %w", FixNode(work), err)
		}
	}
	parked, err := r.mgr.ParkSessions(ctx, pr, ids)
	for _, s := range parked {
		roles = append(roles, s.Role)
	}
	return roles, err
}

// backAfterMove resumes the fixer of f's turn that ParkReloading parked, in
// a pane made with f.Env, its conversation and no other: gone (the error of
// a fixer with no live session) for one that ended any other way, or that
// has no conversation to resume.
func (r *Runtime) backAfterMove(ctx context.Context, pr store.PR, f FixerContinue, gone error) (store.Session, error) {
	last, ok := r.newestSession(ctx, pr.ID, f.Role.Name)
	if !ok || last.State != store.SessionParked {
		return store.Session{}, gone
	}
	if v, ok, err := r.st.GetKV(ctx, kvMovedUnder(last.ID)); err != nil {
		return store.Session{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	} else if !ok || v != "1" {
		return store.Session{}, gone
	}
	resume, err := r.mgr.ResumeID(ctx, pr.ID, agents.Role(f.Role.Name))
	switch {
	case err != nil:
		return store.Session{}, fmt.Errorf("the fixer of %s: %w", f.Key, err)
	case resume == "" || resume != store.Deref(last.SessionID):
		return store.Session{}, gone
	}
	pane, err := r.fixerPane(ctx, pr, f.Key, f.Checkout, f.Env, f.Role)
	if err == nil {
		err = r.mgr.StartAgent(ctx, pr, f.Role, pane, resume)
	}
	switch {
	case err != nil && ctx.Err() != nil:
		return store.Session{}, &WaitError{Who: "daemon", What: "it stops while the fixer is resumed after its checkout's move"}
	case err != nil:
		return store.Session{}, fmt.Errorf("the fixer of %s, parked for its checkout's move, could not be resumed: %w", f.Key, err)
	}
	return r.liveFixer(ctx, pr, f.Key, f.Role.Name)
}
