package github

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// probeRulesBody is shaped like the rules GitHub returned for a default
// branch on 2026-12-03 (names are placeholders): two rulesets apply, one
// of the repository's with a pull_request rule and a required check bound
// to an app, and one of the organization's with a second pull_request rule
// and another check. A deletion rule carries no parameters.
const probeRulesBody = `[
  {"type":"deletion","ruleset_source_type":"Organization","ruleset_source":"example","ruleset_id":1},
  {"type":"pull_request","parameters":{"required_approving_review_count":1,"dismiss_stale_reviews_on_push":false,
    "require_code_owner_review":false,"require_last_push_approval":false,"required_review_thread_resolution":false,
    "require_extra_approval_for_unattributed_changes":true,"allowed_merge_methods":["merge","squash","rebase"]},
    "ruleset_source_type":"Repository","ruleset_source":"example/repo","ruleset_id":2},
  {"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,"do_not_enforce_on_create":false,
    "required_status_checks":[{"context":"Completion","integration_id":15368}]},
    "ruleset_source_type":"Repository","ruleset_source":"example/repo","ruleset_id":2},
  {"type":"pull_request","parameters":{"required_approving_review_count":2,"dismiss_stale_reviews_on_push":true,
    "require_code_owner_review":true,"require_last_push_approval":true,"required_review_thread_resolution":false},
    "ruleset_source_type":"Organization","ruleset_source":"example","ruleset_id":3},
  {"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Completion"},{"context":"lint"}]},
    "ruleset_source_type":"Organization","ruleset_source":"example","ruleset_id":3}
]`

// rulesFake answers the rules endpoint of a branch with status and body.
func rulesFake(t *testing.T, status int, body string) *execx.Fake {
	t.Helper()
	return &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if !strings.Contains(c.Args[1], "/rules/branches/") {
			t.Errorf("unexpected call %v", c.Args)
			return execx.Result{}, errors.New("unexpected call")
		}
		if status == 200 {
			return okResult(compact(t, body))
		}
		return failResult(c, compact(t, body), []byte("gh: Server Error (HTTP 502)\n"))
	}}}}
}

// Several rulesets can apply to one branch, and GitHub enforces each: the
// branch wants the most approvals any of them asks and every flag any of
// them sets. Their required checks are RequiredChecksOf's, not read here.
func TestBranchRulesMergeEveryRulesetThatApplies(t *testing.T) {
	f := rulesFake(t, 200, probeRulesBody)
	got, err := (&Client{Run: f}).BranchRules(context.Background(), "example", "repo", "master")
	if err != nil {
		t.Fatal(err)
	}
	want := BranchRules{Approvals: 2, LastPushApproval: true,
		UnattributedExtraApproval: true, CodeOwners: true, DismissStale: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rules = %+v, want %+v", got, want)
	}
	wantArgs := []string{"api", "repos/example/repo/rules/branches/master?per_page=100", "--hostname", "github.com"}
	if len(f.Calls) != 1 || !reflect.DeepEqual(f.Calls[0].Args, wantArgs) || f.Calls[0].Mutates {
		t.Errorf("calls = %+v, want one read of %v", f.Calls, wantArgs)
	}
}

// A branch no pull_request rule covers requires no approval; a read GitHub
// fails is an error, never rules that require nothing.
func TestBranchRulesWithNoPullRequestRuleRequireNothing(t *testing.T) {
	for _, body := range []string{`[]`, `[{"type":"deletion","ruleset_source_type":"Repository","ruleset_source":"example/repo","ruleset_id":1}]`} {
		got, err := (&Client{Run: rulesFake(t, 200, body)}).BranchRules(context.Background(), "example", "repo", "master")
		if err != nil {
			t.Fatal(err)
		}
		if want := (BranchRules{}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: rules = %+v, want %+v", body, got, want)
		}
	}
	if _, err := (&Client{Run: rulesFake(t, 502, `{"message":"Server Error"}`)}).BranchRules(context.Background(), "example", "repo", "master"); err == nil {
		t.Error("a failed read gave rules")
	}
	f := &execx.Fake{}
	for _, in := range [][3]string{{"example", "repo", "a b"}, {"example", "repo", "../x"}, {"example", "repo", ""}, {"a b", "repo", "master"}} {
		if _, err := (&Client{Run: f}).BranchRules(context.Background(), in[0], in[1], in[2]); err == nil {
			t.Errorf("%v accepted", in)
		}
	}
	if len(f.Calls) != 0 {
		t.Errorf("calls = %v", f.Calls)
	}
}

// GitHub answers the rules of a private repository on a plan without
// rulesets with 403 "Upgrade to GitHub Pro or make this repository public
// to enable this feature." (two repositories, read again every 5 minutes
// as a failure: 1,624 warnings in three days). That is an answer: no
// ruleset applies, so the branch requires nothing, and the call is taken
// for an answer (logged at Debug). Any other 403 stays a failure: a token
// without the permission, a rate limit, and a 404 too.
func TestAPlanWithoutRulesetsReadsAsNoRules(t *testing.T) {
	for _, body := range []string{upgradeBody,
		`{"message":"Upgrade to GitHub Team or make this repository public to enable this feature.","documentation_url":"https://docs.github.com/rest","status":"403"}`} {
		r := &answerRunner{Runner: requiredFake(t, 403, body, 0, "")}
		got, err := (&Client{Run: r}).BranchRules(context.Background(), "example", "repo", "main")
		if err != nil || got != (BranchRules{}) {
			t.Fatalf("%s: rules = %+v, %v; want no rules and no error", body, got, err)
		}
		if !reflect.DeepEqual(r.expected, []bool{true}) {
			t.Errorf("%s: failed calls taken for answers = %v, want the one", body, r.expected)
		}
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"a token without the permission", 403, `{"message":"Resource not accessible by personal access token","documentation_url":"https://docs.github.com/rest","status":"403"}`, ErrForbidden},
		{"an App without the permission", 403, `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest","status":"403"}`, ErrForbidden},
		{"a rate limit", 403, `{"message":"API rate limit exceeded for installation"}`, ErrRateLimited},
		{"the plan's words under another status", 404, upgradeBody, ErrNotFound},
		{"not found", 404, notFoundBody, ErrNotFound},
	} {
		r := &answerRunner{Runner: requiredFake(t, tc.status, tc.body, 0, "")}
		if got, err := (&Client{Run: r}).BranchRules(context.Background(), "example", "repo", "main"); !errors.Is(err, tc.want) || got != (BranchRules{}) {
			t.Errorf("%s: rules = %+v, %v; want an error matching %v", tc.name, got, err, tc.want)
		}
		if !reflect.DeepEqual(r.expected, []bool{false}) {
			t.Errorf("%s: failed calls taken for answers = %v, want none: it warns", tc.name, r.expected)
		}
	}
}

// Whether the identity that asks can merge a pull request past what blocks
// it (an admin's power over the branch rules) is GitHub's
// viewerCanMergeAsAdmin of the pull request, read as that identity: true
// for the operator of the probe of 2026-12-03, false for the App. A pull
// request GitHub does not find is an error matching ErrNotFound.
func TestCanMergeAsAdminReadsTheViewersPower(t *testing.T) {
	for _, can := range []bool{true, false} {
		var req gqlReq
		f := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, r gqlReq) (execx.Result, error) {
			req = r
			v := "false"
			if can {
				v = "true"
			}
			return okResult(compact(t, `{"data":{"rateLimit":{"limit":5000,"cost":1,"remaining":4900,"used":100,"resetAt":"2026-12-03T10:00:00Z"},`+
				`"repository":{"pullRequest":{"viewerCanMergeAsAdmin":`+v+`}}}}`))
		})}}
		got, err := (&Client{Run: f}).CanMergeAsAdmin(context.Background(), "example", "repo", 4530)
		if err != nil || got != can {
			t.Fatalf("can = %v, %v; want %v", got, err, can)
		}
		if !strings.Contains(oneLine(req.Query), "pullRequest(number: $number) { viewerCanMergeAsAdmin }") ||
			req.Variables["owner"] != "example" || req.Variables["name"] != "repo" || req.Variables["number"] != float64(4530) {
			t.Errorf("query %q with %v", oneLine(req.Query), req.Variables)
		}
		if len(f.Calls) != 1 || f.Calls[0].Mutates {
			t.Errorf("calls = %+v", f.Calls)
		}
	}
	gone := &execx.Fake{Rules: []execx.Rule{gqlRule(t, func(c execx.Cmd, r gqlReq) (execx.Result, error) {
		return okResult(compact(t, `{"data":{"rateLimit":{"limit":5000,"cost":1,"remaining":4900,"used":100,"resetAt":"2026-12-03T10:00:00Z"},`+
			`"repository":{"pullRequest":null}},"errors":[{"type":"NOT_FOUND","path":["repository","pullRequest"],"message":"Could not resolve to a PullRequest with the number of 4530."}]}`))
	})}}
	if _, err := (&Client{Run: gone}).CanMergeAsAdmin(context.Background(), "example", "repo", 4530); !errors.Is(err, ErrNotFound) {
		t.Errorf("a pull request GitHub does not find: err = %v, want ErrNotFound", err)
	}
	if _, err := (&Client{Run: &execx.Fake{}}).CanMergeAsAdmin(context.Background(), "example", "repo", 0); err == nil {
		t.Error("PR number 0 accepted")
	}
}
