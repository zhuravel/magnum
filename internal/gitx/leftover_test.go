package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// cutAdd leaves at path what a `git worktree add` of fx.clone cut short
// leaves there, in one of the states the probe found (leftover.go): it adds
// the worktree at PR 7's head, writes a file the next add must not keep,
// then takes away what the cut never wrote or what git's cleanup removed.
// It returns the admin folder the add made.
func (fx *fixture) cutAdd(path, state string) string {
	fx.t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fx.t.Fatal(err)
	}
	if err := fx.c.WorktreeAdd(ctx, fx.clone, path, PRRef(7), true, ""); err != nil {
		fx.t.Fatalf("WorktreeAdd: %v", err)
	}
	admin, ok := readLink(filepath.Join(path, ".git"), "gitdir:", path)
	if !ok {
		fx.t.Fatalf("%s/.git names no admin folder", path)
	}
	fx.write(path, "half-written.bin", "part of a file\n")
	if err := os.Remove(filepath.Join(path, "README.md")); err != nil { // part of the files
		fx.t.Fatal(err)
	}
	lock := func() { fx.git(fx.clone, "worktree", "lock", "--reason", "initializing", path) }
	var err error
	switch state {
	case "admin gone": // SIGTERM, then SIGKILL during git's cleanup (the live case)
		err = os.RemoveAll(admin)
	case "locked, the folder there": // SIGKILL during the checkout
		lock()
	case "locked, the folder missing": // the folder of a SIGKILLed add removed by hand
		lock()
		err = os.RemoveAll(path)
	case "locked, the folder empty": // SIGKILL before the checkout wrote a file
		lock()
		if err = os.RemoveAll(path); err == nil {
			err = os.Mkdir(path, 0o755)
		}
	case "admin without gitdir": // git's cleanup killed inside the admin folder
		err = os.Remove(filepath.Join(admin, "gitdir"))
	default:
		fx.t.Fatalf("no state %q", state)
	}
	if err != nil {
		fx.t.Fatal(err)
	}
	return admin
}

// leftoverEvents records ClearInterruptedAdd's events as "phase level: msg".
type leftoverEvents struct {
	mu  sync.Mutex
	got []string
}

func (e *leftoverEvents) add(phase, level, msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, phase+" "+level+": "+msg)
}

func (e *leftoverEvents) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.got)
}

// Every state a cut add leaves its path in, as the probe of git 2.56 found
// them (SIGTERM with git's cleanup cut by SIGKILL; SIGKILL alone, with the
// folder there, removed or empty), and an admin folder with no gitdir file,
// made the next add of the path fail at once ("already exists", "is a
// missing but locked worktree"). ClearInterruptedAdd removes the folder and
// the path's own registration, between a begin and an ok event that name
// the path, its size and its state and never its files, and the next add
// is at the PR's head with none of the leftover's files.
func TestAnAddCutShortInAnyStateNoLongerBlocksTheNextAdd(t *testing.T) {
	for _, state := range []string{"admin gone", "locked, the folder there", "locked, the folder missing",
		"locked, the folder empty", "admin without gitdir"} {
		t.Run(state, func(t *testing.T) {
			fx := newFixture(t)
			ctx := context.Background()
			fx.fetchPR7()
			within := filepath.Join(filepath.Dir(fx.clone), "clone__worktrees")
			path := filepath.Join(within, "pr-7")
			fx.cutAdd(path, state)
			if err := fx.c.WorktreeAdd(ctx, fx.clone, path, PRRef(7), true, ""); err == nil {
				t.Fatal("the add over the leftover worked without the rule: the state is no leftover")
			}
			var ev leftoverEvents
			if err := fx.c.ClearInterruptedAdd(ctx, fx.clone, path, LeftoverOptions{Within: within, Event: ev.add}); err != nil {
				t.Fatalf("ClearInterruptedAdd: %v", err)
			}
			if err := fx.c.WorktreeAdd(ctx, fx.clone, path, PRRef(7), true, ""); err != nil {
				t.Fatalf("the add after the rule: %v", err)
			}
			if head := fx.git(path, "rev-parse", "HEAD"); head != fx.pr {
				t.Fatalf("HEAD = %s, want PR 7's head %s", head, fx.pr)
			}
			if _, err := os.Stat(filepath.Join(path, "half-written.bin")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the leftover's file is still there: %v", err)
			}
			if _, err := os.Stat(filepath.Join(path, "README.md")); err != nil {
				t.Fatalf("the new worktree lacks README.md: %v", err)
			}
			got := ev.list()
			if len(got) != 2 || !strings.HasPrefix(got[0], "begin warn: removing "+path+" (") || !strings.HasPrefix(got[1], "ok info: removed "+path+" (") {
				t.Fatalf("events %q, want a begin and an ok naming %s", got, path)
			}
			for _, e := range got {
				if !strings.Contains(e, " files), which an interrupted worktree add of "+fx.clone+" left: ") || strings.Contains(e, "half-written") {
					t.Fatalf("event %q, want the size, the clone and the state, and no file", e)
				}
			}
		})
	}
}

// A leftover is removed only within the folder its owner owns, never
// outside it: one that is not below LeftoverOptions.Within, or with no
// Within, stays, and the error names it.
func TestALeftoverOutsideItsOwnersFolderStays(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	fx.fetchPR7()
	path := filepath.Join(filepath.Dir(fx.clone), "clone__worktrees", "pr-7")
	fx.cutAdd(path, "admin gone")
	for _, within := range []string{"", filepath.Join(filepath.Dir(fx.clone), "elsewhere"), path} {
		err := fx.c.ClearInterruptedAdd(ctx, fx.clone, path, LeftoverOptions{Within: within})
		if _, ok := errors.AsType[*PathInTheWayError](err); !ok || !strings.Contains(err.Error(), path) {
			t.Fatalf("within %q: err = %v, want the path in the way", within, err)
		}
		if _, err := os.Stat(filepath.Join(path, "half-written.bin")); err != nil {
			t.Fatalf("within %q: the leftover went: %v", within, err)
		}
	}
}

// What no add of the clone's left stays where it is, and the error names
// the path and why: a file, a link to a leftover, a .git that names another
// worktree's admin folder. A worktree git lists and uses, a missing path
// and an empty folder are the caller's: nothing to clear.
func TestWhatNoInterruptedAddLeftStays(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	fx.fetchPR7()
	within := filepath.Join(filepath.Dir(fx.clone), "clone__worktrees")
	other := filepath.Join(within, "pr-8")
	if err := fx.c.WorktreeAdd(ctx, fx.clone, other, PRRef(7), true, ""); err != nil {
		t.Fatal(err)
	}
	cut := filepath.Join(filepath.Dir(fx.clone), "cut")
	fx.cutAdd(cut, "admin gone")
	o := LeftoverOptions{Within: within}
	for _, c := range []struct {
		name, why string
		make      func(path string) error
	}{
		{"a file", "it is not a folder", func(p string) error { return os.WriteFile(p, []byte("x"), 0o644) }},
		{"a link to a leftover", "it is not a folder", func(p string) error { return os.Symlink(cut, p) }},
		{"another worktree's .git", "which is the worktree " + other + "'s", func(p string) error {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			b, err := os.ReadFile(filepath.Join(other, ".git"))
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(p, ".git"), b, 0o644)
		}},
	} {
		path := filepath.Join(within, strings.ReplaceAll(c.name, " ", "-"))
		if err := c.make(path); err != nil {
			t.Fatal(err)
		}
		err := fx.c.ClearInterruptedAdd(ctx, fx.clone, path, o)
		if _, ok := errors.AsType[*PathInTheWayError](err); !ok || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), c.why) {
			t.Fatalf("%s: err = %v, want %s in the way: %s", c.name, err, path, c.why)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("%s went: %v", c.name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cut, "half-written.bin")); err != nil {
		t.Fatalf("the leftover the link names went: %v", err)
	}
	empty := filepath.Join(within, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{other, filepath.Join(within, "missing"), empty} {
		if err := fx.c.ClearInterruptedAdd(ctx, fx.clone, path, o); err != nil {
			t.Fatalf("%s: %v, want nothing to clear", path, err)
		}
	}
	if head := fx.git(other, "rev-parse", "HEAD"); head != fx.pr {
		t.Fatalf("the listed worktree is at %s", head)
	}
	if err := fx.c.WorktreeAdd(ctx, fx.clone, empty, PRRef(7), true, ""); err != nil {
		t.Fatalf("the add into an empty folder: %v", err)
	}
}

// One `git worktree add` of a watched repository with 600 MB of images took
// about 4 minutes on a busy machine, and several at once ran past the
// worktree commands' 5 minutes: the add has its own limit, 20 minutes,
// while the switches, resets and diffs in a worktree keep 5.
func TestAWorktreeAddHasItsOwnLongerLimit(t *testing.T) {
	fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}}}}
	c := New(fake)
	ctx := context.Background()
	clone, wt := t.TempDir(), filepath.Join(t.TempDir(), "pr-7")
	if err := c.WorktreeAdd(ctx, clone, wt, PRRef(7), true, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.SwitchDetach(ctx, wt, PRRef(7)); err != nil {
		t.Fatal(err)
	}
	if err := c.WorktreeRemove(ctx, clone, wt, true); err != nil {
		t.Fatal(err)
	}
	limits := map[string]time.Duration{}
	for _, cmd := range fake.Calls {
		f := strings.Fields(cmd.Label) // git worktree add <path> <ref>, git switch --detach <ref>, …
		limits[f[1]+" "+f[2]] = cmd.Timeout
	}
	want := map[string]time.Duration{"worktree add": 20 * time.Minute, "switch --detach": 5 * time.Minute, "worktree remove": 5 * time.Minute}
	for k, v := range want {
		if limits[k] != v {
			t.Fatalf("limits %v, want %v", limits, want)
		}
	}
}

// The adds of one main clone run one at a time, in every process of
// magnum's (a lock file in the clone's git folder), so several no longer
// share a busy disk past their limit; an add of another clone does not
// wait for them.
func TestTheAddsOfOneCloneRunOneAtATime(t *testing.T) {
	started := map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{}), "c": make(chan struct{})}
	release := map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{}), "c": make(chan struct{})}
	fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		name := filepath.Base(c.Args[len(c.Args)-2])
		close(started[name])
		<-release[name]
		return execx.Result{}, nil
	}}}}
	c := New(fake)
	ctx := context.Background()
	one, two := t.TempDir(), t.TempDir()
	for _, clone := range []string{one, two} {
		if err := os.Mkdir(filepath.Join(clone, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	errs := make(chan error, 3)
	add := func(clone, name string) {
		errs <- c.WorktreeAdd(ctx, clone, filepath.Join(t.TempDir(), name), "HEAD", true, "")
	}
	waitFor := func(name string) {
		t.Helper()
		select {
		case <-started[name]:
		case <-time.After(10 * time.Second):
			t.Fatalf("add %s never started", name)
		}
	}
	go add(one, "a")
	waitFor("a")
	go add(one, "b")
	go add(two, "c")
	waitFor("c") // another clone's add runs beside a
	select {
	case <-started["b"]:
		t.Fatal("a second add of the clone started while the first ran")
	case <-time.After(500 * time.Millisecond):
	}
	close(release["a"])
	waitFor("b")
	close(release["b"])
	close(release["c"])
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// The learn gate's worktree of the base is discarded before each gate,
// whatever a gate cut short left: an add a SIGKILL cut left it registered
// and locked as initializing, which a remove with one --force refuses and a
// prune keeps, so git refused the next add ("is a missing but locked
// worktree"). WorktreeDiscard removes that registration of its own dir,
// its folder there or not, and keeps another locked one.
func TestWorktreeDiscardClearsItsDirsInterruptedAdd(t *testing.T) {
	for _, state := range []string{"locked, the folder there", "locked, the folder missing"} {
		t.Run(state, func(t *testing.T) {
			fx := newFixture(t)
			ctx := context.Background()
			fx.fetchPR7()
			root := filepath.Join(filepath.Dir(fx.clone), "wt")
			dir := filepath.Join(root, "gate-base")
			fx.cutAdd(dir, state)
			kept := filepath.Join(root, "kept")
			if err := fx.c.WorktreeAdd(ctx, fx.clone, kept, PRRef(7), true, ""); err != nil {
				t.Fatal(err)
			}
			fx.git(fx.clone, "worktree", "lock", "--reason", "initializing", kept)
			if err := fx.c.WorktreeDiscard(ctx, fx.clone, root, dir); err != nil {
				t.Fatalf("WorktreeDiscard: %v", err)
			}
			if err := fx.c.WorktreeAdd(ctx, fx.clone, dir, PRRef(7), true, ""); err != nil {
				t.Fatalf("the add after the discard: %v", err)
			}
			list, err := fx.c.WorktreeList(ctx, fx.clone)
			if err != nil {
				t.Fatal(err)
			}
			if w, ok := FindWorktree(list, kept); !ok || !AddInterrupted(w) {
				t.Fatalf("the other locked worktree = %+v, %v; want it kept", w, ok)
			}
		})
	}
}
