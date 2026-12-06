package agents

// The review daemon's router (app.Router, bridge S13) drives magnum's panes
// on more than one destination at once: its own binding and each one a
// [[watch]] panes selects apart from it, each on its own backend. What
// differs between the backends (whether the pane's status is a hint whose
// facts the Manager decides, whether its delivery records decide, whether
// an agent at work stops before a note, the server's restarts) is then a
// fact of each session's pane, never of the Manager: the Manager asks it
// of the router by the pane (PaneRouter), and of its one Herdr otherwise,
// as before. The factory, which no watch routes, is unchanged.

import (
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// NamedRouter is a Herdr over more than one destination whose bridges take
// their agents' names from a registry, as a namedHerdr does (app.Router):
// New hands it the Manager's (agentNames), and it gives each destination
// the rows of its own panes.
type NamedRouter interface {
	ForAgentNames(n herdrshim.Names) Herdr
}

// PaneRouter is a Herdr whose panes are on destinations of more than one
// backend (app.Router): it says, by a pane's id, its backend's hint (""
// for herdr: herdrshim.Shim.HintBackend) and the last restart of its
// server its bridge counted (herdrshim.Shim.Restarts; none on herdr), and
// whether an agent at work there stops its turn before it is told
// (stopTeller).
type PaneRouter interface {
	HintBackendOf(pane string) string
	RestartsOf(pane string) herdrshim.Restart
	StopsToTellAt(pane string) bool
}

// hintAt is the hint backend of pane: the router's for that pane, else the
// Manager's one Herdr's (hintBackend).
func (m *Manager) hintAt(pane string) string {
	if r, ok := m.d.Herdr.(PaneRouter); ok {
		return r.HintBackendOf(pane)
	}
	return m.hintBackend()
}

// hintOf is the hint backend of session s's pane (hintAt).
func (m *Manager) hintOf(s store.Session) string { return m.hintAt(store.Deref(s.HerdrPaneID)) }

// holdsDeliveriesOf is holdsDeliveries for session s: whether the records
// decide on its pane's backend.
func (m *Manager) holdsDeliveriesOf(s store.Session) bool { return m.hintOf(s) != "" }

// restartsAt is the last restart of pane's server that its view counted:
// the router's for that pane, else the Manager's one Herdr's; ok false for
// a view that counts none (herdr).
func (m *Manager) restartsAt(pane string) (herdrshim.Restart, bool) {
	if r, ok := m.d.Herdr.(PaneRouter); ok {
		return r.RestartsOf(pane), true
	}
	w, ok := m.d.Herdr.(restartWatch)
	if !ok {
		return herdrshim.Restart{}, false
	}
	return w.Restarts(), true
}

// stopsToTell reports whether session s's agent at work stops its turn
// before a note: the router's for its pane, else st's (the Manager's one
// Herdr, a stopTeller).
func (m *Manager) stopsToTell(s store.Session, st stopTeller) bool {
	if r, ok := m.d.Herdr.(PaneRouter); ok {
		return r.StopsToTellAt(store.Deref(s.HerdrPaneID))
	}
	return st.StopsToTell()
}
