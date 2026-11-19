package cli

import (
	"context"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// The matcher the board and the auto-approval's CI gate share
// (store.RequiredRuns) reads a whole workflow by the prefix the
// configuration validates required_checks with.
func TestTheRequiredWorkflowPrefixIsTheConfigs(t *testing.T) {
	if store.RequiredWorkflowPrefix != config.RequiredWorkflowPrefix {
		t.Fatalf("store.RequiredWorkflowPrefix = %q, config.RequiredWorkflowPrefix = %q", store.RequiredWorkflowPrefix, config.RequiredWorkflowPrefix)
	}
}

// Badges match labels whatever the case and leading emoji or symbols.
func TestPRsBadges(t *testing.T) {
	badges := map[string]config.BadgeSpec{"Flagged": {Text: "🚩"}, "schema migration": {Text: "\uf1c0", Color: "yellow"}}
	got := prsBadges([]string{"Bug", "⚠️ Schema Migration", "🚩 Flagged"}, badges)
	if len(got) != 2 || got[0] != (tui.Badge{Label: "🚩 Flagged", Text: "🚩"}) || got[1] != (tui.Badge{Label: "⚠️ Schema Migration", Text: "\uf1c0", Color: "yellow"}) {
		t.Fatalf("badges %+v", got)
	}
	if prsBadges([]string{"Bug"}, badges) != nil || prsBadges([]string{"🚩 Flagged"}, nil) != nil {
		t.Fatal("badges without a match")
	}
}

// The printed CI cell names required checks by their labels, with the
// finished count of a glob that matched several ("ci:passed 3/3"), never the
// raw pattern.
func TestPRsCICellRequired(t *testing.T) {
	ci := &tui.CIInfo{State: "passed", Required: []tui.CheckState{
		{Name: "ci / *", Label: "ci", State: "passed", Done: 3, Total: 3},
		{Name: "Completion", Label: "Completion", State: "missing"},
		{Name: "workflow:Lint", Label: "Lint", State: "pending", Done: 1, Total: 2},
	}}
	if got, want := prsCICell(ci), "ci:passed 3/3, Completion:missing, Lint:pending 1/2"; got != want {
		t.Fatalf("cell = %q, want %q", got, want)
	}
}

// A required check magnum read at a PR's head outside GitHub's rollup (a
// run of the CI workflow started by hand on the PR's branch, whose suite
// no rollup holds: store.KVPRHeadChecks) is the board's as the approval's
// gate reads it: passed, where the rollup alone said it never ran.
func TestTheBoardShowsARequiredCheckReadOutsideTheRollup(t *testing.T) {
	f := newInspFixture(t)
	st := f.store()
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "RO", Owner: "talkable", Name: "talkable", Mode: store.RepoModePool})
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PO", Number: 11992, URL: "u", HeadSHA: "b1", GHState: store.GHOpen,
		InitialState: store.PRIneligible, Identity: "talkable-app", CIState: new(""),
		CI: &store.CIStatus{SHA: "b1", Complete: true, ByWorkflowFile: true, Checks: []store.CheckResult{}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetGitHubRequiredChecks(ctx, "talkable/talkable", store.GitHubRequiredChecks{Branch: "master", Checks: []string{"Completion"},
		Known: true}); err != nil {
		t.Fatal(err)
	}
	required := func() string {
		t.Helper()
		rows, err := prsSource(st, nil, store.BoardFilter{}, nil, f.Ctx.Layout)(ctx)
		if err != nil || len(rows) != 1 || rows[0].CI == nil || len(rows[0].CI.Required) != 1 {
			t.Fatalf("rows = %+v, %v", rows, err)
		}
		return rows[0].CI.Required[0].State
	}
	if got := required(); got != "missing" {
		t.Fatalf("Completion = %q with the rollup alone, want missing", got)
	}
	h := store.HeadChecks{Head: "b1", Reads: []store.HeadCheckRead{{Entry: "Completion", At: time.Now(),
		Runs: []store.CheckResult{{Name: "Completion", State: store.CheckPassed, Workflow: "CI", WorkflowFile: "ci.yml"}}}}}
	if err := st.SetKV(ctx, store.KVPRHeadChecks(res.PR.ID), h.Value()); err != nil {
		t.Fatal(err)
	}
	if got := required(); got != store.CheckPassed {
		t.Fatalf("Completion = %q with the read outside the rollup, want passed", got)
	}
}
