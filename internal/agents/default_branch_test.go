package agents

import (
	"context"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// The default branch of a row whose repository row is shared comes from the
// caller (Deps.DefaultBranch), for an agent's launch and a shell role's line
// alike: a PR on main of a main-based repository compares with its own base,
// and one stacked on another PR's branch there with origin/main. An empty
// answer keeps the repository row's.
func TestAStartTakesTheDefaultBranchOfTheRowsRepository(t *testing.T) {
	for name, c := range map[string]struct {
		base, def   string
		start, line string // what the launch and the line compare with
	}{
		"on main":    {"main", "main", "origin/main", projectMergeBase},
		"stacked":    {"feature-a", "main", "origin/main", "origin/main"},
		"no answer":  {"main", "", "origin/master", "origin/master"},
		"on master":  {"master", "master", "origin/master", projectMergeBase},
		"not stated": {"", "main", "origin/main", projectMergeBase},
	} {
		t.Run(name, func(t *testing.T) {
			e, dir, ws := projectEnv(t, map[string]string{".claude/settings.json": "{}", ".codex/config.toml": "model = \"x\"\n"}, nil, nil)
			up, err := e.st.UpsertPRFromGitHub(e.ctx, store.GitHubPR{RepoID: e.pr.RepoID, NodeID: "PR_11920", Number: e.pr.Number, URL: e.pr.URL,
				HeadSHA: e.pr.HeadSHA, GHState: store.GHOpen, BaseRef: &c.base, Identity: e.pr.Identity})
			if err != nil {
				t.Fatal(err)
			}
			e.pr = up.PR
			e.m.d.DefaultBranch = func(_ context.Context, pr store.PR) string {
				if pr.ID != e.pr.ID {
					t.Errorf("the default branch of row %d was asked, want %d's", pr.ID, e.pr.ID)
				}
				return c.def
			}
			if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil {
				t.Fatal(err)
			}
			d := ShellData{BaseRef: "origin/" + c.base, BaseSHA: projectMergeBase, HeadSHA: projectHead,
				ReportPath: "/r/codex.md", Marker: DoneMarker("r-1"), Checkout: dir}
			if _, err := e.m.ShellLine(e.ctx, e.pr.ID, e.spec(RoleCodexReview), d); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, call := range e.run.CallsWithPrefix("git", "-C", dir, "merge-base") {
				got = append(got, call.Args[len(call.Args)-1])
			}
			if want := []string{c.start, c.line}; !slices.Equal(got, want) {
				t.Errorf("the launch and the line compared with %v, want %v", got, want)
			}
		})
	}
}
