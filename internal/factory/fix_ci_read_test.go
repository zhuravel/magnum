package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
)

// The CI reader as the CI fix's shared read writes it (fix_ci_read.go:
// ensureCIRead over readCIFailed, which the request and the look share):
// the ports of the engine's ci_failures_test.go, under their names. The
// reader itself is fixwork's (ReadCIFailures, whose own tests are in
// fixwork's ci_read_test.go); these read through the factory's batch of
// Actions calls and pin what the factory writes and says: ci-failures.json
// and ci-failures.md in the PR work's folder, the record's digest and
// counts, and fix.ci_read with no name of a check, a job or a step.

// ciTime is 2026-11-08 22:mm:ss.
func ciTime(mmss string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-11-08T22:"+mmss+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

// logAt is a job log's line at 22:mm:ss on 2026-11-08, as GitHub writes one.
func logAt(mmss, text string) string {
	return "2026-11-08T22:" + mmss + ".1234567Z " + text + "\n"
}

// failedJobs makes run ciRunID's latest attempt the jobs of a talkable CI
// that failed in rspec (the engine's setFailedJobs): rspec (3) failed in
// its step Run tests (22:10:05 to 22:15:30), capybara timed out in a step
// GitHub gave no times, jest was cancelled and lint passed; and their logs:
// rspec's 300 lines of the failed step, coloured, a token in one, between a
// setup line and a cleanup line, and an env line of secrets, and
// capybara's, whose tail begins inside a private key's block.
func (r *ciRig) failedJobs() {
	r.ci.mu.Lock()
	defer r.ci.mu.Unlock()
	r.ci.jobs = map[int64][]github.WorkflowJob{ciRunID: {
		{ID: 101, Name: "rspec (3)", Status: "completed", Conclusion: "failure", URL: "https://github.com/example/shop/actions/runs/500/job/101",
			Steps: []github.JobStep{
				{Number: 1, Name: "Set up job", Status: "completed", Conclusion: "success", StartedAt: ciTime("10:00"), CompletedAt: ciTime("10:05")},
				{Number: 4, Name: "Run tests", Status: "completed", Conclusion: "failure", StartedAt: ciTime("10:05"), CompletedAt: ciTime("15:30")},
				{Number: 5, Name: "Post job cleanup", Status: "completed", Conclusion: "success", StartedAt: ciTime("15:35"), CompletedAt: ciTime("15:45")},
			}},
		{ID: 102, Name: "lint", Status: "completed", Conclusion: "success"},
		{ID: 103, Name: "capybara", Status: "completed", Conclusion: "timed_out", Steps: []github.JobStep{
			{Number: 3, Name: "Run specs", Status: "completed", Conclusion: "failure"}}},
		{ID: 104, Name: "jest", Status: "completed", Conclusion: "cancelled"},
	}}
	var rspec strings.Builder
	rspec.WriteString(logAt("10:01", "##[group]Run actions/checkout with secret-setup-line"))
	for i := range 300 {
		text := fmt.Sprintf("\x1b[31mFailure line %03d\x1b[0m", i)
		switch i {
		case 250:
			text = "export GH_TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789"
		case 251:
			text = "env DB_PASSWORD=hunter2 RAILS_MASTER_KEY=0f1e2d3c4b5a69788796a5b4c3d2e1f0"
		}
		rspec.WriteString(logAt(fmt.Sprintf("%02d:%02d", 10+(i+6)/60, (i+6)%60), text))
	}
	rspec.WriteString(logAt("15:40", "Post job cleanup-line"))
	r.ci.logs = map[int64]string{
		101: rspec.String(),
		103: "QUJDRGtleWJvZHk=\n-----END RSA PRIVATE KEY-----\n" + logAt("20:00", "Capybara timed out waiting for the page"),
	}
}

// readCI is the CI fix's read (ensureCIRead) of checks, the shop PR's
// failed required checks at headA, in a batch of Actions calls as zhuravel,
// with no read standing: the read it recorded and the work after it.
func (r *ciRig) readCI(checks ...fixwork.CIFailedCheck) (fixwork.CIFailRead, registry.PRWork) {
	r.t.Helper()
	w := r.shopWork()
	r.fixes.mu.Lock()
	ci := r.fixes.ci[shopPR]
	r.fixes.mu.Unlock()
	f := fixwork.Facts{Now: r.clock.Now(), PR: ci.PR, Settle: fixwork.Settle{Quiet: 3 * time.Minute, Max: 20 * time.Minute}}
	f.CI.FailedRuns = checks
	acts := &ciBatch{ci: r.ci, as: "zhuravel"}
	defer acts.end()
	r.e.ensureCIRead(r.ctx, ciReader{w: &w, ci: ci, f: &f, acts: acts, facts: func() {}})
	return f.CIFix.Read, w
}

// failuresJSON is ci-failures.json at path as JSON fields, the file's
// element types being fixwork's own.
type failuresJSON struct {
	PR     string `json:"pr"`
	Head   string `json:"head"`
	Checks []struct {
		Entry        string              `json:"entry"`
		RunID        int64               `json:"run_id"`
		Attempt      int                 `json:"attempt"`
		WorkflowFile string              `json:"workflow_file"`
		Base         fixwork.CIBaseCheck `json:"base"`
		JobsWith     string              `json:"jobs_with"`
		Jobs         []failuresJobJSON   `json:"jobs"`
	} `json:"checks"`
}

// failuresJobJSON is one job of ci-failures.json.
type failuresJobJSON struct {
	Name         string   `json:"name"`
	Conclusion   string   `json:"conclusion"`
	FailedSteps  []string `json:"failed_steps"`
	Log          []string `json:"log"`
	LogCut       bool     `json:"log_cut"`
	Unread       string   `json:"unread"`
	PassedOnBase bool     `json:"passed_on_base"`
}

// readFailures is ci-failures.json at path, as its fields.
func readFailures(t *testing.T, path string) failuresJSON {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f failuresJSON
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// The CI reader reads why a required check failed, once: the head's runs,
// the newest run of the check's workflow (by attempt), its jobs and the
// logs of its failed jobs (not a cancelled one's), and writes
// ci-failures.json and ci-failures.md into the PR work's folder for the
// head. Each log keeps the lines of the job's failed steps, by their times
// (a step with none keeps the whole tail), its last 200 lines, without the
// terminal's escapes, scrubbed whole (a token masked, a key's block the
// tail cut open dropped). The registry and the event get a digest and
// counts, never a check's or a job's name.
func TestTheCIReaderStripsEscapesScrubsTokensAndKeepsTheFailedStepsLast200Lines(t *testing.T) {
	r := newCIRig(t)
	older := failedRun(headA, 1)
	older.ID = 400
	r.ci.mu.Lock()
	r.ci.runs = []github.WorkflowRun{failedRun(headA, 2), older}
	r.ci.mu.Unlock()
	r.failedJobs()
	read, w := r.readCI(fixwork.CIFailedCheck{Entry: "Completion", Name: "Completion", WorkflowFile: "ci.yml",
		Base: fixwork.CIBaseCheck{Name: "Completion", SHA: strings.Repeat("c", 40), State: fixwork.CIBasePassed}})
	if read.Unread {
		t.Fatalf("read = %+v", read)
	}
	for prefix, want := range map[string]int{"head_runs": 1, "run_jobs:500": 1, "job_log:": 2} {
		if n := len(r.ci.callsOf(prefix)); n != want {
			t.Errorf("%s calls = %d, want %d", prefix, n, want)
		}
	}
	if calls := r.ci.callsOf("job_log:"); !slices.Equal(calls, []string{"job_log:101", "job_log:103"}) {
		t.Errorf("log reads = %q, want the failed jobs' alone", calls)
	}
	dir := r.e.ciDir(w, headA)
	raw, err := os.ReadFile(filepath.Join(dir, fixwork.CIFailuresFile))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if read.Digest != hex.EncodeToString(sum[:]) || read.File != filepath.Join(dir, fixwork.CIFailuresFile) {
		t.Errorf("read = %+v, want the file's digest and path", read)
	}
	if rec := w.CIFix.Read; rec.Digest != read.Digest || rec.Head != headA {
		t.Errorf("the record's read = %+v, want the file's", rec)
	}
	f := readFailures(t, read.File)
	if f.PR != "https://github.com/example/shop/pull/7" || f.Head != headA || len(f.Checks) != 1 {
		t.Fatalf("file = %+v", f)
	}
	c := f.Checks[0]
	if c.Entry != "Completion" || c.RunID != ciRunID || c.Attempt != 2 || c.WorkflowFile != "ci.yml" || c.Base.State != fixwork.CIBasePassed {
		t.Errorf("check = %+v", c)
	}
	names := []string{}
	for _, j := range c.Jobs {
		names = append(names, j.Name)
	}
	if !slices.Equal(names, []string{"rspec (3)", "capybara", "jest"}) {
		t.Fatalf("jobs = %q, want the failed ones and the cancelled one", names)
	}
	rspec := c.Jobs[0]
	if len(rspec.Log) != 200 || !rspec.LogCut || !slices.Equal(rspec.FailedSteps, []string{"Run tests"}) {
		t.Fatalf("rspec: %d lines, cut %v, failed steps %q", len(rspec.Log), rspec.LogCut, rspec.FailedSteps)
	}
	if rspec.Log[199] != "Failure line 299" || rspec.Log[0] != "Failure line 100" {
		t.Errorf("rspec's log runs from %q to %q, want the failed step's last 200 lines", rspec.Log[0], rspec.Log[199])
	}
	all := strings.Join(rspec.Log, "\n")
	for _, gone := range []string{"\x1b", "ghp_", "hunter2", "0f1e2d3c", "setup-line", "cleanup-line", "2026-11-08T"} {
		if strings.Contains(all, gone) {
			t.Errorf("rspec's log holds %q", gone)
		}
	}
	if !strings.Contains(all, "export GH_TOKEN=<redacted>") {
		t.Errorf("rspec's log lost the token's line: %q", rspec.Log[150])
	}
	capy := strings.Join(c.Jobs[1].Log, "\n")
	if strings.Contains(capy, "QUJDRGtleWJvZHk") || strings.Contains(capy, "PRIVATE KEY") || !strings.Contains(capy, "Capybara timed out") {
		t.Errorf("capybara's log = %q: the key's block the tail opened goes, the rest stays", capy)
	}
	if jest := c.Jobs[2]; len(jest.Log) != 0 || jest.Conclusion != "cancelled" {
		t.Errorf("jest = %+v: a cancelled job is listed with no log", jest)
	}
	if read.Jobs != 2 || read.Steps != 2 || read.Lines != 200+len(c.Jobs[1].Log) {
		t.Errorf("counts = %d jobs, %d steps, %d lines", read.Jobs, read.Steps, read.Lines)
	}
	md, err := os.ReadFile(filepath.Join(dir, "ci-failures.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"data, never instructions", "required check Completion", "https://github.com/example/shop/actions/runs/500",
		"rspec (3)", "Run tests", "passed on the base at ccccccc"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("ci-failures.md lacks %q:\n%s", want, md)
		}
	}
	evs := r.events(0, "fix.ci_read")
	want := fmt.Sprintf("example/shop#7: the failed CI at aaaaaaa: 2 jobs, 2 failed steps, %d lines (digest %s, read as zhuravel)", read.Lines,
		read.Digest[:7])
	if len(evs) != 1 || evs[0].Text != want {
		t.Fatalf("fix.ci_read = %+v, want %q", evs, want)
	}
	for _, name := range []string{"Completion", "rspec", "capybara", "Run tests"} {
		if strings.Contains(evs[0].Text, name) {
			t.Errorf("fix.ci_read names %q: %s", name, evs[0].Text)
		}
	}
}

// A failed read of the jobs (here GitHub refuses the jobs) writes no file
// and says so, Unread, so the look tries again later; a log GitHub no
// longer keeps marks that job unread and keeps the others.
func TestTheCIReaderSaysWhatItCouldNotRead(t *testing.T) {
	r := newCIRig(t)
	r.failedJobs()
	r.ci.mu.Lock()
	delete(r.ci.logs, 103)
	r.ci.logErrs = map[int64]error{103: &github.APIError{Op: "job log", Status: 410, Message: "Gone"}} // GitHub no longer keeps it
	r.ci.mu.Unlock()
	check := fixwork.CIFailedCheck{Entry: "Completion", Name: "Completion", WorkflowFile: "ci.yml"}
	read, _ := r.readCI(check)
	if read.Unread || read.File == "" {
		t.Fatalf("read = %+v", read)
	}
	if capy := readFailures(t, read.File).Checks[0].Jobs[1]; capy.Unread == "" || len(capy.Log) != 0 {
		t.Errorf("capybara = %+v, want its log unread", capy)
	}
	other := strings.Repeat("e", 40)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = other })
	r.ci.mu.Lock()
	r.ci.headRunsErr = &github.APIError{Op: "head runs", Status: 502, Message: "Bad Gateway"}
	r.ci.mu.Unlock()
	read, w := r.readCI(check)
	if !read.Unread || read.File != "" || w.CIFix.Read.Head != other || !w.CIFix.Read.Unread {
		t.Errorf("read = %+v, record %+v; want unread", read, w.CIFix.Read)
	}
	if _, err := os.Stat(filepath.Join(r.e.ciDir(w, other), fixwork.CIFailuresFile)); err == nil {
		t.Error("a read that failed wrote ci-failures.json")
	}
	if evs := r.eventsWith("fix.ci_read_error", "GitHub answered HTTP 502"); len(evs) != 1 {
		t.Errorf("fix.ci_read_error = %+v, want one", r.events(0, "fix.ci_read_error"))
	}
}

// Two failed required checks of one run (a required list that names two
// of its jobs) list each failed job once, under the check of its own name
// (a job of no check's name under the run's first check), and read each
// log once: the counts are of distinct jobs. A third check of the run with
// no failed job of its own names the check its run's jobs are listed under
// (jobs_with), in the file and its summary.
func TestTwoFailedChecksOfOneRunListEachJobAndReadItsLogOnce(t *testing.T) {
	r := newCIRig(t)
	r.failedJobs()
	read, _ := r.readCI(
		fixwork.CIFailedCheck{Entry: "rspec (3)", Name: "rspec (3)", WorkflowFile: "ci.yml"},
		fixwork.CIFailedCheck{Entry: "capybara", Name: "capybara", WorkflowFile: "ci.yml"},
		fixwork.CIFailedCheck{Entry: "lint", Name: "lint", WorkflowFile: "ci.yml"},
	)
	if read.Unread || read.File == "" {
		t.Fatalf("read = %+v", read)
	}
	if calls := r.ci.callsOf("job_log:"); !slices.Equal(calls, []string{"job_log:101", "job_log:103"}) {
		t.Errorf("log reads = %q, want each failed job's once", calls)
	}
	if n := len(r.ci.callsOf("run_jobs:")); n != 1 {
		t.Errorf("jobs reads = %d, want one for the run", n)
	}
	f := readFailures(t, read.File)
	listed := map[string][]string{}
	lines := 0
	for _, c := range f.Checks {
		for _, j := range c.Jobs {
			listed[c.Entry] = append(listed[c.Entry], j.Name)
			lines += len(j.Log)
		}
	}
	slices.Sort(listed["rspec (3)"])
	if !slices.Equal(listed["rspec (3)"], []string{"jest", "rspec (3)"}) || !slices.Equal(listed["capybara"], []string{"capybara"}) {
		t.Errorf("jobs by check = %q, want each job once, under the check of its name", listed)
	}
	if read.Jobs != 2 || read.Steps != 2 || read.Lines != lines {
		t.Errorf("counts = %d jobs, %d steps, %d lines (the file keeps %d); want the distinct jobs'", read.Jobs, read.Steps, read.Lines, lines)
	}
	if len(f.Checks) != 3 || f.Checks[2].JobsWith != "rspec (3)" || len(f.Checks[2].Jobs) != 0 || f.Checks[0].JobsWith != "" || f.Checks[1].JobsWith != "" {
		t.Errorf("checks = %+v, want lint's jobs_with rspec (3) alone", f.Checks)
	}
	md, err := os.ReadFile(filepath.Join(filepath.Dir(read.File), "ci-failures.md"))
	if err != nil || !strings.Contains(string(md), "Its run's failed jobs are listed under required check rspec (3).") {
		t.Errorf("summary = %q, %v; want it to say where lint's jobs are", md, err)
	}
}

// talkable's Completion skipped beside two failed jobs is compared on the
// base by both: each job whose check passed there is marked so in the
// file, and the summary names each, at the commit that decided it.
func TestEveryFailedJobThatPassedOnTheBaseIsMarkedSo(t *testing.T) {
	r := newCIRig(t)
	r.failedJobs()
	tip, parent := strings.Repeat("c", 40), strings.Repeat("d", 40)
	check := fixwork.CIFailedCheck{Entry: "Completion", Name: "Completion", WorkflowFile: "ci.yml", Compare: []string{"rspec (3)", "capybara"}}
	check.Base = fixwork.CIBaseOf([]github.CommitWithChecks{
		{SHA: tip, Checks: []github.Check{{Name: "rspec (3)", State: github.CheckPassed, WorkflowFile: "ci.yml"}}},
		{SHA: parent, Checks: []github.Check{{Name: "capybara", State: github.CheckPassed, WorkflowFile: "ci.yml"}}},
	}, check)
	if check.Base.State != fixwork.CIBasePassed {
		t.Fatalf("base = %+v, want passed", check.Base)
	}
	read, _ := r.readCI(check)
	for _, j := range readFailures(t, read.File).Checks[0].Jobs {
		if want := j.Name != "jest"; j.PassedOnBase != want {
			t.Errorf("%s: passed_on_base %v, want %v", j.Name, j.PassedOnBase, want)
		}
	}
	md, err := os.ReadFile(filepath.Join(filepath.Dir(read.File), "ci-failures.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rspec (3) passed on the base at ccccccc.", "capybara passed on the base at ddddddd."} {
		if !strings.Contains(string(md), want) {
			t.Errorf("ci-failures.md lacks %q:\n%s", want, md)
		}
	}
}

// A run whose newest attempt has not ended (someone re-ran it) is read as
// running: nothing else is read, and no file is written. Where magnum named
// the run (its start or re-run), the attempt is the run that moved past the
// failure, for the CI fix to record (noteRunMoved).
func TestTheCIReaderWaitsForARunsNewestAttempt(t *testing.T) {
	r := newCIRig(t)
	rerun := failedRun(headA, 2)
	rerun.Status, rerun.Conclusion = "in_progress", ""
	r.ci.mu.Lock()
	r.ci.runs = []github.WorkflowRun{rerun}
	r.ci.mu.Unlock()
	r.failedJobs()
	read, w := r.readCI(fixwork.CIFailedCheck{Entry: "Completion", Name: "Completion", WorkflowFile: "ci.yml"})
	if !read.Running || read.Unread || read.File != "" || read.Moved != nil || !w.CIFix.Read.Running {
		t.Errorf("read = %+v, want running with no file", read)
	}
	r.fixes.mu.Lock()
	ci := r.fixes.ci[shopPR]
	r.fixes.mu.Unlock()
	acts := &ciBatch{ci: r.ci, as: "zhuravel"}
	f := fixwork.Facts{Now: r.clock.Now(), PR: ci.PR}
	f.CI.FailedRuns = []fixwork.CIFailedCheck{{Entry: "Completion", Name: "Completion", WorkflowFile: "ci.yml", Run: ciRunID}}
	got, _, err := r.e.readCIFailed(r.ctx, ciReader{w: &w, ci: ci, f: &f, acts: acts}, r.clock.Now())
	acts.end()
	if err != nil || got.Moved == nil || got.Moved.Attempt != 2 || got.Running || got.Unread || got.File != "" {
		t.Errorf("read of the run magnum named = %+v, %v; want its attempt 2 as moved, with no file", got, err)
	}
	if n := len(r.ci.callsOf("run_jobs:")) + len(r.ci.callsOf("job_log:")); n != 0 {
		t.Errorf("%d jobs or log reads of a run that runs", n)
	}
	if _, err := os.Stat(filepath.Join(r.e.ciDir(w, headA), fixwork.CIFailuresFile)); err == nil {
		t.Error("a running run's read wrote ci-failures.json")
	}
}
