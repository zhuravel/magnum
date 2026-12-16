package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/textx"
)

// On 2026-12-15 every slot of a pool broke within hours (their databases
// were dropped, so the schema reset failed twice), and every review waited
// some 18 hours for `magnum slots repair`, which fixed each slot in two
// minutes. The daemon now runs that repair by itself, one broken slot at a
// time, and the same slot again no sooner than [daemon]
// slot_auto_repair_every.

// breakSlot makes slot name broken with cause as its last error, as a schema
// reset that failed twice leaves it; its updated_at is the break's time.
func breakSlot(h *harness, name, cause string) {
	h.t.Helper()
	sl := h.slot(name)
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{sl.State}, store.SlotBroken, func(u *store.SlotUpdate) {
		u.Set("last_error", cause)
	}); err != nil {
		h.t.Fatal(err)
	}
}

// addPoolSlot registers pool slot n, free.
func addPoolSlot(h *harness, n int) {
	h.t.Helper()
	pool := h.cfg.Pools[0]
	if _, err := h.st.CreateSlot(h.ctx, store.Slot{Name: pool.Slot(n), RepoFullName: pool.Repo, Kind: store.SlotKindPool,
		Path: pool.Path(n), MainClone: pool.MainClone, State: store.SlotFree}); err != nil {
		h.t.Fatal(err)
	}
}

// repairsOf lists the repairs the fake slot manager ran.
func repairsOf(h *harness) []string {
	var out []string
	for _, c := range h.sl.all() {
		if strings.HasPrefix(c, "repair:") {
			out = append(out, c)
		}
	}
	return out
}

// autoRepairNow runs the tick's step on the test's goroutine, then the
// heavy job it queued, as the heavy worker does.
func autoRepairNow(h *harness) {
	h.t.Helper()
	h.e.autoRepairSlots(h.ctx)
	h.settle()
}

// autoRepairOf is slot name's record of its last automatic repair.
func autoRepairOf(h *harness, name string) (SlotAutoRepair, bool) {
	h.t.Helper()
	r, ok, err := ReadSlotAutoRepair(h.ctx, h.st, h.slot(name).ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return r, ok
}

// A broken pool slot is repaired at the daemon's tick with the repair of
// `magnum slots repair`: the slot is free again, slot.auto_repair and
// slot.auto_repaired say so (and not the request's slot.repaired), and the
// record keeps when it began. The same slot broken again within
// slot_auto_repair_every waits for it.
func TestTheDaemonRepairsABrokenPoolSlotByItselfAtItsTick(t *testing.T) {
	h := newHarness(t)
	breakSlot(h, "review1", "schema reset failed: ActiveRecord::NoDatabaseError")
	h.advance(time.Hour)
	h.startup() // the start's reconcile runs first, so the tick finds the heavy worker idle
	start := h.clock.Now()
	h.tick()
	if got := repairsOf(h); !slices.Equal(got, []string{"repair:review1"}) {
		t.Fatalf("repairs = %v, want review1's", got)
	}
	if sl := h.slot("review1"); sl.State != store.SlotFree {
		t.Fatalf("slot after the automatic repair: %+v", sl)
	}
	began := h.events("slot.auto_repair")
	if len(began) != 1 || began[0].Level != "info" ||
		began[0].Message != "repairing review1 by itself, broken for 1h: schema reset failed: ActiveRecord::NoDatabaseError" {
		t.Fatalf("slot.auto_repair events = %+v", began)
	}
	ended := h.events("slot.auto_repaired")
	if len(ended) != 1 || ended[0].Level != "info" || ended[0].Message != "review1 repaired by itself (free) after 1h broken" {
		t.Fatalf("slot.auto_repaired events = %+v", ended)
	}
	if evs := h.events("slot.repaired"); len(evs) != 0 {
		t.Errorf("the automatic repair wrote the request's event: %+v", evs)
	}
	if r, ok := autoRepairOf(h, "review1"); !ok || !r.Started.Equal(start) || r.Ended.IsZero() || r.Failed != "" {
		t.Fatalf("record = %+v (%v), want its start at %s and an end without a failure", r, ok, start)
	}

	breakSlot(h, "review1", "schema reset failed again")
	h.advance(6*time.Hour - time.Minute)
	autoRepairNow(h)
	if got := repairsOf(h); len(got) != 1 {
		t.Fatalf("repairs = %v: the slot was repaired again within slot_auto_repair_every", got)
	}
	h.advance(time.Minute)
	autoRepairNow(h)
	if got := repairsOf(h); len(got) != 2 || h.slot("review1").State != store.SlotFree {
		t.Fatalf("repairs = %v, slot %s: want a second repair once 6h passed", got, h.slot("review1").State)
	}
}

// Of two broken slots the one broken longest is repaired first, and one
// automatic repair at a time, never beside other slot work: a tick while a
// provisioning is queued queues no repair, a second tick before the heavy
// worker took the repair queues nothing, nor does a tick while the repair
// runs; the other slot's repair comes at a later tick.
func TestOnlyOneAutomaticRepairIsInFlightAndTheSlotBrokenLongestGoesFirst(t *testing.T) {
	h := newHarness(t)
	addPoolSlot(h, 2)
	breakSlot(h, "review2", "first")
	h.advance(time.Hour)
	breakSlot(h, "review1", "second")
	h.e.enqueueHeavy("provision:talkable/talkable", func(context.Context) error { return nil })
	h.e.autoRepairSlots(h.ctx)
	if n := len(h.e.heavy); n != 1 {
		t.Fatalf("%d heavy jobs queued, want the provisioning alone", n)
	}
	h.settle()
	if got := repairsOf(h); len(got) != 0 {
		t.Fatalf("repairs = %v beside a provisioning", got)
	}
	var queuedWhileRunning []int
	h.sl.onRepair = func(store.Slot) { // a tick while the repair runs
		h.e.autoRepairSlots(h.ctx)
		queuedWhileRunning = append(queuedWhileRunning, len(h.e.heavy))
	}
	h.e.autoRepairSlots(h.ctx)
	h.e.autoRepairSlots(h.ctx)
	if n := len(h.e.heavy); n != 1 {
		t.Fatalf("%d heavy jobs queued by two ticks, want the one repair", n)
	}
	h.settle()
	if got := repairsOf(h); !slices.Equal(got, []string{"repair:review2"}) {
		t.Fatalf("repairs = %v, want only review2's, the slot broken longest", got)
	}
	if !slices.Equal(queuedWhileRunning, []int{0}) {
		t.Fatalf("heavy jobs queued by a tick during the repair = %v, want none", queuedWhileRunning)
	}
	if sl := h.slot("review1"); sl.State != store.SlotBroken {
		t.Fatalf("review1 = %+v, want it still broken", sl)
	}
	autoRepairNow(h)
	if got := repairsOf(h); !slices.Equal(got, []string{"repair:review2", "repair:review1"}) {
		t.Fatalf("repairs = %v, want review1's at the next tick", got)
	}
}

// An automatic repair that fails leaves the slot broken with the repair's
// error, and says when the next one runs: the repair left the slot
// provisioning, which the reconcile resumes at once otherwise. The same
// slot is repaired again only slot_auto_repair_every after the failed
// repair began.
func TestAFailedAutomaticRepairLeavesTheSlotBrokenUntilItsWaitEnds(t *testing.T) {
	h := newHarness(t)
	breakSlot(h, "review1", "schema reset failed")
	h.sl.repairErr = errors.New("slots: step setup: bin/setup: exit status 1")
	start := h.clock.Now()
	autoRepairNow(h)
	sl := h.slot("review1")
	if sl.State != store.SlotBroken || deref(sl.LastError) != "slots: step setup: bin/setup: exit status 1" {
		t.Fatalf("slot after the failed repair: %s %q, want broken with the repair's error", sl.State, deref(sl.LastError))
	}
	failed := h.events("slot.auto_repair_failed")
	next := textx.Clock(start.Add(6*time.Hour), h.clock.Now())
	if len(failed) != 1 || failed[0].Level != "warn" ||
		!strings.Contains(failed[0].Message, "it stays broken, and magnum repairs it by itself again at "+next+" (`magnum slots repair review1` tries now)") {
		t.Fatalf("slot.auto_repair_failed events = %+v, want one that names %s", failed, next)
	}
	if evs := h.events("slot.repair_failed"); len(evs) != 0 {
		t.Errorf("the automatic repair wrote the request's event: %+v", evs)
	}
	if r, ok := autoRepairOf(h, "review1"); !ok || !r.Started.Equal(start) || r.Ended.IsZero() || !strings.Contains(r.Failed, "bin/setup") {
		t.Fatalf("record = %+v (%v), want the failure", r, ok)
	}
	reconcileNow(h)
	for _, c := range h.sl.all() {
		if strings.HasPrefix(c, "provision:") {
			t.Fatalf("slot calls %v: the reconcile resumed the failed repair's provisioning", h.sl.all())
		}
	}

	h.sl.repairErr = nil
	h.advance(6*time.Hour - time.Minute)
	autoRepairNow(h)
	if got := repairsOf(h); len(got) != 1 {
		t.Fatalf("repairs = %v: a failed slot was repaired again within slot_auto_repair_every", got)
	}
	h.advance(time.Minute)
	autoRepairNow(h)
	if got := repairsOf(h); len(got) != 2 || h.slot("review1").State != store.SlotFree {
		t.Fatalf("repairs = %v, slot %s: want the second repair once 6h passed", got, h.slot("review1").State)
	}
}

// slot_auto_repair_every 0 turns the automatic repair off: a broken slot
// waits for `magnum slots repair`, however long.
func TestSlotAutoRepairEveryZeroLeavesABrokenSlotToYou(t *testing.T) {
	h := newHarness(t, func(h *harness) { h.cfg.Daemon.SlotAutoRepairEvery.Duration = 0 })
	breakSlot(h, "review1", "schema reset failed")
	h.advance(48 * time.Hour)
	autoRepairNow(h)
	if got := repairsOf(h); len(got) != 0 {
		t.Fatalf("repairs = %v with slot_auto_repair_every 0", got)
	}
	if evs := h.events("slot.auto_repair"); len(evs) != 0 || h.slot("review1").State != store.SlotBroken {
		t.Fatalf("slot %s, events %+v: want it left broken", h.slot("review1").State, evs)
	}
}

// Your `magnum slots repair` is not held by the automatic repair's wait: it
// runs at once on a slot whose automatic repair failed a minute ago, with
// the request's own event, and leaves the automatic repair's record alone.
func TestAManualRepairIsNotHeldByTheAutomaticRepairsWait(t *testing.T) {
	h := newHarness(t)
	breakSlot(h, "review1", "schema reset failed")
	h.sl.repairErr = errors.New("slots: step setup: exit status 1")
	autoRepairNow(h)
	before, _ := autoRepairOf(h, "review1")
	h.sl.repairErr = nil
	h.advance(time.Minute)
	id := h.enqueue(ReqRepair, RepairPayload{Slot: "review1"})
	h.tick()
	if r := h.request(id); r.State != store.RequestDone || h.slot("review1").State != store.SlotFree {
		t.Fatalf("repair request: %s %q, slot %s", r.State, deref(r.Result), h.slot("review1").State)
	}
	if evs := h.events("slot.repaired"); len(evs) != 1 || evs[0].Message != "review1 repaired (request)" {
		t.Fatalf("slot.repaired events = %+v", evs)
	}
	if after, _ := autoRepairOf(h, "review1"); after != before {
		t.Fatalf("the manual repair changed the automatic repair's record: %+v, was %+v", after, before)
	}
	if got := repairsOf(h); len(got) != 2 {
		t.Fatalf("repairs = %v, want the failed automatic one and yours", got)
	}
}

// No automatic repair starts while the memory hold is on or the daemon
// drains for a restart.
func TestNoAutomaticRepairStartsUnderTheMemoryHoldOrADrain(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		hold func(h *harness)
	}{
		{"the memory hold", func(h *harness) { h.e.mem.hold.on.Store(&MemoryHold{Pressure: "warn", HighSince: h.clock.Now()}) }},
		{"a drain", func(h *harness) {
			if err := h.st.SetKV(h.ctx, KVDaemonDraining, "1"); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			breakSlot(h, "review1", "schema reset failed")
			tc.hold(h)
			autoRepairNow(h)
			if got := repairsOf(h); len(got) != 0 {
				t.Fatalf("repairs = %v under %s", got, tc.name)
			}
		})
	}
}

// pinSlot pins slot name (pin) or gives it a guard's hold reason.
func pinSlot(h *harness, name string, pin bool) {
	h.t.Helper()
	if err := h.st.UpdateSlotFields(h.ctx, h.slot(name).ID, func(u *store.SlotUpdate) {
		if pin {
			u.Set("pinned", true)
		} else {
			u.Set("hold_reason", "dirty_worktree")
		}
	}); err != nil {
		h.t.Fatal(err)
	}
}

// A broken slot you pinned or a guard holds is yours: the automatic repair
// takes the other broken slot, though that one broke later, and never the
// held one, which would keep the others waiting at every tick.
func TestTheAutomaticRepairLeavesAPinnedOrHeldSlotToYou(t *testing.T) {
	storetest.Parallel(t)
	for _, pin := range []bool{true, false} {
		t.Run(map[bool]string{true: "pinned", false: "held"}[pin], func(t *testing.T) {
			h := newHarness(t)
			addPoolSlot(h, 2)
			breakSlot(h, "review1", "first")
			h.advance(time.Hour)
			breakSlot(h, "review2", "second")
			pinSlot(h, "review1", pin)
			autoRepairNow(h)
			autoRepairNow(h)
			if got := repairsOf(h); !slices.Equal(got, []string{"repair:review2"}) {
				t.Fatalf("repairs = %v, want review2's alone", got)
			}
		})
	}
}

// An automatic repair queued before your own repair or pin reaches the slot
// does nothing: its job finds the slot no longer broken, or pinned.
func TestAQueuedAutomaticRepairFindsTheSlotRepairedOrPinnedAndDoesNothing(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name    string
		before  func(h *harness)
		repairs []string
	}{
		{"your repair", func(h *harness) {
			if _, err := h.e.repairSlot(h.ctx, "review1", false); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"repair:review1"}},
		{"your pin", func(h *harness) { pinSlot(h, "review1", true) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			breakSlot(h, "review1", "schema reset failed")
			h.e.autoRepairSlots(h.ctx)
			tc.before(h)
			h.settle()
			if got := repairsOf(h); !slices.Equal(got, tc.repairs) {
				t.Fatalf("repairs = %v after %s, want %v", got, tc.name, tc.repairs)
			}
			if evs := h.events("slot.auto_repair"); len(evs) != 0 {
				t.Fatalf("slot.auto_repair events = %+v after %s", evs, tc.name)
			}
		})
	}
}
