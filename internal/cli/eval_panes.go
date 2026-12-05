package cli

// `magnum eval run --panes rex|herdr-core`: a trial of another backend than
// herdr (the bridge's S7). Each case's panes run in a scratch destination
// of magnum's own server of that backend (evalPanes), never the review or
// factory panes, and the daemons and every other replay stay where they are.

import (
	"context"
	"fmt"

	"github.com/zhuravel/magnum/internal/terminal"
)

// evalPanesName is the scratch destination of a trial's panes on magnum's
// own server: herdr-core's space and Rex's session of that name.
const evalPanesName = "eval"

// evalPanes is the scratch destination of `eval run --panes backend`
// (evalPanesName on magnum's own server of backend), zero without the flag.
// It refuses any other backend (herdr's panes are the configured ones), a
// destination the config gives the review or factory panes, the Herdr app's
// own core session, a socket that is another core session's or Rex for
// Mac's own server's (hcSessionOwn, rexSetupOf), and a server that does not
// answer, saying how to bring it up: the run then makes nothing and starts
// nothing. It asks herdr-core's core for its hello on [herdr_core] socket
// (which never starts a core) and Rex's server for its version on [rex]
// socket (REX_AUTOSTART=0).
func evalPanes(ctx context.Context, c *Context, backend string) (terminal.Endpoint, error) {
	cfg := c.Config
	switch backend {
	case "":
		return terminal.Endpoint{}, nil
	case terminal.BackendHerdrCore:
		h := cfg.HerdrCore
		if err := evalPanesApart("herdr_core", "space", h.ReviewSpace, h.FactorySpace); err != nil {
			return terminal.Endpoint{}, err
		}
		if err := hcSessionOwn(h); err != nil {
			return terminal.Endpoint{}, err
		}
		if err := socketTooLong("[herdr_core] socket", h.Socket); err != nil {
			return terminal.Endpoint{}, err
		}
		if _, err := hcHello(ctx, h.Socket); err != nil {
			return terminal.Endpoint{}, fmt.Errorf("no core of herdr-core session %s answers on %s: %w\nfix: `magnum panes up herdr-core` "+
				"starts it, then run this again", h.Session, inspTilde(h.Socket), err)
		}
		return terminal.Endpoint{Backend: backend, Name: evalPanesName, Socket: h.Socket}, nil
	case terminal.BackendRex:
		r := cfg.Rex
		if err := evalPanesApart("rex", "session", r.ReviewSession, r.FactorySession); err != nil {
			return terminal.Endpoint{}, err
		}
		s, err := rexSetupOf(c)
		if err != nil {
			return terminal.Endpoint{}, err
		}
		if _, err := rexServerVersion(ctx, daemonSys.runner(false, nil), s.cli, r.Socket); err != nil {
			return terminal.Endpoint{}, fmt.Errorf("magnum's Rex server does not answer on %s: %w\nfix: `magnum panes up rex` brings it "+
				"up, then run this again", inspTilde(r.Socket), err)
		}
		return terminal.Endpoint{Backend: backend, Name: evalPanesName, Socket: r.Socket}, nil
	}
	return terminal.Endpoint{}, fmt.Errorf("--panes %q: a trial runs in rex or herdr-core (without --panes the replays run in the "+
		"configured panes)", backend)
}

// evalPanesApart refuses a config whose review or factory panes ([table]
// review_<what> or factory_<what>) are named evalPanesName: a trial's
// panes would join theirs.
func evalPanesApart(table, what, review, factory string) error {
	for _, k := range []struct{ key, name string }{{"review_" + what, review}, {"factory_" + what, factory}} {
		if k.name == evalPanesName {
			return fmt.Errorf("[%s] %s is %q, the %s a trial's panes run in: they would join magnum's own\nfix: name that %s otherwise",
				table, k.key, evalPanesName, what, what)
		}
	}
	return nil
}

// evalPanesWhere names a trial's destination for the run's first line:
// ", panes in herdr-core space "eval"" or ", panes in Rex session "eval"";
// "" without one.
func evalPanesWhere(p terminal.Endpoint) string {
	switch p.BackendName() {
	case terminal.BackendHerdrCore:
		return fmt.Sprintf(", panes in herdr-core space %q", p.Name)
	case terminal.BackendRex:
		return fmt.Sprintf(", panes in Rex session %q", p.Name)
	}
	return ""
}
