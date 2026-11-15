package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
)

// [linear] is off by default, in Defaults() and in the committed defaults:
// no key file, and nothing reads a Linear issue. The committed defaults
// carry the table, commented out.
func TestLinearIsOffByDefault(t *testing.T) {
	if l := Defaults().Linear; l != (Linear{}) || l.On() {
		t.Fatalf("linear defaults: %+v (on %v)", l, l.On())
	}
	cfg, err := loadCommittedWithLocal(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Linear != (Linear{}) || cfg.Linear.On() {
		t.Fatalf("the committed defaults: %+v", cfg.Linear)
	}
	defaults, err := os.ReadFile(filepath.Join(repoRoot(t), "config.defaults.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(defaults), "\n[linear]\n# token_file = \"\"") {
		t.Error("config.defaults.toml has no [linear] table with its token_file commented out")
	}
	if w := cfg.Warnings(); strings.Contains(strings.Join(w, "\n"), "linear") {
		t.Errorf("warnings with [linear] off: %q", w)
	}
}

// The key file must be a regular file only its owner can read or write: a
// missing one, one open to its group or others, or one that is no regular
// file is a warning naming it, never a config error (the factory refuses a
// Linear key's start with the cause, and a round goes on without the
// ticket). A private file warns nothing.
func TestALinearKeyFileIsAWarningNotAnError(t *testing.T) {
	cfg, _ := jiraConfig(t, Jira{})
	key := filepath.Join(t.TempDir(), "linear.key")
	if err := os.WriteFile(key, []byte("lin_api_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Linear = Linear{TokenFile: key}
	if !cfg.Linear.On() {
		t.Fatal("[linear] with a key file is not on")
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		if err := os.Chmod(key, mode); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("mode %04o: %v", mode, err)
		}
		if w := cfg.Warnings(); len(w) != 0 {
			t.Errorf("mode %04o: warnings %q", mode, w)
		}
	}
	for _, mode := range []os.FileMode{0o640, 0o644} {
		if err := os.Chmod(key, mode); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("mode %04o: %v, want a warning only", mode, err)
		}
		if w := strings.Join(cfg.Warnings(), "\n"); !strings.Contains(w, "linear.token_file "+key) || !strings.Contains(w, "chmod 600") {
			t.Errorf("mode %04o: warnings %q, want the key file named", mode, w)
		}
	}
	dir := t.TempDir()
	for file, want := range map[string]string{dir: "not a regular file", filepath.Join(dir, "missing.key"): "does not exist"} {
		cfg.Linear.TokenFile = file
		if err := cfg.Validate(); err != nil {
			t.Errorf("key file %s: %v", file, err)
		}
		if w := strings.Join(cfg.Warnings(), "\n"); !strings.Contains(w, "linear.token_file "+file) || !strings.Contains(w, want) {
			t.Errorf("key file %s: warnings %q, want %q", file, w, want)
		}
	}
}

// The user config's [linear] token_file overrides the base's, and a
// relative one is read beside the user config, as [jira]'s is.
func TestLinearKeyFileIsReadBesideTheUserConfig(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	user := filepath.Join(dir, "user", "config.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte("[linear]\ntoken_file = \"keys/linear.key\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(paths.Layout{Home: root, UserConfig: user}, filepath.Join(root, "config.defaults.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(user), "keys", "linear.key"); cfg.Linear.TokenFile != want || !cfg.Linear.On() {
		t.Fatalf("linear = %+v, want the key file %s", cfg.Linear, want)
	}
}
