package runtime

// The factory's idle park: a task that waits on you, or on nothing the
// factory runs (its PR open and waiting for CI, a review or a merge window,
// a usage limit's reset), leaves its agents live and idle for hours or
// days, each holding the memory of a CLI. [factory] park_idle_after
// (config.Factory.ParkIdleAfter, 15m) parks them once they idled that long:
// the conversation stays, and the next prompt resumes it through Launch and
// bringBack as after any other park. The engine picks the tasks (park_idle.go,
// parkIdleTasks); this decides whether the agents of one are idle.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// ParkIdle parks task t's agents, its owner row's and its liaison's, when
// every one of them has been idle for at least after: its agent neither at
// work nor on a dialog or a question, no run of its row pending, submitted
// or working (a prompt in flight, and background work an idle agent started,
// which the observer holds its run open for: agents.Observation.Background),
// no background work its transcript still shows (a run told to stop it has
// ended with it running), and you out of its pane for the human cooldown
// (operatorOn). One agent that does not meet them keeps the whole task live,
// so a parked liaison never leaves its task's writer live beside it, and
// the task is looked at again at the next call. A session whose idle time no
// record tells counts from its start. It parks as Park does (the same
// guards), and reports whether it parked a session; an error wrapping
// agents.ErrBusy says an agent worked after all (herdr's reading is the
// guard's, fresher than the store's). after <= 0 parks nothing.
func (r *Runtime) ParkIdle(ctx context.Context, t registry.Task, after time.Duration) (parked bool, err error) {
	if after <= 0 {
		return false, nil
	}
	live, idle, err := r.idleLive(ctx, t, after)
	if err != nil || !idle || live == 0 {
		return false, err
	}
	err = r.park(ctx, t, false)
	left, lerr := r.liveCount(ctx, t)
	return lerr == nil && left < live, errors.Join(err, lerr)
}

// idleRows are the rows task t's agents hang on: its owner row and its
// liaison's, whichever exist.
func (r *Runtime) idleRows(ctx context.Context, t registry.Task) ([]store.PR, error) {
	var rows []store.PR
	for _, find := range []func(context.Context, *store.Store, int64) (store.PR, error){ownerRowIn, liaisonRowIn} {
		pr, err := find(ctx, r.st, t.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("the rows of %s: %w", taskKey(t), err)
		default:
			rows = append(rows, pr)
		}
	}
	return rows, nil
}

// liveCount is how many starting or live sessions task t has.
func (r *Runtime) liveCount(ctx context.Context, t registry.Task) (int, error) {
	rows, err := r.idleRows(ctx, t)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, pr := range rows {
		sessions, err := r.st.SessionsByPR(ctx, pr.ID)
		if err != nil {
			return 0, err
		}
		for _, s := range sessions {
			if s.State == store.SessionStarting || s.State == store.SessionLive {
				n++
			}
		}
	}
	return n, nil
}

// idleLive is how many live sessions task t has and whether every one of
// them is idle past after (ParkIdle), cheapest check first: the store's
// times and runs, then each candidate's transcript, then herdr's focus.
func (r *Runtime) idleLive(ctx context.Context, t registry.Task, after time.Duration) (live int, idle bool, err error) {
	rows, err := r.idleRows(ctx, t)
	if err != nil {
		return 0, false, err
	}
	now := r.now()
	type candidate struct {
		pr store.PR
		s  store.Session
	}
	var candidates []candidate
	for _, pr := range rows {
		sessions, err := r.st.SessionsByPR(ctx, pr.ID)
		if err != nil {
			return 0, false, err
		}
		runs, err := r.st.RunsByPR(ctx, pr.ID)
		if err != nil {
			return 0, false, err
		}
		for _, s := range sessions {
			switch s.State {
			case store.SessionStarting:
				return 0, false, nil // a start in flight
			case store.SessionLive:
			default:
				continue
			}
			since, ok, err := r.idleSince(ctx, pr, s)
			if err != nil {
				return 0, false, err
			}
			if since.IsZero() {
				since = s.StartedAt
			}
			if !ok || now.Before(since.Add(after)) || anyInFlight(runs) {
				return 0, false, nil
			}
			candidates = append(candidates, candidate{pr, s})
		}
	}
	for _, c := range candidates {
		if r.backgroundWork(ctx, c.pr, c.s) || r.operatorOn(ctx, c.pr, c.s.Role) {
			return 0, false, nil
		}
	}
	return len(candidates), true, nil
}

// anyInFlight reports whether any of runs is pending, submitted or working.
func anyInFlight(runs []store.Run) bool {
	for _, run := range runs {
		switch run.State {
		case store.RunPending, store.RunSubmitted, store.RunWorking:
			return true
		}
	}
	return false
}

// backgroundWork reports whether the agent of session s, on row pr, still
// has background work its newest run started, as its transcript shows now
// (agents.Manager.BackgroundTasks): a run holds open while it does, but one
// told to stop it ends with the work running, which a park would quit.
func (r *Runtime) backgroundWork(ctx context.Context, pr store.PR, s store.Session) bool {
	runs, err := r.st.RunsByPR(ctx, pr.ID)
	if err != nil {
		return true // not read: not parked this time
	}
	for _, run := range slices.Backward(runs) {
		if run.SessionID != nil && *run.SessionID == s.ID {
			n, ok := r.mgr.BackgroundTasks(ctx, run)
			return ok && n > 0
		}
	}
	return false
}
