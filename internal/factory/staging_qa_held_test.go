package factory

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/tui"
)

// A hold of the walker's start that lasts hours (its kind's pause, Codex's
// budget) is seen before a walk begins, so it costs no browser, no sign-in
// and no run; asks that keep meeting a hold or a busy row at one head are
// bounded; and a valid verdict the cap could not judge is kept.

// walkerKind makes the staging walker role run on kind.
func walkerKind(t *testing.T, cfg *config.Config, kind string) {
	t.Helper()
	i := slices.IndexFunc(cfg.Factory.Roles, func(r config.Role) bool { return r.Name == config.FactoryStagingWalkerRole })
	if i < 0 {
		t.Fatal("no staging walker role")
	}
	cfg.Factory.Roles[i].Kind = kind
}

// A pause of the walker's kind (a usage limit until its reset, a logout,
// an overload), or Codex's budget at its soft cap for a walker on Codex,
// holds the walk before it begins: over ticks well past stagingHeldWait,
// no browser starts, no sign-in runs, no run is added and no walk's event
// is written; the env waits with the hold's words, and nothing of it waits
// on you. Once the pause lifts, the walk starts.
func TestAWalkerHoldThatLastsBeginsNoWalk(t *testing.T) {
	pause := &runtime.WaitError{Who: "usage", What: "claude's usage limit, till 18:00"}
	for _, tc := range []struct {
		name        string
		hold, lift  func(r *ownQARig)
		words       string
		walksLifted bool
	}{
		{"the walker's kind paused", func(r *ownQARig) { r.rt.setPaused(config.KindClaude, pause) },
			func(r *ownQARig) { r.rt.setPaused(config.KindClaude, nil) }, "claude's usage limit, till 18:00", true},
		{"Codex's budget for a walker on Codex", func(r *ownQARig) {
			walkerKind(t, r.cfg, config.KindCodex)
			r.codex.set(95, nil)
		}, nil, "codex at 95%", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnQARig(t)
			r.ownShown()
			tc.hold(r)
			var env stagingQAEnv
			for range 8 {
				env = r.ownWaits(1)
				r.clock.Add(stagingHeldWait)
			}
			if env.State != StagingQAWaiting || !strings.Contains(env.Why, tc.words) || len(env.Runs) != 0 {
				t.Fatalf("void under a lasting hold: %s %q, %d runs; want it waiting with the hold's words and no run", env.State, env.Why, len(env.Runs))
			}
			if b := r.copies.log().browsers; len(b) != 0 || len(r.signIns) != 0 || r.walkAsks() != 0 {
				t.Fatalf("a walk began under the hold: browsers %v, sign-ins %v, asks %d", b, r.signIns, r.walkAsks())
			}
			if evs := r.eventsWith("staging_qa", "begins"); len(evs) != 0 {
				t.Fatalf("events %+v, want none of a walk", evs)
			}
			if row := ownScreenRow(t, r.screen()); row.Group == tui.GroupNeedsYou {
				t.Errorf("your PR's row under the hold: %+v, want it out of NEEDS YOU", row.WaitsOn)
			}
			if !tc.walksLifted {
				return
			}
			tc.lift(r)
			r.ownToWalk("void")
		})
	}
	t.Run("a task's walk", func(t *testing.T) {
		r := newStagingQARig(t)
		r.rt.setPaused(config.KindClaude, pause)
		for range 6 {
			r.step()
			r.clock.Add(stagingHeldWait)
		}
		if got := r.env("void"); got.State != StagingQAWaiting || !strings.Contains(got.Why, "claude's usage limit") || len(got.Runs) != 0 {
			t.Fatalf("the task's void under the pause: %s %q, %d runs", got.State, got.Why, len(got.Runs))
		}
		if b := r.copies.log().browsers; len(b) != 0 || len(r.signIns) != 0 {
			t.Fatalf("a task's walk began under the pause: browsers %v, sign-ins %v", b, r.signIns)
		}
		r.rt.setPaused(config.KindClaude, nil)
		r.toWalk("void")
	})
}

// A hold the walk cannot see before it begins (the Mac's memory, a row a
// turn took after the check) ends each ask as a held cut, uncounted, and
// the walk waits stagingHeldWait; but the held cuts at one head are
// bounded: after stagingHeldMax of them the env needs you, and no walk
// starts again by itself, so the record and the events stop growing.
// Your retry walks again.
func TestHeldWalksAtAHeadAreBounded(t *testing.T) {
	r := newOwnQARig(t)
	r.ownShown()
	r.rt.setAskFixErr(fmt.Errorf("ask %s of %s: %w", config.FactoryStagingWalkerRole, prLabel(ownRef),
		&runtime.WaitError{Who: "memory", What: "the Mac's memory pressure is critical"}))
	for range 30 {
		r.step()
		r.clock.Add(stagingHeldWait)
	}
	env := r.ownEnv("void")
	if len(env.Runs) != stagingHeldMax || env.State != StagingQAYou || !strings.Contains(env.Why, "no walk starts again by itself") {
		t.Fatalf("void after held asks: %s %q, %d runs; want %d runs, then you", env.State, env.Why, len(env.Runs), stagingHeldMax)
	}
	for _, run := range env.Runs {
		if run.Outcome != walkInterrupted || run.Cut != stagingCutHeld {
			t.Fatalf("run %+v, want each one held", run)
		}
	}
	browsers, events := len(r.copies.log().browsers), len(r.eventsWith("staging_qa", ""))
	for range 6 {
		r.step()
		r.clock.Add(stagingHeldWait)
	}
	if got := r.ownEnv("void"); len(got.Runs) != stagingHeldMax || len(r.copies.log().browsers) != browsers ||
		len(r.eventsWith("staging_qa", "")) != events {
		t.Fatalf("void past the bound: %d runs, %d browsers, %d events; want no more than %d, %d, %d", len(got.Runs),
			len(r.copies.log().browsers), len(r.eventsWith("staging_qa", "")), stagingHeldMax, browsers, events)
	}
	if row := ownScreenRow(t, r.screen()); row.Group != tui.GroupNeedsYou {
		t.Errorf("your PR's row past the bound: %+v, want it in NEEDS YOU", row.WaitsOn)
	}
	r.rt.setAskFixErr(nil)
	if _, err := r.e.retryTask(r.ctx, RetryPayload{Repo: ownRef.Repo, Number: ownRef.Number, Staging: "void"}); err != nil {
		t.Fatal(err)
	}
	r.ownToWalk("void")
}

// A valid verdict the walk's cap cannot judge, because the env's
// deployments cannot be read, is kept: the cap stops the browser and parks
// the walker, the run ends cut "unjudged" (uncounted), the env waits, not
// on you, and no walk starts again; once the deployments read, the next
// tick judges the kept verdict against the run's own head and tip.
func TestAVerdictTheCapCannotJudgeIsJudgedOnceTheEnvReads(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	r.stg.set("void", staging.EnvStatus{State: staging.StateUnknown, Why: "the mirror is not mounted"})
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step()
	r.clock.Add(stagingWalkCap)
	r.step()
	got := r.env("void")
	if len(got.Runs) != 1 || got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut != stagingCutUnjudged {
		t.Fatalf("void past the cap with its env unread: %+v, want its run cut unjudged", got.Runs)
	}
	if got.State != StagingQAWaiting || !strings.Contains(got.Why, "judged once") {
		t.Fatalf("void with a verdict it cannot judge: %s %q, want it waiting, not on you", got.State, got.Why)
	}
	if b := r.copies.log().stoppedBrowsers; len(b) == 0 {
		t.Fatal("the cap left the browser running")
	}
	for range 3 {
		r.step()
	}
	if got := r.env("void"); len(got.Runs) != 1 || got.State != StagingQAWaiting || len(r.copies.log().browsers) != 1 {
		t.Fatalf("void while its env is still unread: %s %q, %d runs, browsers %v; want it waiting with no new walk",
			got.State, got.Why, len(got.Runs), r.copies.log().browsers)
	}
	r.live("void", prHead, run.TipAt)
	r.step()
	got = r.env("void")
	if got.State != StagingQAPassed || len(got.Runs) != 1 || got.Runs[0].Outcome != walkPassed || got.Runs[0].Cut != "" {
		t.Fatalf("void once its env reads: %s %q, runs %+v; want its kept verdict passed", got.State, got.Why, got.Runs)
	}
	if evs := r.events(r.task.ID, "staging_qa"); !slices.ContainsFunc(evs, func(ev registry.Event) bool { return strings.Contains(ev.Text, ": passed: ") }) {
		t.Errorf("events %+v, want the late judgment's", evs)
	}
}
