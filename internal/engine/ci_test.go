package engine

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// setCI changes what the fake GitHub reports for PR #n's head checks,
// keeping its updatedAt: a finished CI run does not move it.
func (h *harness) setCI(n int, state string, checks ...github.Check) {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	prs := h.gh.repos["talkable/talkable"]
	for i := range prs {
		if prs[i].n == n {
			prs[i].ci, prs[i].checks = state, checks
		}
	}
}

// setCounts makes the fake GitHub report counts as the rollup's counts of
// PR #n's head (CIStates' and Details'), whatever its checks, keeping its
// updatedAt: a rollup that leaves a check suite out.
func (h *harness) setCounts(n int, counts github.CICounts) {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	prs := h.gh.repos["talkable/talkable"]
	for i := range prs {
		if prs[i].n == n {
			prs[i].counts = &counts
		}
	}
}

func (h *harness) prEvents() int {
	h.t.Helper()
	var n int
	if err := h.st.DB().QueryRowContext(h.ctx, "SELECT COUNT(*) FROM events WHERE kind LIKE 'pr.%'").Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// TestCIThatFailedBeforeTheJudgePromptIsFetchedOnceAndQueuesNothing: CI
// going PENDING → FAILURE on a reviewed PR is fetched once per change and
// stored, but it is not a push, and a check that failed before the judge of
// the review was prompted was in its failing-checks.json, so the review's
// Checks answer it: the PR stays reviewed with its timers, nothing is
// queued (a failure after that prompt gets a judge check,
// TestCIThatTurnsRedAfterTheReviewStartsAJudgeCheck).
func TestCIThatFailedBeforeTheJudgePromptIsFetchedOnceAndQueuesNothing(t *testing.T) {
	h := newHarness(t)
	before := h.reviewedPR(2, "b1")
	if before.CI == nil || before.CI.SHA != "b1" || deref(before.CIState) != "" || len(before.CI.Checks) != 0 {
		t.Fatalf("CI without checks = %v %+v", before.CIState, before.CI)
	}
	prompted := *before.ReviewedAt
	if err := postedJudgeRun(h, before.ID, 1, "b1", prompted, deref(before.LastReviewID)); err != nil {
		t.Fatal(err)
	}
	own, all, events := h.gh.count("details:talkable/talkable:[2]"), h.gh.count("details:"), h.prEvents()
	step := func(want int) {
		t.Helper()
		h.advance(time.Minute)
		h.tick()
		if n := h.gh.count("details:talkable/talkable:[2]") - own; n != want {
			t.Fatalf("details of #2 = %d, want %d (calls %v)", n, want, h.gh.calls)
		}
		if n := h.gh.count("details:"); n != all+want {
			t.Fatalf("other details fetched: %v", h.gh.calls)
		}
	}

	h.setCI(2, "PENDING", github.Check{Name: "rspec (1)", State: github.CheckPassed}, github.Check{Name: "jest", State: github.CheckPending},
		github.Check{Name: "completion", State: github.CheckPending})
	step(1)
	step(1) // unchanged: not fetched again
	if pr := h.pr(2); deref(pr.CIState) != "PENDING" || pr.CI == nil || pr.CI.State != "PENDING" || pr.CI.Total != 3 || pr.CI.Pending != 2 {
		t.Fatalf("pending CI = %v %+v", pr.CIState, pr.CI)
	}

	failedAt := prompted.Add(-time.Minute).UTC()
	h.setCI(2, "FAILURE", github.Check{Name: "rspec (1)", State: github.CheckPassed},
		github.Check{Name: "jest", State: github.CheckFailed, Workflow: "CI", At: failedAt}, github.Check{Name: "completion", State: github.CheckSkipped})
	step(2)
	step(2)
	pr := h.wantState(2, store.PRReviewed)
	want := store.CIStatus{SHA: "b1", State: "FAILURE", Total: 3, Passed: 1, Failed: 1, Skipped: 1, Complete: true,
		Checks: []store.CheckResult{{Name: "rspec (1)", State: store.CheckPassed}, {Name: "jest", State: store.CheckFailed, Workflow: "CI", At: failedAt},
			{Name: "completion", State: store.CheckSkipped}},
		Rollup: store.CheckCounts{Failed: 1, Passed: 1, Skipped: 1, Total: 3}, ByWorkflowFile: true}
	if deref(pr.CIState) != "FAILURE" || pr.CI == nil || !reflect.DeepEqual(*pr.CI, want) {
		t.Fatalf("failed CI = %v %+v", pr.CIState, pr.CI)
	}
	if pr.HeadSHA != before.HeadSHA || !pr.HeadChangedAt.Equal(before.HeadChangedAt) || deref(pr.ReviewedSHA) != "b1" ||
		!equalTime(pr.PendingSince, before.PendingSince) || !equalTime(pr.NextEligibleAt, before.NextEligibleAt) ||
		pr.Attempts != before.Attempts || pr.RoundsToday != before.RoundsToday {
		t.Fatalf("CI changed the PR:\nbefore %+v\nafter  %+v", before, pr)
	}
	if n := h.prEvents(); n != events {
		t.Fatalf("PR events: %d new", n-events)
	}
}

// TestCIRetriedUntilDetailsSucceed: the radar's rollup is recorded at once,
// and the checks are asked for on every poll until a Details fetch succeeds.
func TestCIRetriedUntilDetailsSucceed(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	details := h.gh.count("details:")
	h.gh.fail(errors.New("boom"), nil)
	h.setCI(2, "SUCCESS", github.Check{Name: "completion", State: github.CheckPassed})
	for range 2 {
		h.advance(time.Minute)
		h.tick()
	}
	if n := h.gh.count("details:") - details; n != 2 {
		t.Fatalf("details attempts = %d, want 2", n)
	}
	if pr := h.pr(2); deref(pr.CIState) != "SUCCESS" || pr.CI.State != "" {
		t.Fatalf("while Details fail: ci_state %v, checks %+v", pr.CIState, pr.CI)
	}
	h.gh.fail(nil, nil)
	for range 2 {
		h.advance(time.Minute)
		h.tick()
	}
	if n := h.gh.count("details:") - details; n != 3 {
		t.Fatalf("details attempts = %d, want 3", n)
	}
	if pr := h.pr(2); pr.CI.State != "SUCCESS" || pr.CI.Passed != 1 {
		t.Fatalf("after the retry: %+v", pr.CI)
	}
}

// TestCIUnreadableRollupIsNotPolled: a PR whose rollup the radar cannot
// read (a fork's) is not fetched on every poll; its checks refresh with its
// next Details fetch.
func TestCIUnreadableRollupIsNotPolled(t *testing.T) {
	h := newHarness(t)
	h.reviewedPR(2, "b1")
	h.gh.mu.Lock()
	for i := range h.gh.repos["talkable/talkable"] {
		h.gh.repos["talkable/talkable"][i].ciUnknown = true
	}
	h.gh.mu.Unlock()
	details := h.gh.count("details:")
	h.setCI(2, "FAILURE", github.Check{Name: "completion", State: github.CheckFailed})
	for range 3 {
		h.advance(time.Minute)
		h.tick()
	}
	if n := h.gh.count("details:") - details; n != 0 {
		t.Fatalf("details calls = %d, want 0", n)
	}
	if pr := h.pr(2); deref(pr.CIState) != "" || pr.CI.State != "" {
		t.Fatalf("CI = %v %+v", pr.CIState, pr.CI)
	}
}

// The rollup's counts read the checks again only when both reads have
// counts and the failed, pending or passed ones differ: unknown counts
// (checks stored before they were read, a rollup GitHub gave none for)
// leave the rollup state's comparison alone. A check created passed (a
// required check that a run adds through the Checks API, never pending)
// moves only the passed count, and rule 11 needs it; one created skipped
// moves nothing a reader needs.
func TestCICountsReadTheChecksAgainOnlyWhenBothAreKnownAndFailedPendingOrPassedMoved(t *testing.T) {
	stored := store.CheckCounts{Failed: 1, Pending: 1, Passed: 3, Total: 5}
	for _, tc := range []struct {
		name   string
		stored store.CheckCounts
		now    github.CICounts
		want   bool
	}{
		{"a pending check failed", stored, github.CICounts{Failed: 2, Passed: 3, Total: 5}, true},
		{"a pending check passed", stored, github.CICounts{Failed: 1, Passed: 4, Total: 5}, true},
		{"a rerun started", stored, github.CICounts{Failed: 1, Pending: 2, Passed: 3, Total: 6}, true},
		{"as stored", stored, github.CICounts{Failed: 1, Pending: 1, Passed: 3, Total: 5}, false},
		{"a check created passed", stored, github.CICounts{Failed: 1, Pending: 1, Passed: 4, Total: 6}, true},
		{"a check created skipped", stored, github.CICounts{Failed: 1, Pending: 1, Passed: 3, Skipped: 1, Total: 6}, false},
		{"no counts now", stored, github.CICounts{}, false},
		{"none stored", store.CheckCounts{}, github.CICounts{Failed: 2, Total: 2}, false},
	} {
		if got := ciCountsMoved(tc.stored, tc.now); got != tc.want {
			t.Errorf("%s: moved = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func equalTime(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}

// TestRequiredChecksReadFromGitHub: the checks GitHub requires on a
// repository's default branch are read once on its first sync, reused for
// requiredChecksTTL, kept when a read fails (retried after
// requiredChecksRetry), and not read for a repository without open PRs.
func TestRequiredChecksReadFromGitHub(t *testing.T) {
	h := newHarness(t)
	h.gh.required = map[string][]string{"talkable/talkable": {"Completion"}}
	h.gh.set("zhuravel/empty")
	h.open(prSpec{n: 1, head: "a1"})
	h.startup()
	h.tick()
	reads := func() int { return h.gh.count("required:talkable/talkable@main") }
	required := func() store.RequiredChecks {
		t.Helper()
		r, err := h.st.RequiredChecks(h.ctx, "talkable/talkable", nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if n := reads(); n != 1 {
		t.Fatalf("reads on the first sync = %d (calls %v)", n, h.gh.calls)
	}
	first := h.clock.Now()
	if r := required(); !r.FetchedAt.Equal(first) || // read back from the registry in UTC; the clock is local
		!reflect.DeepEqual(r.Checks, []string{"Completion"}) || r.Source != store.RequiredFromGitHub {
		t.Fatalf("required = %+v", r)
	}
	if !h.hasEvent("repo:talkable/talkable", "repo.required_checks") {
		t.Fatal("no repo.required_checks event")
	}
	if n := h.gh.count("required:zhuravel/empty"); n != 0 {
		t.Fatalf("a repository without open PRs was read %d times", n)
	}

	h.advance(time.Hour)
	h.tick()
	if n := reads(); n != 1 {
		t.Fatalf("reads within the TTL = %d", n)
	}

	h.gh.mu.Lock()
	h.gh.requiredErr = errors.New("boom")
	h.gh.mu.Unlock()
	h.advance(requiredChecksTTL)
	h.tick()
	h.advance(time.Minute)
	h.tick()
	if n := reads(); n != 2 {
		t.Fatalf("reads after the TTL = %d", n)
	}
	if r := required(); !slices.Equal(r.Checks, []string{"Completion"}) || !r.FetchedAt.Equal(first) {
		t.Fatalf("a failed read must keep the list: %+v", r)
	}
	if g, _, _ := h.st.GitHubRequiredChecks(h.ctx, "talkable/talkable"); !strings.Contains(g.Error, "boom") {
		t.Fatalf("cached = %+v", g)
	}
	if !h.hasEvent("repo:talkable/talkable", "poll.required_checks_error") {
		t.Fatal("no poll.required_checks_error event")
	}

	// Retried after requiredChecksRetry; GitHub no longer says.
	h.gh.mu.Lock()
	h.gh.requiredErr, h.gh.required = nil, nil
	h.gh.mu.Unlock()
	h.advance(requiredChecksRetry)
	h.tick()
	if n := reads(); n != 3 {
		t.Fatalf("reads after the retry delay = %d", n)
	}
	if r := required(); r.Source != "" || r.Checks != nil {
		t.Fatalf("unknown = %+v", r)
	}
	// The configuration overrides whatever GitHub says.
	r, err := h.st.RequiredChecks(h.ctx, "talkable/talkable", []string{"workflow:CI"})
	if err != nil || r.Source != store.RequiredFromConfig {
		t.Fatalf("configured = %+v, %v", r, err)
	}
}

// The registry's checks keep each check's page and GitHub's merge state of
// the read, for the screens' CI lines.
func TestTheStoredChecksKeepTheirPagesAndGitHubsMergeState(t *testing.T) {
	job := "https://github.com/example/widget/actions/runs/7001/job/9001"
	d := github.PRDetails{HeadRefOid: "h1", MergeState: "BLOCKED", CI: github.CIRollup{SHA: "h1", State: "FAILURE", Total: 2, Complete: true,
		Checks: []github.Check{{Name: "rspec", State: github.CheckFailed, Workflow: "CI", WorkflowFile: "ci.yml", URL: job},
			{Name: "coverage", State: github.CheckPassed, Status: true}}}}
	ci := ciStatus(d)
	if ci.Merge != "BLOCKED" || ci.Checks[0].URL != job || ci.Checks[1].URL != "" {
		t.Fatalf("stored checks = %+v", ci)
	}
}

// A list of the checks GitHub requires that an earlier build stored kept no
// apps (P3-4 of the cisight review): until the 6-hour refresh any app's run
// of a check counted outside the rollup where a rule binds it to one. The
// list this build reads is marked as read with its apps (apps_read; apps
// itself is left out when no rule binds an app, so it cannot tell): a list
// without the mark is read again at the next poll, within the TTL, and
// gets the apps; a marked list that binds no app is not read again before
// the TTL.
func TestARequiredChecksListOfAnEarlierBuildIsReadAgainForItsApps(t *testing.T) {
	storetest.Parallel(t)
	reads := func(h *harness) int { return h.gh.count("required:talkable/talkable@main") }
	first := func(t *testing.T, apps map[string]int64) *harness {
		t.Helper()
		h := newHarness(t)
		h.gh.required = map[string][]string{"talkable/talkable": {"Completion"}}
		h.gh.requiredApps = map[string]map[string]int64{"talkable/talkable": apps}
		h.open(prSpec{n: 1, head: "a1"})
		h.startup()
		h.tick()
		if n := reads(h); n != 1 {
			t.Fatalf("reads on the first sync = %d", n)
		}
		return h
	}
	t.Run("a list without the mark", func(t *testing.T) {
		h := first(t, map[string]int64{"Completion": actionsApp})
		at := store.FormatTime(h.clock.Now())
		earlier := `{"branch":"main","checks":["Completion"],"known":true,"fetched_at":"` + at + `","checked_at":"` + at + `"}` // an earlier build's
		if err := h.st.SetKV(h.ctx, store.KVRepoRequiredChecks("talkable/talkable"), earlier); err != nil {
			t.Fatal(err)
		}
		h.advance(time.Minute)
		h.tick()
		if n := reads(h); n != 2 {
			t.Fatalf("reads of a list without its apps = %d, want it read again at once", n)
		}
		if g, _, _ := h.st.GitHubRequiredChecks(h.ctx, "talkable/talkable"); g.Apps["Completion"] != actionsApp {
			t.Fatalf("the list read again = %+v, want Completion bound to GitHub Actions", g)
		}
		h.advance(time.Hour)
		h.tick()
		if n := reads(h); n != 2 {
			t.Fatalf("reads within the TTL once marked = %d", n)
		}
	})
	t.Run("a marked list that binds no app", func(t *testing.T) {
		h := first(t, nil)
		for range 3 {
			h.advance(time.Hour)
			h.tick()
		}
		if n := reads(h); n != 1 {
			t.Fatalf("reads within the TTL of a list that binds no app = %d, want none again", n)
		}
	})
}
