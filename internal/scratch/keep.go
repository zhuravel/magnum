package scratch

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// What Keep takes of a folder: small text files, the newest first, so the
// copy stays small whatever an agent left (a build, a browser's profile, a
// copy of the repository).
const (
	KeepFiles = 60        // files at most
	KeepFile  = 64 << 10  // bytes of one file: a larger one is left
	KeepTotal = 512 << 10 // bytes of all of them
	keepDepth = 6         // directories below the folder
	keepSeen  = 20000     // entries looked at
)

// keepSkip are the directories Keep never enters: installs and caches. One
// whose name starts with a dot is never entered either.
var keepSkip = []string{"node_modules", "vendor", "tmp", "cache", "log", "coverage"}

// Kept is what Keep copied: the files' paths below the folder, the newest
// first, and their bytes.
type Kept struct {
	Files []string
	Bytes int64
}

// Keep copies what an agent wrote by hand in dir, a folder of this space's,
// to the folder name of report folder to, which must not be there: the
// newest small text files written since since (what an earlier tidy could not
// remove is another round's, or another pull request's; KeepFiles, KeepFile,
// KeepTotal), at their paths below dir, each passed through clean, with no
// execute bit. No symlink is
// followed on either side, and no file or directory whose name starts with a
// dot is read (a .env, a .git). In a checkout an agent made in dir (a
// directory that holds a .git), only what is newer than the checkout counts:
// the rest is the repository. A dir that is not there, or holds nothing to
// keep, copies nothing and makes no folder.
func (s *Space) Keep(dir, to, name string, since time.Time, clean func(string) string) (Kept, error) {
	r, id, err := s.open(dir, "keep", nil)
	if err != nil || r == nil {
		return Kept{}, err
	}
	defer r.Close()
	from, err := openOwn(r, id)
	if errors.Is(err, fs.ErrNotExist) {
		return Kept{}, nil
	}
	if err != nil {
		return Kept{}, fmt.Errorf("%w: %s: %w", ErrRefused, dir, err)
	}
	defer from.Close()
	files := keepable(from, since)
	if len(files) == 0 {
		return Kept{}, nil
	}
	reports, err := os.OpenRoot(to)
	if err != nil {
		return Kept{}, err
	}
	defer reports.Close()
	if err := reports.Mkdir(name, 0o700); err != nil {
		return Kept{}, err
	}
	var out Kept
	for _, f := range files {
		if len(out.Files) == KeepFiles {
			break
		}
		if out.Bytes+f.size > KeepTotal { // before the read: a full copy costs no more of them
			continue
		}
		text, ok := readText(from, f.path)
		if !ok {
			continue
		}
		text = clean(text)
		if out.Bytes+int64(len(text)) > KeepTotal {
			continue
		}
		p := filepath.Join(name, filepath.FromSlash(f.path))
		if err := reports.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return out, err
		}
		if err := WriteNew(reports, p, []byte(text)); err != nil {
			return out, err
		}
		out.Files, out.Bytes = append(out.Files, f.path), out.Bytes+int64(len(text))
	}
	if len(out.Files) == 0 {
		return out, reports.Remove(name)
	}
	return out, nil
}

// openOwn is the root of folder id of r, itself and not what a symlink in
// its place points at: an agent owns its folder, and a link there could name
// another session's.
func openOwn(r *os.Root, id string) (*os.Root, error) {
	fi, err := r.Lstat(id)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", id)
	}
	from, err := r.OpenRoot(id)
	if err != nil {
		return nil, err
	}
	if now, err := from.Stat("."); err != nil || !os.SameFile(fi, now) {
		return nil, errors.Join(fmt.Errorf("%s changed as it was opened", id), err, from.Close())
	}
	return from, nil
}

// ErrNotRegular is ReadRegular's answer for what is no regular file (a
// symlink, a FIFO) or holds more than its limit.
var ErrNotRegular = errors.New("no regular file within the limit")

// ReadRegular reads file name of r, at most limit bytes: a regular file
// itself, never what a symlink points at, and with no wait on a FIFO that an
// agent puts in its place meanwhile.
func ReadRegular(r *os.Root, name string, limit int64) ([]byte, error) {
	fi, err := r.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, name)
	}
	f, err := r.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if now, err := f.Stat(); err != nil || !os.SameFile(fi, now) {
		return nil, errors.Join(fmt.Errorf("%w: %s changed as it was opened", ErrNotRegular, name), err)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%w: %s", ErrNotRegular, name)
	}
	return b, err
}

// WriteNew writes b to file name of r as a new file (0600): what has the
// name, a symlink included, goes first, so nothing it points at is written.
func WriteNew(r *os.Root, name string, b []byte) error {
	if err := r.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}

// keepFile is a file Keep may copy: its path below the folder, its size and
// when it was written.
type keepFile struct {
	path string
	size int64
	at   time.Time
}

// keepable lists the files of r written after since that Keep may copy, the
// newest first. What
// cannot be read is passed over.
func keepable(r *os.Root, since time.Time) []keepFile {
	var out []keepFile
	after := map[string]time.Time{".": since} // a directory in a checkout -> when the checkout was made
	seen := 0
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if seen++; seen > keepSeen {
			return fs.SkipAll
		}
		if err != nil {
			return nil //nolint:nilerr // a part that cannot be read is passed over; the walk goes on
		}
		if d.IsDir() {
			if p != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains(keepSkip, d.Name()) || strings.Count(p, "/") >= keepDepth) {
				return fs.SkipDir
			}
			after[p] = after[path.Dir(p)]
			if made, ok := checkoutMade(r, p); ok && made.After(after[p]) {
				after[p] = made
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil || !fi.Mode().IsRegular() || strings.HasPrefix(d.Name(), ".") || fi.Size() == 0 || fi.Size() > KeepFile ||
			!fi.ModTime().After(after[path.Dir(p)]) {
			return nil //nolint:nilerr // a file gone since the listing is passed over
		}
		out = append(out, keepFile{path: p, size: fi.Size(), at: fi.ModTime()})
		return nil
	})
	slices.SortStableFunc(out, func(a, b keepFile) int { return b.at.Compare(a.at) })
	return out
}

// checkoutSettle is how long git may take to write a checkout's files after
// its .git.
const checkoutSettle = time.Minute

// checkoutMade is when the checkout at directory p of r was made, with the
// time its files took: a worktree's .git file, or a clone's .git/HEAD. ok is
// false for a directory that is no checkout.
func checkoutMade(r *os.Root, p string) (time.Time, bool) {
	git := filepath.Join(filepath.FromSlash(p), ".git")
	fi, err := r.Lstat(git)
	if err != nil {
		return time.Time{}, false
	}
	if fi.IsDir() {
		if head, err := r.Lstat(filepath.Join(git, "HEAD")); err == nil {
			fi = head
		}
	}
	return fi.ModTime().Add(checkoutSettle), true
}

// readText is file p of r when it is text (UTF-8 without a NUL) within
// KeepFile.
func readText(r *os.Root, p string) (string, bool) {
	b, err := ReadRegular(r, filepath.FromSlash(p), KeepFile)
	if err != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", false
	}
	return string(b), true
}
