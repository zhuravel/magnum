package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// statusServer is one of magnum's own pane servers as `magnum status` and
// `magnum panes` show it: whether it answers on its socket, its version,
// and for Rex its LaunchAgent's state. A look never starts a server: Rex's
// runs with REX_AUTOSTART=0, herdr-core's is the core's hello over its
// socket, never the hc CLI.
type statusServer struct {
	Backend string `json:"backend"`
	// Name is what it serves: the Rex server, or herdr-core's session.
	Name    string `json:"name"`
	Socket  string `json:"socket"`
	Answers bool   `json:"answers"`
	// Version is the server's: rex's, or the core's hc version.
	Version string `json:"version,omitempty"`
	// Launchd is the Rex job's state (describeLaunchdState), "" for
	// herdr-core, which no job runs.
	Launchd string `json:"launchd,omitempty"`
	// Why is why it does not answer, or why the look failed.
	Why string `json:"why,omitempty"`
}

// readPaneServer looks at backend's server.
func readPaneServer(ctx context.Context, cfg *config.Config, run execx.Runner, uid int, userHome, backend string) statusServer {
	if backend == terminal.BackendRex {
		return readRexServer(ctx, cfg, run, uid, userHome)
	}
	h := cfg.HerdrCore
	s := statusServer{Backend: backend, Name: "session " + h.Session, Socket: h.Socket}
	hello, err := hcHello(ctx, h.Socket)
	if err != nil {
		s.Why = err.Error()
		return s
	}
	s.Answers, s.Version = true, hello.Version
	return s
}

// readRexServer looks at magnum's Rex server: its job, then the server on
// its socket. Off macOS no launchd job runs it (supervisor.go), so only
// the server is looked at.
func readRexServer(ctx context.Context, cfg *config.Config, run execx.Runner, uid int, userHome string) statusServer {
	s := statusServer{Backend: terminal.BackendRex, Name: "magnum's server", Socket: cfg.Rex.Socket}
	if !daemonSys.underSystemd() {
		s.Launchd = rexJobState(ctx, run, uid)
	}
	cli, err := rexterm.FindCLI(cfg.Rex.Binary, userHome)
	if err != nil {
		s.Why = err.Error()
		return s
	}
	v, err := rexServerVersion(ctx, run, cli, cfg.Rex.Socket)
	if err != nil {
		s.Why = err.Error()
		return s
	}
	s.Answers, s.Version = true, v.Version
	return s
}

// rexJobState is the state of magnum's Rex job (describeLaunchdState), or
// why launchctl could not tell.
func rexJobState(ctx context.Context, run execx.Runner, uid int) string {
	st, err := launchd.Status(ctx, run, uid, rexLabel)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return describeLaunchdState(st)
}

// text is the server's line: "rex (magnum's server) answers on
// ~/.local/state/magnum/rex/server.sock: rex 1.0.1, launchd running, pid
// 4242", or why it does not and how to bring it up.
func (s statusServer) text() string {
	line := fmt.Sprintf("%s (%s) ", s.Backend, s.Name)
	if s.Answers {
		line += fmt.Sprintf("answers on %s: %s %s", inspTilde(s.Socket), serverProgram(s.Backend), s.Version)
	} else {
		line += fmt.Sprintf("does not answer on %s", inspTilde(s.Socket))
	}
	if s.Launchd != "" {
		line += ", launchd " + s.Launchd
	}
	if !s.Answers {
		line += fmt.Sprintf(" (%s): `magnum panes up %s` brings it up", s.Why, s.Backend)
	}
	return line
}

// serverProgram is the program whose version a server reports.
func serverProgram(backend string) string {
	if backend == terminal.BackendRex {
		return "rex"
	}
	return "hc"
}

// runPanesStatus is `magnum panes`: one line per pane server of magnum's,
// whether the config selects it or not, after the backends [panes] names.
func runPanesStatus(c *Context, pos []string) int {
	if !daemonGroupNoArgs(c, "panes", panesUsage, pos) {
		return 2
	}
	if !loadDaemonGroupConfig(c, "panes") {
		return 1
	}
	userHome, err := daemonSys.UserHome()
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum panes: find your home directory: %v\nfix: set HOME\n", err)
		return 1
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	fmt.Fprintf(c.Stdout, "panes:    %s\n", configPanesLine(c.Config))
	run := daemonSys.runner(false, c.Stdout)
	for _, b := range paneServerBackends {
		renderServer(c.Stdout, readPaneServer(ctx, c.Config, run, daemonSys.UID(), userHome, b))
	}
	return 0
}

// renderServer prints one server's line.
func renderServer(w io.Writer, s statusServer) {
	fmt.Fprintf(w, "server:   %s\n", statusSafe(s.text(), 0))
}

// statusServersOf is statusDeps' Servers: the servers the config runs
// panes on, read at each status, or nil when it runs them in herdr alone
// (or there is no config).
func statusServersOf(cfg *config.Config, run execx.Runner, uid int, userHome string) func(ctx context.Context) []statusServer {
	if cfg == nil {
		return nil
	}
	backends := selectedPaneServers(cfg)
	if len(backends) == 0 {
		return nil
	}
	return func(ctx context.Context) []statusServer {
		out := make([]statusServer, 0, len(backends))
		for _, b := range backends {
			out = append(out, readPaneServer(ctx, cfg, run, uid, userHome, b))
		}
		return out
	}
}
