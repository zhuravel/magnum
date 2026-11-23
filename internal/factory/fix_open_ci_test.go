package factory

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's CI fix (fix_open_ci.go): the ports of the engine's
// ci_fix_look_test.go look tests, under their names, and the rows of the
// look's CI guards (DECISIONS "The look's CI fix").

// lookOn makes r's shop PR the look's (its watch's autofix "open"):
// magnum's facts of it (FixLook) are its CI as the CI fix reads it
// (FixCI: Completion of ci.yml failed at headA in run ciRunID, whose job
// rspec failed; green at the base's tip), its head moved two hours ago and
// quiet since, reviewed clean there, and the fix lane's tick looks at it;
// its fix copies have no clone yet, so the look checks no merge with the
// base (and is not unknown for it). It returns the look's rig over r's
// harness, whose magnumCI edits both facts; r's settle helpers end the
// fixer's turns.
func (r *ciRig) lookOn() *ciLookRig {
	r.t.Helper()
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.copies.mu.Lock()
	r.copies.fix.cloneErr = noCopy{what: "no clone of example/shop under /clones yet (a fix's claim clones it)"}
	r.copies.mu.Unlock()
	look := &ciLookRig{lookRig: &lookRig{harness: r.harness, fixes: r.fixes, threads: r.threads, reqs: r.reqs, w: r.shopWork()}, ci: r.ci}
	l := look.lookPR(shopPR, headA)
	r.fixes.mu.Lock()
	ci := r.fixes.ci[shopPR]
	l.PR.CIState, l.PR.CI, l.PR.BaseSHA = ci.PR.CIState, ci.PR.CI, ci.PR.BaseSHA
	l.Required, l.GitHub, l.Files, l.Listed = ci.Required, ci.GitHub, ci.Files, ci.Listed
	r.fixes.looks[shopPR] = l
	r.fixes.ci[shopPR] = l.FixCIPR
	r.fixes.mu.Unlock()
	return look
}

// baseRuns makes the base's tip run Completion as state.
func (r *ciRig) baseRuns(state string) {
	r.ci.mu.Lock()
	defer r.ci.mu.Unlock()
	r.ci.base = []github.CommitWithChecks{{SHA: ciBaseTip, Checks: []github.Check{{Name: "Completion", State: state, Workflow: "CI",
		WorkflowFile: "ci.yml", At: t0.Add(-time.Hour)}}}}
}

// redAt moves the shop PR's head to head, pushed an hour ago and reviewed
// clean there by magnum, its Completion failed (in run ciRunID of ci.yml,
// GitHub's runs at head), its files listed at it.
func (lk *ciLookRig) redAt(head string) {
	lk.t.Helper()
	lk.magnumCI(func(c *FixCIPR) {
		c.PR.HeadSHA, c.PR.ReviewedSHA, c.PR.HeadChangedAt = head, new(head), lk.clock.Now().Add(-time.Hour)
		c.PR.CI = &store.CIStatus{SHA: head, State: "FAILURE", Complete: true, ByWorkflowFile: true, Checks: []store.CheckResult{{Name: "Completion",
			State: store.CheckFailed, Workflow: "CI", WorkflowFile: "ci.yml", At: lk.clock.Now().Add(-40 * time.Minute)}}}
		c.Files.HeadSHA, c.Review.SHA = head, head
	})
	lk.edit(shopPR, func(l *FixLook) { l.Stands.SHA = head })
	lk.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head, pr.Review.SHA = head, head })
	lk.touch(shopPR)
}

// reads counts the CI calls of prefix made so far.
func (lk *ciLookRig) reads(prefix string) int { return len(lk.ci.callsOf(prefix)) }

// wantNeedsCI fails unless the shop PR's verdict needs you, kind ci, with
// why in its words.
func (lk *ciLookRig) wantNeedsCI(why string) fixwork.OpenVerdict {
	lk.t.Helper()
	v := lk.wantOpen(fixwork.OpenNeedsYou, why)
	if len(v.Needs) != 1 || v.Needs[0].Kind != "ci" {
		lk.t.Fatalf("needs = %+v, want kind ci", v.Needs)
	}
	return v
}

// cannot ends the CI fixer's turn of PR work id with nothing pushed and
// its job 101 found as class, and lets the fix lane settle it.
func (r *ciRig) cannot(id int64, class string) {
	r.t.Helper()
	_, run := r.turnOf(id)
	r.report(run, nil, "101 ci: not fixed. "+class+": rspec passes when run again")
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
}

// A failure green on the base starts a CI fix once: the look reads the base
// once and the failed jobs once (the head's runs, the run's jobs, the log),
// writes ci-failures.json and its summary into the PR work's folder,
// records only the file's digest and counts, and names no job's or step's
// name in its events; it records the CI fix (by autofix) before it queues
// it, and the fixer works in CI-only mode from the file. A fixer that says
// the test is flaky ends the loop quietly (no attention), and the head's
// verdict needs you with its words, kind ci (T4b's concern 2: the look,
// not an alert alone, says so); nothing starts or reads again at the head.
func TestTheLookReadsTheFailedJobsOnceAndStartsACIFixThatEndsQuietly(t *testing.T) {
	r := newCIRig(t)
	lk := r.lookOn()
	r.fixTick() // the look reads, records and queues the CI fix, whose claim runs off the loop, and its turn
	starts := r.rt.fixerStarts()
	if len(starts) != 1 || !starts[0].Input.CIOnly || starts[0].CI != fixwork.CIFailuresFile || starts[0].External != "" {
		t.Fatalf("fixer starts = %+v, want the CI fix's, CI-only from the CI file and no external file", starts)
	}
	lk.wantAutofixLoop()
	for prefix, want := range map[string]int{"base:": 1, "head_runs": 1, "run_jobs:": 1, "job_log:": 1} {
		if n := lk.reads(prefix); n != want {
			t.Errorf("%s calls = %d, want %d", prefix, n, want)
		}
	}
	w := r.shopWork()
	rec := w.CIFix
	if rec.Read.Digest == "" || rec.Read.Jobs != 1 || len(rec.Starts) != 1 || rec.Starts[0].By != engine.AutofixBy ||
		!slices.Equal(rec.Starts[0].Entries, []string{"Completion"}) {
		t.Fatalf("record = %+v, want the read and the look's CI fix of Completion", rec)
	}
	for _, name := range []string{fixwork.CIFailuresFile, "ci-failures.md"} {
		if _, err := os.Stat(filepath.Join(r.e.ciDir(w, headA), name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if evs := r.eventsWith("autofix.open", "autofix starts a CI fix of required check Completion at aaaaaaa (CI fix 1 of 3)"); len(evs) != 1 {
		t.Errorf("autofix.open = %+v", r.events(0, "autofix.open"))
	}
	for _, kind := range []string{"fix.ci_read", "fix.start", "autofix.open"} {
		evs := r.events(0, kind)
		if len(evs) == 0 {
			t.Fatalf("no %s event", kind)
		}
		for _, name := range []string{"rspec", "Run tests", "expected 1, got 2"} {
			if strings.Contains(evs[0].Text, name) {
				t.Errorf("%s names %q: %s", kind, name, evs[0].Text)
			}
		}
	}
	r.cannot(w.ID, "flaky")
	if s := r.shopWork().CIFix.Starts[0]; s.Head != headA || s.Outcome != fixwork.CIOutcomeCannot || s.Why != "flaky" {
		t.Fatalf("start = %+v, want a cannot of class flaky", s)
	}
	if evs := r.eventsWith("fix.ended", "the CI fix ends: the CI fix found a flaky test, not the PR's code"); len(evs) != 1 {
		t.Errorf("fix.ended = %+v", r.events(0, "fix.ended"))
	}
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Fatalf("the CI fix's quiet end raised %+v", a)
	}
	r.clock.Add(time.Minute)
	r.fixTick()
	lk.wantNeedsCI("required check Completion failed at aaaaaaa: the CI fix found a flaky test, not the PR's code")
	if n := len(r.rt.fixerStarts()); n != 1 || lk.reads("job_log:") != 1 || lk.reads("base:") != 1 {
		t.Errorf("after the CI fix: %d fixer starts, %d log reads, %d base reads; want nothing again at the head", n, lk.reads("job_log:"),
			lk.reads("base:"))
	}
}

// A failure that is red on the base too starts no CI fix and reads no log:
// the base's CI is read once per head and failed set (one GraphQL call over
// three looks), and a new head is read again.
func TestTheLookReadsTheBaseOncePerHeadAndFailedSet(t *testing.T) {
	r := newCIRig(t)
	r.baseRuns(github.CheckFailed)
	lk := r.lookOn()
	for range 3 {
		r.fixTick()
		r.clock.Add(time.Minute)
		lk.touch(shopPR)
	}
	if n := lk.reads("base:"); n != 1 {
		t.Fatalf("base reads = %d, want one", n)
	}
	v := lk.wantNeedsCI("required check Completion failed at aaaaaaa, and on master at ccccccc too: magnum fixes only a check that passes on the base")
	if v.Needs[0].Reason != fixwork.ReasonCIYours {
		t.Errorf("need %+v, want the CI yours", v.Needs[0])
	}
	if n := lk.reads("job_log:") + lk.reads("run_jobs:"); n != 0 || len(r.rt.fixerStarts()) != 0 {
		t.Errorf("a failure red on the base read %d jobs or logs, or started a fixer", n)
	}
	lk.redAt(headC)
	r.fixTick()
	r.fixTick()
	if n := lk.reads("base:"); n != 2 {
		t.Fatalf("base reads = %d, want one more for the new head", n)
	}
}

// The look reads the base's CI at the tip its check of the base fetched
// (the ledger's Conflict.Tip), never at magnum's base_sha (Details' last
// read, which can trail by days), and never fetches the base for it:
// while the fetch off the loop has not landed it waits for the tip, then
// reads once, and a tip that moved is read again.
func TestTheBasesCIIsReadAtTheFetchedTipAndAgainWhenItMoves(t *testing.T) {
	r := newCIRig(t)
	r.baseRuns(github.CheckFailed)
	git := &lookGit{missing: map[string]bool{}}
	lg := gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: git.run}}})
	r.e.d.Git, r.deps.Git = lg, lg
	lk := r.lookOn()
	r.copies.mu.Lock()
	r.copies.fix.clone, r.copies.fix.cloneErr = t.TempDir(), nil
	r.copies.mu.Unlock()
	r.tick()
	if n := lk.reads("base:"); n != 0 {
		t.Fatalf("base reads = %d before the look's fetch landed, want none", n)
	}
	lk.wantOpen(fixwork.OpenWaits, "required check Completion failed at aaaaaaa; reading master's CI")
	r.e.waitBackground()
	r.tick()
	want := []string{"base:" + lookBaseTip + " as talkable-app"}
	if calls := r.ci.callsOf("base:"); !slices.Equal(calls, want) {
		t.Fatalf("base reads = %q, want %q", calls, want)
	}
	lk.wantNeedsCI("required check Completion failed at aaaaaaa, and on master at ccccccc too")
	moved := strings.Repeat("d0", 20)
	git.mu.Lock()
	git.tip = moved
	git.mu.Unlock()
	r.clock.Add(31 * time.Minute) // the base check fetches the base again
	r.tick()
	if calls := r.ci.callsOf("base:"); !slices.Equal(calls, want) {
		t.Fatalf("base reads = %q while the fetch of the base runs, want the recorded tip's alone", calls)
	}
	r.e.waitBackground()
	r.tick()
	if calls := r.ci.callsOf("base:"); !slices.Equal(calls, append(want, "base:"+moved+" as talkable-app")) {
		t.Fatalf("base reads = %q, want the moved tip read again", calls)
	}
}

// talkable's main path: magnum's run of ci.yml at the head ended failure,
// and Completion, posted on success alone, is missing. The look reads that
// run's jobs, starts a CI fix, and the head then needs you for a failed
// check, kind ci, never for one that did not run.
func TestTheLookFixesTheCIOfARunMagnumStartedThatEndedFailure(t *testing.T) {
	r := newCIRig(t)
	r.ciDispatched()
	lk := r.lookOn()
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		v, _ := lk.verdictOf(shopPR)
		t.Fatalf("fixer starts = %d (verdict %s: %s), want the CI fix's", n, v.Verdict, v.Why)
	}
	if calls := r.ci.callsOf("run_jobs:"); !slices.Equal(calls, []string{fmt.Sprintf("run_jobs:%d", ciRunID)}) {
		t.Errorf("jobs reads = %q, want magnum's run's", calls)
	}
	r.cannot(r.shopWork().ID, "flaky")
	r.fixTick()
	v := lk.wantNeedsCI("required check Completion failed at aaaaaaa (magnum's run of ci.yml ended failure): the CI fix found a flaky test, not the " +
		"PR's code")
	if strings.Contains(v.Why, " did not run at ") {
		t.Errorf("verdict = %+v, want a failed check", v)
	}
}

// heldCILook is the look over talkable's live shape (ciDispatched: magnum's
// run of ci.yml at the head ended failure), with [factory] fix off: each
// look decides on the CI fix and starts none, as the engine's held one
// (the human cooldown) did; the first read its failed jobs (attempt 1,
// one job) at t0.
func heldCILook(t *testing.T) (*ciRig, *ciLookRig) {
	t.Helper()
	r := newCIRig(t)
	r.ciDispatched()
	r.cfg.Factory.Fix = config.FactoryFixOff
	lk := r.lookOn()
	r.tick()
	lk.wantOpen(fixwork.OpenFixing, "starts a CI fix of required check Completion at aaaaaaa (CI fix 1 of 3)")
	if rec := r.shopWork().CIFix; rec.Read.Jobs != 1 || len(rec.Starts) != 0 || len(rec.Read.Runs) != 1 || rec.Read.Runs[0].Attempt != 1 {
		t.Fatalf("record = %+v, want attempt 1's read and no start", rec)
	}
	return r, lk
}

// attempt2 makes GitHub list run ciRunID's second attempt at headA,
// started by hand, as status and conclusion, among the head's runs and the
// runs a dispatch started there.
func (r *ciRig) attempt2(status, conclusion string) {
	run := failedRun(headA, 2)
	run.Event, run.Status, run.Conclusion = "workflow_dispatch", status, conclusion
	r.ci.mu.Lock()
	r.ci.runs, r.ci.dispatched = []github.WorkflowRun{run}, []github.WorkflowRun{run}
	r.ci.mu.Unlock()
}

// lookAgain moves the clock by d and runs the fix lane's tick, its look
// reading the shop PR again.
func (lk *ciLookRig) lookAgain(d time.Duration) {
	lk.t.Helper()
	lk.clock.Add(d)
	lk.touch(shopPR)
	lk.tick()
}

// A read that stands while the CI fix waits (here, [factory] fix off) is
// checked against the head's runs once a settle_quiet, not at every look,
// and an unchanged run is not read again: the check's time and the read's
// runs are kept.
func TestAStandingReadChecksTheHeadsRunsOnceASettleQuiet(t *testing.T) {
	r, lk := heldCILook(t)
	runs, jobs := lk.reads("head_runs"), lk.reads("run_jobs:")
	for i, step := range []struct {
		advance time.Duration
		reads   int
	}{{4 * time.Minute, 1}, {time.Minute, 1}, {time.Minute, 1}, {time.Minute, 2}} {
		lk.lookAgain(step.advance)
		if n := lk.reads("head_runs") - runs; n != step.reads {
			t.Fatalf("look %d: the head's runs read %d times, want %d", i+1, n, step.reads)
		}
	}
	if n := lk.reads("run_jobs:") - jobs; n != 0 {
		t.Errorf("the run's jobs read %d times more, want none", n)
	}
	if rec := r.shopWork().CIFix.Read; rec.Checked.IsZero() || len(rec.Runs) != 1 || rec.Runs[0].Attempt != 1 {
		t.Errorf("the read = %+v, want attempt 1's, its check recorded", rec)
	}
}

// A run still running at the attempt the standing read read (GitHub lists
// a queued re-run at its old attempt) feeds no CI fix: the look waits for
// it as for magnum's own start.
func TestARunStillRunningAtTheAttemptReadFeedsNoCIFix(t *testing.T) {
	r, lk := heldCILook(t)
	running := failedRun(headA, 1)
	running.Event, running.Status, running.Conclusion = "workflow_dispatch", "in_progress", ""
	r.ci.mu.Lock()
	r.ci.runs, r.ci.dispatched = []github.WorkflowRun{running}, []github.WorkflowRun{running}
	r.ci.mu.Unlock()
	r.cfg.Factory.Fix = config.FactoryFixOn
	lk.lookAgain(4 * time.Minute)
	lk.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: ci.yml was run again after magnum's run of it failed")
	r.e.waitBackground()
	r.tick()
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Fatalf("a CI fix started on the attempt that still runs (%d fixer starts)", n)
	}
}

// A read of the head's runs that fails while the CI fix waits is tried
// again a settle_quiet later, not at every look, and the read stands.
func TestAFailedReadOfTheHeadsRunsWaitsASettleQuiet(t *testing.T) {
	r, lk := heldCILook(t)
	r.ci.mu.Lock()
	r.ci.headRunsErr = &github.APIError{Op: "head runs", Status: 502}
	r.ci.mu.Unlock()
	runs := lk.reads("head_runs")
	for i, step := range []struct {
		advance time.Duration
		reads   int
	}{{4 * time.Minute, 1}, {time.Minute, 1}, {time.Minute, 1}, {time.Minute, 2}} {
		lk.lookAgain(step.advance)
		if n := lk.reads("head_runs") - runs; n != step.reads {
			t.Fatalf("look %d: the head's runs read %d times, want %d", i+1, n, step.reads)
		}
	}
	lk.wantOpen(fixwork.OpenFixing, "starts a CI fix of required check Completion at aaaaaaa")
}

// No rollup shows magnum's run of ci.yml (fixwork.CIShape3), nor a re-run
// of it by hand or someone's later start of ci.yml at the head, and the
// Completion such a run posts when it passes may move none of the rollup's
// counts. The look, about to start a CI fix, finds that run in the head's
// runs it reads and takes the failure back: it waits for the run as for
// its own start, the fix lane's tick reads the run (ciAwaitRun), and once
// magnum's poll read the Completion that passed the PR is idle. Nothing
// needs you on the way, no failed job is read and no CI fix starts.
func TestAPassedReRunByHandOfMagnumsFailedRunLeavesThePRIdle(t *testing.T) {
	first := failedRun(headA, 1)
	first.Event = "workflow_dispatch"
	rerun := func(status, conclusion string) []github.WorkflowRun {
		r := failedRun(headA, 2)
		r.Event, r.Status, r.Conclusion = "workflow_dispatch", status, conclusion
		return []github.WorkflowRun{r}
	}
	later := func(status, conclusion string) []github.WorkflowRun {
		r := first
		r.ID, r.Status, r.Conclusion, r.CreatedAt = ciRunID+1, status, conclusion, first.CreatedAt.Add(10*time.Minute)
		return []github.WorkflowRun{r, first}
	}
	for _, tc := range []struct {
		name               string
		runs               func(status, conclusion string) []github.WorkflowRun
		status, conclusion string // as the look first reads the head's runs
	}{
		{"a re-run that runs", rerun, "in_progress", ""},
		{"a re-run that passed", rerun, "completed", "success"},
		{"a later start by hand", later, "queued", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIRig(t)
			r.ciDispatched()
			lk := r.lookOn()
			runs := tc.runs(tc.status, tc.conclusion)
			r.ci.mu.Lock()
			r.ci.runs, r.ci.dispatched = runs, runs
			r.ci.mu.Unlock()
			r.tick()
			lk.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: ci.yml was run again after magnum's run of it failed")
			runs = tc.runs("completed", "success")
			r.ci.mu.Lock()
			r.ci.runs, r.ci.dispatched = runs, runs
			r.ci.mu.Unlock()
			lk.magnumCI(func(c *FixCIPR) { // magnum's poll read the Completion the run posted
				c.PR.CI.Checks = append(slices.Clone(c.PR.CI.Checks), completion(store.CheckPassed))
			})
			lk.lookAgain(time.Minute)
			lk.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
			if n := len(r.rt.fixerStarts()); n != 0 || lk.reads("run_jobs:") != 0 {
				t.Errorf("%d fixer starts and %d jobs reads, want none", n, lk.reads("run_jobs:"))
			}
		})
	}
}

// The same holds for the look's re-run of a run that started no job
// (CIRerun): its new attempt that ended failure is the failed check, and a
// re-run of it by hand that passed takes the failure back where the reader
// finds it. The look waits for it, and once magnum's poll read the check
// that passed the PR is idle; no failed job is read and no CI fix starts.
func TestAPassedReRunByHandOfMagnumsFailedReRunLeavesThePRIdle(t *testing.T) {
	r := newCIRig(t)
	lk := r.lookOn()
	lk.githubRequires("Completion")
	lk.magnumCI(func(c *FixCIPR) { // the other apps' checks alone: Completion did not run at the head
		c.PR.CIState = new("SUCCESS")
		c.PR.CI = &store.CIStatus{SHA: headA, State: "SUCCESS", Complete: true, ByWorkflowFile: true, Checks: othersPassed()}
	})
	at := r.clock.Now().Add(-time.Hour)
	if err := r.reg.UpdatePRWork(r.ctx, r.shopWork().ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.CIRerun(fixwork.CIRerun{Head: headA, ReadAt: at, Run: &fixwork.CINoJob{ID: ciRunID, Workflow: "ci.yml", Attempt: 1, Conclusion: "failure"},
			At: at, Seen: &fixwork.CIAttempt{Attempt: 2, Status: "completed", Conclusion: "failure"}})
	}); err != nil {
		t.Fatal(err)
	}
	passed := failedRun(headA, 3)
	passed.Conclusion = "success"
	r.ci.mu.Lock()
	r.ci.runs = []github.WorkflowRun{passed}
	r.ci.mu.Unlock()
	r.tick()
	lk.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: run 500 of ci.yml was run again after magnum's re-run of it failed")
	lk.magnumCI(func(c *FixCIPR) { // magnum's poll read the head's checks
		c.PR.CI.Checks = append(slices.Clone(c.PR.CI.Checks), completion(store.CheckPassed))
	})
	lk.lookAgain(time.Minute)
	lk.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	if n := len(r.rt.fixerStarts()); n != 0 || lk.reads("run_jobs:") != 0 {
		t.Errorf("%d fixer starts and %d jobs reads, want none", n, lk.reads("run_jobs:"))
	}
}

// A read of magnum's failed run that listed no failed job needs you, and
// stands no longer than a settle_quiet: the look checks it against the
// head's runs as it does before a start (ciRunMoved, at most once a
// settle_quiet), in the step's one batch of Actions calls with the read
// again (T4d.5's concern 5: the look's CI reads go over lookActs), so a
// re-run of that run by hand that failed again is read, and its CI fix
// starts on the new attempt's logs.
func TestAReadThatListedNoFailedJobIsCheckedAgainstTheHeadsRuns(t *testing.T) {
	r := newCIRig(t)
	r.ciDispatched()
	lk := r.lookOn()
	r.ci.mu.Lock()
	jobs := r.ci.jobs[ciRunID]
	r.ci.mu.Unlock()
	lk.setJobs(ciRunID, 0)
	r.tick()
	lk.wantNeedsCI("(magnum's run of ci.yml ended failure): its run lists no failed job magnum can read; it is yours")
	reads := lk.reads("head_runs")
	lk.lookAgain(time.Minute)
	if n := lk.reads("head_runs"); n != reads {
		t.Errorf("the head's runs read %d times more within settle_quiet", n-reads)
	}
	r.attempt2("completed", "failure")
	r.ci.mu.Lock()
	r.ci.jobs[ciRunID] = jobs
	r.ci.mu.Unlock()
	batches := lk.reads("actions:")
	lk.lookAgain(3 * time.Minute)
	if n := lk.reads("actions:") - batches; n != 1 || lk.reads("head_runs") != reads+2 {
		t.Errorf("the check and the read again took %d batches and %d reads of the head's runs, want one batch and two", n,
			lk.reads("head_runs")-reads)
	}
	r.e.waitBackground()
	r.tick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("fixer starts = %d, want the CI fix on attempt 2", n)
	}
	if rec := r.shopWork().CIFix; rec.Read.Jobs != 1 || len(rec.Read.Runs) != 1 || rec.Read.Runs[0].Attempt != 2 {
		t.Errorf("read = %+v, want attempt 2's failed job", rec.Read)
	}
}

// lookQueues runs the look alone (no start in the pass), which reads the
// base and the failed jobs and queues the shop PR's CI fix, recorded first;
// it returns the work queued.
func (r *ciRig) lookQueues(lk *ciLookRig) registry.PRWork {
	r.t.Helper()
	lk.look()
	w := r.shopWork()
	if w.Phase != registry.PRWorkQueued || len(w.CIFix.Starts) != 1 || w.CIFix.Starts[0].Outcome != "" || w.CIFix.Starts[0].By != engine.AutofixBy {
		v, _ := lk.verdictOf(shopPR)
		r.t.Fatalf("the look queued %s, record %+v (verdict %s: %s); want the CI fix queued, recorded by autofix", w.Phase, w.CIFix.Starts, v.Verdict,
			v.Why)
	}
	return w
}

// wantDroppedUnstarted fails unless the shop PR's queued CI fix was dropped
// at its start with words, its fixer never started and its start recorded
// unstarted, counting nothing.
func (r *ciRig) wantDroppedUnstarted(words string) {
	r.t.Helper()
	if evs := r.eventsWith("fix.dropped", words); len(evs) != 1 {
		r.t.Fatalf("fix.dropped = %+v, want one with %q", r.events(0, "fix.dropped"), words)
	}
	w := r.shopWork()
	if n := len(r.rt.fixerStarts()); n != 0 || w.Phase != registry.PRWorkIdle {
		r.t.Fatalf("%d fixer starts, the work %s; want none, idle", n, w.Phase)
	}
	if rec := w.CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeUnstarted || rec.Count() != 0 {
		r.t.Fatalf("the record %+v, want the CI fix unstarted, counting none", rec.Starts)
	}
}

// A CI fix the look queued decides again at its start (lookStands, B1 of
// T4d.4's brief check): from the stored records alone (the look's last
// read, the CI record's reads of the base and of the failed jobs, its own
// queued start left out of the CI record), with no GraphQL call, no Actions
// call and no fetch. It starts while that decision still says the CI fix
// at its head; a read that is due at the start is not made there: the fix
// is dropped, its start unstarted (it counts nothing), and the next look
// reads and queues it again; a required check that passed while it waited
// drops it too.
func TestALookQueuedCIFixStartsOnlyWhileItsWorkStands(t *testing.T) {
	t.Run("it starts", func(t *testing.T) {
		r := newCIRig(t)
		lk := r.lookOn()
		r.lookQueues(lk)
		r.fixTick()
		if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.CIOnly {
			t.Fatalf("fixer starts %+v, want the look's CI fix", starts)
		}
		if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != "" || rec.Count() != 1 {
			t.Fatalf("the record %+v, want the CI fix at work, counting 1", rec.Starts)
		}
	})
	t.Run("a base read due at its start", func(t *testing.T) {
		r := newCIRig(t)
		lk := r.lookOn()
		r.lookQueues(lk)
		lk.magnumCI(func(c *FixCIPR) { c.PR.BaseSHA = new(strings.Repeat("e", 40)) }) // magnum's poll read the base's new tip
		base, acts := lk.reads("base:"), lk.reads("actions:")
		r.tick()
		if b, a := lk.reads("base:")-base, lk.reads("actions:")-acts; b != 0 || a != 0 {
			t.Fatalf("the start's decision made %d GraphQL reads of the base and %d Actions batches, want none", b, a)
		}
		r.wantDroppedUnstarted("the look's queued fix is dropped: the look says waits: required check Completion failed at aaaaaaa; reading master's CI")
		if evs := r.eventsWith("alert", "fix dropped"); len(evs) != 0 {
			t.Errorf("alerts %+v: autofix's drop is said to nobody", evs)
		}
		r.e.waitBackground()
		r.fixTick() // the next look reads the base at its new tip and queues the CI fix again, which starts
		if n := lk.reads("base:") - base; n != 1 {
			t.Errorf("the base read %d times by the next look, want once", n)
		}
		if rec := r.shopWork().CIFix; len(r.rt.fixerStarts()) != 1 || len(rec.Starts) != 1 || rec.Count() != 1 {
			t.Fatalf("record %+v, %d fixer starts; want the CI fix started in the unstarted one's place", rec.Starts, len(r.rt.fixerStarts()))
		}
	})
	t.Run("a required check that passed while it waited", func(t *testing.T) {
		r := newCIRig(t)
		lk := r.lookOn()
		r.lookQueues(lk)
		lk.magnumCI(func(c *FixCIPR) { // the failed job was run again by hand and passed; magnum's poll read it
			c.PR.CIState = new("SUCCESS")
			c.PR.CI.State = "SUCCESS"
			c.PR.CI.Checks = []store.CheckResult{{Name: "Completion", State: store.CheckPassed, Workflow: "CI", WorkflowFile: "ci.yml", At: r.clock.Now()}}
		})
		r.tick()
		r.wantDroppedUnstarted("the look's queued fix is dropped: the look says idle: nothing open at aaaaaaa")
	})
}

// ciFileAttempt is the attempt of the one check ci-failures.json at path
// names.
func ciFileAttempt(t *testing.T, path string) int {
	t.Helper()
	var file struct {
		Checks []struct {
			Attempt int `json:"attempt"`
		} `json:"checks"`
	}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &file)
	}
	if err != nil || len(file.Checks) != 1 {
		t.Fatalf("the fixer's file %s: %+v (%v), want one check", path, file.Checks, err)
	}
	return file.Checks[0].Attempt
}

// A CI fix the look queued on attempt 1's read of a run magnum named (its
// start of ci_dispatch's workflow, which no rollup shows) never starts on
// that read once its check against the head's runs is due (P2-1 of T4d.4's
// review): someone re-ran the run by hand while the fix waited in line past
// settle_quiet. The start reads nothing (B1): it drops the fix, unstarted
// and counting nothing, and the next look checks the head's runs. Attempt 2
// that passed takes the failure back, and nothing starts; attempt 2 that
// failed again is read, and the CI fix starts on its file (A1 of the fix
// round's brief check).
func TestAQueuedLookCIFixDoesNotStartOnARunReRunByHandWhileItWaited(t *testing.T) {
	const dropped = "the look's queued CI fix is dropped: the run magnum named at aaaaaaa is checked against the head's runs first; " +
		"the next look checks it"
	for _, tc := range []struct{ name, conclusion string }{{"it passed", "success"}, {"it failed again", "failure"}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCIRig(t)
			r.ciDispatched()
			lk := r.lookOn()
			r.lookQueues(lk)
			runs, jobs := lk.reads("head_runs"), lk.reads("run_jobs:")
			r.attempt2("completed", tc.conclusion)
			r.clock.Add(10 * time.Minute) // the fix waited for a free loop past settle_quiet
			r.tick()
			if n := lk.reads("head_runs") - runs; n != 0 {
				t.Fatalf("the start read the head's runs %d times, want none (B1)", n)
			}
			r.wantDroppedUnstarted(dropped)
			r.e.waitBackground()
			r.tick() // the next look checks the head's runs
			if n := lk.reads("head_runs") - runs; n == 0 {
				t.Fatalf("the next look did not check the head's runs")
			}
			if tc.conclusion == "success" {
				lk.wantOpen(fixwork.OpenWaits, "CI at aaaaaaa: ci.yml was run again after magnum's run of it failed")
				r.fixTick()
				if n, j := len(r.rt.fixerStarts()), lk.reads("run_jobs:")-jobs; n != 0 || j != 0 {
					t.Fatalf("%d fixer starts and %d jobs reads after attempt 2 passed, want none", n, j)
				}
				return
			}
			r.e.waitBackground()
			r.tick() // its turn
			starts := r.rt.fixerStarts()
			if len(starts) != 1 || !starts[0].Input.CIOnly {
				t.Fatalf("fixer starts %+v, want the CI fix on attempt 2", starts)
			}
			rec := r.shopWork().CIFix
			if len(rec.Read.Runs) != 1 || rec.Read.Runs[0].Attempt != 2 || ciFileAttempt(t, rec.Read.File) != 2 {
				t.Fatalf("the read %+v, want attempt 2's", rec.Read)
			}
			if len(rec.Starts) != 1 || rec.Count() != 1 {
				t.Fatalf("the record %+v, want the CI fix in the unstarted one's place", rec.Starts)
			}
		})
	}
}

// The guard above drops only a fix whose check is due: a CI fix the look
// queued on a read of a run magnum named starts on that read while its
// check against the head's runs is not due yet (within settle_quiet of the
// read), and its start reads no runs.
func TestAQueuedLookCIFixStartsOnItsReadBeforeItsRunsCheckIsDue(t *testing.T) {
	r := newCIRig(t)
	r.ciDispatched()
	lk := r.lookOn()
	r.lookQueues(lk)
	runs := lk.reads("head_runs")
	r.clock.Add(2 * time.Minute) // within settle_quiet of the read
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.CIOnly {
		t.Fatalf("fixer starts %+v, want the look's CI fix on its read", starts)
	}
	if n := lk.reads("head_runs") - runs; n != 0 {
		t.Errorf("the start read the head's runs %d times, want none", n)
	}
	if evs := r.events(0, "fix.dropped"); len(evs) != 0 {
		t.Errorf("fix.dropped %+v, want none", evs)
	}
}

// A CI fix the look queued is dropped when the decision at its start says
// fixing on a loop's work (P3-1 of T4d.4's review: lookStands' `s.ciWork()
// != ci`, this direction): here magnum's review that stands at the head,
// read again from magnum's registry at the start, has findings now. A
// reviewer's comment cannot be that work: the look reads no GitHub while the
// fix waits in line (readWanted: a queued fix holds the PR), and the start
// reads none (B1). The fix is dropped in the decision's words, unstarted,
// with no CI-only fixer, and the next look queues the loop on the findings.
func TestALookQueuedCIFixIsDroppedWhenItsStartsDecisionSaysALoopsWork(t *testing.T) {
	r := newCIRig(t)
	lk := r.lookOn()
	r.lookQueues(lk)
	lk.findings(2)
	r.clock.Add(4 * time.Minute) // a look past settle_quiet, then the start
	r.tick()
	r.wantDroppedUnstarted("the look's queued fix is dropped: the look says fixing: starts a fix loop on 1 review of magnum's")
	r.e.waitBackground()
	r.fixTick() // the next look queues the loop on magnum's findings, which starts
	if starts := r.rt.fixerStarts(); len(starts) != 1 || starts[0].Input.CIOnly {
		t.Fatalf("fixer starts %+v, want the loop on magnum's findings, not a CI fix", starts)
	}
	if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Count() != 0 {
		t.Errorf("the record %+v, want the CI fix unstarted, counting none", rec.Starts)
	}
}

// fileCIRig is newCIRig over a registry file, and a second handle on it
// whose triggers make the factory's writes fail.
func fileCIRig(t *testing.T) (*ciRig, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "factory.db")
	r := newCIRig(t, func(d *Deps) { d.Registry = registrytest.OpenFile(t, path, registry.Options{Clock: d.Clock}) })
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return r, db
}

// execSQL runs each of sqls on db.
func execSQL(t *testing.T, db *sql.DB, sqls ...string) {
	t.Helper()
	for _, q := range sqls {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// The look's CI fix is recorded before it is queued (noteCIFixStart, by
// autofix), so the cap of 3 holds across a restart: a CI fix whose record
// cannot be written is not queued, and the look waits, saying so; once the
// record can be written, the look queues it 5 minutes later, and it starts
// (mutant: the record's error not heeded, the fix queued unrecorded). A CI
// fix recorded whose queue then failed is recorded unstarted, counting
// nothing (mutant: no unstarted mark there). A read of why the checks
// failed that could not be recorded leaves the CI fix's start with no read
// to work from: its start drops it unstarted, and the next look reads again
// (mutant: lookStands' check of the read cut, the fixer's turn without its
// file).
func TestALookCIFixWhoseRecordCannotBeWrittenIsNotQueued(t *testing.T) {
	t.Run("the CI fix's record", func(t *testing.T) {
		r, db := fileCIRig(t)
		execSQL(t, db, `CREATE TRIGGER lose_ci_fix_starts BEFORE UPDATE ON pr_work WHEN NEW.ci_fix_json LIKE '%"starts"%'
			AND OLD.ci_fix_json NOT LIKE '%"starts"%' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
		lk := r.lookOn()
		r.fixTick()
		lk.wantOpen(fixwork.OpenWaits, "the CI fix could not be recorded before its start (")
		if w := r.shopWork(); w.Phase != registry.PRWorkIdle || len(w.CIFix.Starts) != 0 || len(r.events(0, "autofix.open")) != 0 ||
			len(r.rt.fixerStarts()) != 0 {
			t.Fatalf("the work %s, record %+v, autofix.open %+v: want nothing queued", w.Phase, w.CIFix.Starts, r.events(0, "autofix.open"))
		}
		if _, err := os.Stat(r.e.askPath(r.shopWork())); err == nil {
			t.Errorf("ask.json kept for a CI fix that was not queued")
		}
		execSQL(t, db, `DROP TRIGGER lose_ci_fix_starts`)
		lk.lookAgain(5 * time.Minute)
		r.e.waitBackground()
		r.tick()
		if rec := r.shopWork().CIFix; len(r.rt.fixerStarts()) != 1 || len(rec.Starts) != 1 || rec.Count() != 1 {
			t.Fatalf("record %+v, %d fixer starts once the record can be written; want the CI fix", rec.Starts, len(r.rt.fixerStarts()))
		}
	})
	t.Run("the queue", func(t *testing.T) {
		r, db := fileCIRig(t)
		execSQL(t, db, `CREATE TRIGGER lose_queues BEFORE UPDATE ON pr_work WHEN NEW.phase = 'queued' AND OLD.phase = 'idle'
			BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
		lk := r.lookOn()
		r.fixTick()
		lk.wantOpen(fixwork.OpenWaits, "the fix could not be queued (")
		if rec := r.shopWork().CIFix; len(rec.Starts) != 1 || rec.Starts[0].Outcome != fixwork.CIOutcomeUnstarted || rec.Count() != 0 {
			t.Fatalf("the record %+v, want the CI fix unstarted, counting none", rec.Starts)
		}
	})
	t.Run("the read of the failed jobs", func(t *testing.T) {
		r, db := fileCIRig(t)
		execSQL(t, db, `CREATE TRIGGER lose_ci_reads BEFORE UPDATE ON pr_work WHEN NEW.ci_fix_json LIKE '%"read":{%'
			AND OLD.ci_fix_json NOT LIKE '%"read":{%' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
		lk := r.lookOn()
		r.lookQueues(lk)
		execSQL(t, db, `DROP TRIGGER lose_ci_reads`)
		r.tick()
		r.wantDroppedUnstarted("the look's queued CI fix is dropped: why the CI at aaaaaaa failed is not read; the next look reads it")
		r.e.waitBackground()
		r.fixTick()
		if rec := r.shopWork().CIFix; len(r.rt.fixerStarts()) != 1 || rec.Read.File == "" || rec.Count() != 1 {
			t.Fatalf("record %+v, %d fixer starts; want the next look's read and its CI fix", rec, len(r.rt.fixerStarts()))
		}
	})
}

// A PR gets at most 3 CI fixes: three that counted (here lost, at other
// heads) need you, and the look starts no fourth, though the base's CI and
// the failed jobs were read at the head (with [factory] fix off, a look
// read them before the record of the three came).
func TestTheLookStartsNoFourthCIFix(t *testing.T) {
	r := newCIRig(t)
	r.cfg.Factory.Fix = config.FactoryFixOff
	lk := r.lookOn()
	r.tick()
	lk.wantOpen(fixwork.OpenFixing, "starts a CI fix of required check Completion at aaaaaaa (CI fix 1 of 3)")
	w := r.shopWork()
	lost := w.CIFix
	for _, head := range []string{strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)} {
		lost.Starts = append(lost.Starts, fixwork.CIFixStart{Head: head, Entries: []string{"Completion"}, At: t0.Add(-time.Hour), By: engine.AutofixBy})
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIFix(lost) }); err != nil {
		t.Fatal(err)
	}
	r.cfg.Factory.Fix = config.FactoryFixOn
	lk.lookAgain(time.Minute)
	r.e.waitBackground()
	r.fixTick()
	lk.wantNeedsCI("required check Completion failed at aaaaaaa after 3 CI fixes: the CI is yours")
	if n := len(r.rt.fixerStarts()); n != 0 || len(r.shopWork().CIFix.Starts) != 3 || len(r.events(0, "autofix.open")) != 0 {
		t.Fatalf("%d fixer starts, record %+v: a fourth CI fix started", n, r.shopWork().CIFix.Starts)
	}
}
