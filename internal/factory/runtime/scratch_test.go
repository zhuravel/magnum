package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/scratch"
)

// The factory's panes get their folders under the factory's own root on
// their copy's volume, never the review daemon's: a Claude role's gets
// TMPDIR and CLAUDE_CODE_TMPDIR, a Codex role's TMPDIR.
func TestAFactoryPaneGetsItsScratchFolderUnderTheFactorysRoot(t *testing.T) {
	g := newRig(t)
	vol := filepath.Dir(g.copy)
	g.scratch = scratch.New(scratch.Factory, "/Users/zhuravel").WithDevice(func(p string) (uint64, error) { // the home folder on another disk
		if p == vol || strings.HasPrefix(p, vol+"/") {
			return 2, nil
		}
		return 1, nil
	})
	g.restart()
	g.launch("fx-repro", "fx-cause")
	root := filepath.Join(vol, scratch.Top, scratch.Factory)
	claude, codex := g.session("fx-repro").Env, g.session("fx-cause").Env
	for name, env := range map[string]map[string]string{"fx-repro": claude, "fx-cause": codex} {
		if dir := env["TMPDIR"]; filepath.Dir(dir) != root {
			t.Fatalf("%s's TMPDIR %q, want its folder in %s", name, dir, root)
		}
		if _, err := os.Stat(env["TMPDIR"]); err != nil {
			t.Fatalf("%s's folder: %v", name, err)
		}
	}
	if claude["CLAUDE_CODE_TMPDIR"] != claude["TMPDIR"] || codex["CLAUDE_CODE_TMPDIR"] != "" {
		t.Fatalf("CLAUDE_CODE_TMPDIR: claude's %q, codex's %q", claude["CLAUDE_CODE_TMPDIR"], codex["CLAUDE_CODE_TMPDIR"])
	}
}
