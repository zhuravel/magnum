package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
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

// holdIdle has a PR of its own hold the slot name, last used idle ago.
func holdIdle(h *harness, name string, n int, idle time.Duration) {
	h.t.Helper()
	repo, err := h.st.UpsertRepo(h.ctx, store.Repo{NodeID: "R_1", Owner: "talkable", Name: "talkable", WatchOwner: "talkable", Mode: store.RepoModePool})
	if err != nil {
		h.t.Fatal(err)
	}
	up, err := h.st.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: repo.ID, NodeID: fmt.Sprintf("PR_%d", n), Number: n,
		URL: fmt.Sprintf("https://github.com/talkable/talkable/pull/%d", n), HeadSHA: fmt.Sprintf("a%d", n), GHState: store.GHOpen,
		InitialState: store.PRReviewed, Identity: "zhuravel"})
	if err != nil {
		h.t.Fatal(err)
	}
	sl := h.slot(name)
	if _, err := h.st.AssignSlot(h.ctx, up.PR.ID, sl.ID); err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{store.SlotClaimed}, store.SlotHeld, func(u *store.SlotUpdate) {
		u.Set("last_used_at", h.clock.Now().Add(-idle))
	}); err != nil {
		h.t.Fatal(err)
	}
}

// A pool whose slots are all held by reviewed PRs never had two free ones, so
// it never tried a version. The slots idle for a day, the longest idle first,
// give the room, and no more of them than the trial needs; once a day at
// most.
func TestAFullPoolMakesRoomForAToolTrial(t *testing.T) {
	h := trialHarness(t)
	addPoolSlot(h, 3)
	addPoolSlot(h, 4)
	holdIdle(h, "review1", 101, time.Hour)
	holdIdle(h, "review2", 102, 26*time.Hour)
	holdIdle(h, "review3", 103, 50*time.Hour)
	holdIdle(h, "review4", 104, 30*time.Hour)
	lookForTools(h)
	if got := triesOf(h); len(got) != 1 || got[0] != "try:review3:ruby:4.1.0" && got[0] != "try:review4:ruby:4.1.0" {
		t.Fatalf("trials = %v, want one in a slot it freed", got)
	}
	for name, want := range map[string]string{"review1": store.SlotHeld, "review2": store.SlotHeld, "review3": store.SlotFree, "review4": store.SlotFree} {
		if got := h.slot(name).State; got != want {
			t.Errorf("%s is %s, want %s", name, got, want)
		}
	}
	ev := h.events("slot.evict")
	if len(ev) != 2 || !strings.Contains(ev[0].Message, "review3") || !strings.Contains(ev[0].Message, "to try ruby 4.1.0") {
		t.Fatalf("events = %+v", ev)
	}
	holdIdle(h, "review3", 105, 48*time.Hour)
	holdIdle(h, "review4", 106, 48*time.Hour)
	lookForTools(h)
	if got := triesOf(h); len(got) != 1 {
		t.Fatalf("a second try the same day: %v", got)
	}
	h.clock.Add(roomForTrialEvery)
	lookForTools(h)
	if got := triesOf(h); len(got) != 2 {
		t.Fatalf("no try a day later: %v", got)
	}
}

// Nothing is evicted for a trial that could not run or would answer nothing.
func TestAToolTrialEvictsNothingInVain(t *testing.T) {
	storetest.Parallel(t)
	for name, set := range map[string]func(h *harness){
		"one slot short": func(h *harness) {
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("last_used_at", h.clock.Now()) }); err != nil {
				h.t.Fatal(err)
			}
		},
		"a pinned slot": func(h *harness) {
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
				h.t.Fatal(err)
			}
		},
		"a pull request that waits for its next round": func(h *harness) { trialPR(h, 101, store.PRRereviewPending) },
		"a pull request that needs a person":           func(h *harness) { trialPR(h, 101, store.PRNeedsAttention) },
		// The idle park ends an agent within the hour, unless something kept it: a draft in its composer.
		"an agent that is still there": func(h *harness) {
			ses, err := h.st.CreateSession(h.ctx, store.Session{PRID: h.pr(101).ID, Role: "codex-judge", AgentKind: new(agents.KindCodex), State: store.SessionLive})
			if err == nil {
				err = h.st.UpdateSession(h.ctx, ses.ID, func(u *store.SessionUpdate) { u.Set("last_prompt_at", h.clock.Now().Add(-48*time.Hour)) })
			}
			if err != nil {
				h.t.Fatal(err)
			}
		},
		"a longer min_warm":                  func(h *harness) { h.e.cfg.Daemon.MinWarm.Duration = 72 * time.Hour },
		"slots of an older slot_name":        func(h *harness) { h.e.cfg.Pools[0].SlotName = "slot{n}" },
		"a version that failed on this base": func(h *harness) { h.sl.pointless = true },
		"a drain":                            func(h *harness) { h.e.setKV(h.ctx, KVDaemonDraining, "1") },
		"the operator's pause":               func(h *harness) { h.e.setKV(h.ctx, store.KVDaemonPaused, "1") },
		"the memory hold":                    func(h *harness) { h.e.mem.hold.on.Store(&MemoryHold{HighSince: h.clock.Now()}) },
		"a broken slot": func(h *harness) {
			addPoolSlot(h, 3)
			breakSlot(h, "review3", "x")
		},
		"no newer version": func(h *harness) { h.sl.candidate = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := trialHarness(t)
			holdIdle(h, "review1", 101, 48*time.Hour)
			holdIdle(h, "review2", 102, 48*time.Hour)
			set(h)
			lookForTools(h)
			if got := triesOf(h); len(got) != 0 || h.slot("review1").State != store.SlotHeld || h.slot("review2").State != store.SlotHeld {
				t.Fatalf("trials = %v, slots %s and %s; want both held", got, h.slot("review1").State, h.slot("review2").State)
			}
		})
	}
}

// renameSlots gives slots, by pairs of an old and a new name, the names of an
// older layout.
func renameSlots(h *harness, names ...string) {
	h.t.Helper()
	for i := 0; i < len(names); i += 2 {
		if _, err := h.st.DB().ExecContext(h.ctx, "UPDATE slots SET name = ? WHERE name = ?", names[i+1], names[i]); err != nil {
			h.t.Fatal(err)
		}
	}
}

// "review01" is no slot of "review{n}", though its number reads: taking it
// back would give the trial nothing.
func TestAToolTrialTakesBackNoSlotOfAnOlderName(t *testing.T) {
	h := trialHarness(t)
	holdIdle(h, "review1", 101, 48*time.Hour)
	holdIdle(h, "review2", 102, 48*time.Hour)
	renameSlots(h, "review1", "review01", "review2", "review02")
	lookForTools(h)
	if got := triesOf(h); len(got) != 0 || h.slot("review01").State != store.SlotHeld || h.slot("review02").State != store.SlotHeld {
		t.Fatalf("trials = %v, slots %s and %s; want both held", got, h.slot("review01").State, h.slot("review02").State)
	}
}

// Two free slots of an older slot_name are no room for a trial, which needs a
// slot of the current one: one idle slot of those is taken back.
func TestAToolTrialNeedsASlotOfTheCurrentName(t *testing.T) {
	h := trialHarness(t)
	addPoolSlot(h, 3)
	renameSlots(h, "review1", "review01", "review2", "review02")
	holdIdle(h, "review3", 103, 48*time.Hour)
	lookForTools(h)
	if got := triesOf(h); !slices.Equal(got, []string{"try:review3:ruby:4.1.0"}) {
		t.Fatalf("trials = %v", got)
	}
}

// A round that takes the first slot as soon as it is free leaves too little
// room for the trial, and the second slot stays with its PR. An eviction that
// failed took no slot, so it may be tried again before the day is over.
func TestAToolTrialStopsTakingSlotsThatAreNotEnough(t *testing.T) {
	h := trialHarness(t)
	holdIdle(h, "review1", 101, 49*time.Hour)
	holdIdle(h, "review2", 102, 48*time.Hour)
	h.sl.releaseErr = errors.New("the park failed")
	lookForTools(h)
	if got := triesOf(h); len(got) != 0 || h.slot("review1").State != store.SlotHeld {
		t.Fatalf("trials = %v, review1 %s", got, h.slot("review1").State)
	}
	h.sl.releaseErr = nil
	h.sl.onRelease = func(store.Slot) {
		h.sl.onRelease = nil
		h.e.setKV(h.ctx, store.KVDaemonPaused, "1") // as good as a round: the pool may no longer be tried in
	}
	lookForTools(h)
	if got := triesOf(h); len(got) != 0 || h.slot("review1").State != store.SlotFree || h.slot("review2").State != store.SlotHeld {
		t.Fatalf("trials = %v, slots %s and %s; want review2 held", got, h.slot("review1").State, h.slot("review2").State)
	}
}

// A round that takes the slot freed first leaves the trial one short, whatever
// other idle slots there are: the next one it meant to take stays too.
func TestAToolTrialStopsWhenARoundTakesTheSlotItFreed(t *testing.T) {
	h := trialHarness(t)
	addPoolSlot(h, 3)
	holdIdle(h, "review1", 101, 50*time.Hour)
	holdIdle(h, "review2", 102, 49*time.Hour)
	holdIdle(h, "review3", 103, 48*time.Hour)
	if _, err := h.st.DB().ExecContext(h.ctx, `CREATE TRIGGER a_round AFTER UPDATE OF state ON slots WHEN NEW.state = 'free' AND NEW.name = 'review1'
		BEGIN UPDATE slots SET state = 'claimed' WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	lookForTools(h)
	if got := triesOf(h); len(got) != 0 || h.slot("review1").State != store.SlotClaimed || h.slot("review2").State != store.SlotHeld || h.slot("review3").State != store.SlotHeld {
		t.Fatalf("trials = %v, slots %s, %s and %s; want the last two held", got, h.slot("review1").State, h.slot("review2").State, h.slot("review3").State)
	}
}

// trialPR moves the PR with that number to state.
func trialPR(h *harness, number int, state string) {
	h.t.Helper()
	pr := h.pr(number)
	if err := h.st.TransitionPR(h.ctx, pr.ID, []string{pr.State}, state, nil); err != nil {
		h.t.Fatal(err)
	}
}

// A person who came to a PR while the other slot was taken back keeps theirs.
func TestAToolTrialLeavesTheSlotAPersonCameBackTo(t *testing.T) {
	h := trialHarness(t)
	holdIdle(h, "review1", 101, 49*time.Hour)
	holdIdle(h, "review2", 102, 48*time.Hour)
	h.sl.onRelease = func(store.Slot) {
		if err := h.st.UpdatePR(h.ctx, h.pr(102).ID, func(u *store.PRUpdate) { u.Set("human_active_at", h.clock.Now()) }); err != nil {
			t.Error(err)
		}
	}
	lookForTools(h)
	if got := triesOf(h); len(got) != 0 || h.slot("review1").State != store.SlotFree || h.slot("review2").State != store.SlotHeld {
		t.Fatalf("trials = %v, slots %s and %s; want review2 held and no trial", got, h.slot("review1").State, h.slot("review2").State)
	}
	if ev := h.events("slot.evict"); len(ev) != 1 {
		t.Fatalf("events = %+v, want review1's alone", ev)
	}
}

// A slot whose PR came back between the look and the job stays with it.
func TestAToolTrialEvictsNoSlotThatWasUsedMeanwhile(t *testing.T) {
	h := trialHarness(t)
	holdIdle(h, "review1", 101, 48*time.Hour)
	holdIdle(h, "review2", 102, 48*time.Hour)
	h.e.tryTools(h.ctx)
	if err := h.st.UpdateSlotFields(h.ctx, h.slot("review2").ID, func(u *store.SlotUpdate) { u.Set("last_used_at", h.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if got := triesOf(h); len(got) != 0 || h.slot("review1").State != store.SlotHeld || h.slot("review2").State != store.SlotHeld {
		t.Fatalf("trials = %v, slots %s and %s; want both held", got, h.slot("review1").State, h.slot("review2").State)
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
