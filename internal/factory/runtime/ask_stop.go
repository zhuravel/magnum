package runtime

// The stop of an asked turn the factory cut, and the asked sessions the
// agents store still holds live (DECISIONS "A cut staging walk stops its
// walker, and a restart forgets no walker"). EndAsk and EndAskFix park a
// role whose turn ended: a turn still in flight refuses them
// (agents.ErrBusy), which is right for a turn the factory waits for and
// wrong for one it cut. A staging walk that ends before its walker's verdict
// (its PR merged, the daemon stopped or was gone) has nothing left to read
// from that turn, and its browser is stopped: StopAsk and StopAskFix end the
// turn as `magnum abort` ends a fixer's (StopFixer), with an esc and
// agents.ParkStopped, but for the one session of the role, and never in a
// pane you are in.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// askStoppedWhy is the error of a run that the cut of its walk ended.
const askStoppedWhy = "the factory cut its walk"

// LiveAsk is a live session of a role an ask started, as the agents store
// keeps it: on task Task's liaison row (Ask, AskIn) or on PR work Work's fix
// row (AskFix, AskWalk); the other is 0.
type LiveAsk struct {
	Task, Work int64
}

// LiveAsks are the starting and live sessions of role on the tasks' liaison
// rows and the PR works' fix rows, oldest first, read from the agents store:
// a restart of the daemon keeps them, so the caller that parks the ones no
// work of its own needs any more forgets none (the staging walkers with no
// walk in flight: the engine's parkLeftWalkers). A session of the role on any
// other row is none of an ask's.
func (r *Runtime) LiveAsks(ctx context.Context, role string) ([]LiveAsk, error) {
	sessions, err := r.st.LiveSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("the live sessions of %s: %w", role, err)
	}
	var out []LiveAsk
	for _, s := range sessions {
		if s.Role != role {
			continue
		}
		pr, err := r.st.PRByID(ctx, s.PRID)
		if err != nil {
			return nil, fmt.Errorf("the live sessions of %s: %w", role, err)
		}
		if id, ok := LiaisonTask(pr.NodeID); ok {
			out = append(out, LiveAsk{Task: id})
		} else if id, ok := FixWorkOf(pr.NodeID); ok {
			out = append(out, LiveAsk{Work: id})
		}
	}
	return out, nil
}

// StopAsk is EndAsk for a turn the factory cut: the session of role that
// Ask started for task t is parked after its turn is ended (stopAsk). No
// row, or no live session of the role, is nothing to stop.
func (r *Runtime) StopAsk(ctx context.Context, t registry.Task, role string) error {
	pr, err := liaisonRowIn(ctx, r.st, t.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.stopAsk(ctx, pr, role, taskKey(t))
}

// StopAskFix is EndAskFix for a turn the factory cut: the session of role
// that AskFix or AskWalk started for PR work w is parked after its turn is
// ended (stopAsk). The fixer's own session on the row is left as it is.
func (r *Runtime) StopAskFix(ctx context.Context, w registry.PRWork, role string) error {
	pr, err := fixRowIn(ctx, r.st, w.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.stopAsk(ctx, pr, role, fixWorkName(w))
}

// stopAsk parks role's live session on owner row pr (key names the row's
// task or PR in the error) once its turn is ended: while you are in its pane
// it sends no key, ends no run and parks nothing, and says so (an error
// wrapping agents.ErrHumanActive), as EndAsk does. Otherwise the role's runs
// in flight are abandoned (askStoppedWhy) after one esc to its agent, and
// agents.ParkStopped waits for herdr to show the agent at rest and tries the
// park while it reports the row busy; a role with no run in flight gets no
// esc unless the park finds it busy all the same. The error is the park's
// last: agents.ErrBusy for an agent still at work after the esc, the wait
// and the tries, or for another role's run on the row (the task's liaison,
// the PR's fixer), which no esc of this stop reaches.
func (r *Runtime) stopAsk(ctx context.Context, pr store.PR, role, key string) error {
	s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, role)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.operatorOn(ctx, pr, role) {
		return fmt.Errorf("park %s of %s: you are in its pane: %w", role, key, agents.ErrHumanActive)
	}
	stop := askStop{r: r, pr: pr, s: s}
	interrupted := false
	for i, id := range r.runsInFlight(ctx, pr, role) {
		if i == 0 {
			interrupted = stop.Interrupt(ctx)
		}
		r.abandon(ctx, id, askStoppedWhy)
	}
	return agents.ParkStopped(ctx, stop, interrupted)
}

// askStop is session s of an asked role on owner row pr as stopAsk parks it
// (agents.ParkStopped): the one session, whatever else the row holds.
type askStop struct {
	r  *Runtime
	pr store.PR
	s  store.Session
}

// Interrupt sends the session's agent an esc, by its agent name, else its
// pane; it reports whether it was sent.
func (a askStop) Interrupt(ctx context.Context) bool {
	target := cmp.Or(store.Deref(a.s.AgentName), store.Deref(a.s.HerdrPaneID))
	if target == "" {
		return false
	}
	if err := a.r.d.Herdr.AgentSendKeys(context.WithoutCancel(ctx), target, "esc"); err != nil {
		a.r.log.Warn("interrupt an asked agent whose turn the factory cut", "session", a.s.ID, "err", err)
		return false
	}
	return true
}

// WaitQuiet waits, agents.StopQuietWait at most, for herdr to show the
// session's agent neither working nor blocked (agents.AtRest).
func (a askStop) WaitQuiet(ctx context.Context) {
	quiet := func(ctx context.Context) bool {
		snap, err := a.r.d.Herdr.Snapshot(ctx)
		return err == nil && agents.AtRest(snap, []store.Session{a.s})
	}
	if !agents.WaitQuiet(ctx, agents.StopQuietWait, quiet, a.r.s.sleep) {
		a.r.log.Warn("an asked agent still works after the interrupt of its cut turn", "session", a.s.ID, "waited", agents.StopQuietWait)
	}
}

// Park parks the session alone (agents.Manager.ParkSessions).
func (a askStop) Park(ctx context.Context) error {
	_, err := a.r.mgr.ParkSessions(ctx, a.pr, []int64{a.s.ID})
	return err
}

func (a askStop) Sleep(ctx context.Context, d time.Duration) error { return a.r.s.sleep(ctx, d) }
