package hcterm_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// appAnswer is what the fake herdr-app answers one `do` command with, as the
// app's CLI does (src/control.rs): the window's reply printed as JSON and
// exit 0; the window's refusal, {"error": ...}, and exit 1; no window on the
// home (or a hung window) a line on stderr and exit 2.
type appAnswer struct {
	stdout, stderr string
	code           int
	hang           bool // never answers (a window that hangs): the call's time runs out
}

// The answers recorded from the app's CLI as src/control.rs prints them.
var (
	appOK       = appAnswer{stdout: "null\n"}
	appNoWindow = appAnswer{stderr: "herdr-app: no Herdr window at /Users/zhuravel/.config/herdr-app-magnum/herdr-app.sock: " +
		"No such file or directory (os error 2)\n", code: 2}
	appRefused = appAnswer{stdout: "{\n  \"error\": \"no space with id reviews\"\n}\n", code: 1}
	appHung    = appAnswer{hang: true}
)

// fakeApp is a herdr-app CLI in a folder of its own: each call appends its
// HERDR_APP_HOME and its arguments to calls, one line each, and answers a
// `do` of a command answers names with that answer (appOK otherwise).
func fakeApp(t *testing.T, answers map[string]appAnswer) (bin, calls string) {
	t.Helper()
	dir := t.TempDir()
	bin, calls = filepath.Join(dir, "herdr-app"), filepath.Join(dir, "calls")
	var cases strings.Builder
	for cmd, a := range answers {
		if a.hang {
			cases.WriteString(cmd + ") exec sleep 30;;\n") // exec: the kill reaches the process that holds the pipes
			continue
		}
		cases.WriteString(cmd + ") printf %s " + shQuote(a.stdout) + "; printf %s " + shQuote(a.stderr) + " >&2; exit " +
			string(rune('0'+a.code)) + ";;\n")
	}
	script := "#!/bin/sh\nprintf '%s' \"home=$HERDR_APP_HOME\" >> " + shQuote(calls) + "\n" +
		"for a in \"$@\"; do printf ' %s' \"$a\" >> " + shQuote(calls) + "; done\necho >> " + shQuote(calls) + "\n" +
		"case \"$2\" in\n" + cases.String() + "*) printf %s " + shQuote(appOK.stdout) + ";;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// appCalls are the fake herdr-app's calls so far, one line each.
func appCalls(t *testing.T, calls string) []string {
	t.Helper()
	b, err := os.ReadFile(calls)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Focus shows a pane in the Herdr app window its App names, through the
// app's documented CLI alone: its space, its tab and the pane showing its
// terminal, each one `herdr-app do` with the window's home as HERDR_APP_HOME
// (never the caller's), and it types nothing.
func TestFocusShowsThePanesSpaceTabAndPaneInTheHerdrAppWindow(t *testing.T) {
	t.Setenv("HERDR_APP_HOME", "/Users/zhuravel/.config/herdr-app") // the caller's: never the window asked
	f := newFakeCore(t)
	bin, calls := fakeApp(t, nil)
	home := "/Users/zhuravel/.config/herdr-app-magnum"
	b := f.backend("reviews").WithApp(hcterm.App{Bin: bin, Home: home})
	ctx := t.Context()
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Focus(ctx, root.ID); err != nil {
		t.Fatalf("Focus: %v", err)
	}
	want := []string{
		"home=" + home + ` do space.select {"id":"reviews"}`,
		"home=" + home + ` do tab.select {"id":"` + g.ID + `"}`,
		"home=" + home + ` do pane.focus {"terminal":"` + root.ID + `"}`,
	}
	if got := appCalls(t, calls); !reflect.DeepEqual(got, want) {
		t.Fatalf("herdr-app calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if typed := f.typed(root.ID); len(typed) != 0 {
		t.Fatalf("Focus typed %q", typed)
	}
	var _ terminal.Focuser = b
}

// A window on another machine is asked by its own function alone, with the
// pane's place, and its error is Focus's.
func TestFocusAsksTheWindowOfAnotherMachine(t *testing.T) {
	f := newFakeCore(t)
	var got []string
	var refusal error
	b := f.backend("reviews").WithApp(hcterm.App{Show: func(_ context.Context, space, tab, term string) error {
		got = append(got, space, tab, term)
		return refusal
	}})
	g, root, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Focus(t.Context(), root.ID); err != nil {
		t.Fatalf("Focus: %v", err)
	}
	if want := []string{"reviews", g.ID, root.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the window was asked for %q, want %q", got, want)
	}
	refusal = errors.New("no window")
	if err := b.Focus(t.Context(), root.ID); !errors.Is(err, refusal) {
		t.Fatalf("Focus = %v, want the window's refusal", err)
	}
}

// A pane Focus cannot show is said before any app call: one that is no live
// terminal of the space is gone, and a backend with no Herdr window named
// (no CLI, no home) has no app to focus in.
func TestFocusRefusesBeforeItAsksTheApp(t *testing.T) {
	f := newFakeCore(t)
	bin, calls := fakeApp(t, nil)
	app := hcterm.App{Bin: bin, Home: "/Users/zhuravel/.config/herdr-app-magnum"}
	ctx := t.Context()
	b := f.backend("reviews").WithApp(app)
	_, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := f.backend("factory").Open(ctx, terminal.GroupSpec{Label: "talkable-6", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, done, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-7", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.exit(done.ID)
	for name, id := range map[string]string{"an unknown address": "t999", "another space's terminal": other.ID,
		"a finished terminal": done.ID, "no id": ""} {
		if err := b.Focus(ctx, id); !errors.Is(err, terminal.ErrGone) {
			t.Errorf("Focus of %s: %v, want ErrGone", name, err)
		}
	}
	for name, a := range map[string]hcterm.App{"no CLI": {Home: app.Home}, "no home": {Bin: bin}, "no app": {}} {
		err := f.backend("reviews").WithApp(a).Focus(ctx, root.ID)
		if !errors.Is(err, terminal.ErrUnsupported) {
			t.Errorf("Focus with %s: %v, want ErrUnsupported", name, err)
		}
	}
	if err := f.backend("reviews").Focus(ctx, root.ID); !errors.Is(err, terminal.ErrUnsupported) {
		t.Errorf("Focus of a backend never given an App: %v, want ErrUnsupported", err)
	}
	if got := appCalls(t, calls); len(got) != 0 {
		t.Fatalf("refusals asked the app: %q", got)
	}
}

// The app's answers keep their words and gain the contract's class: no
// window on the home is unavailable, and the window's refusal stops Focus
// there with the app's own words; a CLI that is not there is unsupported,
// and one that does not answer in time (killed at the call's deadline)
// timed out, never an exit code of the kill.
func TestFocusSaysWhatTheAppAnswered(t *testing.T) {
	f := newFakeCore(t)
	ctx := t.Context()
	_, root, err := f.backend("reviews").Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	home := "/Users/zhuravel/.config/herdr-app-magnum"
	for _, c := range []struct {
		name    string
		answers map[string]appAnswer
		class   error
		words   string
		calls   int
	}{
		{"no window", map[string]appAnswer{"space.select": appNoWindow}, terminal.ErrUnavailable, "no Herdr window at", 1},
		{"the space refused", map[string]appAnswer{"space.select": appRefused}, nil, "no space with id reviews", 1},
		{"the tab refused", map[string]appAnswer{"tab.select": appRefused}, nil, "herdr-app do tab.select", 2},
		{"the pane refused", map[string]appAnswer{"pane.focus": appRefused}, nil, "herdr-app do pane.focus", 3},
		{"no answer in time", map[string]appAnswer{"tab.select": appHung}, terminal.ErrTimeout,
			"herdr-app do tab.select: the Herdr window at " + home + " did not answer: context deadline exceeded", 2},
	} {
		bin, calls := fakeApp(t, c.answers)
		ctx, cancel := context.WithCancel(ctx)
		if errors.Is(c.class, terminal.ErrTimeout) {
			ctx, cancel = context.WithTimeout(ctx, 2*time.Second) // the hung window's deadline, short of appTimeout
		}
		err := f.backend("reviews").WithApp(hcterm.App{Bin: bin, Home: home}).Focus(ctx, root.ID)
		cancel()
		if err == nil || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: %v, want the words %q", c.name, err, c.words)
		}
		if strings.Contains(fmt.Sprint(err), "exit -1") {
			t.Errorf("%s: %v, an exit code of the kill", c.name, err)
		}
		for _, cls := range []error{terminal.ErrUnavailable, terminal.ErrGone, terminal.ErrUnsupported, terminal.ErrTimeout} {
			if errors.Is(err, cls) != errors.Is(c.class, cls) {
				t.Errorf("%s: %v; in class %v: %v, want only %v", c.name, err, cls, errors.Is(err, cls), c.class)
			}
		}
		if got := appCalls(t, calls); len(got) != c.calls {
			t.Errorf("%s: %d app calls %q, want %d", c.name, len(got), got, c.calls)
		}
	}
	err = f.backend("reviews").WithApp(hcterm.App{Bin: filepath.Join(t.TempDir(), "herdr-app"), Home: home}).Focus(ctx, root.ID)
	if !errors.Is(err, terminal.ErrUnsupported) {
		t.Errorf("a CLI that is not there: %v, want ErrUnsupported", err)
	}
}

// A caller that cancels its Focus while the window does not answer gets the
// call's words and the cancel in no class (a cancel is no timeout, as the
// socket calls' ctxClasses say), never an exit code of the kill.
func TestACanceledFocusSaysTheWindowDidNotAnswerInNoClass(t *testing.T) {
	f := newFakeCore(t)
	_, root, err := f.backend("reviews").Open(t.Context(), terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	home := "/Users/zhuravel/.config/herdr-app-magnum"
	bin, calls := fakeApp(t, map[string]appAnswer{"tab.select": appHung})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { // the caller cancels once the hung call runs
		for ctx.Err() == nil {
			if b, _ := os.ReadFile(calls); strings.Contains(string(b), "tab.select") {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	err = f.backend("reviews").WithApp(hcterm.App{Bin: bin, Home: home}).Focus(ctx, root.ID)
	if want := "herdr-app do tab.select: the Herdr window at " + home + " did not answer: context canceled"; err == nil ||
		!strings.Contains(err.Error(), want) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled Focus: %v, want the words %q and the cancel", err, want)
	}
	if strings.Contains(err.Error(), "exit -1") {
		t.Errorf("a canceled Focus: %v, an exit code of the kill", err)
	}
	for _, cls := range []error{terminal.ErrUnavailable, terminal.ErrGone, terminal.ErrUnsupported, terminal.ErrTimeout} {
		if errors.Is(err, cls) {
			t.Errorf("a canceled Focus: %v, in class %v; want none", err, cls)
		}
	}
	if got := appCalls(t, calls); len(got) != 2 {
		t.Errorf("a canceled Focus: %d app calls %q, want 2", len(got), got)
	}
}

// FindApp is the app's CLI on PATH, else the link the app puts in
// ~/.local/bin; "" with neither, and "" for a file there that is no
// program (not executable, or a folder).
func TestFindAppIsTheCLIOnPathElseTheAppsLink(t *testing.T) {
	home := t.TempDir()
	onPath := t.TempDir()
	t.Setenv("PATH", onPath)
	if got := hcterm.FindApp(home); got != "" {
		t.Fatalf("with no CLI: %q", got)
	}
	link := filepath.Join(home, ".local", "bin", "herdr-app")
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := hcterm.FindApp(home); got != "" {
		t.Fatalf("with a folder in the link's place: %q", got)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := hcterm.FindApp(home); got != "" {
		t.Fatalf("with a link that is not executable: %q", got)
	}
	if err := os.Chmod(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := hcterm.FindApp(home); got != link {
		t.Fatalf("with the app's link alone: %q, want %q", got, link)
	}
	path := filepath.Join(onPath, "herdr-app")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := hcterm.FindApp(home); got != path {
		t.Fatalf("with the CLI on PATH: %q, want %q", got, path)
	}
	if got := hcterm.FindApp(""); got != path {
		t.Fatalf("with no home: %q, want %q", got, path)
	}
}

// A terminal of the core is found by its address in whatever space it is
// (SpaceOf: one terminal.get, which types nothing): the space its labels
// put it in, the one Focus then shows it in. An address the core does not
// have, a finished terminal and no address are gone.
func TestSpaceOfIsTheSpaceOfATerminalOfTheCore(t *testing.T) {
	f := newFakeCore(t)
	ctx := t.Context()
	_, yours, err := f.backend("main").Open(ctx, terminal.GroupSpec{Label: "magnum factory", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, done, err := f.backend("main").Open(ctx, terminal.GroupSpec{Label: "done", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.exit(done.ID)
	if space, err := hcterm.SpaceOf(ctx, f.path, yours.ID); err != nil || space != "main" {
		t.Fatalf("SpaceOf: %q %v, want main", space, err)
	}
	for name, id := range map[string]string{"an unknown address": "t999", "a finished terminal": done.ID, "no address": ""} {
		if _, err := hcterm.SpaceOf(ctx, f.path, id); !errors.Is(err, terminal.ErrGone) {
			t.Errorf("SpaceOf of %s: %v, want ErrGone", name, err)
		}
	}
	if typed := f.typed(yours.ID); len(typed) != 0 {
		t.Fatalf("SpaceOf typed %q", typed)
	}
}
