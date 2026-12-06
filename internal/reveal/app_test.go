package reveal

import (
	"errors"
	"reflect"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Off herdr the app a backend's panes show in is Rex for Mac or the Herdr
// app; herdr's own client is Reveal's, so it has none here.
func TestTheAppOfABackendIsTheAppItsPanesShowIn(t *testing.T) {
	for backend, want := range map[string]string{
		terminal.BackendRex: "Rex", terminal.BackendHerdrCore: "Herdr",
		terminal.BackendHerdr: "", "": "", "tmux": "",
	} {
		if got := AppOf(backend); got != want {
			t.Errorf("AppOf(%q) = %q, want %q", backend, got, want)
		}
	}
}

// RaiseApp brings the app to the front with `open -a`, a step that changes
// the screen (a dry run prints it), and says nothing for no app.
func TestRaiseAppOpensTheAppByName(t *testing.T) {
	f := &execx.Fake{Rules: []execx.Rule{okRule(openBin)}}
	if err := RaiseApp(ctx(), f, "Rex"); err != nil {
		t.Fatal(err)
	}
	if got := names(f); !reflect.DeepEqual(got, []string{openBin + " -a Rex"}) {
		t.Fatalf("calls %q", got)
	}
	if !f.Calls[0].Mutates {
		t.Fatal("raising an app is not marked as a change: a dry run would run it")
	}
	if err := RaiseApp(ctx(), f, ""); err != nil || len(f.Calls) != 1 {
		t.Fatalf("no app: %v, calls %q", err, names(f))
	}
	boom := errors.New("LSOpenURLsWithRole() failed")
	f = &execx.Fake{Rules: []execx.Rule{errRule(boom, openBin)}}
	if err := RaiseApp(ctx(), f, "Herdr"); !errors.Is(err, boom) {
		t.Fatalf("a failed open: %v", err)
	}
}
