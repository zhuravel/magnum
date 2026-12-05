package cli

// What the CLI says of the herdr sessions: magnum's review panes run where
// the registry records (app.App's Panes.Binding), yours ([herdr] socket)
// shows the toasts, and a move of the panes (engine.PanesMove) holds every
// round until the daemon took them where the config says. Where the panes
// are compares as bindings (terminal.Endpoint.Same: on herdr one socket,
// one server).

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// herdrStart is the command that opens a client of herdr session name,
// which starts its server: `herdr` for the default session.
func herdrStart(name string) string {
	if name == "" || name == "default" {
		return "herdr"
	}
	return "herdr --session " + name
}

// panesMoveDue says that the config puts magnum's panes elsewhere than the
// registry's are ("" when they are where it says, or no binding is known):
// the daemon moves them once it runs that config. Between two herdr
// sessions it names [herdr] review_session, as every build did.
func panesMoveDue(panes, configured terminal.Endpoint) string {
	if panes.Socket == "" || panes.Same(configured) {
		return ""
	}
	if panes.BackendName() == terminal.BackendHerdr && configured.BackendName() == terminal.BackendHerdr {
		return fmt.Sprintf("magnum's panes are in herdr session %s and [herdr] review_session names %s", panes.Name, configured.Name)
	}
	return fmt.Sprintf("magnum's panes are in %s and the config puts them in %s", panes.Where(), configured.Where())
}

// panesMoveWait is what a move of magnum's panes waits on: the PR whose
// park was refused, if any, and why.
func panesMoveWait(mv engine.PanesMove) string {
	if mv.Subject != "" {
		return "waits on " + strings.TrimPrefix(mv.Subject, "pr:") + ": " + mv.Reason
	}
	return "waits: " + mv.Reason
}

// panesRecorded parses the binding the registry records magnum's panes on
// (store.KVHerdrPanes, app.ParsePanes), false for a value that names none
// (the App refuses to open on one). A screen open across a move reads it
// here: its App's clients stay where they opened (app.App's Panes.Binding).
func panesRecorded(raw string) (terminal.Endpoint, bool) {
	b, err := app.ParsePanes(raw)
	return b, err == nil
}

// panesMoved reports whether the registry records magnum's panes on
// another binding than opened, the one a screen's deps opened on: the
// daemon moved them since. False while they are there, the registry
// records none (where the panes are is then the App's), or opened is not
// known.
func panesMoved(ctx context.Context, st *store.Store, opened terminal.Endpoint) bool {
	if st == nil || opened.Socket == "" {
		return false
	}
	v, ok, err := st.GetKV(ctx, store.KVHerdrPanes)
	if err != nil || !ok {
		return false
	}
	s, ok := panesRecorded(v)
	return ok && !s.Same(opened)
}
