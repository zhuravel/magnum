package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// The ports of the engine's CI fix by hand (fix_ci_test and the request's
// tests of ci_fix_look_test, DECISIONS "The factory's CI fix by request"):
// `magnum fix --ci` on a PR the factory fixes, as ReqFixCI.

// ciRunID is the run of ci.yml at the shop PR's head whose Completion failed.
const ciRunID = 500

// ciBaseTip is the shop PR's base tip.
var ciBaseTip = strings.Repeat("c", 40)

// FixCI is magnum's CI of ref as the fake has it (ci), else none; ciErr
// fails every read.
func (f *fakeMagnumFixes) FixCI(_ context.Context, ref PRRef, _ []string) (FixCIPR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ciErr != nil {
		return FixCIPR{}, f.ciErr
	}
	return f.ci[ref], nil
}

// setCI edits magnum's CI of the shop PR.
func (f *fakeMagnumFixes) setCI(edit func(ci *FixCIPR)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ci := f.ci[shopPR]
	edit(&ci)
	f.ci[shopPR] = ci
}

// fakeCI is the CI the fix lane reads on GitHub (PRCI): the base's commits
// with their checks, the head's runs, each run's jobs and each job's log,
// every call in calls ("base:<sha>", "actions:<identity>", "head_runs",
// "run_jobs:<run>", "job_log:<job>") and each batch's release counted;
// onRecent, when set, runs at each read of a workflow's recent runs, before
// it answers.
type fakeCI struct {
	mu          sync.Mutex
	base        []github.CommitWithChecks
	baseErr     error
	runs        []github.WorkflowRun
	jobs        map[int64][]github.WorkflowJob
	logs        map[int64]string
	recent      []github.WorkflowRun
	dispatched  []github.WorkflowRun
	dispatchErr error
	// dispatchedErr fails the reads of the runs a dispatch started.
	dispatchedErr error
	// headRuns, when set, are the runs at each head (in place of runs, for
	// every head); headRunsErr fails their reads; rerunErr fails a re-run,
	// and onRerun runs at each, before it answers.
	headRuns    map[string][]github.WorkflowRun
	headRunsErr error
	rerunErr    error
	onRerun     func()
	calls       []string
	released    int
	onRecent    func()
	// actionsErr fails every batch; recentErr fails the reads of a
	// workflow's recent runs; logErrs fail the reads of those jobs' logs.
	actionsErr error
	recentErr  error
	logErrs    map[int64]error
}

func (f *fakeCI) BaseChecks(_ context.Context, name, _, _, sha string) ([]github.CommitWithChecks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "base:"+sha+" as "+name)
	return slices.Clone(f.base), f.baseErr
}

func (f *fakeCI) Actions(_ context.Context, name string) (CIActionsClient, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "actions:"+name)
	if f.actionsErr != nil {
		return nil, func() {}, f.actionsErr
	}
	return f, func() { f.mu.Lock(); f.released++; f.mu.Unlock() }, nil
}

func (f *fakeCI) HeadRuns(_ context.Context, _, _, sha string) ([]github.WorkflowRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "head_runs")
	if f.headRunsErr != nil {
		return nil, f.headRunsErr
	}
	if f.headRuns != nil {
		return slices.Clone(f.headRuns[sha]), nil
	}
	return slices.Clone(f.runs), nil
}

func (f *fakeCI) RerunRun(_ context.Context, owner, repo string, id int64) error {
	f.mu.Lock()
	on := f.onRerun
	f.mu.Unlock()
	if on != nil {
		on()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("rerun:%s/%s#%d", owner, repo, id))
	return f.rerunErr
}

func (f *fakeCI) RunJobs(_ context.Context, _, _ string, id int64) ([]github.WorkflowJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("run_jobs:%d", id))
	return f.jobs[id], nil
}

func (f *fakeCI) JobLogTail(_ context.Context, _, _ string, id int64, _ int) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("job_log:%d", id))
	return f.logs[id], false, f.logErrs[id]
}

func (f *fakeCI) RecentRuns(_ context.Context, _, _, workflow string) ([]github.WorkflowRun, error) {
	f.mu.Lock()
	on := f.onRecent
	f.mu.Unlock()
	if on != nil {
		on()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "recent_runs:"+workflow)
	if f.recentErr != nil {
		return nil, f.recentErr
	}
	return slices.Clone(f.recent), nil
}

func (f *fakeCI) DispatchedRuns(_ context.Context, _, _, workflow, sha string) ([]github.WorkflowRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "dispatched_runs:"+workflow+"@"+sha[:7])
	if f.dispatchedErr != nil {
		return nil, f.dispatchedErr
	}
	return slices.Clone(f.dispatched), nil
}

func (f *fakeCI) DispatchWorkflow(_ context.Context, owner, repo, workflow, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "dispatch:"+owner+"/"+repo+":"+workflow+"@"+ref)
	return f.dispatchErr
}

// callsOf are the calls of f that start with prefix.
func (f *fakeCI) callsOf(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// failedRun is run ciRunID of ci.yml at head, its attempt ended failure.
func failedRun(head string, attempt int) github.WorkflowRun {
	return github.WorkflowRun{ID: ciRunID, Status: "completed", Conclusion: "failure", Attempt: attempt, Workflow: "ci.yml", Event: "pull_request",
		HeadSHA: head, URL: fmt.Sprintf("https://github.com/example/shop/actions/runs/%d", ciRunID), CreatedAt: t0}
}

// ciRig is a settle rig whose shop PR the factory fixes (handed over and
// imported), which magnum reviewed clean at headA, where its required check
// Completion of ci.yml failed (run ciRunID, whose job rspec failed in its
// step Run tests), and which the base's tip passed.
type ciRig struct {
	*settleRig
	ci *fakeCI
}

func newCIRig(t *testing.T, edit ...func(d *Deps)) *ciRig {
	t.Helper()
	ci := &fakeCI{base: []github.CommitWithChecks{{SHA: ciBaseTip, Checks: []github.Check{{Name: "Completion", State: github.CheckPassed,
		Workflow: "CI", WorkflowFile: "ci.yml", At: t0.Add(-time.Hour)}}}},
		runs: []github.WorkflowRun{failedRun(headA, 1)},
		jobs: map[int64][]github.WorkflowJob{ciRunID: {{ID: 101, Name: "rspec", Status: "completed", Conclusion: "failure",
			Steps: []github.JobStep{{Number: 4, Name: "Run tests", Status: "completed", Conclusion: "failure", StartedAt: t0.Add(-50 * time.Minute),
				CompletedAt: t0.Add(-40 * time.Minute)}}}}},
		logs: map[int64]string{101: t0.Add(-45*time.Minute).UTC().Format("2006-01-02T15:04:05.0000000Z") + " Failure: expected 1, got 2\n"}}
	r := &ciRig{settleRig: newSettleRig(t, append([]func(d *Deps){func(d *Deps) { d.CI = ci }}, edit...)...), ci: ci}
	clean := store.ReviewSummary{RunID: "r-review", SHA: headA, URL: "https://github.com/example/shop/pull/7#pullrequestreview-1", Event: "APPROVE",
		At: t0.Add(-2 * time.Hour)}
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review = clean })
	r.fixes.setCI(func(c *FixCIPR) {
		*c = FixCIPR{Found: true, Repo: store.Repo{Owner: "example", Name: "shop", DefaultBranch: "master"},
			PR: store.PR{Number: 7, URL: "https://github.com/example/shop/pull/7", HeadSHA: headA, BaseRef: new("master"), BaseSHA: new(ciBaseTip),
				GHState: store.GHOpen, ReviewedSHA: new(headA), CIState: new("FAILURE"), CI: &store.CIStatus{SHA: headA, State: "FAILURE", Complete: true,
					ByWorkflowFile: true, Checks: []store.CheckResult{{Name: "Completion", State: store.CheckFailed, Workflow: "CI", WorkflowFile: "ci.yml",
						At: t0.Add(-40 * time.Minute)}}}},
			Required: store.RequiredChecks{Checks: []string{"Completion"}, Source: store.RequiredFromConfig},
			Files:    store.PRFiles{HeadSHA: headA, Paths: []string{"app/models/offer.rb"}}, Listed: true, HasReview: true, Review: clean}
	})
	r.fixes.handOver(shopPR)
	r.tick() // the import of the handover
	return r
}

// shopWork is the shop PR's fix work.
func (r *ciRig) shopWork() registry.PRWork {
	r.t.Helper()
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// askCI asks a CI fix of the shop PR (dry: its plan; asked: bound to it).
func (r *ciRig) askCI(dry bool, asked *FixAsked) registry.Request {
	r.t.Helper()
	return r.ask(ReqFixCI, FixCIPayload{PRRef: shopPR, DryRun: dry, Asked: asked})
}

// wantCIFixRefused asks a CI fix of the shop PR, wants it refused with
// words, and nothing started or recorded.
func (r *ciRig) wantCIFixRefused(words string) {
	r.t.Helper()
	q := r.askCI(false, nil)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, words) {
		r.t.Fatalf("magnum fix --ci: %s %q, want it refused with %q", q.State, q.Result, words)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		r.t.Fatalf("%d fixer starts after a refused CI fix", n)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle || slices.ContainsFunc(w.CIFix.Starts, func(s fixwork.CIFixStart) bool { return s.Outcome == "" }) {
		r.t.Fatalf("after a refused CI fix: %s, record %+v", w.Phase, w.CIFix.Starts)
	}
}

// `magnum fix --ci` on a PR the factory fixes refuses with reasons: a PR
// magnum fixes (no owner row: a coworker's PR is never handed over), a head
// where no required check failed, a failure red on the base, the cap of 3
// CI fixes, a head whose review leaves work, which f fixes first, and the
// request's own refusals: a head magnum has not reviewed, a drain and a
// GitHub budget below the floor (ask again after).
func TestMagnumFixCIRefusesOthersPRsNothingFailedRedBaseAndTheCap(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(r *ciRig)
	}{
		{"a PR magnum fixes", "magnum fixes example/shop#7: hand it over first", func(r *ciRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.owners, shopPR)
			r.fixes.mu.Unlock()
		}},
		{"nothing failed", "nothing to fix: no required check failed at aaaaaaa", func(r *ciRig) {
			r.fixes.setCI(func(c *FixCIPR) {
				c.PR.CIState = new("SUCCESS")
				c.PR.CI.Checks[0].State = store.CheckPassed
			})
		}},
		{"red on the base", "magnum fixes only a check that passes on the base", func(r *ciRig) {
			r.ci.base[0].Checks[0].State = github.CheckFailed
		}},
		{"the cap", "after 3 CI fixes: the CI is yours", func(r *ciRig) {
			w := r.shopWork()
			rec := fixwork.CIFixRecord{}
			for _, h := range []string{"1111111", "2222222", "3333333"} {
				rec.Starts = append(rec.Starts, fixwork.CIFixStart{Head: strings.Repeat(h[:1], 40), Entries: []string{"Completion"}, At: t0,
					Outcome: fixwork.CIOutcomePushed})
			}
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIFix(rec) }); err != nil {
				t.Fatal(err)
			}
		}},
		{"a review that leaves work", "magnum's review of aaaaaaa leaves work: f fixes it first, then the CI after its push", func(r *ciRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.Review.Counts = [4]int{0, 0, 1, 0} })
		}},
		// The request's own refusals (P3-2 of T4b's review): a head magnum
		// has not reviewed, a drain and a GitHub budget below the floor,
		// which a CI fix is never held for.
		{"a head magnum has not reviewed", "magnum has not reviewed aaaaaaa yet: its review comes first", func(r *ciRig) {
			r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headB) })
		}},
		{"a drain", "the factory daemon drains for a restart: ask again after it (a CI fix is never held)", func(r *ciRig) {
			r.e.draining.Store(true)
		}},
		{"below the floor", "(magnum's poll reads it so); ask again once it recovers: a CI fix is never held", func(r *ciRig) {
			r.lowBudget(300, r.clock.Now().Add(30*time.Minute))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIRig(t)
			tc.edit(r)
			r.wantCIFixRefused(tc.want)
		})
	}
}

// A CI fix and a fix of magnum's review never share the PR's one place in
// line (P3-2 of T4b's review): `magnum fix --ci` refuses while a fix is
// queued (its push runs CI again), and `magnum fix` refuses while a CI fix
// is queued (its push gets magnum's re-review, whose findings its loop
// fixes); the queued one keeps its place, unchanged.
func TestACIFixAndAFixRefuseEachOtherWhileOneIsQueued(t *testing.T) {
	t.Run("a fix queued", func(t *testing.T) {
		r := newCIRig(t)
		w := r.queueFix(shopPR, headA)
		q := r.askCI(false, nil)
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "a fix of example/shop#7 is queued: its push runs CI again; ask after it") {
			t.Fatalf("magnum fix --ci over a queued fix: %s %q", q.State, q.Result)
		}
		if got := r.work(w.ID); got.Phase != registry.PRWorkQueued || len(got.CIFix.Starts) != 0 {
			t.Fatalf("the queued fix after the refusal: %s, CI record %+v; want it queued, no CI fix", got.Phase, got.CIFix.Starts)
		}
	})
	t.Run("a CI fix queued", func(t *testing.T) {
		r := newCIRig(t)
		if q := r.askCI(false, nil); q.State != registry.RequestDone {
			t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
		}
		r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Review.Counts, pr.Review.Event = [4]int{0, 1, 0, 0}, "REQUEST_CHANGES" }) // work to fix
		q := r.ask(ReqFix, FixPayload{PRRef: shopPR})
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "a CI fix of example/shop#7 is queued: its push gets magnum's re-review") {
			t.Fatalf("magnum fix over a queued CI fix: %s %q", q.State, q.Result)
		}
		if s, ok := queuedCIFix(r.shopWork()); !ok || s.Head != headA {
			t.Fatalf("the queued CI fix after the refusal: %+v, %v; want it in line at %s", s, ok, headA)
		}
	})
}

// `magnum fix --ci --dry-run` answers the plan its y/N asks about and
// starts nothing: it reads the base and the failed jobs once, as a start
// would, and keeps the reads in the PR work's record for the start, which
// reads neither again; the y bound to the plan starts the CI fix, and a y
// asked about another head is refused.
func TestMagnumFixCIDryRunAnswersThePlan(t *testing.T) {
	r := newCIRig(t)
	q := r.askCI(true, nil)
	plan, ok := ParseFixPlan(q.Result)
	if q.State != registry.RequestDone || !ok {
		t.Fatalf("the dry run: %s %q", q.State, q.Result)
	}
	if plan.Kind != ReqFixCI || plan.Asked.Head != headA || !slices.Equal(plan.Asked.Entries, []string{"Completion"}) || plan.Asked.Count != 1 {
		t.Fatalf("the plan asks about %+v", plan.Asked)
	}
	if !strings.HasPrefix(plan.Text, "dry run: would fix the failed CI of example/shop#7: ") ||
		!strings.Contains(plan.Text, "fixes required check Completion at aaaaaaa (1 failed job) in a checkout it claims as fixer-app[bot], CI fix 1 of 3") {
		t.Fatalf("the plan's words %q", plan.Text)
	}
	w := r.shopWork()
	if w.Phase != registry.PRWorkIdle || len(w.CIFix.Starts) != 0 || w.CIFix.Base.Head != headA || w.CIFix.Read.Head != headA || w.CIFix.Read.Jobs != 1 {
		t.Fatalf("after the dry run: %s, record %+v", w.Phase, w.CIFix)
	}
	if b, err := os.ReadFile(w.CIFix.Read.File); err != nil || !strings.Contains(string(b), "expected 1, got 2") {
		t.Fatalf("the CI reader's file %s: %q, %v", w.CIFix.Read.File, b, err)
	}
	if evs := r.eventsWith("fix.ci_read", "the failed CI at aaaaaaa: 1 job, 1 failed step"); len(evs) != 1 {
		t.Fatalf("fix.ci_read %+v", r.events(0, "fix.ci_read"))
	}
	if base := r.ci.callsOf("base:"); !slices.Equal(base, []string{"base:" + ciBaseTip + " as talkable-app"}) {
		t.Fatalf("the base's reads %v, want the tip's as the poll identity", base)
	}

	moved := plan.Asked
	moved.Head = headB
	if q := r.askCI(false, &moved); q.State != registry.RequestFailed || !strings.Contains(q.Result, "its head moved from bbbbbbb to aaaaaaa") {
		t.Fatalf("a y asked about another head: %s %q", q.State, q.Result)
	}
	q = r.askCI(false, &plan.Asked)
	if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "fixing the failed CI of example/shop#7: ") || !strings.Contains(q.Result, "CI fix 1 of 3") {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	if jobs := r.ci.callsOf("run_jobs:"); len(jobs) != 1 {
		t.Fatalf("the jobs read %d times, want the dry run's one read", len(jobs))
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkQueued || len(w.CIFix.Starts) != 1 || w.CIFix.Starts[0].Head != headA || w.CIFix.Starts[0].Outcome != "" {
		t.Fatalf("after the y: %s, record %+v", w.Phase, w.CIFix.Starts)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts, want the CI fix's", n)
	}
}

// A CI fix's fixer works in the fix prompt's CI-only mode from the CI
// reader's file beside its report, and a fixer App pushes with `magnum push
// --ci`, which refuses a change to CI config (N1 of the brief check of
// T4b: the engine hands the CI fixer agents.PushLineCI); no other
// reviewer's item is handed to it. A plain fix's push line has no --ci.
func TestACIFixStartsInCIOnlyModeWithItsPushLine(t *testing.T) {
	r := newCIRig(t)
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	r.fixTick()
	starts := r.rt.fixerStarts()
	if len(starts) != 1 {
		t.Fatalf("%d fixer starts", len(starts))
	}
	s := starts[0]
	if !s.Input.CIOnly || s.CI != fixwork.CIFailuresFile || s.External != "" || !strings.HasSuffix(s.Input.PushCommand, " --ci") {
		t.Fatalf("the CI fix's start: CI-only %v, CI file %q, external %q, push %q", s.Input.CIOnly, s.CI, s.External, s.Input.PushCommand)
	}
	w, run := r.turnOf(r.shopWork().ID)
	if b, err := os.ReadFile(filepath.Join(filepath.Dir(r.reportOf(run)), fixwork.CIFailuresFile)); err != nil || !strings.Contains(string(b), "expected 1, got 2") {
		t.Fatalf("the CI file beside the report: %q, %v", b, err)
	}
	if evs := r.eventsWith("fix.start", "fixes the failed CI of Completion"); len(evs) != 1 {
		t.Fatalf("fix.start %+v", r.events(0, "fix.start"))
	}
	if l := r.loop(w.ID); l.CIHead != headA || !slices.Equal(l.CIChecks, []string{"Completion"}) {
		t.Fatalf("the loop's record %+v, want it a CI fix at %s", l, headA)
	}

	p := newSettleRig(t)
	p.fixerAtWork(p.fixes, shopPR)
	plain := p.rt.fixerStarts()
	if len(plain) != 1 || plain[0].Input.CIOnly || plain[0].CI != "" || plain[0].Input.PushCommand == "" ||
		strings.Contains(plain[0].Input.PushCommand, "--ci") {
		t.Fatalf("a plain fix's start: %+v", plain)
	}
}

// The CI fix's inputs (P3-3 of T4b's review). A CI fixer whose file of the
// failed CI, all it would fix, cannot be copied beside its report gets no
// turn: the loop ends before it, saying so, and the CI fix does not count.
func TestACIFixWhoseFileCannotBeCopiedBesideTheReportGetsNoTurn(t *testing.T) {
	r := newCIRig(t)
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	if err := os.Remove(r.shopWork().CIFix.Read.File); err != nil { // the PR work's folder lost it
		t.Fatal(err)
	}
	r.fixTick()
	if turns := r.rt.fixerTurns(); len(turns) != 0 {
		t.Fatalf("%d fixer turns went out with no CI file beside the report", len(turns))
	}
	const why = "the file of the failed CI, all the fixer would fix, could not be written beside the report"
	if evs := r.eventsWith("fix.failed", why); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want one that says %q", r.events(0, "fix.failed"), why)
	}
	if w := r.shopWork(); w.Phase != registry.PRWorkIdle || w.CIFix.Starts[0].Outcome != fixwork.CIOutcomeUnstarted || w.CIFix.Count() != 0 {
		t.Fatalf("after the start that failed: %s, record %+v; want idle, the CI fix unstarted", w.Phase, w.CIFix.Starts)
	}
}

// A CI fix's next cycles leave alone what waits for you as the ledger's
// last read sorts it (fixwork.Ledger.LastReadWaits, of the ledger T4a.1
// imported; P3-3 of T4b's review): another reviewer's thread the fixer
// replied in twice waits for you, so the CI loop's record keeps it among
// its Waits and cycle 2's external file marks it waiting.
func TestACIFixsNextCycleLeavesAloneWhatTheLedgerLeftToYou(t *testing.T) {
	r := newCIRig(t)
	const id = 4322458400
	r.threads.set(7, thread(id, "app/b.rb", 9, t0.Add(-3*time.Hour), []string{"rev-ann"}, "Rename this"))
	key := fixwork.ThreadKey(id, id)
	w := r.shopWork()
	l := w.Ledger
	l.Read.Others = []fixwork.Item{{Key: key, Class: fixwork.ClassPerson, Kind: fixwork.ItemThread, URL: fmt.Sprintf("%s#discussion_r%d", shopPage, id),
		FixerReplies: 2, By: "rev-ann"}}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		t.Fatal(err)
	}
	w, run := r.ciAtWork()
	if waits := r.loop(w.ID).Waits; !slices.Contains(waits, key) {
		t.Fatalf("the CI loop's waits %v, want the thread the ledger left to you", waits)
	}
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if cur, _ := r.turnOf(w.ID); cur.Cycle != 2 {
		t.Fatalf("the loop runs cycle %d, want 2", cur.Cycle)
	}
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || x.Threads[0].CommentID != id || !x.Threads[0].Waits {
		t.Fatalf("cycle 2's file %+v, want rev-ann's thread waiting for you", x.Threads)
	}
}

// The failed jobs and their logs are read as [[repo]] ci_dispatch_as, the
// identity the repository's Actions take, never the poll identity, which
// reads the base's CI (P3-3 of T4b's review).
func TestACIFixReadsTheFailedJobsAsCIDispatchAs(t *testing.T) {
	r := newCIRig(t)
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatchAs: "zhuravel"})
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	if calls := r.ci.callsOf("actions:"); !slices.Equal(calls, []string{"actions:zhuravel"}) {
		t.Fatalf("the Actions batches %v, want one as ci_dispatch_as", calls)
	}
	if base := r.ci.callsOf("base:"); !slices.Equal(base, []string{"base:" + ciBaseTip + " as talkable-app"}) {
		t.Fatalf("the base's reads %v, want the tip's as the poll identity", base)
	}
	if evs := r.eventsWith("fix.ci_read", "read as zhuravel"); len(evs) != 1 {
		t.Fatalf("fix.ci_read %+v, want the read named as ci_dispatch_as's", r.events(0, "fix.ci_read"))
	}
}

// fakeMinter is an App identity that mints a token of the daemon's own for
// a batch of Actions calls (identity.App's ActionsEnv), counting its mints
// and the releases that revoke them.
type fakeMinter struct{ mints, revokes int }

func (*fakeMinter) Name() string  { return "fixer-app" }
func (*fakeMinter) Login() string { return "fixer-app[bot]" }
func (*fakeMinter) Kind() string  { return "app" }
func (*fakeMinter) Env(context.Context) (map[string]string, error) {
	return map[string]string{"GH_CONFIG_DIR": "/fixer-app"}, nil
}
func (*fakeMinter) Check(context.Context) (identity.Report, error) {
	return identity.Report{Pass: true}, nil
}
func (m *fakeMinter) ActionsEnv(context.Context) (map[string]string, func(), error) {
	m.mints++
	return map[string]string{"GH_TOKEN": "minted-for-the-batch"}, func() { m.revokes++ }, nil
}

// The Actions batch of an App the daemon mints a token for (config's
// DaemonMintsActions) runs over that token, laid over the App's own client,
// and its release revokes it; another identity's batch is its own client,
// minting nothing; and an App that should mint but whose source cannot
// gets no client (P3-3 of T4b's review: CIClients, the engine's ci_actions
// rule).
func TestTheActionsBatchOfAMintingAppRunsOverATokenItsReleaseRevokes(t *testing.T) {
	ctx := context.Background()
	m := &fakeMinter{}
	clients := map[string]*github.Client{"fixer-app": {Run: &execx.Fake{}, Env: map[string]string{"GH_CONFIG_DIR": "/fixer-app"}},
		"talkable-app": {Run: &execx.Fake{}, Env: map[string]string{"GH_CONFIG_DIR": "/talkable-app"}}}
	client := func(name string) (*github.Client, error) { return clients[name], nil }
	mints := func(name string) bool { return name == "fixer-app" }
	c := NewCIClients(client, func(name string) (identity.Source, bool) { return m, name == "fixer-app" }, mints, nil)
	gh, release, err := c.Actions(ctx, "fixer-app")
	got, ok := gh.(*github.Client)
	if err != nil || !ok || got == clients["fixer-app"] || got.Env["GH_TOKEN"] != "minted-for-the-batch" || got.Env["GH_CONFIG_DIR"] != "/fixer-app" ||
		m.mints != 1 {
		t.Fatalf("the minting App's batch: %+v, %v (%d mints); want its client over the minted token", gh, err, m.mints)
	}
	if clients["fixer-app"].Env["GH_TOKEN"] != "" {
		t.Fatalf("the App's own client took the batch's token: %v", clients["fixer-app"].Env)
	}
	release()
	if m.revokes != 1 {
		t.Fatalf("%d revokes after the batch's release, want 1", m.revokes)
	}
	plain, release, err := c.Actions(ctx, "talkable-app")
	if err != nil || plain != CIActionsClient(clients["talkable-app"]) || m.mints != 1 {
		t.Fatalf("another identity's batch: %+v, %v (%d mints); want its own client, nothing minted", plain, err, m.mints)
	}
	release()
	none := NewCIClients(client, func(string) (identity.Source, bool) { return nil, false }, mints, nil)
	if _, _, err := none.Actions(ctx, "fixer-app"); err == nil ||
		!strings.Contains(err.Error(), "no GitHub client of fixer-app over a token of its own") {
		t.Fatalf("a minting App with no minter: %v, want it refused", err)
	}
}

// ciDispatched makes the shop PR's required check Completion one that did
// not run at its head, whose run of ci.yml magnum started there (the
// imported ci_dispatch record) ended failure: [[repo]] ci_dispatch is
// set, so the [[repo]] list holds the missing check.
func (r *ciRig) ciDispatched() {
	r.t.Helper()
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", CIDispatch: "ci.yml", RequiredChecks: []string{"Completion"}})
	r.fixes.setCI(func(c *FixCIPR) {
		c.PR.CIState = new("SUCCESS")
		c.PR.CI.State = "SUCCESS"
		c.PR.CI.Checks = []store.CheckResult{{Name: "Pronto", State: store.CheckPassed, Workflow: "pronto", WorkflowFile: "pronto.yml", At: t0}}
	})
	run := failedRun(headA, 1)
	run.Event = "workflow_dispatch"
	r.ci.runs = []github.WorkflowRun{run}
	w := r.shopWork()
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.CIDispatch(fixwork.CIStart{Head: headA, Workflow: "ci.yml", At: t0.Add(-time.Hour),
			Run: &fixwork.CIRun{ID: ciRunID, Status: "completed", Conclusion: "failure"}})
	}); err != nil {
		r.t.Fatal(err)
	}
}

// `magnum fix --ci` reads magnum's run that ended failure as the look does:
// a failed check it fixes, not one that did not run.
func TestMagnumFixCIFixesARunMagnumStartedThatEndedFailure(t *testing.T) {
	r := newCIRig(t)
	r.ciDispatched()
	q := r.askCI(false, nil)
	if q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "fixing the failed CI of example/shop#7: ") {
		t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	if jobs := r.ci.callsOf("run_jobs:"); !slices.Equal(jobs, []string{fmt.Sprintf("run_jobs:%d", ciRunID)}) {
		t.Fatalf("the jobs reads %v, want magnum's run's", jobs)
	}
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts, want the CI fix's", n)
	}
}

// `magnum fix --ci` finds a re-run by hand of magnum's failed run as the
// look does: nothing failed to fix while it runs, and the start's record
// takes the run, which the look then waits for.
func TestMagnumFixCIRefusesARunOfMagnumsThatRanAgain(t *testing.T) {
	r := newCIRig(t)
	r.ciDispatched()
	attempt := failedRun(headA, 2)
	attempt.Event, attempt.Status, attempt.Conclusion = "workflow_dispatch", "in_progress", ""
	r.ci.runs = []github.WorkflowRun{attempt}
	r.wantCIFixRefused("ci.yml was run again at aaaaaaa after magnum's run of it failed: nothing failed to fix")
	if s := r.shopWork().CIDispatch; s.Moved.IsZero() || !s.Run.Running() {
		t.Errorf("the start's record %+v, want the re-run as its run", s)
	}
	if n := len(r.ci.callsOf("run_jobs:")); n != 0 {
		t.Errorf("%d jobs reads, want none", n)
	}
}

// No rollup shows magnum's run of the head, so a re-run of it by hand shows
// only in the head's runs: a read of its failed jobs that stands from an
// earlier ask is checked against them before the start it feeds (P3-6 of
// T4b's review: the port of the engine's ciRunMoved, which serves the
// request as the look), once a settle_quiet at most, and a newer attempt is
// read again. One that still runs takes the failure back (the y is
// refused, nothing failed to fix, and the start's record takes the run),
// and one that failed again gives the fixer its own logs. The look's row is
// the next subtest's.
func TestAReRunByHandOfMagnumsRunIsReadAgainBeforeTheStart(t *testing.T) {
	t.Run("by request", func(t *testing.T) {
		r := newCIRig(t)
		r.ciDispatched()
		plan := func() FixPlan {
			t.Helper()
			q := r.askCI(true, nil)
			p, ok := ParseFixPlan(q.Result)
			if q.State != registry.RequestDone || !ok {
				t.Fatalf("the dry run: %s %q", q.State, q.Result)
			}
			return p
		}
		plan()
		if runs, jobs := len(r.ci.callsOf("head_runs")), len(r.ci.callsOf("run_jobs:")); runs != 1 || jobs != 1 {
			t.Fatalf("the dry run read the head's runs %d times and the jobs %d times, want once each", runs, jobs)
		}
		r.clock.Add(time.Minute)
		p := plan()
		if n := len(r.ci.callsOf("head_runs")); n != 1 {
			t.Fatalf("the head's runs read %d times, want no more within settle_quiet", n)
		}
		attempt := failedRun(headA, 2)
		attempt.Event, attempt.Status, attempt.Conclusion = "workflow_dispatch", "in_progress", ""
		r.ci.mu.Lock()
		r.ci.runs = []github.WorkflowRun{attempt}
		r.ci.mu.Unlock()
		r.clock.Add(3 * time.Minute) // past settle_quiet since the read
		q := r.askCI(false, &p.Asked)
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "ci.yml was run again at aaaaaaa after magnum's run of it failed: nothing failed to fix") {
			t.Fatalf("the y while attempt 2 runs: %s %q", q.State, q.Result)
		}
		if s := r.shopWork().CIDispatch; s.Moved.IsZero() || !s.Run.Running() {
			t.Fatalf("the start's record %+v, want the re-run by hand as its run", s)
		}
		r.fixTick()
		if n := len(r.rt.fixerStarts()); n != 0 {
			t.Fatalf("%d fixer starts on attempt 1 while attempt 2 runs", n)
		}
		attempt.Status, attempt.Conclusion = "completed", "failure"
		r.ci.mu.Lock()
		r.ci.runs, r.ci.dispatched = []github.WorkflowRun{attempt}, []github.WorkflowRun{attempt}
		r.ci.mu.Unlock()
		r.clock.Add(time.Minute)
		r.fixTick() // the fix lane reads the run of magnum's start: attempt 2 ended failure
		p = plan()
		if q := r.askCI(false, &p.Asked); q.State != registry.RequestDone {
			t.Fatalf("the y on attempt 2: %s %q", q.State, q.Result)
		}
		r.fixTick()
		if n := len(r.rt.fixerStarts()); n != 1 {
			t.Fatalf("%d fixer starts, want the CI fix on attempt 2", n)
		}
		var file struct {
			Checks []struct {
				Attempt int `json:"attempt"`
			} `json:"checks"`
		}
		b, err := os.ReadFile(r.shopWork().CIFix.Read.File)
		if err == nil {
			err = json.Unmarshal(b, &file)
		}
		if err != nil || len(file.Checks) != 1 || file.Checks[0].Attempt != 2 {
			t.Fatalf("the fixer's file %+v (%v), want attempt 2's", file.Checks, err)
		}
	})
	t.Run("by the look", func(t *testing.T) {
		r, lk := heldCILook(t) // fix_open_ci_test.go: [factory] fix off, attempt 1's failed jobs read
		lk.lookAgain(time.Minute)
		if n := lk.reads("head_runs"); n != 1 {
			t.Fatalf("the head's runs read %d times, want no more within settle_quiet", n)
		}
		r.attempt2("in_progress", "")
		r.cfg.Factory.Fix = config.FactoryFixOn
		lk.lookAgain(3 * time.Minute) // past settle_quiet since the read
		lk.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: ci.yml was run again after magnum's run of it failed")
		r.e.waitBackground()
		r.tick()
		if n := len(r.rt.fixerStarts()); n != 0 {
			t.Fatalf("%d fixer starts on attempt 1 while attempt 2 runs", n)
		}
		r.attempt2("completed", "failure")
		lk.lookAgain(time.Minute) // the fix lane reads the run of magnum's start, and the look attempt 2's failed jobs
		r.e.waitBackground()
		r.tick()
		if n := len(r.rt.fixerStarts()); n != 1 {
			t.Fatalf("%d fixer starts, want the CI fix on attempt 2", n)
		}
		if rec := r.shopWork().CIFix.Read; len(rec.Runs) != 1 || rec.Runs[0].Attempt != 2 {
			t.Fatalf("the read %+v, want attempt 2's", rec)
		}
	})
}

// planCI asks the dry run of a CI fix of the shop PR and returns its plan.
func (r *ciRig) planCI() FixPlan {
	r.t.Helper()
	q := r.askCI(true, nil)
	p, ok := ParseFixPlan(q.Result)
	if q.State != registry.RequestDone || !ok {
		r.t.Fatalf("the dry run: %s %q", q.State, q.Result)
	}
	return p
}

// A CI fix you asked on attempt 1's read of a run magnum named (its start
// of ci_dispatch's workflow, which no rollup shows) never starts on that
// read once its check against the head's runs is due (P2-1 of T4d.4's
// review): someone re-ran the run by hand while the fix waited in line past
// settle_quiet. Its start, which reads the base on GitHub already, checks
// the head's runs (ciRunMoved, in a batch of its own), and a run that ran
// again since drops the fix, unstarted, with an alert: attempt 2 that
// passed, and attempt 2 that failed again (A1 of the fix round's brief
// check: the start never reads the failed jobs, and your y was bound to
// attempt 1's). Your next ask reads it: the failure is taken back, or the
// CI fix starts on attempt 2's file.
func TestAQueuedRequestCIFixDoesNotStartOnARunReRunByHandWhileItWaited(t *testing.T) {
	const dropped = "the queued CI fix is dropped: the run magnum named at aaaaaaa ran again since why it failed was read: " +
		"`magnum fix --ci example/shop#7` reads it again"
	for _, tc := range []struct{ name, conclusion string }{{"it passed", "success"}, {"it failed again", "failure"}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIRig(t)
			r.ciDispatched()
			p := r.planCI()
			if q := r.askCI(false, &p.Asked); q.State != registry.RequestDone {
				t.Fatalf("the y: %s %q", q.State, q.Result)
			}
			runs, jobs := len(r.ci.callsOf("head_runs")), len(r.ci.callsOf("run_jobs:"))
			r.attempt2("completed", tc.conclusion)
			r.clock.Add(10 * time.Minute) // the fix waited for a free loop past settle_quiet
			r.fixTick()
			if n, j := len(r.ci.callsOf("head_runs"))-runs, len(r.ci.callsOf("run_jobs:"))-jobs; n != 1 || j != 0 {
				t.Fatalf("the start read the head's runs %d times and the jobs %d times, want the runs once and no jobs", n, j)
			}
			r.ci.mu.Lock()
			released := r.ci.released
			r.ci.mu.Unlock()
			if asked := len(r.ci.callsOf("actions:")); released != asked {
				t.Errorf("%d Actions batches, %d released: the start's batch outlives it", asked, released)
			}
			r.wantDroppedUnstarted(dropped)
			if evs := r.eventsWith("alert", "fix dropped: "+dropped); len(evs) != 1 {
				t.Errorf("alerts %+v, want the drop of your fix said once", r.events(0, "alert"))
			}
			if tc.conclusion == "success" {
				q := r.askCI(true, nil)
				if q.State != registry.RequestFailed || !strings.Contains(q.Result, "ci.yml was run again at aaaaaaa after magnum's run of it failed: nothing failed to fix") {
					t.Fatalf("the next ask: %s %q", q.State, q.Result)
				}
				return
			}
			p = r.planCI()
			if q := r.askCI(false, &p.Asked); q.State != registry.RequestDone {
				t.Fatalf("the y on attempt 2: %s %q", q.State, q.Result)
			}
			r.fixTick()
			if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.CIOnly {
				t.Fatalf("fixer starts %+v, want the CI fix on attempt 2", starts)
			}
			if rec := r.shopWork().CIFix; len(rec.Read.Runs) != 1 || rec.Read.Runs[0].Attempt != 2 || ciFileAttempt(t, rec.Read.File) != 2 {
				t.Fatalf("the read %+v, want attempt 2's", rec.Read)
			}
		})
	}
}

// The guard above drops only a fix whose check is due: a CI fix you asked
// on a read of a run magnum named starts on that read while its check
// against the head's runs is not due yet (within settle_quiet of the read),
// and its start reads no runs.
func TestAQueuedRequestCIFixStartsOnItsReadBeforeItsRunsCheckIsDue(t *testing.T) {
	r := newCIRig(t)
	r.ciDispatched()
	p := r.planCI()
	if q := r.askCI(false, &p.Asked); q.State != registry.RequestDone {
		t.Fatalf("the y: %s %q", q.State, q.Result)
	}
	runs := len(r.ci.callsOf("head_runs"))
	r.clock.Add(2 * time.Minute) // within settle_quiet of the read
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.CIOnly {
		t.Fatalf("fixer starts %+v, want your CI fix on its read", starts)
	}
	if n := len(r.ci.callsOf("head_runs")) - runs; n != 0 {
		t.Errorf("the start read the head's runs %d times, want none", n)
	}
}

// A factory build with no CI client (Deps.CI nil) answers a CI fix's ask,
// its dry run too, that it reads no CI on GitHub, and does not panic (P3-2
// of T4d.4's review: ciBatch's guard, errNoCIClient). The PR's record holds
// the base's read of an earlier ask, whose failed jobs could not be read,
// so the ask goes on to read them.
func TestACIFixAskOfABuildWithNoCIClientSaysItReadsNoCI(t *testing.T) {
	r := newCIRig(t)
	r.ci.actionsErr = errors.New("connection reset by peer")
	if q := r.askCI(true, nil); q.State != registry.RequestFailed || !strings.Contains(q.Result, "reading the failed jobs failed") {
		t.Fatalf("the first dry run: %s %q", q.State, q.Result)
	}
	r.e.d.CI = nil
	r.clock.Add(r.cfg.Pipeline.SettleMax.Duration) // the failed read stands no longer
	q := r.askCI(true, nil)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "magnum cannot read why (this factory build reads no CI on GitHub)") {
		t.Fatalf("the dry run with no CI client: %s %q", q.State, q.Result)
	}
}

// The CI fix is recorded before its start, so the cap holds across a
// restart: the record names it at the head before its first cycle is
// queued; a start whose turn never went out does not count, and a CI fix
// asked again takes its place; three that counted refuse a fourth.
func TestTheCIFixRecordIsWrittenBeforeTheStart(t *testing.T) {
	r := newCIRig(t)
	r.reqs.onEnqueue = nil
	r.copies.mu.Lock()
	r.copies.fix.claimErr = errors.New("the copy is gone")
	r.copies.mu.Unlock()
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != "" || rec.Count() != 1 {
		t.Fatalf("the record before the start %+v, want the CI fix at the head", rec.Starts)
	}
	r.fixTick()
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeUnstarted || rec.Count() != 0 {
		t.Fatalf("the record after a claim that failed %+v, want it unstarted", rec.Starts)
	}
	r.copies.mu.Lock()
	r.copies.fix.claimErr = nil
	r.copies.mu.Unlock()
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci again: %s %q", q.State, q.Result)
	}
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != "" {
		t.Fatalf("the record %+v, want the new CI fix in the unstarted one's place", rec.Starts)
	}
	if runs := r.ci.callsOf("run_jobs:"); len(runs) != 1 {
		t.Errorf("the jobs read %d times, want the first ask's read standing", len(runs))
	}
}

// A CI fix whose claim lost its checkout does not count, and the next CI
// fix starts in its place.
func TestACIFixWhoseClaimLostItsSlotDoesNotCount(t *testing.T) {
	r := newCIRig(t)
	r.copies.mu.Lock()
	r.copies.fix.claimErr = errors.New("no free fix copy of example/shop")
	r.copies.mu.Unlock()
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeUnstarted || rec.Count() != 0 {
		t.Fatalf("the record %+v, want the start unstarted", rec.Starts)
	}
	r.copies.mu.Lock()
	r.copies.fix.claimErr = nil
	r.copies.mu.Unlock()
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		t.Fatalf("magnum fix --ci again: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if rec := r.shopWork().CIFix; len(r.rt.fixerStarts()) != 1 || len(rec.Starts) != 1 || rec.Count() != 1 {
		t.Errorf("record %+v, %d fixer starts; want the CI fix started in the unstarted one's place", rec.Starts, len(r.rt.fixerStarts()))
	}
}

// A queued CI fix that leaves the queue with no turn of its fixer is
// recorded unstarted at each such end, so it does not count toward the cap
// of 3 (P3-1 of T4b's review): dropped because the PR moved off the head it
// was asked at (J1), refused for good because magnum's review of the PR is
// gone, switched off by your opt-out, and stopped by you while it waited.
func TestACIFixThatLeavesTheQueueWithNoTurnDoesNotCount(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(r *ciRig)
	}{
		{"dropped: the PR moved off its head", func(r *ciRig) {
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB })
			r.fixTick()
		}},
		{"refused: magnum's review is gone", func(r *ciRig) {
			r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.HasReview = false })
			r.fixTick()
		}},
		{"your opt-out", func(r *ciRig) {
			if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				r.t.Fatalf("fix --off: %s %q", q.State, q.Result)
			}
		}},
		{"your stop", func(r *ciRig) {
			if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				r.t.Fatalf("the stop: %s %q", q.State, q.Result)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIRig(t)
			if q := r.askCI(false, nil); q.State != registry.RequestDone {
				t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
			}
			tc.end(r)
			w := r.shopWork()
			if n := len(r.rt.fixerStarts()); n != 0 || w.Phase != registry.PRWorkIdle {
				t.Fatalf("%d fixer starts, the work %s; want none, idle", n, w.Phase)
			}
			if rec := w.CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeUnstarted || rec.Count() != 0 {
				t.Fatalf("the record %+v (counts %d), want the CI fix unstarted, counting none", rec.Starts, rec.Count())
			}
		})
	}
}

// A queued CI fix starts only while its check still fails (F1 of T4b's
// review): it waits in line (fix_max_active, the factory's holds, its
// fixer's pause, the GitHub budget), where the failed job is often run
// again by hand and passes. Its start reads magnum's CI of the PR again,
// from magnum's registry, and decides by rule 11 as the ask did, without
// counting itself (M1 of the fix round's brief check): a check that passed
// meanwhile and another failed set drop it unstarted, with rule 11's words
// (the engine's movedSince words for the other set) in fix.dropped and an
// alert, the cap unspent; a check that still fails starts it, a PR's third
// CI fix too, and so does one asked again by hand after a cannot at the
// head (the engine's byHand). A read of magnum's registry that fails waits
// in line. The base's CI the start reads on GitHub when that read is due
// (P3-2 of the review of T4b's fix round), as the ask does: one call as the
// poll identity, after which the facts again leave the queued start out (a
// PR's third CI fix whose base moved starts, counting 3); a base that moved
// and is green starts it, one red at its new tip drops it in rule 11's
// words, a read that fails waits in line (fix.refused once) until the read
// is due again and works, and a budget below the floor waits in line with
// no read until it recovers. The failed jobs are never read at the start.
func TestAQueuedCIFixStartsOnlyWhileItsCheckStillFails(t *testing.T) {
	passed := func(r *ciRig) { // the failed job was run again by hand and passed; magnum's poll read it
		r.fixes.setCI(func(c *FixCIPR) {
			c.PR.CIState = new("SUCCESS")
			c.PR.CI.State = "SUCCESS"
			c.PR.CI.Checks[0].State = store.CheckPassed
		})
	}
	for _, tc := range []struct {
		name              string
		before, meanwhile func(r *ciRig)
		dropped           string // "": it starts
		starts, count     int    // the fixer's starts and the record's Count() after the tick
		reads             int    // the start's reads of the base's CI on GitHub
	}{
		{name: "the check passed meanwhile", meanwhile: passed,
			dropped: "the queued CI fix is dropped: nothing to fix: no required check failed at aaaaaaa"},
		{name: "another failed set", before: func(r *ciRig) {
			r.fixes.setCI(func(c *FixCIPR) {
				c.Required.Checks = []string{"Completion", "Lint"}
				c.PR.CI.Checks = append(c.PR.CI.Checks, store.CheckResult{Name: "Lint", State: store.CheckPassed, Workflow: "CI",
					WorkflowFile: "ci.yml", At: t0.Add(-40 * time.Minute)})
			})
		}, meanwhile: func(r *ciRig) {
			r.fixes.setCI(func(c *FixCIPR) {
				c.PR.CI.Checks[0].State = store.CheckPassed
				c.PR.CI.Checks[1].State = store.CheckFailed
			})
		}, dropped: "the queued CI fix is dropped: the failed required checks changed since the question: ask again"},
		// A read the start would need again, which it never makes (P3-2 of
		// T4b's review: the start of a CI fix whose read is not at the head).
		{name: "the failed jobs' read is gone", meanwhile: func(r *ciRig) {
			w := r.shopWork()
			rec := w.CIFix
			rec.Read = fixwork.CIFailRead{}
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIFix(rec) }); err != nil {
				t.Fatal(err)
			}
		}, dropped: "the queued CI fix is dropped: why the CI at aaaaaaa failed has not been read: `magnum fix --ci example/shop#7` reads it"},
		{name: "the base moved", meanwhile: baseMoved, starts: 1, count: 1, reads: 1},
		{name: "the base moved and is red at its new tip", meanwhile: func(r *ciRig) {
			baseMoved(r)
			r.ci.mu.Lock()
			r.ci.base = []github.CommitWithChecks{{SHA: movedTip, Checks: []github.Check{{Name: "Completion", State: github.CheckFailed,
				Workflow: "CI", WorkflowFile: "ci.yml", At: t0.Add(-10 * time.Minute)}}}}
			r.ci.mu.Unlock()
		}, dropped: "the queued CI fix is dropped: required check Completion failed at aaaaaaa, and on master at ddddddd too: magnum fixes only a check that " +
			"passes on the base", reads: 1},
		{name: "still failed", starts: 1, count: 1},
		{name: "the PR's third CI fix", before: thirdCIFix, starts: 1, count: 3},
		{name: "the PR's third CI fix whose base read is due", before: thirdCIFix, meanwhile: baseMoved, starts: 1, count: 3, reads: 1},
		{name: "asked again by hand after a cannot at the head", before: func(r *ciRig) {
			_, run := r.ciAtWork()
			r.report(run, nil, "101 ci: not fixed. flaky: rspec passes when run again")
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeCannot ||
				r.shopWork().Phase != registry.PRWorkIdle {
				t.Fatalf("the first CI fix: %+v, %s; want it cannot and ended", rec.Starts, r.shopWork().Phase)
			}
		}, starts: 2, count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIRig(t)
			if tc.before != nil {
				tc.before(r)
			}
			if q := r.askCI(false, nil); q.State != registry.RequestDone {
				t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
			}
			if w := r.shopWork(); w.Phase != registry.PRWorkQueued {
				t.Fatalf("after the ask: %s", w.Phase)
			}
			if tc.meanwhile != nil {
				tc.meanwhile(r)
			}
			calls, bases := len(r.ci.callsOf("")), len(r.ci.callsOf("base:"))
			r.fixTick()
			if n := len(r.ci.callsOf("base:")) - bases; n != tc.reads {
				t.Errorf("the start read the base's CI %d times, want %d: %v", n, tc.reads, r.ci.callsOf("")[calls:])
			}
			if n := len(r.ci.callsOf("")) - calls; n != tc.reads {
				t.Errorf("the start read GitHub beyond the base: %v", r.ci.callsOf("")[calls:])
			}
			w := r.shopWork()
			if n := len(r.rt.fixerStarts()); n != tc.starts {
				t.Fatalf("%d fixer starts, want %d", n, tc.starts)
			}
			if c := w.CIFix.Count(); c != tc.count {
				t.Errorf("the record counts %d CI fixes (%+v), want %d", c, w.CIFix.Starts, tc.count)
			}
			if tc.dropped == "" {
				if w.Phase != registry.PRWorkFixing {
					t.Errorf("the CI fix is %s, want it at work", w.Phase)
				}
				if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
					t.Errorf("fix.dropped %+v", evs)
				}
				return
			}
			last := w.CIFix.Starts[len(w.CIFix.Starts)-1]
			if w.Phase != registry.PRWorkIdle || w.LeaseHolder != "" || !w.WorkedAt.IsZero() || last.Outcome != fixwork.CIOutcomeUnstarted {
				t.Errorf("the dropped CI fix: %s, lease %q, worked %v, record %+v; want idle, unstarted", w.Phase, w.LeaseHolder, w.WorkedAt, last)
			}
			if evs := r.eventsWith("fix.dropped", tc.dropped); len(evs) != 1 {
				t.Errorf("fix.dropped %+v, want one that says %q", r.events(0, "fix.dropped"), tc.dropped)
			}
			if evs := r.eventsWith("alert", tc.dropped); len(evs) != 1 {
				t.Errorf("alerts %+v, want the drop said", r.events(0, "alert"))
			}
		})
	}
	t.Run("magnum's registry cannot be read", func(t *testing.T) {
		r := newCIRig(t)
		if q := r.askCI(false, nil); q.State != registry.RequestDone {
			t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
		}
		r.fixes.mu.Lock()
		r.fixes.ciErr = errors.New("database is locked")
		r.fixes.mu.Unlock()
		r.fixTick()
		r.fixTick()
		if w := r.shopWork(); w.Phase != registry.PRWorkQueued || len(r.rt.fixerStarts()) != 0 || w.CIFix.Starts[0].Outcome != "" {
			t.Fatalf("while magnum's CI cannot be read: %s, %d fixer starts, record %+v; want it queued", w.Phase, len(r.rt.fixerStarts()),
				w.CIFix.Starts)
		}
		if evs := r.eventsWith("fix.refused", "database is locked"); len(evs) != 1 {
			t.Fatalf("fix.refused %+v, want the read said once", r.events(0, "fix.refused"))
		}
		r.fixes.mu.Lock()
		r.fixes.ciErr = nil
		r.fixes.mu.Unlock()
		r.fixTick()
		if n := len(r.rt.fixerStarts()); n != 1 {
			t.Fatalf("%d fixer starts once the read works, want the CI fix's", n)
		}
	})
	t.Run("a base read that fails at the start", func(t *testing.T) {
		r := newCIRig(t)
		if q := r.askCI(false, nil); q.State != registry.RequestDone {
			t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
		}
		baseMoved(r)
		r.ci.mu.Lock()
		r.ci.baseErr = errors.New("HTTP 502")
		r.ci.mu.Unlock()
		bases := len(r.ci.callsOf("base:"))
		r.fixTick()
		r.fixTick()
		w := r.shopWork()
		if w.Phase != registry.PRWorkQueued || len(r.rt.fixerStarts()) != 0 || w.CIFix.Starts[0].Outcome != "" || w.LeaseHolder != "" {
			t.Fatalf("after a failed base read: %s, %d fixer starts, record %+v, lease %q; want it queued", w.Phase, len(r.rt.fixerStarts()),
				w.CIFix.Starts, w.LeaseHolder)
		}
		if n := len(r.ci.callsOf("base:")) - bases; n != 1 {
			t.Errorf("%d base reads before the read is due again, want 1", n)
		}
		if evs := r.eventsWith("fix.refused", "master's CI"); len(evs) != 1 {
			t.Fatalf("fix.refused %+v, want the failed read said once", r.events(0, "fix.refused"))
		}
		if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
			t.Fatalf("fix.dropped %+v: a failed read dropped the CI fix", evs)
		}
		r.ci.mu.Lock()
		r.ci.baseErr = nil
		r.ci.mu.Unlock()
		r.clock.Add(r.cfg.Pipeline.SettleMax.Duration)
		r.fixTick()
		if n := len(r.ci.callsOf("base:")) - bases; n != 2 {
			t.Errorf("%d base reads once it is due again, want 2", n)
		}
		if n, w := len(r.rt.fixerStarts()), r.shopWork(); n != 1 || w.CIFix.Count() != 1 {
			t.Fatalf("%d fixer starts, count %d once the read works, want the CI fix's", n, w.CIFix.Count())
		}
	})
	t.Run("below the floor", func(t *testing.T) {
		r := newCIRig(t)
		if q := r.askCI(false, nil); q.State != registry.RequestDone {
			t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
		}
		baseMoved(r)
		r.lowBudget(300, r.clock.Now().Add(20*time.Minute))
		calls := len(r.ci.callsOf(""))
		r.fixTick()
		if w := r.shopWork(); w.Phase != registry.PRWorkQueued || len(r.rt.fixerStarts()) != 0 || len(r.ci.callsOf("")) != calls {
			t.Fatalf("below the floor: %s, %d fixer starts, calls %v; want it queued, nothing read", w.Phase, len(r.rt.fixerStarts()),
				r.ci.callsOf("")[calls:])
		}
		r.clock.Add(21 * time.Minute)
		r.fixTick()
		if n := len(r.ci.callsOf("")) - calls; n != 1 {
			t.Errorf("the start read %v once the budget recovered, want the base alone", r.ci.callsOf("")[calls:])
		}
		if n := len(r.rt.fixerStarts()); n != 1 {
			t.Fatalf("%d fixer starts once the budget recovered, want the CI fix's", n)
		}
	})
}

// movedTip is the base's tip after it moved while a CI fix waited in line.
var movedTip = strings.Repeat("d", 40)

// baseMoved moves the shop PR's base on magnum's registry to movedTip while
// a CI fix waits in line: the base's CI read is due again.
func baseMoved(r *ciRig) {
	r.fixes.setCI(func(c *FixCIPR) { c.PR.BaseSHA = new(movedTip) })
}

// thirdCIFix gives the shop PR's record two CI fixes that pushed, at other
// heads: the next is its third.
func thirdCIFix(r *ciRig) {
	r.t.Helper()
	w := r.shopWork()
	rec := fixwork.CIFixRecord{}
	for _, h := range []string{"1111111", "2222222"} {
		rec.Starts = append(rec.Starts, fixwork.CIFixStart{Head: strings.Repeat(h[:1], 40), Entries: []string{"Completion"}, At: t0,
			Outcome: fixwork.CIOutcomePushed, Pushed: strings.Repeat("9", 40)})
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIFix(rec) }); err != nil {
		r.t.Fatal(err)
	}
}

// ciAtWork asks a CI fix of the shop PR and runs the ticks that start its
// fixer's turn; it returns the work and the turn's run.
func (r *ciRig) ciAtWork() (registry.PRWork, string) {
	r.t.Helper()
	if q := r.askCI(false, nil); q.State != registry.RequestDone {
		r.t.Fatalf("magnum fix --ci: %s %q", q.State, q.Result)
	}
	r.fixTick()
	return r.turnOf(r.shopWork().ID)
}

// The stop of a CI fix's fixer records it stopped, and it counts.
func TestAnAbortedCIFixIsStopped(t *testing.T) {
	r := newCIRig(t)
	r.ciAtWork()
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeStopped || rec.Count() != 1 {
		t.Fatalf("record = %+v, want the CI fix stopped", rec.Starts)
	}
}

// A CI fix whose run failed (here its fixer wrote no report) is recorded
// failed, and counts; the loop ends needing you.
func TestACIFixWhoseRunFailedIsFailed(t *testing.T) {
	r := newCIRig(t)
	_, run := r.ciAtWork()
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeFailed || rec.Count() != 1 {
		t.Fatalf("record = %+v, want the CI fix failed", rec.Starts)
	}
	if got := r.shopWork().Phase; got != registry.PRWorkHeld {
		t.Fatalf("the failed CI fix's loop is %s, want held for you", got)
	}
}

// A CI fix whose loop ends with no outcome of its own (the PR closed while
// its fixer worked: the factory's restarts keep the fixer's turn, where a
// restart of magnum's daemon lost it) is recorded lost, and counts: its end
// is not known.
func TestACIFixLostInARestartIsLost(t *testing.T) {
	r := newCIRig(t)
	w, _ := r.ciAtWork()
	r.restart()
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing {
		t.Fatalf("after the factory's restart the CI fix is %s, want its turn kept", got.Phase)
	}
	r.e.endFixLoop(r.ctx, r.work(w.ID), loopEnding{kind: "fix.ended", msg: "the fix loop ends: the PR closed"})
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeLost || rec.Count() != 1 {
		t.Fatalf("record = %+v, want the CI fix lost", rec.Starts)
	}
}

// A CI fixer that fixes nothing and names the class of what it could not
// fix ends the loop quietly with that class (the engine's endCIFix): the
// record says cannot, fix.ended and an alert say what the CI fix found,
// and no attention is raised.
func TestACIFixThatCannotEndsQuietlyWithItsClass(t *testing.T) {
	r := newCIRig(t)
	w, run := r.ciAtWork()
	r.report(run, nil, "101 ci: not fixed. flaky: rspec passes when run again")
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeCannot || rec.Starts[0].Why != "flaky" {
		t.Fatalf("record = %+v, want the CI fix cannot, flaky", rec.Starts)
	}
	const why = "the CI fix ends: the CI fix found a flaky test, not the PR's code"
	if evs := r.eventsWith("fix.ended", why); len(evs) != 1 {
		t.Fatalf("fix.ended %+v", r.events(0, "fix.ended"))
	}
	if evs := r.eventsWith("alert", why); len(evs) != 1 {
		t.Fatalf("alerts %+v", r.events(0, "alert"))
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want it ended", got)
	}
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Fatalf("the CI fix's quiet end raised %+v", a)
	}
}

// A CI fix's push goes to its forced re-review like any fixer's push, its
// outcome is recorded at once, and the loop's next cycle, on the
// re-review's findings, fixes them in findings mode: the CI fix is the
// first cycle alone.
func TestACIFixPushGoesToItsForcedReReviewAndTheNextCycleFixesFindings(t *testing.T) {
	r := newCIRig(t)
	w, run := r.ciAtWork()
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomePushed || rec.Starts[0].Pushed != headB {
		t.Fatalf("record = %+v, want the CI fix pushed at once", rec.Starts)
	}
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	turns := r.rt.fixerTurns()
	if len(turns) != 2 || turns[1].Cycle != 2 || turns[1].Input.CIOnly || strings.Contains(turns[1].Input.PushCommand, "--ci") {
		t.Fatalf("the turns %+v, want cycle 2 on the re-review's findings", turns)
	}
	if rec := r.shopWork().CIFix; rec.Starts[0].Outcome != fixwork.CIOutcomePushed {
		t.Fatalf("record = %+v, want the push's outcome kept", rec.Starts)
	}
}
