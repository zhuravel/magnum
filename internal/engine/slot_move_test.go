package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const buildFails = "Error: [BABEL]: Cannot find module '@babel/helper-plugin-utils'"

// buildBreaks makes the front-end build fail wherever in says so, at each
// step that sets a slot up, and returns the steps that ran ("step:slot").
func buildBreaks(h *harness, in func(step string, sl store.Slot) bool) *machineTools {
	m := &machineTools{}
	h.sl.mu.Lock()
	defer h.sl.mu.Unlock()
	h.sl.setup = func(step string, sl store.Slot) (string, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.runs = append(m.runs, step+":"+sl.Name)
		if !in(step, sl) {
			return stepDeps, nil
		}
		return stepDeps, webpackFails(sl)
	}
	return m
}

// goesOn lets n of the PR's retries come due.
func (h *harness) goesOn(n int) {
	h.t.Helper()
	for range n {
		h.advance(10 * time.Minute)
		h.tick()
	}
}

// firstSlot is the slot PR 2's first checkout ran in.
func firstSlot(t *testing.T, m *machineTools) string {
	t.Helper()
	for _, r := range m.all() {
		if name, ok := strings.CutPrefix(r, "checkout:"); ok {
			return name
		}
	}
	t.Fatal("no checkout ran")
	return ""
}

// On 2027-01-01 one slot's packages were damaged: its PR failed there three
// times and asked for attention. Now its last attempt runs in another slot,
// and nobody hears of the first.
func TestACheckoutThatKeepsFailingInOneSlotRunsInAnother(t *testing.T) {
	h := pooled(t, 3)
	bad := ""
	m := buildBreaks(h, func(step string, sl store.Slot) bool {
		if step == "checkout" && bad == "" {
			bad = sl.Name
		}
		return sl.Name == bad
	})
	h.linedUp(2)
	h.goesOn(5)
	h.wantState(2, store.PRReviewed)
	var checkouts []string
	for _, r := range m.all() {
		if strings.HasPrefix(r, "checkout:") {
			checkouts = append(checkouts, r)
		}
	}
	if len(checkouts) != 3 || checkouts[0] != checkouts[1] || checkouts[2] == checkouts[0] {
		t.Fatalf("checkouts = %q, want two in one slot and one in another", checkouts)
	}
	if got := toastsWith(h, "attention"); len(got) != 0 {
		t.Errorf("toasts = %q", got)
	}
	evs := h.setupEvents(eventOtherSlot)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "its checkout keeps failing in "+bad) || !strings.Contains(evs[0].Message, "@babel/helper-plugin-utils") {
		t.Errorf("%s = %+v", eventOtherSlot, evs)
	}
	if evs := h.setupEvents(eventOtherSlotOK); len(evs) != 1 {
		t.Errorf("%s = %+v", eventOtherSlotOK, evs)
	}
	// It fails on the base too, so the slot is broken, and the PR is not
	// kept in it: the automatic repair has it next.
	if sl := h.slot(bad); sl.PRID != nil || !slices.Contains([]string{store.SlotBroken, store.SlotProvisioning}, sl.State) {
		t.Errorf("slot %s = %s with PR %v, want it broken and without one", bad, sl.State, sl.PRID)
	}
}

// A PR whose own change breaks the build fails in a second slot too, while
// the first one works on the base: then it asks for attention, once, and the
// alert says that the change is the likely cause.
func TestAPRThatFailsInTwoSlotsAsksForAttention(t *testing.T) {
	h := pooled(t, 3)
	m := buildBreaks(h, func(step string, _ store.Slot) bool { return step == "checkout" })
	h.linedUp(2)
	h.goesOn(6)
	pr := h.wantState(2, store.PRNeedsAttention)
	if !strings.HasPrefix(deref(pr.LastError), "3 attempts on ") {
		t.Errorf("last error = %q", deref(pr.LastError))
	}
	first := firstSlot(t, m)
	if sl := h.slot(first); sl.State != store.SlotFree {
		t.Errorf("slot %s = %s, want it free: it works on the base", first, sl.State)
	}
	if evs := h.setupEvents(eventOtherSlot); len(evs) != 1 {
		t.Errorf("%d changes of slots, want 1", len(evs))
	}
	f, err := ReviewAgainFactsOf(h.ctx, h.st, h.cfg, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (attention.Failure{Stage: attention.StageDependencies, What: attention.WhatBuild, Blame: attention.BlameChange}); f.Failure != want {
		t.Errorf("failure = %+v, want %+v", f.Failure, want)
	}

	// A push is a new commit: it may change slots again.
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "c2"})
	h.tick()
	h.goesOn(6)
	h.wantState(2, store.PRNeedsAttention)
	if evs := h.setupEvents(eventOtherSlot); len(evs) != 2 {
		t.Errorf("%d changes of slots after a push, want 2", len(evs))
	}
}

// What keeps a PR in its slot: nothing else can take it, or the reason is not
// the slot's.
func TestWhatKeepsAPRInTheSlotItsCheckoutFailsIn(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		slots int
		prep  func(h *harness)
		text  string // the checkout's error, "" for the build's
	}{
		{"a pool of one", 1, nil, ""},
		{"a pinned PR", 3, func(h *harness) {
			if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
				h.t.Fatal(err)
			}
		}, ""},
		{"a commit that GitHub does not give", 3, nil, "slots: fetch PR #2: fatal: couldn't find remote ref refs/pull/2/head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pooled(t, tc.slots)
			m := buildBreaks(h, func(step string, _ store.Slot) bool { return step == "checkout" })
			if tc.text != "" {
				h.sl.setup = func(step string, sl store.Slot) (string, error) {
					m.mu.Lock()
					defer m.mu.Unlock()
					m.runs = append(m.runs, step+":"+sl.Name)
					if step != "checkout" {
						return "", nil
					}
					return "", fmt.Errorf("%s", tc.text)
				}
			}
			h.open(prSpec{n: 1, head: "base1"})
			h.startup()
			h.tick()
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "c1"})
			h.tick()
			if tc.prep != nil {
				tc.prep(h)
			}
			h.goesOn(6)
			h.wantState(2, store.PRNeedsAttention)
			if evs := h.setupEvents(eventOtherSlot); len(evs) != 0 {
				t.Errorf("%s = %+v", eventOtherSlot, evs)
			}
			if got := m.all(); len(got) != 3 || got[0] != got[1] || got[1] != got[2] {
				t.Errorf("steps = %q, want three checkouts in one slot", got)
			}
			f, err := ReviewAgainFactsOf(h.ctx, h.st, h.cfg, h.pr(2).ID)
			if err != nil || f.Failure.Blame != "" {
				t.Errorf("blame = %q, %v", f.Failure.Blame, err)
			}
		})
	}
}

// Work nobody saved keeps the PR in its slot: its last attempt runs there.
func TestASlotThatCannotBeLeftKeepsItsPR(t *testing.T) {
	h := pooled(t, 3)
	m := buildBreaks(h, func(step string, _ store.Slot) bool { return step == "checkout" })
	h.sl.mu.Lock()
	h.sl.releaseErr = slots.ErrHold{Reason: "changes nobody saved"}
	h.sl.mu.Unlock()
	h.linedUp(2)
	h.goesOn(6)
	h.wantState(2, store.PRNeedsAttention)
	if got := m.all(); len(got) != 3 || got[0] != got[2] {
		t.Errorf("steps = %q, want three checkouts in one slot", got)
	}
}

// While the only free slot is the one it left, the PR waits for another, but
// not for ever.
func TestAPRWaitsAnHourForAnotherSlot(t *testing.T) {
	h := pooled(t, 2)
	m := buildBreaks(h, func(step string, _ store.Slot) bool { return step == "checkout" })
	h.linedUp(2)
	h.goesOn(1)
	other := "review1"
	if firstSlot(t, m) == other {
		other = "review2"
	}
	if err := h.st.UpdateSlotFields(h.ctx, h.slot(other).ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
		t.Fatal(err)
	}
	h.goesOn(3)
	h.wantState(2, store.PRQueued)
	if got := len(m.all()); got != 3 { // two checkouts and the release
		t.Fatalf("%d steps = %q", got, m.all())
	}
	h.goesOn(6)
	h.wantState(2, store.PRNeedsAttention)
	if got := m.all(); got[len(got)-1] != "checkout:"+firstSlot(t, m) {
		t.Errorf("steps = %q", got)
	}
}

// Failures of another kind may have used the PR's attempts already: the
// first checkout that fails then still gives it one in another slot.
func TestAPRWithItsAttemptsUsedStillGetsAnotherSlot(t *testing.T) {
	h := pooled(t, 3)
	m := buildBreaks(h, func(step string, _ store.Slot) bool { return step == "checkout" })
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "c1"})
	h.tick()
	if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("attempts", maxAttempts-1) }); err != nil {
		t.Fatal(err)
	}
	h.goesOn(1)
	if pr := h.wantState(2, store.PRQueued); pr.Attempts != maxAttempts-1 {
		t.Fatalf("attempts = %d, want one left", pr.Attempts)
	}
	h.goesOn(3)
	h.wantState(2, store.PRNeedsAttention)
	if got := m.all(); got[0] == got[len(got)-1] || !strings.HasPrefix(got[len(got)-1], "checkout:") {
		t.Errorf("steps = %q, want the last checkout in another slot", got)
	}
}

// The PR's change is to blame only when the slot it failed in first works
// without it, and it failed in another one too, for the same cause.
func TestWhoIsToBlameForAFailedSetup(t *testing.T) {
	h := pooled(t, 2)
	h.linedUp(2)
	pr := h.pr(2)
	sls, err := h.st.ListSlots(h.ctx, store.SlotFilter{})
	if err != nil || len(sls) < 2 {
		t.Fatalf("slots = %v, %v", sls, err)
	}
	first, second := sls[0], sls[1]
	failed := func(sl store.Slot, output string) error {
		return fmt.Errorf("slots: deps %s: pnpm exec webpack: %w", sl.Name, &execx.ExitError{Code: 1, Stderr: strings.ReplaceAll(output, "$SLOT", sl.Path)})
	}
	const missing = "Error: Cannot find module '$SLOT/app/left'"
	why := slotless(setupCause(failed(first, missing), stepCheckout), first)
	for _, tc := range []struct {
		name string
		move slotMove
		slot store.Slot
		err  error
		want string
	}{
		{"two slots, and the first works", slotMove{Head: pr.HeadSHA, Left: movedFree, Why: why}, second, failed(second, missing), attention.BlameChange},
		{"the first slot is broken", slotMove{Head: pr.HeadSHA, Left: movedBroken, Why: why}, second, failed(second, missing), ""},
		{"it failed in one slot", slotMove{Head: pr.HeadSHA, Left: movedFree, Why: why}, first, failed(first, missing), ""},
		{"its checkout passed in the second", slotMove{Head: pr.HeadSHA, Left: movedFree, Passed: true, Why: why}, second, failed(second, missing), ""},
		{"an earlier commit's", slotMove{Head: "b0", Left: movedFree, Why: why}, second, failed(second, missing), ""},
		{"another cause in the second", slotMove{Head: pr.HeadSHA, Left: movedFree, Why: why}, second, failed(second, "Error: EACCES: permission denied, mkdir '$SLOT/tmp'"), ""},
		{"another file of the same name", slotMove{Head: pr.HeadSHA, Left: movedFree, Why: why}, second, failed(second, "Error: Cannot find module '/cache/left'"), ""},
		{"no cause named in either", slotMove{Head: pr.HeadSHA, Left: movedFree, Why: slotless(setupCause(failed(first, "Error: build failed"), stepCheckout), first)},
			second, failed(second, "Error: build failed"), ""},
		{"no checkout failed", slotMove{Head: pr.HeadSHA, Left: movedFree, Why: why}, second, nil, ""},
	} {
		tc.move.From = first.ID
		h.e.saveSlotMove(h.ctx, pr.ID, tc.move)
		job := &roundJob{pr: pr, pool: &h.cfg.Pools[0], slot: tc.slot, hasSlot: true, checkoutErr: tc.err}
		if got := h.e.blameOf(h.ctx, job, pr); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		stacked, base := pr, "feature-base" // the first slot proved another branch
		stacked.BaseRef = &base
		if got := h.e.blameOf(h.ctx, job, stacked); got != "" {
			t.Errorf("%s, on another base: %q", tc.name, got)
		}
	}
}

// moved is a harness in which PR 2 earned a move out of the slot it returns,
// while the heavy worker had no time to do it.
func moved(t *testing.T, err func(step string, sl store.Slot) error) (*harness, store.PR, store.Slot) {
	t.Helper()
	h := pooled(t, 3)
	h.sl.mu.Lock()
	h.sl.setup = func(step string, sl store.Slot) (string, error) { return stepDeps, err(step, sl) }
	h.sl.mu.Unlock()
	h.linedUp(2)
	h.goesOn(1) // the first checkout
	pr := h.pr(2)
	sl, serr := h.st.SlotByPR(h.ctx, pr.ID)
	if serr != nil {
		t.Fatal(serr)
	}
	h.e.saveSlotMove(h.ctx, pr.ID, slotMove{Head: pr.HeadSHA, From: sl.ID, Name: sl.Name, At: h.e.now()})
	return h, pr, sl
}

func webpackFails(sl store.Slot) error { return webpackPrints(sl, buildFails) }

func webpackPrints(sl store.Slot, output string) error {
	return fmt.Errorf("slots: deps %s: pnpm exec webpack --mode development: %w", sl.Name, &execx.ExitError{
		Cmd: execx.Cmd{Name: "mise", Args: []string{"-C", sl.Path, "exec", "--", "env", "A=b", "/bin/sh", "-c", "pnpm exec webpack"}}, Code: 1, Stderr: output})
}

// A commit that came since the move was decided did not fail anywhere: its PR
// keeps the slot, with its sessions.
func TestANewCommitKeepsTheSlotAnEarlierOneWasToLeave(t *testing.T) {
	h, pr, sl := moved(t, func(step string, sl store.Slot) error {
		if step == "checkout" {
			return webpackFails(sl)
		}
		return nil
	})
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("head_sha", "c2") }); err != nil {
		t.Fatal(err)
	}
	if err := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.slot(sl.Name); got.PRID == nil || *got.PRID != pr.ID || got.State != store.SlotHeld {
		t.Fatalf("slot = %s with PR %v, want it held by PR %d", got.State, got.PRID, pr.ID)
	}
}

// A release that began goes on, whatever is pushed meanwhile: else the PR
// would wait for it for ever.
func TestANewCommitDoesNotStopAReleaseThatBegan(t *testing.T) {
	h, pr, sl := moved(t, func(string, store.Slot) error {
		return errors.New("gitx: fetch main: fatal: couldn't find remote ref refs/heads/main")
	})
	run := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)
	if err := run(h.ctx); err == nil {
		t.Fatal("the release passed")
	}
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("head_sha", "c2") }); err != nil {
		t.Fatal(err)
	}
	now := h.slot(sl.Name)
	if g := h.e.slotMoveGate(h.ctx, &roundJob{pr: h.pr(2), pool: &h.cfg.Pools[0], slot: now, hasSlot: true}, now); g.text == "" {
		t.Error("the new commit forgot the release")
	}
	h.advance(otherSlotWait)
	if err := run(h.ctx); err == nil {
		t.Fatal("the release passed")
	}
	if got := h.slot(sl.Name); got.State != store.SlotBroken || got.PRID != nil {
		t.Errorf("slot = %s with PR %v, want it broken and the PR free", got.State, got.PRID)
	}
}

// Work that nobody saved keeps the PR in the slot, however long ago the move
// was decided, and a hold that ends lets it go.
func TestUnsavedWorkIsNeverBrokenAway(t *testing.T) {
	storetest.Parallel(t)
	for name, failed := range map[string]error{
		"a hold":             slots.ErrHold{Reason: "changes nobody saved"},
		"a save that failed": errors.New("slots: save the changes of review1: permission denied"),
	} {
		t.Run(name, func(t *testing.T) {
			var ended atomic.Bool
			h, pr, sl := moved(t, func(step string, sl store.Slot) error {
				switch {
				case step == "checkout":
					return webpackFails(sl)
				case ended.Load():
					return nil
				}
				return failed
			})
			key := fmt.Sprintf("slot.%d.save_failed", sl.ID)
			if _, hold := slots.AsHold(failed); !hold {
				h.e.setKV(h.ctx, key, `{"slot":"`+sl.Name+`","kind":"save"}`)
			}
			run := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)
			h.advance(2 * otherSlotWait)
			if err := run(h.ctx); err == nil {
				t.Fatal("the release passed")
			}
			if got := h.slot(sl.Name); got.PRID == nil || got.State != store.SlotReleasing {
				t.Errorf("slot = %s with PR %v, want the PR kept in it", got.State, got.PRID)
			}
			ended.Store(true)
			h.e.delKV(h.ctx, key)
			if err := run(h.ctx); err != nil {
				t.Fatal(err)
			}
			if m, _ := h.e.slotMoveOf(h.ctx, pr); m.Left != movedFree {
				t.Errorf("left %q once the hold ended", m.Left)
			}
		})
	}
}

// A schema that does not load, for no fault of the slot, keeps the PR an hour
// too, and not for ever.
func TestADirtySchemaKeepsThePRAnHour(t *testing.T) {
	h, pr, sl := moved(t, func(_ string, sl store.Slot) error { return webpackFails(sl) })
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{sl.State}, store.SlotDirtySchema, nil); err != nil {
		t.Fatal(err)
	}
	h.sl.mu.Lock()
	h.sl.releaseErr = errors.New("slots: release review1: the schema reload failed while MySQL does not answer")
	h.sl.mu.Unlock()
	run := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)
	for _, want := range []string{store.SlotDirtySchema, store.SlotBroken} {
		if err := run(h.ctx); err == nil {
			t.Fatal("the release passed")
		}
		if got := h.slot(sl.Name); got.State != want || (got.PRID == nil) != (want == store.SlotBroken) {
			t.Fatalf("slot = %s with PR %v, want %s", got.State, got.PRID, want)
		}
		h.advance(otherSlotWait)
	}
}

// The hour for another slot begins when the PR left the first one, not when
// that was decided: a daemon that stood still in between would else give it the
// first one again.
func TestTheHourForAnotherSlotBeginsWhenThePRLeft(t *testing.T) {
	h, pr, sl := moved(t, func(step string, sl store.Slot) error {
		if step == "checkout" {
			return webpackFails(sl)
		}
		return nil
	})
	h.advance(2 * otherSlotWait)
	if err := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.e.slotsToAvoid(h.ctx, pr); !slices.Equal(got, []int64{sl.ID}) {
		t.Errorf("slots to avoid = %v, want %d", got, sl.ID)
	}
}

// A release that cannot begin for a moment, such as when the panes cannot be
// listed, is tried again: it does not keep the PR in the slot.
func TestAReleaseThatCannotBeginIsTriedAgain(t *testing.T) {
	h, pr, sl := moved(t, func(step string, sl store.Slot) error {
		if step == "checkout" {
			return webpackFails(sl)
		}
		return nil
	})
	fail := func(err error) {
		h.sl.mu.Lock()
		defer h.sl.mu.Unlock()
		h.sl.releaseErr = err
	}
	run := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)
	fail(errors.New("slots: panes of review1: connection refused"))
	if err := run(h.ctx); err == nil {
		t.Fatal("the release passed")
	}
	fail(nil)
	if err := run(h.ctx); err != nil {
		t.Fatal(err)
	}
	if m, _ := h.e.slotMoveOf(h.ctx, pr); m.Left != movedFree {
		t.Errorf("left %q, want %q", m.Left, movedFree)
	}
}

// A slot that somebody removed never set the base up, so nothing says that the
// PR's change is to blame.
func TestARemovedSlotProvesNothing(t *testing.T) {
	h, pr, sl := moved(t, func(_ string, sl store.Slot) error { return webpackFails(sl) })
	if err := h.st.ReleaseSlot(h.ctx, sl.ID, []string{sl.State}, store.SlotRemoved, "removed"); err != nil {
		t.Fatal(err)
	}
	h.e.slotsToAvoid(h.ctx, pr)
	if m, _ := h.e.slotMoveOf(h.ctx, pr); m.Left != movedBroken {
		t.Errorf("left %q, want %q", m.Left, movedBroken)
	}
}

// Another job than the move's may end the release, such as the next try of a
// failure several slots shared: the hour begins then too.
func TestTheHourBeginsAlsoWhenAnotherJobEndedTheRelease(t *testing.T) {
	h, pr, sl := moved(t, func(step string, sl store.Slot) error {
		if step == "checkout" {
			return webpackFails(sl)
		}
		return nil
	})
	h.advance(2 * otherSlotWait)
	if err := h.e.evictJob(h.cfg.Pools[0], sl.ID)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.e.slotsToAvoid(h.ctx, pr); !slices.Equal(got, []int64{sl.ID}) {
		t.Errorf("slots to avoid = %v, want %d", got, sl.ID)
	}
	h.advance(otherSlotWait)
	if got := h.e.slotsToAvoid(h.ctx, pr); got != nil {
		t.Errorf("slots to avoid = %v an hour later", got)
	}
}

// A release that stops for no fault of the slot, such as a base branch GitHub
// does not give, leaves the slot releasing for its next try: an hour long,
// since the PR must not wait for ever.
func TestAReleaseThatFailsForNoFaultOfTheSlotBreaksItOnlyAfterAnHour(t *testing.T) {
	storetest.Parallel(t)
	for name, text := range map[string]string{
		"the fetch of the base":    "gitx: fetch main: git fetch exited 128: fatal: couldn't find remote ref refs/heads/main",
		"a guard that cannot look": "slots: panes of review1: permission denied",
		"a full disk":              "slots: deps review1: pnpm install: mise exited 228: ENOSPC: no space left on device, write",
	} {
		t.Run(name, func(t *testing.T) {
			h, pr, sl := moved(t, func(step string, sl store.Slot) error {
				if step == "checkout" {
					return webpackFails(sl)
				}
				return errors.New(text)
			})
			run := func() {
				if err := h.e.moveJob(h.cfg.Pools[0], pr.ID, sl.ID)(h.ctx); err == nil {
					t.Fatal("the release passed")
				}
			}
			run()
			m, _ := h.e.slotMoveOf(h.ctx, pr)
			if got := h.slot(sl.Name); got.State != store.SlotReleasing || got.PRID == nil || m.Left != "" {
				t.Fatalf("slot = %s with PR %v, left %q; want it releasing for the PR", got.State, got.PRID, m.Left)
			}
			h.advance(otherSlotWait)
			run()
			m, _ = h.e.slotMoveOf(h.ctx, pr)
			if got := h.slot(sl.Name); got.State != store.SlotBroken || got.PRID != nil || m.Left != movedBroken {
				t.Fatalf("slot = %s with PR %v, left %q; want it broken and the PR free", got.State, got.PRID, m.Left)
			}
		})
	}
}

// A failure several slots share is no reason to leave one: a PR that still
// holds its slot stays, and a release it stopped waits for the shared
// failure's own tries instead of running at each tick.
func TestASharedFailureHoldsAMove(t *testing.T) {
	storetest.Parallel(t)
	for _, state := range []string{store.SlotHeld, store.SlotReleasing} {
		t.Run(state, func(t *testing.T) {
			h, pr, sl := moved(t, func(_ string, sl store.Slot) error { return webpackFails(sl) })
			h.e.setups.save(h.ctx, map[string]*SharedSetup{sl.RepoFullName: {Pool: sl.RepoFullName, Since: h.e.now(), Slots: map[string]SetupSlot{sl.Name: {}}}})
			if state != sl.State {
				if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{sl.State}, state, nil); err != nil {
					t.Fatal(err)
				}
				sl.State = state
			}
			g := h.e.slotMoveGate(h.ctx, &roundJob{pr: pr, pool: &h.cfg.Pools[0], slot: sl, hasSlot: true}, sl)
			m, _ := h.e.slotMoveOf(h.ctx, pr)
			if held := state == store.SlotHeld; (g.text == "") != held || (m.Left == movedStays) != held {
				t.Errorf("gate %q, left %q", g.text, m.Left)
			}
			h.e.heavyMu.Lock()
			defer h.e.heavyMu.Unlock()
			if h.e.heavyKeys["evict:"+sl.RepoFullName] {
				t.Error("the release is queued all the same")
			}
		})
	}
}
