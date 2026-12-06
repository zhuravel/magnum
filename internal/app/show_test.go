package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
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
// Mac's (with how magnum's server gets there), the Herdr app's (with the
// core session).
func TestShowPaneFocusesRaisesAndSaysWhere(t *testing.T) {
	for _, c := range []struct {
		b                terminal.Endpoint
		where, app, note string
	}{
		{terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/Users/zhuravel/.local/state/magnum/rex/server.sock"},
			"Rex session reviews, window talkable#5, block claude-judge", "Rex",
			"Rex for Mac shows magnum's Rex server once you add it as a host by its socket /Users/zhuravel/.local/state/magnum/rex/server.sock"},
		{terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/Users/zhuravel/.local/state/herdr-core/magnum/magnum.sock"},
			"herdr-core session magnum, space reviews, tab talkable#5, pane claude-judge", "Herdr", ""},
	} {
		f, p, raised, raise := showFixture(t, c.b)
		got, err := ShowPane(t.Context(), f, c.b, p.ID, raise)
		if err != nil {
			t.Fatalf("%s: %v", c.b.Backend, err)
		}
		if got.Where.String() != c.where || !got.Focused || got.Raised != c.app || got.Note != c.note {
			t.Errorf("%s: %+v (where %q); want focused at %q, %s raised, note %q", c.b.Backend, got, got.Where, c.where, c.app, c.note)
		}
		if !reflect.DeepEqual(focusCalls(f), []string{p.ID}) || !slices.Equal(*raised, []string{c.app}) {
			t.Errorf("%s: focused %q, raised %q", c.b.Backend, focusCalls(f), *raised)
		}
		if typed := f.Typed(p.ID); len(typed) != 0 {
			t.Errorf("%s: typed %q", c.b.Backend, typed)
		}
	}
}

// A backend with no Focuser, or one whose focus fails, still raises the app
// and says where the pane is, with why it was not focused, and is no error;
// a raise that fails is said too. A pane the backend does not list is the
// one error: nothing is focused or raised.
func TestShowPaneSaysWhereWhenItCannotFocus(t *testing.T) {
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/501/herdr-core/magnum.sock"}
	where := "herdr-core session magnum, space reviews, tab talkable#5, pane claude-judge"

	f, p, raised, raise := showFixture(t, hc)
	got, err := ShowPane(t.Context(), struct{ terminal.Backend }{f}, hc, p.ID, raise)
	if err != nil || got.Focused || got.Where.String() != where || got.Raised != "Herdr" ||
		got.Note != "not focused: herdr-core focuses no pane in this build" {
		t.Fatalf("no Focuser: %+v, %v", got, err)
	}
	if len(focusCalls(f)) != 0 || len(*raised) != 1 {
		t.Fatalf("no Focuser: focused %q, raised %q", focusCalls(f), *raised)
	}

	f, p, _, raise = showFixture(t, hc)
	f.Fail("Focus", fmt.Errorf("herdr-app do space.select: herdr-app: no Herdr window at /x/herdr-app.sock: %w", terminal.ErrUnavailable))
	got, err = ShowPane(t.Context(), f, hc, p.ID, raise)
	if err != nil || got.Focused || got.Raised != "Herdr" || !strings.HasPrefix(got.Note, "not focused: herdr-app do space.select: ") {
		t.Fatalf("a failed focus: %+v, %v", got, err)
	}

	f, p, _, _ = showFixture(t, hc)
	got, err = ShowPane(t.Context(), f, hc, p.ID, func(context.Context, string) error { return errors.New("open: no such app") })
	if err != nil || !got.Focused || got.Raised != "" || got.Note != "Herdr not raised: open: no such app" {
		t.Fatalf("a failed raise: %+v, %v", got, err)
	}

	f, p, _, _ = showFixture(t, hc)
	if got, err = ShowPane(t.Context(), f, hc, p.ID, nil); err != nil || !got.Focused || got.Raised != "" {
		t.Fatalf("no raise: %+v, %v", got, err)
	}

	f, _, raised, raise = showFixture(t, hc)
	if _, err := ShowPane(t.Context(), f, hc, "p99", raise); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("a pane the backend does not list: %v", err)
	}
	if len(focusCalls(f)) != 0 || len(*raised) != 0 {
		t.Fatalf("a gone pane: focused %q, raised %q", focusCalls(f), *raised)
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
