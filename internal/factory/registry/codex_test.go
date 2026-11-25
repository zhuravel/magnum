package registry_test

import (
	"testing"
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
