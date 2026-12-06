package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Shown is what ShowPane did with one of magnum's panes off herdr: where
// the pane is, in its backend's app's words (always: a pane that cannot be
// located is ShowPane's error), whether the backend focused it, the app it
// brought to the front ("" when none was) and, in Note, what a person
// needs to see it there or why it was not focused or raised.
type Shown struct {
	Where   terminal.Location
	Focused bool
	Raised  string
	Note    string
}

// ShowPane shows pane of t, magnum's panes on binding b off herdr, to a
// person: it finds where the pane is (terminal.Locate, with herdr-core's
// core session from b's socket), focuses it when t is a terminal.Focuser,
// then raises the app the backend's panes show in (raise, given
// reveal.AppOf's app; nil raises none). A pane t does not list, and a List
// that fails, are its errors, with nothing focused or raised. A backend
// with no Focuser, a focus that fails and a raise that fails are no error:
// Note says them, and the pane's place is still said. On Rex, Note says how
// magnum's own server gets into Rex for Mac: as a host the operator adds
// once by its socket.
func ShowPane(ctx context.Context, t terminal.Backend, b terminal.Endpoint, pane string, raise func(ctx context.Context, app string) error) (Shown, error) {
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
	if app := reveal.AppOf(b.BackendName()); app != "" && raise != nil {
		if err := raise(ctx, app); err != nil {
			notes = append(notes, app+" not raised: "+err.Error())
		} else {
			s.Raised = app
		}
	}
	if b.BackendName() == terminal.BackendRex {
		notes = append(notes, "Rex for Mac shows magnum's Rex server once you add it as a host by its socket "+b.Socket)
	}
	s.Note = strings.Join(notes, "; ")
	return s, nil
}

// Show is ShowPane of pane on p's terminal and binding, the app raised
// through run (reveal.RaiseApp: `open -a`) unless raise is false or run is
// nil. Panes with no terminal show nothing: an error.
func (p Panes) Show(ctx context.Context, run execx.Runner, pane string, raise bool) (Shown, error) {
	if p.Terminal == nil {
		return Shown{}, fmt.Errorf("no terminal of magnum's panes in %s is open to show pane %s", p.Binding.Where(), pane)
	}
	var r func(context.Context, string) error
	if raise && run != nil {
		r = func(ctx context.Context, app string) error { return reveal.RaiseApp(ctx, run, app) }
	}
	return ShowPane(ctx, p.Terminal, p.Binding, pane, r)
}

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
