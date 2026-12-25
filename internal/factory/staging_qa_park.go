package factory

// The staging walker's park after its walk (DECISIONS "A walker's park the
// walk's end could not make is tried again", "A cut staging walk ends its
// walker's turn, the next pass parks it, and a restart forgets no walker").
//
// A walk ends when the factory has read the walker's verdict, which the
// walker writes last, a few seconds before its own turn ends: the park of
// its session at that moment meets the turn still in flight
// (agents.ErrBusy). That is expected, so it is said as info, once, and the
// park is owed. So is one you refuse by being in the walker's pane
// (agents.ErrHumanActive), and one another role's turn on the walker's row
// refuses (runtime.RowBusyError: the task's liaison, the PR's fixer), each
// said as what it is.
//
// A walk that is cut (its task left published, your PR left your list, the
// env's QA went off, the daemon stopped or was gone) has nothing left to
// read from its walker's turn, and its browser is stopped: the walker's
// turn is ended (Runtime.StopAsk, StopAskFix: its runs abandoned, one esc)
// and nothing is parked at the cut, which is on the daemon's stop path and
// must not wait. The esc is never sent into a pane you are in or one not
// proven the walker's, and never for the walk a daemon that is gone left
// (qaCutCrash): the new daemon cannot know who typed there while none ran.
//
// What is owed is not kept in the daemon's memory, which a restart drops:
// each staging pass, the first tick's too, reads the live walker sessions
// from the agents registry (Runtime.LiveAsks) and parks each one that has
// no walk in flight (parkLeftWalkers), whichever daemon asked it. A park
// refused for a turn or for you is tried again at the next pass; one that
// fails for another cause, the park's look at a pane that is not ready for
// its quit included (agents.QuitLookError: text in the composer, a dialog),
// is logged, once while the cause stays the same, and left for
// walkerParkRetry. The walker of a task or a PR that left before the new
// daemon's first pass, and one that stays at work, are staging_qa_left.go's.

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
// its own (herdr refused, the agents registry did not read, the walker's
// pane is not ready for its quit: neither a turn on its row nor you in its
// pane) is left before a pass tries it again.
const walkerParkRetry = 10 * time.Minute

// walkerParks is what the staging pass keeps between ticks of the live
// walkers' parks: the park of each walker that failed for a cause of its
// own (held, by walkerKey, behind Engine.walkMu), and the failed read of the
// live walkers the pass last logged (readErr, the loop's own: "" after a
// read that worked), the walkers whose own turn refuses their park (atWork,
// by walkerKey, the loop's own: walkerStays) and the PR works whose live
// walker the task's pass met with no walk in flight, each with whether that
// turn refused its park (works, the loop's own: endLeftOwnWalkers takes
// them). A restart loses them all and loses no walker: the pass reads them
// from the agents registry.
type walkerParks struct {
	held    map[string]walkerHold
	readErr string
	atWork  map[string]*walkerAtWork
	works   map[int64]bool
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

// endWalker ends subject q's walker at the end of its walk of env (cut:
// what cut the walk, "" for one that ended by itself). A cut walk's has its
// turn ended and is left for the next pass's park (cutWalker). Any other is
// parked as it is (endWalkerAsk): a park refused for the walker's own turn,
// for another role's turn on its row or for you in its pane is owed and no
// warning, each said as what it is, and the next passes make it
// (parkLeftWalkers). Any other failure is a warning that names its cause
// (walkerParkFailed), and the park is left for walkerParkRetry.
func (e *Engine) endWalker(ctx context.Context, q *qaSubject, env, cut string) {
	if walkerCut(cut) {
		e.cutWalker(ctx, q, env, cut)
		return
	}
	err := e.endWalkerAsk(ctx, q, config.FactoryStagingWalkerRole)
	if err == nil {
		return
	}
	at := []any{"task", q.t.ID, "pr", prLabel(q.pr), "env", env}
	if words := parkOwed(err); words != "" {
		e.log.Info("staging QA: "+words+": its park is owed", append(at, "err", err)...)
		return
	}
	key := walkerKey(q.t.ID, q.work.ID)
	if look, isLook := errors.AsType[*agents.QuitLookError](err); isLook {
		e.holdWalkerPark(key, parkWhy(err))
		e.log.Warn("staging QA: the walker's pane is not ready for its quit: its park is tried again later",
			append(at, "state", string(look.Cause), "what", look.What, "again_in", walkerParkRetry)...)
		return
	}
	e.log.Warn("staging QA: park the walker", append(at, "err", err)...)
	e.holdWalkerPark(key, parkWhy(err))
}

// walkerTurnRuns is parkOwed's word of the walker's own turn.
const walkerTurnRuns = "the walker's turn still runs"

// parkOwed says, for the log, why the park of a walker that err refused is
// owed and tried again at the next pass, "" when err is no such refusal:
// you in its pane, another role's turn on its row (the task's liaison, the
// PR's fixer, whose run the agents' park names by its id alone), or the
// walker's own turn. The park's look at a pane that is not ready for its
// quit (agents.QuitLookError) is agents.ErrBusy too, and none of them: the
// walker rests, and a try at each pass would only meet the same pane.
func parkOwed(err error) string {
	_, look := errors.AsType[*agents.QuitLookError](err)
	_, other := errors.AsType[*runtime.RowBusyError](err)
	switch {
	case errors.Is(err, agents.ErrHumanActive):
		return "you are in the walker's pane"
	case look:
		return ""
	case other:
		return "another role's turn runs on the walker's row"
	case errors.Is(err, agents.ErrBusy):
		return walkerTurnRuns
	}
	return ""
}

// cutWalker ends the turn of subject q's walker, whose walk of env was cut
// by cut (Runtime.StopAsk, StopAskFix: its runs abandoned, one esc), and
// parks nothing: the cut is on the daemon's stop path, where the park's
// waits (a look a second for the agent to rest, the quit's own) cost up to
// 14 s per walk and more. The next pass parks the walker once it rests
// (parkLeftWalkers), the next daemon's first pass after a stop. The walk a
// daemon that is gone left (qaCutCrash) is cut with no key: its walker ends
// its turn by itself, its browser gone.
func (e *Engine) cutWalker(ctx context.Context, q *qaSubject, env, cut string) {
	err := e.stopWalkerAsk(ctx, q, config.FactoryStagingWalkerRole, cut != qaCutCrash)
	switch {
	case err == nil:
	case errors.Is(err, agents.ErrHumanActive):
		e.log.Info("staging QA: you are in the walker's pane: the cut sends it no key, and its park is owed",
			"task", q.t.ID, "pr", prLabel(q.pr), "env", env, "err", err)
	case errors.Is(err, runtime.ErrPanesUnread):
		e.log.Info("staging QA: the pane server did not answer: the cut sends the walker no key, and its park is owed",
			"task", q.t.ID, "pr", prLabel(q.pr), "env", env, "err", parkWhy(err))
	default:
		e.log.Warn("staging QA: end the turn of a cut walk's walker", "task", q.t.ID, "pr", prLabel(q.pr), "env", env, "err", err)
	}
}

// stopWalkerAsk ends the turn of the walker subject q's cut walk asked
// (Runtime.StopAsk, StopAskFix); interrupt false sends it no key.
func (e *Engine) stopWalkerAsk(ctx context.Context, q *qaSubject, role string, interrupt bool) error {
	if q.taskless() {
		if q.work.ID == 0 {
			return nil // no work row: no walker was ever asked
		}
		return e.d.Runtime.StopAskFix(ctx, q.work, role, interrupt)
	}
	return e.d.Runtime.StopAsk(ctx, q.t, role, interrupt)
}

// parkLeftWalkers parks, at each staging pass, the live sessions of the
// staging walker that no walk in flight needs, as the agents registry lists
// them (Runtime.LiveAsks): the one whose turn outlasted its walk by
// seconds, the one you were in the pane of, the one whose walk was cut
// (cutWalker parks nothing), and the one a daemon that is gone left. One
// whose task or PR has a walk in flight is that walk's own, or about to be:
// the walk parks it first and asks a fresh one. A park refused for a turn
// on the walker's row or for you in its pane (parkOwed) is tried again at
// the next pass, with no word; one that fails for another cause is left for
// walkerParkRetry, and logged unless the walk's end or an earlier pass
// logged that cause of that walker (walkerParkFailed). It parks and never
// interrupts. A walker whose task is not published any more, or whose PR
// left your list, has what a daemon that is gone left of its walk closed and
// its turn ended with no key (staging_qa_left.go).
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
		if e.walkerWalks(a) {
			continue
		}
		atWork := !e.walkerParkHeld(key) && e.parkLeftWalker(ctx, key, a)
		if a.Task != 0 {
			e.endLeftTaskWalker(ctx, a.Task, atWork)
		} else {
			e.leftWork(a.Work, atWork)
		}
	}
	for key := range e.walkerParks.atWork {
		if !keys[key] { // gone from the agents registry: closed by you, or lost with its pane
			e.walkerRests(key)
		}
	}
	e.walkMu.Lock()
	maps.DeleteFunc(e.walkerParks.held, func(key string, _ walkerHold) bool { return !keys[key] }) // a walker no longer live holds nothing
	e.walkMu.Unlock()
}

// parkLeftWalker is parkLeftWalkers' try to park live walker a (key:
// walkerKey). It reports whether the walker's own turn refused it.
func (e *Engine) parkLeftWalker(ctx context.Context, key string, a runtime.LiveAsk) (atWork bool) {
	err := e.parkLiveAsk(ctx, a)
	if err == nil {
		e.log.Info("staging QA: parked a live walker no walk needs", "task", a.Task, "work", a.Work)
		e.walkerRests(key)
		return false
	}
	switch parkOwed(err) {
	case walkerTurnRuns:
		e.walkerStays(ctx, key, a)
		return true
	case "":
		if _, rests := errors.AsType[*agents.QuitLookError](err); rests {
			e.walkerRests(key)
		}
		e.walkerParkFailed(key, a, err)
	} // another role's turn, or you are there: the next pass
	return false
}

// walkerParkFailed leaves the park of live walker a (key: walkerKey), which the
// pass's try failed for err, a cause of its own, for walkerParkRetry, and
// logs it when the cause is news for that walker: a pane that is not ready
// for its quit (agents.QuitLookError: its composer holds text, as after an
// esc that put the walker's prompt back; a dialog; a screen that does not
// read) by its state and its shape, never its text, any other by its error.
// The factory clears no composer: the look cannot tell the walker's own
// prompt from text you typed there.
func (e *Engine) walkerParkFailed(key string, a runtime.LiveAsk, err error) {
	why := parkWhy(err)
	if !e.holdWalkerPark(key, why) {
		return
	}
	if look, isLook := errors.AsType[*agents.QuitLookError](err); isLook {
		e.log.Warn("staging QA: a live walker no walk needs is not ready for its quit: its park is tried again later",
			"task", a.Task, "work", a.Work, "state", string(look.Cause), "what", look.What, "again_in", walkerParkRetry)
		return
	}
	e.log.Warn("staging QA: park a live walker no walk needs", "task", a.Task, "work", a.Work, "err", why)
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
