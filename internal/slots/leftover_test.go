package slots

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
)

// cutAdd leaves at path what a `git worktree add` of the clone main at ref
// (opts: --detach, or a new branch) that was cut short leaves there, as the
// probe of git 2.56 found it: the worktree with part of its files (README
// gone, a half-written file beside them), then, for "admin gone", its admin
// folder removed (SIGTERM, then SIGKILL during git's own cleanup: the live
// case), for "locked", its admin folder locked as initializing (SIGKILL
// during the checkout), and for "locked, the folder missing", that and its
// folder removed by hand.
func cutAdd(t *testing.T, main, path, state, ref string, opts ...string) {
	t.Helper()
	gitT(t, main, slices.Concat([]string{"worktree", "add", "--quiet"}, opts, []string{path, ref})...)
	writeFile(t, filepath.Join(path, "half-written.bin"), "part of a file\n")
	if err := os.Remove(filepath.Join(path, "README")); err != nil {
		t.Fatal(err)
	}
	dotgit := strings.TrimSpace(readFile(t, filepath.Join(path, ".git")))
	admin := strings.TrimPrefix(dotgit, "gitdir: ")
	var err error
	switch state {
	case "admin gone":
		err = os.RemoveAll(admin)
	case "locked":
		gitT(t, main, "worktree", "lock", "--reason", "initializing", path)
	case "locked, the folder missing":
		gitT(t, main, "worktree", "lock", "--reason", "initializing", path)
		err = os.RemoveAll(path)
	default:
		t.Fatalf("no state %q", state)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// leftoverEvents are slot name's slot.leftover_remove events as "phase:
// message", in order.
func (h *harness) leftoverEvents(name string) []string {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, "slot:"+name, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	slices.SortFunc(evs, func(a, b store.Event) int { return int(a.ID - b.ID) })
	var out []string
	for _, e := range evs {
		if e.Kind == EventLeftoverRemove {
			out = append(out, store.Deref(e.Phase)+": "+e.Message)
		}
	}
	return out
}

// wantLeftoverGone checks that the worktree at path is git's, at head,
// with every file of the commit and none of the leftover's, and that the
// events of slot name say the removal: a begin and an ok naming the path,
// its size and why (state), and none of its files.
func (h *harness) wantLeftoverGone(name, path, head, state string) {
	h.t.Helper()
	if got := gitT(h.t, path, "rev-parse", "HEAD"); got != head {
		h.t.Fatalf("HEAD = %s, want %s", got, head)
	}
	if fsx.Exists(filepath.Join(path, "half-written.bin")) || !fsx.Exists(filepath.Join(path, "README")) {
		h.t.Fatal("the worktree kept the leftover's files")
	}
	if st := gitT(h.t, path, "status", "--porcelain"); st != "" {
		h.t.Fatalf("the worktree is not clean: %q", st)
	}
	evs := h.leftoverEvents(name)
	if len(evs) != 2 || !strings.HasPrefix(evs[0], "begin: removing "+path+" (") || !strings.HasPrefix(evs[1], "ok: removed "+path+" (") {
		h.t.Fatalf("leftover events %q, want a begin and an ok naming %s", evs, path)
	}
	for _, e := range evs {
		if !strings.Contains(e, " files), which an interrupted worktree add of ") || !strings.Contains(e, state) || strings.Contains(e, "half-written") {
			h.t.Fatalf("event %q, want the size and %q, and no file", e, state)
		}
	}
}

// The live case (2026-11-20): the worktree adds of a watched repository
// with 600 MB of images ran past their limit, and execx's SIGTERM, then
// SIGKILL, left each PR's folder half written, with a .git file naming an
// admin folder that git's own cleanup had removed. Every later try failed
// at once ("already exists") until the PR needed you. The per-PR step now
// removes the leftover, with events that say so, and adds the worktree at
// the PR's head.
func TestAWorktreeAddCutShortLeavesNoFolderThatBlocksTheNextAdd(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	path := PRWorktreePath(f.main, 7)
	cutAdd(t, f.main, path, "admin gone", "HEAD", "--detach")
	sl, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	if err != nil {
		t.Fatalf("CreatePRWorktree over the leftover: %v", err)
	}
	if sl.State != store.SlotClaimed || store.Deref(sl.CheckedOutSHA) != f.sha7 {
		t.Fatalf("slot = %s at %s", sl.State, store.Deref(sl.CheckedOutSHA))
	}
	h.wantLeftoverGone(sl.Name, path, f.sha7, "which is gone")
}

// An add a SIGKILL cut (no cleanup) leaves its admin folder locked as
// initializing: git lists the worktree at the PR's head, and the step kept
// it as an earlier try's and verified its HEAD, so the round reviewed a
// half-written checkout; with its folder gone, git refused the add ("is a
// missing but locked worktree"). Both are leftovers now: the folder and the
// path's registration go, and the worktree is added again.
func TestAWorktreeAddKilledDuringItsCheckoutIsAddedAgain(t *testing.T) {
	for _, state := range []string{"locked", "locked, the folder missing"} {
		t.Run(state, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			path := PRWorktreePath(f.main, 7)
			gitT(t, f.main, "fetch", "--quiet", "origin", "refs/pull/7/head:"+gitx.PRRef(7))
			cutAdd(t, f.main, path, state, gitx.PRRef(7), "--detach")
			sl, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
			if err != nil {
				t.Fatalf("CreatePRWorktree over the leftover: %v", err)
			}
			h.wantLeftoverGone(sl.Name, path, f.sha7, "as initializing")
			list := gitT(t, f.main, "worktree", "list", "--porcelain")
			for line := range strings.Lines(list) {
				if strings.HasPrefix(line, "locked") {
					t.Fatalf("git still lists a locked worktree:\n%s", list)
				}
			}
		})
	}
}

// What no add of the clone's left stays where it is: a folder with no .git,
// a clone, and a folder whose .git points at another clone's worktree. The
// step fails, naming the path and what to do, and the next try finds it as
// it was.
func TestAFolderThatIsNoLeftoverStaysAndTheAddSaysWhy(t *testing.T) {
	for _, c := range []struct {
		name, why string
		make      func(t *testing.T, f *perPRFixture, path string)
	}{
		{"no .git", "it has no .git", func(t *testing.T, _ *perPRFixture, path string) {
			t.Helper()
			writeFile(t, filepath.Join(path, "notes.txt"), "mine\n")
		}},
		{"a clone", "its .git is a folder: it is a clone", func(t *testing.T, _ *perPRFixture, path string) {
			t.Helper()
			writeFile(t, filepath.Join(path, "notes.txt"), "mine\n")
			gitT(t, path, "init", "--quiet")
		}},
		{"another clone's worktree", "which is no worktree of", func(t *testing.T, f *perPRFixture, path string) {
			t.Helper()
			other := filepath.Join(f.h.root, "other")
			copyRepo(t, fixtures(t).widget.main, other)
			gitT(t, other, "worktree", "add", "--quiet", "--detach", path, "HEAD")
			writeFile(t, filepath.Join(path, "notes.txt"), "mine\n")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newPerPR(t, true)
			h := f.h
			path := PRWorktreePath(f.main, 7)
			c.make(t, f, path)
			_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
			if _, ok := errors.AsType[*gitx.PathInTheWayError](err); !ok || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), c.why) || !strings.Contains(err.Error(), "move it away or remove it") {
				t.Fatalf("err = %v, want %s in the way: %s, and what to do", err, path, c.why)
			}
			if got := readFile(t, filepath.Join(path, "notes.txt")); got != "mine\n" {
				t.Fatalf("notes.txt = %q", got)
			}
			if evs := h.leftoverEvents(PRSlotName("zhuravel/widget", 7)); len(evs) != 0 {
				t.Fatalf("leftover events %q for a folder that stays", evs)
			}
		})
	}
}

// A worktree a clone-wide prune forgot (its admin folder gone, as with a
// worktree on a volume that was not mounted) looks just like an
// interrupted add's leftover, and may hold someone's work. A file in it
// written later than an add could write after its .git file (the add's
// limit and a minute) keeps it, and the add fails saying so.
func TestALeftoverWithAFileNewerThanAnAddCouldWriteStays(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	path := PRWorktreePath(f.main, 7)
	cutAdd(t, f.main, path, "admin gone", "HEAD", "--detach")
	fi, err := os.Stat(filepath.Join(path, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(path, "notes.txt")
	writeFile(t, notes, "mine\n")
	later := fi.ModTime().Add(time.Hour)
	if err := os.Chtimes(notes, later, later); err != nil {
		t.Fatal(err)
	}
	_, err = h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	if err == nil || !strings.Contains(err.Error(), path) ||
		!strings.Contains(err.Error(), "a file in it is newer than an interrupted add could write: someone may have worked there") {
		t.Fatalf("err = %v, want %s kept for its newer file", err, path)
	}
	if !fsx.Exists(notes) || !fsx.Exists(filepath.Join(path, "half-written.bin")) {
		t.Fatal("the folder lost files")
	}
}

// A person's agent in the folder keeps a leftover too (the slot's own
// guard, as a release reads it): the step fails with its hold, and nothing
// is removed.
func TestALeftoverAPersonWorksInStays(t *testing.T) {
	f := newPerPR(t, true)
	h := f.h
	path := PRWorktreePath(f.main, 7)
	cutAdd(t, f.main, path, "admin gone", "HEAD", "--detach")
	h.snap = herdr.Snapshot{
		Panes:  []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Cwd: path, Agent: "claude", AgentStatus: herdr.StatusIdle}},
		Agents: []herdr.AgentInfo{{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: path}},
	}
	_, err := h.m.CreatePRWorktree(h.ctx, f.watch, "zhuravel/widget", f.pr, f.sha7)
	wantHold(t, err, HoldForeignAgent)
	if !fsx.Exists(filepath.Join(path, "half-written.bin")) {
		t.Fatal("the leftover went while a person's agent was in it")
	}
}

// A pool slot's path is reused by every provisioning of its slot: an add of
// it cut short (a new placeholder branch's, as the first provisioning adds
// it) no longer blocks the provisioning's resume.
func TestAPoolSlotsAddCutShortNoLongerBlocksItsProvisioning(t *testing.T) {
	h := newHarness(t)
	crash := errors.New("the add was cut")
	ctx := steps.WithFailpoint(h.ctx, func(subject, name string, at steps.Point) error {
		if name == "worktree_add" && at == steps.BeforeRun {
			return crash
		}
		return nil
	})
	if err := h.m.ProvisionPool(ctx, h.pool, 1); !errors.Is(err, crash) {
		t.Fatalf("err = %v, want the cut", err)
	}
	path := h.pool.Path(1)
	cutAdd(t, h.main, path, "admin gone", "origin/master", "--no-track", "-b", "review1")
	if err := h.m.ProvisionPool(h.ctx, h.pool, 1); err != nil {
		t.Fatalf("the provisioning's resume over the leftover: %v", err)
	}
	if sl := h.slot("review1"); sl.State != store.SlotFree {
		t.Fatalf("review1 = %s, want free", sl.State)
	}
	h.wantLeftoverGone("review1", path, h.shaMaster, "which is gone")
}
