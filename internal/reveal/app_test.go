package reveal

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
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

// AppRuns asks LaunchServices for the pid of the running app by its name
// (`lsappinfo info -only pid <app>`), a read that changes nothing: a pid
// says it runs; no answer or no pid says it does not, and a read that
// failed is an error.
func TestAppRunsIsLaunchServicesPidOfTheApp(t *testing.T) {
	for _, c := range []struct {
		name string
		rule execx.Rule
		runs bool
		err  bool
	}{
		{"a pid", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout(`"pid"=4242` + "\n")}, true, false},
		// What lsappinfo prints on macOS 27 (Darwin 27.2, read of Finder in
		// the S11 review): the record, its pid bare (`pid = <pid>`) with
		// words after it on its line.
		{"a bare pid", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout("[ NULL ]  [ NULL ]\n    bundleID=[ NULL ]\n" +
			"    pid = 888 !cgsConnection !signalled type=[ NULL ]\n")}, true, false},
		{"a bare pid of none", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout("[ NULL ]  [ NULL ]\n    bundleID=[ NULL ]\n" +
			"    pid = [ NULL ]\n")}, false, false},
		// A pid of 0 is no process: launchd's own number, never an app's.
		{"a pid of 0", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout("    pid = 0 !cgsConnection\n")}, false, false},
		{"a quoted pid of 0", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout(`"pid"=0` + "\n")}, false, false},
		{"a number of another key is no pid", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout(`"ASN"=12` + "\n")}, false, false},
		{"no answer: not running", okRule(lsappinfoBin), false, false},
		{"no pid", execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout(`"pid"=[ NULL ]` + "\n")}, false, false},
		{"a failed read", errRule(errors.New("lsappinfo: no session"), lsappinfoBin), false, true},
	} {
		f := &execx.Fake{Rules: []execx.Rule{c.rule}}
		runs, err := AppRuns(ctx(), f, "Rex")
		if runs != c.runs || (err != nil) != c.err {
			t.Errorf("%s: AppRuns = %t, %v; want %t, error %t", c.name, runs, err, c.runs, c.err)
		}
		if got := names(f); !reflect.DeepEqual(got, []string{lsappinfoBin + " info -only pid Rex"}) || f.Calls[0].Mutates {
			t.Errorf("%s: calls %q (a change: %t), want one read of Rex's pid", c.name, got, f.Calls[0].Mutates)
		}
	}
}

// RaiseRunningApp raises an app that runs and never launches one that does
// not, nor one it cannot tell runs: `open -a` would launch it.
func TestRaiseRunningAppNeverLaunchesTheApp(t *testing.T) {
	running := execx.Rule{Prefix: []string{lsappinfoBin}, Result: stdout(`"pid"=4242` + "\n")}
	f := &execx.Fake{Rules: []execx.Rule{running, okRule(openBin)}}
	if err := RaiseRunningApp(ctx(), f, "Rex"); err != nil {
		t.Fatal(err)
	}
	if got := names(f); !reflect.DeepEqual(got, []string{lsappinfoBin + " info -only pid Rex", openBin + " -a Rex"}) {
		t.Fatalf("a running app: calls %q", got)
	}
	for name, rule := range map[string]execx.Rule{"not running": okRule(lsappinfoBin), "cannot tell": errRule(errors.New("boom"), lsappinfoBin)} {
		f = &execx.Fake{Rules: []execx.Rule{rule, okRule(openBin)}}
		err := RaiseRunningApp(ctx(), f, "Rex")
		if err == nil || len(f.CallsWithPrefix(openBin)) != 0 {
			t.Errorf("%s: %v, calls %q; want an error and no open", name, err, names(f))
		}
		if name == "not running" && !errors.Is(err, ErrNotRunning) {
			t.Errorf("not running: %v, want ErrNotRunning", err)
		}
	}
	f = &execx.Fake{}
	if err := RaiseRunningApp(ctx(), f, ""); err != nil || len(f.Calls) != 0 {
		t.Fatalf("no app: %v, calls %q", err, names(f))
	}
}

// Off macOS there is no open, osascript or lsappinfo, and no screen of
// yours: Reveal, RaiseApp, RaiseRunningApp and AppRuns run nothing and
// answer a NotOnMacError that says what to do on your Mac instead.
func TestOffMacOSNothingIsRaisedAndTheErrorSaysWhatToDoOnTheMac(t *testing.T) {
	t.Cleanup(execx.SetHostOS("linux"))
	f := &execx.Fake{}
	_, err := Reveal(t.Context(), f, config.Terminal{App: "iTerm2"}, "", Options{Session: "reviews"})
	if e, ok := errors.AsType[*NotOnMacError](err); !ok || !strings.Contains(e.Error(), "herdr --session reviews") {
		t.Errorf("Reveal = %v, want a NotOnMacError naming herdr --session reviews", err)
	}
	if err := RaiseApp(t.Context(), f, AppRex); !strings.Contains(fmt.Sprint(err), "bring Rex to the front on your Mac") {
		t.Errorf("RaiseApp = %v", err)
	}
	if err := RaiseRunningApp(t.Context(), f, AppHerdr); !errors.As(err, new(*NotOnMacError)) {
		t.Errorf("RaiseRunningApp = %v, want a NotOnMacError", err)
	}
	if runs, err := AppRuns(t.Context(), f, AppHerdr); runs || !errors.As(err, new(*NotOnMacError)) {
		t.Errorf("AppRuns = %v, %v; want false and a NotOnMacError", runs, err)
	}
	if err := RaiseApp(t.Context(), f, ""); err != nil {
		t.Errorf("RaiseApp of no app = %v, want nil", err)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("ran %v off macOS", f.Calls)
	}
}
