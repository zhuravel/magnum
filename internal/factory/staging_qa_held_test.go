package factory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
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

// keptAtCap walks the task's void alone to a valid verdict of rows that the
// cap cannot judge (the env's deployments unread) and returns the run the
// cap kept, its Ended the cap's time.
func keptAtCap(t *testing.T, r *stagingQARig, rows ...QARow) stagingQARun {
	t.Helper()
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	run := r.toWalk("void")
	r.stg.set("void", staging.EnvStatus{State: staging.StateUnknown, Why: "the mirror is not mounted"})
	r.verdictOf(run, rows, "", voidPage)
	r.step()
	r.clock.Add(stagingWalkCap)
	r.step()
	got := r.env("void")
	if len(got.Runs) != 1 || got.Runs[0].Cut != stagingCutUnjudged {
		t.Fatalf("void past the cap: %+v, want its verdict kept", got.Runs)
	}
	return got.Runs[0]
}

// A kept verdict is judged against what disturbed the walk itself: a
// deployment the env's status dates after the run ended (the cap) is not
// one during the walk, so the verdict's bugs are handed; one dated before
// the cap disturbs it as at a walk's end. A deployment whose time the
// status does not give is judged with care, said as one since the walk
// ended: nothing of the verdict counts, the run ends uncounted (cut
// "deployed"), and the next walk is a fresh one, not the one walk again
// after a disturbed run.
func TestAKeptVerdictCountsOnlyADeploymentDuringTheWalk(t *testing.T) {
	t.Run("a deployment after the cap", func(t *testing.T) {
		r := newStagingQARig(t)
		run := keptAtCap(t, r, failRow)
		r.clock.Add(20 * time.Minute)
		r.live("void", prHead, run.Ended.Add(10*time.Minute))
		r.step()
		r.step()
		got := r.env("void")
		if got.Runs[0].Outcome != walkBugs || len(r.handList()) != 1 {
			t.Fatalf("void after a deployment past the cap: runs %+v, hands %+v; want its bugs handed", got.Runs, r.handList())
		}
		if !got.Runs[0].Ended.Equal(run.Ended) {
			t.Errorf("the judged run ended at %s, want the cap's %s", got.Runs[0].Ended, run.Ended)
		}
	})
	t.Run("a deployment during the walk", func(t *testing.T) {
		r := newStagingQARig(t)
		run := keptAtCap(t, r, failRow)
		r.live("void", prHead, run.Ended.Add(-10*time.Minute))
		r.step()
		if got := r.env("void"); got.Runs[0].Outcome != walkDisturbed || !strings.Contains(got.Runs[0].Why, "during the walk") {
			t.Fatalf("void after a deployment before the cap: %+v, want it disturbed", got.Runs)
		}
	})
	t.Run("a deployment whose time is unknown", func(t *testing.T) {
		r := newStagingQARig(t)
		keptAtCap(t, r, failRow)
		r.stg.set("void", staging.EnvStatus{State: staging.StateLatest, InTip: prHead, DeployedTip: "d-void-later"})
		r.step()
		got := r.env("void")
		if run := got.Runs[0]; run.Outcome != walkInterrupted || run.Cut != stagingCutDeployed || !strings.Contains(run.Why, "since the walk ended") {
			t.Fatalf("void after a deployment of unknown time: %+v, want its run cut, said as one since the walk ended", got.Runs)
		}
		if got.State != StagingQAWaiting || len(r.handList()) != 0 {
			t.Fatalf("void: %s %q, hands %+v; want it waiting to walk again, nothing handed", got.State, got.Why, r.handList())
		}
		r.live("void", prHead, r.clock.Now().Add(-time.Hour)) // a walk waits for a dated deployment
		next := r.toWalk("void")
		if next.N != 2 || next.Again != "" {
			t.Fatalf("the next walk %+v, want a fresh run 2, not the walk again after a disturbed run", next)
		}
	})
}

// A kept verdict at a head the PR left (a new push), or of a PR no longer
// open, is never judged: it would need you, with an alert, for a head
// nobody walks any more. The run stays unjudged, and the env goes on with
// the PR as it is now.
func TestAKeptVerdictOfAHeadThePRLeftIsNotJudged(t *testing.T) {
	blocked := QARow{Check: "A1", Result: QARowBlocked, Cause: QACauseApp, Why: "the settings page does not load"}
	next := strings.Repeat("b", 40)
	for name, move := range map[string]func(r *stagingQARig){
		"the PR moved to a new head": func(r *stagingQARig) { r.settled(next) },
		"the PR closed":              func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.GHState = store.GHClosed }) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			run := keptAtCap(t, r, blocked)
			qaAlerts := func() []registry.Event { // the PR's own news (a close) is the task's alert, not QA's
				return slices.DeleteFunc(r.events(r.task.ID, "alert"), func(ev registry.Event) bool { return !strings.Contains(ev.Text, "QA on void") })
			}
			alerts := len(qaAlerts())
			move(r)
			r.live("void", prHead, run.TipAt)
			r.step()
			got := r.env("void")
			if got.Runs[0].Cut != stagingCutUnjudged || got.Runs[0].Outcome != walkInterrupted || got.State == StagingQAYou {
				t.Fatalf("void once its env reads: %s %q, runs %+v; want the old head's verdict left unjudged", got.State, got.Why, got.Runs)
			}
			if evs := qaAlerts(); len(evs) != alerts {
				t.Fatalf("QA alerts %+v, want %d: none for a head the PR left", evs[alerts:], alerts)
			}
		})
	}
}

// Your skip or your retry leaves a kept verdict unjudged: a skip ends the
// env skipped, and a retry walks again, so a verdict of the walk before
// your word is never judged, and its bugs are never handed, once the env's
// deployments read.
func TestYourSkipOrRetryLeavesAKeptVerdictUnjudged(t *testing.T) {
	for name, word := range map[string]RetryPayload{
		"your skip":  {Staging: "void", Skip: true},
		"your retry": {Staging: "void"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			run := keptAtCap(t, r, failRow)
			r.clock.Add(time.Minute) // your word comes after the walk
			word.TaskID = r.task.ID
			if _, err := r.e.retryTask(r.ctx, word); err != nil {
				t.Fatal(err)
			}
			r.live("void", prHead, run.TipAt)
			for range 3 {
				r.step()
			}
			got := r.env("void")
			if got.Runs[0].Cut != stagingCutUnjudged || got.Runs[0].Outcome != walkInterrupted || len(r.handList()) != 0 {
				t.Fatalf("void after %s: %s %q, runs %+v, hands %+v; want the kept verdict left unjudged, nothing handed",
					name, got.State, got.Why, got.Runs, r.handList())
			}
			if skipped := got.State == StagingQASkipped; skipped != word.Skip {
				t.Fatalf("void after %s: %s %q; want skipped: %v", name, got.State, got.Why, word.Skip)
			}
		})
	}
}
