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
		factory func(now time.Time) factoryread.CIRecords // the factory's records, now the harness's start
		unread  bool                                      // the factory's records cannot be read
		why     string
	}{
		{name: "magnum's push, no run yet", set: func(h *harness) {
			h.e.notePush(h.ctx, h.pr(2).ID, fixHead)
		}, why: lead + "magnum pushed it and starts ci.yml at it"},
		{name: "magnum's start, its run not seen", set: func(h *harness) {
			h.e.writeCIStart(h.ctx, h.pr(2), ciStart{Head: fixHead, Workflow: "ci.yml", At: h.clock.Now()})
		}, why: lead + "magnum started ci.yml at its head, and its run has not ended"},
		{name: "the factory's push, no run yet", factory: func(now time.Time) factoryread.CIRecords {
			return factoryread.CIRecords{Push: fixwork.CIPush{Head: fixHead, At: now}}
		}, why: lead + "the factory pushed it and starts ci.yml at it"},
		{name: "the factory's start, its run running", factory: func(now time.Time) factoryread.CIRecords {
			return factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: now, Run: &fixwork.CIRun{ID: 71, Status: "in_progress"}}}
		}, why: lead + "the factory started ci.yml at its head, and its run has not ended"},
		{name: "a run of it runs", set: func(h *harness) { h.setHeadRuns(fixHead, running) },
			why: lead + "ci.yml's run at its head has not ended"},
		{name: "its newest run failed", set: func(h *harness) { h.setHeadRuns(fixHead, failed) },
			why: lead + "ci.yml's newest run at its head ended failure"},
		{name: "the factory's records cannot be read", factory: func(time.Time) factoryread.CIRecords { return factoryread.CIRecords{} }, unread: true,
			why: lead + "the factory's CI records cannot be read"},
		{name: "none of them"},
		{name: "the factory's start, its run passed", factory: func(now time.Time) factoryread.CIRecords {
			return factoryread.CIRecords{Start: fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: now,
				Run: &fixwork.CIRun{ID: 71, Status: "completed", Conclusion: "success"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) {
				h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", CIDispatch: "ci.yml"})
				if tc.factory != nil {
					fake := &fakeFactoryCI{recs: tc.factory(h.clock.Now())}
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

// P2-2 of the review of b7611985: magnum's poll and the factory stop
// reading a start's run once the head's required check shows, so a start
// record can say its run runs for good (two of the factory's records did,
// live). Past settle_max after the start such a record decides nothing:
// the read of the runs at the head does, so a head whose newest run of
// ci.yml passed deploys, and one whose newest run still runs waits for it.
func TestAStartRecordLastReadRunningHoldsNothingPastSettleMax(t *testing.T) {
	storetest.Parallel(t)
	const lead = "its CI has not passed at its head: "
	stale := func(now time.Time) fixwork.CIStart {
		return fixwork.CIStart{Head: fixHead, Workflow: "ci.yml", At: now.Add(-20 * time.Hour), Run: &fixwork.CIRun{ID: 71, Status: "in_progress"}}
	}
	for _, tc := range []struct {
		name    string
		factory bool // the factory's start record, else magnum's
		newest  github.WorkflowRun
		why     string // "": it deploys
	}{
		{name: "the factory's, its newest run passed", factory: true, newest: dispatchRun(fixHead, "completed", "success")},
		{name: "the factory's, its newest run runs", factory: true, newest: dispatchRun(fixHead, "in_progress", ""),
			why: lead + "ci.yml's run at its head has not ended"},
		{name: "magnum's, its newest run passed", newest: dispatchRun(fixHead, "completed", "success")},
		{name: "magnum's, its newest run runs", newest: dispatchRun(fixHead, "in_progress", ""),
			why: lead + "ci.yml's run at its head has not ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, func(h *harness) {
				h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", CIDispatch: "ci.yml"})
				h.setHeadRuns(fixHead, tc.newest)
				if tc.factory {
					h.d.FactoryCIOf = (&fakeFactoryCI{recs: factoryread.CIRecords{Start: stale(h.clock.Now())}}).read
				}
			})
			if !tc.factory {
				s := stale(h.clock.Now())
				h.e.writeCIStart(h.ctx, h.pr(2), ciStart{Head: s.Head, Workflow: s.Workflow, At: s.At, Run: s.Run})
			}
			h.autoTick()
			h.autoTick()
			if tc.why != "" {
				h.wantWaits(f, tc.why)
				return
			}
			if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
				t.Fatalf("deploys %q, want void by auto (why %q)", got, h.autoWhy(2, "void"))
			}
		})
	}
}

// P3-2 and P3-3 of the review of b7611985: the read of the runs at the
// head that the ci_dispatch wait takes waits when it cannot tell. A read
// GitHub fails waits, saying so, and is made again ciViewRecheck later,
// not before; once it reads, the head deploys. While the watch's poll
// identity's GitHub budget holds the gates' reads, the runs are not read
// at all, and the deploy waits, saying so.
func TestMagnumsOwnDeployWaitsWhenTheRunsAtItsHeadCannotBeRead(t *testing.T) {
	storetest.Parallel(t)
	const lead = "its CI has not passed at its head: "
	dispatch := func(h *harness) {
		h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", CIDispatch: "ci.yml"})
	}
	t.Run("the read fails", func(t *testing.T) {
		f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
		h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, dispatch, func(h *harness) {
			h.gh.headRunsErr = errors.New("HTTP 502")
		})
		h.autoTick()
		h.autoTick()
		h.wantWaits(f, lead+"the runs at its head cannot be read")
		reads := len(h.ghCalls("head_runs:"))
		h.advance(ciViewRecheck - time.Minute)
		h.autoTick()
		if n := len(h.ghCalls("head_runs:")); n != reads {
			t.Fatalf("the runs read %d more times before ciViewRecheck, want none", n-reads)
		}
		h.gh.mu.Lock()
		h.gh.headRunsErr = nil
		h.gh.mu.Unlock()
		h.advance(time.Minute)
		h.autoTick()
		h.autoTick()
		if n := len(h.ghCalls("head_runs:")); n != reads+1 {
			t.Fatalf("the runs read %d more times at ciViewRecheck, want once", n-reads)
		}
		if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
			t.Fatalf("deploys %q once the runs read, want void by auto (why %q)", got, h.autoWhy(2, "void"))
		}
	})
	t.Run("the budget holds", func(t *testing.T) {
		f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
		h := autoHarness(t, f, []prSpec{greenPR(2, fixHead)}, dispatch)
		h.lowBudget(h.cfg.WatchFor("talkable/talkable").PollIdentity, 10, h.clock.Now().Add(time.Hour))
		reads := len(h.ghCalls("head_runs:"))
		h.advance(ciViewPoll) // a read the first tick made is due again
		h.autoTick()
		h.autoTick()
		h.wantWaits(f, lead+"magnum's GitHub budget holds its read of the runs at its head")
		if n := len(h.ghCalls("head_runs:")); n != reads {
			t.Fatalf("the runs read %d times while the budget holds, want none", n-reads)
		}
	})
}

// P3-4 of the review of b7611985: the approval's CI gate decides for the
// deploy by itself, not only through the rollup: a check GitHub requires
// on the base that has no run at the head, in a repository with no
// ci_dispatch, holds the deploy (the rollup alone reads green) and says
// which check.
func TestMagnumsOwnDeployWaitsForACheckGitHubRequiresThatDidNotRun(t *testing.T) {
	f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
	spec := liveShapePR()
	spec.base = "main"
	h := autoHarness(t, f, []prSpec{spec}, func(h *harness) {
		for i := range h.cfg.Pools {
			h.cfg.Pools[i].Base = "main"
		}
		h.d.Git = tipGit{tips: map[string]string{stagingMirror + ":refs/heads/main": masterTip}} // the default branch, main
		h.gh.required = map[string][]string{"talkable/talkable": {"Completion"}}
	})
	h.autoTick()
	h.autoTick()
	h.wantWaits(f, "its CI has not passed at its head: required check Completion: no run at its head")
}
