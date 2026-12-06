package terminal

import (
	"cmp"
	"context"
	"fmt"
	"strings"
)

// Focuser is a Backend that shows one of its panes in the app a person
// watches the backend in: the pane's group comes to the front of its place
// there and the pane takes the focus (Rex's active window and focused
// block; the Herdr app's space, tab and pane). It is optional, as the
// backend's app is: magnum shows a pane of a backend without it by where it
// is alone (Locate). Focus changes what the backend's viewers show and
// nothing else: no pane is made, closed or typed into, and the app is not
// brought to the front of the screen (the caller raises it). A pane that is
// gone is ErrGone; an app the backend cannot reach is ErrUnavailable, and a
// backend that has no app to focus in (herdr-core with no Herdr window
// named) ErrUnsupported.
type Focuser interface {
	Focus(ctx context.Context, pane string) error
}

// Location is where a pane is, in the words its backend's app shows it by:
// Backend is the backend's name, Server the server as the app names it
// (herdr-core's core session; "" when it is not known, as a Rex host's label
// is not), Place the Endpoint's Name (herdr's session, Rex's session,
// herdr-core's space), Group the pane's group by its label (its id when it
// has none), Pane the pane by its label (its id when it has none).
type Location struct {
	Backend string
	Server  string
	Place   string
	Group   string
	Pane    string
}

// String is the location in one line: "Rex session reviews, window PR #123,
// block judge", "herdr-core session magnum, space reviews, tab
// talkable#123, pane claude-judge", "herdr session reviews, workspace
// talkable#123, pane p_1". A Server is said first where the location has
// one ("Rex host magnum, session reviews, ..."); a part it does not know
// (no Server, a pane in no group) is left out.
func (l Location) String() string {
	server, place, group, pane := "host", "session", "window", "block"
	name := "Rex"
	switch cmp.Or(l.Backend, BackendHerdr) {
	case BackendRex:
	case BackendHerdrCore:
		name, server, place, group, pane = BackendHerdrCore, "session", "space", "tab", "pane"
	default:
		name, server, place, group, pane = cmp.Or(l.Backend, BackendHerdr), "server", "session", "workspace", "pane"
	}
	parts := make([]string, 0, 4)
	for _, f := range [][2]string{{server, l.Server}, {place, l.Place}, {group, l.Group}, {pane, l.Pane}} {
		if f[1] != "" {
			parts = append(parts, f[0]+" "+f[1])
		}
	}
	return name + " " + strings.Join(parts, ", ")
}

// Locate is where pane is on b, read in one List: its group's label and its
// own, each its id where it has no label. A pane b does not list is ErrGone;
// List's own error is returned as it is.
func Locate(ctx context.Context, b Backend, pane string) (Location, error) {
	v, err := b.List(ctx)
	if err != nil {
		return Location{}, err
	}
	ep := b.Endpoint()
	for _, p := range v.Panes {
		if p.ID != pane {
			continue
		}
		group := p.Group
		for _, g := range v.Groups {
			if g.ID == p.Group {
				group = cmp.Or(g.Label, g.ID)
				break
			}
		}
		return Location{Backend: ep.BackendName(), Place: ep.Name, Group: group, Pane: cmp.Or(p.Label, p.ID)}, nil
	}
	return Location{}, fmt.Errorf("terminal: %w: %s lists no pane %s", ErrGone, ep.Where(), pane)
}
