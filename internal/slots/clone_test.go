package slots

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/dblock"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
)

// cloneGate answers the code's `git clone` (either transport) as git does:
// a destination that holds files is refused, else the widget main clone is
// copied there. Each clone says it began on entered; the first waits for
// release before it copies, and fail, while it holds, makes the clone write
// part of its folder and fail.
type cloneGate struct {
	entered chan string
	release chan struct{}
	mu      sync.Mutex
	n       int
	fail    bool
}

// gateClones routes the fixture's clones through a new cloneGate.
func (f *perPRFixture) gateClones(t *testing.T) *cloneGate {
	t.Helper()
	g := &cloneGate{entered: make(chan string, 8), release: make(chan struct{})}
	fx := fixtures(t).widget
	prev := f.h.run.fakeGit
	f.h.run.fakeGit = func(c execx.Cmd) bool { return isClone(c) || prev != nil && prev(c) }
	clone := func(c execx.Cmd) (execx.Result, error) {
		dest := c.Args[len(c.Args)-1]
		g.mu.Lock()
		g.n++
		first, fail := g.n == 1, g.fail
		g.mu.Unlock()
		g.entered <- dest
		if first {
			<-g.release
		}
		if entries, err := os.ReadDir(dest); err == nil && len(entries) > 0 {
			return execx.Result{Code: 128}, &execx.ExitError{Cmd: c, Code: 128,
				Stderr: "fatal: destination path '" + dest + "' already exists and is not an empty directory."}
		}
		if fail { // the network went away halfway: git leaves what it fetched
			if err := os.MkdirAll(filepath.Join(dest, ".git", "objects", "pack"), 0o755); err != nil {
				return execx.Result{}, err
			}
			if err := os.WriteFile(filepath.Join(dest, ".git", "objects", "pack", "tmp_pack_1"), []byte("half"), 0o644); err != nil {
				return execx.Result{}, err
			}
			return execx.Result{Code: 128}, &execx.ExitError{Cmd: c, Code: 128, Stderr: "fatal: the remote end hung up unexpectedly"}
		}
		return execx.Result{}, copyTree(fx.main, dest)
	}
	f.h.fake.Rules = append(f.h.fake.Rules,
		execx.Rule{Prefix: httpsClone, Fn: clone},
		execx.Rule{Prefix: []string{"git", "clone"}, Fn: clone})
	return g
}

// open lets every clone run at once (the first included), failing while
// fail.
func (g *cloneGate) open(fail bool) {
	g.mu.Lock()
	g.fail = fail
	g.mu.Unlock()
	close(g.release)
}

// originReads are the reads of dir's origin the code ran.
func (h *harness) originReads(dir string) int {
	n := 0
	for _, c := range h.run.gitCalls("remote", "get-url") {
		if len(c.Args) > 1 && c.Args[1] == dir {
			n++
		}
	}
	return n
}

// Two clone steps of one path at once make one clone, and the second checks
// it (MC1): the second waits on the path's lock while the first clones, then
// finds the clone the first renamed into place and runs CheckClone on it,
// cloning nothing. Mutant: no lock (the second clones too, over the first's
// folder).
func TestTwoCloneStepsOfOnePathMakeOneClone(t *testing.T) {
	f := newPerPR(t, false)
	h := f.h
	g := f.gateClones(t)
	errs := make(chan error, 2)
	go func() { errs <- h.m.ensureClone(h.ctx, f.cloneRt, "zhuravel/widget", f.main) }()
	if dest := <-g.entered; dest != cloningPath(f.main) {
		t.Fatalf("the first clone runs in %s, want %s", dest, cloningPath(f.main))
	}
	go func() { errs <- h.m.ensureClone(h.ctx, f.cloneRt, "zhuravel/widget", f.main) }()
	select {
	case dest := <-g.entered:
		t.Fatalf("a second clone into %s began while the first ran", dest)
	case <-time.After(time.Second):
	}
	if n := h.originReads(f.main); n != 0 {
		t.Fatalf("%d reads of the origin of %s while the first clone runs, want none", n, f.main)
	}
	g.open(false)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("a clone step: %v", err)
		}
	}
	if n := len(h.cloneCalls()); n != 1 {
		t.Fatalf("%d clones of one path, want one", n)
	}
	if n := h.originReads(f.main); n != 1 {
		t.Errorf("%d reads of the origin of %s, want the second step's check of the clone", n, f.main)
	}
	f.wantClonedInPlace(t)
}

// A clone that fails halfway leaves nothing at the path (MC2): it runs in a
// folder of its own, removed when it fails, and the next try clones. A kill
// leaves that folder behind (nothing removes it then): the next try under
// the lock removes it and clones. Mutant: a direct clone into the path,
// which leaves the partial folder there for CheckClone to refuse for good.
func TestACloneThatFailsHalfwayLeavesNothingAtItsPath(t *testing.T) {
	f := newPerPR(t, false)
	h := f.h
	g := f.gateClones(t)
	g.open(true)
	err := h.m.ensureClone(h.ctx, f.cloneRt, "zhuravel/widget", f.main)
	if err == nil {
		t.Fatal("a clone that failed halfway succeeded")
	}
	for _, p := range []string{f.main, cloningPath(f.main), filepath.Join(f.cloneRt, cloningDir)} {
		if fsx.Exists(p) {
			t.Errorf("%s left after a clone that failed halfway", p)
		}
	}

	// A clone the daemon's kill cut short left its folder; the next clone
	// removes it, and only it.
	writeFile(t, filepath.Join(cloningPath(f.main), ".git", "objects", "pack", "tmp_pack_2"), "half")
	writeFile(t, filepath.Join(f.cloneRt, "notes.txt"), "yours\n")
	g.mu.Lock()
	g.fail = false
	g.mu.Unlock()
	if err := h.m.ensureClone(h.ctx, f.cloneRt, "zhuravel/widget", f.main); err != nil {
		t.Fatalf("the clone after a killed one: %v", err)
	}
	f.wantClonedInPlace(t)
	if fsx.Exists(filepath.Join(f.main, ".git", "objects", "pack", "tmp_pack_2")) {
		t.Error("the killed clone's leftover is in the clone")
	}
	if !fsx.Exists(filepath.Join(f.cloneRt, "notes.txt")) {
		t.Error("the clone step removed a file of the clone_root that was not its leftover")
	}
}

// A clone step into a clone_root that is not there yet makes it (0750, as
// git's clone made the clone_root before the step cloned in a folder of its
// own) and clones (P3-1 of the review of manualclone). Mutant: the MkdirAll
// cut (the clone_root cannot be opened, and every first clone fails).
func TestACloneStepIntoAMissingCloneRootMakesItAndClones(t *testing.T) {
	f := newPerPR(t, false)
	h := f.h
	f.fakeClone(t)
	if err := os.Remove(f.cloneRt); err != nil {
		t.Fatal(err)
	}
	if err := h.m.TryClone(h.ctx, f.watch, "zhuravel/widget", f.main); err != nil {
		t.Fatalf("a clone into a missing clone_root: %v", err)
	}
	f.wantClonedInPlace(t)
	info, err := os.Stat(f.cloneRt)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o750 {
		t.Fatalf("the clone_root = %v, %v; want a folder of mode 0750", info, err)
	}
	if n := len(h.cloneCalls()); n != 1 {
		t.Fatalf("%d clones, want one", n)
	}
}

// The factory's clone step never waits on another (MC1): a lock another
// clone step holds is *CloneBusy at once, naming who clones where, and
// nothing is cloned or written at the path. Mutant: TryClone waits for the
// lock (it ends with the test's deadline, not a wait).
func TestTryCloneOnALockAnotherHoldsIsAWaitAtOnce(t *testing.T) {
	f := newPerPR(t, false)
	h := f.h
	g := f.gateClones(t)
	g.open(false)
	lock, err := dblock.Acquire(h.ctx, h.layout.CloneLock(f.main), dblock.Holder{Role: "magnum", Command: "clone zhuravel/widget", PID: os.Getpid()}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	err = h.m.TryClone(ctx, f.watch, "zhuravel/widget", f.main)
	busy, ok := errors.AsType[*CloneBusy](err)
	if !ok || busy.By != "magnum" || busy.Path != f.main || busy.Error() != "magnum clones zhuravel/widget into "+f.main+" now" {
		t.Fatalf("TryClone under another's lock = %v, want *CloneBusy naming magnum", err)
	}
	if n := len(h.cloneCalls()); n != 0 || fsx.Exists(f.main) || fsx.Exists(cloningPath(f.main)) {
		t.Fatalf("%d clones, and the path or its clone's folder written, under another's lock", n)
	}
	lock.Release()
	if err := h.m.TryClone(h.ctx, f.watch, "zhuravel/widget", f.main); err != nil {
		t.Fatalf("TryClone once the lock is free: %v", err)
	}
	f.wantClonedInPlace(t)
	holder, _ := dblock.ReadHolder(h.layout.CloneLock(f.main))
	if holder != (dblock.Holder{}) {
		t.Errorf("the lock still names %+v after the clone", holder)
	}
	clones := h.cloneCalls()
	if len(clones) != 1 || !slices.Contains(clones[0].Args, "credential.helper=!gh auth git-credential") || !gitx.IsRepo(f.main) {
		t.Fatalf("clones %+v, want one through gh as magnum's review clones", clones)
	}
}
