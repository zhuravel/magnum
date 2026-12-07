package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// Rex is [rex]: magnum's own Rex server, where its panes run on [panes]
// backend (or factory) "rex". The server is
// magnum's alone, never the Rex app's (its resume rules off, so magnum is
// the only one that brings an agent back), and its two sessions hold the
// review panes and the factory's; the review daemon's move binds its
// session by its full id (a label is never an address once recorded).
type Rex struct {
	// Binary is the rex CLI: "" = rex on PATH, else on macOS the CLI in Rex
	// for Mac's server bundle (rexterm.FindCLI).
	Binary string `toml:"binary"`
	// Socket is the server's socket: "" = server.sock in StateDir; never
	// Rex for Mac's own server's (CheckRexSocket).
	Socket string `toml:"socket"`
	// StateDir is the server's state: "" = <state dir>/rex.
	StateDir string `toml:"state_dir"`
	// ReviewSession and FactorySession label the sessions of the review
	// panes and of the factory's.
	ReviewSession  string `toml:"review_session"`
	FactorySession string `toml:"factory_session"`
	// MaxWindows is the server's cap of windows per session (Rex's own
	// default is 64), which its start passes.
	MaxWindows int `toml:"max_windows"`
	// Size is the size magnum's new blocks start at, COLSxROWS from 80x24 to
	// 1000x500 ("" = Rex's own 80x24, which no client changes while none
	// views the block): PaneSize.
	Size string `toml:"size"`
}

// DefaultPaneSize is the size magnum's new panes start at on Rex and
// herdr-core ([rex] size, [herdr_core] size) unless the config says
// otherwise: room for an agent's dialog with its options.
const DefaultPaneSize = "200x50"

// DefaultRex is [rex] before any layer: the sessions reviews and factory,
// 256 windows each, blocks of 200x50; the paths follow the layout
// (expandRex).
func DefaultRex() Rex {
	return Rex{ReviewSession: "reviews", FactorySession: "factory", MaxWindows: 256, Size: DefaultPaneSize}
}

// PaneSize is [rex] size as the adapter takes it (rexterm.Backend.WithSize):
// the zero Size for "", and for a size validateRex refuses.
func (r Rex) PaneSize() terminal.Size {
	s, _ := terminal.ParseSize(r.Size)
	return s
}

// expandRex resolves ~ in [rex]'s paths and fills their defaults: the state
// in <state dir>/rex when the layout names one, the socket in the state.
func (c *Config) expandRex() {
	c.Rex.Binary = paths.Expand(c.Rex.Binary)
	c.Rex.StateDir = paths.Expand(c.Rex.StateDir)
	if c.Rex.StateDir == "" && c.Layout.Valid() {
		c.Rex.StateDir = filepath.Join(c.Layout.State(), "rex")
	}
	c.Rex.Socket = paths.Expand(c.Rex.Socket)
	if c.Rex.Socket == "" && c.Rex.StateDir != "" {
		c.Rex.Socket = filepath.Join(c.Rex.StateDir, "server.sock")
	}
}

// CheckRexSocket refuses a [rex] socket that is Rex for Mac's own server's:
// rexterm.MacSocket under home, compared in any case (macOS's file names
// ignore it). magnum's Rex server is its own, with no resume rules: a
// trial's panes, `magnum panes up rex` and `magnum panes restart rex` would
// reach your sessions on the app's server and take it for magnum's. A
// state_dir in the app's folder gives its socket too.
func CheckRexSocket(socket, home string) error {
	if socket == "" || home == "" || !strings.EqualFold(filepath.Clean(socket), filepath.Join(home, rexterm.MacSocket)) {
		return nil
	}
	return fmt.Errorf("rex.socket %q is the socket of Rex for Mac's own server, yours: magnum's Rex server is its own, "+
		"and a trial or `magnum panes up rex` would reach your sessions (leave it empty: server.sock in rex.state_dir, "+
		"outside the app's folder)", socket)
}

// validateRex checks [rex]: each session's name is one Rex reads as a label
// alone (never digits alone, 4 hex characters or more, or a leading -; see
// rexterm.LabelOnly) and a session name hc and herdr take too, the two
// apart in any case (Rex finds a session by its label in any case, so
// "reviews" and "Reviews" are one session's: it would hold the review
// panes and the factory's copies); a positive window cap; absolute paths
// (or empty, without a layout); a socket that is not Rex for Mac's
// (CheckRexSocket).
func (c *Config) validateRex() []error {
	r := c.Rex
	var errs []error
	for _, s := range []struct{ key, name string }{{"rex.review_session", r.ReviewSession}, {"rex.factory_session", r.FactorySession}} {
		if !herdrSessionRe.MatchString(s.name) || !rexterm.LabelOnly(s.name) {
			errs = append(errs, fmt.Errorf("%s %q must be a session label (letters, digits, . _ -; never digits alone or 4 hex "+
				"characters or more, which Rex reads as a session's place or id)", s.key, s.name))
		}
	}
	if r.ReviewSession != "" && strings.EqualFold(r.ReviewSession, r.FactorySession) {
		errs = append(errs, fmt.Errorf("rex.review_session and rex.factory_session name one session (%q, %q: Rex reads a label "+
			"in any case): magnum's review panes would hold the factory's copies", r.ReviewSession, r.FactorySession))
	}
	if r.MaxWindows < 1 {
		errs = append(errs, fmt.Errorf("rex.max_windows must be at least 1, got %d", r.MaxWindows))
	}
	if _, err := terminal.ParseSize(r.Size); err != nil {
		errs = append(errs, fmt.Errorf("rex.size %w", err))
	}
	for _, p := range []struct{ key, path string }{{"rex.socket", r.Socket}, {"rex.state_dir", r.StateDir}} {
		if p.path != "" && !filepath.IsAbs(p.path) {
			errs = append(errs, fmt.Errorf("%s must be absolute after ~ expands (or empty for its default), got %q", p.key, p.path))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if err := CheckRexSocket(r.Socket, home); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}
