package gitxtest

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The gate failures of 2026-12-24: a rig pushed its first commit into its
// bare origin and cloned the origin at once, and the clone failed on
// objects/maintenance.lock, which the maintenance of the push's receiving
// side still held. With Global as its global configuration a fixture's git
// starts no maintenance: neither the commit in the work tree nor the
// receive-pack in the origin, which the trace must name for the proof to
// reach it.
func TestAFixturesGitStartsNoMaintenance(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	trace := filepath.Join(t.TempDir(), "trace")
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"GIT_CONFIG_GLOBAL=" + Global(t), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"LC_ALL=C", "GIT_TRACE2_EVENT=" + trace,
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}
	origin, work := filepath.Join(root, "origin.git"), filepath.Join(root, "work")
	for _, d := range []string{origin, work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(origin, "init", "--quiet", "--bare", "--template=", "-b", "master")
	git(work, "init", "--quiet", "--template=", "-b", "master")
	if err := os.WriteFile(filepath.Join(work, "README"), []byte("shop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(work, "add", "-A")
	git(work, "commit", "--quiet", "-m", "init")
	git(work, "remote", "add", "origin", origin)
	git(work, "push", "--quiet", "origin", "master")
	git(root, "clone", "--quiet", origin, filepath.Join(root, "shop"))

	children := Children(t, trace)
	if !slices.ContainsFunc(children, func(c string) bool { return strings.HasPrefix(c, "git-receive-pack ") }) {
		t.Fatalf("the trace names no receive-pack, so it proves nothing of the origin: %q", children)
	}
	if got := Maintenance(children); len(got) != 0 {
		t.Errorf("the fixture's git started %q, want no maintenance", got)
	}
	if _, err := os.Stat(filepath.Join(origin, "objects", "maintenance.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the origin holds objects/maintenance.lock after the push: %v", err)
	}
}
