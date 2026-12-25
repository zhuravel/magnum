package factory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx/gitxtest"
)

// Two gates of 2026-12-24 lost a test of this package to its rig: the rig
// pushed its first commit into its bare origin and cloned the origin at
// once, and the clone failed with "failed to copy file to
// '.../objects/maintenance.lock'", the lock of the maintenance the push's
// receive-pack had started in the origin. The rigs' git starts none: a
// commit and its push, traced, name the receive-pack and no maintenance.
func TestTheRigsGitStartsNoMaintenance(t *testing.T) {
	for name, rig := range map[string]func(t *testing.T) (run *execx.Real, work string){
		"the coding rig": func(t *testing.T) (*execx.Real, string) {
			t.Helper()
			r := newCodingRig(t)
			return r.real, r.work
		},
		"the copies rig": func(t *testing.T) (*execx.Real, string) {
			t.Helper()
			r := newCopiesRig(t, 1)
			return r.real, filepath.Join(r.root, "work")
		},
	} {
		t.Run(name, func(t *testing.T) {
			run, work := rig(t)
			trace := filepath.Join(t.TempDir(), "trace")
			traced := &execx.Real{BaseEnv: append(slices.Clone(run.BaseEnv), "GIT_TRACE2_EVENT="+trace)}
			git := func(args ...string) {
				t.Helper()
				if _, err := traced.Run(t.Context(), execx.Cmd{Name: "git", Args: append([]string{"-C", work}, args...)}); err != nil {
					t.Fatalf("git %v: %v", args, err)
				}
			}
			if err := os.WriteFile(filepath.Join(work, "README"), []byte("a second commit\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git("commit", "--quiet", "-am", "second")
			git("push", "--quiet", "origin", "master")
			children := gitxtest.Children(t, trace)
			if !slices.ContainsFunc(children, func(c string) bool { return strings.HasPrefix(c, "git-receive-pack ") }) {
				t.Fatalf("the trace names no receive-pack, so it proves nothing of the origin: %q", children)
			}
			if got := gitxtest.Maintenance(children); len(got) != 0 {
				t.Errorf("the rig's git started %q, want no maintenance", got)
			}
		})
	}
}
