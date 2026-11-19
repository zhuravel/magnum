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

// idRe is a folder's id.
var idRe = regexp.MustCompile(`^[a-z2-7]{8}$`)

var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Space is one daemon's scratch: its root name, the home folder whose disk
// keeps its roots in the home folder, and the folders it handed out in this
// process (Ensure), which a sweep never removes while they are held. Safe
// for concurrent use; a nil *Space has no scratch (Dir fails, Ensure does
// nothing).
type Space struct {
	name string
	home string
	// device is a path's device (st_dev); a test's fake volumes replace it.
	device func(path string) (uint64, error)

	mu   sync.Mutex
	held map[string]bool
}

// New is the Space of the daemon whose root is name (Review, Factory), with
// home the home folder.
func New(name, home string) *Space {
	return &Space{name: name, home: filepath.Clean(home), device: statDevice, held: map[string]bool{}}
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
// removes a held folder (Remove lets it go). A root or a folder that is a
// symlink is refused (ErrRefused). A nil space does nothing.
func (s *Space) Ensure(dir string) error {
	if s == nil {
		return nil
	}
	root, id, ok := s.Split(dir)
	if !ok {
		return fmt.Errorf("%w: %s is no folder of %s/%s", ErrRefused, dir, Top, s.name)
	}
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
	s.mu.Lock()
	s.held[filepath.Clean(dir)] = true
	s.mu.Unlock()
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
