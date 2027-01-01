// Package scratch keeps the agents' scratch work (scratch packages and
// worktrees, probes' builds, copies of the repository, installs, caches and
// Claude Code's per-session scratchpads) on the volume of the checkout each
// agent works in, in a folder magnum empties after each round and removes
// once no live session owns it (DECISIONS "Agents' scratch work goes to a
// folder on the checkout's volume that magnum removes").
//
// Each daemon has a root of its own at the top of a checkout's volume,
// <volume>/.ms/<name> (Review "r", Factory "f"), or <home>/.ms/<name> when
// the checkout is on the home folder's disk, and each pane a folder in it,
// <root>/<id>, whose id is fixed by the checkout and the role
// (Space.Dir): the pane's env names it as TMPDIR (and, for Claude Code,
// CLAUDE_CODE_TMPDIR), so it stays the same for the pane's life and for a
// session resumed in the same checkout. The path stays within MaxPath
// characters, macOS's own TMPDIR's length, because tools put Unix sockets
// under TMPDIR (Rails' Spring, DRb) and macOS caps a socket's path at 104
// bytes. A root is never inside a checkout git sees: it is the top of a
// volume or the home folder, and a checkout lives below them.
//
// Everything this package removes is inside a root it checked (a real
// directory, no symlink, named .ms/<name>), and it removes through os.Root,
// so a symlink is removed as a link and never followed: a path that would
// resolve outside the root is refused (ErrRefused). The package is a leaf on
// the standard library.
package scratch

import (
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
)

// The daemons' root names: each daemon makes, empties and sweeps only its own
// root (Review's never sees a folder of Factory's, nor the reverse).
const (
	Review  = "r"
	Factory = "f"
)

const (
	// Top is the folder at the top of a volume (or in the home folder) that
	// holds the daemons' roots.
	Top = ".ms"
	// MaxPath is the longest scratch folder path a pane gets: macOS's own
	// TMPDIR (/var/folders/xx/xxxxxxxx/T/) is 49 characters long, and a tool
	// that puts a Unix socket under TMPDIR (Spring's spring-<uid>/<32-char
	// hash>, DRb) must stay within macOS's 104 bytes.
	MaxPath = 49
	// idLen is the length of a folder's id: 8 characters of base32, 40 bits.
	idLen = 8
)

// Env keys a pane's scratch folder is named by. EnvDir is magnum's own,
// which the removal reads (sessions.env_json keeps it): never TMPDIR, which a
// kind's or a role's env may set to something else.
const (
	EnvDir    = "MAGNUM_SCRATCH"
	EnvTMPDIR = "TMPDIR"
	// EnvClaude is where Claude Code keeps its per-session scratchpads and
	// background tasks' output (claude-<uid>/<cwd slug>/<session>/...).
	EnvClaude = "CLAUDE_CODE_TMPDIR"
)

// ErrRefused is the error of a path outside a root this package checked, a
// root that is a symlink or not named .ms/<name>, or a folder that is a
// symlink: nothing is removed.
var ErrRefused = errors.New("scratch: refused")

// Why a removal that began keeps its folder (the Err of its PhaseKept step):
// a session took the folder after the removal's owners were read (Ensure),
// or another removal of it runs.
var (
	errTaken    = errors.New("a session took the folder since the removal decided on it")
	errRemoving = errors.New("another removal of the folder runs")
)

// idRe is a folder's id.
var idRe = regexp.MustCompile(`^[a-z2-7]{8}$`)

var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Space is one daemon's scratch: its root name, the home folder whose disk
// keeps its roots in the home folder, and the folders it handed out in this
// process (Ensure), which a sweep never removes while they are held. Safe
// for concurrent use; a nil *Space has no scratch (Dir fails, Ensure does
// nothing).
//
// A removal and an Ensure of one folder never overlap. A removal sizes the
// folder and sends its begin, then makes its last check and marks the folder
// as being removed under mu (claim), removes it outside mu and clears the
// mark under mu again; an Ensure takes the folder under mu (hold) once no
// mark is on it, waiting for the mark outside mu. So an Ensure that comes
// first wins (the removal ends as kept), and one that comes during the
// removal waits for it and then makes the folder again. The wait is per
// folder: an Ensure of another folder never waits, and mu covers no file
// system call, no callback and no wait.
type Space struct {
	name string
	home string
	// device is a path's device (st_dev); a test's fake volumes replace it.
	device func(path string) (uint64, error)

	// mu guards held (the folders Ensure handed out and no removal let go
	// since), gen (how often Ensure took each folder: Gen) and removing (the
	// folders a removal marked, each with the channel closed when it ends).
	mu       sync.Mutex
	held     map[string]bool
	gen      map[string]uint64
	removing map[string]chan struct{}
	// work is the daemon's hook on each removal (SetWork), under mu.
	work Work

	// The tests' seams, nil outside them: waiting is called as an Ensure
	// of dir begins to wait for a removal of it, marked as a removal marked
	// dir, before it removes anything.
	waiting, marked func(dir string)
}

// New is the Space of the daemon whose root is name (Review, Factory), with
// home the home folder.
func New(name, home string) *Space {
	return &Space{name: name, home: filepath.Clean(home), device: statDevice, held: map[string]bool{}, gen: map[string]uint64{},
		removing: map[string]chan struct{}{}}
}

// Work is a daemon's hook on each removal of its scratch, asked as the
// removal begins (before its size is read) with what it does (WhatSweep
// ...) and its path: it returns the end the removal calls once its last
// step was sent, so the removal is the daemon's work in flight until then (a
// drain and a restart wait for it), or ok false when no removal may begin
// now (the daemon drains: a sweep's removal waits for its next pass), and
// the removal begins nothing (ErrHeld). The daemons give one hook to the
// space their agents managers share (SetWork) and to their own removals of
// report folders (RemoveReportFolder), so every removal counts the same
// way. nil lets every removal go, uncounted.
type Work func(what, path string) (end func(), ok bool)

// ErrHeld is a removal that the daemon's Work held back: nothing of it was
// removed, and a sweep begins no removal more in its pass.
var ErrHeld = errors.New("scratch: the daemon holds its removals back (a drain)")

// SetWork makes w the space's hook on each of its removals (Work; nil:
// none). A nil space does nothing.
func (s *Space) SetWork(w Work) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.work = w
}

// begin asks the space's Work for a removal of what at path, outside mu
// (beginWork).
func (s *Space) begin(what, path string) (end func(), ok bool) {
	s.mu.Lock()
	w := s.work
	s.mu.Unlock()
	return beginWork(w, what, path)
}

// beginWork asks w for a removal of what at path: its end (one that does
// nothing without w) and whether it may begin.
func beginWork(w Work, what, path string) (end func(), ok bool) {
	if w == nil {
		return func() {}, true
	}
	end, ok = w(what, path)
	if end == nil {
		end = func() {}
	}
	return end, ok
}

// WithDevice is s with dev as its device lookup (tests: fake volumes).
func (s *Space) WithDevice(dev func(path string) (uint64, error)) *Space {
	s.device = dev
	return s
}

// Name is the space's root name ("" for a nil space).
func (s *Space) Name() string {
	if s == nil {
		return ""
	}
	return s.name
}

// statDevice is path's st_dev.
func statDevice(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("scratch: no device for %s", path)
	}
	return uint64(st.Dev), nil //nolint:gosec // Dev is int32 on darwin: a device number, never negative
}

// VolumeTop is the top of the volume path is on: the highest directory of
// path's ancestors on path's device (its deepest existing ancestor's), or
// the home folder when path is on the home folder's disk. home reports the
// latter.
func (s *Space) VolumeTop(path string) (top string, home bool, err error) {
	if s == nil {
		return "", false, errors.New("scratch: no space")
	}
	p := filepath.Clean(path)
	if !filepath.IsAbs(p) {
		return "", false, fmt.Errorf("scratch: %q is not an absolute path", path)
	}
	dev, err := s.device(p)
	for err != nil {
		parent := filepath.Dir(p)
		if parent == p {
			return "", false, err
		}
		p = parent
		dev, err = s.device(p)
	}
	if s.home != "" && s.home != "." {
		if hd, herr := s.device(s.home); herr == nil && hd == dev {
			return s.home, true, nil
		}
	}
	for {
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		d, err := s.device(parent)
		if err != nil || d != dev {
			break
		}
		p = parent
	}
	if p == string(filepath.Separator) { // one file system for everything and no home on it: nowhere to write
		return "", false, fmt.Errorf("scratch: %s is on the root file system's disk, and the home folder is not", path)
	}
	return p, false, nil
}

// Root is the space's root for a checkout: <its volume's top>/.ms/<name>, or
// <home>/.ms/<name> when the checkout is on the home folder's disk.
func (s *Space) Root(checkout string) (string, error) {
	top, _, err := s.VolumeTop(checkout)
	if err != nil {
		return "", err
	}
	return filepath.Join(top, Top, s.name), nil
}

// ID is the folder id of role's pane in checkout: 8 base32 characters of the
// sha256 of the cleaned checkout path and the role, the same for every round
// and every pane of the role there.
func ID(checkout, role string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(checkout) + "\x00" + role))
	return strings.ToLower(idEncoding.EncodeToString(sum[:]))[:idLen]
}

// Dir is the scratch folder of role's pane in checkout: <Root>/<ID>.
func (s *Space) Dir(checkout, role string) (string, error) {
	if s == nil {
		return "", errors.New("scratch: no space")
	}
	root, err := s.Root(checkout)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ID(checkout, role)), nil
}

// Env is the env that names dir as a pane's scratch folder: EnvDir and
// TMPDIR, and CLAUDE_CODE_TMPDIR for a Claude Code pane (claude).
func Env(dir string, claude bool) map[string]string {
	env := map[string]string{EnvDir: dir, EnvTMPDIR: dir}
	if claude {
		env[EnvClaude] = dir
	}
	return env
}

// Split is dir's root and id when dir is a folder of this space's: <a
// root>/<id>, the root's last two elements .ms and the space's name.
func (s *Space) Split(dir string) (root, id string, ok bool) {
	if s == nil || dir == "" || !filepath.IsAbs(dir) {
		return "", "", false
	}
	dir = filepath.Clean(dir)
	root, id = filepath.Dir(dir), filepath.Base(dir)
	if !idRe.MatchString(id) || filepath.Base(root) != s.name || filepath.Base(filepath.Dir(root)) != Top {
		return "", "", false
	}
	return root, id, true
}

// FolderOf is the pane folder (<root>/<id>) that path is or is under, of
// either daemon's root (Review's or Factory's, whatever the space's name),
// when that root is one this package makes: <the top of path's volume>/.ms/
// <name>, or <home>/.ms/<name> on the home folder's disk (VolumeTop, which
// stats the root and its ancestors). path need not exist (a working
// directory that was removed); a .ms/<name> anywhere else is no root.
func (s *Space) FolderOf(path string) (string, bool) {
	if s == nil || !filepath.IsAbs(path) {
		return "", false
	}
	for d := filepath.Clean(path); filepath.Dir(d) != d; d = filepath.Dir(d) {
		root := filepath.Dir(d)
		name := filepath.Base(root)
		if !idRe.MatchString(filepath.Base(d)) || (name != Review && name != Factory) || filepath.Base(filepath.Dir(root)) != Top {
			continue
		}
		top, _, err := s.VolumeTop(root)
		if err != nil || filepath.Join(top, Top, name) != root {
			return "", false
		}
		return d, true
	}
	return "", false
}

// Inside reports whether path reads as one in a pane's folder of either
// daemon, on any volume. It looks at the text alone: unlike FolderOf it
// proves nothing, so nothing is removed for it.
func Inside(path string) bool {
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == Top && (parts[i+1] == Review || parts[i+1] == Factory) && idRe.MatchString(parts[i+2]) {
			return true
		}
	}
	return false
}

// Owns reports whether dir is a folder of this space's (Split).
func (s *Space) Owns(dir string) bool {
	_, _, ok := s.Split(dir)
	return ok
}

// checkRoot refuses a root that is not a real directory named .ms/<name>:
// one that is a symlink, or whose .ms is (ErrRefused); a root that is not
// there is fs.ErrNotExist.
func (s *Space) checkRoot(root string) error {
	if filepath.Base(root) != s.name || filepath.Base(filepath.Dir(root)) != Top {
		return fmt.Errorf("%w: %s is no root of %s/%s", ErrRefused, root, Top, s.name)
	}
	for _, p := range []string{filepath.Dir(root), root} {
		fi, err := os.Lstat(p)
		switch {
		case err != nil:
			return err
		case fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%w: %s is a symlink", ErrRefused, p)
		case !fi.IsDir():
			return fmt.Errorf("%w: %s is not a directory", ErrRefused, p)
		}
	}
	return nil
}

// openRoot opens root once checkRoot passed.
func (s *Space) openRoot(root string) (*os.Root, error) {
	if err := s.checkRoot(root); err != nil {
		return nil, err
	}
	return os.OpenRoot(root)
}

// Ensure makes dir, a folder of this space's, and its root when they are
// not there (0700 each), and holds it for this process: a sweep never
// removes a held folder (Remove lets it go). It takes dir first (hold): it
// waits for a removal of dir that runs to end, then holds dir and moves its
// generation (Gen) before it makes it, so a removal that makes its last
// check after that keeps dir, and one that marked dir before it ended
// before dir is made again. An Ensure of another folder never waits. A
// folder it could not make is let go again unless it was held already. A
// root or a folder that is a symlink is refused (ErrRefused). A nil space
// does nothing.
func (s *Space) Ensure(dir string) error {
	if s == nil {
		return nil
	}
	root, id, ok := s.Split(dir)
	if !ok {
		return fmt.Errorf("%w: %s is no folder of %s/%s", ErrRefused, dir, Top, s.name)
	}
	dir = filepath.Clean(dir)
	was := s.hold(dir)
	if err := s.make(root, id, dir); err != nil {
		if !was {
			s.release(dir)
		}
		return err
	}
	return nil
}

// hold takes dir for an Ensure: under mu, once no removal marks it (an
// Ensure that finds a mark waits outside mu for that removal to end, then
// looks again), it holds dir and moves its generation. It reports whether
// dir was held already.
func (s *Space) hold(dir string) (was bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		done := s.removing[dir]
		if done == nil {
			break
		}
		s.mu.Unlock()
		if s.waiting != nil {
			s.waiting(dir)
		}
		<-done
		s.mu.Lock()
	}
	was = s.held[dir]
	s.held[dir] = true
	s.gen[dir]++
	return was
}

// Gen is dir's generation: how often Ensure took dir in this process. A
// caller that decides on a removal from a read of the folders' owners reads
// it before that read and passes it to the removal (Remove, Empty), which
// keeps the folder when an Ensure took it since.
func (s *Space) Gen(dir string) uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen[filepath.Clean(dir)]
}

// claim is a removal's last check of dir and its mark, under mu: dir stays
// when another removal marks it (errRemoving) or stays says why (the
// caller's guard, read under mu: a session took dir); otherwise claim marks
// dir and returns done, which clears the mark under mu (release also lets
// dir go, in the same hold of mu, before a waiting Ensure takes it).
func (s *Space) claim(dir string, stays func() error) (done func(release bool), why error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removing[dir] != nil {
		return nil, errRemoving
	}
	if stays != nil {
		if why := stays(); why != nil {
			return nil, why
		}
	}
	ch := make(chan struct{})
	s.removing[dir] = ch
	return func(release bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if release {
			delete(s.held, dir)
		}
		delete(s.removing, dir)
		close(ch)
	}, nil
}

// notHeld is a sweep's guard under mu: a folder this process holds stays.
func (s *Space) notHeld(dir string) func() error {
	return func() error {
		if s.held[dir] {
			return errTaken
		}
		return nil
	}
}

// unmoved is the guard under mu of a removal decided from a read of the
// owners, with gen dir's generation before it: a folder an Ensure took
// since stays.
func (s *Space) unmoved(dir string, gen uint64) func() error {
	return func() error {
		if s.gen[dir] != gen {
			return errTaken
		}
		return nil
	}
}

// make makes dir (root's id) and root when they are not there: Ensure's.
func (s *Space) make(root, id, dir string) error {
	if err := s.checkRoot(root); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	r, err := s.openRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	fi, err := r.Lstat(id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := r.Mkdir(id, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("%w: %s is not a directory", ErrRefused, dir)
	}
	return nil
}

// Held reports whether this process handed dir out (Ensure) and has not
// removed it since.
func (s *Space) Held(dir string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[filepath.Clean(dir)]
}

// release lets dir go: a sweep may remove it again.
func (s *Space) release(dir string) {
	s.mu.Lock()
	delete(s.held, filepath.Clean(dir))
	s.mu.Unlock()
}

// releaseAt lets dir go unless an Ensure took it since generation gen.
func (s *Space) releaseAt(dir string, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen[dir] == gen {
		delete(s.held, dir)
	}
}

// Roots are the distinct roots of dirs that are folders of this space's, in
// the order they first come.
func (s *Space) Roots(dirs []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if root, _, ok := s.Split(d); ok && !seen[root] {
			seen[root] = true
			out = append(out, root)
		}
	}
	return out
}
