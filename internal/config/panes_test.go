package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/terminal"
)

// [panes] backend names the program that runs magnum's panes, for both
// daemons: herdr by default, in the Go defaults and the embedded file alike.
func TestThePanesBackendDefaultsToHerdr(t *testing.T) {
	d := Defaults()
	if d.Panes.Backend != terminal.BackendHerdr || d.PanesBackend() != "herdr" {
		t.Fatalf("Defaults(): [panes] backend %q, PanesBackend() %q; want herdr", d.Panes.Backend, d.PanesBackend())
	}
	cfg, _, err := loadUser(t, snapTOML)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Panes.Backend != "herdr" || cfg.PanesBackend() != "herdr" {
		t.Fatalf("the built-in defaults: [panes] backend %q, PanesBackend() %q; want herdr", cfg.Panes.Backend, cfg.PanesBackend())
	}
}

// A user layer without [panes] keeps herdr, and so does one that sets
// backend = "" (the key empty, read as herdr), or a base file with no
// [panes] at all.
func TestAnEmptyOrAbsentPanesBackendIsHerdr(t *testing.T) {
	for _, c := range []struct{ name, body, key string }{
		{"no [panes] in the user layer", snapTOML, "herdr"},
		{`backend = ""`, snapTOML + "\n[panes]\nbackend = \"\"\n", ""},
		{`backend = "herdr"`, snapTOML + "\n[panes]\nbackend = \"herdr\"\n", "herdr"},
	} {
		cfg, _, err := loadUser(t, c.body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if cfg.Panes.Backend != c.key || cfg.PanesBackend() != "herdr" {
			t.Errorf("%s: [panes] backend %q, PanesBackend() %q; want %q, read as herdr", c.name, cfg.Panes.Backend, cfg.PanesBackend(), c.key)
		}
	}
	home := t.TempDir()
	base := filepath.Join(home, "base.toml")
	if err := os.WriteFile(base, []byte(baseWithoutPanes(t)+snapTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadWithOptions(paths.Layout{Home: home}, base, LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PanesBackend() != "herdr" {
		t.Fatalf("a base with no [panes]: PanesBackend() %q, want herdr", cfg.PanesBackend())
	}
}

// baseWithoutPanes is config.defaults.toml with its [panes] table left out.
func baseWithoutPanes(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "config.defaults.toml"))
	if err != nil {
		t.Fatal(err)
	}
	head, rest, ok := strings.Cut(string(b), "\n[panes]\n")
	if !ok {
		t.Fatal("config.defaults.toml has no [panes] table")
	}
	_, tail, ok := strings.Cut(rest, "\n[")
	if !ok {
		t.Fatal("no table follows [panes] in config.defaults.toml")
	}
	return head + "\n[" + tail
}

// Only herdr is built: Rex, herdr-core, any other name and herdr's own name
// spelled otherwise are refused, in the user layer and on a config built in
// code alike, with the key and the one value taken named.
func TestOnlyTheHerdrBackendIsBuilt(t *testing.T) {
	for _, v := range []string{"rex", "herdr-core", "Herdr", "tmux"} {
		_, _, err := loadUser(t, snapTOML+"\n[panes]\nbackend = \""+v+"\"\n")
		for _, want := range []string{`panes.backend "` + v + `"`, `only "herdr"`} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("backend %q in the user layer: err = %v, want one containing %s", v, err, want)
			}
		}
		cfg := validPipelineConfig()
		cfg.Panes.Backend = v
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), `panes.backend "`+v+`"`) {
			t.Errorf("backend %q: Validate() = %v", v, err)
		}
	}
}
