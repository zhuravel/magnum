package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
)

// stagingQAEnv is a staging env whose QA is on: void at an https URL on the
// open internet, signed in by an absolute sign-in command.
func stagingQAEnv() FactoryStaging {
	return FactoryStaging{Name: "void", Branch: "staging-void", QA: "t:qa", URL: "https://void.example.com",
		SignIn: []string{"/usr/local/bin/qa-sign-in", "void"}}
}

// Staging QA's keys are checked by `magnum config` (Validate): with qa set,
// url must be an https:// URL on a host that is not this machine's, with no
// credentials, query or fragment, and sign_in must name the command that
// signs the factory's browser in, an absolute program (no shell, no PATH
// search: the same on a Mac and on a Linux server); settle is bounded
// (between 0, the 15-minute default, and 2 hours) and data is one line,
// with or without qa. A url, sign_in or settle without qa is inert, never an
// error.
func TestStagingQAKeysAreValidated(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(s *FactoryStaging)
		want []string
	}{
		"no url":             {func(s *FactoryStaging) { s.URL = "" }, []string{`staging "void": url must be the environment's https:// URL (qa is set)`}},
		"http url":           {func(s *FactoryStaging) { s.URL = "http://void.example.com" }, []string{`staging "void": url must be an https:// URL`}},
		"localhost":          {func(s *FactoryStaging) { s.URL = "https://localhost:3000" }, []string{`url "https://localhost:3000" is on this machine`}},
		"a .localhost host":  {func(s *FactoryStaging) { s.URL = "https://app.example.localhost" }, []string{"is on this machine"}},
		"the loopback":       {func(s *FactoryStaging) { s.URL = "https://127.0.0.1" }, []string{"is on this machine"}},
		"credentials in url": {func(s *FactoryStaging) { s.URL = "https://qa:secret@void.example.com" }, []string{"carries credentials"}},
		"a query":            {func(s *FactoryStaging) { s.URL = "https://void.example.com/?as=qa" }, []string{"has a query or a fragment"}},
		"no sign_in":         {func(s *FactoryStaging) { s.SignIn = nil }, []string{`staging "void": qa needs sign_in`}},
		"a bare sign_in":     {func(s *FactoryStaging) { s.SignIn = []string{"qa-sign-in"} }, []string{`sign_in's program must be an absolute path`, `"qa-sign-in"`}},
		"a shell line":       {func(s *FactoryStaging) { s.SignIn = []string{"zsh -c 'qa-sign-in void'"} }, []string{"must be an absolute path"}},
		"a control char":     {func(s *FactoryStaging) { s.SignIn = []string{"/usr/local/bin/qa-sign-in", "void\n"} }, []string{"sign_in holds a control character"}},
		"settle over 2h":     {func(s *FactoryStaging) { s.Settle = Duration{3 * time.Hour} }, []string{`staging "void": settle must be between 0`, "2h0m0s, got 3h0m0s"}},
		"a negative settle":  {func(s *FactoryStaging) { s.Settle = Duration{-time.Minute} }, []string{"settle must be between 0"}},
		"data on two lines":  {func(s *FactoryStaging) { s.Data = "a QA site\nnamed after the task" }, []string{`staging "void": data must be one line`}},
		"settle without qa":  {func(s *FactoryStaging) { s.QA, s.Settle = "", Duration{3 * time.Hour} }, []string{"settle must be between 0"}},
	} {
		cfg := validFactoryConfig()
		s := stagingQAEnv()
		tc.edit(&s)
		cfg.Factory.Repos[0].Staging = []FactoryStaging{s}
		err := cfg.Validate()
		if err == nil {
			t.Errorf("%s: valid, want %q", name, tc.want)
			continue
		}
		for _, w := range append([]string{"factory repo acme/app"}, tc.want...) {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %v, want %q in it", name, err, w)
			}
		}
	}
	for name, edit := range map[string]func(s *FactoryStaging){
		"as given":                     func(*FactoryStaging) {},
		"a settle of 1h":               func(s *FactoryStaging) { s.Settle = Duration{time.Hour} },
		"a url with a path":            func(s *FactoryStaging) { s.URL = "https://void.example.com/app" },
		"a Linux secret-tool wrapper":  func(s *FactoryStaging) { s.SignIn = []string{"/home/qa/bin/sign-in", "--env", "void"} },
		"url and sign_in without qa":   func(s *FactoryStaging) { s.QA, s.URL = "", "http://localhost" },
		"no QA keys at all":            func(s *FactoryStaging) { *s = FactoryStaging{Name: "void", Branch: "staging-void"} },
		"data of one line with no url": func(s *FactoryStaging) { s.QA, s.URL, s.Data = "", "", "a QA site named after the task" },
	} {
		cfg := validFactoryConfig()
		s := stagingQAEnv()
		edit(&s)
		cfg.Factory.Repos[0].Staging = []FactoryStaging{s}
		if err := cfg.Validate(); err != nil {
			t.Errorf("%s: %v, want it valid", name, err)
		}
	}
}

// Staging QA runs on an env only once its qa, url and sign_in are all set
// (QAOn): every key defaults off. Its settle defaults to 15 minutes, and its
// URL's host is its own, in lower case.
func TestStagingQAIsOffUntilQAURLAndSignInAreSet(t *testing.T) {
	s := stagingQAEnv()
	if !s.QAOn() || s.SettleFor() != DefaultStagingSettle || DefaultStagingSettle != 15*time.Minute {
		t.Fatalf("QAOn %v, settle %s: want on, 15m", s.QAOn(), s.SettleFor())
	}
	for name, edit := range map[string]func(s *FactoryStaging){
		"no qa":      func(s *FactoryStaging) { s.QA = "" },
		"no url":     func(s *FactoryStaging) { s.URL = "" },
		"no sign_in": func(s *FactoryStaging) { s.SignIn = nil },
		"none":       func(s *FactoryStaging) { *s = FactoryStaging{Name: "void", Branch: "staging-void"} },
	} {
		s := stagingQAEnv()
		edit(&s)
		if s.QAOn() {
			t.Errorf("%s: QA is on", name)
		}
	}
	s.Settle, s.URL = Duration{time.Hour}, "https://Void.Example.com/app"
	if s.SettleFor() != time.Hour || s.Host() != "void.example.com" {
		t.Errorf("settle %s, host %q; want 1h, void.example.com", s.SettleFor(), s.Host())
	}
}

// The sign-in command's program expands ~ (Load), so a Linux server's
// ~/bin wrapper of secret-tool or of a 0600 file is absolute, and a layer's
// decoded entry is left as it was.
func TestTheSignInCommandExpandsItsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := validFactoryConfig()
	layer := []string{"~/bin/qa-sign-in", "~/not-the-program"}
	s := stagingQAEnv()
	s.SignIn = layer
	cfg.Factory.Repos[0].Staging = []FactoryStaging{s}
	cfg.expandFactory()
	got := cfg.Factory.Repos[0].Staging[0].SignIn
	if want := []string{filepath.Join(home, "bin", "qa-sign-in"), "~/not-the-program"}; !slices.Equal(got, want) {
		t.Fatalf("sign_in %q, want %q: the program expands, its arguments stay", got, want)
	}
	if layer[0] != "~/bin/qa-sign-in" {
		t.Errorf("the layer's entry became %q", layer[0])
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A staging entry names a branch a deploy pushes to (R46, later): only a
// staging-<name> branch, never master, main, the repository's base or
// anything that starts with production, whatever the name says.
func TestAStagingBranchMustBeAStagingBranchAndNeverTheBaseOrProduction(t *testing.T) {
	for _, tc := range []struct {
		branch, base string
		want         []string
	}{
		{"", "master", []string{`staging "void" needs a branch`}},
		{"master", "master", []string{`staging "void": branch "master"`, "never master, main, the base or production"}},
		{"main", "master", []string{`staging "void": branch "main"`, "never master, main, the base or production"}},
		{"production-x", "master", []string{`staging "void": branch "production-x"`, "never master, main, the base or production"}},
		{"Production", "master", []string{`staging "void": branch "Production"`, "never master, main, the base or production"}},
		{"staging-trunk", "staging-trunk", []string{`staging "void": branch "staging-trunk"`, "never master, main, the base or production"}},
		{"staging_void", "master", []string{`staging "void": branch "staging_void" must match ^staging-[a-z0-9-]+$`}},
		{"staging-", "master", []string{`branch "staging-" must match`}},
		{"staging-Void", "master", []string{`branch "staging-Void" must match`}},
		{"void", "master", []string{`branch "void" must match`}},
	} {
		cfg := validFactoryConfig()
		cfg.Factory.Repos[0].Base = tc.base
		cfg.Factory.Repos[0].Staging = []FactoryStaging{{Name: "void", Branch: tc.branch}}
		err := cfg.Validate()
		if err == nil {
			t.Errorf("branch %q on base %q: valid, want an error", tc.branch, tc.base)
			continue
		}
		wantError(t, err, append([]string{"factory repo acme/app"}, tc.want...)...)
	}
	for _, ok := range []string{"void", "bart", "eu-2"} {
		cfg := validFactoryConfig()
		cfg.Factory.Repos[0].Staging = []FactoryStaging{{Name: ok, Branch: "staging-" + ok}}
		if err := cfg.Validate(); err != nil {
			t.Errorf("%s on staging-%s: %v", ok, ok, err)
		}
	}
}

// An environment's branch is staging-<its name>: the deploys record a
// deployment of the environment by that name, and the status reads the
// deployments of the environment the branch names.
func TestAStagingBranchIsStagingAndTheEnvironmentsName(t *testing.T) {
	for _, tc := range []struct{ name, branch string }{{"void", "staging-bart"}, {"Void", "staging-void"}, {"eu", "staging-eu-2"}} {
		cfg := validFactoryConfig()
		cfg.Factory.Repos[0].Staging = []FactoryStaging{{Name: tc.name, Branch: tc.branch}}
		wantError(t, cfg.Validate(), "factory repo acme/app", fmt.Sprintf("staging %q: branch %q must be staging-%s", tc.name, tc.branch, tc.name))
	}
}

// Stagings is a repository's staging environments in the order its
// [[factory.repo]] lists them, the repository named in any case; none for a
// repository without the block or without staging entries.
func TestStagingsAreTheRepositorysEntriesInOrder(t *testing.T) {
	cfg := validFactoryConfig()
	want := []FactoryStaging{
		{Name: "void", Branch: "staging-void", QA: "t:qa", URL: "https://void.example.com", SignIn: []string{"/usr/local/bin/qa-sign-in", "void"}},
		{Name: "bart", Branch: "staging-bart"},
		{Name: "bastion", Branch: "staging-bastion", After: "void"},
	}
	cfg.Factory.Repos[0].Staging = slices.Clone(want)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"acme/app", "Acme/App"} {
		if got := cfg.Stagings(repo); !reflect.DeepEqual(got, want) {
			t.Errorf("Stagings(%q) = %+v, want %+v", repo, got, want)
		}
	}
	got := cfg.Stagings("acme/app")
	got[0].Name = "changed"
	if cfg.Factory.Repos[0].Staging[0].Name != "void" {
		t.Error("Stagings returned the config's own slice: a caller's edit reached the config")
	}
	if got := cfg.Stagings("acme/other"); len(got) != 0 {
		t.Errorf("Stagings of a repository without a block = %+v, want none", got)
	}
	cfg.Factory.Repos[0].Staging = nil
	if got := cfg.Stagings("acme/app"); len(got) != 0 {
		t.Errorf("Stagings of a block without staging entries = %+v, want none", got)
	}
}

// [staging] mirror_dir defaults to <state dir>/staging, expands ~, and must
// be absolute.
func TestTheStagingMirrorDirDefaultsUnderTheStateDir(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	layout := paths.Layout{Home: dir, StateDir: state, DataDir: filepath.Join(dir, "data"), UserConfig: filepath.Join(dir, "user.toml")}
	cfg, err := LoadWithOptions(layout, "", LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(state, "staging"); cfg.Staging.MirrorDir != want {
		t.Errorf("mirror_dir = %q, want %q", cfg.Staging.MirrorDir, want)
	}

	if err := os.WriteFile(layout.UserConfig, []byte("[staging]\nmirror_dir = \"/Volumes/External/magnum-staging\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(layout, ""); err != nil {
		t.Fatal(err)
	}
	if want := "/Volumes/External/magnum-staging"; cfg.Staging.MirrorDir != want {
		t.Errorf("mirror_dir = %q, want the user's %q", cfg.Staging.MirrorDir, want)
	}

	if err := os.WriteFile(layout.UserConfig, []byte("[staging]\nmirror_dir = \"~/mirrors\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(layout, ""); err != nil {
		t.Fatal(err)
	}
	if want := paths.Expand("~/mirrors"); cfg.Staging.MirrorDir != want {
		t.Errorf("mirror_dir = %q, want ~ expanded: %q", cfg.Staging.MirrorDir, want)
	}

	if err := os.WriteFile(layout.UserConfig, []byte("[staging]\nmirror_dir = \"mirrors\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(layout, "")
	wantError(t, err, "staging.mirror_dir must be absolute")

	for _, root := range []string{"/Volumes", "/Volumes/", "/Volumes/Work", "/volumes/Work", "/VOLUMES"} {
		if err := os.WriteFile(layout.UserConfig, []byte("[staging]\nmirror_dir = \""+root+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = Load(layout, "")
		wantError(t, err, "staging.mirror_dir", "a directory on a volume, not /Volumes or a volume's root")
	}
}

// [staging] stale_cleanup is "push" by default (the operator's decision:
// magnum cleans a stale resolution by itself and tells after), takes "ask"
// and "off", and refuses anything else.
func TestStaleCleanupDefaultsToPushAndTakesAskAndOff(t *testing.T) {
	dir := t.TempDir()
	layout := paths.Layout{Home: dir, StateDir: filepath.Join(dir, "state"), DataDir: filepath.Join(dir, "data"), UserConfig: filepath.Join(dir, "user.toml")}
	cfg, err := LoadWithOptions(layout, "", LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Staging.StaleCleanup != StaleCleanupPush {
		t.Errorf("stale_cleanup = %q, want push", cfg.Staging.StaleCleanup)
	}
	for _, mode := range []string{StaleCleanupAsk, StaleCleanupOff} {
		if err := os.WriteFile(layout.UserConfig, []byte("[staging]\nstale_cleanup = \""+mode+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if cfg, err = Load(layout, ""); err != nil || cfg.Staging.StaleCleanup != mode {
			t.Errorf("stale_cleanup %q: %v, %v", mode, cfg.Staging.StaleCleanup, err)
		}
	}
	if err := os.WriteFile(layout.UserConfig, []byte("[staging]\nstale_cleanup = \"always\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(layout, "")
	wantError(t, err, `staging.stale_cleanup must be "push", "ask" or "off"`)
}
