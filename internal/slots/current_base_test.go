package slots

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
)

// brokenBase makes post_checkout fail on every checkout without fixed.txt,
// which a later commit of the base brings (fixBase).
func (h *harness) brokenBase() {
	h.fails = func(script, dir string) string {
		if script == h.pool.PostCheckout[0] && missing(filepath.Join(dir, "fixed.txt")) {
			return "the base's lockfile is broken"
		}
		return ""
	}
}

func (h *harness) fixBase() string {
	h.t.Helper()
	h.pushRemote("fixed.txt", "fixed\n")
	return gitT(h.t, filepath.Join(h.root, "origin.git"), "rev-parse", "master")
}

// stalledRelease is review1 with its release stopped at its deps, on a base
// that fails there.
func (h *harness) stalledRelease() store.Slot {
	h.t.Helper()
	sl, _ := h.claimedCheckout(7, h.shaPR7)
	h.brokenBase()
	if err := h.m.Release(h.ctx, sl, h.pool, "pr_closed"); err == nil {
		h.t.Fatal("the release passed on the broken base")
	}
	return h.slot(sl.Name)
}

// brokenSlot is review1 broken, on a base whose post_checkout fails.
func (h *harness) brokenSlot() store.Slot {
	h.t.Helper()
	sl := h.provisioned(1)
	h.brokenBase()
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{store.SlotFree}, store.SlotBroken, nil); err != nil {
		h.t.Fatal(err)
	}
	return h.slot(sl.Name)
}

func (h *harness) wantFreeAt(sl store.Slot, sha string) {
	h.t.Helper()
	got, head := h.slot(sl.Name), gitT(h.t, sl.Path, "rev-parse", "HEAD")
	if got.State != store.SlotFree || head != sha {
		h.t.Fatalf("slot %s at %s, last error %q; want it free at %s", got.State, head, store.Deref(got.LastError), sha)
	}
	if b := gitT(h.t, sl.Path, "rev-parse", "--abbrev-ref", "HEAD"); b != sl.Name {
		h.t.Fatalf("the slot is on %s, want its placeholder", b)
	}
}

// A release that stopped in its deps on a broken base resumes on the base as
// it is now; while the base stands still, it resumes where it stopped.
func TestAResumedReleaseRunsOnTheCurrentBase(t *testing.T) {
	h := newHarness(t)
	sl := h.stalledRelease()
	h.run.reset()
	if err := h.m.Release(h.ctx, sl, h.pool, "evicted"); err == nil {
		t.Fatal("the resumed release passed on the broken base")
	}
	h.wantNoGit(t, "switch")

	fixed := h.fixBase()
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "evicted"); err != nil {
		t.Fatalf("Release on the fixed base: %v", err)
	}
	h.wantFreeAt(sl, fixed)
}

// What the first try left in tracked files is saved before the second reset,
// as before the first, and a person's commit holds the slot.
func TestAResumedReleaseOnANewBaseLosesNoWork(t *testing.T) {
	t.Run("residue", func(t *testing.T) {
		h := newHarness(t)
		sl := h.stalledRelease()
		fixed := h.fixBase()
		writeFile(t, filepath.Join(sl.Path, "README"), "left behind\n")
		if err := h.m.Release(h.ctx, sl, h.pool, "evicted"); err != nil {
			t.Fatal(err)
		}
		h.wantFreeAt(sl, fixed)
		h.wantDiscarded(t, sl.Name, "README", "saved")
	})
	t.Run("a person's commit", func(t *testing.T) {
		h := newHarness(t)
		sl := h.stalledRelease()
		h.fixBase()
		mine := commitIn(t, sl.Path)
		wantHold(t, h.m.Release(h.ctx, sl, h.pool, "evicted"), HoldUnpushed)
		if head := gitT(t, sl.Path, "rev-parse", "HEAD"); head != mine {
			t.Fatalf("HEAD = %s, want the person's %s", head, mine)
		}
	})
}

// A person's commit made while the try fetches the base stays: the guard
// looks again before the checkout moves.
func TestACommitDuringATrysFetchIsKept(t *testing.T) {
	for name, op := range map[string]func(h *harness, sl store.Slot) error{
		"release": func(h *harness, sl store.Slot) error { return h.m.Release(h.ctx, sl, h.pool, "evicted") },
		"repair":  func(h *harness, sl store.Slot) error { return h.m.Repair(h.ctx, sl, h.pool) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			var sl store.Slot
			if name == "release" {
				sl = h.stalledRelease()
			} else {
				sl = h.brokenSlot()
			}
			h.fixBase()
			mine := ""
			h.atFetch(func() { mine = commitIn(t, sl.Path) })
			wantHold(t, op(h, sl), HoldUnpushed)
			if head := gitT(t, sl.Path, "rev-parse", "HEAD"); mine == "" || head != mine {
				t.Fatalf("HEAD = %s, want the person's %s", head, mine)
			}
			if got := h.slot(sl.Name); got.State != sl.State {
				t.Fatalf("slot %s, want it to stay %s", got.State, sl.State)
			}
		})
	}
}

// A stop in the middle of the second run resumes it, and the run ends on the
// new base whichever step it cut.
func TestAStopWhileAReleaseMovesToANewBaseLosesNothing(t *testing.T) {
	for _, step := range []string{"fetch_base", "reset", "render_mise", "deps"} {
		for _, at := range []steps.Point{steps.BeforeRun, steps.AfterRun} {
			t.Run(step+" "+string(at), func(t *testing.T) {
				h := newHarness(t)
				sl := h.stalledRelease()
				fixed := h.fixBase()
				crash := errors.New("crash")
				ctx := steps.WithFailpoint(h.ctx, func(_, name string, p steps.Point) error {
					if name == step && p == at {
						return crash
					}
					return nil
				})
				if err := h.m.Release(ctx, sl, h.pool, "evicted"); !errors.Is(err, crash) {
					t.Fatalf("err = %v, want the crash", err)
				}
				if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "evicted"); err != nil {
					t.Fatal(err)
				}
				h.wantFreeAt(sl, fixed)
			})
		}
	}
}

// A base that cannot be fetched keeps no release from going on: the failure
// may have been the machine's, and that is put right.
func TestAResumedReleaseGoesOnWithoutTheFetch(t *testing.T) {
	h := newHarness(t)
	sl := h.stalledRelease()
	h.fails = nil
	h.offline()
	if err := h.m.Release(h.ctx, sl, h.pool, "evicted"); err != nil {
		t.Fatal(err)
	}
	h.wantFreeAt(sl, h.shaMaster)
}

// offline fails every fetch.
func (h *harness) offline() {
	h.run.fakeGit = func(c execx.Cmd) bool { return len(c.Args) > 2 && c.Args[2] == "fetch" }
	h.fake.Rules = append(h.fake.Rules, execx.Rule{Prefix: []string{"git"},
		Result: execx.Result{Code: 128, Stderr: []byte("ssh: Could not resolve hostname github.com")}})
}

// The repair of a broken slot sets it up on the base as it is now, an
// ordinary one and one that proves the schema.
func TestARepairRunsOnTheCurrentBase(t *testing.T) {
	for _, prove := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "with the schema"}[prove], func(t *testing.T) {
			h := newHarness(t)
			sl := h.brokenSlot()
			if err := h.m.Repair(h.ctx, sl, h.pool); err == nil {
				t.Fatal("the repair passed on the broken base")
			}
			fixed := h.fixBase()
			writeFile(t, filepath.Join(sl.Path, "README"), "left behind\n")
			if prove {
				if err := h.m.ProveSchema(h.ctx, sl); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.m.Repair(h.ctx, h.slot(sl.Name), h.pool); err != nil {
				t.Fatalf("Repair on the fixed base: %v", err)
			}
			h.wantFreeAt(sl, fixed)
			h.wantDiscarded(t, sl.Name, "README", "saved")
		})
	}
}

// A repair never moves the checkout under a person, or off their commit: it
// is refused, the slot stays broken and no script runs.
func TestARepairOnANewBaseLosesNoWork(t *testing.T) {
	refused := func(t *testing.T, reason string, work func(h *harness, sl store.Slot)) {
		t.Helper()
		h := newHarness(t)
		sl := h.brokenSlot()
		h.fixBase()
		work(h, sl)
		head := gitT(t, sl.Path, "rev-parse", "HEAD")
		h.clearScripts()
		wantHold(t, h.m.Repair(h.ctx, sl, h.pool), reason)
		if got := h.slot(sl.Name); got.State != store.SlotBroken || len(h.scriptCalls("")) != 0 || gitT(t, sl.Path, "rev-parse", "HEAD") != head {
			t.Fatalf("slot %s, %d scripts; want it untouched", got.State, len(h.scriptCalls("")))
		}
	}
	t.Run("a commit", func(t *testing.T) {
		refused(t, HoldUnpushed, func(_ *harness, sl store.Slot) { commitIn(t, sl.Path) })
	})
	t.Run("an agent", func(t *testing.T) {
		refused(t, HoldForeignAgent, func(h *harness, sl store.Slot) { h.foreignAgent(sl.Path) })
	})
}

// While the base stands still, or cannot be fetched, a repair works in the
// checkout as it is and saves or resets nothing there.
func TestARepairOnTheSameBaseLeavesTheCheckoutAsItIs(t *testing.T) {
	for _, offline := range []bool{false, true} {
		h := newHarness(t)
		sl := h.brokenSlot()
		h.fails = nil
		if offline {
			h.offline()
		}
		writeFile(t, filepath.Join(sl.Path, "README"), "mine\n")
		h.run.reset()
		if err := h.m.Repair(h.ctx, sl, h.pool); err != nil {
			t.Fatal(err)
		}
		h.wantNoGit(t, "switch")
		if b, err := os.ReadFile(filepath.Join(sl.Path, "README")); err != nil || string(b) != "mine\n" {
			t.Fatalf("README = %q, %v", b, err)
		}
	}
}
