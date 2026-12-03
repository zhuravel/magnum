package engine

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// liveShapePR is the operator's own PR #2 at fixHead into the default
// branch, its rollup the live case's: Pronto passed, two checks skipped,
// none of the dispatched run of ci.yml.
func liveShapePR() prSpec {
	return prSpec{n: 2, head: fixHead, author: "zhuravel", ci: "SUCCESS", checks: liveShapeRollup()}
}

// dispatchedAt has the fake GitHub list the dispatched run of ci.yml at
// fixHead with status and conclusion, among the head's runs and outside
// its rollup with the Completion check runs completion.
func (h *harness) dispatchedAt(status, conclusion string, completion ...github.CheckRun) {
	h.t.Helper()
	run := dispatchRun(fixHead, status, conclusion)
	h.outsideRollup(fixHead, []github.WorkflowRun{run}, completion...)
	h.setHeadRuns(fixHead, run)
}

// wantWaits fails unless PR #2 is planned nowhere and its target env void
// reads waits, saying why, with nothing left to you.
func (h *harness) wantWaits(f *fakeStaging, why string) {
	h.t.Helper()
	if got := f.planCount(); got != 0 {
		h.t.Fatalf("%d plans, want none (deploys %q)", got, f.autoDeploys())
	}
	if got := h.autoMarks(2); !slices.Equal(got, []string{"void=" + StagingAutoWaits, "bart=", "bastion="}) {
		h.t.Fatalf("marks %q, want void waiting and nothing left to you", got)
	}
	if got := h.autoWhy(2, "void"); got != why {
		h.t.Fatalf("why %q, want %q", got, why)
	}
}

// The live case of 2026-12-03: the factory's fixer pushed to the
// operator's own PR, the factory started ci.yml at the head by
// workflow_dispatch (a run no rollup holds), and magnum's own deploy read
// the rollup alone (Pronto passed, two checks skipped) while the run still
// ran, so it pushed the head to a shared staging; the run then failed, its
// required Completion skipped. The deploy now reads the head's CI as the
// approval's CI gate does, and where the repository sets ci_dispatch waits
// for that workflow's run at the head: while the run runs and Completion
// has not run, no deploy; when it fails with Completion skipped, no deploy
// and nothing left to you, the record saying why; a re-run that passes
// deploys.
func TestMagnumsOwnDeployWaitsForTheDispatchedRunAndDeploysWhenItPasses(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	h := autoHarness(t, f, []prSpec{liveShapePR()}, withRequiredDispatch("Completion"), func(h *harness) {
		h.dispatchedAt("in_progress", "") // the race: the run runs, Completion has not run
	})
	h.autoTick()
	h.autoTick()
	h.wantWaits(f, "its CI has not passed at its head: required check Completion: no run at its head")

	h.dispatchedAt("completed", "failure", completionRun(501, dispatchSuite, 0, "completed", "skipped"))
	h.advance(ciViewRecheck) // a read that found no Completion stands as long
	h.autoTick()
	h.autoTick()
	h.wantWaits(f, "its CI has not passed at its head: 1 check failed")

	h.dispatchedAt("completed", "success", completionRun(501, dispatchSuite, 0, "completed", "skipped"),
		completionRun(502, dispatchSuite, time.Hour, "completed", "success")) // a re-run passed
	h.advance(ciViewRecheck)
	h.autoTick()
	h.autoTick()
	if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
		t.Fatalf("deploys %q after the passing re-run, want void by auto (why %q)", got, h.autoWhy(2, "void"))
	}
}

// A required check GitHub's rules require that ran outside the rollup
// fails the head for magnum's own deploy as it does for the approval,
// where the repository sets no ci_dispatch: Completion skipped in a run
// started by hand that failed, while the rollup passed.
func TestMagnumsOwnDeployReadsARequiredCheckOutsideTheRollup(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	spec := liveShapePR()
	spec.base = "main" // the default branch, whose required checks GitHub's list is
	h := autoHarness(t, f, []prSpec{spec}, func(h *harness) {
		for i := range h.cfg.Pools {
			h.cfg.Pools[i].Base = "main"
		}
		h.gh.required = map[string][]string{"talkable/talkable": {"Completion"}}
		h.dispatchedAt("completed", "failure", completionRun(501, dispatchSuite, 0, "completed", "skipped"))
	})
	h.autoTick()
	h.autoTick()
	h.wantWaits(f, "its CI has not passed at its head: 1 check failed")
}

// Where the repository sets ci_dispatch, a start of that workflow at the
// head that is owed or runs holds magnum's own deploy even where no
// required check names its checks (the approval's gate then reads the
// rollup alone): magnum's push that ciAfterPush starts it after, the
// factory's push, magnum's or the factory's start whose run was not seen
// to end, a run of it that runs, or a newest run of it that did not
// succeed; a record that cannot be read waits too. With none of them, the
// head deploys.
func TestMagnumsOwnDeployWaitsForTheCIWorkflowItsPushOwes(t *testing.T) {
	storetest.Parallel(t)
	const lead = "its CI has not passed at its head: "
	running := dispatchRun(fixHead, "in_progress", "")
	failed := dispatchRun(fixHead, "completed", "failure")
	for _, tc := range []struct {
		name    string
		set     func(h *harness)
		factory *factoryread.CIRecords
		unread  bool // the factory's records cannot be read
		why     string
	}{
		{name: "magnum's push, no run yet", set: func(h *harness) {
			h.e.notePush(h.ctx, h.pr(2).ID, fixHead)
		}, why: lead + "magnum pushed it and starts ci.yml at it"},
		{name: "magnum's start, its run not seen", set: func(h *harness) {
			h.e.writeCIStart(h.ctx, h.pr(2), ciStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()})
		}, why: lead + "magnum started ci.yml at its head, and its run has not ended"},
		{name: "the factory's push, no run yet", factory: &factoryread.CIRecords{Push: fixwork.CIPush{Head: fixHead, At: ciBefore}},
			why: lead + "the factory pushed it and starts ci.yml at it"},
		{name: "the factory's start, its run running", factory: &factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml",
			At: ciBefore, Run: &fixwork.CIRun{ID: 71, Status: "in_progress"}}},
			why: lead + "the factory started ci.yml at its head, and its run has not ended"},
		{name: "a run of it runs", set: func(h *harness) { h.setHeadRuns(fixHead, running) },
			why: lead + "ci.yml's run at its head has not ended"},
		{name: "its newest run failed", set: func(h *harness) { h.setHeadRuns(fixHead, failed) },
			why: lead + "ci.yml's newest run at its head ended failure"},
		{name: "the factory's records cannot be read", factory: &factoryread.CIRecords{}, unread: true,
			why: lead + "the factory's CI records cannot be read"},
		{name: "none of them"},
		{name: "the factory's start, its run passed", factory: &factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml",
			At: ciBefore, Run: &fixwork.CIRun{ID: 71, Status: "completed", Conclusion: "success"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) {
				h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", CIDispatch: "ci.yml"})
				if tc.factory != nil {
					fake := &fakeFactoryCI{recs: *tc.factory}
					if tc.unread {
						fake.err = errors.New("factory registry: database is locked")
					}
					h.d.FactoryCIOf = fake.read
				}
			})
			if tc.set != nil {
				tc.set(h)
			}
			h.autoTick()
			h.autoTick()
			if tc.why == "" {
				if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
					t.Fatalf("deploys %q, want void by auto (why %q)", got, h.autoWhy(2, "void"))
				}
				return
			}
			h.wantWaits(f, tc.why)
		})
	}
}
