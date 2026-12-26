package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// trialHarness is a pool with mise_tools, slots review1 and review2 free and
// a newer Ruby installed.
func trialHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(h *harness) { h.cfg.Pools[0].MiseTools = map[string]string{"ruby": "4"} })
	addPoolSlot(h, 2)
	h.sl.candidate = &slots.ToolCandidate{Tool: "ruby", Version: "4.1.0", From: "4.0.10"}
	return h
}

// triesOf lists the trials the fake slot manager ran.
func triesOf(h *harness) []string {
	return slices.DeleteFunc(h.sl.all(), func(c string) bool { return !strings.HasPrefix(c, "try:") })
}

// lookForTools runs the reconcile's step, then the heavy job it queued.
func lookForTools(h *harness) {
	h.t.Helper()
	h.e.tryTools(h.ctx)
	h.settle()
}

// The start's reconcile tries a newer installed version in one free slot,
// the one a claim takes last.
func TestTheReconcileTriesANewerToolVersionInOneFreeSlot(t *testing.T) {
	h := trialHarness(t)
	h.startup()
	h.tick()
	if got := triesOf(h); !slices.Equal(got, []string{"try:review2:ruby:4.1.0"}) {
		t.Fatalf("trials = %v", got)
	}
}

// With one free slot, a hold, or other work for the heavy worker no trial
// starts.
func TestNoToolTrialWithoutRoom(t *testing.T) {
	storetest.Parallel(t)
	for name, set := range map[string]func(h *harness){
		"one free slot": func(h *harness) { breakSlot(h, "review2", "x") },
		"one of two pinned": func(h *harness) {
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
				h.t.Fatal(err)
			}
		},
		"the memory hold": func(h *harness) { h.e.mem.hold.on.Store(&MemoryHold{HighSince: h.clock.Now()}) },
		"a drain":         func(h *harness) { h.e.setKV(h.ctx, KVDaemonDraining, "1") },
		"an infrastructure pause": func(h *harness) {
			h.e.pauseInfra(h.ctx, "network", errors.New("no route to host"), "")
			if h.e.holdReason(h.ctx) == "" {
				h.t.Fatal("no pause")
			}
		},
		"the operator's pause": func(h *harness) { h.e.setKV(h.ctx, store.KVDaemonPaused, "1") },
		"a broken slot": func(h *harness) {
			addPoolSlot(h, 3)
			breakSlot(h, "review3", "x")
		},
		"a dry run":        func(h *harness) { h.e.d.DryRun = true },
		"no newer version": func(h *harness) { h.sl.candidate = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := trialHarness(t)
			set(h)
			lookForTools(h)
			if got := triesOf(h); len(got) != 0 {
				t.Fatalf("trials = %v", got)
			}
		})
	}
	t.Run("a busy heavy worker", func(t *testing.T) {
		h := trialHarness(t)
		h.e.enqueueHeavy("evict:x", func(context.Context) error { return nil })
		lookForTools(h)
		if got := triesOf(h); len(got) != 0 {
			t.Fatalf("trials = %v", got)
		}
	})
}

// A slot of an older slot_name is no trial's: a stop would leave it to a
// provisioning that cannot name it.
func TestAToolTrialTakesASlotOfThePoolsLayout(t *testing.T) {
	h := trialHarness(t)
	for _, name := range []string{"old3", "review03"} {
		if _, err := h.st.CreateSlot(h.ctx, store.Slot{Name: name, RepoFullName: h.cfg.Pools[0].Repo, Kind: store.SlotKindPool,
			Path: "/x/" + name, MainClone: h.cfg.Pools[0].MainClone, State: store.SlotFree}); err != nil {
			t.Fatal(err)
		}
	}
	lookForTools(h)
	if got := triesOf(h); !slices.Equal(got, []string{"try:review2:ruby:4.1.0"}) {
		t.Fatalf("trials = %v", got)
	}
}

// A round that took a slot between the look and the job leaves one free: the
// job looks again and does nothing.
func TestAToolTrialLooksForRoomAgainWhenItStarts(t *testing.T) {
	h := trialHarness(t)
	h.e.tryTools(h.ctx)
	breakSlot(h, "review2", "x")
	h.settle()
	if got := triesOf(h); len(got) != 0 {
		t.Fatalf("trials = %v", got)
	}
}

// Two pools with a newer version get one trial at a time.
func TestOneToolTrialAcrossThePools(t *testing.T) {
	h := trialHarness(t)
	second := h.e.cfg.Pools[0]
	second.Repo, second.SlotName, second.SlotPath = "example/other", "other{n}", "/x/other{n}"
	h.e.cfg.Pools = []config.Pool{h.e.cfg.Pools[0], second}
	for n := 1; n <= 2; n++ {
		if _, err := h.st.CreateSlot(h.ctx, store.Slot{Name: second.Slot(n), RepoFullName: second.Repo, Kind: store.SlotKindPool,
			Path: second.Path(n), MainClone: second.MainClone, State: store.SlotFree}); err != nil {
			t.Fatal(err)
		}
	}
	lookForTools(h)
	if got := triesOf(h); len(got) != 1 {
		t.Fatalf("trials = %v, want one", got)
	}
}

// Only a slot the trial left broken is said, as any failed provisioning.
func TestATrialThatBrokeItsSlotIsAProvisioningFailure(t *testing.T) {
	h := trialHarness(t)
	h.sl.tryErr = slots.ErrHold{Reason: slots.HoldForeignAgent}
	lookForTools(h)
	h.sl.tryErr = errors.New("boom")
	lookForTools(h)
	if evs := h.events("pool.provision_failed"); len(evs) != 0 {
		t.Fatalf("events = %+v", evs)
	}
	breakAs := h.sl.tryErr
	addPoolSlot(h, 3)
	h.sl.onTry = func(sl store.Slot) { breakSlot(h, sl.Name, breakAs.Error()) }
	lookForTools(h)
	if evs := h.events("pool.provision_failed"); len(evs) != 1 || evs[0].Level != "warn" {
		t.Fatalf("events = %+v", evs)
	}
}

// The start's reconcile first pins the files that still name a selector.
func TestTheReconcilePinsTheToolsOfSlotsInUse(t *testing.T) {
	h := trialHarness(t)
	h.startup()
	h.tick()
	if calls := h.sl.all(); !slices.Contains(calls, "pin_tools:"+h.e.cfg.Pools[0].Repo) {
		t.Fatalf("calls = %v", calls)
	}
}
