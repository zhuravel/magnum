package factory

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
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
	return pushedCIRigOn(t, nil, files...)
}

// pushedCIRigOn is pushedCIRig with edit, when set, run on its Deps.
func pushedCIRigOn(t *testing.T, edit func(d *Deps), files ...string) *ciRig {
	t.Helper()
	var edits []func(d *Deps)
	if edit != nil {
		edits = append(edits, edit)
	}
	r := newCIRig(t, edits...)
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
	// S1 of T4c.1's brief: every push the merge of the parent adds reaches
	// the push hook (fix_parent_restart_test.go).
	t.Run("the daemon's merge of the parent", daemonsMergeStartsCI)
	t.Run("the handed merge's push", handedMergeStartsCI)
	t.Run("the held merge's push", heldMergeStartsCI) // T4c.2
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

// pushedFile is the path of the shop PR's record of the factory's push.
func (r *ciRig) pushedFile() string {
	return filepath.Join(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), ciPushedFile)
}

// A push the late settle confirms (GitHub showed the fixer's push only after
// the fix failed for want of it) is the factory's as any confirmed push is:
// the late settle notes it, and its CI workflow starts after the grace
// (P3-4 of T4b's review).
func TestAPushTheLateSettleConfirmsStartsTheCIWorkflow(t *testing.T) {
	r := newCIRig(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml"})
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{0, 1, 1, 0}, "REQUEST_CHANGES" }) // a fix of findings
	r.fixes.setCI(func(c *FixCIPR) {
		c.PR.HeadSHA, c.PR.HeadRef = headB, new("fix-totals")
		c.Files = store.PRFiles{HeadSHA: headB, Paths: []string{"app/models/offer.rb"}}
	})
	w, _ := r.pushedTurn()
	r.setPRHead("", &github.APIError{Status: 502, Message: "Bad Gateway"})
	r.fixTick()
	for range 4 {
		r.clock.Add(8 * time.Minute)
		r.fixTick()
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("past the confirmation's cap the loop is %s, want held for you", got)
	}
	r.setPRHead(headB, nil) // GitHub shows the push at last
	r.fixTick()
	if evs := r.eventsWith("fix.push_confirmed_late", "after the fix failed for want of it"); len(evs) != 1 {
		t.Fatalf("fix.push_confirmed_late %+v, want one", r.events(0, "fix.push_confirmed_late"))
	}
	if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q within the grace", calls)
	}
	r.clock.Add(ciPushGrace)
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		t.Fatalf("dispatches = %q, want ci.yml on the PR's branch once after the late settle's push", calls)
	}
}

// The start of the CI workflow after the factory's push keeps its guards
// (P3-4 of T4b's review): a PR closed since the push drops the push's record
// and starts nothing; the start waits while its identity's budget is below
// the floor, reading no runs, and goes once it recovers; the start's record
// goes before the call, so one that cannot be written starts nothing until
// it can; and a newer push noted while a push's decision runs keeps its
// record, whose head gets a start of its own.
func TestThePushsCIStartKeepsItsGuards(t *testing.T) {
	t.Run("the PR closed since the push", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb")
		r.fixes.setCI(func(c *FixCIPR) { c.PR.GHState = store.GHClosed })
		r.clock.Add(ciPushGrace)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
			t.Fatalf("dispatched %q on a closed PR", calls)
		}
		if _, err := os.Stat(r.pushedFile()); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the push's record after the PR closed: %v, want it dropped", err)
		}
	})
	t.Run("the budget below the floor", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb")
		r.lowBudget(300, r.clock.Now().Add(ciPushGrace+2*time.Minute))
		r.clock.Add(ciPushGrace)
		r.fixTick()
		r.clock.Add(time.Minute)
		r.fixTick()
		if calls := append(r.ci.callsOf("recent_runs:"), r.ci.callsOf("dispatch:")...); len(calls) != 0 {
			t.Fatalf("below the floor: %q, want no read and no start", calls)
		}
		r.clock.Add(2 * time.Minute) // the budget recovers
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 1 {
			t.Fatalf("dispatches = %q once the budget recovered, want one", calls)
		}
	})
	t.Run("the start's record cannot be written", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "factory.db")
		r := pushedCIRigOn(t, func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) }, "app/models/offer.rb")
		db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, err := db.Exec(`CREATE TRIGGER lose_ci_starts BEFORE UPDATE ON pr_work WHEN NEW.ci_dispatch_json != OLD.ci_dispatch_json
			BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
			t.Fatal(err)
		}
		r.clock.Add(ciPushGrace)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
			t.Fatalf("dispatched %q with the start unrecorded", calls)
		}
		if _, err := db.Exec(`DROP TRIGGER lose_ci_starts`); err != nil {
			t.Fatal(err)
		}
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 1 || r.shopWork().CIDispatch.Head != headB {
			t.Fatalf("dispatches = %q, record %+v once the record can be written; want one, recorded", calls, r.shopWork().CIDispatch)
		}
	})
	t.Run("a newer push noted during the decision", func(t *testing.T) {
		r := pushedCIRig(t, "app/models/offer.rb")
		var once sync.Once
		r.ci.mu.Lock()
		r.ci.onRecent = func() { // the factory pushes headC while it decides on headB's CI
			once.Do(func() {
				r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA, c.Files.HeadSHA = headC, headC })
				r.e.notePush(r.shopWork(), headC)
			})
		}
		r.ci.mu.Unlock()
		r.clock.Add(ciPushGrace)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 1 || r.shopWork().CIDispatch.Head != headB {
			t.Fatalf("dispatches = %q, record %+v; want headB's start", calls, r.shopWork().CIDispatch)
		}
		if b, err := os.ReadFile(r.pushedFile()); err != nil || !strings.Contains(string(b), headC) {
			t.Fatalf("the push's record after headB's decision: %q, %v; want headC's kept", b, err)
		}
		r.clock.Add(ciPushGrace)
		r.fixTick()
		if calls := r.ci.callsOf("dispatch:"); len(calls) != 2 || r.shopWork().CIDispatch.Head != headC {
			t.Fatalf("dispatches = %q, record %+v; want headC's own start too", calls, r.shopWork().CIDispatch)
		}
	})
}

// The read of the run the factory's start made waits on what it needs
// (P3-4 of T4b's review): no read while every required check has a run at
// the head (the rollup shows it), none below the identity's budget floor
// (one once it recovers), and none once the PR moved off the head the
// start was made at (that start was the old head's).
func TestTheReadOfTheFactorysStartedRunWaitsOnWhatItNeeds(t *testing.T) {
	checks := func(head string, names ...string) func(c *FixCIPR) {
		return func(c *FixCIPR) {
			c.PR.HeadSHA, c.Files.HeadSHA = head, head
			c.PR.CI = &store.CIStatus{SHA: head, State: "SUCCESS", Complete: true, ByWorkflowFile: true}
			for _, n := range names {
				c.PR.CI.Checks = append(c.PR.CI.Checks, store.CheckResult{Name: n, State: store.CheckPassed, Workflow: "CI", WorkflowFile: "ci.yml", At: t0})
			}
		}
	}
	started := func(t *testing.T, ci func(c *FixCIPR)) *ciRig {
		t.Helper()
		r := pushedCIRig(t, "app/models/offer.rb")
		r.cfg.Repos[len(r.cfg.Repos)-1].RequiredChecks = []string{"Completion"}
		r.fixes.setCI(ci)
		r.clock.Add(ciPushGrace)
		r.tick() // the start
		if s := r.shopWork().CIDispatch; s.At.IsZero() || s.Head != headB {
			t.Fatalf("the start's record %+v, want headB started", s)
		}
		return r
	}
	reads := func(r *ciRig) []string { return r.ci.callsOf("dispatched_runs:") }
	t.Run("every required check ran at the head", func(t *testing.T) {
		r := started(t, checks(headB, "Pronto", "Completion"))
		r.fixTick()
		r.fixTick()
		if n := reads(r); len(n) != 0 {
			t.Fatalf("the runs read %q, want none: Completion ran at the head", n)
		}
	})
	t.Run("the budget below the floor", func(t *testing.T) {
		r := started(t, checks(headB, "Pronto"))
		r.lowBudget(300, r.clock.Now().Add(time.Minute))
		r.fixTick()
		if n := reads(r); len(n) != 0 {
			t.Fatalf("the runs read %q below the floor, want none", n)
		}
		r.clock.Add(time.Minute) // the budget recovers
		r.fixTick()
		if n := reads(r); len(n) == 0 {
			t.Fatalf("no read of the runs once the budget recovered")
		}
	})
	t.Run("the PR moved off the started head", func(t *testing.T) {
		r := started(t, checks(headB, "Pronto"))
		r.fixes.setCI(checks(headC, "Pronto")) // your push since the start
		r.fixTick()
		r.fixTick()
		if n := reads(r); len(n) != 0 {
			t.Fatalf("the runs read %q for a start of the head the PR moved off, want none", n)
		}
	})
}

// A push the factory confirmed is the factory's to finish with `[factory]
// fix` off too (P3-8 of T4b's review): the key goes off after the settle's
// confirmation, and the CI workflow still starts after the grace, as the
// lane still settles and tends the loops at work with the key off; a head
// that moved by the time the key came back would never get its start.
func TestAPushConfirmedBeforeTheKeyWentOffStillStartsTheCIWorkflow(t *testing.T) {
	r := pushedCIRig(t, "app/models/offer.rb")
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.clock.Add(ciPushGrace)
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		t.Fatalf("dispatches = %q with the key off, want ci.yml on the PR's branch once", calls)
	}
	if s := r.shopWork().CIDispatch; s.Head != headB || s.At.IsZero() {
		t.Fatalf("the start's record = %+v, want the push's", s)
	}
}

// A magnum registry file that does not exist (FixCI's NoRegistry) says
// nothing of the PR (FU1's rule): the start after the factory's push takes
// it as a read that failed, keeps its record of the push and starts the CI
// workflow once the registry reads again, never dropping the push as a PR
// that is gone. The read of the start's run already waits on it (it drops
// no record).
func TestAPushsCIStartWaitsOutAMissingMagnumRegistry(t *testing.T) {
	r := pushedCIRig(t, "app/models/offer.rb")
	var kept FixCIPR
	r.fixes.setCI(func(c *FixCIPR) { kept, *c = *c, FixCIPR{NoRegistry: true} })
	r.clock.Add(ciPushGrace)
	r.fixTick()
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q with no registry to read", calls)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), ciPushedFile)); err != nil {
		t.Fatalf("the push's record with no registry to read: %v, want it kept", err)
	}
	r.fixes.setCI(func(c *FixCIPR) { *c = kept })
	r.fixTick()
	if calls := r.ci.callsOf("dispatch:"); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		t.Fatalf("dispatches = %q once the registry reads again, want ci.yml on the PR's branch once", calls)
	}
}

// Every CI error event of the fix lane says GitHub's status, never its
// message (P3-4 of T4d.5's review and B2 of T4d.4's brief check: the
// message can carry a page or the PR's text): readFailed's words, "GitHub
// answered HTTP 502", in the push's two reads of the workflow's runs and in
// the read of its start's run (fix.ci_runs_error), the CI fix's read of the
// failed jobs (fix.ci_read_error) and of the base's CI (fix.ci_base_error).
func TestEveryCIErrorSaysGitHubsStatusNeverItsMessage(t *testing.T) {
	bad := func() error { return &github.APIError{Op: "read", Status: 502, Message: "Bad Gateway: <html>"} }
	for _, c := range []struct {
		name, kind string
		run        func(t *testing.T) *ciRig
	}{
		{"the push's batch", "fix.ci_runs_error", func(t *testing.T) *ciRig {
			t.Helper()
			r := pushedCIRig(t, "app/models/offer.rb")
			r.ci.mu.Lock()
			r.ci.actionsErr = bad()
			r.ci.mu.Unlock()
			r.clock.Add(ciPushGrace)
			r.fixTick()
			return r
		}},
		{"the push's read of the workflow's runs", "fix.ci_runs_error", func(t *testing.T) *ciRig {
			t.Helper()
			r := pushedCIRig(t, "app/models/offer.rb")
			r.ci.mu.Lock()
			r.ci.recentErr = bad()
			r.ci.mu.Unlock()
			r.clock.Add(ciPushGrace)
			r.fixTick()
			return r
		}},
		{"the read of the start's run", "fix.ci_runs_error", func(t *testing.T) *ciRig {
			t.Helper()
			r := pushedCIRig(t, "app/models/offer.rb")
			r.cfg.Repos[len(r.cfg.Repos)-1].RequiredChecks = []string{"Completion"}
			r.fixes.setCI(func(c *FixCIPR) {
				c.PR.CI = &store.CIStatus{SHA: headB, State: "SUCCESS", Complete: true, ByWorkflowFile: true, Checks: []store.CheckResult{
					{Name: "Pronto", State: store.CheckPassed, Workflow: "pronto", WorkflowFile: "pronto.yml", At: t0}}}
			})
			r.clock.Add(ciPushGrace)
			r.fixTick() // the start
			r.ci.mu.Lock()
			r.ci.dispatchedErr = bad()
			r.ci.mu.Unlock()
			r.fixTick()
			return r
		}},
		{"the CI fix's read of the failed jobs", "fix.ci_read_error", func(t *testing.T) *ciRig {
			t.Helper()
			r := newCIRig(t)
			r.ci.headRunsErr = bad()
			r.askCI(true, nil)
			return r
		}},
		{"the CI fix's read of the base's CI", "fix.ci_base_error", func(t *testing.T) *ciRig {
			t.Helper()
			r := newCIRig(t)
			r.ci.baseErr = bad()
			r.askCI(true, nil)
			return r
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := c.run(t)
			evs := r.events(0, c.kind)
			if len(evs) != 1 || !strings.Contains(evs[0].Text, "GitHub answered HTTP 502") || strings.Contains(evs[0].Text, "Bad Gateway") {
				t.Fatalf("%s = %+v, want one saying GitHub's status and not its message", c.kind, evs)
			}
		})
	}
}
