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
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// clickHarness is a harness with the buttons on whose slot review1 is held
// for the reviewed PR #2.
func clickHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, withButtons)
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.tick()
	h.wantState(2, store.PRReviewed)
	return h
}

// offeredRelease is what a button that releases review1 is made for now.
func (h *harness) offeredRelease() ReleaseExpect {
	h.t.Helper()
	x, why := OfferRelease(h.releaseFacts("review1"))
	if why != "" {
		h.t.Fatalf("no button for a release: %s", why)
	}
	return x
}

func (h *harness) releaseFacts(name string) ReleaseFacts {
	h.t.Helper()
	f, err := ReleaseFactsOf(h.ctx, h.st, h.cfg, h.slot(name).ID, h.clock.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	return f
}

func clickedRelease(receipt string, x ReleaseExpect) TargetPayload {
	return TargetPayload{Slot: "review1", Click: click(receipt), Expect: &x}
}

// releaseEnd sends a click for x and returns how it ended.
func (h *harness) releaseEnd(p TargetPayload) (state, result string) {
	h.t.Helper()
	id := enqueue(h, ReqRelease, p)
	h.e.handleRequests(h.ctx)
	h.settle()
	return requestEnd(h, id)
}

func (h *harness) wantReleaseRefused(p TargetPayload, words string) {
	h.t.Helper()
	if state, result := h.releaseEnd(p); state != store.RequestFailed || !strings.Contains(result, words) {
		h.t.Fatalf("release = %s: %q, want it refused with %q", state, result, words)
	}
}

// wantStays checks that review1 is held for PR #2 as it was, and how often
// it was released.
func (h *harness) wantStays(releases int) {
	h.t.Helper()
	if sl := h.slot("review1"); sl.State != store.SlotHeld || deref(sl.PRID) != h.pr(2).ID || deref(sl.LastError) != "" {
		h.t.Fatalf("slot review1 is %s for %d (%q), want it held for PR #2", sl.State, deref(sl.PRID), deref(sl.LastError))
	}
	if n := h.releases(); n != releases {
		h.t.Fatalf("%d releases, want %d", n, releases)
	}
}

func (h *harness) releases() int {
	h.sl.mu.Lock()
	defer h.sl.mu.Unlock()
	n := 0
	for _, c := range h.sl.calls {
		if strings.HasPrefix(c, "release:") {
			n++
		}
	}
	return n
}

func TestAClickReleasesAHeldSlotOnce(t *testing.T) {
	h := clickHarness(t)
	x := h.offeredRelease()
	if x.SlotID != h.slot("review1").ID || x.PRID != h.pr(2).ID || x.Assignment == 0 {
		t.Fatalf("offer = %+v", x)
	}
	p := clickedRelease("r-1", x)
	if state, res := h.releaseEnd(p); state != store.RequestDone || res != "released review1" {
		t.Fatalf("release = %s %q", state, res)
	}
	if sl := h.slot("review1"); sl.State != store.SlotFree || sl.PRID != nil {
		t.Fatalf("slot = %s for %d", sl.State, deref(sl.PRID))
	}
	if h.releases() != 1 || !slices.Contains(h.ag.calls, fmt.Sprintf("park:%d", x.PRID)) {
		t.Fatalf("calls: %v, %v", h.sl.calls, h.ag.calls)
	}
	h.wantClickEnded("r-1", store.ClickReleased)

	// The other button of the same card, then the first receipt again: one
	// finds nothing to release, the other its first result. Neither acts.
	h.wantReleaseRefused(clickedRelease("r-2", x), "not held")
	if got, err := h.e.releaseClick(h.ctx, p); err != nil || got != "released review1" {
		t.Errorf("the receipt again: %q %v", got, err)
	}
	other := x
	other.Assignment++
	if _, err := h.e.releaseClick(h.ctx, clickedRelease("r-1", other)); err == nil || !strings.Contains(err.Error(), "did something else before") {
		t.Errorf("the receipt on another offer: %v", err)
	}
	if h.releases() != 1 {
		t.Errorf("%d releases, want one", h.releases())
	}
}

// The slot was released and given to the same PR again: the old button is
// for the time before.
func TestAClickIsForItsAssignmentAlone(t *testing.T) {
	h := clickHarness(t)
	x := h.offeredRelease()
	if err := h.st.ReleaseSlot(h.ctx, x.SlotID, []string{store.SlotHeld}, store.SlotFree, "test"); err != nil {
		t.Fatal(err)
	}
	h.setPRState(2, store.PRQueued)
	if _, err := h.st.ClaimSlot(h.ctx, x.PRID, x.SlotID); err != nil {
		t.Fatal(err)
	}
	if err := h.st.TransitionSlot(h.ctx, x.SlotID, []string{store.SlotClaimed}, store.SlotHeld, nil); err != nil {
		t.Fatal(err)
	}
	h.setPRState(2, store.PRReviewed)
	if now := h.offeredRelease(); now.Assignment == x.Assignment || now.PRID != x.PRID {
		t.Fatalf("offers %+v and %+v, want the same PR in another assignment", x, now)
	}
	h.wantReleaseRefused(clickedRelease("r-1", x), "given out again")
	h.wantStays(0)
}

// holdsOfASlot are what keeps a slot from a click, with the refusal's words.
// offered says that only the daemon's look into the checkout finds it.
var holdsOfASlot = []struct {
	name    string
	hold    func(h *harness)
	words   string
	offered bool
}{
	{"a pinned slot", func(h *harness) {
		h.setSlotOf(h.pr(2).ID, func(u *store.SlotUpdate) { u.Set("pinned", true) })
	}, "pinned", false},
	{"a pinned PR", func(h *harness) { h.setPR(2, "pinned", true) }, "pinned", false},
	{"a guard's hold", func(h *harness) {
		h.setSlotOf(h.pr(2).ID, func(u *store.SlotUpdate) { u.Set("hold_reason", slots.HoldHeadDrift) })
	}, "is held", false},
	{"your typing a moment ago", func(h *harness) { h.setPR(2, "human_active_at", h.clock.Now()) }, "open for you", false},
	{"an open chat", func(h *harness) {
		v, err := OpenHold{Until: h.clock.Now().Add(time.Hour)}.marshal()
		if err != nil {
			h.t.Fatal(err)
		}
		h.setKV(KVPROpenHold(h.pr(2).ID), v)
		h.setPR(2, "pinned", true)
	}, "open for you", false},
	{"a fix", func(h *harness) { h.setKV(KVPRFix(h.pr(2).ID), "{}") }, "a fix", false},
	{"an agent at work", func(h *harness) {
		pr := h.pr(2)
		if _, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: "claude-1", State: store.SessionLive,
			AgentStatus: new(string(herdr.StatusWorking))}); err != nil {
			h.t.Fatal(err)
		}
	}, "an agent works", false},
	{"changes in the checkout", func(h *harness) { h.sl.dirtySlot = true }, "not committed", true},
	{"your agent in the slot", func(h *harness) { h.sl.guardErr = slots.ErrHold{Reason: slots.HoldForeignAgent} }, "an agent magnum did not start", true},
}

func (h *harness) setPR(n int, field string, v any) {
	h.t.Helper()
	if err := h.st.UpdatePR(h.ctx, h.pr(n).ID, func(u *store.PRUpdate) { u.Set(field, v) }); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) setPRState(n int, state string) {
	h.t.Helper()
	pr := h.pr(n)
	if err := h.st.TransitionPR(h.ctx, pr.ID, []string{pr.State}, state, nil); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) setKV(key, v string) {
	h.t.Helper()
	if err := h.st.SetKV(h.ctx, key, v); err != nil {
		h.t.Fatal(err)
	}
}

func TestAClickReleasesNoSlotInUse(t *testing.T) {
	storetest.Parallel(t)
	for _, c := range holdsOfASlot {
		t.Run(c.name, func(t *testing.T) {
			h := clickHarness(t)
			x := h.offeredRelease()
			c.hold(h)
			if _, why := OfferRelease(h.releaseFacts("review1")); (why == "") != c.offered || !c.offered && !strings.Contains(why, c.words) {
				t.Errorf("a button is refused with %q, want %q", why, c.words)
			}
			h.wantReleaseRefused(clickedRelease("r-1", x), c.words)
			h.wantStays(0)
			if _, taken, err := h.st.ClickByReceipt(h.ctx, "r-1"); taken || err != nil {
				t.Errorf("a refused click was taken (%v)", err)
			}
		})
	}
}

// A stop of the daemon cut the release after the click was taken: the next
// daemon looks at everything again before it goes on.
func TestAClickedReleaseSurvivesARestart(t *testing.T) {
	storetest.Parallel(t)
	cut := func(t *testing.T) (*harness, int64) {
		t.Helper()
		h := clickHarness(t)
		id := enqueue(h, ReqRelease, clickedRelease("r-1", h.offeredRelease()))
		h.e.handleRequests(h.ctx)
		ctx, cancel := context.WithCancel(h.ctx)
		h.sl.onRelease = func(store.Slot) { cancel() }
		h.e.drainHeavy(ctx)
		h.sl.onRelease = nil
		if state, _ := requestEnd(h, id); state != "" || h.slot("review1").State != store.SlotReleasing || h.clickRow("r-1").EndedAt != nil {
			t.Fatalf("after the stop: request %q, slot %s, click %+v", state, h.slot("review1").State, h.clickRow("r-1"))
		}
		h.e = New(h.d)
		return h, id
	}
	t.Run("nothing changed", func(t *testing.T) {
		h, id := cut(t)
		h.startup()
		h.tick()
		if state, res := requestEnd(h, id); state != store.RequestDone || res != "released review1" {
			t.Fatalf("request = %s %q", state, res)
		}
		h.wantClickEnded("r-1", store.ClickReleased)
	})
	for _, c := range holdsOfASlot {
		t.Run(c.name, func(t *testing.T) {
			h, id := cut(t)
			n := h.releases()
			c.hold(h)
			h.startup()
			h.tick()
			if state, res := requestEnd(h, id); state != store.RequestFailed || !strings.Contains(res, c.words) {
				t.Fatalf("request = %s %q, want it ended with %q", state, res, c.words)
			}
			if sl := h.slot("review1"); sl.State != store.SlotHeld {
				t.Errorf("the slot is %s, want it held again", sl.State)
			}
			if h.releases() != n {
				t.Error("the slot's release ran")
			}
		})
	}
}

// A release that fails, or finds an agent at work, before its reset gives
// the slot back and says so; it is not tried again behind your back.
func TestAClickedReleaseThatFailsGivesTheSlotBack(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		fail     func(h *harness)
		words    string
		releases int
	}{
		"an agent at work":  {func(h *harness) { h.ag.parkErr = fmt.Errorf("park: %w", agents.ErrBusy) }, "at work", 0},
		"the network fails": {func(h *harness) { h.sl.releaseErr, h.sl.releaseTouches = errors.New("fetch: no route"), true }, "its log says why", 1},
		"a change meanwhile": {func(h *harness) {
			h.sl.onRelease = func(store.Slot) { h.sl.mu.Lock(); h.sl.dirtySlot = true; h.sl.mu.Unlock() }
		}, "not committed", 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := clickHarness(t)
			c.fail(h)
			h.wantReleaseRefused(clickedRelease("r-1", h.offeredRelease()), c.words)
			h.wantStays(c.releases)
			if got := h.clickRow("r-1"); got.EndedAt == nil || !strings.Contains(got.Outcome, c.words) {
				t.Errorf("click = %+v", got)
			}
			if !h.hasEvent("slot:review1", "slot.release_kept") {
				t.Error("no event says why the slot stays")
			}
			h.tick()
			h.wantStays(c.releases)
		})
	}
}

// While a round, an open or a fix holds the PR the click changes nothing.
func TestAClickReleasesNothingUnderOtherWork(t *testing.T) {
	h := clickHarness(t)
	x := h.offeredRelease()
	if !h.e.reserveSlotWork(x.PRID, "the fixer is at work") {
		t.Fatal("no reservation")
	}
	h.wantReleaseRefused(clickedRelease("r-1", x), "the fixer is at work")
	h.e.endEviction(x.PRID)
	h.wantStays(0)
}

// A click takes no option, and never a worktree of one PR; nothing is taken
// late or for another slot than the button's.
func TestAClickReleasesOnlyWhatItsButtonNames(t *testing.T) {
	h := clickHarness(t)
	x := h.offeredRelease()
	forced := clickedRelease("r-1", x)
	forced.Force = true
	h.wantReleaseRefused(forced, "takes no options")
	other := clickedRelease("r-2", x)
	other.Slot = "review2"
	h.wantReleaseRefused(other, "another slot")
	pr1 := clickedRelease("r-3", x)
	pr1.PRTarget = PRTarget{Ref: "talkable/talkable#1"}
	h.wantReleaseRefused(pr1, "another PR")

	pr := h.pr(1)
	w, err := h.st.CreateSlot(h.ctx, store.Slot{Kind: store.SlotKindPerPR, Name: "talkable-pr1", RepoFullName: "talkable/talkable",
		Path: h.layout.Home + "/wt-1", MainClone: h.layout.Home + "/talkable", State: store.SlotHeld, PRID: &pr.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, why := OfferRelease(h.releaseFacts("talkable-pr1")); !strings.Contains(why, "not a slot of a pool") {
		t.Errorf("a per-PR worktree's button is refused with %q", why)
	}
	wt := TargetPayload{Click: click("r-4"), Expect: &ReleaseExpect{SlotID: w.ID, PRID: pr.ID, Assignment: x.Assignment}}
	h.wantReleaseRefused(wt, "not a slot of a pool")

	late := enqueue(h, ReqRelease, clickedRelease("r-5", x))
	h.advance(clickTTL + time.Minute)
	h.e.handleRequests(h.ctx)
	h.settle()
	if state, res := requestEnd(h, late); state != store.RequestFailed || !strings.Contains(res, "waited longer") {
		t.Errorf("a late click = %s %q", state, res)
	}
	h.wantStays(0)
}

// `magnum release` asks nothing of a click: a change in the checkout does
// not stop it, and it leaves no record of one.
func TestACommandsReleaseIsAsBefore(t *testing.T) {
	h := clickHarness(t)
	h.sl.dirtySlot = true
	if state, res := h.releaseEnd(TargetPayload{Slot: "review1"}); state != store.RequestDone {
		t.Fatalf("release = %s %q", state, res)
	}
	if sl := h.slot("review1"); sl.State != store.SlotFree {
		t.Fatalf("slot = %s", sl.State)
	}
	if slices.ContainsFunc(h.sl.calls, func(c string) bool { return strings.HasPrefix(c, "guard_clean:") }) {
		t.Error("the command's release looked for a click's")
	}
}
