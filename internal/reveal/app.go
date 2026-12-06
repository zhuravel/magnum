package reveal

import (
	"context"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/terminal"
)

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
	_, err := run.Run(ctx, execx.Cmd{
		Name: cmdOpen, Args: []string{"-a", app}, Timeout: launchTimeout, Mutates: true,
		Label: "activate " + app,
	})
	return err
}
