package engine

// The trials of newer tool versions. A pool's slots run the exact versions
// it adopted of its mise_tools (slots/tools.go); a newer installed one gets
// one free slot to prove itself in (slots.Manager.TryTool), on the heavy
// worker and only while nothing else needs it. A pool with no slot to spare
// takes back those that stood idle for a day (makeTrialRoom).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// minFreeForTrial is how many slots of a pool must be free for a trial to
// take one: a PR that comes meanwhile still finds one.
const minFreeForTrial = 2

// A pool with fewer free slots makes room by itself, once per
// roomForTrialEvery: it takes back slots whose PR left them idle for
// idleForTrial, which the next PRs would take back first anyway. Without it
// a pool whose slots all belong to reviewed, open PRs never tried a version.
const (
	idleForTrial      = 24 * time.Hour
	roomForTrialEvery = 24 * time.Hour
)

// kvTrialRoom holds when pool repo last made room for a trial.
func kvTrialRoom(repo string) string { return "pool." + strings.ToLower(repo) + ".tool_trial_room" }

// pinTools gives the slots in use whose mise file still names a selector
// the version their pool adopted (slots.Manager.PinTools): their next
// continued round runs no checkout, which would.
func (e *Engine) pinTools(ctx context.Context) {
	if e.d.Slots == nil || e.d.DryRun {
		return
	}
	for _, p := range e.cfg.Pools {
		if len(p.MiseTools) == 0 {
			continue
		}
		if err := e.d.Slots.PinTools(ctx, p); err != nil {
			e.warnUnlessStopped(ctx, err, "pin the tool versions", "pool", p.Repo)
		}
	}
}

// tryTools looks, at a reconcile, for a newer installed version of a pool's
// mise_tools (which runs mise, so never on the tick) and queues its trial:
// one across the pools, and only when toolTrialSlot finds room for it, or
// toolTrialRoom slots to take back for it. The
// look runs whether or not a trial may start, since it also records the
// versions of a pool that has none yet and says when one is gone.
func (e *Engine) tryTools(ctx context.Context) {
	if e.d.Slots == nil || e.d.DryRun {
		return
	}
	for _, p := range e.cfg.Pools {
		if len(p.MiseTools) == 0 {
			continue
		}
		c, ok, err := e.d.Slots.ToolCandidate(ctx, p)
		if err != nil {
			e.warnUnlessStopped(ctx, err, "newer tool versions", "pool", p.Repo)
			continue
		}
		if !ok || !e.heavyIdle() {
			continue
		}
		if _, ok := e.toolTrialSlot(ctx, p); ok {
			e.enqueueHeavy("tool_trial:"+p.Repo, func(ctx context.Context) error { return e.toolTrialJob(ctx, p, c) })
		} else if idle := e.toolTrialRoom(ctx, p); len(idle) > 0 {
			e.enqueueHeavy("tool_trial:"+p.Repo, func(ctx context.Context) error { return e.makeTrialRoom(ctx, p, c, idle) })
		}
	}
}

// freeForTrial lists pool's free slots, in the order a claim takes them. ok
// is false when no trial may start: while the memory hold, a drain, a stop, a
// pause (yours or the infrastructure's) is on, or a service of the machine
// that the pool needs is down, and while a slot of the pool is broken or its
// slots share a setup failure (shared_setup.go): where slots do not work on
// the version they have, a trial answers nothing and could break one more
// each day.
func (e *Engine) freeForTrial(ctx context.Context, pool config.Pool) (free []store.Slot, ok bool) {
	if _, held := e.memoryWait(); held || e.holdReason(ctx) != "" || e.userPause(ctx) != "" || e.poolWaits(ctx, pool) != "" {
		return nil, false
	}
	broken, err := e.st.ListSlots(ctx, store.SlotFilter{RepoFullName: pool.Repo, Kind: store.SlotKindPool, States: []string{store.SlotBroken}})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "broken slots", "pool", pool.Repo)
		return nil, false
	}
	if free, err = e.st.FreeSlots(ctx, pool.Repo, 0); err != nil {
		e.warnUnlessStopped(ctx, err, "free slots", "pool", pool.Repo)
		return nil, false
	}
	return free, len(broken) == 0 && e.setups.openIn(ctx, pool.Repo) == nil
}

// toolTrialSlot is the free slot of pool a trial may take now (freeForTrial):
// the one the next claim takes last of those the pool's slot_name names, with
// minFreeForTrial or more free.
func (e *Engine) toolTrialSlot(ctx context.Context, pool config.Pool) (store.Slot, bool) {
	free, ok := e.freeForTrial(ctx, pool)
	if !ok || len(free) < minFreeForTrial {
		return store.Slot{}, false
	}
	for _, sl := range slices.Backward(free) {
		if fitsTrial(pool, sl) {
			return sl, true
		}
	}
	return store.Slot{}, false
}

// fitsTrial reports whether pool's slot_name names sl, as a trial needs:
// "review03" is not slot 3.
func fitsTrial(pool config.Pool, sl store.Slot) bool {
	n, ok := slotNumber(pool, sl.Name)
	return ok && pool.Slot(n) == sl.Name
}

// toolTrialRoom is trialRoom, once per roomForTrialEvery: none when the pool
// made room for a trial within it.
func (e *Engine) toolTrialRoom(ctx context.Context, pool config.Pool) []store.Slot {
	if at, ok := e.kvTime(ctx, kvTrialRoom(pool.Repo)); ok && e.now().Before(at.Add(roomForTrialEvery)) {
		return nil
	}
	return e.trialRoom(ctx, pool)
}

// trialRoom are the held slots of pool to take back so that a trial finds
// minFreeForTrial free ones, one of them a slot it can use (fitsTrial): as
// many as are missing, the longest idle first (idleSlots). None when there
// are not enough of them, or when a trial may not start (freeForTrial).
func (e *Engine) trialRoom(ctx context.Context, pool config.Pool) []store.Slot {
	free, ok := e.freeForTrial(ctx, pool)
	if !ok {
		return nil
	}
	missing := minFreeForTrial - len(free)
	if !slices.ContainsFunc(free, func(sl store.Slot) bool { return fitsTrial(pool, sl) }) {
		missing = max(missing, 1)
	}
	if idle := e.idleSlots(ctx, pool); missing > 0 && len(idle) >= missing {
		return idle[:missing]
	}
	return nil
}

// idleSlots are the held slots of pool that a trial may take back, the longest
// idle first: those an ordinary claim may (store.EvictableSlots), idle for
// idleForTrial, or for [daemon] min_warm when that is longer, and fit
// for the trial (fitsTrial). Their PR is reviewed and open: one that waits
// for its next round or for you keeps its slot. So does one with a live
// agent: the idle park (park_idle_after) ends an agent long before the day is
// over, unless something kept it, such as a draft in its composer.
func (e *Engine) idleSlots(ctx context.Context, pool config.Pool) []store.Slot {
	sls, err := e.st.EvictableSlots(ctx, pool.Repo, e.now(), max(idleForTrial, e.cfg.Daemon.MinWarm.Duration))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "evictable slots", "pool", pool.Repo)
		return nil
	}
	live, err := e.st.LiveSessions(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "live sessions", "pool", pool.Repo)
		return nil
	}
	return slices.DeleteFunc(sls, func(sl store.Slot) bool {
		if !fitsTrial(pool, sl) || sl.PRID == nil || slices.ContainsFunc(live, func(s store.Session) bool { return s.PRID == *sl.PRID }) {
			return true
		}
		pr, err := e.st.PRByID(ctx, *sl.PRID)
		if err != nil {
			e.warnUnlessStopped(ctx, err, "the PR of an idle slot", "slot", sl.Name)
		}
		return err != nil || pr.State != store.PRReviewed || pr.GHState != store.GHOpen
	})
}

// makeTrialRoom takes back the slots toolTrialRoom found for the trial of c,
// then runs it. It takes none when the pool changed since (idle), or when the
// trial would tell nothing new (slots.Manager.WorthTrying). It looks at the
// pool again before each slot, and goes on only while the slots it still
// means to take are the ones it would pick now: one that came to use stays,
// and so do all of them when a round took the slot freed before them.
func (e *Engine) makeTrialRoom(ctx context.Context, pool config.Pool, c slots.ToolCandidate, idle []store.Slot) error {
	free, _ := e.freeForTrial(ctx, pool)
	var paths []string
	for _, sl := range slices.Concat(free, idle) {
		paths = append(paths, sl.Path)
	}
	worth, err := e.d.Slots.WorthTrying(ctx, pool, c, paths)
	if err != nil || !worth {
		return err
	}
	same := func(a, b store.Slot) bool { return a.ID == b.ID }
	if !slices.EqualFunc(e.toolTrialRoom(ctx, pool), idle, same) {
		return nil
	}
	for i, sl := range idle {
		taken := false
		still := func(sl store.Slot) bool {
			if taken = slices.EqualFunc(e.trialRoom(ctx, pool), idle[i:], same); taken {
				e.event(ctx, "info", "slot:"+sl.Name, "slot.evict", fmt.Sprintf("evicting %s, idle for a day, to try %s %s", sl.Name, c.Tool, c.Version), nil)
			}
			return taken
		}
		if err := e.evictIf(pool, sl.ID, still)(ctx); err != nil {
			return err
		}
		if !taken { // it stays with its PR
			return nil
		}
		e.setKV(ctx, kvTrialRoom(pool.Repo), store.FormatTime(e.now())) // the day counts from the first slot taken back
	}
	return e.toolTrialJob(ctx, pool, c)
}

// toolTrialJob tries c in a free slot of pool, picked again now: rounds may
// have taken slots since the job was queued. The slot manager records and
// says how the trial ended. A slot it could not have, or no room on the
// disk, waits for the next reconcile.
func (e *Engine) toolTrialJob(ctx context.Context, pool config.Pool, c slots.ToolCandidate) error {
	sl, ok := e.toolTrialSlot(ctx, pool)
	if !ok {
		return nil
	}
	_, err := e.d.Slots.TryTool(ctx, sl, pool, c)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if _, held := slots.AsHold(err); held || errors.Is(err, store.ErrConflict) || errors.Is(err, slots.ErrLowDisk) {
		e.log.Info("a newer tool version waits for its trial", "pool", pool.Repo, "tool", c.Tool, "version", c.Version, "slot", sl.Name, "why", err)
		return nil
	}
	if cur, rerr := e.st.SlotByID(ctx, sl.ID); rerr == nil && cur.State == store.SlotBroken {
		// It failed on the version its pool runs, as any provisioning does.
		e.event(ctx, "warn", "slot:"+sl.Name, "pool.provision_failed", err.Error(), nil)
	}
	return err
}
