package factory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/tui"
)

// The walker of your own PR hangs on the PR work's fix row, which the
// fixer and the retake's walker use in the fix copy: its ask moves the
// row's workspace to the PR's folder, and agents.EnsureWorkspace parks the
// row for it. These tests hold the walk while another role uses the row,
// and take a busy row at the ask as a wait, never as a walk that needs you.

// setRetakeAtWork puts a retake of PR work id at work (on), or ends it.
func (r *ownQARig) setRetakeAtWork(id int64, on bool) {
	r.e.retakeMu.Lock()
	defer r.e.retakeMu.Unlock()
	if on {
		r.e.retakes[id] = &retakeSession{}
		return
	}
	delete(r.e.retakes, id)
}

// ownWaits steps n ticks and returns void's entry of your own PR's record.
func (r *ownQARig) ownWaits(n int) stagingQAEnv {
	r.t.Helper()
	for range n {
		r.step()
	}
	return r.ownEnv("void")
}

// Your own PR's walk does not start while another role uses the PR's fix
// row: the PR's retake walks its pages, a turn of the fixer's runs, or you
// are in a pane of the row. The env waits with why, no walker is asked,
// and nothing of it waits on you; once the row is free, the walk starts.
func TestYourOwnPRsWalkWaitsWhileItsFixRowIsInUse(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	w, err := r.reg.EnsurePRWork(r.ctx, ownRef.Repo, ownRef.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.setRetakeAtWork(w.ID, true)
	if env := r.ownWaits(3); env.State != StagingQAWaiting || !strings.Contains(env.Why, "retake") || env.inFlight() != nil {
		t.Fatalf("void while the PR's retake walks: %s %q, want it waiting with no walk", env.State, env.Why)
	}
	r.setRetakeAtWork(w.ID, false)
	r.rt.setFixAtWork("fx-fixer", false)
	if env := r.ownWaits(1); env.State != StagingQAWaiting || !strings.Contains(env.Why, "fx-fixer is at work on the PR's fix row") {
		t.Fatalf("void while the fixer's turn runs: %s %q", env.State, env.Why)
	}
	r.rt.setFixAtWork("fx-fixer", true)
	if env := r.ownWaits(1); env.State != StagingQAWaiting || !strings.Contains(env.Why, "you are in the fx-fixer pane of the PR's fix row") {
		t.Fatalf("void while you are in the fixer's pane: %s %q", env.State, env.Why)
	}
	if n := r.walkAsks(); n != 0 {
		t.Fatalf("%d walker asks while the row was in use, want none", n)
	}
	if row := ownScreenRow(t, r.screen()); row.Group == tui.GroupNeedsYou {
		t.Errorf("your PR's row while the row is in use: %+v, want it out of NEEDS YOU", row.WaitsOn)
	}
	r.rt.setFixAtWork("", false)
	r.ownToWalk("void")
}

// A fix row that cannot be read holds the walk too, as a row in use does:
// the walk may not move a row it cannot see. The env waits with why, no
// walker is asked and nothing waits on you; once the row reads, the walk
// starts. The staging walker's own turn at work on the row holds nothing.
func TestYourOwnPRsWalkWaitsWhileItsFixRowCannotBeRead(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	if _, err := r.reg.EnsurePRWork(r.ctx, ownRef.Repo, ownRef.Number); err != nil { // the row is the work's
		t.Fatal(err)
	}
	r.rt.setFixAtWorkErr(errors.New("agents: the row's workspace cannot be listed"))
	if env := r.ownWaits(3); env.State != StagingQAWaiting || !strings.Contains(env.Why, "the PR's fix row cannot be read") || env.inFlight() != nil {
		t.Fatalf("void while the row cannot be read: %s %q, want it waiting with no walk", env.State, env.Why)
	}
	if n := r.walkAsks(); n != 0 {
		t.Fatalf("%d walker asks while the row could not be read, want none", n)
	}
	if row := ownScreenRow(t, r.screen()); row.Group == tui.GroupNeedsYou {
		t.Errorf("your PR's row while the row cannot be read: %+v, want it out of NEEDS YOU", row.WaitsOn)
	}
	r.rt.setFixAtWorkErr(nil)
	r.rt.setFixAtWork(config.FactoryStagingWalkerRole, false)
	r.ownToWalk("void")
}

// A walker's ask that meets the PR's fix row busy (agents.ErrBusy: a turn
// that began after the walk started) or you in a pane of it
// (agents.ErrHumanActive) is a wait, not a walk that needs you: the run
// ends interrupted (cut "held", uncounted), the env waits with why, and
// nothing of it waits on you. The walk starts again once stagingHeldWait
// passed, not before.
func TestYourOwnPRsWalkerAskThatMeetsABusyRowWaits(t *testing.T) {
	for name, cause := range map[string]error{"a turn at work": agents.ErrBusy, "you in a pane": agents.ErrHumanActive} {
		t.Run(name, func(t *testing.T) {
			r := newOwnQARig(t)
			r.ownShown()
			r.rt.setAskFixErr(fmt.Errorf("ask fx-staging-walker of %s: agents: pr 9 moved: %w", prLabel(ownRef), cause))
			var env stagingQAEnv
			for range 6 {
				if env = r.ownWaits(1); len(env.Runs) > 0 && !env.Runs[0].Ended.IsZero() {
					break
				}
			}
			if len(env.Runs) != 1 || env.Runs[0].Outcome != walkInterrupted || env.Runs[0].Cut != stagingCutHeld {
				t.Fatalf("void's runs %+v, want one interrupted by the busy row", env.Runs)
			}
			if env.State != StagingQAWaiting || !strings.Contains(env.Why, "QA walks again") {
				t.Fatalf("void: %s %q, want it waiting to walk again", env.State, env.Why)
			}
			if row := ownScreenRow(t, r.screen()); row.Group == tui.GroupNeedsYou {
				t.Errorf("your PR's row: %+v, want it out of NEEDS YOU", row.WaitsOn)
			}
			if slices.ContainsFunc(r.ownNeeds(), func(n NeedItem) bool { return strings.Contains(n.Key, " QA on ") }) {
				t.Error("needs.json names your PR's QA after a busy row")
			}
			if evs := r.eventsWith("staging_qa", "the walker's ask met the PR's fix row in use"); len(evs) == 0 || evs[0].Phase != registry.PhaseInfo {
				t.Errorf("events %+v, want the wait said as info", evs)
			}
			r.rt.setAskFixErr(nil)
			if env := r.ownWaits(1); len(env.Runs) != 1 || !strings.Contains(env.Why, "walks again at") {
				t.Fatalf("void within the held wait: %d runs, %q; want no walk yet", len(env.Runs), env.Why)
			}
			r.clock.Add(stagingHeldWait)
			r.ownToWalk("void")
		})
	}
}
