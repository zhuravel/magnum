package runtime

// The runtime's part of a move of the factory's panes to another
// destination (the engine's panes_move.go drives it): each server numbers
// its own ids, so the agents store's ids are good only in the panes the
// runtime drives (Deps.Binding, the store's record). Before the record
// names the new destination, every row's sessions are parked there
// (ParkForMove) and their ids forgotten (ForgetPanes); the next daemon,
// on the new destination, resumes each conversation when its stage, a
// talk or the fix lane needs it, as after any park.

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// ParkForMove parks, in the panes the runtime drives, the sessions of
// every row of the agents store that records an id of them: a task's
// roles, its liaison, a PR's fixer. Each row's sessions are first rebound
// to the panes that hold their conversations (agents.Manager.Recover: a
// server that started again since the daemon's start restored its panes
// under new ids), then parked, and their retired panes closed. A row it
// may not park keeps its sessions as they are, and held names the first
// one and why ("PR-12345's liaison: you are in its pane"): you in one of
// its panes (operatorOn), a talk at work on a liaison, an agent at work or
// a park that failed; the rows it could park are parked all the same, so
// the next try finds less to do. err is the panes not answering, asked
// before any row is touched (a server that does not run is herdr.NoServer:
// herdr restores its agents when it starts, and the move parks them then),
// a server that stopped meanwhile, or a store that cannot be read. With no
// id recorded there is nothing to park and the panes are not asked. It
// never stops a server, and closes only the groups its rows record.
func (r *Runtime) ParkForMove(ctx context.Context) (held string, err error) {
	ids, err := r.st.PRsWithHerdrIDs(ctx)
	if err != nil {
		return "", fmt.Errorf("the agents store's rows: %w", err)
	}
	if len(ids) == 0 {
		return "", nil
	}
	if _, err := r.d.Herdr.Snapshot(ctx); err != nil {
		return "", err
	}
	for _, id := range ids {
		pr, err := r.st.PRByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("the agents store's row %d: %w", id, err)
		}
		why, err := r.parkRowForMove(ctx, pr)
		if err != nil && (ctx.Err() != nil || noServer(err)) {
			return "", err
		}
		if why != "" && held == "" {
			held = r.rowWhose(ctx, pr) + ": " + why
		}
	}
	return held, nil
}

// parkRowForMove parks row pr's sessions for a move and says why it did not
// ("" = parked): a talk at work on a liaison's row (talkLock, callLock: Park does not
// wait for a Talk), you in one of its panes, or what the recovery, the park
// or the close of its retired panes refused, whose error it returns too.
func (r *Runtime) parkRowForMove(ctx context.Context, pr store.PR) (string, error) {
	if task, ok := LiaisonTask(pr.NodeID); ok {
		tl := r.talkLock(task)
		if !tl.TryLock() {
			return "a talk is at work in its pane", nil
		}
		defer tl.Unlock()
	}
	if repo, number, ok := CallPR(pr.NodeID); ok {
		cl := r.callLock(CallKey(repo, number))
		if !cl.TryLock() {
			return "a talk is at work in its pane", nil
		}
		defer cl.Unlock()
	}
	sessions, err := r.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return "its sessions cannot be read: " + err.Error(), err
	}
	for _, s := range sessions {
		if (s.State == store.SessionStarting || s.State == store.SessionLive) && r.operatorOn(ctx, pr, s.Role) {
			return "you are in its pane", nil
		}
	}
	_, err = r.mgr.Recover(ctx, pr)
	if err == nil {
		err = r.mgr.Park(ctx, pr)
	}
	if err == nil {
		err = r.mgr.CloseRetiredPanes(ctx, pr)
	}
	if err != nil {
		return err.Error(), err
	}
	return "", nil
}

// rowWhose names row pr in a move's words: its task's key for a task's
// row, "<key>'s liaison", "the fixer of <owner/name#N>", "the call
// liaison of <owner/name#N>", else its node id.
func (r *Runtime) rowWhose(ctx context.Context, pr store.PR) string {
	if id, ok := OwnerTask(pr.NodeID); ok {
		return r.keyOf(ctx, id)
	}
	if id, ok := LiaisonTask(pr.NodeID); ok {
		return r.keyOf(ctx, id) + "'s liaison"
	}
	if _, ok := FixWorkOf(pr.NodeID); ok && store.Deref(pr.Title) != "" {
		return "the fixer of " + store.Deref(pr.Title)
	}
	if repo, number, ok := CallPR(pr.NodeID); ok {
		return "the call liaison of " + CallKey(repo, number)
	}
	return pr.NodeID
}

// ForgetPanes forgets every id the agents store records of the panes the
// runtime drives (store.Store.ForgetHerdrIDs: a live session becomes lost
// and resumes by its conversation; a parked one stays parked), once
// ParkForMove parked them: the move's step before the new destination is
// recorded. It returns how many sessions forgot theirs.
func (r *Runtime) ForgetPanes(ctx context.Context) (int64, error) {
	n, err := r.st.ForgetHerdrIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("forget the ids of the factory's panes: %w", err)
	}
	return n, nil
}

// noServer reports whether err says that no server runs where the panes
// are: herdr's (herdr.NoServer, which the bridge's errors take the shape
// of) or the contract's class.
func noServer(err error) bool { return herdr.NoServer(err) || errors.Is(err, terminal.ErrNoServer) }
