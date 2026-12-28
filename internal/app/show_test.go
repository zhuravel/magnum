package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/opener"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// showFixture is a fake backend on binding b with one tab of a PR, its
// judge's pane labeled, and a raise that records the apps it raises.
func showFixture(t *testing.T, b terminal.Endpoint) (*terminaltest.Fake, terminal.Pane, *[]string, func(context.Context, string) error) {
	t.Helper()
	f := terminaltest.NewFake(b, terminal.Traits{Splits: true})
	_, p, err := f.Open(t.Context(), terminal.GroupSpec{Label: "talkable#5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Label(t.Context(), p.ID, "claude-judge"); err != nil {
		t.Fatal(err)
	}
	var raised []string
	return f, p, &raised, func(_ context.Context, app string) error { raised = append(raised, app); return nil }
}

func focusCalls(f *terminaltest.Fake) []string {
	var out []string
	for _, c := range f.Calls() {
		if c.Method == "Focus" {
			out = append(out, c.Target)
		}
	}
	return out
}

// ShowPane off herdr focuses the pane in its backend, raises the app its
// panes show in and says where the pane is in that app's words: Rex for
// Mac's (with, as its hint, how magnum's server gets there), the Herdr
// app's (with the core session). A focused pane needs no window opened.
func TestShowPaneFocusesRaisesAndSaysWhere(t *testing.T) {
	for _, c := range []struct {
		b                terminal.Endpoint
		where, app, hint string
	}{
		{terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/Users/zhuravel/.local/state/magnum/rex/server.sock"},
			"Rex session reviews, window talkable#5, block claude-judge", "Rex",
			"Rex for Mac shows magnum's Rex server once you add it as a host by its socket /Users/zhuravel/.local/state/magnum/rex/server.sock"},
		{terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/Users/zhuravel/.local/state/herdr-core/magnum/magnum.sock"},
			"herdr-core session magnum, space reviews, tab talkable#5, pane claude-judge", "Herdr", ""},
	} {
		f, p, raised, raise := showFixture(t, c.b)
		got, err := ShowPane(t.Context(), f, c.b, p.ID, ShowOptions{Raise: raise, Window: magnumsWindow})
		if err != nil {
			t.Fatalf("%s: %v", c.b.Backend, err)
		}
		if got.Where.String() != c.where || !got.Focused || got.Raised != c.app || got.Note != "" || got.Hint != c.hint {
			t.Errorf("%s: %+v (where %q); want focused at %q, %s raised, no note, hint %q", c.b.Backend, got, got.Where, c.where, c.app, c.hint)
		}
		if !reflect.DeepEqual(focusCalls(f), []string{p.ID}) || !slices.Equal(*raised, []string{c.app}) {
			t.Errorf("%s: focused %q, raised %q", c.b.Backend, focusCalls(f), *raised)
		}
		if typed := f.Typed(p.ID); len(typed) != 0 {
			t.Errorf("%s: typed %q", c.b.Backend, typed)
		}
	}
}

// magnumsWindow is how magnum's Herdr window is opened in the tests' Panes
// (Panes.Window), on magnum's core session at its own socket.
const magnumsWindow = "open magnum's Herdr window with: open -n -a Herdr --env HC_SESSION=magnum --env HERDR_APP_HOME=/Users/zhuravel/.config/herdr-app-magnum"

// A backend with no Focuser, or one whose focus fails, says where the pane
// is and why it was not focused, and is no error; it raises no app, since
// the app's window in front could be one that does not show magnum's panes
// (on herdr-core your own Herdr window), or a launch of the app with none
// open, and says so: on herdr-core with the command that opens magnum's
// Herdr window (ShowOptions.Window), on Rex with no such command. A raise
// that fails after a focus is said too. A pane the backend does not list is
// the one error: nothing is focused or raised.
func TestShowPaneSaysWhereWhenItCannotFocus(t *testing.T) {
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/501/herdr-core/magnum.sock"}
	where := "herdr-core session magnum, space reviews, tab talkable#5, pane claude-judge"
	notRaised := "Herdr not raised: the pane is not focused; " + magnumsWindow

	f, p, raised, raise := showFixture(t, hc)
	got, err := ShowPane(t.Context(), struct{ terminal.Backend }{f}, hc, p.ID, ShowOptions{Raise: raise, Window: magnumsWindow})
	if err != nil || got.Focused || got.Where.String() != where || got.Raised != "" ||
		got.Note != "not focused: herdr-core focuses no pane in this build; "+notRaised {
		t.Fatalf("no Focuser: %+v, %v", got, err)
	}
	if len(focusCalls(f)) != 0 || len(*raised) != 0 {
		t.Fatalf("no Focuser: focused %q, raised %q", focusCalls(f), *raised)
	}

	f, p, raised, raise = showFixture(t, hc)
	f.Fail("Focus", fmt.Errorf("herdr-app do space.select: herdr-app: no Herdr window at /x/herdr-app.sock: %w", terminal.ErrUnavailable))
	got, err = ShowPane(t.Context(), f, hc, p.ID, ShowOptions{Raise: raise, Window: magnumsWindow})
	if err != nil || got.Focused || got.Raised != "" || !strings.HasPrefix(got.Note, "not focused: herdr-app do space.select: ") ||
		!strings.HasSuffix(got.Note, "; "+notRaised) || len(*raised) != 0 {
		t.Fatalf("a failed focus: %+v, %v, raised %q", got, err, *raised)
	}

	f, p, raised, raise = showFixture(t, hc)
	f.Fail("Focus", errors.New("herdr-app do tab.select: the Herdr window refused: no tab"))
	if got, err = ShowPane(t.Context(), f, hc, p.ID, ShowOptions{Window: magnumsWindow}); err != nil || got.Raised != "" ||
		got.Note != "not focused: herdr-app do tab.select: the Herdr window refused: no tab; "+magnumsWindow {
		t.Fatalf("a failed focus with no raise asked (--no-reveal): %+v, %v", got, err)
	}
	if got, err = ShowPane(t.Context(), f, hc, p.ID, ShowOptions{Raise: raise}); err != nil || got.Raised != "" || len(*raised) != 0 ||
		got.Note != "not focused: herdr-app do tab.select: the Herdr window refused: no tab; Herdr not raised: the pane is not focused" {
		t.Fatalf("a failed focus with no window to open (app_home empty): %+v, %v, raised %q", got, err, *raised)
	}

	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/tmp/magnum-rex.sock"}
	f, p, raised, raise = showFixture(t, rex)
	f.Fail("Focus", errors.New("rex do: block not found"))
	got, err = ShowPane(t.Context(), f, rex, p.ID, ShowOptions{Raise: raise})
	if err != nil || got.Raised != "" || len(*raised) != 0 ||
		got.Note != "not focused: rex do: block not found; Rex not raised: the pane is not focused" ||
		got.Hint != "Rex for Mac shows magnum's Rex server once you add it as a host by its socket /tmp/magnum-rex.sock" {
		t.Fatalf("Rex, a failed focus: %+v, %v, raised %q", got, err, *raised)
	}

	f, p, _, _ = showFixture(t, hc)
	got, err = ShowPane(t.Context(), f, hc, p.ID, ShowOptions{Raise: func(context.Context, string) error { return errors.New("open: no such app") },
		Window: magnumsWindow})
	if err != nil || !got.Focused || got.Raised != "" || got.Note != "Herdr not raised: open: no such app" {
		t.Fatalf("a failed raise: %+v, %v", got, err)
	}

	f, p, _, _ = showFixture(t, hc)
	if got, err = ShowPane(t.Context(), f, hc, p.ID, ShowOptions{}); err != nil || !got.Focused || got.Raised != "" || got.Note != "" {
		t.Fatalf("no raise: %+v, %v", got, err)
	}

	f, _, raised, raise = showFixture(t, hc)
	if _, err := ShowPane(t.Context(), f, hc, "p99", ShowOptions{Raise: raise, Window: magnumsWindow}); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("a pane the backend does not list: %v", err)
	}
	if len(focusCalls(f)) != 0 || len(*raised) != 0 {
		t.Fatalf("a gone pane: focused %q, raised %q", focusCalls(f), *raised)
	}
}

// Panes.Show raises the app through the runner (`open -a`) only once the
// pane is focused, and gives Panes.Window when it is not.
func TestPanesShowRaisesTheAppOnlyOverAFocusedPane(t *testing.T) {
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/501/herdr-core/magnum.sock"}
	f, p, _, _ := showFixture(t, hc)
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"/usr/bin/open"}}}}
	panes := Panes{Terminal: f, Binding: hc, Window: magnumsWindow}
	if got, err := panes.Show(t.Context(), run, p.ID, true); err != nil || !got.Focused || got.Raised != "Herdr" {
		t.Fatalf("focused: %+v, %v", got, err)
	}
	f.Fail("Focus", fmt.Errorf("no Herdr window: %w", terminal.ErrUnavailable))
	got, err := panes.Show(t.Context(), run, p.ID, true)
	if err != nil || got.Focused || got.Raised != "" || !strings.HasSuffix(got.Note, "; "+magnumsWindow) {
		t.Fatalf("not focused: %+v, %v", got, err)
	}
	if opens := run.CallsWithPrefix("/usr/bin/open"); len(opens) != 1 || strings.Join(opens[0].Args, " ") != "-a Herdr" {
		t.Fatalf("opened %+v, want Herdr raised once, after the focus", opens)
	}
}

// Off macOS a show still focuses the pane and says where it is, but raises
// no app: its note says to bring the app to the front on your Mac, and
// nothing runs (no `open`).
func TestOffMacOSAShowRaisesNoAppAndSaysWhatToDoOnTheMac(t *testing.T) {
	t.Cleanup(execx.SetHostOS("linux"))
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/1001/herdr-core/magnum.sock"}
	f, p, _, _ := showFixture(t, hc)
	run := &execx.Fake{}
	got, err := Panes{Terminal: f, Binding: hc}.Show(t.Context(), run, p.ID, true)
	if err != nil || !got.Focused || got.Raised != "" || !strings.HasPrefix(got.Note, "Herdr not raised: ") ||
		!strings.HasSuffix(got.Note, "bring Herdr to the front on your Mac") {
		t.Fatalf("a show off macOS: %+v, %v", got, err)
	}
	if len(run.Calls) != 0 {
		t.Fatalf("ran %v off macOS", run.Calls)
	}
}

// A pane you ask for off macOS is shown by your own machine when it is
// connected, which raises its window itself: nothing runs here. On macOS and
// off herdr-core the panes stay as they are.
func TestOffMacOSYourMachineShowsThePane(t *testing.T) {
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/1001/herdr-core/magnum.sock"}
	open := func() Panes {
		b, err := hcterm.New(hc)
		if err != nil {
			t.Fatal(err)
		}
		return Panes{Terminal: b.WithApp(hcterm.App{Home: "/home/magnum/app"}), Binding: hc, Window: "how"}
	}
	restore := execx.SetHostOS("darwin")
	if p := open().OnYourMachine("/nowhere/opener.sock"); p.yours || p.Window != "how" {
		t.Errorf("on macOS the panes changed: %+v", p)
	}
	restore()
	t.Cleanup(execx.SetHostOS("linux"))
	p := open().OnYourMachine("/nowhere/opener.sock")
	b, _ := p.Terminal.(*hcterm.Backend)
	if !p.yours || p.Window != "" || b.App().Show == nil {
		t.Fatalf("off macOS: %+v", p)
	}
	if err := b.App().Show(t.Context(), "reviews", "mg-abc", "t5y"); !errors.Is(err, opener.ErrNobody) || strings.Contains(err.Error(), "/nowhere") {
		t.Errorf("no machine is connected: %v", err)
	}
	f, pane, _, _ := showFixture(t, hc)
	fake := Panes{Terminal: f, Binding: hc}
	if got := fake.OnYourMachine("/nowhere/opener.sock"); got.yours {
		t.Error("a terminal that is not herdr-core's is shown by your machine")
	}
	fake.yours = true
	run := &execx.Fake{}
	got, err := fake.Show(t.Context(), run, pane.ID, true)
	if err != nil || !got.Focused || got.Raised != reveal.AppHerdr || got.Note != "" || len(run.Calls) != 0 {
		t.Errorf("shown %+v, %v, ran %v; want focused and raised by your machine", got, err, run.Calls)
	}
}

// The command that opens magnum's Herdr window (`open -a Herdr` by name,
// which LaunchServices finds wherever the app is) names the core session
// of the binding's socket and [herdr_core] app_home, quoted for a shell,
// only at that session's own socket (config.HerdrCoreSocket): the app
// follows HC_SESSION alone, to that socket. At any other socket, another
// shape, hc's runtime layout or the session's under another state folder,
// that command would open a window on another core (or start one), so it
// names the core and the home instead. There is none off herdr-core, and
// none with no app_home (HERDR_APP_HOME empty would open your own window).
func TestPanesOnHerdrCoreNameTheCommandThatOpensMagnumsHerdrWindow(t *testing.T) {
	fake := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		return terminaltest.NewFake(b, terminal.Traits{}), nil
	}
	elsewhere := filepath.Join(t.TempDir(), "herdr-core", "magnum", "magnum.sock")
	for _, c := range []struct {
		name, backend, socket, session, home, want string
	}{
		{"the defaults", terminal.BackendHerdrCore, config.HerdrCoreSocket("magnum"), "magnum",
			"/Users/zhuravel/.config/herdr-app-magnum", magnumsWindow},
		{"the binding's session", terminal.BackendHerdrCore, config.HerdrCoreSocket("mg2"), "magnum",
			"/Users/zhuravel/.config/herdr-app-magnum",
			"open magnum's Herdr window with: open -n -a Herdr --env HC_SESSION=mg2 --env HERDR_APP_HOME=/Users/zhuravel/.config/herdr-app-magnum"},
		{"a home with a space", terminal.BackendHerdrCore, config.HerdrCoreSocket("magnum"), "magnum",
			"/Users/zhuravel/Library/Herdr Homes/magnum",
			"open magnum's Herdr window with: open -n -a Herdr --env HC_SESSION=magnum --env HERDR_APP_HOME='/Users/zhuravel/Library/Herdr Homes/magnum'"},
		{"a socket of another shape", terminal.BackendHerdrCore, "/tmp/magnum-hc.sock", "magnum",
			"/Users/zhuravel/Library/Herdr Homes/magnum",
			"open a Herdr app window on the core at /tmp/magnum-hc.sock with HERDR_APP_HOME='/Users/zhuravel/Library/Herdr Homes/magnum'"},
		{"hc's runtime layout", terminal.BackendHerdrCore, "/run/user/501/herdr-core/magnum.sock", "magnum",
			"/Users/zhuravel/.config/herdr-app-magnum",
			"open a Herdr app window on the core at /run/user/501/herdr-core/magnum.sock with HERDR_APP_HOME=/Users/zhuravel/.config/herdr-app-magnum"},
		{"the session's layout in another state folder", terminal.BackendHerdrCore, elsewhere, "magnum",
			"/Users/zhuravel/.config/herdr-app-magnum",
			"open a Herdr app window on the core at " + elsewhere + " with HERDR_APP_HOME=/Users/zhuravel/.config/herdr-app-magnum"},
		{"no session's name in the socket", terminal.BackendHerdrCore, config.HerdrCoreSocket(""), "magnum",
			"/Users/zhuravel/.config/herdr-app-magnum",
			"open a Herdr app window on the core at " + config.HerdrCoreSocket("") + " with HERDR_APP_HOME=/Users/zhuravel/.config/herdr-app-magnum"},
		{"no app_home", terminal.BackendHerdrCore, config.HerdrCoreSocket("magnum"), "magnum", "", ""},
		{"Rex", terminal.BackendRex, "/tmp/magnum-rex.sock", "magnum", "/Users/zhuravel/.config/herdr-app-magnum", ""},
	} {
		cfg := config.Defaults()
		cfg.HerdrCore.Session, cfg.HerdrCore.AppHome = c.session, c.home
		p, err := OpenPanesWith(cfg, terminal.Endpoint{Backend: c.backend, Name: "reviews", Socket: c.socket}, nil, fake)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if p.Window != c.want {
			t.Errorf("%s: Window %q, want %q", c.name, p.Window, c.want)
		}
	}
}

// HerdrWindow gives no command without a session or a home: an empty
// HC_SESSION would open your own core session, an empty HERDR_APP_HOME your
// own window.
func TestHerdrWindowNeedsASessionAndAHome(t *testing.T) {
	home := "/Users/zhuravel/.config/herdr-app-magnum"
	if got := HerdrWindow("", home); got != "" {
		t.Errorf("HerdrWindow with no session = %q, want none", got)
	}
	if got := HerdrWindow("magnum", ""); got != "" {
		t.Errorf("HerdrWindow with no home = %q, want none", got)
	}
	if got, want := HerdrWindow("magnum", home), "open -n -a Herdr --env HC_SESSION=magnum --env HERDR_APP_HOME="+home; got != want {
		t.Errorf("HerdrWindow = %q, want %q", got, want)
	}
}

// Off macOS no Herdr app opens (no `open`, no screen of yours): the note
// names the core the panes are on and says the window is not here, never a
// command that would run on this machine.
func TestOffMacOSTheHerdrWindowNoteOpensNoApp(t *testing.T) {
	t.Cleanup(execx.SetHostOS("linux"))
	sock := "/run/user/1001/herdr-core/magnum.sock"
	want := "no Herdr app window opens on this machine, which is not your Mac: the panes are on the core at " + sock
	if got := herdrWindowNote(sock, "/home/magnum/.config/herdr-app-magnum"); got != want {
		t.Errorf("herdrWindowNote = %q, want %q", got, want)
	}
	if got := herdrWindowNote(sock, ""); got != "" {
		t.Errorf("herdrWindowNote with no home = %q, want none", got)
	}
}

// The note of how to open magnum's Herdr window needs a core's socket and
// a home (the S11 review's P3-7): with either missing it says nothing,
// never a command or a core at an empty path; at a session's own socket it
// is HerdrWindow's command, at any other the core and the home.
func TestTheHerdrWindowNoteNeedsASocketAndAHome(t *testing.T) {
	home := "/Users/zhuravel/.config/herdr-app-magnum"
	own := config.HerdrCoreSocket("magnum")
	for _, c := range []struct{ socket, home, want string }{
		{"", home, ""},
		{own, "", ""},
		{own, home, magnumsWindow},
		{"/tmp/magnum-test-hc.sock", home, "open a Herdr app window on the core at /tmp/magnum-test-hc.sock with HERDR_APP_HOME=" + home},
	} {
		if got := herdrWindowNote(c.socket, c.home); got != c.want {
			t.Errorf("herdrWindowNote(%q, %q) = %q, want %q", c.socket, c.home, got, c.want)
		}
	}
}

// The core session a herdr-core binding names is its socket's, as hc lays
// it out (<session>/<session>.sock, or <session>.sock); "" for another
// shape.
func TestTheCoreSessionIsTheSocketsName(t *testing.T) {
	for sock, want := range map[string]string{
		"/Users/zhuravel/.local/state/herdr-core/magnum/magnum.sock": "magnum",
		"/run/user/501/herdr-core/magnum.sock":                       "magnum",
		"/tmp/magnum-test-hc.sock":                                   "",
		"":                                                           "",
	} {
		if got := coreSession(sock); got != want {
			t.Errorf("coreSession(%q) = %q, want %q", sock, got, want)
		}
	}
}

// openAdapter gives herdr-core's adapter the Herdr app window the config
// names ([herdr_core] app_home) and the app's CLI it finds.
func TestTheHerdrCoreAdapterFocusesInTheConfiguredWindow(t *testing.T) {
	cfg := config.Defaults()
	cfg.HerdrCore.AppHome = paths.Expand("~/.config/herdr-app-magnum")
	b, err := openAdapter(cfg, terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/501/herdr-core/magnum.sock"})
	if err != nil {
		t.Fatal(err)
	}
	hc, ok := b.(*hcterm.Backend)
	if !ok {
		t.Fatalf("openAdapter gave %T", b)
	}
	home, _ := os.UserHomeDir()
	if got := hc.App(); got.Home != cfg.HerdrCore.AppHome || got.Bin != hcterm.FindApp(home) {
		t.Fatalf("the adapter's app %+v, want home %s", got, cfg.HerdrCore.AppHome)
	}
}

// openAdapter starts the new panes of each backend at its configured size
// ([rex] size, [herdr_core] size: 200x50 by default; bridge T1, F2), and at
// the backend's own where the config says "".
func TestEachAdapterStartsItsPanesAtTheConfiguredSize(t *testing.T) {
	dir := t.TempDir()
	rexBin := filepath.Join(dir, "rex")
	if err := os.WriteFile(rexBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Rex.Binary = rexBin
	cfg.HerdrCore.Size = "160x48"
	rex, err := openAdapter(cfg, terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock")})
	if err != nil {
		t.Fatal(err)
	}
	if got := rex.(*rexterm.Backend).Size(); got != (terminal.Size{Cols: 200, Rows: 50}) {
		t.Errorf("Rex's adapter starts its blocks at %#v, want the default 200x50", got)
	}
	hc, err := openAdapter(cfg, terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: filepath.Join(dir, "hc.sock")})
	if err != nil {
		t.Fatal(err)
	}
	if got := hc.(*hcterm.Backend).Size(); got != (terminal.Size{Cols: 160, Rows: 48}) {
		t.Errorf("herdr-core's adapter starts its terminals at %#v, want [herdr_core] size 160x48", got)
	}
	cfg.Rex.Size = ""
	rex, err = openAdapter(cfg, terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock")})
	if err != nil {
		t.Fatal(err)
	}
	if got := rex.(*rexterm.Backend).Size(); got != (terminal.Size{}) {
		t.Errorf("[rex] size \"\" gives %#v, want Rex's own (the zero Size)", got)
	}
}
