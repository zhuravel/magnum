package engine

// The trials of newer tool versions. A pool's slots run the exact versions
// it adopted of its mise_tools (slots/tools.go); a newer installed one gets
// one free slot to prove itself in (slots.Manager.TryTool), on the heavy
// worker and only while nothing else needs it.

import (
	"context"
	"errors"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// minFreeForTrial is how many slots of a pool must be free for a trial to
// take one: a PR that comes meanwhile still finds one.
const minFreeForTrial = 2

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
// one across the pools, and only when toolTrialSlot finds room for it. The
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
		}
	}
}

// toolTrialSlot is the free slot of pool a trial may take now: the one the
// next claim takes last of those the pool's slot_name names, with
// minFreeForTrial or more free. ok is false while the memory hold, a drain,
// a stop, a pause (yours or the infrastructure's) is on, or a service of the
// machine that the pool needs is down, and while a slot of the pool is
// broken or its slots share a setup failure (shared_setup.go): where slots do not work on the version they have, a trial answers
// nothing and could break one more each day.
func (e *Engine) toolTrialSlot(ctx context.Context, pool config.Pool) (store.Slot, bool) {
	if _, held := e.memoryWait(); held || e.holdReason(ctx) != "" || e.userPause(ctx) != "" || e.poolWaits(ctx, pool) != "" {
		return store.Slot{}, false
	}
	broken, err := e.st.ListSlots(ctx, store.SlotFilter{RepoFullName: pool.Repo, Kind: store.SlotKindPool, States: []string{store.SlotBroken}})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "broken slots", "pool", pool.Repo)
		return store.Slot{}, false
	}
	free, err := e.st.FreeSlots(ctx, pool.Repo, 0)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "free slots", "pool", pool.Repo)
		return store.Slot{}, false
	}
	if len(broken) > 0 || len(free) < minFreeForTrial || e.setups.openIn(ctx, pool.Repo) != nil {
		return store.Slot{}, false
	}
	for _, sl := range slices.Backward(free) {
		if n, ok := slotNumber(pool, sl.Name); ok && pool.Slot(n) == sl.Name { // "review03" is not slot 3
			return sl, true
		}
	}
	return store.Slot{}, false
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
