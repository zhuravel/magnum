package slots

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
)

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// freeDiskBytes reports the bytes available to unprivileged users on the
// filesystem holding path (or its nearest existing ancestor).
func freeDiskBytes(path string) (uint64, error) {
	p := filepath.Clean(path)
	for !fsx.Exists(p) {
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", p, err)
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil //nolint:unconvert // field types differ per OS
}

// Caps on the checkout files a slot reads (fsx.ReadRegular): the pull
// request controls them. A large application's lockfile (Gemfile.lock,
// pnpm-lock.yaml, yarn.lock) or db/schema.rb is under 1 MiB; the slug marker
// is one short line.
const (
	lockFileMax   = 16 << 20
	schemaFileMax = 16 << 20
	markerMax     = 4 << 10
)

// lockHash hashes the LockFiles that dir holds, the pool's post_checkout
// commands in their order and files, the lines git lists for the files of
// the pool's post_checkout_paths at the checkout's HEAD (pathsFiles), so a
// change of any of them reruns the commands. A missing lockfile adds
// nothing, and so do no files: a checkout whose files and commands stay as
// they are keeps its hash, also when a name joins LockFiles. A file adds its
// name, length and bytes, the commands come after them under a name no
// lockfile has, each with its length, and the lines last under a name of
// their own, so no two inputs hash alike.
// A lockfile that is a symlink or a special file (fsx.ErrNotRegular) or past
// lockFileMax (fsx.ErrTooLarge) is an error, never a hash: deps would
// otherwise skip post_checkout for the next checkout refused the same way,
// or run it against a file magnum would not read, and lock_sha would record
// a hash of nothing the checkout holds.
func lockHash(dir string, postCheckout []string, files ...string) (string, error) {
	h := sha256.New()
	for _, name := range LockFiles {
		b, err := fsx.ReadRegular(filepath.Join(dir, name), lockFileMax)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return "", fmt.Errorf("slots: hash %s: %w", name, err)
		default:
			fmt.Fprintf(h, "%s\x00%d\x00", name, len(b))
			h.Write(b)
		}
	}
	fmt.Fprintf(h, "post_checkout\x00%d\x00", len(postCheckout))
	for _, c := range postCheckout {
		fmt.Fprintf(h, "%d\x00%s", len(c), c)
	}
	if len(files) > 0 {
		fmt.Fprintf(h, "post_checkout_paths\x00%d\x00", len(files))
		for _, f := range files {
			fmt.Fprintf(h, "%d\x00%s", len(f), f)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// postCheckoutLock is lockHash of the checkout at dir for pool: its
// lockfiles, the pool's post_checkout commands and the files its
// post_checkout_paths match at HEAD (gitx.TreeFiles: mode, blob id and path
// of each), which git reads only when the pool names some, and tools, the
// versions of its mise_tools that were rendered into the checkout, so a slot
// that moves to another version installs its dependencies there.
func (m *Manager) postCheckoutLock(ctx context.Context, dir string, pool config.Pool, tools map[string]string) (string, error) {
	var files []string
	if len(pool.PostCheckoutPaths) > 0 {
		var err error
		if files, err = m.git.TreeFiles(ctx, dir, "HEAD", pool.PostCheckoutPaths...); err != nil {
			return "", fmt.Errorf("slots: files of post_checkout_paths: %w", err)
		}
	}
	lock, err := lockHash(dir, pool.PostCheckout, files...)
	if err != nil || len(tools) == 0 {
		return lock, err
	}
	lines := []string{lock}
	for _, tool := range sortedKeys(tools) {
		lines = append(lines, tool+"="+tools[tool])
	}
	return hashLines(lines), nil
}

// hashLines is the hash of lines, each with its length.
func hashLines(lines []string) string {
	h := sha256.New()
	for _, l := range lines {
		fmt.Fprintf(h, "%d\x00%s", len(l), l)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// under reports whether p is root or inside it (both canonical).
func under(p, root string) bool {
	if p == "" || root == "" {
		return false
	}
	p = fsx.Canon(p)
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

var schemaVersionRe = regexp.MustCompile(`define\(\s*version:\s*([0-9_]+)\s*\)`)

// schemaVersion returns the version in db/schema.rb with underscores removed
// (the form stored in schema_migrations). ok is false when there is none. A
// schema.rb that is a symlink or a special file, or past schemaFileMax, is
// an error (fsx.ReadRegular).
func schemaVersion(dir string) (version string, ok bool, err error) {
	b, err := fsx.ReadRegular(filepath.Join(dir, SchemaFile), schemaFileMax)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("slots: read %s: %w", SchemaFile, err)
	}
	m := schemaVersionRe.FindSubmatch(b)
	if m == nil {
		return "", false, nil
	}
	return strings.ReplaceAll(string(m[1]), "_", ""), true, nil
}

// ReadMarker returns dir's MarkerFile, the database slug its setup wrote,
// trimmed. The checkout's code writes it, so it is read with
// fsx.ReadRegular: a symlink or a special file is fsx.ErrNotRegular, one past
// 4 KiB fsx.ErrTooLarge, and a missing marker is fs.ErrNotExist.
func ReadMarker(dir string) (string, error) {
	b, err := fsx.ReadRegular(filepath.Join(dir, MarkerFile), markerMax)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// slotNumberForPath returns n such that pool.Path(n) == path.
func slotNumberForPath(pool config.Pool, path string) (int, bool) {
	tmpl, p := paths.Expand(pool.SlotPath), filepath.Clean(path)
	pre, _, ok := strings.Cut(tmpl, "{n}")
	if !ok || !TemplateRegexp(tmpl).MatchString(p) {
		return 0, false
	}
	digits := p[len(pre):]
	if i := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits = digits[:i]
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || fsx.Canon(pool.Path(n)) != fsx.Canon(path) {
		return 0, false
	}
	return n, true
}
