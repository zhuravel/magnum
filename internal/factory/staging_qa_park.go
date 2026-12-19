package factory

// The staging walker's park after its walk (DECISIONS "A walker's park the
// walk's end could not make is tried again"). A walk ends when the factory
// has read the walker's verdict, which the walker writes last, a few
// seconds before its own turn ends; the park of its session at that moment
// met the turn still in flight (agents.ErrBusy), was logged once and never
// tried again, so the last walk of a PR left its walker live and idle for
// days (2026-12-17: two, for 2 and 6 days). Another walk of the PR parks it
// first, which is why a PR still walked never showed it. The park that
// failed for the walker's turn, or for you in its pane, is owed: each tick
// tries it again until it works.

import (
	"context"
	"errors"
	"maps"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
)

// oweWalkerPark notes that the park of subject q's walker, which err
// refused for a turn in flight or for you in its pane, is still to make
// (parkOwedWalkers).
func (e *Engine) oweWalkerPark(q *qaSubject, err error) {
	if !errors.Is(err, agents.ErrBusy) && !errors.Is(err, agents.ErrHumanActive) {
		return
	}
	e.walkMu.Lock()
	defer e.walkMu.Unlock()
	if e.walkerOwed == nil {
		e.walkerOwed = map[string]*qaSubject{}
	}
	owed := *q
	e.walkerOwed[q.mem()] = &owed
}

// parkOwedWalkers parks, at each tick, the walkers whose park a walk's end
// could not make (oweWalkerPark). One whose subject has a walk in flight
// again is let go: that walk parks the walker first and asks a fresh one,
// and a park here would take the fresh one. A park that is refused for the
// walker's turn or for you in its pane stays owed; any other failure is
// logged and given up (the idle park of the task's agents, or the next
// walk's own park, is left).
func (e *Engine) parkOwedWalkers(ctx context.Context) {
	e.walkMu.Lock()
	owed := maps.Clone(e.walkerOwed)
	e.walkMu.Unlock()
	for key, q := range owed {
		if e.walkInFlight(q) {
			e.forgetOwedWalker(key)
			continue
		}
		switch err := e.endWalkerAsk(ctx, q, config.FactoryStagingWalkerRole); {
		case errors.Is(err, agents.ErrBusy), errors.Is(err, agents.ErrHumanActive): // its turn goes on, or you are there: the next tick
		case err != nil:
			e.log.Warn("staging QA: park the walker a walk's end could not park", "task", q.t.ID, "pr", prLabel(q.pr), "err", startWhy(err))
			e.forgetOwedWalker(key)
		default:
			e.log.Info("staging QA: parked the walker once its turn ended", "task", q.t.ID, "pr", prLabel(q.pr))
			e.forgetOwedWalker(key)
		}
	}
}

// forgetOwedWalker ends the debt of key (qaSubject.mem).
func (e *Engine) forgetOwedWalker(key string) {
	e.walkMu.Lock()
	delete(e.walkerOwed, key)
	e.walkMu.Unlock()
}

// walkInFlight reports whether subject q has a walk in flight on any env:
// the walker's session is shared by its envs.
func (e *Engine) walkInFlight(q *qaSubject) bool {
	prefix := q.walkKey("")
	e.walkMu.Lock()
	defer e.walkMu.Unlock()
	for key := range e.walks {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}
