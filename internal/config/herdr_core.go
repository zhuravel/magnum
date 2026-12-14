package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/terminal"
)

// HerdrCore is [herdr_core]: the herdr-core session (the core of the Herdr
// app) where magnum's panes run on [panes] backend (or factory)
// "herdr-core": one core session holds both
// daemons' panes, each in a space of its own, which the Herdr app's
// sidebar shows.
type HerdrCore struct {
	// Binary is the hc CLI: "" = hc on PATH.
	Binary string `toml:"binary"`
	// Session is the core session (hc's HC_SESSION).
	Session string `toml:"session"`
	// Socket is its core's socket: "" = the session's own
	// (HerdrCoreSocket); never another session's (CheckHerdrCoreSocket).
	Socket string `toml:"socket"`
	// ReviewSpace and FactorySpace are the spaces of the review panes and
	// of the factory's (the terminals' herdr.space label, hcterm's
	// Endpoint.Name).
	ReviewSpace  string `toml:"review_space"`
	FactorySpace string `toml:"factory_space"`
	// AppHome is the home (HERDR_APP_HOME) of the Herdr app window that
	// shows Session, which `magnum open`, the screens' o and
	// reveal_on_attention show a pane in through the app's CLI (hcterm.App);
	// "" shows none there: magnum prints where the pane is. Never the app's
	// own home (HerdrAppYours, $XDG_CONFIG_HOME/herdr-app, or a link to
	// either: CheckHerdrAppHome), whose window shows your core session.
	AppHome string `toml:"app_home"`
	// Size is the size magnum's new terminals start at, COLSxROWS from 80x24
	// to 1000x500 ("" = the core's configured headless size, 200x120 by
	// default): PaneSize.
	Size string `toml:"size"`
}

// DefaultHerdrCore is [herdr_core] before any layer: session magnum with
// the spaces reviews and factory, on the session's own socket, terminals
// of 200x50.
func DefaultHerdrCore() HerdrCore {
	return HerdrCore{Session: "magnum", ReviewSpace: "reviews", FactorySpace: "factory", AppHome: "~/.config/herdr-app-magnum",
		Size: DefaultPaneSize}
}

// PaneSize is [herdr_core] size as the adapter takes it
// (hcterm.Backend.WithSize): the zero Size for "", and for a size
// validateHerdrCore refuses.
func (h HerdrCore) PaneSize() terminal.Size {
	s, _ := terminal.ParseSize(h.Size)
	return s
}

// HerdrAppYours is the home of the Herdr app's own window (the app's home
// when HERDR_APP_HOME is unset), whose window shows your core session
// (HerdrCoreYours), never magnum's.
const HerdrAppYours = "~/.config/herdr-app"

// CheckHerdrAppHome refuses the home of the Herdr app's own window
// (herdrAppHomesYours: HerdrAppYours, and $XDG_CONFIG_HOME/herdr-app when
// that is set), by what the path is, not how it is spelled: both sides
// with their links resolved (resolvedPath: a link to that home, or to a
// folder above it, is that home, also before the home is made), the case
// ignored as macOS's file names ignore it. A focus there would switch the
// space and the tab of your own window. "" (no window) is magnum's to
// name. D5's other half, magnum's core session as a machine of your own
// window, would need this lifted.
func CheckHerdrAppHome(home string) error {
	if home == "" {
		return nil
	}
	got := resolvedPath(paths.Expand(home))
	for _, yours := range herdrAppHomesYours() {
		if strings.EqualFold(got, resolvedPath(yours)) {
			return fmt.Errorf("herdr_core.app_home %q is the home of the Herdr app's own window, which shows your core session: "+
				"magnum would switch the space and the tab of your window (name the home of the window you open on "+
				"herdr_core.session, or leave it empty)", home)
		}
	}
	return nil
}

// herdrAppHomesYours are the homes the Herdr app's own window may have:
// HerdrAppYours, and $XDG_CONFIG_HOME/herdr-app when that variable is set,
// which the app reads before ~/.config (its app_dir: HERDR_APP_HOME, else
// $XDG_CONFIG_HOME/herdr-app, else ~/.config/herdr-app). Both are refused:
// magnum's environment need not be the app's.
func herdrAppHomesYours() []string {
	homes := []string{paths.Expand(HerdrAppYours)}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		homes = append(homes, filepath.Join(xdg, "herdr-app"))
	}
	return homes
}

// resolvedPath is p cleaned, with its links resolved: the whole path's
// when it exists, else its nearest existing folder's with the rest as
// written (a home not made yet); a link whose target is not there (a link
// to a home not made yet) is its target, resolved the same way.
func resolvedPath(p string) string {
	hops := 0
	return resolvedHops(p, &hops)
}

// maxLinkHops bounds the dangling links resolvedPath follows by hand, as
// the kernel bounds a path's links (MAXSYMLINKS): a loop of links would
// never end.
const maxLinkHops = 32

// resolvedHops is resolvedPath with *hops dangling links followed so far,
// which it counts.
func resolvedHops(p string, hops *int) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 && *hops < maxLinkHops {
		if target, err := os.Readlink(p); err == nil {
			*hops++
			if !filepath.IsAbs(target) { // relative to the link's folder
				target = filepath.Join(resolvedHops(parent, hops), target)
			}
			return resolvedHops(target, hops)
		}
	}
	if parent == p {
		return p
	}
	return filepath.Join(resolvedHops(parent, hops), filepath.Base(p))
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

// CheckHerdrCoreSocket refuses a core socket that is not session's (its
// [herdr_core] session) but another core session's: the Herdr app's own
// (HerdrCoreYours, in any case, as the socket's name or its folder's), and
// one hc lays out for another session, <name>/<name>.sock in hc's state or
// <name>.sock in a folder herdr-core ($XDG_RUNTIME_DIR's), the name compared
// in any case. A trial's panes, `magnum panes up` and `magnum panes
// restart` would reach that session's core, the one behind your Herdr
// window, and take it for magnum's. "" (the session's own) and a socket of
// another shape are magnum's to name.
func CheckHerdrCoreSocket(session, socket string) error {
	if socket == "" {
		return nil
	}
	file, dir := filepath.Base(socket), filepath.Base(filepath.Dir(socket))
	name, isSock := strings.CutSuffix(file, ".sock")
	if strings.EqualFold(dir, HerdrCoreYours) || isSock && strings.EqualFold(name, HerdrCoreYours) {
		return fmt.Errorf("herdr_core.socket %q is the socket of the Herdr app's own core session, yours: a trial or a "+
			"restart of magnum's core would reach the core behind your Herdr window (leave it empty: the socket of "+
			"herdr_core.session)", socket)
	}
	if isSock && (strings.EqualFold(dir, name) || dir == "herdr-core") && !strings.EqualFold(name, session) {
		return fmt.Errorf("herdr_core.socket %q is the socket of core session %q, not of herdr_core.session %q: a trial or "+
			"a restart of magnum's core would reach that session's core (leave it empty: the session's own socket)", socket, name, session)
	}
	return nil
}

// HerdrCoreSocket is the core socket of herdr-core session name where hc
// lays it out: off macOS with a runtime directory (execx.RuntimeDir:
// $XDG_RUNTIME_DIR, else /run/user/<uid>), <runtime dir>/herdr-core/<name>.sock;
// else (macOS, where a test binary acts too: execx.HostOS)
// ~/.local/state/herdr-core/<name>/<name>.sock. A core elsewhere
// ($XDG_STATE_HOME) is named by [herdr_core] socket.
func HerdrCoreSocket(name string) string {
	return herdrCoreSocketOn(execx.HostOS(), execx.RuntimeDir(), name)
}

// herdrCoreSocketOn is HerdrCoreSocket on the system goos with the runtime
// directory runtimeDir ("" when there is none).
func herdrCoreSocketOn(goos, runtimeDir, name string) string {
	if goos != "darwin" && runtimeDir != "" {
		return filepath.Join(runtimeDir, "herdr-core", name+".sock")
	}
	return paths.Expand("~/.local/state/herdr-core/" + name + "/" + name + ".sock")
}

// expandHerdrCore resolves ~ in [herdr_core]'s paths and fills the socket of
// its session.
func (c *Config) expandHerdrCore() {
	c.HerdrCore.Binary = paths.Expand(c.HerdrCore.Binary)
	c.HerdrCore.Socket = paths.Expand(c.HerdrCore.Socket)
	c.HerdrCore.AppHome = paths.Expand(c.HerdrCore.AppHome)
	if c.HerdrCore.Socket == "" && c.HerdrCore.Session != "" {
		c.HerdrCore.Socket = HerdrCoreSocket(c.HerdrCore.Session)
	}
}

// validateHerdrCore checks [herdr_core]: a session name hc takes as a
// folder's and that is not the operator's own, two spaces named alike and apart (one space would hold the
// review panes and the factory's copies), an absolute socket (or empty,
// before it is resolved) that is no other core session's
// (CheckHerdrCoreSocket), and an absolute app home (or empty) that is not
// the Herdr app's own window's (CheckHerdrAppHome).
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
	if err := CheckHerdrCoreSocket(h.Session, h.Socket); err != nil {
		errs = append(errs, err)
	}
	if h.ReviewSpace != "" && h.ReviewSpace == h.FactorySpace {
		errs = append(errs, fmt.Errorf("herdr_core.review_space and herdr_core.factory_space are both %q: magnum's review panes "+
			"would hold the factory's copies", h.ReviewSpace))
	}
	if _, err := terminal.ParseSize(h.Size); err != nil {
		errs = append(errs, fmt.Errorf("herdr_core.size %w", err))
	}
	if h.Socket != "" && !filepath.IsAbs(h.Socket) {
		errs = append(errs, fmt.Errorf("herdr_core.socket must be absolute after ~ expands (or empty for the session's own), got %q", h.Socket))
	}
	if err := CheckHerdrAppHome(h.AppHome); err != nil {
		errs = append(errs, err)
	} else if h.AppHome != "" && !filepath.IsAbs(paths.Expand(h.AppHome)) {
		errs = append(errs, fmt.Errorf("herdr_core.app_home must be absolute after ~ expands (or empty for no Herdr app window), got %q", h.AppHome))
	}
	return errs
}
