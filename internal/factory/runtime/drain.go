package runtime

// What a drain for a reboot (`magnum drain`) asks of the runtime: the
// agents' turns in flight, which a reboot would cut (herdr's panes close
// with the Mac), and the hold of new prompts (Deps.MayPrompt). A restart of
// the factory daemon lets those turns go on, so a restart's drain waits for
// none of them; a reboot does not.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// TurnInFlight is an agent's turn in flight: the task it works for (0 when the
// store's row names none), whether it is the task's liaison, the PR whose
// call liaison it is (Call, owner/name#N: CallKey; "" for any other), its
// role and since when (the prompt's submit, else the run's creation).
type TurnInFlight struct {
	TaskID  int64
	Liaison bool
	Call    string
	Role    string
	Since   time.Time
}

// TurnsInFlight are the turns of every agent of the factory that a reboot
// would cut, oldest first: each run the agents store keeps pending,
// submitted or working, on a task's row or its liaison's, or a PR's call
// liaison's. A run whose turn
// ended (ended, verified, failed, abandoned) is idle; a state the store
// cannot place counts as a turn in flight.
func (r *Runtime) TurnsInFlight(ctx context.Context) ([]TurnInFlight, error) {
	runs, err := r.st.ActiveRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("the agents' turns in flight: %w", err)
	}
	var out []TurnInFlight
	for _, run := range runs {
		switch run.State {
		case store.RunEnded, store.RunVerified, store.RunFailed, store.RunAbandoned:
			continue
		}
		t := TurnInFlight{Role: run.Role, Since: run.CreatedAt}
		if run.SubmittedAt != nil {
			t.Since = *run.SubmittedAt
		}
		if pr, err := r.st.PRByID(ctx, run.PRID); err == nil {
			if id, ok := LiaisonTask(pr.NodeID); ok {
				t.TaskID, t.Liaison = id, true
			} else if id, ok := OwnerTask(pr.NodeID); ok {
				t.TaskID = id
			} else if repo, number, ok := CallPR(pr.NodeID); ok {
				t.Call = CallKey(repo, number)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// LiveAgents reports whether task t has a live agent (a session starting
// or live), its liaison's included: the drain for a reboot parks only such
// a task. A task never launched, and never talked about, has none.
func (r *Runtime) LiveAgents(ctx context.Context, t registry.Task) (bool, error) {
	var rows []store.PR
	for _, find := range []func() (store.PR, error){
		func() (store.PR, error) { return r.ownerRow(ctx, t.ID) },
		func() (store.PR, error) { return liaisonRowIn(ctx, r.st, t.ID) },
	} {
		pr, err := find()
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("the agents of %s: %w", taskKey(t), err)
		}
		rows = append(rows, pr)
	}
	for _, pr := range rows {
		sessions, err := r.st.SessionsByPR(ctx, pr.ID)
		if err != nil {
			return false, fmt.Errorf("the agents of %s: %w", taskKey(t), err)
		}
		for _, s := range sessions {
			if s.State == store.SessionStarting || s.State == store.SessionLive {
				return true, nil
			}
		}
	}
	return false, nil
}

// ErrLiaisonLeftLive is in ParkForReboot's answer when it left the task's
// liaison live, idle, because you are in its pane: alone when the task's
// own agents parked, joined with their park's failure when they did not.
// The task is not parked for good, since your next message starts a turn
// with no run row, so the drain looks at it again at every tick.
var ErrLiaisonLeftLive = errors.New("your liaison pane, left live")

// liaisonAtWork reports whether herdr shows the agent of the live liaison
// session of row pr working or blocked (its status, as herdr says it): a
// turn you started by typing into its pane has no run row. A herdr that
// cannot say, or a session that cannot be read, counts as at work; no live
// session, or an agent herdr does not show, as not.
func (r *Runtime) liaisonAtWork(ctx context.Context, pr store.PR) (string, bool) {
	s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, LiaisonRole)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", false // no live session: nothing of it at work
	case err != nil:
		return "unknown (its session cannot be read: " + err.Error() + ")", true
	}
	snap, err := r.d.Herdr.Snapshot(ctx)
	if err != nil {
		return "unknown (herdr does not answer)", true
	}
	var a herdr.AgentInfo
	ok := false
	if n := store.Deref(s.AgentName); n != "" {
		a, ok = snap.AgentByName(n)
	}
	if pane := store.Deref(s.HerdrPaneID); !ok && pane != "" {
		for _, x := range snap.Agents {
			if x.PaneID == pane {
				a, ok = x, true
				break
			}
		}
	}
	if ok && (a.AgentStatus == herdr.StatusWorking || a.AgentStatus == herdr.StatusBlocked) {
		return string(a.AgentStatus), true
	}
	return "", false
}

// mayPrompt is the engine's hold of new prompts (Deps.MayPrompt: a drain
// for a reboot), a *WaitError in its words; nil when none holds them.
func (r *Runtime) mayPrompt() error {
	if r.d.MayPrompt == nil {
		return nil
	}
	if who, what, ok := r.d.MayPrompt(); !ok {
		return &WaitError{Who: who, What: what}
	}
	return nil
}
