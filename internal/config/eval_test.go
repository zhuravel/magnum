package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
)

// [eval] worktrees is "" by default (the state directory's, as before), takes
// a directory on an external disk as written, expands ~ to the home folder,
// and must be absolute and neither /Volumes nor a volume's root, where a
// directory created while the volume is away would be on the system disk.
func TestEvalWorktreesDefaultsToNoneExpandsTildeAndStaysOffAVolumesRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	layout := paths.Layout{Home: dir, StateDir: filepath.Join(dir, "state"), DataDir: filepath.Join(dir, "data"), UserConfig: filepath.Join(dir, "user.toml")}
	cfg, err := LoadWithOptions(layout, "", LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Eval.Worktrees != "" {
		t.Errorf("worktrees = %q, want none by default", cfg.Eval.Worktrees)
	}
	load := func(value string) (*Config, error) {
		t.Helper()
		if err := os.WriteFile(layout.UserConfig, []byte("[eval]\nworktrees = \""+value+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(layout, "")
	}
	for value, want := range map[string]string{
		"/Volumes/External/magnum-eval":  "/Volumes/External/magnum-eval",
		"/Volumes/External/magnum-eval/": "/Volumes/External/magnum-eval",
		"~/magnum-eval":                  filepath.Join(home, "magnum-eval"),
	} {
		cfg, err := load(value)
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		if cfg.Eval.Worktrees != want {
			t.Errorf("worktrees %q = %q, want %q", value, cfg.Eval.Worktrees, want)
		}
	}
	_, err = load("magnum-eval")
	wantError(t, err, "eval.worktrees must be absolute")
	for _, root := range []string{"/Volumes", "/Volumes/", "/Volumes/External", "/volumes/External", "/VOLUMES"} {
		_, err := load(root)
		wantError(t, err, "eval.worktrees", "a directory on a volume, not /Volumes or a volume's root")
	}
}
