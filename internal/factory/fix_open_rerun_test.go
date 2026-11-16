package factory

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's read of the head's runs and its re-run of the one that
// started no job (fix_open_runs.go's lookRuns, and the fix lane's read of
// the re-run's new attempt, ciAwaitRerun): the ports of the engine's
// ci_rerun_test.go, under their names (DECISIONS "The factory's look starts
// the CI workflow and re-runs a run that started no job").

// liveRunID is the live case's run of ci.yml that started no job
// (2026-11-09).
const liveRunID = 42673098082

// rerunLook is the live case of 2026-11-09: GitHub requires build on
// master, the repository sets no ci_dispatch, and the shop PR, whose files
// are files (one .rst file by default), was reviewed clean; build did not
// run at its head, and GitHub lists no run there until the test says one
// (setHeadRuns).
func rerunLook(t *testing.T, files ...string) *ciLookRig {
	t.Helper()
	r := newCILookRig(t, files)
	r.githubRequires("build")
	return r
}

// noJobRun is run liveRunID's first attempt as GitHub listed it: of ci.yml
// for the pull_request, ended "failure" with no job.
func noJobRun() github.WorkflowRun {
	return github.WorkflowRun{ID: liveRunID, Status: "completed", Conclusion: "failure", Attempt: 1, Workflow: "ci.yml", Event: "pull_request",
		HeadSHA: headA}
}

// setHeadRuns makes GitHub list runs, newest first, as every workflow's
// runs at sha.
func (r *ciLookRig) setHeadRuns(sha string, runs ...github.WorkflowRun) {
	r.ci.mu.Lock()
	defer r.ci.mu.Unlock()
	if r.ci.headRuns == nil {
		r.ci.headRuns = map[string][]github.WorkflowRun{}
	}
	r.ci.headRuns[sha] = runs
}

// setJobs makes GitHub list n jobs of run id's latest attempt.
func (r *ciLookRig) setJobs(id int64, n int) {
	r.ci.mu.Lock()
	defer r.ci.mu.Unlock()
	if r.ci.jobs == nil {
		r.ci.jobs = map[int64][]github.WorkflowJob{}
	}
	r.ci.jobs[id] = nil
	for i := range n {
		r.ci.jobs[id] = append(r.ci.jobs[id], github.WorkflowJob{ID: int64(i + 1), Name: fmt.Sprintf("job%d", i+1), Status: "completed",
			Conclusion: "failure"})
	}
}

// reruns are the re-runs GitHub got.
func (r *ciLookRig) reruns() []string { return r.ci.callsOf("rerun:") }

// rerunRecord is the shop PR's record of its head's runs.
func (r *ciLookRig) rerunRecord() fixwork.CIRerun { return r.work(r.w.ID).CIRerun }

// build is the CI workflow's build check in state.
func build(state string) store.CheckResult {
	return store.CheckResult{Name: "build", Workflow: "CI", WorkflowFile: "ci.yml", State: state}
}

// moveTo makes the shop PR's head head (pushed an hour ago, past
// settle_max), reviewed clean there, its files listed at it, its checks
// the other apps' alone.
func (r *ciLookRig) moveTo(head string) {
	r.magnumCI(func(c *FixCIPR) {
		c.PR.HeadSHA, c.PR.ReviewedSHA, c.PR.HeadChangedAt = head, new(head), r.clock.Now().Add(-time.Hour)
		c.PR.CI = &store.CIStatus{SHA: head, State: "SUCCESS", Complete: true, ByWorkflowFile: true, Checks: othersPassed()}
		c.Files.HeadSHA, c.Review.SHA = head, head
	})
	r.edit(shopPR, func(l *FixLook) { l.Stands.SHA = head })
	r.touch(shopPR)
}

// rule11Words is rule 11's needs-you at the live case's head when no run
// there started without a job.
const rule11Words = "required check build did not run at aaaaaaa: run its workflow on the PR's branch, or push"

// The live case: run 42673098082 of ci.yml ended "failure" with no job, a
// startup failure of GitHub's, and the PR changes one .rst file. Past
// settle_max, at rule 11's "did not run", the look reads the head's runs
// once, re-runs that run once as the watch's poll identity, records it
// before the call (fix.open_ci_rerun) and waits for it; the next looks
// neither read nor re-run again, and the fix lane reads the head's runs
// once a tick at most, for the re-run's new attempt.
func TestARunThatStartedNoJobIsReRunOnceForTheHead(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	want := []string{"rerun:example/shop#42673098082"}
	if calls := r.reruns(); !slices.Equal(calls, want) {
		t.Fatalf("reruns = %q, want %q", calls, want)
	}
	if calls := r.ci.callsOf("run_jobs:"); len(calls) != 1 {
		t.Errorf("jobs reads = %q, want one: a failure's jobs tell a start that failed", calls)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	r.wantOpen(fixwork.OpenWaits, ", as required check build did not run")
	if rr := r.rerunRecord(); rr.Head != headA || rr.Run == nil || rr.Run.ID != liveRunID || rr.Run.Workflow != "ci.yml" || rr.Run.Attempt != 1 ||
		rr.Run.Conclusion != "failure" || rr.At.IsZero() || rr.Failed != "" {
		t.Errorf("the re-run's record = %+v", rr)
	}
	evs := r.events(0, "fix.open_ci_rerun")
	if len(evs) != 1 || evs[0].Text != "example/shop#7: required check build did not run at aaaaaaa, as run 42673098082 of ci.yml started no job "+
		"(failure); the factory re-ran it as talkable-app" {
		t.Errorf("fix.open_ci_rerun = %+v", evs)
	}
	reads := len(r.ci.callsOf("head_runs"))
	for range 5 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	if calls := r.reruns(); !slices.Equal(calls, want) {
		t.Fatalf("reruns = %q, want one for the head", calls)
	}
	if n := len(r.ci.callsOf("head_runs")) - reads; n > 5 {
		t.Errorf("head runs read %d times in 5 ticks, want one a tick at most while the re-run waits", n)
	}
}

// The re-run's new attempt (the same run id, run_attempt 2) runs: its
// build check shows in magnum's registry, the look waits, and once it
// passed the PR is idle; nothing is re-run again.
func TestTheReRunsNewAttemptEndsTheWait(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	run := noJobRun()
	run.Attempt, run.Status, run.Conclusion = 2, "in_progress", ""
	r.setHeadRuns(headA, run)
	r.checks("PENDING", append(othersPassed(), build(store.CheckPending))...)
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa")
	run.Status, run.Conclusion = "completed", "success"
	r.setHeadRuns(headA, run)
	r.checks("SUCCESS", append(othersPassed(), build(store.CheckPassed))...)
	r.clock.Add(time.Minute)
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
}

// A second start that fails at the head (the re-run's attempt 2 ends
// "failure" with no job) needs you at once, with words that say the run
// failed to start twice and name it; the fix lane says it once
// (fix.open_ci_rerun_twice) and nothing re-runs it again.
func TestARunThatFailsToStartTwiceNeedsYou(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	run := noJobRun()
	run.Attempt = 2
	r.setHeadRuns(headA, run)
	r.clock.Add(time.Minute)
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: run 42673098082 of ci.yml failed to start twice (failure); "+
		"re-run it on GitHub, or push")
	evs := r.events(0, "fix.open_ci_rerun_twice")
	if len(evs) != 1 || evs[0].Text != "example/shop#7: run 42673098082 of ci.yml failed to start twice at aaaaaaa (failure): the PR needs you" {
		t.Errorf("fix.open_ci_rerun_twice events = %+v, want one", evs)
	}
	for range 3 {
		r.clock.Add(10 * time.Minute)
		r.touch(shopPR)
		r.tick()
	}
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
	if n := len(r.events(0, "fix.open_ci_rerun_twice")); n != 1 {
		t.Errorf("fix.open_ci_rerun_twice said %d times, want once", n)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "run 42673098082 of ci.yml failed to start twice")
}

// GitHub refuses the re-run (HTTP 403) to an identity that may not run
// workflows: the PR needs you with the words of an identity that cannot
// start workflows, never GitHub's message, and the head is not re-run
// again.
func TestAReRunGitHubForbidsNeedsYou(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.ci.rerunErr = &github.APIError{Op: "rerun", Status: 403, Message: "Resource not accessible by integration"}
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum's re-run of run 42673098082 of ci.yml failed "+
		"(GitHub answered HTTP 403: talkable-app cannot start workflows, an App needs Actions: write; "+
		"set [[repo]] ci_dispatch_as to an identity that can); re-run it on GitHub")
	evs := r.events(0, "fix.open_ci_rerun_failed")
	if len(evs) != 1 || strings.Contains(evs[0].Text, "Resource not accessible") || !strings.Contains(evs[0].Text, "HTTP 403") {
		t.Fatalf("fix.open_ci_rerun_failed = %+v", evs)
	}
	r.clock.Add(30 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
}

// A PR that changes its own workflows or actions (a workflow, a local
// action, any action.yml or action.yaml) is never re-run: its run would
// run its own code with the repository's secrets.
func TestTheLookNeverReRunsAPRThatChangesItsWorkflowsOrActions(t *testing.T) {
	for _, p := range []string{".github/workflows/ci.yml", ".github/actions/setup/action.yml", "tools/lint/action.yaml", "action.yml"} {
		t.Run(p, func(t *testing.T) {
			r := rerunLook(t, "README.md", p)
			r.setHeadRuns(headA, noJobRun())
			r.tick()
			r.tick()
			if calls := r.reruns(); len(calls) != 0 {
				t.Fatalf("re-ran %q", calls)
			}
			r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum does not re-run run 42673098082 of ci.yml "+
				"(the PR changes its own workflows or actions); re-run it on GitHub")
			if evs := r.events(0, "fix.open_ci_rerun_refused"); len(evs) != 1 {
				t.Fatalf("fix.open_ci_rerun_refused events = %+v, want one", evs)
			}
		})
	}
}

// The re-run reads the head's own file list: a list GitHub cut short (a
// file past it may change a workflow) is refused once for the head, and a
// stored list of an older head re-runs nothing until magnum's poll lists
// the head's, when it re-runs it once.
func TestTheLookReRunsOnlyAHeadWhoseFilesItCanCheck(t *testing.T) {
	t.Run("a list GitHub cut short", func(t *testing.T) {
		r := rerunLook(t)
		r.magnumCI(func(c *FixCIPR) { c.Files.Truncated = true })
		r.setHeadRuns(headA, noJobRun())
		r.tick()
		r.tick()
		if calls := r.reruns(); len(calls) != 0 {
			t.Fatalf("re-ran %q", calls)
		}
		r.wantOpen(fixwork.OpenNeedsYou, "magnum does not re-run run 42673098082 of ci.yml (GitHub did not list every file of the PR); re-run it on GitHub")
		if evs := r.events(0, "fix.open_ci_rerun_refused"); len(evs) != 1 {
			t.Fatalf("fix.open_ci_rerun_refused events = %+v, want one", evs)
		}
	})
	t.Run("an older head's list", func(t *testing.T) {
		r := rerunLook(t)
		r.magnumCI(func(c *FixCIPR) { c.Files.HeadSHA = headB })
		r.setHeadRuns(headA, noJobRun())
		r.tick()
		r.tick()
		if calls := r.reruns(); len(calls) != 0 {
			t.Fatalf("re-ran %q by an older head's files", calls)
		}
		if rr := r.rerunRecord(); rr.Decided() {
			t.Fatalf("the record = %+v by an older head's files, want undecided", rr)
		}
		r.magnumCI(func(c *FixCIPR) { c.Files.HeadSHA = headA })
		r.touch(shopPR)
		r.tick()
		if calls := r.reruns(); len(calls) != 1 {
			t.Fatalf("reruns = %q once the head's files are listed, want one", calls)
		}
	})
}

// A run of the head that has not ended (queued, no job yet) is no start
// that failed: the look re-runs nothing beside it (the workflow's
// concurrency group would cancel it), waits, and reads the head's runs
// again only settle_max later; a startup_failure then is re-run without a
// read of its jobs.
func TestAQueuedRunIsNoStartThatFailed(t *testing.T) {
	r := rerunLook(t)
	run := noJobRun()
	run.Status, run.Conclusion = "queued", ""
	r.setHeadRuns(headA, run)
	r.tick()
	for range 5 {
		r.clock.Add(time.Minute)
		r.touch(shopPR)
		r.tick()
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: run 42673098082 has started no job yet")
	if calls := r.ci.callsOf("head_runs"); len(calls) != 1 {
		t.Fatalf("head runs read %d times in 6 looks, want once", len(calls))
	}
	if calls := r.reruns(); len(calls) != 0 {
		t.Fatalf("re-ran %q beside a queued run", calls)
	}
	run.Status, run.Conclusion = "completed", "startup_failure"
	r.setHeadRuns(headA, run)
	r.clock.Add(20 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if calls := r.reruns(); !slices.Equal(calls, []string{"rerun:example/shop#42673098082"}) {
		t.Fatalf("reruns = %q", calls)
	}
	if calls := r.ci.callsOf("run_jobs:"); len(calls) != 0 {
		t.Errorf("jobs read %q: a startup_failure started none", calls)
	}
}

// A run that started no job beside an older run of another workflow that
// is still queued is not re-run either (P3-3 of T4d.5's review): the read
// of the head's runs records no run to re-run beside the queued one (the
// verdict's wait on the queued run comes first, so the record shows it),
// the look waits beside it and reads the head's runs again settle_max
// later, and re-runs the run that started no job once the other ended. A
// queued run newer than the run that started no job leaves that run's jobs
// unread.
func TestARunThatStartedNoJobBesideAQueuedRunIsNotReRun(t *testing.T) {
	r := rerunLook(t)
	queued := github.WorkflowRun{ID: liveRunID - 7, Status: "queued", Workflow: "lint.yml", Event: "pull_request", HeadSHA: headA}
	r.setHeadRuns(headA, noJobRun(), queued)
	for range 3 {
		r.tick()
		r.clock.Add(time.Minute)
		r.touch(shopPR)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: run 42673098075 has started no job yet")
	if calls := r.reruns(); len(calls) != 0 {
		t.Fatalf("re-ran %q beside a queued run", calls)
	}
	if calls := r.ci.callsOf("head_runs"); len(calls) != 1 {
		t.Fatalf("head runs read %d times in 3 looks, want once", len(calls))
	}
	if rec := r.rerunRecord(); rec.Run != nil || rec.Queued != queued.ID {
		t.Fatalf("the record beside a queued run = %+v, want the queued run and no run to re-run", rec)
	}
	queued.Status, queued.Conclusion = "completed", "success"
	r.setHeadRuns(headA, noJobRun(), queued)
	r.clock.Add(20 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if calls := r.reruns(); !slices.Equal(calls, []string{"rerun:example/shop#42673098082"}) {
		t.Fatalf("reruns = %q once the queued run ended, want the run that started no job", calls)
	}
	t.Run("a queued run newer than it", func(t *testing.T) {
		r := rerunLook(t)
		queued.Status, queued.Conclusion = "queued", ""
		r.setHeadRuns(headA, queued, noJobRun())
		r.tick()
		if rec := r.rerunRecord(); rec.Run != nil || rec.Queued != queued.ID || len(r.reruns()) != 0 {
			t.Fatalf("the record beside a newer queued run = %+v, reruns %q; want the queued run alone", rec, r.reruns())
		}
		if calls := r.ci.callsOf("run_jobs:"); len(calls) != 0 {
			t.Errorf("jobs read %q beside a queued run: nothing is re-run there", calls)
		}
	})
}

// Only a run of a .github/workflows file, for a pull_request or a push,
// that ended with no job started is re-run: GitHub's startup_failure (no
// jobs read), or a failure or a cancel whose latest attempt has no job.
// Any other run leaves rule 11's words as they were, and the head's runs
// are read once for the head, never per look.
func TestOnlyARunThatEndedWithNoJobStartedIsReRun(t *testing.T) {
	for _, c := range []struct {
		name            string
		event, workflow string
		conclusion      string
		jobs            int
		rerun           bool
		jobReads        int
	}{
		{"startup failure", "pull_request", "ci.yml", "startup_failure", 0, true, 0},
		{"failure with no job", "pull_request", "ci.yml", "failure", 0, true, 1},
		{"cancelled with no job", "pull_request", "ci.yml", "cancelled", 0, true, 1},
		{"push startup failure", "push", "ci.yml", "startup_failure", 0, true, 0},
		{"failure with a job", "pull_request", "ci.yml", "failure", 1, false, 1},
		{"action required", "pull_request", "ci.yml", "action_required", 0, false, 0},
		{"skipped", "pull_request", "ci.yml", "skipped", 0, false, 0},
		{"success", "pull_request", "ci.yml", "success", 0, false, 0},
		{"a dispatch", "workflow_dispatch", "ci.yml", "failure", 0, false, 0},
		{"a dynamic run", "dynamic", "", "startup_failure", 0, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rerunLook(t)
			run := noJobRun()
			run.Event, run.Workflow, run.Conclusion = c.event, c.workflow, c.conclusion
			r.setHeadRuns(headA, run)
			r.setJobs(liveRunID, c.jobs)
			for range 6 {
				r.tick()
				r.clock.Add(time.Minute)
				r.touch(shopPR)
			}
			if calls := r.reruns(); (len(calls) == 1) != c.rerun || len(calls) > 1 {
				t.Fatalf("reruns = %q, want a re-run %v", calls, c.rerun)
			}
			if n := len(r.ci.callsOf("run_jobs:")); n != c.jobReads {
				t.Errorf("jobs read %d times, want %d", n, c.jobReads)
			}
			if !c.rerun {
				r.wantOpen(fixwork.OpenNeedsYou, rule11Words)
				if calls := r.ci.callsOf("head_runs"); len(calls) != 1 {
					t.Errorf("head runs read %d times, want once for the head", len(calls))
				}
			}
		})
	}
}

// Each workflow's newest run for an event is the one that counts: an older
// run of ci.yml that started no job, which a newer run of ci.yml for the
// same event at the head followed with its jobs, is not re-run, and the
// older one's jobs are not read.
func TestAnOlderRunOfAWorkflowThatRanAgainIsNotReRun(t *testing.T) {
	r := rerunLook(t)
	newer := noJobRun()
	newer.ID = liveRunID + 5
	r.setHeadRuns(headA, newer, noJobRun())
	r.setJobs(newer.ID, 2)
	r.tick()
	r.tick()
	if calls := r.reruns(); len(calls) != 0 {
		t.Fatalf("re-ran %q, an older run of a workflow that ran again", calls)
	}
	if calls := r.ci.callsOf("run_jobs:"); !slices.Equal(calls, []string{"run_jobs:42673098087"}) {
		t.Errorf("jobs reads = %q, want the newer run's only", calls)
	}
	r.wantOpen(fixwork.OpenNeedsYou, rule11Words)
}

// A read of the head's runs that fails is said once
// (fix.open_ci_runs_error, GitHub's status, never its message), leaves
// rule 11's words, and is read again only settle_max later; that read
// finds the run and re-runs it.
func TestAFailedReadOfTheHeadsRunsIsSaidOnceAndReadAgainAfterSettleMax(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.ci.headRunsErr = &github.APIError{Op: "head runs", Status: 502, Message: "Bad Gateway: <html>"}
	for range 6 {
		r.tick()
		r.clock.Add(time.Minute)
		r.touch(shopPR)
	}
	r.wantOpen(fixwork.OpenNeedsYou, rule11Words)
	if calls := r.ci.callsOf("head_runs"); len(calls) != 1 {
		t.Fatalf("head runs read %d times in 6 looks, want once", len(calls))
	}
	evs := r.events(0, "fix.open_ci_runs_error")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "the runs at aaaaaaa, read as talkable-app: GitHub answered HTTP 502") ||
		strings.Contains(evs[0].Text, "Bad Gateway") {
		t.Fatalf("fix.open_ci_runs_error events = %+v, want one with GitHub's status", evs)
	}
	r.ci.mu.Lock()
	r.ci.headRunsErr = nil
	r.ci.mu.Unlock()
	r.clock.Add(15 * time.Minute)
	r.touch(shopPR)
	r.tick()
	if calls := r.reruns(); !slices.Equal(calls, []string{"rerun:example/shop#42673098082"}) {
		t.Fatalf("reruns = %q after the read again", calls)
	}
}

// A failed read of the head's runs is said once per cause (P3-2 of T4d.5's
// review): the read settle_max later that fails with the same status says
// nothing more, and one that fails with another status says it again.
func TestAFailedReadOfTheHeadsRunsIsSaidOncePerCause(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	for i, c := range []struct {
		status, said int
	}{{502, 1}, {502, 1}, {503, 2}} {
		r.ci.mu.Lock()
		r.ci.headRunsErr = &github.APIError{Op: "head runs", Status: c.status, Message: "Bad Gateway: <html>"}
		r.ci.mu.Unlock()
		r.tick()
		if calls := r.ci.callsOf("head_runs"); len(calls) != i+1 {
			t.Fatalf("read %d: head runs read %d times, want %d", i+1, len(calls), i+1)
		}
		if evs := r.events(0, "fix.open_ci_runs_error"); len(evs) != c.said {
			t.Fatalf("read %d (HTTP %d): fix.open_ci_runs_error said %d times, want %d", i+1, c.status, len(evs), c.said)
		}
		r.clock.Add(21 * time.Minute) // past settle_max: the read is due again
		r.touch(shopPR)
	}
}

// A new head starts fresh: the re-run record is the last head's, so a run
// that started no job at the next head is read and re-run once again.
func TestANewHeadIsReRunAfresh(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	run := noJobRun()
	run.ID, run.HeadSHA = liveRunID+1, headB
	r.setHeadRuns(headB, run)
	r.moveTo(headB)
	r.tick()
	r.tick()
	want := []string{"rerun:example/shop#42673098082", "rerun:example/shop#42673098083"}
	if calls := r.reruns(); !slices.Equal(calls, want) {
		t.Fatalf("reruns = %q, want %q", calls, want)
	}
}

// With ci_dispatch, a head whose run started no job is re-run, not
// dispatched (the run of its own event, whose suite GitHub's rollup
// lists); a head with no run at all is dispatched as before.
func TestCIDispatchReRunsARunThatStartedNoJobAndDispatchesAHeadWithNone(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q beside a run that started no job", calls)
	}
	if calls := r.reruns(); len(calls) != 1 {
		t.Fatalf("reruns = %q, want one", calls)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	r2 := ciDispatchedLook(t, "", "app/models/order.rb")
	r2.tick()
	r2.tick()
	if calls := r2.dispatches(); len(calls) != 1 {
		t.Fatalf("dispatches = %q, want one where no run started", calls)
	}
	r2.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
}

// lowBudgetOf makes magnum's record of identity id's GitHub budget below
// the floor until until.
func (r *ciLookRig) lowBudgetOf(id string, until time.Time) {
	r.cfg.GitHub.BudgetFloor = 500
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	r.fixes.lows[id] = engine.GitHubLow{Since: r.clock.Now(), Remaining: 100, Limit: 5000, Floor: 500, Until: until}
}

// Under the factory's pause (`magnum pause`) the look reads the head's
// runs but re-runs nothing, and says so; the first look after `magnum
// resume` re-runs it. Below the floor of the identity it reads as (the
// poll identity's, then ci_dispatch_as's) it reads nothing, and says so
// where the look's own wait for the budget does not speak first; once the
// budget is back it reads and re-runs.
func TestTheLookReRunsOnceThePauseAndTheBudgetAllow(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.pause(time.Time{}, "lunch")
	r.tick()
	r.tick()
	if calls := r.reruns(); len(calls) != 0 {
		t.Fatalf("re-ran %q under the pause", calls)
	}
	if calls := r.ci.callsOf("head_runs"); len(calls) != 1 {
		t.Fatalf("head runs read %d times under the pause, want once", len(calls))
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: required check build did not run; magnum re-runs run 42673098082 of ci.yml once the pause ends")
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if calls := r.reruns(); len(calls) != 1 {
		t.Fatalf("reruns = %q after the pause, want one", calls)
	}

	r = rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	until := r.clock.Now().Add(20 * time.Minute)
	r.lowBudgetOf("talkable-app", until)
	r.tick()
	r.tick()
	if calls := r.ci.callsOf("head_runs"); len(calls) != 0 {
		t.Fatalf("read the head's runs below the poll identity's floor: %q", calls)
	}
	r.clock.Add(until.Sub(r.clock.Now()) + time.Minute)
	r.touch(shopPR)
	r.tick()
	r.tick()
	if calls := r.reruns(); len(calls) != 1 {
		t.Fatalf("reruns = %q once the budget is back", calls)
	}

	r = rerunLook(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatchAs: "zhuravel"})
	r.setHeadRuns(headA, noJobRun())
	until = r.clock.Now().Add(20 * time.Minute)
	r.lowBudgetOf("zhuravel", until)
	r.tick()
	r.tick()
	if calls := r.ci.callsOf("head_runs"); len(calls) != 0 {
		t.Fatalf("read the head's runs below ci_dispatch_as's floor: %q", calls)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: required check build did not run; magnum reads the head's runs once the GitHub budget allows")
	r.clock.Add(until.Sub(r.clock.Now()) + time.Minute)
	r.touch(shopPR)
	r.tick()
	r.tick()
	if calls := r.reruns(); len(calls) != 1 {
		t.Fatalf("reruns = %q once the budget is back", calls)
	}
	if batches := r.ci.callsOf("actions:"); slices.ContainsFunc(batches, func(b string) bool { return b != "actions:zhuravel" }) {
		t.Errorf("Actions batches = %q, want each as zhuravel", batches)
	}
}

// The re-run's attempt that waits for a runner past settle_max keeps the
// look waiting, as a started run does, and the fix lane goes on reading
// it: once it ends with no job started either, the PR needs you with the
// second failure, said once.
func TestAReRunStillQueuedPastSettleMaxKeepsTheLookWaitingUntilItEnds(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	run := noJobRun()
	run.Attempt, run.Status, run.Conclusion = 2, "queued", ""
	r.setHeadRuns(headA, run)
	r.tick()
	r.clock.Add(25 * time.Minute) // past settle_max after the re-run; its attempt 2 is queued
	r.touch(shopPR)
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	run.Status, run.Conclusion = "completed", "startup_failure"
	r.setHeadRuns(headA, run)
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: run 42673098082 of ci.yml failed to start twice "+
		"(startup failure); re-run it on GitHub, or push")
	if evs := r.events(0, "fix.open_ci_rerun_twice"); len(evs) != 1 {
		t.Errorf("fix.open_ci_rerun_twice events = %+v, want one", evs)
	}
}

// The re-run is recorded before its call: at the call, the PR work's record
// of the head already says that the factory re-ran the run, so a daemon
// that stops between the call and the record after it finds the head
// re-run when it starts again, and never re-runs it twice.
func TestTheReRunIsRecordedBeforeItsCall(t *testing.T) {
	r := rerunLook(t)
	var mu sync.Mutex
	var atCall []fixwork.CIRerun
	r.ci.onRerun = func() {
		mu.Lock()
		defer mu.Unlock()
		atCall = append(atCall, r.rerunRecord())
	}
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(atCall) != 1 || atCall[0].At.IsZero() || atCall[0].Run == nil || atCall[0].Run.ID != liveRunID || atCall[0].Failed != "" ||
		!atCall[0].Decided() {
		t.Fatalf("the record at the re-run's call = %+v, want one that says the factory re-ran run %d", atCall, liveRunID)
	}
}

// staleStep is a look's step on the shop PR whose own copy of the PR
// work's record of the head's runs is zero (a look that saw none), and its
// batch.
func (r *ciLookRig) staleStep() (*lookStep, *ciBatch) {
	r.t.Helper()
	w := r.work(r.w.ID)
	w.CIRerun = fixwork.CIRerun{}
	r.fixes.mu.Lock()
	look := r.fixes.looks[shopPR]
	r.fixes.mu.Unlock()
	s := &lookStep{c: &openCand{in: lookInput{w: w}, look: look}, f: fixwork.Facts{PR: look.PR, CI: fixwork.OpenCI{Missing: []string{"build"}}}}
	return s, r.e.lookActs(s)
}

// A head the record says the factory re-ran or refused to re-run is
// neither read nor re-run again by a look whose own copy of the record
// said none: the read and the re-run each read the stored record again
// before they act, and leave it as it is.
func TestARecordedReRunIsNotRedoneByALookThatCouldNotReadTheRecord(t *testing.T) {
	for _, c := range []struct {
		name, path, event string
	}{
		{"re-run", "source/partials/ip_list.rst", "fix.open_ci_rerun"},
		{"refused", ".github/workflows/ci.yml", "fix.open_ci_rerun_refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rerunLook(t, c.path)
			r.setHeadRuns(headA, noJobRun())
			r.tick()
			stored := r.rerunRecord()
			if !stored.Decided() {
				t.Fatalf("record = %+v, want the head decided", stored)
			}
			reads, reruns := len(r.ci.callsOf("head_runs")), len(r.reruns())
			s, acts := r.staleStep()
			defer s.endActs()
			if got, ok := r.e.lookReadRuns(r.ctx, s, acts); !ok || !got.Decided() || !got.At.Equal(stored.At) || got.Refused != stored.Refused {
				t.Errorf("read = %+v, %v; want the stored record %+v", got, ok, stored)
			}
			s, acts = r.staleStep()
			defer s.endActs()
			unread := fixwork.CIRerun{Head: headA, ReadAt: r.clock.Now(), Run: &fixwork.CINoJob{ID: liveRunID, Workflow: "ci.yml", Attempt: 1,
				Conclusion: "failure"}}
			if got, ok := r.e.lookRerun(r.ctx, s, acts, unread); !ok || !got.Decided() || !got.At.Equal(stored.At) || got.Refused != stored.Refused {
				t.Errorf("re-run = %+v, %v; want the stored record %+v", got, ok, stored)
			}
			if n := len(r.ci.callsOf("head_runs")) - reads; n != 0 {
				t.Errorf("read the head's runs %d more times", n)
			}
			if n := len(r.reruns()) - reruns; n != 0 {
				t.Errorf("re-ran %d more times", n)
			}
			if n := len(r.events(0, c.event)); n != 1 {
				t.Errorf("%s said %d times, want once", c.event, n)
			}
			if got := r.rerunRecord(); !got.Decided() || !got.At.Equal(stored.At) || got.Refused != stored.Refused || got.Run == nil {
				t.Errorf("record = %+v after, want %+v", got, stored)
			}
		})
	}
}

// A run of the head that has not ended holds the re-run, and the wait says
// what GitHub said of it: one it has not given a runner yet (queued,
// pending) has started no job yet, and one that runs or waits for an
// environment (in_progress, waiting) has not ended. Here it is a run of
// ci.yml started by hand on the PR's branch, beside the run that started
// no job.
func TestTheWaitBesideARunOfTheHeadThatHasNotEndedSaysWhetherItStarted(t *testing.T) {
	for _, c := range []struct{ status, why string }{
		{"queued", "CI at aaaaaaa: run 42673098089 has started no job yet"},
		{"pending", "CI at aaaaaaa: run 42673098089 has started no job yet"},
		{"in_progress", "CI at aaaaaaa: run 42673098089 has not ended"},
		{"waiting", "CI at aaaaaaa: run 42673098089 has not ended"},
	} {
		t.Run(c.status, func(t *testing.T) {
			r := rerunLook(t)
			byHand := noJobRun()
			byHand.ID, byHand.Event, byHand.Status, byHand.Conclusion = liveRunID+7, "workflow_dispatch", c.status, ""
			r.setHeadRuns(headA, byHand, noJobRun())
			r.tick()
			r.tick()
			r.wantOpen(fixwork.OpenWaits, c.why)
			if calls := r.reruns(); len(calls) != 0 {
				t.Fatalf("re-ran %q beside a run that has not ended", calls)
			}
		})
	}
}

// settle_max after the re-run with no new attempt seen, or with one that
// ended without the required check, the PR needs you, with how it ended.
func TestAReRunWhoseAttemptNeverCameOrEndedWithoutTheCheckNeedsYou(t *testing.T) {
	r := rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d after the look past settle_max, want 1", n)
	}
	r.tick() // GitHub lists attempt 1 still
	r.clock.Add(10 * time.Minute)
	r.touch(shopPR)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	r.clock.Add(11 * time.Minute)
	r.touch(shopPR)
	r.tick()
	v := r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	if !strings.HasSuffix(v.Why, " and no new attempt came; re-run it on GitHub") {
		t.Errorf("why = %q, want no new attempt", v.Why)
	}

	r = rerunLook(t)
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	run := noJobRun()
	run.Attempt, run.Conclusion = 2, "success"
	r.setHeadRuns(headA, run)
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	r.clock.Add(20 * time.Minute)
	r.touch(shopPR)
	r.tick()
	v = r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum re-ran run 42673098082 of ci.yml at ")
	if !strings.HasSuffix(v.Why, " and it ended (success) without it; re-run it on GitHub") {
		t.Errorf("why = %q, want how the attempt ended", v.Why)
	}
	if n := len(r.reruns()); n != 1 {
		t.Fatalf("reruns = %d, want 1", n)
	}
}

// [[repo]] ci_dispatch_as alone (no ci_dispatch) names who reads the head's
// runs and re-runs: the live repository's poll identity is an App with
// Actions: read only, whose re-run GitHub refuses.
func TestTheReRunGoesAsCIDispatchAsWithoutCIDispatch(t *testing.T) {
	r := rerunLook(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatchAs: "zhuravel"})
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	if calls := r.reruns(); !slices.Equal(calls, []string{"rerun:example/shop#42673098082"}) {
		t.Fatalf("reruns = %q", calls)
	}
	if batches := r.ci.callsOf("actions:"); len(batches) == 0 || slices.ContainsFunc(batches, func(b string) bool { return b != "actions:zhuravel" }) {
		t.Errorf("Actions batches = %q, want each as zhuravel", batches)
	}
	if evs := r.events(0, "fix.open_ci_rerun"); len(evs) != 1 || !strings.HasSuffix(evs[0].Text, " as zhuravel") {
		t.Errorf("fix.open_ci_rerun = %+v; want it to name zhuravel", evs)
	}
}

// Nothing starts with [factory] fix off: the look reads the head's runs
// (a read starts nothing) and says that it would re-run the one that
// started no job, but re-runs nothing; with the key on it does.
func TestTheLookReRunsNothingWithTheKeyOff(t *testing.T) {
	r := rerunLook(t)
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.setHeadRuns(headA, noJobRun())
	r.tick()
	r.tick()
	if calls := r.reruns(); len(calls) != 0 {
		t.Fatalf("re-ran %q with the key off", calls)
	}
	if calls := r.ci.callsOf("head_runs"); len(calls) != 1 {
		t.Errorf("head runs read %d times with the key off, want once", len(calls))
	}
	r.wantOpen(fixwork.OpenNeedsYou, "required check build did not run at aaaaaaa: magnum re-runs run 42673098082 of ci.yml")
	if rr := r.rerunRecord(); rr.Decided() {
		t.Errorf("the record = %+v with the key off, want no re-run", rr)
	}
	r.cfg.Factory.Fix = config.FactoryFixOn
	r.touch(shopPR)
	r.tick()
	if calls := r.reruns(); len(calls) != 1 {
		t.Fatalf("reruns = %q with the key on, want one", calls)
	}
}

// The fix lane reads the re-run's attempt only while it waits and the PR
// is at its head and misses a required check, and never below the
// identity's budget floor; a moved head's re-run is the old head's, and a
// head whose required check ran needs no read.
func TestTheFactoryReadsItsReRunsAttemptOnlyWhileItWaits(t *testing.T) {
	setup := func(t *testing.T) *ciLookRig {
		t.Helper()
		r := rerunLook(t)
		r.setHeadRuns(headA, noJobRun())
		r.tick()
		if n := len(r.reruns()); n != 1 {
			t.Fatalf("reruns = %d, want 1", n)
		}
		return r
	}
	reads := func(r *ciLookRig, ticks int) int {
		before := len(r.ci.callsOf("head_runs"))
		for range ticks {
			r.clock.Add(time.Minute)
			r.e.ciAfterPushes(r.ctx)
		}
		return len(r.ci.callsOf("head_runs")) - before
	}
	t.Run("while it waits", func(t *testing.T) {
		r := setup(t)
		if n := reads(r, 3); n != 3 {
			t.Errorf("the attempt read %d times in 3 ticks of the wait, want 3", n)
		}
	})
	t.Run("the head moved", func(t *testing.T) {
		r := setup(t)
		r.moveTo(headB)
		if n := reads(r, 3); n != 0 {
			t.Errorf("the attempt of an older head's re-run read %d times, want none", n)
		}
	})
	t.Run("the check ran", func(t *testing.T) {
		r := setup(t)
		r.checks("SUCCESS", append(othersPassed(), build(store.CheckPassed))...)
		if n := reads(r, 3); n != 0 {
			t.Errorf("the attempt read %d times at a head whose required check ran, want none", n)
		}
	})
	t.Run("below the floor", func(t *testing.T) {
		r := setup(t)
		r.lowBudgetOf("talkable-app", r.clock.Now().Add(time.Hour))
		if n := reads(r, 3); n != 0 {
			t.Errorf("the attempt read %d times below the floor, want none", n)
		}
	})
	t.Run("past the wait", func(t *testing.T) {
		r := setup(t)
		r.clock.Add(r.cfg.Pipeline.SettleMax.Duration)
		if n := reads(r, 3); n != 0 {
			t.Errorf("the attempt read %d times past settle_max with none seen, want none", n)
		}
	})
	t.Run("an attempt that ended", func(t *testing.T) {
		r := setup(t)
		run := noJobRun()
		run.Attempt, run.Conclusion = 2, "success"
		r.setHeadRuns(headA, run)
		if n := reads(r, 1); n != 1 {
			t.Fatalf("the attempt read %d times, want 1", n)
		}
		if n := reads(r, 3); n != 0 {
			t.Errorf("an attempt that ended read %d more times, want none", n)
		}
	})
}
