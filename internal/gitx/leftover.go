package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// A `git worktree add` cut short leaves its path behind in one of these
// states (git 2.56, probed by cutting adds with each signal):
//   - SIGTERM, with time for git's own cleanup: nothing; git removes its
//     admin folder (<clone>/.git/worktrees/<name>), then the folder.
//   - SIGTERM, then SIGKILL during that cleanup (execx's grace, 5 s, ran out
//     on a big tree): the admin folder is gone, the folder keeps its .git file
//     (naming the admin folder) and part of the files; or, once the cleanup
//     got past .git in the folder's order, part of the files and no .git.
//   - SIGKILL alone (no cleanup): the folder with its .git file and part of
//     the files (or the .git file alone), and the admin folder, locked as
//     "initializing", which git lists and never prunes.
// Each but the folder with no .git makes the next add of the path fail at
// once: "already exists", or for a missing or empty folder whose admin
// folder is locked, "is a missing but locked worktree". ClearInterruptedAdd
// clears them; a folder with no .git is no worktree any add of the clone's
// can be told from, and stays.

// leftoverState says which state an interrupted add left its path in.
type leftoverState string

const (
	// leftoverAdminGone: the folder's .git names an admin folder of the
	// clone that is gone (git's cleanup removed it, then was killed).
	leftoverAdminGone leftoverState = "admin_gone"
	// leftoverInitializing: the admin folder of the path is locked as
	// "initializing" (the add was killed before it finished); the folder
	// may be there, empty or missing.
	leftoverInitializing leftoverState = "initializing"
	// leftoverAdminUnusable: the folder's .git names an admin folder of the
	// clone that has no gitdir file, so git neither lists nor uses it.
	leftoverAdminUnusable leftoverState = "admin_unusable"
)

// addLockReason is the reason git locks a worktree's admin folder with while
// it adds the worktree; WorktreeAdd runs git with LC_ALL=C, so it is never
// translated.
const addLockReason = "initializing"

// AddInterrupted reports whether git's entry w is an add's that was cut
// short: locked as "initializing", which git writes before the checkout and
// removes after it. Such an entry is no worktree to keep:
// ClearInterruptedAdd clears it.
func AddInterrupted(w Worktree) bool { return w.Locked && w.LockReason == addLockReason }

// leftoverSpan is how long after its .git file (written as git starts)
// an interrupted add can have written a file in its folder: the add's own
// limit and a minute for git's cleanup after it (killGrace). A file newer
// than that is someone's work.
const leftoverSpan = worktreeAddTimeout + time.Minute

// LeftoverOptions are the guards of ClearInterruptedAdd's removal and its
// record, from the caller that owns the path.
type LeftoverOptions struct {
	// Within is the folder the slot or copy owns: the path must be below it,
	// and the removal goes through an os.Root opened there, so it never
	// reaches a path outside it, through a link or otherwise. Empty: nothing
	// is removed.
	Within string
	// Live, when set, refuses the removal while a session, pane or process
	// works in the folder (the slot's or copy's own guard); its error is
	// returned, wrapped.
	Live func(ctx context.Context) error
	// Event, when set, records the removal: phase "begin", then "ok" or
	// "fail", at level info, warn or error, with a message that names the
	// path, its size and its state, never its files.
	Event func(phase, level, msg string)
}

// leftover is what an interrupted add left at Path.
type leftover struct {
	Path  string
	State leftoverState
	// Admin is the admin folder the folder's .git names, or the one whose
	// gitdir names Path.
	Admin string
	// Registered: git lists Admin for Path, and `git worktree remove --force
	// --force` clears it.
	Registered bool
	Bytes      int64 // the folder's size (its regular files and links)
	Files      int
}

// why is the state in words, for the events and the errors.
func (l leftover) why() string {
	switch l.State {
	case leftoverAdminGone:
		return "its .git names " + l.Admin + ", which is gone (git's own cleanup was killed)"
	case leftoverAdminUnusable:
		return "its .git names " + l.Admin + ", which has no gitdir file"
	default:
		return "git locked its admin folder " + l.Admin + " as initializing (the add was killed)"
	}
}

// PathInTheWayError is ClearInterruptedAdd's refusal: something at the
// path that no interrupted add of the clone left, or a leftover its guards
// keep. It names the path and what to do.
type PathInTheWayError struct {
	Path string
	Why  string
}

func (e *PathInTheWayError) Error() string {
	return fmt.Sprintf("gitx: %s is in the way of the worktree add: %s; it stays: look at it, move it away or remove it, and the next try adds the worktree",
		e.Path, e.Why)
}

func inTheWay(path, why string) error { return &PathInTheWayError{Path: path, Why: why} }

// ClearInterruptedAdd clears what a `git worktree add` of path by mainClone
// that was cut short left there (leftoverState), so the next add of the
// path succeeds; the caller adds right after it. A path that is missing, an
// empty folder or a worktree git lists and can use is left to the caller
// (nil; an entry git can prune is the caller's prune). A leftover is
// removed, between Event's begin and its ok or fail, only when it is below
// o.Within (and the clone is not in it), o.Live passes, and no file in it
// is newer than leftoverSpan after its .git file (or its admin folder's
// lock): a worktree a clone-wide prune forgot looks like a leftover, and
// may hold someone's work. Its files go first and its .git file last, so a
// removal cut short leaves a folder this rule still knows, then the
// folder, then the path's own admin entry where git still lists one (`git
// worktree remove --force --force <path>`, never the clone-wide prune).
// Anything else at the path stays, and the error (*PathInTheWayError) names
// it and what to do: a file, a folder with no .git, a .git folder (a clone),
// a .git that names another clone's admin folder or another worktree's.
// It runs under the clone's add lock (lockAdds), so an add in flight in
// either daemon is never taken for a leftover. A dry run removes nothing.
func (c *Client) ClearInterruptedAdd(ctx context.Context, mainClone, path string, o LeftoverOptions) error {
	if err := checkAbsPath(path); err != nil {
		return err
	}
	if c.dryRun() {
		return nil
	}
	release, err := c.lockAdds(ctx, mainClone)
	if err != nil {
		return err
	}
	defer release()
	l, err := inspectAddPath(mainClone, path)
	if err != nil || l == nil {
		return err
	}
	if err := guardLeftover(ctx, mainClone, l, o); err != nil {
		return err
	}
	return c.removeLeftover(ctx, mainClone, *l, o)
}

// inspectAddPath reads what is at path for ClearInterruptedAdd: a leftover,
// nil for nothing to clear, or the refusal.
func inspectAddPath(mainClone, path string) (*leftover, error) {
	common := commonDir(mainClone)
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return lockedAdmin(common, path), nil
	case err != nil:
		return nil, inTheWay(path, "it cannot be read: "+err.Error())
	case !fi.IsDir():
		return nil, inTheWay(path, "it is not a folder")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, inTheWay(path, "it cannot be read: "+err.Error())
	}
	_, err = f.Readdirnames(1)
	_ = f.Close()
	if errors.Is(err, io.EOF) { // empty: git adds into it, unless its admin folder is locked
		return lockedAdmin(common, path), nil
	}
	return folderLeftover(common, mainClone, path)
}

// folderLeftover classifies the folder at path, which holds something, by
// its .git file.
func folderLeftover(common, mainClone, path string) (*leftover, error) {
	dotgit := filepath.Join(path, ".git")
	fi, err := os.Lstat(dotgit)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, inTheWay(path, "it has no .git, so no worktree add of "+mainClone+" can be told to have left it")
	case err != nil:
		return nil, inTheWay(path, "its .git cannot be read: "+err.Error())
	case fi.IsDir():
		return nil, inTheWay(path, "its .git is a folder: it is a clone")
	case !fi.Mode().IsRegular():
		return nil, inTheWay(path, "its .git is not a file")
	}
	admin, ok := readLink(dotgit, "gitdir:", path)
	if !ok {
		return nil, inTheWay(path, "its .git names no git folder")
	}
	if common == "" || canonPath(filepath.Dir(admin)) != canonPath(filepath.Join(common, "worktrees")) {
		return nil, inTheWay(path, fmt.Sprintf("its .git names %s, which is no worktree of %s", admin, mainClone))
	}
	afi, err := os.Lstat(admin)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &leftover{Path: path, State: leftoverAdminGone, Admin: admin}, nil
	case err != nil:
		return nil, inTheWay(path, "its admin folder cannot be read: "+err.Error())
	case !afi.IsDir():
		return nil, inTheWay(path, "its .git names "+admin+", which is not a folder")
	}
	back, ok := readLink(filepath.Join(admin, "gitdir"), "", admin)
	switch {
	case !ok:
		return &leftover{Path: path, State: leftoverAdminUnusable, Admin: admin}, nil
	case canonPath(back) != canonPath(dotgit):
		return nil, inTheWay(path, fmt.Sprintf("its .git names %s, which is the worktree %s's", admin, filepath.Dir(back)))
	case lockedForAdd(admin):
		return &leftover{Path: path, State: leftoverInitializing, Admin: admin, Registered: true}, nil
	}
	return nil, nil // a worktree git lists and uses: the caller's
}

// lockedAdmin is the leftover of a missing or empty folder at path: the
// clone's admin folder whose gitdir names path, when it is locked as
// initializing (git refuses to add over it); nil otherwise.
func lockedAdmin(common, path string) *leftover {
	if common == "" {
		return nil
	}
	root := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	want := canonPath(filepath.Join(path, ".git"))
	for _, e := range entries {
		admin := filepath.Join(root, e.Name())
		if back, ok := readLink(filepath.Join(admin, "gitdir"), "", admin); ok && canonPath(back) == want && lockedForAdd(admin) {
			return &leftover{Path: path, State: leftoverInitializing, Admin: admin, Registered: true}
		}
	}
	return nil
}

// lockedForAdd reports whether git locked admin folder admin as it does
// while it adds its worktree.
func lockedForAdd(admin string) bool {
	b, err := readSmall(filepath.Join(admin, "locked"))
	return err == nil && strings.TrimSpace(string(b)) == addLockReason
}

// readLink reads the path a git link file names: a .git file's "gitdir:
// <path>" (prefix "gitdir:"), an admin folder's gitdir file (no prefix). A
// relative path is relative to base.
func readLink(file, prefix, base string) (string, bool) {
	b, err := readSmall(file)
	if err != nil {
		return "", false
	}
	s, ok := strings.CutPrefix(strings.TrimSpace(string(b)), prefix)
	s = strings.TrimSpace(s)
	if !ok || s == "" || strings.ContainsAny(s, "\n\x00") {
		return "", false
	}
	if !filepath.IsAbs(s) {
		s = filepath.Join(base, s)
	}
	return filepath.Clean(s), true
}

// readSmall reads a regular file of git's of at most 4 KiB.
func readSmall(file string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 4<<10))
}

// commonDir is mainClone's common git folder, read from disk: its .git
// folder or, for a .git file, the folder it names (its commondir when it
// has one); "" when there is none.
func commonDir(mainClone string) string {
	dotgit := filepath.Join(mainClone, ".git")
	fi, err := os.Stat(dotgit)
	switch {
	case err != nil:
		return ""
	case fi.IsDir():
		return dotgit
	}
	gd, ok := readLink(dotgit, "gitdir:", mainClone)
	if !ok {
		return ""
	}
	if cd, ok := readLink(filepath.Join(gd, "commondir"), "", gd); ok {
		return cd
	}
	return gd
}

// guardLeftover keeps leftover l unless it is below o.Within and holds
// neither the clone nor anything newer than an interrupted add could
// write, and o.Live passes; it measures l.
func guardLeftover(ctx context.Context, mainClone string, l *leftover, o LeftoverOptions) error {
	if o.Within == "" {
		return inTheWay(l.Path, l.why()+", but no folder of its owner's is known to remove it within")
	}
	if !below(o.Within, l.Path) {
		return inTheWay(l.Path, l.why()+", but it is not below "+o.Within+", the folder its owner owns")
	}
	if canonPath(l.Path) == canonPath(mainClone) || below(l.Path, mainClone) {
		return inTheWay(l.Path, "it holds the clone "+mainClone)
	}
	if o.Live != nil {
		if err := o.Live(ctx); err != nil {
			return fmt.Errorf("gitx: %s stays, though an interrupted worktree add left it (%s): %w", l.Path, l.why(), err)
		}
	}
	since, err := addStart(*l)
	if err != nil {
		return inTheWay(l.Path, l.why()+", but when the add began cannot be read: "+err.Error())
	}
	newest, err := measure(l)
	switch {
	case err != nil:
		return inTheWay(l.Path, l.why()+", but it cannot be read through: "+err.Error())
	case !since.IsZero() && newest.After(since.Add(leftoverSpan)):
		return inTheWay(l.Path, l.why()+", but a file in it is newer than an interrupted add could write: someone may have worked there")
	}
	return nil
}

// addStart is when l's add began: its .git file's time, else its admin
// folder's lock's; zero for a leftover with neither (nothing in it to keep).
func addStart(l leftover) (time.Time, error) {
	for _, f := range []string{filepath.Join(l.Path, ".git"), filepath.Join(l.Admin, "locked")} {
		fi, err := os.Lstat(f)
		if err == nil {
			return fi.ModTime(), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return time.Time{}, err
		}
	}
	return time.Time{}, nil
}

// measure sets l's size and count of files (its regular files and links,
// never followed) and returns the newest time one was written. Folders do
// not count: a removal changes their times (git's cleanup's, or this rule's
// cut short), and a person's work writes a file.
func measure(l *leftover) (time.Time, error) {
	var newest time.Time
	err := filepath.WalkDir(l.Path, func(_ string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		l.Files++
		l.Bytes += fi.Size()
		if fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		return nil
	})
	return newest, err
}

// removeLeftover removes leftover l (ClearInterruptedAdd), recording it.
func (c *Client) removeLeftover(ctx context.Context, mainClone string, l leftover, o LeftoverOptions) error {
	what := fmt.Sprintf("%s (%s in %d files), which an interrupted worktree add of %s left: %s", l.Path, sizeWords(l.Bytes), l.Files, mainClone, l.why())
	event := func(phase, level, msg string) {
		if o.Event != nil {
			o.Event(phase, level, msg)
		}
	}
	event("begin", "warn", "removing "+what)
	err := removeFolder(o.Within, l.Path)
	if err == nil && l.Registered {
		err = c.worktreeRemoveLocked(ctx, mainClone, l.Path)
	}
	if err != nil {
		event("fail", "error", fmt.Sprintf("removing %s failed: %v", l.Path, err))
		return fmt.Errorf("gitx: remove %s, which an interrupted worktree add left: %w", l.Path, err)
	}
	event("ok", "info", "removed "+what)
	return nil
}

// removeFolder removes the folder at path, below within, through an os.Root
// opened at within: its entries but .git first, then .git, then the folder.
// A path already gone is fine.
func removeFolder(within, path string) error {
	rel, err := filepath.Rel(canonPath(within), canonPath(path))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("%s is not below %s", path, within)
	}
	root, err := os.OpenRoot(canonPath(within))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != ".git" {
			if err := root.RemoveAll(filepath.Join(rel, e.Name())); err != nil {
				return err
			}
		}
	}
	for _, p := range []string{filepath.Join(rel, ".git"), rel} {
		if err := root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// sizeWords is n bytes for a person: 612.4 MB.
func sizeWords(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// addLockName is the file in a main clone's common git folder whose flock
// orders the worktree adds of that clone, in this process and across the
// review daemon, the factory daemon and the CLI.
const addLockName = "magnum-worktree-add.lock"

// addLockPoll is how often an add that waits for its clone's lock tries it
// again.
const addLockPoll = 250 * time.Millisecond

// lockAdds takes mainClone's add lock (addLockName), waiting while another
// add or ClearInterruptedAdd of the clone holds it, as long as ctx lets it;
// it returns the release. A clone whose git folder cannot be found, and a
// dry run, take none.
func (c *Client) lockAdds(ctx context.Context, mainClone string) (func(), error) {
	common := commonDir(mainClone)
	if common == "" || c.dryRun() {
		return func() {}, nil
	}
	f, err := os.OpenFile(filepath.Join(common, addLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("gitx: the worktree add lock of %s: %w", mainClone, err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, fmt.Errorf("gitx: the worktree add lock of %s: %w", mainClone, err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("gitx: wait for the other worktree adds of %s: %w", mainClone, ctx.Err())
		case <-time.After(addLockPoll):
		}
	}
}

// dryRun reports whether c only prints what changes state.
func (c *Client) dryRun() bool {
	_, ok := c.run.(*execx.DryRun)
	return ok
}
