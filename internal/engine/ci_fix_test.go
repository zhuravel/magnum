package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// ciBaseSHA is the base's commit the CI fix tests' base reads decide on.
var ciBaseSHA = strings.Repeat("c0", 20)

// completionRequired is GitHub's list of talkable's required checks.
var completionRequired = store.RequiredChecks{Checks: []string{"Completion"}, Source: store.RequiredFromGitHub}

// ciFailedFacts are idleFacts whose head failed the required check
// Completion (of ci.yml), and whose base ran it green at ciBaseSHA: a CI
// fix may start.
func ciFailedFacts() openFacts {
	f := idleFacts()
	f.PR.CI = &store.CIStatus{SHA: fixHead, Complete: true, ByWorkflowFile: true, Checks: []store.CheckResult{
		{Name: "Completion", Workflow: "CI", WorkflowFile: "ci.yml", State: store.CheckFailed, At: openNow.Add(-40 * time.Minute)}}}
	f.CI = openCIOf(f.PR, completionRequired, false, nil)
	f.CIFix = ciFixFacts{On: true, Base: ciBasePassed, BaseSHA: ciBaseSHA, BaseName: "main"}
	return f
}

// wantNeedsCI fails unless v needs you for the PR's failed CI alone (kind
// ci, the words a failed check's: " failed at ", never " did not run at ").
func wantNeedsCI(t *testing.T, v OpenVerdict, work []openItem, why string) {
	t.Helper()
	wantVerdict(t, v, OpenNeedsYou, why)
	if len(work) != 0 || len(v.Needs) != 1 || v.Needs[0].Kind != "ci" || !strings.Contains(v.Why, " failed at ") || strings.Contains(v.Why, " did not run at ") {
		t.Errorf("work %v, needs %+v, why %q: want the PR's failed CI alone", work, v.Needs, v.Why)
	}
}

// The CI fix's pure tests moved into fixwork's ci_fix_test.go under their
// names with the factory's look (T4d.4); the fixtures above serve this
// file's test and fix_ci_test.go's. This one stays: it pins the engine's
// CIConfigPath, the rule `magnum push --ci` (cli/push.go) reads.

// One rule names the CI config a CI fix never changes, for the look's
// refusal and for `magnum push --ci`, in any case, at the checkout's root.
func TestCIConfigPathIsTheLooksAndThePushsOneRule(t *testing.T) {
	for p, want := range map[string]bool{".github/workflows/ci.yml": true, ".github/actions/setup/action.yml": true,
		".github/bin/rspec-shard": true, ".GitHub/BIN/rspec-shard": true, "lib/action.yml": true, "app/models/offer.rb": false,
		"docs/.github/bin/x": false, ".github/CODEOWNERS": false} {
		if got := CIConfigPath(p); got != want {
			t.Errorf("CIConfigPath(%q) = %v, want %v", p, got, want)
		}
	}
}
