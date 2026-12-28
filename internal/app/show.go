package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/opener"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// Shown is what ShowPane did with one of magnum's panes off herdr: where
// the pane is, in its backend's app's words (always: a pane that cannot be
// located is ShowPane's error), whether the backend focused it, the app it
// brought to the front ("" when none was), in Note why it was not focused
// or raised and what opens the window that shows it, and in Hint what a
// person does once so that the backend's app shows magnum's panes at all
// (on Rex: add magnum's server to Rex for Mac as a host), which a command
// says once, not on every line.
type Shown struct {
	Where   terminal.Location
	Focused bool
	Raised  string
	Note    string
	Hint    string
}

// ShowOptions are what ShowPane does besides the backend's focus: Raise
// brings the app the backend's panes show in to the front (given
// reveal.AppOf's app; nil raises none), and Window is how you open the
// app's window that shows magnum's panes (Panes.Window), which Note gives
// as it is when the pane is not focused ("" gives none).
type ShowOptions struct {
	Raise  func(ctx context.Context, app string) error
	Window string
}

// ShowPane shows pane of t, magnum's panes on binding b off herdr, to a
// person: it finds where the pane is (terminal.Locate, with herdr-core's
// core session from b's socket), focuses it when t is a terminal.Focuser,
// then, only once the pane is focused, raises the app the backend's panes
// show in (o.Raise). A pane that is not focused raises nothing: the app's
// window in front would show something else (on herdr-core your own Herdr
// window, whose home a focus never reaches), and with no window open `open
// -a` would launch the app on your own core session; Note says so, with
// o.Window. A pane t does not list, and a List that fails, are its errors,
// with nothing focused or raised. A backend with no Focuser, a focus that
// fails and a raise that fails are no error: Note says them, and the pane's
// place is still said. On Rex, Hint says how magnum's own server gets into
// Rex for Mac: as a host the operator adds once by its socket.
func ShowPane(ctx context.Context, t terminal.Backend, b terminal.Endpoint, pane string, o ShowOptions) (Shown, error) {
	where, err := terminal.Locate(ctx, t, pane)
	if err != nil {
		return Shown{}, err
	}
	if b.BackendName() == terminal.BackendHerdrCore {
		where.Server = coreSession(b.Socket)
	}
	s := Shown{Where: where}
	var notes []string
	if f, ok := t.(terminal.Focuser); !ok {
		notes = append(notes, "not focused: "+b.BackendName()+" focuses no pane in this build")
	} else if err := f.Focus(ctx, pane); err != nil {
		notes = append(notes, "not focused: "+err.Error())
	} else {
		s.Focused = true
	}
	notes = append(notes, raiseShown(ctx, &s, reveal.AppOf(b.BackendName()), o)...)
	if b.BackendName() == terminal.BackendRex {
		s.Hint = "Rex for Mac shows magnum's Rex server once you add it as a host by its socket " + b.Socket
	}
	s.Note = strings.Join(notes, "; ")
	return s, nil
}

// raiseShown raises app over s's pane once it is focused (o.Raise; s.Raised
// says it was), and is the notes of what it did not do: a raise that
// failed, or, over a pane not focused, no raise and how you open the window
// that shows magnum's panes (o.Window).
func raiseShown(ctx context.Context, s *Shown, app string, o ShowOptions) []string {
	var notes []string
	switch {
	case app == "" || o.Raise == nil:
	case !s.Focused:
		notes = append(notes, app+" not raised: the pane is not focused")
	default:
		if err := o.Raise(ctx, app); err != nil {
			return []string{app + " not raised: " + err.Error()}
		}
		s.Raised = app
	}
	if !s.Focused && o.Window != "" {
		notes = append(notes, o.Window)
	}
	return notes
}

// OnYourMachine is p with its panes shown on your own machine, for a show
// you asked for when magnum runs on another one: while your machine is
// connected (`magnum opener` on socket) it shows the pane in its Herdr
// window of the binding's core and raises that window, so Show raises no app
// here. p as it is on macOS and off herdr-core.
func (p Panes) OnYourMachine(socket string) Panes {
	b, ok := p.Terminal.(*hcterm.Backend)
	if !ok || execx.OnMac() {
		return p
	}
	b.WithApp(YourWindow(socket, p.Binding.Socket))
	p.Window, p.yours = "", true
	return p
}

// YourWindow is the Herdr window of the core at core on your own machine,
// asked through the opener's socket.
func YourWindow(socket, core string) hcterm.App {
	return hcterm.App{Show: func(ctx context.Context, space, tab, term string) error {
		err := opener.Show(ctx, socket, opener.Pane{Session: coreSession(core), Space: space, Tab: tab, Terminal: term})
		if errors.Is(err, opener.ErrNobody) {
			return opener.ErrNobody // not the socket's path: the line is for a screen
		}
		return err
	}}
}

// Show is ShowPane of pane on p's terminal and binding, the app raised
// through run (reveal.RaiseApp: `open -a`, which launches an app that does
// not run) once the pane is focused, unless raise is false or run is nil,
// and p.Window given when it is not: a show you asked for (magnum open,
// the screens' o and T). Panes with no terminal show nothing: an error.
func (p Panes) Show(ctx context.Context, run execx.Runner, pane string, raise bool) (Shown, error) {
	var r func(context.Context, string) error
	switch {
	case p.yours:
		r = func(context.Context, string) error { return nil } // your machine did, with the focus
	case raise && run != nil:
		r = func(ctx context.Context, app string) error { return reveal.RaiseApp(ctx, run, app) }
	}
	return p.show(ctx, pane, r)
}

// ShowRunning is Show for a daemon, which no one asked to show anything
// (reveal_on_attention): the app is raised through run only when it
// already runs (reveal.RaiseRunningApp), never launched, since Rex for Mac
// launched on its own server shows nothing of magnum's until you add
// magnum's as a host; Note says why it was not raised. nil run raises none.
func (p Panes) ShowRunning(ctx context.Context, run execx.Runner, pane string) (Shown, error) {
	var r func(context.Context, string) error
	if run != nil {
		r = func(ctx context.Context, app string) error { return reveal.RaiseRunningApp(ctx, run, app) }
	}
	return p.show(ctx, pane, r)
}

// show is ShowPane of pane on p's terminal and binding with raise, and
// p.Window; an error with no terminal.
func (p Panes) show(ctx context.Context, pane string, raise func(context.Context, string) error) (Shown, error) {
	if p.Terminal == nil {
		return Shown{}, fmt.Errorf("no terminal of magnum's panes in %s is open to show pane %s", p.Binding.Where(), pane)
	}
	return ShowPane(ctx, p.Terminal, p.Binding, pane, ShowOptions{Raise: raise, Window: p.Window})
}

// CoreSession is the herdr-core session whose core's socket is sock
// (coreSession): `magnum goto` tells by it which Herdr window shows a
// screen of yours.
func CoreSession(sock string) string { return coreSession(sock) }

// coreSession is the herdr-core session whose core's socket is sock, as hc
// lays a session's socket out (<session>/<session>.sock in its state, or
// <session>.sock in a folder herdr-core); "" for a socket of another shape.
func coreSession(sock string) string {
	name, ok := strings.CutSuffix(filepath.Base(sock), ".sock")
	if dir := filepath.Base(filepath.Dir(sock)); !ok || dir != name && dir != "herdr-core" {
		return ""
	}
	return name
}
