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
	"slices"
	"strconv"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// kvMovedUnder marks a session (by id) that ParkReloading parked: its turn's
// next prompt resumes it (fixerToContinue). Any other session that is gone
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

// fixerToContinue is the session f's turn goes on in: the fixer's live one,
// or the one ParkReloading parked, resumed first (backAfterMove). A session
// that is still starting is a resume that never came up (a pane server that
// went away in it, a daemon that stopped), which is tried again.
func (r *Runtime) fixerToContinue(ctx context.Context, pr store.PR, f FixerContinue) (store.Session, error) {
	s, err := r.liveFixer(ctx, pr, f.Key, f.Role.Name)
	switch {
	case err != nil && !errors.Is(err, ErrFixerGone), err == nil && s.State != store.SessionStarting:
		return s, err
	}
	conversation, merr := r.movedUnder(ctx, pr, f)
	switch {
	case merr != nil:
		return store.Session{}, merr
	case conversation == "":
		return s, err
	}
	return r.backAfterMove(ctx, pr, f, conversation)
}

// movedUnder is the conversation of the fixer of f's turn that ParkReloading
// parked and no start brought back yet; "" for a fixer that ended any other
// way, or that has no conversation to resume. The rows of a resume that
// never came up (starting, or lost with no conversation of its own) are
// newer than the parked one and say nothing of it.
func (r *Runtime) movedUnder(ctx context.Context, pr store.PR, f FixerContinue) (string, error) {
	fail := func(err error) (string, error) { return "", fmt.Errorf("the fixer of %s: %w", f.Key, err) }
	sessions, err := r.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return fail(err)
	}
	var last store.Session
	for _, s := range slices.Backward(sessions) {
		cameUp := s.State != store.SessionStarting && (s.State != store.SessionLost || store.Deref(s.SessionID) != "")
		if s.Role == f.Role.Name && cameUp {
			last = s
			break
		}
	}
	if last.State != store.SessionParked {
		return "", nil
	}
	if v, ok, err := r.st.GetKV(ctx, kvMovedUnder(last.ID)); err != nil {
		return fail(err)
	} else if !ok || v != "1" {
		return "", nil
	}
	resume, err := r.mgr.ResumeID(ctx, pr.ID, agents.Role(f.Role.Name))
	switch {
	case err != nil:
		return fail(err)
	case resume != store.Deref(last.SessionID):
		return "", nil
	}
	return resume, nil
}

// backAfterMove resumes conversation, the fixer's of f's turn that
// ParkReloading parked (movedUnder), in a pane made with f.Env, and no
// other: a resume that fails starts no fresh fixer. A pane server that does
// not answer (herdr.ErrUnavailable) and a daemon that stops are a
// *WaitError: the next try resumes the same conversation.
func (r *Runtime) backAfterMove(ctx context.Context, pr store.PR, f FixerContinue, conversation string) (store.Session, error) {
	pane, err := r.fixerPane(ctx, pr, f.Key, f.Checkout, f.Env, f.Role)
	if err == nil {
		err = r.mgr.StartAgent(ctx, pr, f.Role, pane, conversation)
	}
	switch {
	case err != nil && ctx.Err() != nil:
		return store.Session{}, &WaitError{Who: "daemon", What: "it stops while the fixer is resumed after its checkout's move"}
	case errors.Is(err, herdr.ErrUnavailable):
		r.log.Warn("the pane server went away while a fixer was resumed after its checkout's move; it is tried again", "work", f.Work, "err", err)
		return store.Session{}, &WaitError{Who: WaitPaneServer, What: "it does not answer, so the fixer cannot be resumed after its checkout's move yet"}
	case err != nil:
		return store.Session{}, fmt.Errorf("the fixer of %s, parked for its checkout's move, could not be resumed: %w", f.Key, err)
	}
	return r.liveFixer(ctx, pr, f.Key, f.Role.Name)
}
