package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's start of the CI workflow (fix_open_runs.go's lookDispatch):
// the ports of the engine's fix_open_ci_test.go, under their names
// (DECISIONS "The factory's look starts the CI workflow and re-runs a run
// that started no job").

// ciLookRig is a look rig (newLookRig) whose fix lane reads and starts CI
// on GitHub through ci (Deps.CI), and whose shop PR's head moved two hours
// ago, past settle_max: magnum's registry lists its checks whole, the
// other apps' passed.
type ciLookRig struct {
	*lookRig
	ci *fakeCI
}

// newCILookRig is a ciLookRig whose head lists files (one .rst file by
// default); edit runs on its deps.
func newCILookRig(t *testing.T, files []string, edit ...func(d *Deps)) *ciLookRig {
	t.Helper()
	ci := &fakeCI{}
	r := &ciLookRig{lookRig: newLookRig(t, append([]func(d *Deps){func(d *Deps) { d.CI = ci }}, edit...)...), ci: ci}
	if len(files) == 0 {
		files = []string{"source/partials/ip_list.rst"}
	}
	r.magnumCI(func(c *FixCIPR) {
		c.PR.CIState = new("SUCCESS")
		c.PR.CI = &store.CIStatus{SHA: c.PR.HeadSHA, State: "SUCCESS", Complete: true, ByWorkflowFile: true, Checks: othersPassed()}
		c.Files, c.Listed = store.PRFiles{HeadSHA: c.PR.HeadSHA, Paths: files}, true
	})
	return r
}

// othersPassed are the other apps' checks of a head, passed: its rollup is
// SUCCESS.
func othersPassed() []store.CheckResult {
	return []store.CheckResult{{Name: "pronto", Workflow: "Pronto", WorkflowFile: "pronto.yml", State: store.CheckPassed},
		{Name: "Devin Review", State: store.CheckPassed}}
}

// magnumCI edits magnum's CI of the shop PR as the look (FixLook) and the
// fix lane's CI reads (FixCI) see it.
func (r *ciLookRig) magnumCI(fn func(c *FixCIPR)) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	l := r.fixes.looks[shopPR]
	fn(&l.FixCIPR)
	r.fixes.looks[shopPR] = l
	r.fixes.ci[shopPR] = l.FixCIPR
}

// checks makes magnum's registry list checks at the shop PR's head, its
// rollup state.
func (r *ciLookRig) checks(state string, checks ...store.CheckResult) {
	r.magnumCI(func(c *FixCIPR) {
		c.PR.CIState = new(state)
		c.PR.CI = &store.CIStatus{SHA: c.PR.HeadSHA, State: state, Complete: true, ByWorkflowFile: true, Checks: checks}
	})
	r.touch(shopPR)
}

// completion is the CI workflow's Completion check in state.
func completion(state string) store.CheckResult {
	return store.CheckResult{Name: "Completion", Workflow: "CI", WorkflowFile: "ci.yml", State: state}
}

// githubRequires makes GitHub's rulesets require checks on master (the
// shop PR's base).
func (r *ciLookRig) githubRequires(checks ...string) {
	r.magnumCI(func(c *FixCIPR) {
		c.Required = store.RequiredChecks{Checks: checks, Source: store.RequiredFromGitHub}
		c.GitHub = store.GitHubRequiredChecks{Branch: "master", Checks: checks, Known: true}
	})
}

// ciDispatchedLook is the engine's ciDispatched: Completion, a check of the
// CI workflow, required by example/shop's [[repo]] list, which names
// ci.yml as its ci_dispatch (as), and a head whose files are files, at
// which the other apps' checks passed and Completion did not run.
func ciDispatchedLook(t *testing.T, as string, files ...string) *ciLookRig {
	t.Helper()
	r := newCILookRig(t, files)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml", CIDispatchAs: as, RequiredChecks: []string{"Completion"}})
	r.magnumCI(func(c *FixCIPR) {
		c.Required = store.RequiredChecks{Checks: []string{"Completion"}, Source: store.RequiredFromConfig}
	})
	return r
}

// dispatches are the starts of a workflow GitHub got.
func (r *ciLookRig) dispatches() []string { return r.ci.callsOf("dispatch:") }

// startedAt is the look's recorded start of the shop PR's CI workflow.
func (r *ciLookRig) started() fixwork.CIStart { return r.work(r.w.ID).CIDispatch }

// The live case: an own PR whose repository requires Completion, and whose
// CI workflow runs only when a PR opens. GitHub lists the other apps'
// checks at the head, all passed, and the rollup says SUCCESS; the look
// never calls such a head idle: past settle_max the required check did not
// run there, and without ci_dispatch it needs you, starting nothing.
func TestTheLookNeverCallsAHeadIdleWhoseRequiredCheckDidNotRun(t *testing.T) {
	r := newCILookRig(t, nil)
	r.githubRequires("Completion")
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: run its workflow on the PR's branch, or push")
	if calls := r.dispatches(); len(calls) != 0 {
		t.Errorf("dispatched %q without ci_dispatch", calls)
	}
}

// With ci_dispatch, the look starts the workflow that produces the
// required check on the PR's branch (as the watch's poll identity) once the
// check did not run at the head past settle_max, records it
// (fix.open_ci_dispatch) and waits for it: never twice for the head, and
// once settle_max passed again with no run, the PR needs you.
func TestTheLookStartsTheCIWorkflowOnceForAHeadWhoseRequiredCheckDidNotRun(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.tick()
	r.tick()
	want := []string{"dispatch:example/shop:ci.yml@fix-totals"}
	if calls := r.dispatches(); !slices.Equal(calls, want) {
		t.Fatalf("dispatches = %q, want %q", calls, want)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
	if s := r.started(); s.Head != headA || s.Workflow != "ci.yml" || s.At.IsZero() || s.Failed != "" {
		t.Errorf("the start's record = %+v", s)
	}
	if evs := r.eventsWith("fix.open_ci_dispatch", "example/shop#7: required check Completion did not run at aaaaaaa; the factory started ci.yml "+
		"on the PR's branch as talkable-app"); len(evs) != 1 {
		t.Errorf("fix.open_ci_dispatch = %+v", r.events(0, "fix.open_ci_dispatch"))
	}
	r.clock.Add(10 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
	r.clock.Add(11 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum started ci.yml at ")
	if calls := r.dispatches(); !slices.Equal(calls, want) {
		t.Fatalf("dispatches = %q, want one for the head", calls)
	}
}

// The run the factory started fills the check in: it runs (CI at the head
// waits), then passes, and the PR is idle.
func TestTheRunOfTheStartedCIWorkflowEndsTheWait(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.tick()
	r.checks("PENDING", append(othersPassed(), completion(store.CheckPending))...)
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa")
	r.checks("SUCCESS", append(othersPassed(), completion(store.CheckPassed))...)
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}

// dispatchedRun is a run of ci.yml a dispatch started at the shop PR's
// head, created at created, in status (and conclusion, once completed).
func dispatchedRun(created time.Time, status, conclusion string) github.WorkflowRun {
	return github.WorkflowRun{ID: 81, Status: status, Conclusion: conclusion, Workflow: "ci.yml", Event: "workflow_dispatch", HeadSHA: headA,
		CreatedAt: created}
}

// setDispatched makes GitHub list runs as the runs a dispatch started at
// the head.
func (r *ciLookRig) setDispatched(runs ...github.WorkflowRun) {
	r.ci.mu.Lock()
	defer r.ci.mu.Unlock()
	r.ci.dispatched = runs
}

// A run the factory started shows nothing in GitHub's rollup of the head
// while it waits for a runner or runs, so one that ran past settle_max
// read as no run. The fix lane reads the workflow's runs a dispatch started
// at the head (ciAwaitRun): a queued or running one keeps the look waiting
// past settle_max, the look that sees the run's Completion calls the PR
// idle, and the reads end there.
func TestARunOfTheStartedCIWorkflowThatOutlastsTheWaitKeepsTheLookWaiting(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
	created := r.clock.Now().Add(2 * time.Second)
	r.setDispatched(dispatchedRun(created, "queued", ""))
	r.clock.Add(15 * time.Minute)
	r.tick()
	r.setDispatched(dispatchedRun(created, "in_progress", ""))
	r.clock.Add(10 * time.Minute) // past settle_max after the start
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
	r.checks("SUCCESS", append(othersPassed(), completion(store.CheckPassed))...)
	r.setDispatched(dispatchedRun(created, "completed", "success"))
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	reads := len(r.ci.callsOf("dispatched_runs:"))
	for range 3 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	if n := len(r.ci.callsOf("dispatched_runs:")) - reads; n != 0 {
		t.Errorf("the runs read %d times in 3 ticks after the run ended, want none", n)
	}
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}

// A run of the started workflow that ended with no run of the required
// check at the head as GitHub's rollup lists it (here a run cancelled
// before its last job; one that failed or timed out is the CI fix's
// failure, fixwork.CIShape3) is no "no run came": settle_max after the
// start the PR needs you with how the run ended, and the reads end.
func TestARunOfTheStartedCIWorkflowThatEndedWithoutTheCheckNeedsYou(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.tick()
	r.setDispatched(dispatchedRun(r.clock.Now().Add(time.Second), "completed", "cancelled"))
	r.clock.Add(5 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
	r.clock.Add(16 * time.Minute)
	r.tick()
	v := r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum started ci.yml at ")
	if !strings.HasSuffix(v.Why, " and its run ended (cancelled) without it; run it on the PR's branch") {
		t.Errorf("why = %q, want the run's end", v.Why)
	}
	reads := len(r.ci.callsOf("dispatched_runs:"))
	for range 3 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	if n := len(r.ci.callsOf("dispatched_runs:")) - reads; n != 0 {
		t.Errorf("the runs read %d times in 3 ticks after the wait, want none", n)
	}
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}

// The look already said that no run came when the run's check came later
// (a check created passed in an older suite of the head): magnum's
// registry lists it at the next poll, and the look calls the PR idle with
// no action of yours.
func TestAPassedCheckThatCameAfterTheWaitClearsNoRunCame(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.tick()
	r.clock.Add(21 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum started ci.yml at ")
	r.checks("SUCCESS", append(othersPassed(), completion(store.CheckPassed))...)
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}

// A PR that changes its own workflows or actions would run its own CI with
// the repository's secrets: the factory starts nothing, says why once
// (fix.open_ci_dispatch_refused, naming the identity it would start as),
// and the PR needs you.
func TestTheLookNeverStartsTheCIWorkflowOfAPRThatChangesItsWorkflows(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb", ".github/workflows/ci.yml")
	r.tick()
	r.tick()
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q for a PR that changes its workflows", calls)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum does not start ci.yml (the PR changes its own workflows or actions)")
	evs := r.events(0, "fix.open_ci_dispatch_refused")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "the factory does not start ci.yml as talkable-app: the PR changes its own workflows or actions") {
		t.Fatalf("fix.open_ci_dispatch_refused events = %+v, want one naming the identity", evs)
	}
}

// A start GitHub refuses (a workflow without a workflow_dispatch trigger
// at the branch: HTTP 422) is recorded (fix.open_ci_dispatch_failed, with
// the status and never GitHub's message, which can name the branch), never
// tried again for the head, and the PR needs you.
func TestAFailedStartOfTheCIWorkflowNeedsYouAndIsNotRepeated(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.ci.dispatchErr = &github.APIError{Op: "dispatch", Status: 422, Message: "Workflow does not have 'workflow_dispatch' trigger"}
	r.tick()
	r.tick()
	r.clock.Add(10 * time.Minute)
	r.tick()
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want one for the head", n)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum's start of ci.yml failed (GitHub answered HTTP 422)")
	evs := r.events(0, "fix.open_ci_dispatch_failed")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "HTTP 422") || strings.Contains(evs[0].Text, "workflow_dispatch") {
		t.Fatalf("fix.open_ci_dispatch_failed = %+v", evs)
	}
	if n := len(r.ci.callsOf("dispatched_runs:")); n != 0 {
		t.Errorf("the runs of a failed start read %d times, want none", n)
	}
}

// A required check its workflow creates only when the jobs it needs end
// (Completion `needs:` the other CI jobs) has no run at the head while that
// workflow runs, however long it takes: the look waits for it as CI at the
// head, past settle_max too, never says that it did not run and starts
// nothing; once it ran and passed the PR is idle.
func TestTheLookWaitsForARequiredCheckWhileTheHeadsChecksRun(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	rspec := store.CheckResult{Name: "RSpec (3)", Workflow: "CI", WorkflowFile: "ci.yml", State: store.CheckPending}
	checks := append(othersPassed(), rspec, store.CheckResult{Name: "Checks", Workflow: "CI", WorkflowFile: "ci.yml", State: store.CheckPassed})
	r.checks("PENDING", checks...)
	r.tick()
	r.tick()
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q while the head's CI ran", calls)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: required check Completion has not started")
	r.clock.Add(30 * time.Minute) // a slow run
	r.touch(shopPR)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: required check Completion has not started")
	checks[2].State = store.CheckPassed
	r.checks("PENDING", append(checks, completion(store.CheckPending))...)
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa")
	r.checks("SUCCESS", append(checks, completion(store.CheckPassed))...)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q", calls)
	}
}

// GitHub's list is the default branch's: a PR stacked on another branch
// merges without its checks, so one with no run at such a PR's head leaves
// rule 11 to the rollup, and the factory starts nothing for it.
func TestTheLookLeavesTheRequiredChecksOfAStackedPRToTheRollup(t *testing.T) {
	r := newCILookRig(t, []string{"app/models/order.rb"})
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml"})
	r.githubRequires("Completion")
	r.magnumCI(func(c *FixCIPR) { c.PR.BaseRef = new("feature-a") })
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q for a stacked PR", calls)
	}
}

// A [[repo]] required_checks list GitHub does not enforce may name a
// workflow whose path filters skip a head: without ci_dispatch an entry
// with no run at the head leaves rule 11 to the rollup.
func TestTheLookLeavesAConfiguredCheckWithNoRunToTheRollupWithoutCIDispatch(t *testing.T) {
	r := newCILookRig(t, nil)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", RequiredChecks: []string{"workflow:CI"}})
	r.magnumCI(func(c *FixCIPR) {
		c.Required = store.RequiredChecks{Checks: []string{"workflow:CI"}, Source: store.RequiredFromConfig}
		c.PR.CI.Checks = []store.CheckResult{{Name: "infra-plan", Workflow: "Infra", WorkflowFile: "infra.yml", State: store.CheckPassed}}
	})
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
}

// A required check ignore_checks names ran at the head though magnum does
// not count it: it is never missing, whether GitHub's rulesets require it
// or a [[repo]] required_checks list of a repository that sets ci_dispatch
// names it, and the PR is idle once the rest passed.
func TestARequiredCheckIgnoreChecksNamesIsNotMissingWhereItRan(t *testing.T) {
	vendor := store.CheckResult{Name: "Vendor Gates", Workflow: "Vendor", WorkflowFile: "vendor.yml", State: store.CheckPassed}
	for name, mod := range map[string]func(r *ciLookRig){
		"GitHub's rulesets": func(r *ciLookRig) { r.githubRequires("Vendor Gates") },
		"required_checks": func(r *ciLookRig) {
			r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml", RequiredChecks: []string{"Vendor Gates"}})
			r.magnumCI(func(c *FixCIPR) {
				c.Required = store.RequiredChecks{Checks: []string{"Vendor Gates"}, Source: store.RequiredFromConfig}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCILookRig(t, []string{"app/models/order.rb"})
			r.cfg.Watches[len(r.cfg.Watches)-1].IgnoreChecks = []string{"Vendor Gates"}
			mod(r)
			r.magnumCI(func(c *FixCIPR) { c.PR.CI.Checks = append(othersPassed(), vendor) })
			r.tick()
			r.tick()
			r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
			if calls := r.dispatches(); len(calls) != 0 {
				t.Fatalf("dispatched %q for a check that ran", calls)
			}
		})
	}
}

// The start reads the head's own file list: a stored list of an older head
// (magnum's poll has not listed the new head's yet, and that head may add a
// workflow) starts nothing, and the look starts it once the head's list is
// stored. A new head after a recorded start is started again, once: the
// start of an older head is not this head's.
func TestTheLookStartsTheCIWorkflowOncePerHeadByThatHeadsFiles(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.tick()
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want one for aaaaaaa", n)
	}
	r.magnumCI(func(c *FixCIPR) { // pushed, its files not listed yet
		c.PR.HeadSHA, c.PR.ReviewedSHA, c.PR.CI.SHA = headB, new(headB), headB
		c.PR.HeadChangedAt = r.clock.Now().Add(-time.Hour)
		c.Review.SHA = headB
	})
	r.edit(shopPR, func(l *FixLook) { l.Stands.SHA = headB })
	r.touch(shopPR)
	r.tick()
	r.tick()
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d with the files of the older head", n)
	}
	r.magnumCI(func(c *FixCIPR) { c.Files.HeadSHA = headB })
	r.touch(shopPR)
	r.tick()
	want := []string{"dispatch:example/shop:ci.yml@fix-totals", "dispatch:example/shop:ci.yml@fix-totals"}
	if calls := r.dispatches(); !slices.Equal(calls, want) {
		t.Fatalf("dispatches = %q, want one for each head", calls)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at bbbbbbb: magnum started ci.yml at ")
	r.tick()
	if n := len(r.dispatches()); n != 2 {
		t.Fatalf("dispatches = %d, want one for each head", n)
	}
}

// The factory starts the workflow only on a PR whose files GitHub listed
// whole (a file past the list may change a workflow) and whose branch it
// knows: it refuses any other once for the head
// (fix.open_ci_dispatch_refused), and the PR needs you. These are startCI's
// R47 refusals (P3-4 of T4b's review: push-truncated-dropped,
// push-branch-unknown-dropped), which the look's start shares with the
// start after the factory's push.
func TestTheLookRefusesToStartTheCIWorkflowOfAHeadItCannotCheck(t *testing.T) {
	for _, c := range []struct {
		name, why string
		edit      func(c *FixCIPR)
	}{
		{"files GitHub did not list whole", "GitHub did not list every file of the PR", func(c *FixCIPR) { c.Files.Truncated = true }},
		{"a branch magnum does not know", "the PR's branch is not known", func(c *FixCIPR) { c.PR.HeadRef = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := ciDispatchedLook(t, "", "app/models/order.rb")
			r.magnumCI(c.edit)
			r.tick()
			r.tick()
			if calls := r.dispatches(); len(calls) != 0 {
				t.Fatalf("dispatched %q", calls)
			}
			if s := r.started(); s.Refused != c.why || !s.At.IsZero() || s.Head != headA {
				t.Fatalf("the start's record = %+v, want refused: %s", s, c.why)
			}
			r.wantOpen(fixwork.OpenNeedsYou, "did not run at aaaaaaa: magnum does not start ci.yml ("+c.why+")")
			if evs := r.events(0, "fix.open_ci_dispatch_refused"); len(evs) != 1 {
				t.Fatalf("fix.open_ci_dispatch_refused events = %+v, want one", evs)
			}
		})
	}
}

// The live case: the watch's poll identity is an App installation that
// may only read Actions, so GitHub refused its start of the workflow.
// [[repo]] ci_dispatch_as names the identity that starts it: the look
// starts it in a batch of that identity, and fix.open_ci_dispatch names
// it. Unset, the look starts it as the poll identity.
func TestTheLookStartsTheCIWorkflowAsCIDispatchAs(t *testing.T) {
	for _, c := range []struct{ as, identity string }{{"zhuravel", "zhuravel"}, {"", "talkable-app"}} {
		t.Run(c.identity, func(t *testing.T) {
			r := ciDispatchedLook(t, c.as, "app/models/order.rb")
			r.tick()
			r.tick()
			if calls := r.dispatches(); len(calls) != 1 {
				t.Fatalf("dispatches = %q, want one", calls)
			}
			if batches := r.ci.callsOf("actions:"); len(batches) == 0 || slices.ContainsFunc(batches, func(b string) bool { return b != "actions:"+c.identity }) {
				t.Errorf("Actions batches = %q, want each as %s", batches, c.identity)
			}
			r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
			if evs := r.events(0, "fix.open_ci_dispatch"); len(evs) != 1 || !strings.HasSuffix(evs[0].Text, " as "+c.identity) {
				t.Errorf("fix.open_ci_dispatch = %+v; want it to name %s", evs, c.identity)
			}
		})
	}
}

// The start waits for the GitHub budget of the identity it starts as (as
// the start after the factory's push reads it): with ci_dispatch_as below
// the floor the look starts nothing and says it waits for the budget, and
// it starts the workflow once the budget is back.
func TestTheStartOfTheCIWorkflowWaitsForTheBudgetOfCIDispatchAs(t *testing.T) {
	r := ciDispatchedLook(t, "zhuravel", "app/models/order.rb")
	r.cfg.GitHub.BudgetFloor = 500
	until := r.clock.Now().Add(20 * time.Minute)
	r.fixes.mu.Lock()
	r.fixes.lows["zhuravel"] = engine.GitHubLow{Since: r.clock.Now(), Remaining: 100, Limit: 5000, Floor: 500, Until: until}
	r.fixes.mu.Unlock()
	r.tick()
	r.tick()
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q below the floor of ci_dispatch_as", calls)
	}
	if n := len(r.ci.callsOf("actions:")); n != 0 {
		t.Fatalf("%d Actions batches below the floor of ci_dispatch_as, want none", n)
	}
	r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: required check Completion did not run; magnum starts ci.yml once the GitHub budget allows")
	r.clock.Add(until.Sub(r.clock.Now()) + time.Minute)
	r.touch(shopPR)
	r.tick()
	if calls := r.dispatches(); !slices.Equal(calls, []string{"dispatch:example/shop:ci.yml@fix-totals"}) {
		t.Fatalf("dispatches = %q once the budget is back", calls)
	}
}

// GitHub refuses a start (HTTP 403) to an identity that may not start
// workflows: an App with Actions: read only, a gh login without push
// access. The verdict and fix.open_ci_dispatch_failed say that the identity
// cannot start workflows, what it needs (by its kind), and that
// ci_dispatch_as names one that can, never GitHub's message; the PR needs
// you exactly as after any refused start, and the head is not started
// again. A 403 for GitHub's rate limit says nothing of the identity.
func TestAStartGitHubForbidsSaysTheIdentityCannotStartWorkflows(t *testing.T) {
	failed := func(t *testing.T, as string, err error) *ciLookRig {
		t.Helper()
		r := ciDispatchedLook(t, as, "app/models/order.rb")
		r.ci.dispatchErr = err
		r.tick()
		r.tick()
		r.clock.Add(10 * time.Minute)
		r.tick()
		if n := len(r.dispatches()); n != 1 {
			t.Fatalf("dispatches = %d, want one for the head", n)
		}
		return r
	}
	unprocessable := failed(t, "zhuravel", &github.APIError{Op: "dispatch", Status: 422, Message: "Workflow does not have 'workflow_dispatch' trigger"})
	before := unprocessable.wantOpen(fixwork.OpenNeedsYou, "magnum's start of ci.yml failed (GitHub answered HTTP 422)")
	for _, c := range []struct{ as, identity, words string }{
		{"", "talkable-app", "talkable-app cannot start workflows, an App needs Actions: write"},
		{"zhuravel", "zhuravel", "zhuravel cannot start workflows, a gh login needs push access and the repo scope"},
	} {
		t.Run(c.identity, func(t *testing.T) {
			r := failed(t, c.as, &github.APIError{Op: "dispatch", Status: 403, Message: "Resource not accessible by integration"})
			fix := "; set [[repo]] ci_dispatch_as to an identity that can"
			v := r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum's start of ci.yml failed (GitHub answered HTTP 403: "+
				c.words+fix+"); run it on the PR's branch")
			if !slices.Equal(v.Needs, before.Needs) || v.Head != before.Head {
				t.Errorf("verdict = %+v, want it as after the 422's %+v", v, before)
			}
			evs := r.events(0, "fix.open_ci_dispatch_failed")
			if len(evs) != 1 || !strings.Contains(evs[0].Text, c.words+fix) || strings.Contains(evs[0].Text, "Resource not accessible") ||
				!strings.Contains(evs[0].Text, "as "+c.identity) {
				t.Fatalf("fix.open_ci_dispatch_failed = %+v", evs)
			}
		})
	}
	t.Run("a rate limit", func(t *testing.T) {
		r := failed(t, "zhuravel", &github.APIError{Op: "dispatch", Status: 403, Message: "API rate limit exceeded for installation"})
		v := r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum's start of ci.yml failed (GitHub answered HTTP 403); run it on the PR's branch")
		evs := r.events(0, "fix.open_ci_dispatch_failed")
		if len(evs) != 1 || strings.Contains(evs[0].Text, "cannot start workflows") || strings.Contains(v.Why, "cannot start workflows") {
			t.Errorf("fix.open_ci_dispatch_failed = %+v; verdict %q: a rate limit says the identity cannot start workflows", evs, v.Why)
		}
	})
}

// Nothing starts with [factory] fix off (the T4d index's rule): the look
// still decides that it would start the CI workflow, and says so, but
// starts nothing and makes no Actions call; with the key on it starts it.
func TestTheLookStartsNoCIWorkflowWithTheKeyOff(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum starts ci.yml")
	if calls := r.dispatches(); len(calls) != 0 {
		t.Fatalf("dispatched %q with the key off", calls)
	}
	if s := r.started(); s != (fixwork.CIStart{}) {
		t.Fatalf("the start's record = %+v with the key off, want none", s)
	}
	r.cfg.Factory.Fix = config.FactoryFixOn
	r.touch(shopPR)
	r.tick()
	if calls := r.dispatches(); len(calls) != 1 {
		t.Fatalf("dispatches = %q with the key on, want one", calls)
	}
}

// The look's Actions calls for a PR in a tick go over one batch of the
// identity's (PRCI.Actions, where a dedicated fixer App mints the batch's
// token), released by the end of the look's step: no token outlives the
// tick that minted it.
func TestTheLooksActionsBatchIsReleasedWithinItsTick(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.look()
	batches := len(r.ci.callsOf("actions:"))
	r.ci.mu.Lock()
	released := r.ci.released
	r.ci.mu.Unlock()
	if batches != 1 || released != 1 {
		t.Fatalf("after the look's start: %d batches, %d released; want one, released", batches, released)
	}
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}

// While the factory's start of the CI workflow waits for its run, the fix
// lane reads the runs a dispatch started at the head once a tick
// (ciAwaitRun; magnum's poll reads the head's checks, P3-7); with no run
// the look waits, settle_max after the start it needs you ("no run came"),
// and the reads end with the wait. A read GitHub refuses is said once
// (fix.ci_runs_error), and the wait ends as with no run. The factory's
// meaning of the engine's poll tests
// TestAStartWithNoRunReadsTheHeadsChecksOncePerPollUntilItsWaitEnds and
// TestARefusedReadOfTheDispatchedRunsIsSaidOnceAndTheWaitEndsAsWithNoRun.
func TestAStartWithNoRunReadsItsRunsOncePerTickUntilItsWaitEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
	}{{"no run", nil}, {"a refused read", &github.APIError{Op: "dispatched runs", Status: 403}}} {
		t.Run(c.name, func(t *testing.T) {
			r := ciDispatchedLook(t, "", "app/models/order.rb")
			r.ci.dispatchedErr = c.err
			r.tick() // the start
			r.setDispatched(github.WorkflowRun{ID: 9, Status: "completed", Conclusion: "cancelled", Workflow: "ci.yml", HeadSHA: headA,
				CreatedAt: r.clock.Now().Add(-2 * time.Hour)}) // an earlier run of the head: not the start's
			reads := len(r.ci.callsOf("dispatched_runs:"))
			for range 3 {
				r.clock.Add(time.Minute)
				r.tick()
			}
			if n := len(r.ci.callsOf("dispatched_runs:")) - reads; n != 3 {
				t.Fatalf("the runs read %d times in 3 ticks of the wait, want 3", n)
			}
			r.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: magnum started ci.yml at ")
			if s := r.started(); s.Run != nil {
				t.Errorf("the start's run = %+v, want none: the earlier run is not the start's", s.Run)
			}
			if evs := r.events(0, "fix.ci_runs_error"); (c.err != nil) != (len(evs) == 1) || len(evs) > 1 {
				t.Errorf("fix.ci_runs_error = %+v, want one for a refused read alone", evs)
			}
			r.clock.Add(20 * time.Minute)
			r.touch(shopPR)
			r.tick()
			v := r.wantOpen(fixwork.OpenNeedsYou, "required check Completion did not run at aaaaaaa: magnum started ci.yml at ")
			if !strings.HasSuffix(v.Why, " and no run came; run it on the PR's branch") {
				t.Errorf("why = %q, want no run came", v.Why)
			}
			reads = len(r.ci.callsOf("dispatched_runs:"))
			for range 3 {
				r.clock.Add(time.Minute)
				r.tick()
			}
			if n := len(r.ci.callsOf("dispatched_runs:")) - reads; n != 0 {
				t.Errorf("the runs read %d times in 3 ticks after the wait, want none", n)
			}
			if n := len(r.dispatches()); n != 1 {
				t.Fatalf("dispatches = %d, want 1", n)
			}
		})
	}
}

// The look's batch is had at its first Actions call, never before: a look
// of a head whose start is recorded and whose runs were read makes no
// Actions call, so it mints nothing.
func TestALookOfAStartedHeadMakesNoActionsCall(t *testing.T) {
	r := ciDispatchedLook(t, "", "app/models/order.rb")
	r.look()
	before := len(r.ci.callsOf("actions:"))
	r.touch(shopPR)
	r.look()
	if n := len(r.ci.callsOf("actions:")) - before; n != 0 {
		t.Errorf("%d Actions batches in a look of a head whose start is recorded, want none", n)
	}
	if n := len(r.dispatches()); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
}
