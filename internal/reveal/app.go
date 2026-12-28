package reveal

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/terminal"
)

// cmdLsappinfo is LaunchServices' CLI, which AppRuns reads a running app's
// pid with.
const cmdLsappinfo = "/usr/bin/lsappinfo"

// ErrNotRunning is RaiseRunningApp's answer for an app that does not run:
// nothing was launched.
var ErrNotRunning = errors.New("it is not running, and a daemon launches no app")

// NotOnMacError is the answer of Reveal, RaiseApp, RaiseRunningApp and
// AppRuns off macOS (execx.OnMac), which have run nothing: there is no
// open, osascript or lsappinfo there, and no screen of yours. Do says what
// to do on your Mac instead, and Link is the page's address when a page was
// to open ("" for anything else).
type NotOnMacError struct{ Do, Link string }

// YourLink is Link: the screens show it as a link you click.
func (e *NotOnMacError) YourLink() string { return e.Link }

func (e *NotOnMacError) Error() string {
	return "this machine is not your Mac, and no screen of yours is here: " + e.Do + " on your Mac"
}

// The apps magnum's panes show in off herdr, by the names `open -a` takes.
const (
	AppRex   = "Rex"   // Rex for Mac
	AppHerdr = "Herdr" // the Herdr app, herdr-core's
)

// AppOf is the app the panes of backend show in off herdr: Rex for Mac
// for Rex, the Herdr app for herdr-core; "" for herdr, whose client Reveal
// brings to the front of the terminal, and for any other.
func AppOf(backend string) string {
	switch backend {
	case terminal.BackendRex:
		return AppRex
	case terminal.BackendHerdrCore:
		return AppHerdr
	}
	return ""
}

// RaiseApp brings app to the front of the screen (`open -a <app>`, a step
// that changes the screen: a dry run prints it); "" raises nothing. With
// several windows of the app open (a second Herdr app window started with
// `open -n`), macOS picks the one it raises.
func RaiseApp(ctx context.Context, run execx.Runner, app string) error {
	if app == "" {
		return nil
	}
	if !execx.OnMac() {
		return &NotOnMacError{Do: "bring " + app + " to the front"}
	}
	_, err := run.Run(ctx, execx.Cmd{
		Name: cmdOpen, Args: []string{"-a", app}, Timeout: launchTimeout, Mutates: true,
		Label: "activate " + app,
	})
	return err
}

// RaiseRunningApp is RaiseApp of an app that already runs (AppRuns), for a
// daemon that no one asked to show anything: `open -a` would launch an app
// that does not run (Rex for Mac on its own server, which shows nothing of
// magnum's until you add magnum's as a host). One that does not run is
// ErrNotRunning, and one it cannot tell runs an error, both with nothing
// launched; "" raises nothing.
func RaiseRunningApp(ctx context.Context, run execx.Runner, app string) error {
	if app == "" {
		return nil
	}
	if !execx.OnMac() {
		return &NotOnMacError{Do: "bring " + app + " to the front"}
	}
	runs, err := AppRuns(ctx, run, app)
	switch {
	case err != nil:
		return fmt.Errorf("cannot tell whether it runs: %w", err)
	case !runs:
		return ErrNotRunning
	}
	return RaiseApp(ctx, run, app)
}

// AppRuns reports whether app runs now, by the pid LaunchServices has for
// the running app of that name (`lsappinfo info -only pid <app>`: a pid
// line for one that runs, nothing or a pid of `[ NULL ]` for one that does
// not), a read that changes nothing and launches nothing. An error when
// lsappinfo could not be asked.
func AppRuns(ctx context.Context, run execx.Runner, app string) (bool, error) {
	if !execx.OnMac() {
		return false, &NotOnMacError{Do: "look whether " + app + " runs"}
	}
	res, err := run.Run(ctx, execx.Cmd{
		Name: cmdLsappinfo, Args: []string{"info", "-only", "pid", app}, Timeout: focusTimeout,
		Label: "is " + app + " running",
	})
	if err != nil {
		return false, err
	}
	return lsappinfoPID(string(res.Stdout)) > 0, nil
}

// pidLine is a pid line of lsappinfo's, in either shape it prints: the
// quoted `"pid"=4242`, and the bare `pid = 888` of macOS 27, whose line goes
// on with other fields (`pid = 888 !cgsConnection !signalled type=...`).
var pidLine = regexp.MustCompile(`(?m)^\s*"?pid"?\s*=\s*(\d+)`)

// lsappinfoPID is the pid of lsappinfo's first pid line (pidLine), 0 for
// none (nothing printed, a pid of `[ NULL ]`, or only other keys).
func lsappinfoPID(out string) int {
	m := pidLine.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	pid, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return pid
}
