package config

import (
	"cmp"
	"fmt"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Panes is [panes]: where magnum's own panes run, for both daemons (the
// review panes of [herdr] and the factory's of [factory] alike).
type Panes struct {
	// Backend is the program that runs them: "herdr" ("" too), the one the
	// daemons take. Rex ("rex", [rex]) and herdr-core ("herdr-core",
	// [herdr_core]) are built but not selectable yet; any other value is
	// refused.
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

// validatePanes refuses a backend the daemons do not take: Rex and
// herdr-core as not selectable yet, any other name as unknown; and checks
// [rex] and [herdr_core], which no daemon takes yet either.
func (c *Config) validatePanes() []error {
	var errs []error
	for _, k := range []struct{ key, value, empty string }{
		{"panes.backend", c.PanesBackend(), `"" means herdr`},
		{"panes.factory", c.Panes.Factory, `"" follows panes.backend`},
	} {
		switch k.value {
		case "", terminal.BackendHerdr:
		case terminal.BackendRex, terminal.BackendHerdrCore:
			errs = append(errs, fmt.Errorf(`%s %q: Rex and herdr-core are built but not selectable yet: this build runs magnum's panes in %q alone (%s)`,
				k.key, k.value, terminal.BackendHerdr, k.empty))
		default:
			errs = append(errs, fmt.Errorf(`%s %q: only %q is built (%s; Rex and herdr-core are built but not selectable yet)`,
				k.key, k.value, terminal.BackendHerdr, k.empty))
		}
	}
	errs = append(errs, c.validateRex()...)
	return append(errs, c.validateHerdrCore()...)
}

// ReviewPanes is where the config puts magnum's review panes, on [panes]
// backend: herdr's review session (ReviewHerdr), the [rex] review_session
// on magnum's own Rex server, or the [herdr_core] review_space of its core
// session. It is a destination the config names, never bound (no Scope, no
// Instance): the App opens the panes where the registry's ids came from,
// and the daemon moves them here.
func (c *Config) ReviewPanes() terminal.Endpoint {
	return c.panesOn(c.PanesBackend(), c.ReviewHerdr(), c.Rex.ReviewSession, c.HerdrCore.ReviewSpace)
}

// FactoryPanes is where the config puts the factory's panes, on [panes]
// factory (PanesFactory): herdr's factory session (FactoryHerdr), the [rex]
// factory_session, or the [herdr_core] factory_space.
func (c *Config) FactoryPanes() terminal.Endpoint {
	return c.panesOn(c.PanesFactory(), c.FactoryHerdr(), c.Rex.FactorySession, c.HerdrCore.FactorySpace)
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
