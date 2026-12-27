package slots

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
)

// clickedSlot is a held slot of PR 8 whose release a click r-1 asked for.
func (h *harness) clickedSlot() (store.Slot, store.PR) {
	h.t.Helper()
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	h.toHeld(sl)
	a, err := h.openAssignment(pr.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, first, err := h.st.TakeReleaseClick(h.ctx, store.ReleaseTake{Steps: "slot:" + sl.Name + ":release",
		Click: store.Click{Receipt: "r-1", PRID: pr.ID, SlotID: sl.ID, AssignmentID: a.ID}}); err != nil || !first {
		h.t.Fatalf("take the click: %v %v", first, err)
	}
	return h.slot(sl.Name), pr
}

func (h *harness) toHeld(sl store.Slot) {
	h.t.Helper()
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{store.SlotClaimed}, store.SlotHeld, nil); err != nil {
		h.t.Fatal(err)
	}
}

// wantClick checks how the click r-1 ended, and that the slot is in state.
func (h *harness) wantClick(name, state, outcome string) {
	h.t.Helper()
	c, ok, err := h.st.ClickByReceipt(h.ctx, "r-1")
	if err != nil || !ok || c.EndedAt == nil || !strings.Contains(c.Outcome, outcome) {
		h.t.Fatalf("click = %+v (%v %v), want it ended with %q", c, ok, err, outcome)
	}
	if got := h.slot(name); got.State != state || store.Deref(got.HoldReason) != "" || store.Deref(got.LastError) != "" {
		h.t.Fatalf("slot %s: hold %q, last error %q; want %s and neither", got.State, store.Deref(got.HoldReason), store.Deref(got.LastError), state)
	}
}

// crashAt runs the release of sl up to the point at of the step name.
func (h *harness) crashAt(sl store.Slot, name string, at steps.Point) {
	h.t.Helper()
	crash := errors.New("crash")
	ctx := steps.WithFailpoint(h.ctx, func(_, step string, p steps.Point) error {
		if step == name && p == at {
			return crash
		}
		return nil
	})
	if err := h.m.Release(ctx, sl, h.pool, "released"); !errors.Is(err, crash) {
		h.t.Fatalf("err = %v, want the crash", err)
	}
}

func TestAClickReleasesACleanSlot(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.clickedSlot()
	if err := h.m.Release(h.ctx, sl, h.pool, "released"); err != nil {
		t.Fatal(err)
	}
	h.wantClick(sl.Name, store.SlotFree, store.ClickReleased)
	if head := gitT(t, sl.Path, "rev-parse", "HEAD"); head != h.shaMaster {
		t.Fatalf("HEAD = %s, want master", head)
	}
	if c, _, _ := h.st.ClickByReceipt(h.ctx, "r-1"); c.MovedTo != h.shaMaster {
		t.Errorf("reset to %q, want the click to record %s", c.MovedTo, h.shaMaster)
	}
}

// clickSpoils are what a click's release must not take from anybody, each
// with the words the click ends with.
var clickSpoils = []struct {
	name  string
	spoil func(t *testing.T, h *harness, sl store.Slot, pr store.PR)
	words string
}{
	{"a tracked change", func(t *testing.T, _ *harness, sl store.Slot, _ store.PR) {
		t.Helper()
		writeIn(t, sl, "README", "human edit\n")
	}, "not committed"},
	{"an untracked file", func(t *testing.T, _ *harness, sl store.Slot, _ store.PR) {
		t.Helper()
		writeIn(t, sl, "notes.txt", "scratch\n")
	}, "not committed"},
	{"a commit", func(t *testing.T, _ *harness, sl store.Slot, _ store.PR) {
		t.Helper()
		humanCommit(t, sl.Path)
	}, "not at the commit magnum put it on"},
	{"a merge in progress", func(t *testing.T, _ *harness, sl store.Slot, _ store.PR) {
		t.Helper()
		dir := gitT(t, sl.Path, "rev-parse", "--absolute-git-dir")
		if err := os.WriteFile(filepath.Join(dir, "MERGE_HEAD"), []byte(gitT(t, sl.Path, "rev-parse", "HEAD")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}, "in progress"},
	{"a pinned slot", func(t *testing.T, h *harness, sl store.Slot, _ store.PR) {
		t.Helper()
		if err := h.st.UpdateSlotFields(h.ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
			t.Fatal(err)
		}
	}, "pinned"},
	{"a pinned PR", func(t *testing.T, h *harness, _ store.Slot, pr store.PR) {
		t.Helper()
		if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", true) }); err != nil {
			t.Fatal(err)
		}
	}, "pinned"},
	{"your agent", func(_ *testing.T, h *harness, sl store.Slot, _ store.PR) { h.foreignAgent(sl.Path) }, "an agent magnum did not start"},
}

func writeIn(t *testing.T, sl store.Slot, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(sl.Path, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// treeOf is what a release must leave as it is.
func treeOf(t *testing.T, sl store.Slot) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(sl.Path, "README"))
	if err != nil {
		t.Fatal(err)
	}
	return gitT(t, sl.Path, "rev-parse", "HEAD") + "\n" + gitT(t, sl.Path, "status", "--porcelain") + "\n" + string(b)
}

// What came into the slot after the click ends the release, also one that
// another daemon resumes, up to right before the reset: nothing of the tree
// changes and the slot is held for its PR again.
func TestAClicksReleaseTouchesNothingThatCameSince(t *testing.T) {
	for _, d := range clickSpoils {
		for _, when := range []string{"before it starts", "before it aborts", "before the reset"} {
			t.Run(d.name+", "+when, func(t *testing.T) {
				h := newHarness(t)
				sl, pr := h.clickedSlot()
				ctx, before := h.ctx, ""
				spoil := func() { d.spoil(t, h, sl, pr); before = treeOf(t, sl) }
				switch when {
				case "before it starts":
					spoil()
				case "before it aborts":
					h.crashAt(sl, "abort_in_progress", steps.BeforeRun)
					spoil()
				default: // within one run of the release, after every earlier look
					ctx = steps.WithFailpoint(h.ctx, func(_, step string, at steps.Point) error {
						if step == "reset" && at == steps.BeforeRun {
							spoil()
						}
						return nil
					})
				}
				err := h.m.Release(ctx, h.slot(sl.Name), h.pool, "released")
				kept, ok := errors.AsType[ReleaseKeptError](err)
				if !ok || !strings.Contains(kept.Why, d.words) {
					t.Fatalf("err = %v, want the release kept back with %q", err, d.words)
				}
				if after := treeOf(t, sl); after != before {
					t.Errorf("the tree changed:\n%s\nwant\n%s", after, before)
				}
				h.wantClick(sl.Name, store.SlotHeld, d.words)
				if a, err := h.openAssignment(pr.ID); err != nil || store.Deref(h.slot(sl.Name).PRID) != pr.ID {
					t.Errorf("the slot lost its PR: %+v %v", a, err)
				}
			})
		}
	}
}

// GuardClean refuses the same before a click is taken, and saves no hold.
func TestGuardCleanRefusesWhatAResetWouldTake(t *testing.T) {
	for _, d := range clickSpoils {
		t.Run(d.name, func(t *testing.T) {
			h := newHarness(t)
			sl, pr := h.claimedCheckout(8, h.shaPR8)
			h.toHeld(sl)
			if err := h.m.GuardClean(h.ctx, h.slot(sl.Name), h.pool); err != nil {
				t.Fatalf("a clean slot: %v", err)
			}
			d.spoil(t, h, sl, pr)
			if why := ClickRefusal(h.m.GuardClean(h.ctx, h.slot(sl.Name), h.pool)); !strings.Contains(why, d.words) {
				t.Fatalf("refused with %q, want %q", why, d.words)
			}
			if got := h.slot(sl.Name); store.Deref(got.HoldReason) != "" {
				t.Errorf("a look saved the hold %s", *got.HoldReason)
			}
		})
	}
}

// Once the slot is reset nothing of the PR is left in it, so the release
// goes on after a crash.
func TestAClicksReleaseGoesOnAfterItsReset(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.clickedSlot()
	h.crashAt(sl, "reset", steps.AfterRun)
	if got := h.slot(sl.Name); got.State != store.SlotReleasing {
		t.Fatalf("state after the crash = %s", got.State)
	}
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "evicted"); err != nil {
		t.Fatal(err)
	}
	h.wantClick(sl.Name, store.SlotFree, store.ClickReleased)
}

// A look that a stop of the daemon cut ends nothing: the next daemon looks.
func TestAStoppedLookKeepsTheClick(t *testing.T) {
	h := newHarness(t)
	sl, _ := h.clickedSlot()
	ctx, cancel := context.WithCancel(h.ctx)
	cancel()
	if err := h.m.Release(ctx, sl, h.pool, "released"); err == nil {
		t.Fatal("a cancelled release said it was done")
	}
	if c, ok, err := h.st.OpenReleaseClick(h.ctx, sl.ID); err != nil || !ok || h.slot(sl.Name).State != store.SlotReleasing {
		t.Fatalf("click %+v %v %v, slot %s: want both as they were", c, ok, err, h.slot(sl.Name).State)
	}
}
