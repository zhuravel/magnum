package config

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zhuravel/magnum/internal/paths"
)

// HerdrCore is [herdr_core]: the herdr-core session (the core of the Herdr
// app) where magnum's panes run on [panes] backend (or factory)
// "herdr-core", which no daemon takes yet: one core session holds both
// daemons' panes, each in a space of its own, which the Herdr app's
// sidebar shows.
type HerdrCore struct {
	// Binary is the hc CLI: "" = hc on PATH.
	Binary string `toml:"binary"`
	// Session is the core session (hc's HC_SESSION).
	Session string `toml:"session"`
	// Socket is its core's socket: "" = the session's own
	// (HerdrCoreSocket).
	Socket string `toml:"socket"`
	// ReviewSpace and FactorySpace are the spaces of the review panes and
	// of the factory's (the terminals' herdr.space label, hcterm's
	// Endpoint.Name).
	ReviewSpace  string `toml:"review_space"`
	FactorySpace string `toml:"factory_space"`
}

// DefaultHerdrCore is [herdr_core] before any layer: session magnum with
// the spaces reviews and factory, on the session's own socket.
func DefaultHerdrCore() HerdrCore {
	return HerdrCore{Session: "magnum", ReviewSpace: "reviews", FactorySpace: "factory"}
}

// HerdrCoreYours is the core session of the Herdr app's own window (hc's
// session when HC_SESSION is unset): the operator's, never magnum's.
const HerdrCoreYours = "default"

// CheckHerdrCoreSession refuses a core session that is the operator's own
// (HerdrCoreYours, in any case: hc keeps a session's state in a folder of
// its name, and macOS's file names ignore case). magnum's panes run in a
// core session of their own, so that `magnum panes restart herdr-core`
// never restarts the core behind his Herdr window, nor ends its streams.
func CheckHerdrCoreSession(name string) error {
	if strings.EqualFold(name, HerdrCoreYours) {
		return fmt.Errorf("herdr_core.session %q is the Herdr app's own session, yours: magnum's panes run in a core "+
			"session of their own, so that a restart of magnum's core never restarts the one behind your Herdr window "+
			"(leave it \"magnum\")", name)
	}
	return nil
}

// HerdrCoreSocket is the core socket of herdr-core session name as hc lays
// its state out without $XDG_RUNTIME_DIR (macOS):
// ~/.local/state/herdr-core/<name>/<name>.sock. It never reads the
// environment; a core elsewhere ($XDG_STATE_HOME, Linux's
// $XDG_RUNTIME_DIR) is named by [herdr_core] socket.
func HerdrCoreSocket(name string) string {
	return paths.Expand("~/.local/state/herdr-core/" + name + "/" + name + ".sock")
}

// expandHerdrCore resolves ~ in [herdr_core]'s paths and fills the socket of
// its session.
func (c *Config) expandHerdrCore() {
	c.HerdrCore.Binary = paths.Expand(c.HerdrCore.Binary)
	c.HerdrCore.Socket = paths.Expand(c.HerdrCore.Socket)
	if c.HerdrCore.Socket == "" && c.HerdrCore.Session != "" {
		c.HerdrCore.Socket = HerdrCoreSocket(c.HerdrCore.Session)
	}
}

// validateHerdrCore checks [herdr_core]: a session name hc takes as a
// folder's and that is not the operator's own, two spaces named alike and apart (one space would hold the
// review panes and the factory's copies), an absolute socket (or empty,
// before it is resolved).
func (c *Config) validateHerdrCore() []error {
	h := c.HerdrCore
	var errs []error
	for _, s := range []struct{ key, name string }{
		{"herdr_core.session", h.Session}, {"herdr_core.review_space", h.ReviewSpace}, {"herdr_core.factory_space", h.FactorySpace},
	} {
		if !herdrSessionRe.MatchString(s.name) {
			errs = append(errs, fmt.Errorf("%s %q must be a name of letters, digits, . _ - (not starting with . _ -)", s.key, s.name))
		}
	}
	if err := CheckHerdrCoreSession(h.Session); err != nil {
		errs = append(errs, err)
	}
	if h.ReviewSpace != "" && h.ReviewSpace == h.FactorySpace {
		errs = append(errs, fmt.Errorf("herdr_core.review_space and herdr_core.factory_space are both %q: magnum's review panes "+
			"would hold the factory's copies", h.ReviewSpace))
	}
	if h.Socket != "" && !filepath.IsAbs(h.Socket) {
		errs = append(errs, fmt.Errorf("herdr_core.socket must be absolute after ~ expands (or empty for the session's own), got %q", h.Socket))
	}
	return errs
}
