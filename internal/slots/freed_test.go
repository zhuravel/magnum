package slots

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// otherRow writes the row of a slot of another repository at path: two
// repositories whose clones map to one main clone (both watches' clone_root
// is ~/Projects) name their per-PR worktrees alike.
func (f *perPRFixture) otherRow(t *testing.T, path, state string) store.Slot {
	t.Helper()
	sl, err := f.h.st.CreateSlot(f.h.ctx, store.Slot{Name: PRSlotName("example/widget", 7), RepoFullName: "example/widget",
		Kind: store.SlotKindPerPR, Path: path, MainClone: f.main, State: state})
	if err != nil {
		t.Fatal(err)
	}
	return sl
}

// pathEvents are the kinds and messages of slot name's slot.path_* events, in
// order.
func (h *harness) pathEvents(name string) []string {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, "slot:"+name, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	slices.SortFunc(evs, func(a, b store.Event) int { return int(a.ID - b.ID) })
	var out []string
	for _, e := range evs {
		if strings.HasPrefix(e.Kind, "slot.path_") {
			out = append(out, e.Kind+": "+e.Message)
		}
	}
	return out
}

// The switch day's sandbox trial: a removed per-PR row of another repository
// held the path a new PR's worktree needs (slots.path is unique), and every
// round's setup failed with "belongs to another slot" until someone edited the
// registry. The removed row now gives its path up: it keeps its name and its
// state, its path moves to one that names the old path and is no path magnum
// acts on, and the new worktree is made there.
func TestARemovedSlotOfAnotherRepositoryGivesItsPathToANewWorktree(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	path := PRWorktreePath(f.main, 7)
	old := f.otherRow(t, path, store.SlotRemoved)

	sl, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	if err != nil {
		t.Fatalf("CreatePRWorktree: %v", err)
	}
	if sl.Path != path || sl.State != store.SlotClaimed || sl.Name != "zhuravel/widget#7" {
		t.Fatalf("slot = %+v", sl)
	}
	got, err := h.st.SlotByID(h.ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != old.Name || got.State != store.SlotRemoved || got.RepoFullName != "example/widget" || got.MainClone != f.main {
		t.Fatalf("old row = %+v", got)
	}
	if got.Path == path || filepath.IsAbs(got.Path) || !strings.Contains(got.Path, path) {
		t.Fatalf("old row's path = %q: want it off %s, not absolute, naming the old path", got.Path, path)
	}
	evs := h.pathEvents("zhuravel/widget#7")
	if len(evs) != 2 || !strings.HasPrefix(evs[0], "slot.path_free_begin: ") || !strings.HasPrefix(evs[1], "slot.path_freed: ") {
		t.Fatalf("events = %q, want a begin and an ok", evs)
	}
	for _, e := range evs {
		if !strings.Contains(e, "example/widget#7") || !strings.Contains(e, "zhuravel/widget#7") || !strings.Contains(e, path) {
			t.Errorf("event %q does not name both slots and the path", e)
		}
	}
}

// Only a removed row gives its path up. One in any other state may hold its
// PR, its databases or a directory that its removal must see; the refusal
// names it and its state, so you know what holds the path, and nothing moves.
func TestALiveSlotOfAnotherRepositoryKeepsItsPath(t *testing.T) {
	for _, state := range []string{store.SlotBusy, store.SlotHeld, store.SlotClaimed, store.SlotFree, store.SlotProvisioning,
		store.SlotRemoving, store.SlotLost, store.SlotBroken} {
		t.Run(state, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			path := PRWorktreePath(f.main, 7)
			old := f.otherRow(t, path, state)

			_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
			if !errors.Is(err, store.ErrConflict) {
				t.Fatalf("err = %v, want ErrConflict", err)
			}
			if msg := err.Error(); !strings.Contains(msg, "example/widget#7") || !strings.Contains(msg, "which is "+state) {
				t.Fatalf("err = %q: want the slot that holds the path and its state", msg)
			}
			if got, _ := h.st.SlotByID(h.ctx, old.ID); got.Path != path || got.State != state {
				t.Fatalf("old row = %+v", got)
			}
			if _, err := h.st.SlotByName(h.ctx, "zhuravel/widget#7"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("new row: %v, want none", err)
			}
			h.wantNoGit(t, "worktree", "add")
			if evs := h.pathEvents("zhuravel/widget#7"); len(evs) != 0 {
				t.Fatalf("events = %q", evs)
			}
		})
	}
}

// A removed row whose path holds a directory keeps it: the directory may be
// its leftover or a person's, and is never taken. The refusal says to move it
// away.
func TestARemovedSlotWhosePathIsStillOnDiskKeepsIt(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	path := PRWorktreePath(f.main, 7)
	old := f.otherRow(t, path, store.SlotRemoved)
	writeFile(t, filepath.Join(path, "notes.txt"), "a person's\n")

	_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	if !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "example/widget#7") ||
		!strings.Contains(err.Error(), "still on disk: move it away") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := h.st.SlotByID(h.ctx, old.ID); got.Path != path || got.State != store.SlotRemoved {
		t.Fatalf("old row = %+v", got)
	}
	if b, err := os.ReadFile(filepath.Join(path, "notes.txt")); err != nil || string(b) != "a person's\n" {
		t.Fatalf("notes.txt = %q, %v", b, err)
	}
	h.wantNoGit(t, "worktree", "add")
}

// A row the freeing moved off acts on nothing: its removal is a no-op that
// runs no git, the new worktree stays, and its path is not absolute, so no
// git command or file operation of magnum's can reach a directory through it.
func TestAFreedRowActsOnNothing(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	path := PRWorktreePath(f.main, 7)
	old := f.otherRow(t, path, store.SlotRemoved)
	if _, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7); err != nil {
		t.Fatalf("CreatePRWorktree: %v", err)
	}
	freed, err := h.st.SlotByID(h.ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(freed.Path) || !IsFreedPath(freed.Path) {
		t.Fatalf("freed path = %q: want a FreedPath, never absolute", freed.Path)
	}
	h.run.reset()
	if err := h.m.RemovePRWorktree(h.ctx, freed, true); err != nil {
		t.Fatalf("RemovePRWorktree: %v", err)
	}
	if err := h.m.Remove(h.ctx, freed, h.pool, true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	h.wantNoGit(t)
	if err := h.m.git.WorktreeRemove(h.ctx, f.main, freed.Path, true); err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatalf("git worktree remove of the freed path: %v, want refused", err)
	}
	if head := gitT(t, path, "rev-parse", "HEAD"); head != f.sha7 {
		t.Fatalf("the new worktree's HEAD = %s", head)
	}
	if got, _ := h.st.SlotByID(h.ctx, freed.ID); got.State != store.SlotRemoved || got.Path != freed.Path {
		t.Fatalf("freed row = %+v", got)
	}
}

// The pool's twin: a pool whose slot_name changed leaves removed rows of the
// old name at the paths its new slots take.
func TestARemovedPoolSlotOfAnotherNameGivesItsPathToANewSlot(t *testing.T) {
	h := newHarness(t)
	path := h.pool.Path(1)
	name := "old-review1"
	old, err := h.st.CreateSlot(h.ctx, store.Slot{Name: name, RepoFullName: h.pool.Repo, Kind: store.SlotKindPool, Path: path,
		MainClone: h.main, PlaceholderBranch: &name, State: store.SlotRemoved})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.m.ProvisionPool(h.ctx, h.pool, 1); err != nil {
		t.Fatalf("ProvisionPool: %v", err)
	}
	if sl := h.slot("review1"); sl.Path != path || sl.State != store.SlotFree {
		t.Fatalf("review1 = %+v", sl)
	}
	got, err := h.st.SlotByID(h.ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != name || got.State != store.SlotRemoved || got.Path == path || filepath.IsAbs(got.Path) || !strings.Contains(got.Path, path) {
		t.Fatalf("old row = %+v", got)
	}
	if evs := h.pathEvents("review1"); len(evs) != 2 || !strings.Contains(evs[1], name) || !strings.Contains(evs[1], "review1") {
		t.Fatalf("events = %q", evs)
	}
}

// The pool's twin keeps a live row's path, naming the row and its state.
func TestALivePoolSlotOfAnotherNameKeepsItsPath(t *testing.T) {
	h := newHarness(t)
	path := h.pool.Path(1)
	name := "old-review1"
	if _, err := h.st.CreateSlot(h.ctx, store.Slot{Name: name, RepoFullName: h.pool.Repo, Kind: store.SlotKindPool, Path: path,
		MainClone: h.main, PlaceholderBranch: &name, State: store.SlotLost}); err != nil {
		t.Fatal(err)
	}
	err := h.m.ProvisionPool(h.ctx, h.pool, 1)
	if !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "which is lost") {
		t.Fatalf("err = %v", err)
	}
	if got := h.slot(name); got.Path != path {
		t.Fatalf("old row = %+v", got)
	}
}
