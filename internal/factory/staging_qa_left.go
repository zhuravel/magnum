package factory

// The staging walker nobody waits for that is left at work (DECISIONS "A
// staging walker left at work is ended and said").
//
// A daemon that dies between the tick's move of a task to done and its
// staging pass leaves a walk no later pass steps: the crash's cut
// (tendWalk) is a published task's, or a listed PR's, and endLeftWalks
// reads the walks in memory. The pass that finds the walker live, with no
// walk in flight and its task or PR gone, closes that walk as the crash's
// cut does (endLeftWalker): no key, the walker's runs abandoned, the
// browser stopped, the record ended. The park is the next pass's.
//
// A walker that gets no key may hang (on a dialog, say) and refuse its park
// as at work for ever. Past its role's timeout that is one warning, and one
// line more once it is over (walkerStays, walkerRests).

import (
	"cmp"
	"context"
	"path/filepath"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// walkerAtWork is a live walker whose own turn refuses its park: since when
// this daemon's passes meet it, and the names its warning gave (nil: not
// warned of).
type walkerAtWork struct {
	since time.Time
	said  []any
}

// walkerStays notes that the park of live walker a (key: walkerKey) was
// refused for its own turn, and warns, once, when that has lasted longer
// than the walker role's timeout. Its time runs on while another refusal
// (you in its pane, another role's turn) hides what the walker does, and a
// restart begins it again.
func (e *Engine) walkerStays(ctx context.Context, key string, a runtime.LiveAsk) {
	w := e.walkerParks.atWork[key]
	if w == nil {
		if e.walkerParks.atWork == nil {
			e.walkerParks.atWork = map[string]*walkerAtWork{}
		}
		e.walkerParks.atWork[key] = &walkerAtWork{since: e.now()}
		return
	}
	role, _ := e.cfg.FactoryRole(config.FactoryStagingWalkerRole)
	stays := e.now().Sub(w.since)
	if w.said != nil || stays <= cmp.Or(role.Timeout.Duration, stagingWalkCap) {
		return
	}
	w.said = e.walkerNames(ctx, a)
	e.log.Warn("staging QA: a walker no walk needs stays at work past its role's timeout: it gets no key, and its park is tried at each pass; look at its pane",
		append(w.said, "for", stays)...)
}

// walkerRests forgets the time of the walker under key at work: it was
// parked, rests, or is gone. One that was warned of is said once more.
func (e *Engine) walkerRests(key string) {
	w := e.walkerParks.atWork[key]
	delete(e.walkerParks.atWork, key)
	if w != nil && w.said != nil {
		e.log.Info("staging QA: a walker that stayed at work no longer does", append(w.said, "for", e.now().Sub(w.since))...)
	}
}

// walkerNames are live walker a's role, and its task and PR, for the log.
func (e *Engine) walkerNames(ctx context.Context, a runtime.LiveAsk) []any {
	names := []any{"role", config.FactoryStagingWalkerRole}
	if a.Task == 0 {
		if w, err := e.reg.PRWorkByID(ctx, a.Work); err == nil {
			return append(names, "pr", prLabel(PRRef{Repo: w.Repo, Number: w.Number}))
		}
		return append(names, "work", a.Work)
	}
	names = append(names, "task", a.Task)
	if t, err := e.reg.TaskByID(ctx, a.Task); err == nil {
		names = append(names, "pr", prLabel(e.leftRef(ctx, t)))
	}
	return names
}

// leftRef is task t's PR for a line or an event: its link's, or by the
// task's own number when the link does not read.
func (e *Engine) leftRef(ctx context.Context, t registry.Task) PRRef {
	ref, err := e.prRefOf(ctx, t)
	if err != nil {
		return PRRef{Repo: t.Repo, Number: t.PRNumber}
	}
	return ref
}

// endLeftTaskWalker ends the walker of task id, live with no walk in flight
// (endLeftWalker), when the task is not published any more; atWork says its
// own turn refused its park. A task that does not read is left to the next
// pass.
func (e *Engine) endLeftTaskWalker(ctx context.Context, id int64, atWork bool) {
	t, err := e.reg.TaskByID(ctx, id)
	if err != nil || t.State == registry.TaskPublished {
		return
	}
	e.endLeftWalker(ctx, taskSubject(t, e.leftRef(ctx, t)), "the task is "+t.State, atWork)
}

// leftWork notes PR work id, whose walker is live with no walk in flight,
// for this tick's pass of your own PRs, which knows the list
// (endLeftOwnWalkers); a tick that cannot list them keeps it for the next.
func (e *Engine) leftWork(id int64, atWork bool) {
	if e.walkerParks.works == nil {
		e.walkerParks.works = map[int64]bool{}
	}
	e.walkerParks.works[id] = atWork
}

// endLeftOwnWalkers ends each walker leftWork noted whose PR own no longer
// lists (endLeftWalker). own was read: with no list, no PR is known to have
// left.
func (e *Engine) endLeftOwnWalkers(ctx context.Context, own []PRState) {
	for id, atWork := range e.walkerParks.works {
		if e.walkerWalks(runtime.LiveAsk{Work: id}) {
			delete(e.walkerParks.works, id)
			continue
		}
		w, err := e.reg.PRWorkByID(ctx, id)
		if err != nil {
			continue // not read now: the next pass tries again
		}
		delete(e.walkerParks.works, id)
		pr := PRRef{Repo: w.Repo, Number: w.Number}
		if !ownLists(own, pr) {
			e.endLeftWalker(ctx, &qaSubject{pr: pr, work: w}, ownLeftWords(pr), atWork)
		}
	}
}

// endLeftWalker ends what is left of the staging QA of subject q, which
// left (why) and has a live walker and no walk in flight: the walk a daemon
// that is gone left in its record is closed (closeLeftWalk), and a walker
// whose own turn refused its park (atWork) with no such walk has its turn
// ended alone. Neither sends a key: nobody knows who typed in the pane while
// no daemon ran. A later pass parks the walker once it rests.
func (e *Engine) endLeftWalker(ctx context.Context, q *qaSubject, why string, atWork bool) {
	if e.closeLeftWalk(ctx, q, why) || !atWork {
		return
	}
	if err := e.stopWalkerAsk(ctx, q, config.FactoryStagingWalkerRole, false); err != nil {
		e.log.Warn("staging QA: end the turn of a left walker", "task", q.t.ID, "pr", prLabel(q.pr), "err", parkWhy(err))
	}
}

// closeLeftWalk closes the walk in subject q's record that no daemon walks,
// as a crash's cut (endRun with qaCutCrash: the walker's runs abandoned with
// no key, its browser, which q and the env name, stopped, the run
// interrupted, uncounted). It reports whether there was one.
func (e *Engine) closeLeftWalk(ctx context.Context, q *qaSubject, why string) bool {
	dir := e.qaDir(q)
	f := readStagingQA(dir)
	closed := false
	for i := range f.Envs {
		rec := &f.Envs[i]
		run := rec.inFlight()
		if run == nil {
			continue
		}
		words := why + ", and the daemon that walked it is gone: its walk ends"
		e.endRun(ctx, q, e.cutEnv(q, rec.Env), rec, run, walkInterrupted, words, qaCutCrash)
		rec.set(StagingQAWaiting, run.Head, words+": the next walk starts afresh", "", e.now())
		closed = true
	}
	if !closed {
		return false
	}
	if err := writeStagingQA(dir, f); err != nil {
		e.log.Warn("staging QA: record a walk a gone daemon left", "file", filepath.Join(dir, stagingQAFile), "task", q.t.ID, "pr", prLabel(q.pr), "err", err)
	}
	e.dropEndedSignIns()
	return true
}
