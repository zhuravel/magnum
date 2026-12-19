package factory

// The factory's idle park (DECISIONS "A factory agent that does nothing
// parks"): the agents of a task that waits on you, or on nothing the
// factory runs now, sit idle for hours or days, each holding the memory of
// a CLI. Each tick asks the runtime (Runtime.ParkIdle) to park the agents of
// such a task once they idled for [factory] park_idle_after; the runtime
// decides who is idle (no turn, prompt, dialog, background work or you), and
// the next prompt of the task resumes a parked conversation as after any
// park.

import (
	"context"
	"errors"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/textx"
)

// parkIdleTasks asks for the idle park of each of tasks that waits
// (idleWait), at [factory] park_idle_after (0 = off). An agent at work after
// all (agents.ErrBusy) or you back in a pane is tried again at the next tick
// without a word; another failure is an event of its task, once for as long
// as the same words fail (idleParkFails); a park is an event with how long
// the agents idled and what the task waits on.
func (e *Engine) parkIdleTasks(ctx context.Context, tasks []registry.Task) {
	after := e.cfg.Factory.ParkIdleAfter.Duration
	if after <= 0 || e.d.Runtime == nil {
		return
	}
	for _, t := range tasks {
		wait := idleWait(t)
		if wait == "" {
			continue
		}
		parked, err := e.d.Runtime.ParkIdle(ctx, t, after)
		switch {
		case errors.Is(err, agents.ErrBusy) || errors.Is(err, agents.ErrHumanActive):
		case err != nil:
			words := textx.Clip(textx.FirstLine(err.Error()), 200)
			if e.idleParkFails[t.ID] != words {
				e.idleParkFails[t.ID] = words
				e.log.Warn("park the idle agents of a task that waits", "task", t.ID, "err", err)
				e.event(ctx, t.ID, "park", registry.PhaseFail, "its idle agents could not be parked: "+words)
			}
		case parked:
			delete(e.idleParkFails, t.ID)
			e.event(ctx, t.ID, "park", registry.PhaseOK, "parked its agents: idle for "+textx.DurationWords(after)+" while the task "+wait)
		default:
			delete(e.idleParkFails, t.ID)
		}
	}
}

// idleWait says what task t waits on when the factory runs nothing for it
// now, so its agents are no use to it until you or the world moves: "waits
// on you" (needs you), "is published and waits" (its PR is open: CI, a
// review, a merge window), "waits on <who>" (a wait of a launch the runtime
// holds back: a usage limit's reset, a login, an overload, a hold of the
// machine). "" for any other task: one the factory works on or may start any
// moment (queued, active, waiting on its own checks or a copy), or one that
// ended (its park came with its end).
func idleWait(t registry.Task) string {
	switch {
	case t.State == registry.TaskNeedsYou:
		return "waits on you"
	case t.State == registry.TaskPublished:
		return "is published and waits"
	case (t.State == registry.TaskActive || t.State == registry.TaskWaiting) && heldWait(t.WaitsWho):
		return "waits on " + t.WaitsWho
	}
	return ""
}
