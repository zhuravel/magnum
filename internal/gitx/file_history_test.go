package gitx

import (
	"context"
	"reflect"
	"testing"
)

// FileHistory lists a file's changes along the PR's own line of commits: a
// merge of the base is one commit with all it brought into the file, a
// commit that leaves the file alone has no status, and a commit that a force
// push took away has no history.
func TestRealFileHistoryFollowsAFileAlongThePRsCommits(t *testing.T) {
	fx := newFixture(t)
	dir := fx.origin
	history := func(from, to, path string) ([]FileCommit, bool) {
		t.Helper()
		commits, ok, err := fx.c.FileHistory(context.Background(), dir, from, to, path)
		if err != nil {
			t.Fatal(err)
		}
		return commits, ok
	}
	fx.commit(dir, "a[1].rb", "1\n2\n3\n4\n", "on main")
	fx.git(dir, "checkout", "--quiet", "-b", "pr8")
	first := fx.commit(dir, "own.rb", "x\n", "first")
	edit := fx.commit(dir, "a[1].rb", "1\n2\n+++ x\n4\n5\n", "edit") // a line that looks like a patch's header
	other := fx.commit(dir, "a1.rb", "y\n", "other")                 // what a[1].rb would match as a glob
	fx.git(dir, "checkout", "--quiet", "main")
	fx.commit(dir, "a[1].rb", "0\n1\n2\n3\n4\n", "main's")
	fx.git(dir, "checkout", "--quiet", "pr8")
	fx.git(dir, "merge", "--quiet", "--no-edit", "main")
	merge := fx.git(dir, "rev-parse", "HEAD")
	fx.git(dir, "rm", "--quiet", "a[1].rb")
	fx.git(dir, "commit", "--quiet", "-m", "gone")
	gone := fx.git(dir, "rev-parse", "HEAD")

	got, ok := history(first, gone, "a[1].rb")
	if !ok || len(got) != 4 {
		t.Fatalf("history = %+v (ok %v), want four commits", got, ok)
	}
	for i := range got {
		if got[i].At.IsZero() {
			t.Errorf("commit %d has no time", i)
		}
	}
	for i, want := range []FileCommit{
		{SHA: edit, Status: 'M', Changes: []LineChange{{Old: Hunk{Start: 3, Count: 1}, New: Hunk{Start: 3, Count: 1}},
			{Old: Hunk{Start: 4, Count: 0}, New: Hunk{Start: 5, Count: 1}}}},
		{SHA: other},
		{SHA: merge, Merge: true, Status: 'M', Changes: []LineChange{{Old: Hunk{Start: 0, Count: 0}, New: Hunk{Start: 1, Count: 1}}}},
		{SHA: gone, Status: 'D', Changes: []LineChange{{Old: Hunk{Start: 1, Count: 6}, New: Hunk{Start: 0, Count: 0}}}},
	} {
		want.At = got[i].At
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("commit %d = %+v, want %+v", i, got[i], want)
		}
	}
	if got, ok := history(gone, gone, "a[1].rb"); !ok || len(got) != 0 {
		t.Errorf("the history from the head itself = %+v (ok %v), want none", got, ok)
	}

	fx.git(dir, "reset", "--quiet", "--hard", first)
	again := fx.commit(dir, "a[1].rb", "1\n", "a force push")
	if _, ok := history(edit, again, "a[1].rb"); ok {
		t.Error("a commit a force push took away has a history")
	}
	if _, ok := history(fx.git(dir, "rev-parse", "main"), merge, "a[1].rb"); ok {
		t.Error("a commit only a merge brought in has a history along the PR's own commits")
	}
}
