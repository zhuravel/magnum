package factoryread

import (
	"errors"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
)

// The rows of the factory's agents store that hold a PR's sessions are those
// of every task tied to it, by its link or its PR work, and of its PR
// work's fixers: the review side's gate reads them before a Codex session
// of the PR starts or gets a text. Another PR's rows are not among them.
func TestWorkNodesAreTheRowsOfEveryTaskAndFixOfThePR(t *testing.T) {
	path := fixture(t, task("1"), task("2"), task("3"),
		link("1", "talkable/talkable", "900011", opened, approved),
		link("3", "talkable/talkable", "900012", opened, approved),
		`INSERT INTO pr_work (id, repo, number, task_id, created_at, updated_at) VALUES (5, 'talkable/talkable', 900011, 2, '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`,
		`INSERT INTO pr_work (id, repo, number, created_at, updated_at) VALUES (7, 'talkable/talkable', 900012, '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`)
	got, err := WorkNodes(t.Context(), layoutOf(path), "Talkable/Talkable", 900011)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"factory:task:1", "factory:liaison:1", "factory:task:2", "factory:liaison:2", "factory:fix:5"}
	if !slices.Equal(got, want) {
		t.Fatalf("WorkNodes = %q, want %q", got, want)
	}
	if got, err := WorkNodes(t.Context(), layoutOf(path), "talkable/talkable", 900099); err != nil || len(got) != 0 {
		t.Fatalf("WorkNodes of a PR the factory never touched = %q, %v; want none", got, err)
	}
	if _, err := WorkNodes(t.Context(), paths.Layout{Home: t.TempDir()}, "talkable/talkable", 900011); !errors.Is(err, ErrNoRegistry) {
		t.Fatalf("WorkNodes with no factory.db = %v, want ErrNoRegistry", err)
	}
}
