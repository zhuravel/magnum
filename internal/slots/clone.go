package slots

// The clone step of a main clone (DECISIONS "A fix claim clones a watched
// repository with no clone"). A per-PR worktree's steps run it (magnum's
// review), and so does the factory's fix claim of a watched repository with
// no clone (TryClone), through the same code: a repository's main clone is
// made one way whichever daemon makes it. Two clone steps of one path never
// clone at once: each takes the path's flock in magnum's state directory
// (paths.Layout.CloneLock), which both daemons share, looks again under it
// (the other may have cloned meanwhile, and then its clone is checked), and
// clones into a folder of its own in the clone_root (cloningDir), made
// before git runs (makeCloning) and renamed into place once the clone is
// whole, so the path holds either nothing or a whole clone whatever cut the
// clone short: its limit (gitx's clone timeout), a shutdown or a kill. A
// leftover of such a clone is removed by the next clone of the path, under
// the lock, and nothing else ever is.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dblock"
	"github.com/zhuravel/magnum/internal/gitx"
)

// cloningDir is the folder of the clone_root a clone runs in before it is
// renamed into place: <clone_root>/.magnum-cloning/<name>. Clone discovery
// (gitx FindClone) and the owner's transport (OwnerUsesSSH) look at the
// folders right under the clone_root alone, and this one is no repository,
// so a clone that runs, or the leftover of one cut short, is never taken
// for the repository's clone. The rename stays in the clone_root's file
// system.
const cloningDir = ".magnum-cloning"

// cloneLockWait bounds how long magnum's own clone step waits for another
// clone step of the same path (the factory's fix claim, or another per-PR
// worktree of the repository): past the 30 minutes git's clone may take
// (gitx's clone timeout), with room; the caller's context (a round's) ends
// it sooner.
const cloneLockWait = 45 * time.Minute

// cloneByMagnum is who magnum's review's clone steps say they are in the
// lock (Deps.CloneBy unset).
const cloneByMagnum = "magnum"

// CloneBusy is TryClone's answer when another clone step holds the lock of
// the path (it clones there now): a wait, never a failure. By is who holds
// it as its lock says ("magnum", "the factory"; "" when it cannot be read).
type CloneBusy struct {
	Repo, Path, By string
}

// Error says who clones the repository where: "magnum clones example/shop
// into /p/shop now".
func (b *CloneBusy) Error() string {
	return fmt.Sprintf("%s clones %s into %s now", cmp.Or(b.By, "another clone step"), b.Repo, b.Path)
}

// cloningPath is where the clone of mainClone runs before its rename
// (cloningDir).
func cloningPath(mainClone string) string {
	return filepath.Join(filepath.Dir(mainClone), cloningDir, filepath.Base(mainClone))
}

// ensureClone is a per-PR worktree's clone step: repo cloned into mainClone
// when missing, else checked (CheckClone under cloneRoot, the watch's
// clone_root) before anything is fetched into it. A clone step of the same
// path that runs (the factory's, or another worktree's) is waited for,
// within cloneLockWait and ctx, and its clone then checked.
func (m *Manager) ensureClone(ctx context.Context, cloneRoot, repo, mainClone string) error {
	return m.cloneStep(ctx, cloneRoot, repo, mainClone, true)
}

// TryClone is the clone step of repo's main clone at mainClone (where
// MainClonePath says it goes) under the watch's clone_root, as a per-PR
// worktree runs it, for a caller that never waits on another: the factory's
// fix claim, which runs it off its loop. A folder at mainClone is checked
// (CheckClone: its refusal, a *CloneRefusal, leaves the folder as it is),
// else repo is cloned there as magnum's review clones it: over https with
// gh as its only credential helper, written into its config too, or over
// SSH when another clone of the owner next to it uses SSH. The lock of the
// path held by another clone step is *CloneBusy at once; a clone that
// fails leaves nothing at mainClone.
func (m *Manager) TryClone(ctx context.Context, watch config.Watch, repo, mainClone string) error {
	return m.cloneStep(ctx, CloneRoot(watch), repo, mainClone, false)
}

// cloneStep is ensureClone (wait) and TryClone: the folder at mainClone
// checked, else the path's lock taken (waited for when wait), the folder
// looked for again under it, and repo cloned (cloneInto).
func (m *Manager) cloneStep(ctx context.Context, cloneRoot, repo, mainClone string, wait bool) error {
	if there, err := m.cloneThere(ctx, cloneRoot, repo, mainClone); there {
		return err
	}
	if m.d.DryRun {
		m.dryRun("clone %s into %s", repo, mainClone)
		return nil
	}
	lock, err := m.lockClone(ctx, repo, mainClone, wait)
	if err != nil {
		return err
	}
	defer lock.Release()
	if there, err := m.cloneThere(ctx, cloneRoot, repo, mainClone); there { // another clone step cloned meanwhile
		return err
	}
	return m.cloneInto(ctx, cloneRoot, repo, mainClone)
}

// cloneThere checks the folder at mainClone when there is one (there):
// CheckClone's answer, or the error of the look itself.
func (m *Manager) cloneThere(ctx context.Context, cloneRoot, repo, mainClone string) (there bool, err error) {
	_, err = os.Stat(mainClone)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return true, fmt.Errorf("slots: %s: %w", mainClone, err)
	}
	return true, CheckClone(ctx, m.git, cloneRoot, repo, mainClone)
}

// lockClone takes the lock of the clone at mainClone: waited for within
// cloneLockWait when wait, else one try, whose lock held by another is
// *CloneBusy.
func (m *Manager) lockClone(ctx context.Context, repo, mainClone string, wait bool) (*dblock.Lock, error) {
	if !m.d.Layout.Valid() {
		return nil, fmt.Errorf("slots: clone %s into %s: no state directory for its lock", repo, mainClone)
	}
	timeout := time.Duration(0)
	if wait {
		timeout = cloneLockWait
	}
	me := dblock.Holder{Role: cmp.Or(m.d.CloneBy, cloneByMagnum), Command: "clone " + repo + " into " + mainClone, PID: os.Getpid()}
	lock, err := dblock.Acquire(ctx, m.d.Layout.CloneLock(mainClone), me, timeout, nil)
	if te, ok := errors.AsType[*dblock.TimeoutError](err); ok {
		busy := &CloneBusy{Repo: repo, Path: mainClone, By: te.Holder.Role}
		if wait {
			return nil, fmt.Errorf("slots: waited %s for the clone's lock: %w", cloneLockWait, busy)
		}
		return nil, busy
	}
	if err != nil {
		return nil, fmt.Errorf("slots: the lock of the clone of %s into %s: %w", repo, mainClone, err)
	}
	return lock, nil
}

// cloneInto clones repo into mainClone, which is not there, under the
// path's lock: in its own folder (cloningPath), a leftover of a clone cut
// short removed first, the folder made before git runs (makeCloning), and
// renamed into place once whole. A clone that fails
// leaves nothing at mainClone, and its folder is removed (the next clone
// removes what a kill left). Something put at mainClone meanwhile is never
// replaced: it is checked instead.
func (m *Manager) cloneInto(ctx context.Context, cloneRoot, repo, mainClone string) error {
	dir := filepath.Dir(mainClone) // the clone_root, made when missing, as git's clone made it before
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("slots: clone %s: %w", repo, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("slots: clone %s: %w", repo, err)
	}
	defer root.Close()
	tmp := filepath.Join(cloningDir, filepath.Base(mainClone))
	if err := m.clearCloneLeftover(root, repo, tmp); err != nil {
		return err
	}
	if err := m.makeCloning(root, repo, tmp); err != nil {
		return err
	}
	if err := m.gitClone(ctx, dir, repo, cloningPath(mainClone)); err != nil {
		m.dropCloning(root, tmp)
		return err
	}
	if _, err := os.Lstat(mainClone); !errors.Is(err, fs.ErrNotExist) {
		m.dropCloning(root, tmp)
		if err != nil {
			return fmt.Errorf("slots: %s: %w", mainClone, err)
		}
		return CheckClone(ctx, m.git, cloneRoot, repo, mainClone)
	}
	if err := root.Rename(tmp, filepath.Base(mainClone)); err != nil {
		m.dropCloning(root, tmp)
		return fmt.Errorf("slots: clone %s: move the clone into %s: %w", repo, mainClone, err)
	}
	_ = root.Remove(cloningDir) // empty, unless another repository's clone runs there now
	m.logf("slots: cloned %s into %s", repo, mainClone)
	return nil
}

// makeCloning makes rel (cloningDir/<name>), the folder in root a clone of
// repo runs in, before git runs: git clones into an empty folder that is
// there (a clone that fails keeps it, and dropCloning removes it), and
// while it is there the shared cloningDir is never empty, so the clone of
// another repository in the clone_root, which removes cloningDir as it
// ends (root.Remove, which removes only an empty folder), cannot remove it
// between git's own steps (P3-4 of manualclone's review: git made the
// folder, after its leading directories, and died with "could not create
// work tree dir"). That removal can still come between the two mkdirs
// here, which leaves rel no parent: both are made again, once.
func (m *Manager) makeCloning(root *os.Root, repo, rel string) error {
	mkdir := root.Mkdir
	if m.mkdirIn != nil {
		mkdir = func(name string, perm fs.FileMode) error { return m.mkdirIn(root, name, perm) }
	}
	var err error
	for range 2 {
		if err = mkdir(cloningDir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			break
		}
		if err = mkdir(rel, 0o750); !errors.Is(err, fs.ErrNotExist) { // its parent gone: another clone ended in between
			break
		}
	}
	if err != nil {
		return fmt.Errorf("slots: clone %s: make %s: %w", repo, filepath.Join(root.Name(), rel), err)
	}
	return nil
}

// gitClone clones repo into dest as magnum's clones are made: over https
// with gh as the only credential helper (for the clone and, written into
// its config, for every later fetch), so it needs no SSH key; over SSH
// only when another clone of the same owner in dir, where the clone goes,
// already does (that user's keys work).
func (m *Manager) gitClone(ctx context.Context, dir, repo, dest string) error {
	owner, name, _ := strings.Cut(repo, "/")
	ssh, err := m.git.OwnerUsesSSH(ctx, dir, owner)
	if err != nil {
		return fmt.Errorf("slots: clone %s: %w", repo, err)
	}
	if ssh {
		return m.git.Clone(ctx, gitx.GitHubSSHURL(owner, name), dest)
	}
	return m.git.CloneWith(ctx, gitx.GitHubHTTPSURL(owner, name), dest, gitx.CloneOptions{CredentialHelper: gitx.GHCredentialHelper})
}

// clearCloneLeftover removes rel, the folder in root a clone of repo runs
// in, when a clone cut short left it there (the caller holds the path's
// lock, so no clone runs in it now), with a log line naming it.
func (m *Manager) clearCloneLeftover(root *os.Root, repo, rel string) error {
	if _, err := root.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	path := filepath.Join(root.Name(), rel)
	if err := root.RemoveAll(rel); err != nil {
		return fmt.Errorf("slots: clone %s: remove the leftover of a clone cut short at %s: %w", repo, path, err)
	}
	m.logf("slots: removed %s, the leftover of a clone of %s cut short", path, repo)
	return nil
}

// dropCloning removes rel, a clone's own folder in root, and cloningDir
// once empty; a failure leaves them to the next clone's look.
func (m *Manager) dropCloning(root *os.Root, rel string) {
	if err := root.RemoveAll(rel); err != nil {
		m.logf("slots: remove %s: %v", filepath.Join(root.Name(), rel), err)
	}
	_ = root.Remove(cloningDir)
}
