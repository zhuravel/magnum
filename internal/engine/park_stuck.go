package engine

// The idle park's way out of an agent stuck on a dialog that a command of
// magnum's own raised. The idle park takes nothing of a PR while one of its
// agents is at work or blocked (planPark), and Park refuses a blocked agent
// too. On 2026-12-10 the early park typed /exit to a Claude reviewer whose
// background work still ran; the agent did not quit and then waited on a
// dialog. Nothing ended it: the delivery record of the /exit stayed open
// (a command is proven only by a look at an agent at rest, never by a
// transcript), so it held the session's next text; the park waited on the
// blocked agent, so the PR's other agents and its slot stayed held; and the
// "needs you" toast came back every 30 minutes, for more than 6 hours.
//
// Now an agent blocked for stuckBlockAfter since a command of magnum's own
// that nothing proved (its open record is a command typed before the block
// began) is quit hard, alone (Agents.QuitHard), by the idle park, under the
// park's own conditions: no round, fix job or whiteboard job of the PR in
// flight, no person in its panes within human_cooldown, no pinned or held
// slot. Such a dialog follows magnum's own key, no run waits for its answer,
// and the toast asked for an hour. A dialog with no such command before it
// (a permission prompt of a turn, the agent's own question), or after a
// person typed in the PR's panes since the command, stays the operator's.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// stuckBlockAfter is how long an agent waits on a dialog after a command of
// magnum's own that nothing proved before the idle park quits it hard.
const stuckBlockAfter = time.Hour

// stuckSession is a session stuck on a dialog after command, the open
// record of a command of magnum's own.
type stuckSession struct {
	s       store.Session
	command store.Delivery
}

// stuckAfterCommand reports whether session s of pr has waited on a dialog
// for stuckBlockAfter at now since a command of magnum's own that nothing
// proved: its status blocked since then, its open delivery record a command
// written before the block began, and no person active in the PR's panes
// since that command (their own turn may have raised the dialog).
func (e *Engine) stuckAfterCommand(ctx context.Context, pr store.PR, s store.Session, now time.Time) (stuckSession, bool) {
	if herdr.Status(deref(s.AgentStatus)) != herdr.StatusBlocked || s.AgentStatusAt == nil || now.Sub(*s.AgentStatusAt) < stuckBlockAfter {
		return stuckSession{}, false
	}
	d, ok := e.commandBeforeBlock(ctx, pr, s)
	if !ok {
		return stuckSession{}, false
	}
	return stuckSession{s: s, command: d}, true
}

// commandBeforeBlock is stuckAfterCommand without its hour: the open
// delivery record of session s, on a dialog, when it is a command of
// magnum's own written before the block began, and no person was active in
// the PR's panes since that command. busy_stale.go leaves such a dialog to
// the park.
func (e *Engine) commandBeforeBlock(ctx context.Context, pr store.PR, s store.Session) (store.Delivery, bool) {
	if s.AgentStatusAt == nil {
		return store.Delivery{}, false
	}
	d, err := e.st.OpenDeliveryOf(ctx, s.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.Delivery{}, false
	case err != nil:
		e.warnUnlessStopped(ctx, err, "idle park: the delivery records", "session", s.ID)
		return store.Delivery{}, false
	case d.What != store.DeliverCommand || d.CreatedAt.After(*s.AgentStatusAt):
		return store.Delivery{}, false
	case pr.HumanActiveAt != nil && pr.HumanActiveAt.After(d.CreatedAt):
		return store.Delivery{}, false
	}
	return d, true
}

// quitStuck quits each stuck session of plan hard (Agents.QuitHard), with
// one pr.park_stuck event each; a failure counts as the tick's try at `at`
// (parkFailed), and the sessions after it wait for the next try. The PR's
// other agents park at a later tick, as planPark finds them.
func (e *Engine) quitStuck(ctx context.Context, plan parkPlan, at time.Time) {
	subject := e.prLabelSubject(ctx, plan.pr)
	for _, st := range plan.stuck {
		if err := e.d.Agents.QuitHard(ctx, st.s); err != nil {
			e.parkFailed(ctx, plan.pr, subject, at, err, true)
			return
		}
		e.event(ctx, "warn", subject, "pr.park_stuck", stuckWords(st, e.now()), map[string]any{
			"role": st.s.Role, "session": st.s.ID, "delivery": st.command.ID})
	}
	e.parkWorked(plan.pr.ID)
}

// stuckWords says why the idle park quit st hard.
func stuckWords(st stuckSession, now time.Time) string {
	since := st.command.CreatedAt
	if st.s.AgentStatusAt != nil {
		since = *st.s.AgentStatusAt
	}
	return fmt.Sprintf("%s waited on a dialog for %s after a command magnum typed at %s that nothing proved (its quit's "+
		"exit keys, say), with no round, job or person on the PR: quit hard, its pane closed if it did not quit, so the "+
		"PR's other agents and its slot can be released", st.s.Role, humanDuration(now.Sub(since).Round(time.Minute)),
		st.command.CreatedAt.Local().Format("15:04"))
}
