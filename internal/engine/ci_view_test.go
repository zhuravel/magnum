package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// actionsApp is GitHub Actions' app id, which its jobs' check runs carry.
const actionsApp = 15368

// dispatchSuite is the check suite of the run of ci.yml that someone
// started by hand on the PR's branch (dispatchRun).
const dispatchSuite = 9001

// dispatchRun is a run of ci.yml (CI) at head that a workflow_dispatch
// started on the fake's PR branch ("feature") of talkable/talkable, in
// check suite dispatchSuite, with status and conclusion.
func dispatchRun(head, status, conclusion string) github.WorkflowRun {
	return github.WorkflowRun{ID: 71, Name: "CI", Workflow: "ci.yml", Event: "workflow_dispatch", HeadSHA: head, HeadBranch: "feature",
		HeadRepo: "talkable/talkable", SuiteID: dispatchSuite, Status: status, Conclusion: conclusion, CreatedAt: ciBefore,
		URL: "https://github.com/talkable/talkable/actions/runs/71"}
}

// completionRun is a check run named Completion in check suite suite, of
// GitHub Actions, started at ciBefore plus after, with status and
// conclusion.
func completionRun(id, suite int64, after time.Duration, status, conclusion string) github.CheckRun {
	r := github.CheckRun{ID: id, Name: "Completion", Status: status, Conclusion: conclusion, StartedAt: ciBefore.Add(after), AppID: actionsApp,
		SuiteID: suite, URL: "https://github.com/talkable/talkable/actions/runs/71/job/1"}
	if status == "completed" {
		r.CompletedAt = r.StartedAt.Add(time.Minute)
	}
	return r
}

// outsideRollup has the fake GitHub list, at head, runs and the check runs
// of Completion beside them: what the head's rollup leaves out.
func (h *harness) outsideRollup(head string, runs []github.WorkflowRun, completion ...github.CheckRun) {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	if h.gh.headChecks == nil {
		h.gh.headChecks = map[string]github.HeadCheckRuns{}
	}
	h.gh.headChecks[head] = github.HeadCheckRuns{Runs: runs, Checks: map[string][]github.CheckRun{"Completion": completion}}
}

// The live case of 2026-11-19, PR two: a colleague's PR in a repository
// whose required_checks name Completion and whose ci_dispatch is ci.yml,
// whose CI someone started by hand (workflow_dispatch) on its branch at
// its head. The run passed, its Completion check run passed, but GitHub's
// statusCheckRollup held none of it (null), so the auto-approval said
// "its head's required checks have not run" and never approved. Where a
// required check names no check in the head's stored checks, magnum now
// reads the head's runs and the check runs of that name: the newest run
// whose check suite is a workflow run at the head on the PR's branch, in
// its own repository, counts as the rollup's contexts do. Passed, the
// approval goes ahead; failed, it holds as failing; unfinished, it waits
// as running. A run of the name in another branch's suite at the same SHA
// counts for nothing, and neither does one of a fork's suite.
func TestARequiredCheckOutsideTheRollupCountsWhereItRanOnThePRsBranch(t *testing.T) {
	storetest.Parallel(t)
	passedHere := []github.WorkflowRun{dispatchRun("b1", "completed", "success")}
	otherBranch := dispatchRun("b1", "completed", "success")
	otherBranch.HeadBranch = "release"
	forks := dispatchRun("b1", "completed", "success")
	forks.HeadRepo = "rev-ann/talkable"
	for _, tc := range []struct {
		name string
		runs []github.WorkflowRun
		run  github.CheckRun
		want string // "" = approved
	}{
		{name: "passed on the PR's branch", runs: passedHere, run: completionRun(501, dispatchSuite, 0, "completed", "success")},
		{name: "failed on the PR's branch", runs: passedHere, run: completionRun(501, dispatchSuite, 0, "completed", "failure"), want: ciFailsWords},
		{name: "runs on the PR's branch", runs: []github.WorkflowRun{dispatchRun("b1", "in_progress", "")},
			run: completionRun(501, dispatchSuite, 0, "in_progress", ""), want: ciRunsWords},
		{name: "another branch's suite at the same SHA", runs: []github.WorkflowRun{otherBranch},
			run: completionRun(501, dispatchSuite, 0, "completed", "success"), want: ciMissingWords},
		{name: "a fork's suite", runs: []github.WorkflowRun{forks}, run: completionRun(501, dispatchSuite, 0, "completed", "success"), want: ciMissingWords},
		{name: "a suite of no run at the head", runs: passedHere, run: completionRun(501, 4242, 0, "completed", "success"), want: ciMissingWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
			h.outsideRollup("b1", tc.runs, tc.run)
			reviewedSpec(h, prSpec{n: 2, head: "b1"}) // no rollup at all
			if tc.want == "" {
				if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
					t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
				}
				return
			}
			if got := h.autoRefused(2); got != tc.want {
				t.Fatalf("held back for %q, want exactly %q", got, tc.want)
			}
			if got := h.created(); len(got) != 0 {
				t.Fatalf("posted = %q", got)
			}
		})
	}
}

// liveShapeRollup is the head's rollup of the live case of 2026-12-03:
// Pronto passed, and two skipped checks (a tagging app's, and one named for
// the CI workflow); none of the dispatched run of ci.yml.
func liveShapeRollup() []github.Check {
	return []github.Check{ciCheck("Pronto", "pronto", github.CheckPassed), ciCheck("", "tag", github.CheckSkipped),
		ciCheck("CI", "CI", github.CheckSkipped)}
}

// The live case of 2026-12-03, example/repo#7: the fixer's push ran no CI,
// so ci.yml was started by workflow_dispatch at the head, a run in no
// rollup. Two of its test jobs failed, and the required Completion, a job
// that needs them, was skipped, not failed: magnum read it outside the
// rollup as skipped and counted it as done, so the board showed CI passed
// and the head approved. A check run that decides nothing itself (skipped,
// neutral) now counts by its run: failed in a run that ended failed, with
// the run's page (the board's failing list links it), pending in one that
// still runs; a re-run that passes makes it pass (the newest run wins).
func TestARequiredCheckSkippedInARunThatFailedIsFailed(t *testing.T) {
	storetest.Parallel(t)
	const runPage = "https://github.com/talkable/talkable/actions/runs/71"
	// board is the head's checks as the board reads them: the rollup with
	// the record of the reads outside it, ignore_checks applied.
	board := func(h *harness) *store.CIStatus {
		h.t.Helper()
		pr := h.pr(2)
		rec, err := h.st.HeadChecksOf(h.ctx, pr.ID)
		if err != nil {
			h.t.Fatal(err)
		}
		return store.SeenCI(store.WithHeadChecks(pr.CI, pr.HeadSHA, rec), pr.HeadSHA, nil)
	}
	t.Run("the run failed", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "failure")},
			completionRun(501, dispatchSuite, 0, "completed", "skipped"))
		reviewedSpec(h, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: liveShapeRollup()})
		if got := h.autoRefused(2); got != ciFailsWords {
			t.Fatalf("held back for %q, want exactly %q (posted %q)", got, ciFailsWords, h.created())
		}
		ci := board(h)
		i := slices.IndexFunc(ci.Checks, func(c store.CheckResult) bool { return c.Name == "Completion" })
		if ci.Failed != 1 || ci.State != "FAILURE" || i < 0 || ci.Checks[i].State != store.CheckFailed || ci.Checks[i].URL != runPage ||
			ci.Checks[i].ByRun != "failure" {
			t.Fatalf("the board's checks = %+v, want Completion failed by its run, with the run's page", ci)
		}
	})
	t.Run("neutral in the run that failed", func(t *testing.T) { // P3-1 of the review of b7611985
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "failure")},
			completionRun(501, dispatchSuite, 0, "completed", "neutral"))
		reviewedSpec(h, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: liveShapeRollup()})
		if got := h.autoRefused(2); got != ciFailsWords {
			t.Fatalf("held back for %q, want exactly %q (posted %q)", got, ciFailsWords, h.created())
		}
		if ci := board(h); ci.Failed != 1 || ci.State != "FAILURE" {
			t.Fatalf("the board's checks = %+v, want Completion failed by its run", ci)
		}
	})
	t.Run("the run still runs", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "in_progress", "")},
			completionRun(501, dispatchSuite, 0, "completed", "skipped"))
		reviewedSpec(h, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: liveShapeRollup()})
		if got := h.autoRefused(2); got != ciRunsWords {
			t.Fatalf("held back for %q, want exactly %q (posted %q)", got, ciRunsWords, h.created())
		}
		if ci := board(h); ci.Pending != 1 || ci.State != "PENDING" {
			t.Fatalf("the board's checks = %+v, want Completion pending while its run runs", ci)
		}
		before := len(h.ghCalls("head_check_runs:"))
		h.advance(ciViewPoll)
		h.tick()
		if n := len(h.ghCalls("head_check_runs:")); n != before+1 {
			t.Fatalf("head runs read %d times a poll later, want once more (%d before)", n, before)
		}
	})
	t.Run("a re-run passed", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "failure")},
			completionRun(501, dispatchSuite, 0, "completed", "skipped"))
		reviewedSpec(h, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: liveShapeRollup()})
		if got := h.created(); len(got) != 0 {
			t.Fatalf("posted = %q on the failed run", got)
		}
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "success")},
			completionRun(501, dispatchSuite, 0, "completed", "skipped"), completionRun(502, dispatchSuite, time.Hour, "completed", "success"))
		h.advance(ciViewRecheck)
		h.tick()
		if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
			t.Fatalf("posted = %q, want the approval of b1 after the passing re-run (held back for %q)", got, h.autoRefused(2))
		}
		if ci := board(h); ci.Failed != 0 || ci.State != "SUCCESS" {
			t.Fatalf("the board's checks = %+v, want Completion passed", ci)
		}
	})
}

// Someone can re-run the workflow at the same head, so the newest run of
// a required check outside the rollup decides, both ways: a failed run
// and then a passing re-run is green, a passing run and then a failing
// re-run is red. A re-run made after magnum read the check is seen
// ciViewRecheck later.
func TestTheNewestRunOfARequiredCheckOutsideTheRollupDecides(t *testing.T) {
	storetest.Parallel(t)
	runs := []github.WorkflowRun{dispatchRun("b1", "completed", "success")}
	for _, tc := range []struct {
		name  string
		first []github.CheckRun
		want  string
	}{
		{name: "a failed run, then a passing re-run", first: []github.CheckRun{completionRun(501, dispatchSuite, 0, "completed", "failure"),
			completionRun(502, dispatchSuite, time.Hour, "completed", "success")}},
		{name: "a passing run, then a failing re-run", first: []github.CheckRun{completionRun(501, dispatchSuite, 0, "completed", "success"),
			completionRun(502, dispatchSuite, time.Hour, "completed", "failure")}, want: ciFailsWords},
		{name: "a failing re-run GitHub lists first", first: []github.CheckRun{completionRun(502, dispatchSuite, time.Hour, "completed", "failure"),
			completionRun(501, dispatchSuite, 0, "completed", "success")}, want: ciFailsWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
			h.outsideRollup("b1", runs, tc.first...)
			reviewedSpec(h, prSpec{n: 2, head: "b1"})
			if tc.want == "" {
				if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
					t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
				}
				return
			}
			if got := h.autoRefused(2); got != tc.want {
				t.Fatalf("held back for %q, want exactly %q", got, tc.want)
			}
		})
	}
	t.Run("a re-run after the read", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", runs, completionRun(501, dispatchSuite, 0, "completed", "failure"))
		reviewedSpec(h, prSpec{n: 2, head: "b1"})
		if got := h.autoRefused(2); got != ciFailsWords {
			t.Fatalf("held back for %q, want %q", got, ciFailsWords)
		}
		h.outsideRollup("b1", runs, completionRun(501, dispatchSuite, 0, "completed", "failure"),
			completionRun(502, dispatchSuite, time.Hour, "completed", "success"))
		h.advance(time.Minute)
		h.tick()
		if got := h.created(); len(got) != 0 {
			t.Fatalf("posted = %q before the read stood ciViewRecheck", got)
		}
		h.advance(ciViewRecheck)
		h.tick()
		if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
			t.Fatalf("posted = %q, want the approval of b1 after the passing re-run (held back for %q)", got, h.autoRefused(2))
		}
	})
}

// The reads outside the rollup are bounded: once per head and required
// check while its run finished (a second gate pass at the same head reads
// nothing), again ciViewRecheck later (a re-run may replace it); a run that
// has not finished is read again on the poll's cadence. Each read is the
// head's runs (one call) and the check runs of each name (one call each),
// within the gates' GitHub budget: none while the poll identity's budget
// is below the floor.
func TestTheReadsOfARequiredCheckOutsideTheRollupAreBounded(t *testing.T) {
	storetest.Parallel(t)
	reads := func(h *harness) (runs, checks int) {
		return len(h.ghCalls("head_check_runs:")), len(h.ghCalls("check_runs:"))
	}
	t.Run("a run that ended", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "failure")},
			completionRun(501, dispatchSuite, 0, "completed", "failure"))
		reviewedSpec(h, prSpec{n: 2, head: "b1"})
		runs, checks := reads(h)
		if runs != 1 || checks != 1 {
			t.Fatalf("reads after the review = %d of the runs and %d of the check runs, want one each", runs, checks)
		}
		for range 3 {
			h.advance(time.Minute)
			h.tick()
		}
		if r, c := reads(h); r != runs || c != checks {
			t.Fatalf("reads after 3 more gate passes = %d and %d, want none more", r-runs, c-checks)
		}
		h.advance(ciViewRecheck)
		h.tick()
		if r, c := reads(h); r != runs+1 || c != checks+1 {
			t.Fatalf("reads ciViewRecheck later = %d and %d more, want one each", r-runs, c-checks)
		}
	})
	t.Run("a run that has not finished", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "in_progress", "")}, completionRun(501, dispatchSuite, 0, "in_progress", ""))
		reviewedSpec(h, prSpec{n: 2, head: "b1"})
		runs, _ := reads(h)
		h.tick()
		if r, _ := reads(h); r != runs {
			t.Fatalf("read again %d times within the poll's cadence", r-runs)
		}
		h.advance(h.cfg.Daemon.PollInterval.Duration) // 30s
		h.tick()
		if r, _ := reads(h); r != runs+1 {
			t.Fatalf("reads a poll later = %d more, want one", r-runs)
		}
	})
	t.Run("a read that failed", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), func(h *harness) {
			h.gh.headChecksErr = &github.APIError{Op: "head runs", Status: 502}
		})
		reviewedSpec(h, prSpec{n: 2, head: "b1"})
		runs, _ := reads(h)
		if runs == 0 {
			t.Fatal("no read")
		}
		for range 3 {
			h.advance(time.Minute)
			h.tick()
		}
		if r, _ := reads(h); r != runs {
			t.Fatalf("read again %d times within ciViewRecheck of a read that failed", r-runs)
		}
		h.gh.mu.Lock()
		h.gh.headChecksErr = nil
		h.gh.mu.Unlock()
		h.advance(ciViewRecheck)
		h.tick()
		if r, _ := reads(h); r != runs+1 {
			t.Fatalf("reads ciViewRecheck after the failure = %d more, want one", r-runs)
		}
	})
	t.Run("the budget is low", func(t *testing.T) {
		h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
		h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "failure")},
			completionRun(501, dispatchSuite, 0, "completed", "failure"))
		reviewedSpec(h, prSpec{n: 2, head: "b1"})
		runs, checks := reads(h)
		h.gh.mu.Lock()
		h.gh.rate = github.RateLimit{Limit: 5000, Remaining: 100, ResetAt: h.clock.Now().Add(time.Hour)} // the poll identity's, below the floor
		h.gh.mu.Unlock()
		h.advance(ciViewRecheck)
		h.tick()
		h.tick()
		if r, c := reads(h); r != runs || c != checks {
			t.Fatalf("reads below the budget floor = %d and %d more, want none", r-runs, c-checks)
		}
		if got := h.autoRefused(2); got != ciFailsWords {
			t.Fatalf("held back for %q, want the read that stands (%q)", got, ciFailsWords)
		}
	})
}

// A required_checks entry that names a workflow (workflow:CI) is no check
// run's name: outside the rollup it is matched by the workflow run of a
// file whose name or file it matches, at the head on the PR's branch, the
// newest one, whose conclusion stands for the workflow's checks. The read
// asks for no check runs by name.
func TestARequiredWorkflowOutsideTheRollupIsItsNewestRunOnThePRsBranch(t *testing.T) {
	storetest.Parallel(t)
	older := dispatchRun("b1", "completed", "failure")
	older.ID, older.CreatedAt = 70, ciBefore.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		runs []github.WorkflowRun
		want string
	}{
		{name: "it passed", runs: []github.WorkflowRun{dispatchRun("b1", "completed", "success"), older}},
		{name: "it failed", runs: []github.WorkflowRun{dispatchRun("b1", "completed", "failure")}, want: ciFailsWords},
		{name: "it runs", runs: []github.WorkflowRun{dispatchRun("b1", "in_progress", "")}, want: ciRunsWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, withRequiredDispatch("workflow:CI"), withBaseChecks(ciCheck("CI", "rspec", github.CheckPassed)))
			h.outsideRollup("b1", tc.runs)
			reviewedSpec(h, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: []github.Check{ciCheck("Pronto", "pronto", github.CheckPassed)}})
			if n := len(h.ghCalls("check_runs:")); n != 0 {
				t.Errorf("check runs read by name %d times for a workflow entry", n)
			}
			if tc.want == "" {
				if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
					t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
				}
				return
			}
			if got := h.autoRefused(2); got != tc.want {
				t.Fatalf("held back for %q, want exactly %q", got, tc.want)
			}
		})
	}
}

// A check GitHub's rules require on the base may be bound to an app (a
// ruleset's integration_id): only that app's run satisfies the rule, so
// only that app's run outside the rollup counts.
func TestARequiredCheckBoundToAnAppCountsOnlyThatAppsRunOutsideTheRollup(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		app  int64
		want string
	}{
		{name: "bound to GitHub Actions", app: actionsApp},
		{name: "bound to another app", app: 99, want: ciMissingWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, requiredCompletion, func(h *harness) {
				h.gh.requiredApps = map[string]map[string]int64{"talkable/talkable": {"Completion": tc.app}}
			})
			h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "success")},
				completionRun(501, dispatchSuite, 0, "completed", "success"))
			reviewedSpec(h, prSpec{n: 2, head: "b1", base: "main", ci: "SUCCESS", checks: othersChecks()})
			if tc.want == "" {
				if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
					t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
				}
				return
			}
			if got := h.autoRefused(2); got != tc.want {
				t.Fatalf("held back for %q, want exactly %q", got, tc.want)
			}
		})
	}
}

// The view of a fork's PR is its rollup alone: no read outside it is made
// for a PR whose head lives in another repository (its branch is not the
// repository's), so the required check stays missing.
func TestTheChecksOfAForksPRAreItsRollupAlone(t *testing.T) {
	h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), func(h *harness) { h.cfg.Watches[0].SkipCrossRepository = new(false) })
	h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "success")},
		completionRun(501, dispatchSuite, 0, "completed", "success"))
	reviewedSpec(h, prSpec{n: 2, head: "b1", fork: true})
	if got := h.autoRefused(2); got != ciMissingWords {
		t.Fatalf("held back for %q, want %q", got, ciMissingWords)
	}
	if n := len(h.ghCalls("head_check_runs:")); n != 0 {
		t.Fatalf("read the head's runs %d times for a fork's PR", n)
	}
}

// One row through the shared view (ciView): the judge's CI gate
// (judgeCIGate, whose answer is ciGateOf's) and autofix = "open"'s green
// head (openCI) read a required check outside the rollup the same way:
// passed, both are green; failed, both are red.
func TestTheJudgesGateAndTheLooksCISeeTheCheckOutsideTheRollup(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name       string
		conclusion string
		gate       string
		failed     bool
	}{
		{name: "passed", conclusion: "success", gate: pipeline.CIGreen},
		{name: "failed", conclusion: "failure", gate: pipeline.CIRed, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, withRequiredDispatch("Completion"), withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
			h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", tc.conclusion)},
				completionRun(501, dispatchSuite, 0, "completed", tc.conclusion))
			reviewedSpec(h, prSpec{n: 2, head: "b1"})
			pr := h.pr(2)
			repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
			if err != nil {
				t.Fatal(err)
			}
			if got := h.e.judgeCIGate(&roundJob{repo: repo})(h.ctx, pr, pr.HeadSHA); got.State != tc.gate {
				t.Errorf("the judge's CI gate = %+v, want %s", got, tc.gate)
			}
			ci := h.e.openCI(h.ctx, repo.FullName(), pr)
			if len(ci.Missing) != 0 || (ci.Failed != "") != tc.failed {
				t.Errorf("the look's CI = %+v, want nothing missing and failed %v", ci, tc.failed)
			}
		})
	}
}

// The same blind spot on the operator's own PR: the look started ci.yml,
// its run passed, and its Completion passed in the run's own
// workflow_dispatch suite, which GitHub's rollup of the head leaves out;
// settle_max after the start the wait ended with "its run ended (success)
// without it" and the PR needed you to start a second run. The look now
// reads the check at the head as soon as the poll sees the run end (the
// start's record moved), and the PR is idle.
func TestTheCIDispatchWaitEndsGreenWhenTheCheckIsOnTheHeadOutsideTheRollup(t *testing.T) {
	h := ciDispatched(t, "app/models/order.rb")
	h.pastSettle()
	h.tick()
	h.tick()
	h.wantOpen(OpenWaits, "CI at a1a1a1a: magnum started ci.yml at ")
	created := h.clock.Now().Add(time.Second)
	run := dispatchRun(fixHead, "completed", "success")
	run.CreatedAt = created
	h.outsideRollup(fixHead, []github.WorkflowRun{run}, completionRun(501, dispatchSuite, time.Hour, "completed", "success"))
	h.setRuns(fixHead, github.WorkflowRun{ID: 71, Status: "completed", Conclusion: "success", CreatedAt: created})
	h.advance(5 * time.Minute)
	h.tick()
	h.wantOpen(OpenIdle, "nothing open at a1a1a1a")
	h.advance(20 * time.Minute)
	h.tick()
	h.wantOpen(OpenIdle, "nothing open at a1a1a1a")
	if n := len(h.ghCalls("dispatch:")); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}

// What magnum read outside the rollup is in the registry
// (store.KVPRHeadChecks), which the board and the factory read.
func TestTheChecksReadOutsideTheRollupAreKeptInTheRegistry(t *testing.T) {
	h, _ := newAutoHarness(t, withRequiredDispatch("Completion"))
	h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "success")},
		completionRun(501, dispatchSuite, 0, "completed", "success"))
	reviewedSpec(h, prSpec{n: 2, head: "b1"})
	got, err := h.st.HeadChecksOf(h.ctx, h.pr(2).ID)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := got.Read("Completion")
	if got.Head != "b1" || !ok || len(r.Runs) != 1 || r.Runs[0].State != store.CheckPassed || r.Runs[0].WorkflowFile != "ci.yml" {
		t.Fatalf("the registry's record = %+v", got)
	}
}

// liveRepo is the live configuration of 2026-12-03: [[repo]] ci_dispatch =
// "ci.yml" and no required_checks, GitHub requiring Completion on the
// default branch, main, the pool's base.
func liveRepo(h *harness) {
	h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", CIDispatch: "ci.yml"})
	h.gh.required = map[string][]string{"talkable/talkable": {"Completion"}}
	for i := range h.cfg.Pools {
		h.cfg.Pools[i].Base = "main"
	}
}

// completionPosted is the live shape's rollup once a passing run's
// Completion job posted a check of that name through the API, into another
// workflow's suite (pronto.yml's).
func completionPosted() []github.Check {
	return append(liveShapeRollup(), github.Check{Name: "Completion", State: github.CheckPassed, Workflow: "Pronto", WorkflowFile: "pronto.yml",
		At: ciBefore.Add(2 * time.Hour)})
}

// P2-1 of the review of b7611985, in the live configuration: magnum read
// Completion outside the rollup, in the dispatched run of ci.yml, failed by
// its run (or pending by its re-run); the re-run then passed, and its
// Completion job posted a check of that name through the API into another
// workflow's suite, which the rollup holds. magnum reads an entry outside
// the rollup only while the rollup has no check of it, so that read is
// stale and decides nothing: the approval posts, the deploy goes, and the
// board reads passed.
func TestAStaleReadOutsideTheRollupDecidesNothingOnceTheRollupHoldsTheCheck(t *testing.T) {
	storetest.Parallel(t)
	failed := []github.CheckRun{completionRun(501, dispatchSuite, 0, "completed", "skipped")}
	passed := append(slices.Clone(failed), completionRun(502, dispatchSuite, time.Hour, "completed", "success"))
	board := func(h *harness) *store.CIStatus {
		h.t.Helper()
		pr := h.pr(2)
		rec, err := h.st.HeadChecksOf(h.ctx, pr.ID)
		if err != nil {
			h.t.Fatal(err)
		}
		return store.SeenCI(store.WithHeadChecks(pr.CI, pr.HeadSHA, rec), pr.HeadSHA, nil)
	}
	for _, rerunRead := range []bool{false, true} {
		last := "the last read failed"
		if rerunRead {
			last = "the last read caught the re-run running"
		}
		t.Run("the deploy, "+last, func(t *testing.T) {
			f := &fakeStaging{status: map[int][]staging.EnvStatus{2: statuses(staging.StateOutdated, staging.StateNone, staging.StateNone)}}
			spec := liveShapePR()
			spec.base = "main"
			h := autoHarness(t, f, []prSpec{spec}, liveRepo, func(h *harness) {
				h.d.Git = tipGit{tips: map[string]string{stagingMirror + ":refs/heads/main": masterTip}} // the default branch, main
				h.dispatchedAt("completed", "failure", failed...)
			})
			h.autoTick()
			h.autoTick()
			h.wantWaits(f, "its CI has not passed at its head: 1 check failed")
			if rerunRead {
				h.dispatchedAt("in_progress", "", failed...)
				h.advance(ciViewRecheck)
				h.autoTick()
				h.autoTick()
				h.wantWaits(f, "its CI has not passed at its head: 1 check has not finished")
			}
			h.dispatchedAt("completed", "success", passed...)
			spec.checks = completionPosted()
			h.open(spec)
			h.advance(ciViewRecheck)
			h.autoTick()
			h.autoTick()
			if got := f.autoDeploys(); !slices.Equal(got, []string{"auto:2:void"}) {
				t.Fatalf("deploys %q after the passing re-run, want void by auto (marks %q, why %q)", got, h.autoMarks(2), h.autoWhy(2, "void"))
			}
			if ci := board(h); ci.Failed != 0 || ci.Pending != 0 || ci.State != "SUCCESS" {
				t.Fatalf("the board's checks = %+v, want passed", ci)
			}
		})
		t.Run("the approval, "+last, func(t *testing.T) {
			h, _ := newAutoHarness(t, liveRepo, withBaseChecks(ciCheck("CI", "Completion", github.CheckPassed)))
			h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "failure")}, failed...)
			spec := prSpec{n: 2, head: "b1", base: "main", ci: "SUCCESS", checks: liveShapeRollup()}
			reviewedSpec(h, spec)
			if got := h.autoRefused(2); got != ciFailsWords {
				t.Fatalf("held back for %q, want exactly %q (posted %q)", got, ciFailsWords, h.created())
			}
			if rerunRead {
				h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "in_progress", "")}, failed...)
				h.advance(ciViewRecheck)
				h.tick()
				if got := h.autoRefused(2); got != ciRunsWords {
					t.Fatalf("held back for %q while the re-run runs, want exactly %q", got, ciRunsWords)
				}
			}
			h.outsideRollup("b1", []github.WorkflowRun{dispatchRun("b1", "completed", "success")}, passed...)
			spec.checks = completionPosted()
			h.open(prSpec{n: 1, head: "base1", base: "main"}, spec)
			h.advance(ciViewRecheck)
			h.tick()
			if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
				t.Fatalf("posted = %q, want the approval of b1 after the passing re-run (held back for %q)", got, h.autoRefused(2))
			}
			if ci := board(h); ci.Failed != 0 || ci.Pending != 0 || ci.State != "SUCCESS" {
				t.Fatalf("the board's checks = %+v, want passed", ci)
			}
		})
	}
}
