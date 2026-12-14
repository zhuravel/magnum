package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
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

// [panes] backend and factory take herdr, Rex and herdr-core (bridge S11),
// each with its section: the user layer and a config built in code load,
// and each side's destination is that backend's ([rex]'s session on its
// socket, [herdr_core]'s space on its core's). Any other name, herdr's own
// spelled otherwise too, is refused as unknown, with the key and the value
// named.
func TestEachPanesBackendIsSelectableWithItsSection(t *testing.T) {
	for _, key := range []string{"backend", "factory"} {
		name := map[string]string{"backend": "reviews", "factory": "factory"}[key]
		for _, b := range []string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore} {
			// The test's state dir is too deep for a unix socket: a short one.
			cfg, _, err := loadUser(t, snapTOML+"\n[panes]\n"+key+" = \""+b+"\"\n\n[rex]\nsocket = \"/tmp/magnum-test-rex.sock\"\n")
			if err != nil {
				t.Errorf("%s %q in the user layer: %v", key, b, err)
				continue
			}
			side, got := cfg.ReviewPanes(), cfg.PanesBackend()
			if key == "factory" {
				side, got = cfg.FactoryPanes(), cfg.PanesFactory()
			}
			want := map[string]terminal.Endpoint{
				terminal.BackendHerdr:     side, // herdr's sessions as every build named them
				terminal.BackendRex:       {Backend: terminal.BackendRex, Name: name, Socket: cfg.Rex.Socket},
				terminal.BackendHerdrCore: {Backend: terminal.BackendHerdrCore, Name: name, Socket: cfg.HerdrCore.Socket},
			}[b]
			if got != b || side != want || side.BackendName() != b {
				t.Errorf("%s %q: the backend reads %q, the side's destination %+v; want %+v", key, b, got, side, want)
			}
			c := validPipelineConfig()
			if key == "backend" {
				c.Panes.Backend = b
			} else {
				c.Panes.Factory = b
			}
			if err := c.Validate(); err != nil {
				t.Errorf("%s %q built in code: Validate() = %v", key, b, err)
			}
		}
		for _, v := range []string{"Herdr", "tmux", "Rex"} {
			_, _, err := loadUser(t, snapTOML+"\n[panes]\n"+key+" = \""+v+"\"\n")
			for _, want := range []string{`panes.` + key + ` "` + v + `"`, `"herdr", "rex" or "herdr-core"`} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s %q in the user layer: err = %v, want one containing %s", key, v, err, want)
				}
			}
		}
	}
}

// A selected backend's socket must fit a unix socket's path (sun_path: 103
// bytes and the NUL), or its server could never listen there: refused for
// the backend [panes] selects, for either side, and said once; the same
// path where nothing selects the backend loads, as `magnum panes up`
// checks it for a trial.
func TestASelectedBackendsSocketMustFitAUnixSocket(t *testing.T) {
	long := "/tmp/" + strings.Repeat("s", 100) + ".sock"
	for _, c := range []struct{ backend, section, key string }{
		{terminal.BackendRex, "[rex]\nsocket", "rex.socket"},
		{terminal.BackendHerdrCore, "[herdr_core]\nsocket", "herdr_core.socket"},
	} {
		body := snapTOML + "\n" + c.section + " = \"" + long + "\"\n"
		if _, _, err := loadUser(t, body); err != nil {
			t.Errorf("%s not selected: a long %s refused: %v", c.backend, c.key, err)
		}
		for _, sel := range []string{"backend = \"" + c.backend + "\"", "factory = \"" + c.backend + "\"",
			"backend = \"" + c.backend + "\"\nfactory = \"" + c.backend + "\""} {
			_, _, err := loadUser(t, body+"\n[panes]\n"+sel+"\n")
			if err == nil || !strings.Contains(err.Error(), c.key) || !strings.Contains(err.Error(), "at most 103") ||
				strings.Count(err.Error(), "at most 103") != 1 {
				t.Errorf("%s with a long %s: err = %v, want the socket refused once, named, with its limit", sel, c.key, err)
			}
		}
	}
	fits := "/tmp/" + strings.Repeat("s", 93) + ".sock" // 103 bytes
	if _, _, err := loadUser(t, snapTOML+"\n[rex]\nsocket = \""+fits+"\"\n[panes]\nbackend = \"rex\"\n"); err != nil {
		t.Errorf("a socket of %d bytes: %v", len(fits), err)
	}
}

// The refusals of S6 and S7 hold with the backend selected, as before:
// Rex for Mac's own server, the Herdr app's own core session and its
// socket, and the Herdr app's own home.
func TestTheRefusalsOfYourOwnServersHoldWithTheBackendSelected(t *testing.T) {
	for _, c := range []struct{ backend, body, want string }{
		{"rex", "[rex]\nsocket = \"~/Library/Application Support/rex/server.sock\"\n", `is the socket of Rex for Mac's own server`},
		{"herdr-core", "[herdr_core]\nsession = \"default\"\n", `is the Herdr app's own session`},
		{"herdr-core", "[herdr_core]\nsocket = \"~/.local/state/herdr-core/default/default.sock\"\n", `is the socket of the Herdr app's own core session`},
		{"herdr-core", "[herdr_core]\napp_home = \"~/.config/herdr-app\"\n", `is the home of the Herdr app's own window`},
	} {
		for _, key := range []string{"backend", "factory"} {
			_, _, err := loadUser(t, snapTOML+"\n[panes]\n"+key+" = \""+c.backend+"\"\n\n"+c.body)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s = %q with %q: err = %v, want one containing %s", key, c.backend, c.body, err, c.want)
			}
		}
	}
}

// [panes] factory is the factory's backend: "" (the default) follows
// backend, and a value of its own wins over it (D4).
func TestThePanesFactoryFollowsTheBackendUnlessSet(t *testing.T) {
	d := Defaults()
	if d.Panes.Factory != "" || d.PanesFactory() != terminal.BackendHerdr {
		t.Fatalf("Defaults(): [panes] factory %q, PanesFactory() %q; want \"\", herdr", d.Panes.Factory, d.PanesFactory())
	}
	cfg, _, err := loadUser(t, snapTOML+"\n[panes]\nfactory = \"herdr\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Panes.Factory != "herdr" || cfg.PanesFactory() != "herdr" {
		t.Fatalf("factory = \"herdr\": %q, PanesFactory() %q", cfg.Panes.Factory, cfg.PanesFactory())
	}
	// Built in code: "" follows the backend, a value of its own does not.
	c := Defaults()
	c.Panes.Backend = terminal.BackendHerdrCore
	if got := c.PanesFactory(); got != terminal.BackendHerdrCore {
		t.Fatalf("factory \"\" under backend herdr-core: PanesFactory() = %q, want herdr-core", got)
	}
	c.Panes.Factory = terminal.BackendHerdr
	if got := c.PanesFactory(); got != terminal.BackendHerdr {
		t.Fatalf("factory herdr under backend herdr-core: PanesFactory() = %q, want herdr", got)
	}
}

// [rex] and [herdr_core] carry the plan's defaults in the embedded file,
// which loads standalone: magnum's own Rex server under the state dir, its
// sessions reviews and factory; one herdr-core session magnum on its own
// socket, its spaces reviews and factory.
func TestTheRexAndHerdrCoreTablesHaveTheirDefaults(t *testing.T) {
	root := repoRoot(t)
	home := t.TempDir()
	cfg, err := LoadWithOptions(paths.Layout{Home: home}, filepath.Join(root, "config.defaults.toml"), LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatalf("config.defaults.toml does not load standalone: %v", err)
	}
	state := paths.Layout{Home: home}.State()
	wantRex := Rex{Binary: "", Socket: filepath.Join(state, "rex", "server.sock"), StateDir: filepath.Join(state, "rex"),
		ReviewSession: "reviews", FactorySession: "factory", MaxWindows: 256, Size: "200x50"}
	if cfg.Rex != wantRex {
		t.Errorf("[rex] = %+v, want %+v", cfg.Rex, wantRex)
	}
	wantHC := HerdrCore{Binary: "", Session: "magnum", Socket: paths.Expand("~/.local/state/herdr-core/magnum/magnum.sock"),
		ReviewSpace: "reviews", FactorySpace: "factory", AppHome: paths.Expand("~/.config/herdr-app-magnum"), Size: "200x50"}
	if cfg.HerdrCore != wantHC {
		t.Errorf("[herdr_core] = %+v, want %+v", cfg.HerdrCore, wantHC)
	}
	d := Defaults()
	if d.Rex.ReviewSession != "reviews" || d.Rex.FactorySession != "factory" || d.Rex.MaxWindows != 256 ||
		d.HerdrCore.Session != "magnum" || d.HerdrCore.ReviewSpace != "reviews" || d.HerdrCore.FactorySpace != "factory" ||
		d.HerdrCore.AppHome != "~/.config/herdr-app-magnum" || d.Rex.Size != "200x50" || d.HerdrCore.Size != "200x50" {
		t.Errorf("Defaults(): [rex] %+v, [herdr_core] %+v", d.Rex, d.HerdrCore)
	}
}

// The user layer sets [rex] and [herdr_core] key by key: a socket, a state
// dir and a session of its own, a socket that follows a state dir it moved,
// and a core socket that follows the session it names.
func TestTheUserLayerSetsRexAndHerdrCoreKeyByKey(t *testing.T) {
	cfg, _, err := loadUser(t, snapTOML+"\n[rex]\nstate_dir = \"~/rex-state\"\nreview_session = \"magnum-reviews\"\n"+
		"\n[herdr_core]\nsession = \"mg\"\nfactory_space = \"tasks\"\nbinary = \"/opt/hc/bin/hc\"\napp_home = \"~/herdr-app-mg\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := paths.Expand("~/rex-state"); cfg.Rex.StateDir != want || cfg.Rex.Socket != filepath.Join(want, "server.sock") {
		t.Errorf("[rex] state_dir %q, socket %q; want %s and its server.sock", cfg.Rex.StateDir, cfg.Rex.Socket, want)
	}
	if cfg.Rex.ReviewSession != "magnum-reviews" || cfg.Rex.FactorySession != "factory" {
		t.Errorf("[rex] sessions %q, %q", cfg.Rex.ReviewSession, cfg.Rex.FactorySession)
	}
	if want := (terminal.Size{Cols: 200, Rows: 50}); cfg.Rex.PaneSize() != want || cfg.HerdrCore.PaneSize() != want {
		t.Errorf("the default pane sizes: [rex] %+v, [herdr_core] %+v; want %+v", cfg.Rex.PaneSize(), cfg.HerdrCore.PaneSize(), want)
	}
	if cfg.HerdrCore.Session != "mg" || cfg.HerdrCore.Socket != paths.Expand("~/.local/state/herdr-core/mg/mg.sock") ||
		cfg.HerdrCore.ReviewSpace != "reviews" || cfg.HerdrCore.FactorySpace != "tasks" || cfg.HerdrCore.Binary != "/opt/hc/bin/hc" ||
		cfg.HerdrCore.AppHome != paths.Expand("~/herdr-app-mg") {
		t.Errorf("[herdr_core] = %+v", cfg.HerdrCore)
	}
}

// Off macOS hc keeps a session's socket under $XDG_RUNTIME_DIR when that is
// set ($XDG_RUNTIME_DIR/herdr-core/<session>.sock), and so does the default
// socket of [herdr_core] session; without it, and always on macOS, the
// socket is the one under hc's state. Validation takes it as the session's.
func TestTheCoreSocketOffMacOSIsUnderTheRuntimeDirectory(t *testing.T) {
	state := paths.Expand("~/.local/state/herdr-core/mg/mg.sock")
	for _, c := range []struct{ goos, runtime, want string }{
		{"linux", "/run/user/1001", "/run/user/1001/herdr-core/mg.sock"},
		{"linux", "", state},
		{"darwin", "/run/user/1001", state},
	} {
		if got := herdrCoreSocketOn(c.goos, c.runtime, "mg"); got != c.want {
			t.Errorf("on %s with XDG_RUNTIME_DIR %q the socket is %q, want %q", c.goos, c.runtime, got, c.want)
		}
	}
	if got := HerdrCoreSocket("mg"); got != state {
		t.Errorf("a test binary's socket is %q, want macOS's %q", got, state)
	}

	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1001")
	t.Cleanup(execx.SetHostOS("linux"))
	cfg, _, err := loadUser(t, snapTOML+"\n[herdr_core]\nsession = \"mg\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/run/user/1001/herdr-core/mg.sock"; cfg.HerdrCore.Socket != want {
		t.Fatalf("[herdr_core] socket %q, want %q", cfg.HerdrCore.Socket, want)
	}
}

// [rex] size and [herdr_core] size are the size of magnum's new panes there
// (bridge T1, F2): COLSxROWS, or "" for the backend's own (Rex's 80x24,
// herdr-core's configured headless size).
func TestTheUserLayerSetsThePaneSizes(t *testing.T) {
	cfg, _, err := loadUser(t, snapTOML+"\n[rex]\nsize = \"160x48\"\n\n[herdr_core]\nsize = \"\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Rex.PaneSize(); got != (terminal.Size{Cols: 160, Rows: 48}) {
		t.Errorf("[rex] size 160x48 = %+v", got)
	}
	if got := cfg.HerdrCore.PaneSize(); got != (terminal.Size{}) {
		t.Errorf("[herdr_core] size \"\" = %+v, want the zero Size (the core's own)", got)
	}
}

// [rex] and [herdr_core] are checked as they load, though no daemon takes
// them yet: names Rex reads as a label alone and hc takes as a folder,
// two destinations apart, a positive window cap and absolute sockets.
func TestTheRexAndHerdrCoreKeysAreChecked(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{"[rex]\nreview_session = \"cafe\"\n", `rex.review_session "cafe"`},
		{"[rex]\nfactory_session = \"1234\"\n", `rex.factory_session "1234"`},
		{"[rex]\nreview_session = \"../x\"\n", `rex.review_session "../x"`},
		{"[rex]\nfactory_session = \"\"\n", `rex.factory_session ""`},
		{"[rex]\nfactory_session = \"reviews\"\n", "rex.review_session and rex.factory_session"},
		// Rex finds a session by its label in any case: one label for both.
		{"[rex]\nfactory_session = \"Reviews\"\n", "rex.review_session and rex.factory_session"},
		{"[rex]\nmax_windows = 0\n", "rex.max_windows"},
		{"[rex]\nsize = \"200\"\n", `rex.size "200" must be COLSxROWS`},
		{"[rex]\nsize = \"65536x50\"\n", `rex.size "65536x50"`},
		{"[herdr_core]\nsize = \"200x0\"\n", `herdr_core.size "200x0" must be COLSxROWS`},
		{"[rex]\nsize = \"1001x50\"\n", `rex.size "1001x50" must be COLSxROWS from 80x24 to 1000x500`},
		{"[herdr_core]\nsize = \"80x23\"\n", `herdr_core.size "80x23" must be COLSxROWS from 80x24 to 1000x500`},
		{"[rex]\nsocket = \"rex.sock\"\n", "rex.socket"},
		{"[rex]\nstate_dir = \"state\"\n", "rex.state_dir"},
		{"[herdr_core]\nsession = \"../escape\"\n", `herdr_core.session "../escape"`},
		{"[herdr_core]\nsession = \"\"\n", `herdr_core.session ""`},
		{"[herdr_core]\nsession = \"default\"\n", `herdr_core.session "default" is the Herdr app's own session`},
		{"[herdr_core]\nsession = \"DEFAULT\"\n", `herdr_core.session "DEFAULT" is the Herdr app's own session`},
		{"[herdr_core]\nreview_space = \"\"\n", `herdr_core.review_space ""`},
		{"[herdr_core]\nfactory_space = \"reviews\"\n", "herdr_core.review_space and herdr_core.factory_space"},
		{"[herdr_core]\nsocket = \"hc.sock\"\n", "herdr_core.socket"},
		// Another core session's socket, the Herdr app's own above all (S7 review's P3-3).
		{"[herdr_core]\nsocket = \"~/.local/state/herdr-core/default/default.sock\"\n", `is the socket of the Herdr app's own core session`},
		{"[herdr_core]\nsocket = \"~/.local/state/herdr-core/Default/Default.sock\"\n", `is the socket of the Herdr app's own core session`},
		{"[herdr_core]\nsocket = \"/run/user/501/herdr-core/DEFAULT.sock\"\n", `is the socket of the Herdr app's own core session`},
		{"[herdr_core]\nsocket = \"/tmp/default/hc.sock\"\n", `is the socket of the Herdr app's own core session`},
		{"[herdr_core]\nsocket = \"~/.local/state/herdr-core/reviews/reviews.sock\"\n", `is the socket of core session "reviews", not of herdr_core.session "magnum"`},
		{"[herdr_core]\nsocket = \"/run/user/501/herdr-core/factory.sock\"\n", `is the socket of core session "factory", not of herdr_core.session "magnum"`},
		// The Herdr app's own home: its window shows your core session, not magnum's.
		{"[herdr_core]\napp_home = \"~/.config/herdr-app\"\n", `herdr_core.app_home "` + paths.Expand("~/.config/herdr-app") + `" is the home of the Herdr app's own window`},
		{"[herdr_core]\napp_home = \"~/.config/herdr-app/\"\n", `is the home of the Herdr app's own window`},
		{"[herdr_core]\napp_home = \"" + paths.Expand("~/.config/herdr-app") + "/\"\n", `is the home of the Herdr app's own window`},
		{"[herdr_core]\napp_home = \"~/.config/Herdr-App\"\n", `is the home of the Herdr app's own window`},
		{"[herdr_core]\napp_home = \"herdr-app-magnum\"\n", "herdr_core.app_home must be absolute"},
		{"[rex]\nsocket = \"~/Library/Application Support/rex/server.sock\"\n", `is the socket of Rex for Mac's own server`},
		{"[rex]\nsocket = \"~/library/application support/Rex/Server.sock\"\n", `is the socket of Rex for Mac's own server`},
		{"[rex]\nstate_dir = \"~/Library/Application Support/rex\"\n", `is the socket of Rex for Mac's own server`},
	} {
		_, _, err := loadUser(t, snapTOML+"\n"+c.body)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want one containing %s", c.body, err, c.want)
		}
	}
}

// The Herdr app's own home is refused by what it is, not by how it is
// spelled: a link to it or to a folder above it (both sides resolved, so a
// ~/.config that is itself a link counts too), in any case, and
// $XDG_CONFIG_HOME/herdr-app, the app's own home when that variable is set
// (its app_dir). Another home beside it loads, linked or not, also before
// it exists.
func TestTheHerdrAppsOwnHomeIsRefusedThroughALinkAndXDG(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dotfiles := filepath.Join(home, "dotfiles", "config")
	yours := filepath.Join(dotfiles, "herdr-app")
	if err := os.MkdirAll(yours, 0o755); err != nil {
		t.Fatal(err)
	}
	link := func(target, at string) string {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(home, at)); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(home, at)
	}
	link(dotfiles, ".config") // ~/.config is a link: ~/.config/herdr-app is dotfiles/config/herdr-app
	window := link(yours, "magnum-window")
	cfgDir := link(filepath.Join(home, ".config"), "cfg")
	for _, h := range []string{yours, window, filepath.Join(cfgDir, "herdr-app"), filepath.Join(cfgDir, "Herdr-App") + "/"} {
		if err := CheckHerdrAppHome(h); err == nil || !strings.Contains(err.Error(), "is the home of the Herdr app's own window") {
			t.Errorf("CheckHerdrAppHome(%q) = %v, want the refusal of your own window's home", h, err)
		}
	}
	xdg := filepath.Join(home, "xdg")
	for _, h := range []string{filepath.Join(xdg, "herdr-app"), filepath.Join(cfgDir, "herdr-app-magnum"), filepath.Join(home, ".config", "herdr-app-magnum")} {
		if err := CheckHerdrAppHome(h); err != nil {
			t.Errorf("XDG_CONFIG_HOME unset: CheckHerdrAppHome(%q) = %v, want none", h, err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)
	for _, h := range []string{filepath.Join(xdg, "herdr-app"), filepath.Join(xdg, "herdr-app") + "/", window} {
		if err := CheckHerdrAppHome(h); err == nil || !strings.Contains(err.Error(), "is the home of the Herdr app's own window") {
			t.Errorf("XDG_CONFIG_HOME set: CheckHerdrAppHome(%q) = %v, want the refusal", h, err)
		}
	}
	if err := CheckHerdrAppHome(filepath.Join(xdg, "herdr-app-magnum")); err != nil {
		t.Errorf("XDG_CONFIG_HOME set, another home: %v", err)
	}
	if _, _, err := loadUser(t, snapTOML+"\n[herdr_core]\napp_home = \"~/magnum-window\"\n"); err == nil ||
		!strings.Contains(err.Error(), "is the home of the Herdr app's own window") {
		t.Errorf("Load of a link to your window's home: %v", err)
	}
	// Before your window ever ran, its home is not there: the folders above
	// it still resolve.
	if err := os.Remove(yours); err != nil {
		t.Fatal(err)
	}
	if err := CheckHerdrAppHome(filepath.Join(cfgDir, "herdr-app")); err == nil {
		t.Error("a home not made yet, through a link to the folder above it: no refusal")
	}
}

// A link to the Herdr app's own home before that home is made (a dangling
// link, absolute or relative, or a link to such a link) is that home all
// the same: once your window makes it, magnum's focus would switch your
// window. A loop of links is no home of yours, and the check ends.
func TestADanglingLinkToTheHerdrAppsOwnHomeIsRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := func(target, at string) string {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(home, at)); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(home, at)
	}
	yours := filepath.Join(home, ".config", "herdr-app") // not made: your window never ran
	// A relative link reads from the folder it is in, not from the link
	// that led there: deep/er/w is ../../.config/herdr-app, reached as sub/w.
	if err := os.MkdirAll(filepath.Join(home, "deep", "er"), 0o755); err != nil {
		t.Fatal(err)
	}
	link(filepath.Join("..", "..", ".config", "herdr-app"), filepath.Join("deep", "er", "w"))
	viaLink := filepath.Join(link(filepath.Join(home, "deep", "er"), "sub"), "w")
	for _, h := range []string{link(yours, "window"), link(".config/herdr-app", "relative-window"), link(filepath.Join(home, "window"), "window-of-a-link"), viaLink} {
		if err := CheckHerdrAppHome(h); err == nil || !strings.Contains(err.Error(), "is the home of the Herdr app's own window") {
			t.Errorf("CheckHerdrAppHome(%q), a dangling link to your window's home = %v, want the refusal", h, err)
		}
	}
	if _, _, err := loadUser(t, snapTOML+"\n[herdr_core]\napp_home = \"~/window\"\n"); err == nil ||
		!strings.Contains(err.Error(), "is the home of the Herdr app's own window") {
		t.Errorf("Load of a dangling link to your window's home: %v", err)
	}
	for _, h := range []string{link(filepath.Join(home, ".config", "herdr-app-magnum"), "magnum-window"), link(filepath.Join(home, "loop-b"), "loop-a"),
		link(filepath.Join(home, "loop-a"), "loop-b")} {
		if err := CheckHerdrAppHome(h); err != nil {
			t.Errorf("CheckHerdrAppHome(%q) = %v, want none", h, err)
		}
	}
}

// A socket of the session's own, in either of hc's layouts, or of another
// shape, loads; so does a Rex socket that is not Rex for Mac's.
func TestTheSessionsOwnSocketsLoad(t *testing.T) {
	for _, body := range []string{
		"[herdr_core]\nsocket = \"~/.local/state/herdr-core/magnum/magnum.sock\"\n",
		"[herdr_core]\nsocket = \"/run/user/501/herdr-core/Magnum.sock\"\n",
		"[herdr_core]\nsession = \"mg\"\nsocket = \"/tmp/magnum-test-hc.sock\"\n",
		"[rex]\nsocket = \"~/Library/Application Support/magnum-rex/server.sock\"\n",
		"[rex]\nstate_dir = \"~/rex-state\"\n",
		"[herdr_core]\napp_home = \"\"\n", // no window: magnum focuses nothing in the app
		"[herdr_core]\napp_home = \"~/.config/herdr-app-work\"\n",
	} {
		if _, _, err := loadUser(t, snapTOML+"\n"+body); err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// The destinations of the panes follow [panes]: on herdr the herdr sessions
// as every build named them; on Rex the sessions [rex] names on magnum's
// own server, one socket; on herdr-core the spaces [herdr_core] names in its
// one core session. The factory's follow [panes] factory, the review's
// [panes] backend, and yours stays herdr's whatever they say (D7).
func TestThePanesDestinationsFollowTheBackends(t *testing.T) {
	cfg, _, err := loadUser(t, snapTOML+"\n[herdr]\nreview_session = \"reviews\"\n")
	if err != nil {
		t.Fatal(err)
	}
	herdrOf := func(s herdr.Session) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendHerdr, Name: s.Name, Socket: s.Socket}
	}
	if got, want := cfg.ReviewPanes(), herdrOf(cfg.ReviewHerdr()); got != want {
		t.Errorf("herdr: ReviewPanes() = %+v, want %+v", got, want)
	}
	if got, want := cfg.FactoryPanes(), herdrOf(cfg.FactoryHerdr()); got != want {
		t.Errorf("herdr: FactoryPanes() = %+v, want %+v", got, want)
	}
	yours := herdrOf(cfg.YourHerdr())
	if got := cfg.YourPanes(); got != yours {
		t.Errorf("YourPanes() = %+v, want %+v", got, yours)
	}

	cfg.Panes.Backend = terminal.BackendRex // built in code: Validate refuses it for now
	rex := func(name string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendRex, Name: name, Socket: cfg.Rex.Socket}
	}
	if got := cfg.ReviewPanes(); got != rex("reviews") {
		t.Errorf("rex: ReviewPanes() = %+v", got)
	}
	if got := cfg.FactoryPanes(); got != rex("factory") {
		t.Errorf("rex: FactoryPanes() = %+v", got)
	}
	if cfg.ReviewPanes().Same(cfg.FactoryPanes()) || cfg.YourPanes() != yours {
		t.Errorf("rex: the review and the factory's sessions are one destination, or yours moved: %+v", cfg.YourPanes())
	}

	cfg.Panes.Backend, cfg.Panes.Factory = terminal.BackendHerdrCore, terminal.BackendHerdr
	if got, want := cfg.ReviewPanes(), (terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: cfg.HerdrCore.Socket}); got != want {
		t.Errorf("herdr-core: ReviewPanes() = %+v, want %+v", got, want)
	}
	if got, want := cfg.FactoryPanes(), herdrOf(cfg.FactoryHerdr()); got != want {
		t.Errorf("herdr-core with the factory on herdr: FactoryPanes() = %+v, want %+v", got, want)
	}
}
