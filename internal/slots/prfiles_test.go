package slots

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// The files below belong to the pull request: its commit (Gemfile.lock,
// db/schema.rb) or the code its setup runs (tmp/.worktree-db-slug). A file
// it commits as a symlink is refused, even one to a plain file outside the
// checkout; /dev/zero and a FIFO are refused before anything is read or an
// open waits; a file past its cap is refused without being read.

// refusedKinds are the files a checkout may leave that magnum does not read.
var refusedKinds = []string{"symlink outside", "symlink to /dev/zero", "fifo", "over the cap"}

// plantRefused makes path a file of kind: a symlink to a plain file outside
// the checkout holding text, a symlink to /dev/zero, a FIFO, or a sparse
// file of limit+1 bytes.
func plantRefused(t *testing.T, kind, path, text string, limit int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	switch kind {
	case "symlink outside":
		outside := filepath.Join(t.TempDir(), "outside")
		writeFile(t, outside, text)
		err = os.Symlink(outside, path)
	case "symlink to /dev/zero":
		err = os.Symlink("/dev/zero", path)
	case "fifo":
		err = syscall.Mkfifo(path, 0o600)
	case "over the cap":
		sparseFile(t, path, limit+1)
	default:
		t.Fatalf("unknown kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// sparseFile makes path a file of size bytes without writing them.
func sparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	writeFile(t, path, "")
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// refused reports whether err is fsx.ReadRegular's refusal.
func refused(err error) bool {
	return errors.Is(err, fsx.ErrNotRegular) || errors.Is(err, fsx.ErrTooLarge)
}

// soon fails the test when fn does not return within a few seconds.
func soon(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked", what)
	}
}

func TestLockHashRefusesALockfileThePRCommitsAsASymlinkOrPastItsCap(t *testing.T) {
	t.Parallel()
	for _, kind := range refusedKinds {
		for _, name := range LockFiles {
			t.Run(kind+" "+name, func(t *testing.T) {
				dir := t.TempDir()
				plantRefused(t, kind, filepath.Join(dir, name), "GEM\n", lockFileMax)
				var err error
				soon(t, "lockHash", func() { _, err = lockHash(dir, nil) })
				if !refused(err) {
					t.Fatalf("lockHash = %v, want a refusal", err)
				}
			})
		}
	}
	// A lockfile at its cap is still hashed.
	dir := t.TempDir()
	sparseFile(t, filepath.Join(dir, "pnpm-lock.yaml"), lockFileMax)
	if _, err := lockHash(dir, nil); err != nil {
		t.Fatalf("lockHash at the cap: %v", err)
	}
}

// The hash a slot records moves with a lockfile of LockFiles or a
// post_checkout command and with nothing else. A missing lockfile adds
// nothing, so a name added to LockFiles later reinstalls only the slots
// whose checkout has that file. The value is pinned: a change of the hash's
// input makes every slot run post_checkout once, and must be meant.
func TestTheLockHashMovesOnlyWithTheLockfilesAndTheCommands(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "Gemfile.lock"), "GEM v1\n")
	cmds := []string{"bundle install"}
	hash := func(cmds []string) string {
		t.Helper()
		got, err := lockHash(dir, cmds)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := hash(cmds)
	if want := "49d89a582d67bad4ff588e4e26c0145af7647688e811b949e4790ca6436b2c2d"; base != want {
		t.Errorf("lockHash = %s, want the pinned %s", base, want)
	}
	writeFile(t, filepath.Join(dir, "README"), "not a lockfile\n")
	if got := hash(cmds); got != base {
		t.Errorf("a file outside LockFiles moved the hash to %s", got)
	}
	for _, other := range [][]string{nil, {"bundle install", "yarn install"}, {"bundle  install"}, {"bundle", "install"}} {
		if hash(other) == base {
			t.Errorf("commands %q hash as %q do", other, cmds)
		}
	}
	for _, name := range LockFiles[1:] {
		writeFile(t, filepath.Join(dir, name), "")
		if hash(cmds) == base {
			t.Errorf("an empty %s hashes as a missing one", name)
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if got := hash(cmds); got != base {
		t.Errorf("lockHash after the files went = %s, want %s", got, base)
	}
	// The files of post_checkout_paths: none keeps the pinned hash (a pool
	// without the key reruns nothing), each line and their split move it.
	files := func(lines ...string) string {
		t.Helper()
		got, err := lockHash(dir, cmds, lines...)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := files(); got != base {
		t.Errorf("no files of post_checkout_paths moved the hash to %s", got)
	}
	one := files("100644 aaaa app/packs/a.js")
	seen := map[string]string{base: "none"}
	for _, lines := range [][]string{
		{"100644 aaaa app/packs/a.js"},
		{"100644 bbbb app/packs/a.js"},
		{"100644 aaaa app/packs/a.js", "100644 cccc app/packs/b.scss"},
		{"100644 aaaa app/packs/a.js100644 cccc app/packs/b.scss"},
	} {
		got := files(lines...)
		if prev, dup := seen[got]; dup {
			t.Errorf("files %q hash as %s do", lines, prev)
		}
		seen[got] = strings.Join(lines, "|")
	}
	if files("100644 aaaa app/packs/a.js") != one {
		t.Error("the same files hash apart")
	}
}

// A checkout whose Gemfile.lock is a symlink to /dev/zero fails its deps
// step at once: post_checkout does not run against it and lock_sha keeps
// the hash it had.
func TestDepsRunsNothingForALockfileItRefuses(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	before := store.Deref(sl.LockSHA)
	lock := filepath.Join(sl.Path, "Gemfile.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	plantRefused(t, "symlink to /dev/zero", lock, "", 0)
	h.clearScripts()
	var err error
	soon(t, "deps", func() { err = h.m.deps(h.ctx, sl, h.pool, nil) })
	if !errors.Is(err, fsx.ErrNotRegular) {
		t.Fatalf("deps = %v, want fsx.ErrNotRegular", err)
	}
	if n := len(h.scriptCalls(h.pool.PostCheckout[0])); n != 0 {
		t.Errorf("post_checkout ran %d times", n)
	}
	if got := store.Deref(h.slot(sl.Name).LockSHA); got != before {
		t.Errorf("lock_sha = %q, want %q", got, before)
	}
}

func TestSchemaVersionRefusesASchemaThePRCommitsAsASymlinkOrPastItsCap(t *testing.T) {
	t.Parallel()
	for _, kind := range refusedKinds {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			plantRefused(t, kind, filepath.Join(dir, SchemaFile), schemaRB("2026_01_01_000000"), schemaFileMax)
			var (
				v   string
				ok  bool
				err error
			)
			soon(t, "schemaVersion", func() { v, ok, err = schemaVersion(dir) })
			if !refused(err) || ok || v != "" {
				t.Fatalf("schemaVersion = %q, %v, %v; want a refusal", v, ok, err)
			}
		})
	}
	if v, ok, err := schemaVersion(t.TempDir()); v != "" || ok || err != nil {
		t.Errorf("no schema: %q, %v, %v", v, ok, err)
	}
}

func TestTheSlugMarkerIsReadOnlyFromARegularFileOfItsCheckout(t *testing.T) {
	t.Parallel()
	withDatabases := config.Pool{Databases: []string{"app__{slug}"}}
	for _, kind := range refusedKinds {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			plantRefused(t, kind, filepath.Join(dir, MarkerFile), "review1\n", markerMax)
			var err, verr error
			var slug, perPR string
			soon(t, "the marker's readers", func() {
				slug, err = ReadMarker(dir)
				verr = verifyMarker(dir, "review1", withDatabases)
				perPR = perPRDBSlug(store.Slot{Path: dir}, PerPRPlan{Slug: PRSlug(5), Setup: []Hook{{Type: HookSetup, Command: "bin/setup"}}})
			})
			if slug != "" || !refused(err) {
				t.Errorf("ReadMarker = %q, %v; want a refusal", slug, err)
			}
			if !errors.Is(verr, ErrVerify) || !refused(verr) {
				t.Errorf("verifyMarker = %v, want ErrVerify for a refused marker", verr)
			}
			if want := DBSlug(PRSlug(5)); perPR != want {
				t.Errorf("perPRDBSlug = %q, want the default %q", perPR, want)
			}
		})
	}
	dir := t.TempDir()
	if _, err := ReadMarker(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing marker: %v, want fs.ErrNotExist", err)
	}
	writeFile(t, filepath.Join(dir, MarkerFile), " review1\n")
	if slug, err := ReadMarker(dir); slug != "review1" || err != nil {
		t.Errorf("ReadMarker = %q, %v", slug, err)
	}
	if err := verifyMarker(dir, "review1", withDatabases); err != nil {
		t.Errorf("verifyMarker: %v", err)
	}
}
