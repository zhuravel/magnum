package factory

// The staging walker's park after its walk (DECISIONS "A walker's park the
// walk's end could not make is tried again", "A cut staging walk stops its
// walker, and a restart forgets no walker").
//
// A walk ends when the factory has read the walker's verdict, which the
// walker writes last, a few seconds before its own turn ends: the park of
// its session at that moment meets the turn still in flight
// (agents.ErrBusy). That is expected, so it is said as info, once, and the
// park is owed. So is one you refuse by being in the walker's pane
// (agents.ErrHumanActive).
//
// A walk that is cut (its task left published, your PR left your list, the
// env's QA went off, the daemon stopped or was gone) has nothing left to
// read from its walker's turn, and its browser is stopped: its walker is
// interrupted before the park (Runtime.StopAsk, StopAskFix: an esc, the run
// abandoned, agents.ParkStopped), never in a pane you are in.
//
// What is owed is not kept in the daemon's memory, which a restart drops:
// each staging pass, the first tick's too, reads the live walker sessions
// from the agents registry (Runtime.LiveAsks) and parks each one that has
// no walk in flight (parkLeftWalkers), whichever daemon asked it. A park
// refused for the walker's turn or for you is tried again at the next pass;
// one that fails for another cause is logged, once while the cause stays the
// same, and left for walkerParkRetry.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/textx"
)

// walkerParkRetry is how long a walker's park that failed for a cause of
// its own (herdr refused, the agents registry did not read: neither the
// walker's turn nor you in its pane) is left before a pass tries it again.
const walkerParkRetry = 10 * time.Minute

// walkerParks is what the staging pass keeps between ticks of the live
// walkers' parks: the park of each walker that failed for a cause of its
// own (held, by walkerKey, behind Engine.walkMu), and the failed read of the
// live walkers the pass last logged (readErr, the loop's own: "" after a
// read that worked). A restart loses both and loses no walker: the pass
// reads them from the agents registry.
type walkerParks struct {
	held    map[string]walkerHold
	readErr string
}

// walkerHold is a walker's park left for now: until when, and the cause as
// it was logged.
type walkerHold struct {
	until time.Time
	why   string
}

// walkerKey names the walker of task task, or of PR work work (task 0),
// among the held parks.
func walkerKey(task, work int64) string {
	if task != 0 {
		return fmt.Sprintf("task:%d", task)
	}
	return fmt.Sprintf("work:%d", work)
}

// parkWhy is why a walker's park or the read of the live walkers failed, in
// a line for the log: masked, at most 200 runes.
func parkWhy(err error) string { return textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200) }

// walkerCut reports whether cut is a cut that leaves the walker's turn
// with nothing to be read from it: the task or the PR left, the daemon
// stopped, the daemon was gone. A walk that ended held (its ask met its row
// in use: the turn there is another's, or you are in the pane) or with its
// verdict kept (the walker wrote it, and ends its turn by itself) is none.
func walkerCut(cut string) bool {
	return cut == qaCutTask || cut == qaCutDrain || cut == qaCutCrash
}

// endWalker parks subject q's walker at the end of its walk of env (cut:
// what cut the walk, "" for one that ended by itself): a cut walk's is
// interrupted first (stopWalkerAsk), any other is parked as it is
// (endWalkerAsk). A park refused for the walker's own turn or for you in
// its pane is owed and no warning: the next passes make it
// (parkLeftWalkers). Any other failure is a warning, and the park is left
// for walkerParkRetry.
func (e *Engine) endWalker(ctx context.Context, q *qaSubject, env, cut string) {
	var err error
	if walkerCut(cut) {
		err = e.stopWalkerAsk(ctx, q, config.FactoryStagingWalkerRole)
	} else {
		err = e.endWalkerAsk(ctx, q, config.FactoryStagingWalkerRole)
	}
	switch {
	case err == nil:
	case errors.Is(err, agents.ErrHumanActive):
		e.log.Info("staging QA: you are in the walker's pane: its park is owed", "task", q.t.ID, "pr", prLabel(q.pr), "env", env, "err", err)
	case errors.Is(err, agents.ErrBusy):
		e.log.Info("staging QA: the walker's turn still runs: its park is owed", "task", q.t.ID, "pr", prLabel(q.pr), "env", env, "err", err)
	default:
		e.log.Warn("staging QA: park the walker", "task", q.t.ID, "pr", prLabel(q.pr), "env", env, "err", err)
		e.holdWalkerPark(walkerKey(q.t.ID, q.work.ID), parkWhy(err))
	}
}

// stopWalkerAsk is endWalkerAsk for a walk that was cut: the walker's turn
// is ended before its park (Runtime.StopAsk, StopAskFix).
func (e *Engine) stopWalkerAsk(ctx context.Context, q *qaSubject, role string) error {
	if q.taskless() {
		if q.work.ID == 0 {
			return nil // no work row: no walker was ever asked
		}
		return e.d.Runtime.StopAskFix(ctx, q.work, role)
	}
	return e.d.Runtime.StopAsk(ctx, q.t, role)
}

// parkLeftWalkers parks, at each staging pass, the live sessions of the
// staging walker that no walk in flight needs, as the agents registry lists
// them (Runtime.LiveAsks): the one whose turn outlasted its walk by
// seconds, the one you were in the pane of, the one an ask left that its
// cut's wait did not see end, and the one a daemon that is gone left. One
// whose task or PR has a walk in flight is that walk's own, or about to be:
// the walk parks it first and asks a fresh one. A park refused for the
// walker's turn or for you in its pane is tried again at the next pass,
// with no word; one that fails for another cause is left for
// walkerParkRetry, and logged unless the walk's end or an earlier pass
// logged that cause of that walker. It parks and never interrupts: the
// walker of a walk that ended by itself ends its own turn.
func (e *Engine) parkLeftWalkers(ctx context.Context) {
	if e.d.Runtime == nil {
		return
	}
	live, err := e.d.Runtime.LiveAsks(ctx, config.FactoryStagingWalkerRole)
	if err != nil {
		if why := parkWhy(err); why != e.walkerParks.readErr { // said once while it stays the same
			e.walkerParks.readErr = why
			e.log.Warn("staging QA: read the live walkers", "err", why)
		}
		return
	}
	e.walkerParks.readErr = ""
	keys := map[string]bool{}
	for _, a := range live {
		key := walkerKey(a.Task, a.Work)
		keys[key] = true
		if e.walkerWalks(a) || e.walkerParkHeld(key) {
			continue
		}
		switch err := e.parkLiveAsk(ctx, a); {
		case errors.Is(err, agents.ErrBusy), errors.Is(err, agents.ErrHumanActive): // its turn goes on, or you are there: the next pass
		case err != nil:
			if why := parkWhy(err); e.holdWalkerPark(key, why) {
				e.log.Warn("staging QA: park a live walker no walk needs", "task", a.Task, "work", a.Work, "err", why)
			}
		default:
			e.log.Info("staging QA: parked a live walker no walk needs", "task", a.Task, "work", a.Work)
		}
	}
	e.walkMu.Lock()
	maps.DeleteFunc(e.walkerParks.held, func(key string, _ walkerHold) bool { return !keys[key] }) // a walker no longer live holds nothing
	e.walkMu.Unlock()
}

// parkLiveAsk parks the live walker session a names: a task's beside its
// liaison (EndAsk), a PR work's on its fix row (EndAskFix). The runtime
// finds the row by the id alone.
func (e *Engine) parkLiveAsk(ctx context.Context, a runtime.LiveAsk) error {
	if a.Task != 0 {
		return e.d.Runtime.EndAsk(ctx, registry.Task{ID: a.Task}, config.FactoryStagingWalkerRole)
	}
	return e.d.Runtime.EndAskFix(ctx, registry.PRWork{ID: a.Work}, config.FactoryStagingWalkerRole)
}

// walkerWalks reports whether a walk in flight, on any env, is the one of
// live walker a's task or PR work: the walker's session is shared by its
// envs.
func (e *Engine) walkerWalks(a runtime.LiveAsk) bool {
	e.walkMu.Lock()
	defer e.walkMu.Unlock()
	for _, w := range e.walks {
		if (a.Task != 0 && w.task == a.Task) || (a.Task == 0 && w.task == 0 && w.work.ID == a.Work) {
			return true
		}
	}
	return false
}

// holdWalkerPark leaves the park of the walker under key (walkerKey) for
// walkerParkRetry: it failed for why, a cause of its own, which a try at
// each tick would only meet again. It reports whether why is news: not the
// cause the walker's park was last held for.
func (e *Engine) holdWalkerPark(key, why string) bool {
	e.walkMu.Lock()
	defer e.walkMu.Unlock()
	if e.walkerParks.held == nil {
		e.walkerParks.held = map[string]walkerHold{}
	}
	news := e.walkerParks.held[key].why != why
	e.walkerParks.held[key] = walkerHold{until: e.now().Add(walkerParkRetry), why: why}
	return news
}

// walkerParkHeld reports whether the park of the walker under key is left
// for now (holdWalkerPark).
func (e *Engine) walkerParkHeld(key string) bool {
	e.walkMu.Lock()
	defer e.walkMu.Unlock()
	h, held := e.walkerParks.held[key]
	return held && e.now().Before(h.until)
}
