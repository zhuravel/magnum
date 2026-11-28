package registry_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// A codex_mark the factory cannot parse is a mark of Codex still, as a
// Codex flag record that cannot be read is a flag (the account's rule
// fails closed): the PR's work reads it so (PRWorkOf, CodexMarked), so
// Codex stays off the PR's work.
func TestACodexMarkThatDoesNotParseIsACodexMark(t *testing.T) {
	t.Parallel()
	r, _ := openAt(t)
	ctx := t.Context()
	w, err := r.EnsurePRWork(ctx, "example/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.DBForTest().ExecContext(ctx, "UPDATE pr_work SET codex_mark = '{not json' WHERE id = ?", w.ID); err != nil {
		t.Fatal(err)
	}
	got, err := r.PRWorkOf(ctx, "example/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.CodexMark == nil || got.CodexMark.Kind != "codex" {
		t.Fatalf("a codex_mark that does not parse reads as %+v, want a mark of Codex", got.CodexMark)
	}
	marked, err := r.CodexMarked(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(marked) != 1 || marked[0].ID != w.ID || marked[0].CodexMark == nil || marked[0].CodexMark.Kind != "codex" {
		t.Fatalf("CodexMarked = %+v, want the row marked for Codex", marked)
	}
}

// UnmarkedTaskPRs lists the PR of every task Codex may still work on, in
// any state: a stopped task's PR stays open, and a done or stopped task a
// stack links to another reaches it with its mark (the review of
// 956779fc, P1). A marked task is left out.
func TestUnmarkedTaskPRsListTheTasksOfEveryState(t *testing.T) {
	t.Parallel()
	r, _ := openAt(t)
	ctx := t.Context()
	want := map[string]int{}
	for i, state := range []string{registry.TaskActive, registry.TaskPublished, registry.TaskStopped, registry.TaskDone, "marked"} {
		task := createTask(t, r, fmt.Sprintf("PR-%d", 12700+i))
		number := 70 + i
		if err := r.LinkPR(ctx, registry.PRLink{TaskID: task.ID, Repo: "example/app", Number: number, Branch: task.JiraKey}); err != nil {
			t.Fatal(err)
		}
		to := state
		if state == "marked" {
			to = registry.TaskPublished
		}
		if err := r.TransitionTask(ctx, task.ID, nil, to, func(u *registry.TaskUpdate) { u.Set("codex_never", state == "marked") }); err != nil {
			t.Fatal(err)
		}
		if state != "marked" {
			want[state] = number
		}
	}
	got, err := r.UnmarkedTaskPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var numbers []int
	for _, p := range got {
		numbers = append(numbers, p.Number)
	}
	if len(got) != len(want) {
		t.Fatalf("UnmarkedTaskPRs = %+v, want the PRs %v of an active, a published, a stopped and a done task", got, want)
	}
	for state, n := range want {
		if !slices.Contains(numbers, n) {
			t.Errorf("UnmarkedTaskPRs = %v, want the %s task's PR #%d", numbers, state, n)
		}
	}
}
