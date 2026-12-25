package runtime

// The end of an asked turn the factory cut, and the asked sessions the
// agents store still holds live (DECISIONS "A cut staging walk ends its
// walker's turn, the next pass parks it, and a restart forgets no walker").
// EndAsk and EndAskFix park a role whose turn ended: a turn still in flight
// refuses them (agents.ErrBusy), which is right for a turn the factory waits
// for and wrong for one it cut. A staging walk that ends before its walker's
// verdict (its PR merged, the daemon stopped or was gone) has nothing left
// to read from that turn, and its browser is stopped: StopAsk and StopAskFix
// abandon the role's runs and send its agent one esc, and that is all. They
// park nothing and wait for nothing, since the daemon's stop cuts every walk
// on its way out: the caller's next pass parks the session once its agent
// rests (EndAsk, EndAskFix), the next daemon's first pass too.
//
// The esc is the one key they send, and it goes out only when all of this
// holds: the cut is one of this daemon's own walks (interrupt: the first
// pass of a new daemon cannot know who typed in the pane while none ran),
// you are not in the pane (operatorOn), and a fresh herdr snapshot shows the
// session's agent, by its name, in the pane the session records (ownsPane).

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// askStoppedWhy is the error of a run that the cut of its walk ended.
const askStoppedWhy = "the factory cut its walk"

// ErrPanesUnread is StopAsk's and StopAskFix's answer when the pane server
// did not say what is in the agent's pane: nobody knows whether you are
// there, so the agent got no key, as with you in it
// (agents.ErrHumanActive), and the caller says which of the two it was.
var ErrPanesUnread = errors.New("the pane server did not answer")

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

// StopAsk ends the turn of role's session that Ask started for task t, for
// a turn the factory cut (stopAsk; interrupt false sends no key). No row,
// or no live session of the role, is nothing to stop. It parks nothing:
// EndAsk does, once the agent rests.
func (r *Runtime) StopAsk(ctx context.Context, t registry.Task, role string, interrupt bool) error {
	pr, err := liaisonRowIn(ctx, r.st, t.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.stopAsk(ctx, pr, role, taskKey(t), interrupt)
}

// StopAskFix is StopAsk for the session of role that AskFix or AskWalk
// started for PR work w. The fixer's own session and runs on the row are
// left as they are.
func (r *Runtime) StopAskFix(ctx context.Context, w registry.PRWork, role string, interrupt bool) error {
	pr, err := fixRowIn(ctx, r.st, w.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.stopAsk(ctx, pr, role, fixWorkName(w), interrupt)
}

// stopAsk ends the turn of role's live session on owner row pr (key names
// the row's task or PR in the error): the role's runs in flight are
// abandoned (askStoppedWhy), in every case, so no run that nobody reads
// holds the row busy. Before that its agent gets one esc, when the role has
// a run in flight, interrupt is set, you are not in its pane and the pane
// is proven the session's (ownsPane); a role with no run in flight is at
// rest and gets none. It never parks and never waits. The error wraps
// agents.ErrHumanActive when you in the pane kept the esc back, and
// ErrPanesUnread when the pane server did not say what is in the pane, so
// the caller can say why the walker works on.
func (r *Runtime) stopAsk(ctx context.Context, pr store.PR, role, key string, interrupt bool) error {
	s, err := r.st.LiveSessionByPRRole(ctx, pr.ID, role)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	runs := r.runsInFlight(ctx, pr, role)
	if len(runs) == 0 {
		return nil
	}
	var yours, owned bool
	var unread error
	if interrupt {
		if yours, unread = r.operatorSeen(ctx, pr, role); !yours && unread == nil {
			owned, unread = r.ownsPane(ctx, s)
		}
	}
	if owned {
		if err := r.d.Herdr.AgentSendKeys(context.WithoutCancel(ctx), store.Deref(s.AgentName), "esc"); err != nil {
			r.log.Warn("interrupt an asked agent whose turn the factory cut", "session", s.ID, "err", err)
		}
	}
	for _, id := range runs {
		r.abandon(ctx, id, askStoppedWhy)
	}
	switch {
	case yours:
		return fmt.Errorf("end the turn of %s of %s: you are in its pane, so it gets no key: %w", role, key, agents.ErrHumanActive)
	case unread != nil:
		return fmt.Errorf("end the turn of %s of %s: it gets no key: %w: %w", role, key, ErrPanesUnread, unread)
	}
	return nil
}

// ownsPane reports whether a fresh herdr snapshot shows the pane session s
// records as still s's, by the rule the agents hold a close and a key to
// (closeOwnPane, beforeKeys: herdrView.paneReason): the agent herdr lists in
// that pane carries the agent name s records. herdr numbers its panes again
// after it restarts, so a recorded id may be another agent's, or a shell of
// yours, by now, and an agent under s's name may sit in a pane s never
// recorded. A session with no agent name or no pane, a pane herdr lists no
// agent in: none is proven. Neither is one of a snapshot that fails or that
// could not list the pane's server, which err says.
func (r *Runtime) ownsPane(ctx context.Context, s store.Session) (owned bool, err error) {
	name, pane := store.Deref(s.AgentName), store.Deref(s.HerdrPaneID)
	if name == "" || pane == "" {
		return false, nil
	}
	snap, err := r.d.Herdr.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	if snap.Unknown(pane) {
		return false, fmt.Errorf("pane %s is not listed", pane)
	}
	for _, a := range snap.Agents {
		if a.PaneID == pane {
			return a.Name == name, nil
		}
	}
	return false, nil
}

// parkAsk parks session s of role on owner row pr alone (key names the
// row's task or PR in the error), as EndAsk and EndAskFix do: nothing while
// you are in its pane (an error wrapping agents.ErrHumanActive), nothing
// while another role's turn runs on the row (a *RowBusyError that names
// it), else the agents' park of the one session (Manager.ParkSessions),
// which refuses the role's own turn in flight (agents.ErrBusy) and a pane
// that is not ready for its quit (a *agents.QuitLookError).
func (r *Runtime) parkAsk(ctx context.Context, pr store.PR, s store.Session, role, key string) error {
	if r.operatorOn(ctx, pr, role) {
		return fmt.Errorf("park %s of %s: you are in its pane: %w", role, key, agents.ErrHumanActive)
	}
	if other := r.otherRoleAtWork(ctx, pr, role); other != "" {
		return &RowBusyError{Asked: role, Role: other, Key: key}
	}
	_, err := r.mgr.ParkSessions(ctx, pr, []int64{s.ID})
	return err
}

// otherRoleAtWork is the role, other than role, whose run on owner row pr
// is in flight while none of role's own is ("" for none, and when the store
// cannot say): the turn that refuses role's park though role rests. With a
// run of role's own in flight the refusal is its own turn's.
func (r *Runtime) otherRoleAtWork(ctx context.Context, pr store.PR, role string) string {
	runs, err := r.st.RunsByPR(ctx, pr.ID)
	if err != nil {
		return ""
	}
	other := ""
	for _, run := range runs {
		switch {
		case !inFlight(run):
		case run.Role == role:
			return ""
		case other == "":
			other = run.Role
		}
	}
	return other
}

// RowBusyError is the refusal of an asked role's park (EndAsk, EndAskFix)
// for another role's turn on the same owner row: Role, whose run is in
// flight there (the task's liaison or another asked role, the PR's fixer).
// The agents' park refuses a row while any run on it is in flight and names
// the run's id alone, which reads as the asked role's own turn. It is
// agents.ErrBusy: the park is tried again once that turn ended, and no key
// was sent.
type RowBusyError struct {
	// Asked is the role whose park was refused, Role the one at work, Key
	// the row's task or PR.
	Asked, Role, Key string
}

func (e *RowBusyError) Error() string {
	return fmt.Sprintf("park %s of %s: %s's turn runs on its row: %v", e.Asked, e.Key, e.Role, agents.ErrBusy)
}

// Unwrap is agents.ErrBusy: nothing was parked, and nothing typed.
func (e *RowBusyError) Unwrap() error { return agents.ErrBusy }
