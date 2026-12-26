package engine

// The daemon's own repair of a broken pool slot. A slot breaks when its
// schema reload fails twice or its provisioning's checks fail (slots), and
// until 2026-12-16 only `magnum slots repair` put it back: on 2026-12-15
// every slot of a pool broke within hours, and its reviews waited some 18
// hours for the operator to type the repair seventeen times. Now a tick
// queues that same repair (repairSlot, on the heavy worker) for one broken
// slot, the one broken longest first, and for the same slot no sooner than
// [daemon] slot_auto_repair_every after its last automatic repair began.
// The record of that repair is in the registry (KVSlotAutoRepair), so a
// restart keeps the wait, and `magnum status` reads it to say when the slot
// is repaired.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// autoRepairKey is the heavy job of the automatic repair: its key keeps a
// second one from being queued while one is queued or runs.
const autoRepairKey = "slot_auto_repair"

// KVSlotAutoRepair holds the daemon's last automatic repair of pool slot
// slotID (SlotAutoRepair as JSON): autoRepairJob writes it when the repair
// begins and again when it ends.
func KVSlotAutoRepair(slotID int64) string { return fmt.Sprintf("slot.%d.auto_repair", slotID) }

// SlotAutoRepair is the daemon's last automatic repair of a pool slot
// (KVSlotAutoRepair).
type SlotAutoRepair struct {
	// Started is when it began; the slot's next one waits until Started
	// plus [daemon] slot_auto_repair_every.
	Started time.Time `json:"started"`
	// Ended is when it ended: zero while it runs, and when the daemon's
	// stop cut it.
	Ended time.Time `json:"ended,omitzero"`
	// Failed is its error when it failed ("" when it repaired the slot).
	Failed string `json:"failed,omitempty"`
}

// ReadSlotAutoRepair is pool slot slotID's last automatic repair; ok is
// false when it has none, or a record that cannot be read (the next repair
// writes a new one). err is the registry's read error.
func ReadSlotAutoRepair(ctx context.Context, st *store.Store, slotID int64) (r SlotAutoRepair, ok bool, err error) {
	raw, _, err := st.GetKV(ctx, KVSlotAutoRepair(slotID))
	if err != nil {
		return SlotAutoRepair{}, false, err
	}
	r, ok = parseSlotAutoRepair(raw)
	return r, ok, nil
}

// parseSlotAutoRepair reads a KVSlotAutoRepair value; ok is false for "" or
// a value it cannot read.
func parseSlotAutoRepair(s string) (SlotAutoRepair, bool) {
	var r SlotAutoRepair
	if s == "" || json.Unmarshal([]byte(s), &r) != nil || r.Started.IsZero() {
		return SlotAutoRepair{}, false
	}
	return r, true
}

// AutoRepairNote is what a broken pool slot's line in `magnum status` says
// of the daemon's own repair of it, at now, with slot_auto_repair_every
// every and the slot's last automatic repair r (ok: it has one): "magnum
// repairs it by itself, one broken slot at a time" once one is due, "magnum
// repairs it by itself at 18:40" while the last one's wait lasts, and
// "the automatic repair failed at 12:40; next at 18:40" after one failed
// ("…; magnum tries again by itself, one broken slot at a time" once the
// next is due). "" when every is 0: the daemon repairs nothing by itself.
func AutoRepairNote(r SlotAutoRepair, ok bool, every time.Duration, now time.Time) string {
	if every <= 0 {
		return ""
	}
	next := r.Started.Add(every)
	due := !ok || !now.Before(next)
	switch failed := ok && r.Failed != "" && !r.Ended.IsZero(); {
	case failed && due:
		return "the automatic repair failed at " + textx.Clock(r.Ended, now) + "; magnum tries again by itself, one broken slot at a time"
	case failed:
		return "the automatic repair failed at " + textx.Clock(r.Ended, now) + "; next at " + textx.Clock(next, now)
	case due:
		return "magnum repairs it by itself, one broken slot at a time"
	}
	return "magnum repairs it by itself at " + textx.Clock(next, now)
}

// autoRepairSlots queues, at a tick, the daemon's own repair of one broken
// pool slot (autoRepairJob, autoRepairPick says which) on the heavy worker,
// only when the worker has nothing else to do (heavyIdle: no provisioning,
// repair, release or other request queued or running, a reconcile aside),
// so at most one automatic repair is queued or runs across the daemon and
// it never runs beside another slot's setup. It starts none with [daemon]
// slot_auto_repair_every 0, while the memory hold is on (memory_hold.go)
// or the daemon stops, drains or holds for an infrastructure pause
// (holdReason). The provisioning's own disk check (pool.min_free_disk_gb)
// refuses a repair the disk has no room for, as it refuses yours.
func (e *Engine) autoRepairSlots(ctx context.Context) {
	every := e.cfg.Daemon.SlotAutoRepairEvery.Duration
	if every <= 0 || e.d.Slots == nil || !e.heavyIdle() {
		return
	}
	if _, held := e.memoryWait(); held || e.holdReason(ctx) != "" {
		return
	}
	sl, ok := e.autoRepairPick(ctx, every)
	if !ok {
		return
	}
	if e.d.DryRun {
		e.rec.Record(ctx, "slot:"+sl.Name, "repair", "repair "+sl.Name+" by itself (broken since "+textx.Clock(sl.UpdatedAt, e.now())+")")
		return
	}
	e.enqueueHeavy(autoRepairKey, func(ctx context.Context) error { return e.autoRepairJob(ctx, sl.ID) })
}

// autoRepairPick is the broken pool slot the automatic repair takes next:
// of the pools whose machine's services answer (poolWaits: a repair would
// fail on a service that is down), the slot broken longest (its updated_at,
// which its break set), not pinned and without a hold reason (a person's
// hold: the repair refuses it), whose last automatic repair began every or
// longer ago. A slot of the pool's open shared setup failure is left to its
// tries (shared_setup.go). A failed read of the registry picks none.
func (e *Engine) autoRepairPick(ctx context.Context, every time.Duration) (store.Slot, bool) {
	now := e.now()
	var pick store.Slot
	found := false
	for _, p := range e.cfg.Pools {
		sls, err := e.st.ListSlots(ctx, store.SlotFilter{RepoFullName: p.Repo, Kind: store.SlotKindPool, States: []string{store.SlotBroken}})
		if err != nil {
			e.warnUnlessStopped(ctx, err, "broken slots")
			return store.Slot{}, false
		}
		if len(sls) == 0 || e.poolWaits(ctx, p) != "" {
			continue
		}
		for _, s := range sls {
			if s.Pinned || s.HoldReason != nil || e.setups.has(ctx, s) || (found && !s.UpdatedAt.Before(pick.UpdatedAt)) {
				continue
			}
			r, ok, err := ReadSlotAutoRepair(ctx, e.st, s.ID)
			if err != nil {
				e.warnUnlessStopped(ctx, err, "the slot's automatic repair", "slot", s.Name)
				return store.Slot{}, false
			}
			if ok && now.Before(r.Started.Add(every)) {
				continue
			}
			pick, found = s, true
		}
	}
	return pick, found
}

// autoRepairJob is the daemon's own repair of pool slot id, on the heavy
// worker: the repair of `magnum slots repair` (repairSlot), on a slot that
// is still broken, unpinned and without a hold reason when the job starts (a
// repair of yours, a pin or a removal may have come first; the job then
// does nothing). It records the repair's start and end (KVSlotAutoRepair)
// and says each in an event: slot.auto_repair, then slot.auto_repaired, or
// slot.auto_repair_failed with when the next one runs. A failed repair
// leaves the slot broken with its error: a slot the repair left
// provisioning (a setup step failed, the disk check refused) goes back to
// broken, so neither the reconcile nor a PR waiting for a slot resumes its
// provisioning before the next automatic repair. A stop that cuts the
// repair ends nothing: the slot stays as the stop left it, and a later
// provisioning resumes it.
func (e *Engine) autoRepairJob(ctx context.Context, id int64) error {
	sl, err := e.st.SlotByID(ctx, id)
	if err != nil {
		return err
	}
	if sl.State != store.SlotBroken || sl.Pinned || sl.HoldReason != nil || e.setups.has(ctx, sl) {
		return nil
	}
	return e.runAutoRepair(ctx, sl, false, "", func() error {
		_, err := e.repairSlot(ctx, sl.Name, true)
		return err
	})
}

// runAutoRepair runs repair, an automatic repair of broken slot sl, between
// its records and events. shared says that it is a try of a setup failure
// that several slots share (shared_setup.go), which has its own waits; the
// events say so, since such failures are not the slot's. by is who asked for
// it, for its events ("" for the daemon itself).
func (e *Engine) runAutoRepair(ctx context.Context, sl store.Slot, shared bool, by string, repair func() error) error {
	id, rec := sl.ID, SlotAutoRepair{Started: e.now()}
	data := map[string]any{"slot": sl.Name}
	if shared {
		data["try_of"] = "shared_setup" // incidents' rule on failed repairs leaves it out
	}
	if by != "" {
		data["by"] = incidents.ByOperatorAgent
	}
	by = cmp.Or(by, " by itself")
	e.saveAutoRepair(ctx, id, rec)
	brokenFor := humanDuration(rec.Started.Sub(sl.UpdatedAt).Round(time.Minute))
	msg := "repairing " + sl.Name + by + ", broken for " + brokenFor
	if cause := deref(sl.LastError); cause != "" && !shared { // the shared failure's line says it
		msg += ": " + cause
	}
	data["broken_for"] = brokenFor
	e.event(ctx, "info", "slot:"+sl.Name, "slot.auto_repair", msg, data)
	err := repair()
	if ctx.Err() != nil {
		return err
	}
	rec.Ended = e.now()
	if err == nil {
		e.saveAutoRepair(ctx, id, rec)
		e.event(ctx, "info", "slot:"+sl.Name, "slot.auto_repaired",
			sl.Name+" repaired"+by+" (free) after "+brokenFor+" broken", data)
		return nil
	}
	rec.Failed = execx.Redact(err.Error())
	e.saveAutoRepair(ctx, id, rec)
	e.breakAgain(ctx, id, rec.Failed)
	delete(data, "broken_for")
	if shared {
		e.event(ctx, "warn", "slot:"+sl.Name, "slot.auto_repair_failed",
			fmt.Sprintf("the automatic repair of %s, a try of the setup failure it shares, failed: %s; it stays broken", sl.Name, clipCause(setupCause(err, stepRepair))), data)
		return err
	}
	next := rec.Started.Add(e.cfg.Daemon.SlotAutoRepairEvery.Duration)
	data["next"] = store.FormatTime(next)
	e.event(ctx, "warn", "slot:"+sl.Name, "slot.auto_repair_failed",
		fmt.Sprintf("the automatic repair of %s failed: %v; it stays broken, and magnum repairs it by itself again at %s (`magnum slots repair %s` tries now)",
			sl.Name, err, textx.Clock(next, rec.Ended), sl.Name),
		data)
	return err
}

// saveAutoRepair records slot id's automatic repair rec.
func (e *Engine) saveAutoRepair(ctx context.Context, id int64, rec SlotAutoRepair) {
	if b, err := json.Marshal(rec); err == nil {
		e.setKV(context.WithoutCancel(ctx), KVSlotAutoRepair(id), string(b))
	}
}

// breakAgain puts slot id back to broken after its automatic repair failed
// with why, when the repair left it provisioning, keeping the last error the
// slot manager recorded (why when it recorded none).
func (e *Engine) breakAgain(ctx context.Context, id int64, why string) {
	ctx = context.WithoutCancel(ctx)
	sl, err := e.st.SlotByID(ctx, id)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the slot after its automatic repair", "slot", id)
		return
	}
	if sl.State != store.SlotProvisioning {
		return
	}
	if err := e.st.TransitionSlot(ctx, id, []string{store.SlotProvisioning}, store.SlotBroken, func(u *store.SlotUpdate) {
		if deref(sl.LastError) == "" {
			u.Set("last_error", why)
		}
	}); err != nil {
		e.warnUnlessStopped(ctx, err, "mark the slot broken after its automatic repair", "slot", sl.Name)
	}
}
