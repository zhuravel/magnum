package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's ci_dispatch_test (DECISIONS "The factory starts
// the CI workflow after its push"): the push is the fixer's, which the
// factory's settle confirmed (its parent merge's push is T4c's).

// pushedCIRig is a CI rig of a repository whose CI workflow runs only when
// a PR opens ([[repo]] ci_dispatch = "ci.yml"), whose PR's files are files,
// and whose fixer pushed headB, which the settle confirmed: magnum's
// registry has the PR at headB.
func pushedCIRig(t *testing.T, files ...string) *ciRig {
	t.Helper()
	r := newCIRig(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml"})
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{0, 1, 1, 0}, "REQUEST_CHANGES" }) // a fix of findings
	r.fixes.setCI(func(c *FixCIPR) {
		c.PR.HeadSHA, c.PR.HeadRef = headB, new("fix-totals")
		c.Files = store.PRFiles{HeadSHA: headB, Paths: files}
	})
	w, _ := r.pushedTurn()
	r.fixTick() // the settle confirms the push
	if t, ok, err := r.e.readTurn(r.work(w.ID)); err != nil || !ok || t.Confirmed != headB {
		r.t.Fatalf("the fixer's push is not confirmed: %+v, %v, %v", t, ok, err)
	}
	return r
}

// The repository's CI runs only when a PR opens, so a push the factory
// makes gets no run of the checks GitHub requires. The factory starts
// ci_dispatch's workflow on the PR's branch itself, 2 minutes after its
// push, as R47 starts it: as [[repo]] ci_dispatch_as, else the poll
// identity, and once for the head, recorded as the start of the PR's CI.
func TestAPushMagnumMadeStartsTheCIWorkflowOnceAfterAGrace(t *testing.T) {
	r := pushedCIRig(t, "app/models/offer.rb")
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q within the grace", calls)
	}
	r.clock.Add(ciPushGrace)
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		t.Fatalf("dispatches = %q, want ci.yml on the PR's branch once", calls)
	}
	if s := r.shopWork().CIDispatch; s.Head != headB || s.At.IsZero() || s.Workflow != "ci.yml" {
		t.Errorf("the start's record = %+v, want the push's", s)
	}
	if evs := r.eventsWith("fix.push_ci_dispatch", "the factory pushed bbbbbbb; started ci.yml on the PR's branch as talkable-app"); len(evs) != 1 {
		t.Errorf("fix.push_ci_dispatch = %+v", r.events(0, "fix.push_ci_dispatch"))
	}
	r.clock.Add(10 * time.Minute)
	r.fixTick()
	r.e.notePush(r.shopWork(), headB) // noted again at the head (a restart cut the drop of its record): the start's record names it
	r.clock.Add(ciPushGrace)
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); len(calls) != 1 {
		t.Errorf("dispatches = %q, want one per head", calls)
	}
}

// A start of ci.yml cancels a run of the same branch that is in progress
// (its concurrency group is the workflow and the branch): the factory never
// starts it while one runs, and starts it once that run ended. A head that
// a run of the workflow ran at already (a repository whose CI runs on
// pushes) needs no start at all.
func TestAPushMagnumMadeWaitsForTheBranchsRunAndSkipsAHeadThatRan(t *testing.T) {
	t.Run("a run of the branch in progress", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb")
		running := github.WorkflowRun{ID: 7, Status: "in_progress", HeadSHA: headA, HeadBranch: "fix-totals", Event: "workflow_dispatch"}
		other := github.WorkflowRun{ID: 6, Status: "in_progress", HeadSHA: ciBaseTip, HeadBranch: "master", Event: "push"}
		r.ci.mu.Lock()
		r.ci.recent = []github.WorkflowRun{running, other}
		r.ci.mu.Unlock()
		r.clock.Add(ciPushGrace)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
			t.Fatalf("dispatched %q while a run of the branch ran", calls)
		}
		running.Status, running.Conclusion = "completed", "success"
		r.ci.mu.Lock()
		r.ci.recent = []github.WorkflowRun{running, other}
		r.ci.mu.Unlock()
		r.clock.Add(time.Minute)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 1 {
			t.Errorf("dispatches = %q, want one once the branch's run ended", calls)
		}
	})
	t.Run("a run at the head", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb")
		r.ci.mu.Lock()
		r.ci.recent = []github.WorkflowRun{{ID: 8, Status: "queued", HeadSHA: headB, HeadBranch: "fix-totals", Event: "push"}}
		r.ci.mu.Unlock()
		r.clock.Add(ciPushGrace)
		r.fixTick()
		r.clock.Add(10 * time.Minute)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
			t.Errorf("dispatched %q for a head its run ran at", calls)
		}
		if n := r.ci.callsOf("recent_runs:"); len(n) != 1 {
			t.Errorf("runs read %d times, want once: the push needs nothing more", len(n))
		}
		if evs := r.eventsWith("fix.push_ci_ran", "ci.yml ran at it already"); len(evs) != 1 {
			t.Errorf("fix.push_ci_ran = %+v", r.events(0, "fix.push_ci_ran"))
		}
	})
}

// R47's refusals hold for the factory's own pushes: a PR that changes its
// own workflows or actions never gets its CI started (it would run its own
// code with the repository's secrets), and a head that moved on since the
// factory's push (the author pushed) is not the factory's to start.
func TestAPushMagnumMadeKeepsR47sRefusals(t *testing.T) {
	t.Run("the PR changes its own workflows", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb", ".github/workflows/ci.yml")
		r.clock.Add(ciPushGrace)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
			t.Fatalf("dispatched %q", calls)
		}
		if s := r.shopWork().CIDispatch; s.Refused != "the PR changes its own workflows or actions" {
			t.Errorf("the start's record = %+v, want refused", s)
		}
		if evs := r.events(0, "fix.push_ci_dispatch_refused"); len(evs) != 1 {
			t.Errorf("fix.push_ci_dispatch_refused = %+v, want one", evs)
		}
	})
	t.Run("the head moved on", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb")
		authors := strings.Repeat("f", 40)
		r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA, c.Files.HeadSHA = authors, authors }) // the poll listed the author's head's files
		r.clock.Add(ciPushGrace)
		r.fixTick()
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
			t.Errorf("dispatched %q for a head the factory did not push", calls)
		}
	})
}

// A fixer's push is the factory's: the settle that confirms it on GitHub
// records it (notePush, the hook every confirmed push of the factory's
// calls), and its CI starts after the grace; a push the settle did not
// confirm starts nothing.
func TestAFixersPushStartsTheCIWorkflow(t *testing.T) {
	r := pushedCIRig(t, "app/models/offer.rb")
	r.clock.Add(ciPushGrace)
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		t.Errorf("dispatches = %q, want ci.yml on the PR's branch once", calls)
	}

	u := newCIRig(t)
	u.cfg.Repos = append(u.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml"})
	u.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{0, 1, 1, 0}, "REQUEST_CHANGES" })
	_, run := u.fixerAtWork(u.fixes, shopPR)
	u.report(run, []string{headB[:7]})
	u.setPRHead(headA, nil) // GitHub never shows the push
	u.rt.endFixer(run, store.RunEnded, "", false)
	for range 6 {
		u.fixTick()
		u.clock.Add(time.Minute)
	}
	if calls := u.ci.callsOf("dispatch:"); len(calls) != 0 {
		t.Errorf("dispatched %q for a push the settle did not confirm", calls)
	}
}

// The run the factory's start made at the head is read into the start's
// record while it may come or runs (the engine's awaitCIRuns and
// dispatchedRun: GitHub's rollup leaves it out): the newest run of the
// workflow at the head created since the start, until the run ended and
// settle_max passed; an older run (someone's start by hand) is not it.
func TestTheRunOfTheFactorysCIStartIsReadIntoItsRecord(t *testing.T) {
	r := pushedCIRig(t, "app/models/offer.rb")
	r.cfg.Repos[len(r.cfg.Repos)-1].RequiredChecks = []string{"Completion"}
	r.fixes.setCI(func(c *FixCIPR) {
		c.PR.CI = &store.CIStatus{SHA: headB, State: "SUCCESS", Complete: true, ByWorkflowFile: true, Checks: []store.CheckResult{
			{Name: "Pronto", State: store.CheckPassed, Workflow: "pronto", WorkflowFile: "pronto.yml", At: t0}}}
	})
	r.clock.Add(ciPushGrace)
	r.fixTick() // the start
	start := r.shopWork().CIDispatch.At
	old := github.WorkflowRun{ID: 40, Status: "completed", Conclusion: "success", Workflow: "ci.yml", HeadSHA: headB, CreatedAt: start.Add(-time.Hour)}
	r.ci.mu.Lock()
	r.ci.dispatched = []github.WorkflowRun{old}
	r.ci.mu.Unlock()
	r.fixTick()
	if s := r.shopWork().CIDispatch; s.Run != nil {
		t.Fatalf("the start's run %+v, want none: the older run is someone else's", s.Run)
	}
	ours := github.WorkflowRun{ID: 41, Status: "in_progress", Workflow: "ci.yml", HeadSHA: headB, CreatedAt: start.Add(10 * time.Second)}
	r.ci.mu.Lock()
	r.ci.dispatched = []github.WorkflowRun{ours, old}
	r.ci.mu.Unlock()
	r.fixTick()
	if s := r.shopWork().CIDispatch; s.Run == nil || s.Run.ID != 41 || !s.Run.Running() {
		t.Fatalf("the start's run %+v, want run 41 running", s.Run)
	}
	ours.Status, ours.Conclusion = "completed", "failure"
	r.ci.mu.Lock()
	r.ci.dispatched = []github.WorkflowRun{ours, old}
	r.ci.mu.Unlock()
	r.clock.Add(time.Minute)
	r.fixTick()
	s := r.shopWork().CIDispatch
	if s.Run == nil || s.Run.Conclusion != "failure" {
		t.Fatalf("the start's run %+v, want run 41 failed", s.Run)
	}
	if ci := fixwork.CIShape3(fixwork.OpenCI{Missing: []string{"Completion"}}, s, fixwork.CIRerun{}); ci.Failed == "" ||
		!strings.Contains(ci.How, "magnum's run of ci.yml ended failure") {
		t.Fatalf("the CI fix's read of the record %+v, want Completion failed in the factory's run", ci)
	}
	reads := len(r.ci.callsOf("dispatched_runs:"))
	r.clock.Add(r.cfg.Pipeline.SettleMax.Duration)
	r.fixTick()
	if n := len(r.ci.callsOf("dispatched_runs:")); n != reads {
		t.Errorf("the runs read %d more times after the run ended and settle_max passed", n-reads)
	}
	if got := r.shopWork().Phase; got == registry.PRWorkFixing {
		t.Errorf("the loop is %s", got)
	}
}
