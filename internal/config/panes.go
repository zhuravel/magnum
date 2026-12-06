package config

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// Panes is [panes]: where magnum's own panes run, for both daemons (the
// review panes of [herdr] and the factory's of [factory] alike).
type Panes struct {
	// Backend is the program that runs them: "herdr" ("" too), Rex ("rex",
	// magnum's own server of [rex]) or herdr-core ("herdr-core", the core of
	// [herdr_core]); any other value is refused. A daemon moves its panes
	// when this names another place than the one its registry records
	// (bridge S11: the review daemon's engine/pane_move.go, the factory's
	// factory/panes_move.go).
	Backend string `toml:"backend"`
	// Factory is the backend of the factory's panes: "" follows Backend
	// (the default), any other value takes the same values and wins over
	// it. The factory's local review follows the review panes (Backend),
	// not this.
	Factory string `toml:"factory"`
}

// PanesBackend is the backend of magnum's panes: [panes] backend, herdr when
// it is empty.
func (c *Config) PanesBackend() string { return cmp.Or(c.Panes.Backend, terminal.BackendHerdr) }

// PanesFactory is the backend of the factory's panes: [panes] factory, the
// review panes' (PanesBackend) when it is empty.
func (c *Config) PanesFactory() string { return cmp.Or(c.Panes.Factory, c.PanesBackend()) }

// validatePanes refuses a backend no build has, and the socket of a
// selected backend's server that no unix socket can be (checkPaneSocket),
// once however many sides select it; [rex] and [herdr_core] are checked
// whether a side selects them or not (validateRex, validateHerdrCore: your
// own servers, your core session and your Herdr window's home refused), as
// `magnum panes up` runs them for a trial.
func (c *Config) validatePanes() []error {
	var errs []error
	selected := map[string]bool{}
	keys := []struct{ key, value, empty string }{
		{"panes.backend", c.PanesBackend(), `"" means herdr`},
		{"panes.factory", c.Panes.Factory, `"" follows panes.backend`},
	}
	for _, w := range c.Watches { // bridge S13: a watch's own panes, checked as the backend is
		keys = append(keys, struct{ key, value, empty string }{"watch " + w.Owner + ": panes", w.Panes, `"" follows panes.backend`})
	}
	for _, k := range keys {
		switch k.value {
		case "", terminal.BackendHerdr:
		case terminal.BackendRex, terminal.BackendHerdrCore:
			selected[k.value] = true
		default:
			errs = append(errs, fmt.Errorf(`%s %q: magnum's panes run in %q, %q or %q (%s)`,
				k.key, k.value, terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore, k.empty))
		}
	}
	if selected[terminal.BackendRex] {
		errs = append(errs, checkPaneSocket("rex.socket", c.Rex.Socket)...)
	}
	if selected[terminal.BackendHerdrCore] {
		errs = append(errs, checkPaneSocket("herdr_core.socket", c.HerdrCore.Socket)...)
	}
	errs = append(errs, c.validateRex()...)
	return append(errs, c.validateHerdrCore()...)
}

// checkPaneSocket refuses the socket of a selected backend's server (key)
// that is longer than a unix socket's path holds (rexterm.SocketMax:
// sun_path's 104 bytes less the NUL): the server could never listen there,
// and no daemon could reach its panes.
func checkPaneSocket(key, socket string) []error {
	if len(socket) <= rexterm.SocketMax {
		return nil
	}
	return []error{fmt.Errorf("%s %q is %d bytes, and a unix socket's path holds at most %d: set it to a shorter path",
		key, socket, len(socket), rexterm.SocketMax)}
}

// ReviewPanes is where the config puts magnum's review panes, on [panes]
// backend: herdr's review session (ReviewHerdr), the [rex] review_session
// on magnum's own Rex server, or the [herdr_core] review_space of its core
// session. It is a destination the config names, never bound (no Scope, no
// Instance): the App opens the panes where the registry's ids came from,
// and the daemon moves them here.
func (c *Config) ReviewPanes() terminal.Endpoint { return c.ReviewPanesOn(c.PanesBackend()) }

// FactoryPanes is where the config puts the factory's panes, on [panes]
// factory (PanesFactory): herdr's factory session (FactoryHerdr), the [rex]
// factory_session, or the [herdr_core] factory_space.
func (c *Config) FactoryPanes() terminal.Endpoint {
	return c.panesOn(c.PanesFactory(), c.FactoryHerdr(), c.Rex.FactorySession, c.HerdrCore.FactorySpace)
}

// WatchPanesBackend is the backend of watch w's review panes: its [[watch]]
// panes, [panes] backend's when it is empty (PanesBackend).
func (c *Config) WatchPanesBackend(w *Watch) string { return cmp.Or(w.Panes, c.PanesBackend()) }

// WatchRouted reports whether watch w's review panes are routed apart from
// the daemon's own (bridge S13): its panes names another backend than
// [panes] backend. A watch that names the backend's own, or none, follows
// the daemon's binding and its move.
func (c *Config) WatchRouted(w *Watch) bool { return c.WatchPanesBackend(w) != c.PanesBackend() }

// WatchName names watch w among the config's watches: its owner, then its
// includes sorted in brackets ("talkable [app, sandbox]"), and " #n" for
// the n-th watch of that name in the file, so two watches of one owner
// never share one. A watch's move of its review panes is recorded and said
// under it (engine.KVWatchPanesMove, status, doctor, the board's titles);
// a record a build before the name wrote under the owner alone is read as
// the name of a watch with no includes, the first of its owner's, which it
// is (the S13 review's P3-3). "" for nil; a watch of no config has the name
// of its owner and includes.
func (c *Config) WatchName(w *Watch) string {
	if w == nil {
		return ""
	}
	name := watchBaseName(w)
	n := 1
	for i := range c.Watches {
		if &c.Watches[i] == w {
			if n > 1 {
				return fmt.Sprintf("%s #%d", name, n)
			}
			return name
		}
		if watchBaseName(&c.Watches[i]) == name {
			n++
		}
	}
	return name
}

// watchBaseName is watch w's owner and its includes, sorted, in brackets.
func watchBaseName(w *Watch) string {
	if len(w.Include) == 0 {
		return w.Owner
	}
	return w.Owner + " [" + strings.Join(slices.Sorted(slices.Values(w.Include)), ", ") + "]"
}

// WatchPanes is where the config puts watch w's review panes: the review
// place on its backend (WatchPanesBackend), as ReviewPanes is on [panes]
// backend: the [herdr] review session, [rex] review_session, or
// [herdr_core] review_space. Never bound.
func (c *Config) WatchPanes(w *Watch) terminal.Endpoint {
	return c.ReviewPanesOn(c.WatchPanesBackend(w))
}

// ReviewPanesOn is the review place on backend: the [herdr] review session,
// [rex] review_session, or [herdr_core] review_space. Never bound.
func (c *Config) ReviewPanesOn(backend string) terminal.Endpoint {
	return c.panesOn(backend, c.ReviewHerdr(), c.Rex.ReviewSession, c.HerdrCore.ReviewSpace)
}

// RoutedBackends are the backends some watch routes its review panes to
// apart from [panes] backend (WatchRouted), each once, in watch order: the
// destinations the review daemon's router drives beside its own binding.
func (c *Config) RoutedBackends() []string {
	var out []string
	for i := range c.Watches {
		if b := c.WatchPanesBackend(&c.Watches[i]); c.WatchRouted(&c.Watches[i]) && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// RepoPanesBackend is the backend whose routed destination holds the review
// panes of repository fullName's PRs: its watch's when that watch is routed
// (WatchRouted), "" for the daemon's own binding (no watch, or one that is
// not routed). The router lays a PR's new workspace out there.
func (c *Config) RepoPanesBackend(fullName string) string {
	if w := c.WatchFor(fullName); w != nil && c.WatchRouted(w) {
		return c.WatchPanesBackend(w)
	}
	return ""
}

// YourPanes is your herdr session (YourHerdr) as an endpoint: yours stays
// herdr's whatever [panes] says; it shows the toasts and gives the guards
// your agents.
func (c *Config) YourPanes() terminal.Endpoint { return HerdrPanes(c.YourHerdr()) }

// panesOn is the destination of one side on backend: herdr's session h,
// Rex's session rexSession on [rex] socket, or herdr-core's space space on
// [herdr_core]'s core socket. A backend no build has (Validate refuses it
// first) keeps its name, so nothing opens it as another's.
func (c *Config) panesOn(backend string, h herdr.Session, rexSession, space string) terminal.Endpoint {
	switch backend {
	case terminal.BackendHerdr:
		return HerdrPanes(h)
	case terminal.BackendRex:
		return terminal.Endpoint{Backend: backend, Name: rexSession, Socket: c.Rex.Socket}
	case terminal.BackendHerdrCore:
		return terminal.Endpoint{Backend: backend, Name: space, Socket: c.HerdrCore.Socket}
	}
	return terminal.Endpoint{Backend: backend, Name: h.Name, Socket: h.Socket}
}

// HerdrPanes is herdr session s as an endpoint of herdr's, the one
// herdrterm opens.
func HerdrPanes(s herdr.Session) terminal.Endpoint {
	return terminal.Endpoint{Backend: terminal.BackendHerdr, Name: s.Name, Socket: s.Socket}
}
