package github

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// HeadCheckRuns reads what a commit's check rollup may leave out (the
// live case of 2026-11-19: a run of ci.yml started by hand on a PR's
// branch, whose workflow_dispatch suite is in no statusCheckRollup): the
// commit's workflow runs (GET .../actions/runs filtered by head_sha) with
// each one's branch, head repository and check suite, then the check runs
// of each name asked for (GET .../commits/<sha>/check-runs?check_name=...
// &filter=all) with their app and check suite, every attempt: 1 + names
// REST calls, a name escaped in the query. A run or check run of another
// commit, or another name, is left out; a sha that is no full commit id,
// or an empty name, is refused before any call.
func TestHeadCheckRunsReadsTheRunsAndTheCheckRunsOfEachName(t *testing.T) {
	sha, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	runs := compact(t, `{"total_count": 2, "workflow_runs": [
		{"id": 71, "name": "CI", "event": "workflow_dispatch", "head_sha": "`+sha+`", "head_branch": "feature", "path": ".github/workflows/ci.yml",
		 "status": "completed", "conclusion": "success", "run_attempt": 1, "check_suite_id": 9001, "html_url": "https://github.com/example/shop/actions/runs/71",
		 "created_at": "2026-11-19T09:00:00Z", "head_repository": {"full_name": "example/shop"}},
		{"id": 72, "name": "CI", "event": "pull_request", "head_sha": "`+other+`", "head_branch": "feature", "path": ".github/workflows/ci.yml",
		 "status": "queued", "conclusion": null, "run_attempt": 1, "check_suite_id": 9002, "created_at": "2026-11-19T09:01:00Z",
		 "head_repository": {"full_name": "rev-ann/shop"}}]}`)
	checks := compact(t, `{"total_count": 3, "check_runs": [
		{"id": 501, "name": "Completion", "head_sha": "`+sha+`", "status": "completed", "conclusion": "success",
		 "started_at": "2026-11-19T09:10:00Z", "completed_at": "2026-11-19T09:11:00Z", "details_url": "https://github.com/example/shop/actions/runs/71/job/5",
		 "html_url": "https://github.com/example/shop/runs/501", "app": {"id": 15368, "slug": "github-actions"}, "check_suite": {"id": 9001}},
		{"id": 502, "name": "Completion", "head_sha": "`+sha+`", "status": "in_progress", "conclusion": null, "started_at": "2026-11-19T09:20:00Z",
		 "completed_at": null, "details_url": null, "html_url": "https://github.com/example/shop/runs/502", "app": {"id": 99}, "check_suite": {"id": 9003}},
		{"id": 503, "name": "Completion (other)", "head_sha": "`+sha+`", "status": "completed", "conclusion": "failure", "check_suite": {"id": 9001}}]}`)
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if strings.Contains(c.Args[1], "/check-runs?") {
			return okResult(checks)
		}
		return okResult(runs)
	}}}}
	got, err := (&Client{Run: f}).HeadCheckRuns(context.Background(), "example", "shop", sha, []string{"Completion", "CI / lint"})
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := [][]string{
		{"api", "repos/example/shop/actions/runs?head_sha=" + sha + "&exclude_pull_requests=true&per_page=20", "--hostname", "github.com"},
		{"api", "repos/example/shop/commits/" + sha + "/check-runs?check_name=Completion&filter=all&per_page=100", "--hostname", "github.com"},
		{"api", "repos/example/shop/commits/" + sha + "/check-runs?check_name=CI+%2F+lint&filter=all&per_page=100", "--hostname", "github.com"},
	}
	if len(f.Calls) != len(wantArgs) {
		t.Fatalf("calls = %d, want %d", len(f.Calls), len(wantArgs))
	}
	for i, c := range f.Calls {
		if !reflect.DeepEqual(c.Args, wantArgs[i]) || c.Mutates {
			t.Errorf("call %d = %q, mutates %v; want %q", i, c.Args, c.Mutates, wantArgs[i])
		}
	}
	wantRuns := []WorkflowRun{{ID: 71, Status: "completed", Conclusion: "success", URL: "https://github.com/example/shop/actions/runs/71",
		CreatedAt: time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC), HeadSHA: sha, HeadBranch: "feature", Event: "workflow_dispatch", Attempt: 1,
		Workflow: "ci.yml", Name: "CI", HeadRepo: "example/shop", SuiteID: 9001}}
	if !reflect.DeepEqual(got.Runs, wantRuns) {
		t.Errorf("runs = %+v, want %+v", got.Runs, wantRuns)
	}
	wantCompletion := []CheckRun{
		{ID: 501, Name: "Completion", Status: "completed", Conclusion: "success", StartedAt: time.Date(2026, 11, 19, 9, 10, 0, 0, time.UTC),
			CompletedAt: time.Date(2026, 11, 19, 9, 11, 0, 0, time.UTC), URL: "https://github.com/example/shop/actions/runs/71/job/5", AppID: 15368, SuiteID: 9001},
		{ID: 502, Name: "Completion", Status: "in_progress", StartedAt: time.Date(2026, 11, 19, 9, 20, 0, 0, time.UTC),
			URL: "https://github.com/example/shop/runs/502", AppID: 99, SuiteID: 9003},
	}
	if !reflect.DeepEqual(got.Checks["Completion"], wantCompletion) {
		t.Errorf("Completion = %+v, want %+v", got.Checks["Completion"], wantCompletion)
	}
	if lint, ok := got.Checks["CI / lint"]; !ok || len(lint) != 0 {
		t.Errorf("CI / lint = %+v (listed %v), want none of another name", lint, ok)
	}
	for _, bad := range []struct {
		sha   string
		names []string
	}{{"abc1234", nil}, {sha, []string{""}}, {sha, []string{"x\x00"}}} {
		f := &execx.Fake{}
		if _, err := (&Client{Run: f}).HeadCheckRuns(context.Background(), "example", "shop", bad.sha, bad.names); err == nil || len(f.Calls) != 0 {
			t.Errorf("HeadCheckRuns(%q, %q) = %v after %d calls, want a refusal before any", bad.sha, bad.names, err, len(f.Calls))
		}
	}
}

// A failed call ends the read: no runs or check runs are given beside an
// error.
func TestHeadCheckRunsFailsWithItsFirstFailedCall(t *testing.T) {
	sha := strings.Repeat("a", 40)
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if strings.Contains(c.Args[1], "/check-runs?") {
			return failResult(c, compact(t, `{"message":"Resource not accessible by integration"}`), []byte("gh: Resource not accessible by integration (HTTP 403)\n"))
		}
		return okResult(compact(t, `{"workflow_runs": []}`))
	}}}}
	got, err := (&Client{Run: f}).HeadCheckRuns(context.Background(), "example", "shop", sha, []string{"Completion"})
	if err == nil || got.Runs != nil || got.Checks != nil {
		t.Fatalf("HeadCheckRuns = %+v, %v; want only an error", got, err)
	}
	if !errors.Is(err, ErrForbidden) {
		t.Errorf("err = %v, want ErrForbidden", err)
	}
}

// RequiredChecksOf reads the app each required check is bound to in the
// calls of RequiredChecks: a ruleset's integration_id, the classic
// protection's app_id (null: any app), a check the contexts list alone
// names unbound; RequiredChecks lists their names as before.
func TestRequiredChecksOfReadsTheAppEachCheckIsBoundTo(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rules         string
		classicStatus int
		classic       string
		want          []RequiredCheck
	}{
		{name: "rulesets", rules: rulesBody, want: []RequiredCheck{{"Completion", 15368}, {"lint", 0}, {"license/cla", 865473}}},
		{name: "classic protection", rules: `[]`, classicStatus: 200, classic: classicBody,
			want: []RequiredCheck{{"ci/build", 0}, {"rspec", 15368}, {"jest", 15368}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, known, err := (&Client{Run: requiredFake(t, 200, tc.rules, tc.classicStatus, tc.classic)}).RequiredChecksOf(context.Background(),
				"talkable", "talkable", "master")
			if err != nil || !known || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("RequiredChecksOf = %+v, %v, %v; want %+v", got, known, err, tc.want)
			}
		})
	}
}
