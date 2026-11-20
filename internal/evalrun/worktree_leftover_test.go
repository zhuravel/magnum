package evalrun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
)

// A case's worktree has one path for every replay of the case. An add of
// it cut short left a folder whose .git names the clone's admin folder that
// git's own cleanup removed: git removes no such folder ("is not a working
// tree") and adds over none, so every later replay of the case failed at
// its preparation. The replay clears it by the adds' rule, says so in its
// progress, and prepares the case.
func TestACaseWorktreeAnAddCutShortLeftNoLongerFailsItsReplay(t *testing.T) {
	f := newPrepFixture(t)
	o := f.options()
	wt := caseWorktree(f.d, o, "task-1-round-1")
	if err := os.MkdirAll(filepath.Join(f.clone, ".git", "worktrees"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(f.clone, ".git", "worktrees", "task-1-round-1")+"\n")
	writeFile(t, filepath.Join(wt, "half-written.bin"), "part of a file\n")
	f.git.Rules = append([]execx.Rule{{Prefix: []string{"git", "-C", f.clone, "worktree", "remove"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if fsx.Exists(filepath.Join(wt, "half-written.bin")) { // git's answer for the leftover
			return execx.Result{Code: 128}, fmt.Errorf("fatal: '%s' is not a working tree", wt)
		}
		f.h.step("worktree remove")
		return execx.Result{}, os.RemoveAll(c.Args[len(c.Args)-1])
	}}}, f.git.Rules...)
	var mu sync.Mutex
	var said []string
	f.d.Progress = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(format, args...))
	}
	f.d.Warn = f.d.Progress
	cr := RunCase(context.Background(), f.d, localEvalCase(t), o)
	if cr.Score == nil || cr.Error != "" {
		t.Fatalf("case run %+v, want the case replayed", cr)
	}
	if got := f.h.said(); !slices.Contains(got, "worktree add") || !slices.Contains(got, "round") {
		t.Fatalf("steps %q, want the worktree added and the round run", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"removing " + wt + " (", "removed " + wt + " ("} {
		if !slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, want) }) {
			t.Fatalf("progress %q, want a line that starts %q", said, want)
		}
	}
	if fsx.Exists(filepath.Join(wt, "half-written.bin")) {
		t.Fatal("the leftover's file is still there")
	}
}
