package cli

// magnum's own pane servers (bridge S6, the operator's D5 and D6): the Rex
// server its LaunchAgent runs (rexLabel: `rex server run` on [rex]'s socket
// and state, resume off), and the herdr-core core of [herdr_core] session.
// `magnum panes up` brings one up, explicitly, before any config selects it;
// `magnum panes restart` is the only way either restarts, after a drain of
// both daemons; `magnum install` brings up the one the config selects
// ([panes] backend or factory). On herdr, magnum has no server of its own:
// herdr is the operator's.

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/systemd"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// rexLabel is the LaunchAgent of magnum's own Rex server, beside the review
// daemon's (launchd.DefaultLabel) and the factory daemon's
// (factory.LaunchLabel).
const rexLabel = "zhuravel.magnum.rex"

// paneSocketMax is the longest socket path magnum's pane servers bind: a
// unix socket's path holds 104 bytes with its NUL, and hc refuses a longer
// one too (probed, hc 0.1.23).
const paneSocketMax = rexterm.SocketMax

// paneServerWait bounds the wait for a server that was just started or
// restarted to answer; paneServerPoll is the time between two looks.
const (
	paneServerWait = 20 * time.Second
	paneServerPoll = 500 * time.Millisecond
)

// paneServerBackends are the backends magnum runs a server of its own for,
// in the order the commands take them.
var paneServerBackends = []string{terminal.BackendRex, terminal.BackendHerdrCore}

// rexLaunchdLog is launchd's capture of the Rex server's stdout and stderr,
// beside the daemons' (launchd.LogName, factoryLaunchdLog).
func rexLaunchdLog(l paths.Layout) string { return filepath.Join(l.Logs(), "rex-launchd.log") }

// rexInitPath is the Rex server's config file (rexterm.InitLua), in its
// state.
func rexInitPath(cfg *config.Config) string { return filepath.Join(cfg.Rex.StateDir, "init.lua") }

// selectedPaneServers are the backends of magnum's own servers that the
// config runs panes on: [panes] backend and factory, then each watch's
// routed destination ([[watch]] panes), without herdr, each once.
func selectedPaneServers(cfg *config.Config) []string {
	var out []string
	for _, b := range append([]string{cfg.PanesBackend(), cfg.PanesFactory()}, cfg.RoutedBackends()...) {
		if slices.Contains(paneServerBackends, b) && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// paneServerEnv is the environment of magnum's own pane servers, and so of
// every shell and agent in their panes: PATH (launchdPATH), HOME and SHELL
// (when unset zsh on macOS, the user's login shell elsewhere:
// execx.LoginShellOf), and USER, LOGNAME, LANG, TMPDIR and SSH_AUTH_SOCK
// when the environment that brings the server up has them. Off macOS the
// user's runtime directory goes in as XDG_RUNTIME_DIR too
// (daemonSys.runtimeDir: the variable, else /run/user/<uid>; hc keeps its
// sockets under it there, and the programs reach the user's systemd and bus
// through it), and MISE_TRUSTED_CONFIG_PATHS when the environment has it
// (the user unit's core has it, so mise trusts the checkouts' files).
// Nothing else of that environment goes in: no REX_* or HC_* (they would
// retarget a call or a start), no MAGNUM_* or HERDR_*, no other XDG_* (they
// would move a server's state), and no CLAUDECODE of a Claude session the
// command runs in, which would make every Claude in the panes a nested one.
// forLaunchd leaves macOS's own ssh-agent socket out: launchd gives a job
// that one anew at each login, and a path saved in a plist goes stale at
// the next.
func paneServerEnv(userHome string, getenv func(string) string, forLaunchd bool) map[string]string {
	shell := "/bin/zsh"
	keep := []string{"USER", "LOGNAME", "LANG", "TMPDIR", "SSH_AUTH_SOCK"}
	if goos := execx.HostOS(); goos != "darwin" {
		shell = execx.LoginShellOf(goos, getenv)
		keep = append(keep, "MISE_TRUSTED_CONFIG_PATHS")
	}
	env := map[string]string{"PATH": launchdPATH(userHome), "HOME": userHome, "SHELL": cmp.Or(getenv("SHELL"), shell)}
	for _, k := range keep {
		if v := getenv(k); v != "" {
			env[k] = v
		}
	}
	if d := daemonSys.runtimeDir(getenv); d != "" {
		env["XDG_RUNTIME_DIR"] = d
	}
	if forLaunchd && strings.Contains(env["SSH_AUTH_SOCK"], "/com.apple.launchd.") {
		delete(env, "SSH_AUTH_SOCK")
	}
	return env
}

// rexPlistOptions describes the LaunchAgent of magnum's Rex server: `<cli>
// server run --listen unix://<socket> --state-dir <state> --config
// <state>/init.lua --max-windows N` ([rex]), restarted by launchd after an
// abnormal exit (a clean `rex server stop` stays stopped), Interactive like
// the daemons (its programs are the agents), with paneServerEnv's
// environment alone and its output in logs/rex-launchd.log.
func rexPlistOptions(cfg *config.Config, layout paths.Layout, userHome, cli string) launchd.Options {
	return launchd.Options{
		Label: rexLabel,
		ProgramArguments: append([]string{cli},
			rexterm.ServerArgs(cfg.Rex.Socket, cfg.Rex.StateDir, rexInitPath(cfg), cfg.Rex.MaxWindows)...),
		WorkingDir:      userHome,
		Env:             paneServerEnv(userHome, daemonSys.Getenv, true),
		StdoutPath:      rexLaunchdLog(layout),
		StderrPath:      rexLaunchdLog(layout),
		KeepAlive:       true,
		ThrottleSeconds: int(launchdThrottle / time.Second),
		ProcessType:     launchd.ProcessTypeInteractive,
	}
}

// rexCmd is `<cli> -S <socket> args...`, for a look at magnum's Rex server:
// no REX_* of this environment (rexterm.EnvUnset) and REX_AUTOSTART=0, so a
// server that is down is an error and never a start.
func rexCmd(cli, socket string, args ...string) execx.Cmd {
	return execx.Cmd{
		Name: cli, Args: append([]string{"-S", socket}, args...),
		Env: map[string]string{"REX_AUTOSTART": "0"}, Unset: rexterm.EnvUnset(os.Environ()),
		Timeout: 10 * time.Second, Probe: true, NoTTY: true, Label: "rex " + strings.Join(args, " "),
	}
}

// rexServerVersion asks magnum's Rex server on socket for its version (the
// API's server.version).
func rexServerVersion(ctx context.Context, run execx.Runner, cli, socket string) (rexterm.Version, error) {
	res, err := run.Run(ctx, rexCmd(cli, socket, "api", "call", "server.version"))
	if err != nil {
		return rexterm.Version{}, fmt.Errorf("rex -S %s api call server.version: %w", inspTilde(socket), err)
	}
	return rexterm.ParseServerVersion(res.Stdout)
}

// hcServerCmd is `hc server <verb> --json` for session, run through
// `/usr/bin/env -i` with paneServerEnv's environment and HC_SESSION alone:
// the core it starts keeps that environment (a restart keeps it too) and
// gives it to every program in its terminals. It starts in a session of
// its own (NoTTY), as the core itself does.
func hcServerCmd(hc, session, userHome, verb string) execx.Cmd {
	env := paneServerEnv(userHome, daemonSys.Getenv, false)
	env["HC_SESSION"] = session
	args := []string{"-i"}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		args = append(args, k+"="+env[k])
	}
	args = append(args, hc, "server", verb, "--json")
	return execx.Cmd{Name: "/usr/bin/env", Args: args, Timeout: hcStartTimeout, Mutates: true, NoTTY: true,
		Label: "hc server " + verb + " (session " + session + ")"}
}

// hcHello asks the core on socket for its hello (daemonSys.HCHello, else
// hcterm's), which never starts a core, within hcHelloTimeout.
func hcHello(ctx context.Context, socket string) (hcterm.Hello, error) {
	ctx, cancel := context.WithTimeout(ctx, hcHelloTimeout)
	defer cancel()
	if daemonSys.HCHello != nil {
		return daemonSys.HCHello(ctx, socket)
	}
	b, err := hcterm.New(terminal.Endpoint{Name: "magnum", Socket: socket})
	if err != nil {
		return hcterm.Hello{}, err
	}
	return b.Hello(ctx)
}

// hcBinary is [herdr_core] binary as a path: hc on PATH when it is empty.
func hcBinary(cfg *config.Config) (string, error) {
	name := cmp.Or(cfg.HerdrCore.Binary, "hc")
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("the hc CLI (%s): %w", name, err)
	}
	return p, nil
}

// waitAnswer polls look every paneServerPoll until it answers, for at most
// paneServerWait by the clock (daemonSys.now): a look that takes its whole
// bound (a server that takes the connection and never answers) counts, so
// no look starts more than a poll past the deadline. The polls are counted
// too, so a clock that does not move (a test's) ends the wait as well. The
// error is the last look's.
func waitAnswer(ctx context.Context, look func(context.Context) error) error {
	deadline := daemonSys.now().Add(paneServerWait)
	var err error
	for waited := time.Duration(0); ; waited += paneServerPoll {
		if err = look(ctx); err == nil || waited >= paneServerWait || !daemonSys.now().Before(deadline) {
			return err
		}
		if serr := daemonSys.Sleep(ctx, paneServerPoll); serr != nil {
			return serr
		}
	}
}

// socketTooLong is the error of a socket path a server cannot bind, else
// nil.
func socketTooLong(key, socket string) error {
	if len(socket) <= paneSocketMax {
		return nil
	}
	return fmt.Errorf("the socket %s is %d bytes, and a unix socket's path holds at most %d\nfix: set %s to a shorter path",
		socket, len(socket), paneSocketMax, key)
}

const (
	panesUsage        = "panes [up|restart] ..."
	panesUpUsage      = "panes up rex|herdr-core [--dry-run]"
	panesRestartUsage = "panes restart [rex|herdr-core] --drain [--timeout D] | --now"
)

func newPanesCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupDaemon, panesUsage, "magnum's own pane servers: Rex's and herdr-core's",
		"magnum's own pane servers, for [panes] backend (or factory) \"rex\" and \"herdr-core\": a Rex server of its own, run "+
			"by the LaunchAgent "+rexLabel+" (`rex server run` on [rex] socket and state_dir, resume rules off), and the "+
			"herdr-core core of [herdr_core] session, which runs on by itself once started. On herdr, magnum has none: herdr "+
			"is yours. With no subcommand it prints one line per server: whether it is set up, runs and answers, and its version.",
		func(pos []string) int { return runPanesStatus(c, pos) })
	var dry bool
	up := newCommand("", strings.TrimPrefix(panesUpUsage, "panes "), "bring magnum's Rex server or herdr-core core up, before any config selects it",
		"Bring one of magnum's pane servers up, whatever [panes] selects (for a trial before the switch), and print what "+
			"it writes and starts. rex: write init.lua (resume rules off) in [rex] state_dir and the LaunchAgent "+
			"~/Library/LaunchAgents/"+rexLabel+".plist, and load the job when launchd does not know it; a job that runs is "+
			"left running, also when its plist changed (`magnum panes restart rex --drain` restarts it on the new one). "+
			"herdr-core: when no core answers on [herdr_core] socket, start one with `hc server start` for [herdr_core] "+
			"session, in a clean environment (PATH, HOME, SHELL, USER, LOGNAME, LANG, TMPDIR, SSH_AUTH_SOCK, and off macOS "+
			"XDG_RUNTIME_DIR and MISE_TRUSTED_CONFIG_PATHS); the core runs on by itself, until a reboot, a logout or `hc "+
			"server stop`. Off macOS, when systemd has the session's user unit hc-session@<session>.service loaded, it "+
			"restarts that unit instead (`systemctl --user restart`, which runs the unit's `hc server start` again with the "+
			"unit's environment), or waits for it while it is starting; under systemd (MAGNUM_SUPERVISOR=systemd) a session "+
			"with no loaded unit is an error, never a core of its own. Then it waits up to "+paneServerWait.String()+" for "+
			"the server to answer. --dry-run prints what would be written and run, and changes nothing.",
		func(pos []string) int { return runPanesUp(c, dry, pos) })
	up.Flags().BoolVar(&dry, "dry-run", false, "print what would be written and run; change nothing")
	var rf restartFlags
	restart := newCommand("", strings.TrimPrefix(panesRestartUsage, "panes "), "restart magnum's Rex server or herdr-core core, after a drain of both daemons",
		"Restart magnum's pane servers: the one named, else each one [panes] backend and factory select. It is the only "+
			"way either restarts. Like `magnum daemon-restart`, it needs --drain or --now: --drain starts nothing new in "+
			"the review daemon and in the factory daemon and waits for the rounds and the work in flight in each (at most "+
			"--timeout), --now restarts at once. Then rex: reload the job ("+rexLabel+", launchctl bootout and bootstrap of "+
			"the plist written now), which ends every program in magnum's Rex panes (resume is off): each daemon resumes "+
			"its agents' conversations in their panes once it sees the restart, a factory stage whose turn it cut too (the "+
			"drain waits for no stage's turn, which can run for hours); herdr-core: `hc "+
			"server restart` of the session, whose programs keep running, and whose new core has this command's "+
			"environment, as `panes up` passes it, not the one of a user unit off macOS. It waits for the server to "+
			"answer and lifts the drains. On herdr there is nothing of magnum's to restart.",
		func(pos []string) int { return runPanesRestart(c, rf, pos) })
	addRestartFlags(restart, &rf)
	cmd.AddCommand(up, restart)
	return cmd
}

// panesBackendArg reads the one optional backend argument of a panes
// subcommand; ok false means usage.
func panesBackendArg(c *Context, name, usage string, pos []string, required bool) (string, bool) {
	switch {
	case len(pos) > 1:
		fmt.Fprintf(c.Stderr, "magnum %s: unexpected argument %q\nusage: magnum %s\n", name, pos[1], usage)
		return "", false
	case len(pos) == 0 && required:
		fmt.Fprintf(c.Stderr, "magnum %s: name the server: rex or herdr-core\nusage: magnum %s\n", name, usage)
		return "", false
	case len(pos) == 1 && !slices.Contains(paneServerBackends, pos[0]):
		fmt.Fprintf(c.Stderr, "magnum %s: %q is not one of magnum's pane servers (rex, herdr-core)\nusage: magnum %s\n", name, pos[0], usage)
		return "", false
	case len(pos) == 1:
		return pos[0], true
	}
	return "", true
}

func runPanesUp(c *Context, dry bool, pos []string) int {
	backend, ok := panesBackendArg(c, "panes up", panesUpUsage, pos, true)
	if !ok {
		return 2
	}
	if !loadDaemonGroupConfig(c, "panes up") {
		return 1
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	if err := paneServerUp(ctx, c, daemonSys.runner(dry, c.Stdout), backend, dry); err != nil {
		fmt.Fprintf(c.Stderr, "magnum panes up: %v\n", err)
		return 1
	}
	if !dry && !paneVolumesUp(ctx, c, backend) {
		return 1
	}
	return 0
}

// paneServerAtStart brings up, at a daemon's start (who: "daemon",
// "factory daemon"), magnum's own server of backend, the one the config
// runs that daemon's panes on, as `magnum panes up` does (paneServerUp: a
// server that answers is left running, herdr-core's core starts in the pane
// servers' environment), and says so on the daemon's output. After a
// reboot nothing else starts herdr-core's core; launchd loads Rex's job by
// itself, and one it knows is left as it is. A daemon's start never
// rewrites Rex's LaunchAgent: it writes one only where none is, and
// otherwise loads the job as `magnum panes up` wrote it (the one writer),
// so the server never runs on a daemon's environment. Nothing on herdr or
// in a dry run. A failure is said, and the daemon goes on: its panes then
// wait as for a server that is down.
func paneServerAtStart(ctx context.Context, c *Context, who, backend string, dry bool) {
	paneServerAtStartAs(ctx, c, who, backend, "[panes] runs magnum's panes on "+backend, dry)
}

// paneServerAtStartAs is paneServerAtStart saying why the server is wanted.
func paneServerAtStartAs(ctx context.Context, c *Context, who, backend, why string, dry bool) {
	if dry || !slices.Contains(paneServerBackends, backend) {
		return
	}
	fmt.Fprintf(c.Stdout, "magnum %s: %s: bringing its server up\n", who, why)
	if err := paneServerUpAs(ctx, c, daemonSys.runner(false, c.Stdout), backend, false, true); err != nil {
		fmt.Fprintf(c.Stderr, "magnum %s: magnum's %s server is not up (%v); its panes wait for it\n", who, backend, err)
	}
}

// recordedServerAtStart brings up, at a daemon's start, magnum's own server
// of the binding its registry records (rec) while a move from it to the
// config's destination (want) is owed and rec is on another of magnum's
// servers than paneServerAtStart brought up: after a reboot nothing else
// starts herdr-core's core, and the move waits for the old server to park
// what it holds there. Only a server the config describes ([rex] socket,
// [herdr_core] socket): magnum's own, never another; nothing on herdr, in a
// dry run, or with no move owed.
func recordedServerAtStart(ctx context.Context, c *Context, who string, rec, want terminal.Endpoint, dry bool) {
	if rec.Socket == "" || rec.SameServer(want) || !ownPaneServer(c.Config, rec) { // SameServer: no move owed, or one paneServerAtStart's server holds
		return
	}
	paneServerAtStartAs(ctx, c, who, rec.BackendName(), "its panes move from "+rec.Where()+", which the registry records", dry)
}

// watchServersAtStart brings up, at the review daemon's start, magnum's own
// server of each backend a watch routes its review panes to ([[watch]]
// panes, bridge S13: config RoutedBackends), as paneServerAtStart does for
// [panes] backend's, saying which watches want it. Nothing on herdr or in
// a dry run.
func watchServersAtStart(ctx context.Context, c *Context, dry bool) {
	cfg := c.Config
	for _, b := range cfg.RoutedBackends() {
		var owners []string
		for i := range cfg.Watches {
			if w := &cfg.Watches[i]; cfg.WatchRouted(w) && cfg.WatchPanesBackend(w) == b {
				owners = append(owners, "watch "+w.Owner)
			}
		}
		paneServerAtStartAs(ctx, c, "daemon", b, strings.Join(owners, " and ")+" runs its review panes on "+b, dry)
	}
}

// routedServersAtStart brings up, at the review daemon's start, magnum's
// own server of each routed destination of dests (app.Router's) that no
// watch selects any more but the registry still records: a watch sent
// back, whose move parks its PRs there. Only a server the config describes
// (ownPaneServer), never another; nothing on herdr or in a dry run.
func routedServersAtStart(ctx context.Context, c *Context, dests []app.Dest, dry bool) {
	selected := c.Config.RoutedBackends()
	for _, d := range dests {
		if !d.Routed() || slices.Contains(selected, d.Backend) || !ownPaneServer(c.Config, d.Binding) {
			continue
		}
		paneServerAtStartAs(ctx, c, "daemon", d.Backend, "the review panes on "+d.Binding.Where()+", which the registry records, move back", dry)
	}
}

// ownPaneServer reports whether b is on the server of magnum's own that
// the config describes for b's backend: [rex] socket, [herdr_core] socket.
func ownPaneServer(cfg *config.Config, b terminal.Endpoint) bool {
	switch b.BackendName() {
	case terminal.BackendRex:
		return b.SameServer(terminal.Endpoint{Backend: terminal.BackendRex, Socket: cfg.Rex.Socket})
	case terminal.BackendHerdrCore:
		return b.SameServer(terminal.Endpoint{Backend: terminal.BackendHerdrCore, Socket: cfg.HerdrCore.Socket})
	}
	return false
}

// paneServerUp brings backend's server up (rexUp, hcUp).
func paneServerUp(ctx context.Context, c *Context, run execx.Runner, backend string, dry bool) error {
	return paneServerUpAs(ctx, c, run, backend, dry, false)
}

// paneServerUpAs is paneServerUp; atStart: a daemon's start, which keeps
// an existing Rex LaunchAgent as it is (rexUp).
func paneServerUpAs(ctx context.Context, c *Context, run execx.Runner, backend string, dry, atStart bool) error {
	if backend == terminal.BackendRex {
		return rexUp(ctx, c, run, dry, atStart)
	}
	return hcUp(ctx, c, run, dry)
}

// rexSetup is what magnum's Rex server runs: the CLI, the plist and its
// path, and the uid of the job's domain.
type rexSetup struct {
	cli, path string
	plist     []byte
	uid       int
}

// rexSetupOf reads [rex] into a rexSetup, refusing a CLI it cannot find, a
// state it cannot name, Rex for Mac's own server's socket
// (config.CheckRexSocket) and a socket too long to bind.
func rexSetupOf(c *Context) (rexSetup, error) {
	userHome, err := daemonSys.UserHome()
	if err != nil {
		return rexSetup{}, fmt.Errorf("find your home directory: %w\nfix: set HOME", err)
	}
	if c.Config.Rex.StateDir == "" || c.Config.Rex.Socket == "" {
		return rexSetup{}, errors.New("[rex] names no state_dir or socket, and no state directory gives their defaults\nfix: set [rex] state_dir")
	}
	if err := config.CheckRexSocket(c.Config.Rex.Socket, userHome); err != nil {
		return rexSetup{}, err
	}
	if err := socketTooLong("[rex] socket", c.Config.Rex.Socket); err != nil {
		return rexSetup{}, err
	}
	cli, err := rexterm.FindCLI(c.Config.Rex.Binary, userHome)
	if err != nil {
		return rexSetup{}, fmt.Errorf("%w\nfix: install Rex for Mac, put rex on PATH, or set [rex] binary", err)
	}
	return rexSetup{cli: cli, path: launchd.AgentPath(userHome, rexLabel),
		plist: launchd.Plist(rexPlistOptions(c.Config, c.Layout, userHome, cli)), uid: daemonSys.UID()}, nil
}

// writeRexInit writes init.lua (rexterm.InitLua) into the server's state
// (0700) when it differs, and says whether it wrote it.
func writeRexInit(cfg *config.Config) (bool, error) {
	p := rexInitPath(cfg)
	if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, []byte(rexterm.InitLua)) {
		return false, nil
	}
	if err := os.MkdirAll(cfg.Rex.StateDir, 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", cfg.Rex.StateDir, err)
	}
	if err := fsx.WriteFileAtomic(p, []byte(rexterm.InitLua), 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", p, err)
	}
	return true, nil
}

// rexUp writes init.lua and the LaunchAgent and loads the job unless
// launchd knows it (launchd.Ensure: a job that runs is never restarted
// here), then waits for the server to answer. keep (a daemon's start)
// writes the LaunchAgent only where none is: one there, which `magnum panes
// up` wrote from your terminal's environment, is loaded as it is, never
// rewritten from the daemon's.
func rexUp(ctx context.Context, c *Context, run execx.Runner, dry, keep bool) error {
	s, err := rexSetupOf(c)
	if err != nil {
		return err
	}
	if keep {
		if cur, err := os.ReadFile(s.path); err == nil {
			s.plist = cur
		}
	}
	out := c.Stdout
	if dry {
		fmt.Fprintf(out, "dry-run: would write %s (mode 0644):\n\n%s\n", rexInitPath(c.Config), rexterm.InitLua)
		fmt.Fprintf(out, "dry-run: would write %s:\n\n%s\n", s.path, s.plist)
		fmt.Fprintf(out, "dry-run: would load gui/%d/%s unless launchd knows it (launchctl enable, then bootstrap gui/%d %s); "+
			"a job that runs is left running\n", s.uid, rexLabel, s.uid, s.path)
		return nil
	}
	wroteInit, err := writeRexInit(c.Config)
	if err != nil {
		return err
	}
	if wroteInit {
		fmt.Fprintf(out, "rex: wrote %s (resume rules off)\n", inspTilde(rexInitPath(c.Config)))
	}
	if err := os.MkdirAll(c.Layout.Logs(), 0o700); err != nil { // as paths.EnsureDirs makes it
		return fmt.Errorf("create %s: %w", c.Layout.Logs(), err)
	}
	did, err := launchd.Ensure(ctx, run, s.uid, s.path, s.plist)
	if err != nil {
		return fmt.Errorf("%w\nfix: check `launchctl print gui/%d/%s` and %s", err, s.uid, rexLabel, rexLaunchdLog(c.Layout))
	}
	if did.Wrote {
		fmt.Fprintf(out, "rex: wrote %s\n", inspTilde(s.path))
	}
	switch {
	case did.Loaded:
		fmt.Fprintf(out, "rex: launchd loaded %s, running %s\n", rexLabel, strings.Join(append([]string{s.cli}, rexterm.ServerArgs(c.Config.Rex.Socket, c.Config.Rex.StateDir, rexInitPath(c.Config), c.Config.Rex.MaxWindows)...), " "))
	case did.Stale || wroteInit:
		fmt.Fprintf(out, "rex: %s runs, on what it was started with: `magnum panes restart rex --drain` restarts it on what was written now "+
			"(it ends every program in magnum's Rex panes)\n", rexLabel)
	default:
		fmt.Fprintf(out, "rex: %s was loaded already; left running\n", rexLabel)
	}
	return rexAwait(ctx, c, run, s.cli)
}

// rexAwait waits for magnum's Rex server to answer and prints its version.
func rexAwait(ctx context.Context, c *Context, run execx.Runner, cli string) error {
	var v rexterm.Version
	err := waitAnswer(ctx, func(ctx context.Context) error {
		var err error
		v, err = rexServerVersion(ctx, run, cli, c.Config.Rex.Socket)
		return err
	})
	if err != nil {
		return fmt.Errorf("magnum's Rex server did not answer within %s: %w\nfix: check %s and `launchctl print gui/%d/%s`",
			paneServerWait, err, rexLaunchdLog(c.Layout), daemonSys.UID(), rexLabel)
	}
	fmt.Fprintf(c.Stdout, "rex: magnum's server answers on %s: rex %s, API revision %d\n", inspTilde(c.Config.Rex.Socket), v.Version, v.API)
	return nil
}

// hcSetupOf reads [herdr_core] for a start or a restart: the hc CLI and the
// user's home, refusing the operator's own session, another core session's
// socket (yours above all) and a socket too long to bind.
func hcSetupOf(c *Context) (hc, userHome string, err error) {
	if err := hcSessionOwn(c.Config.HerdrCore); err != nil {
		return "", "", err
	}
	if err := socketTooLong("[herdr_core] socket", c.Config.HerdrCore.Socket); err != nil {
		return "", "", err
	}
	if hc, err = hcBinary(c.Config); err != nil {
		return "", "", fmt.Errorf("%w\nfix: install herdr-core's hc, or set [herdr_core] binary", err)
	}
	if userHome, err = daemonSys.UserHome(); err != nil {
		return "", "", fmt.Errorf("find your home directory: %w\nfix: set HOME", err)
	}
	return hc, userHome, nil
}

// hcSessionOwn refuses a [herdr_core] whose session or socket is not
// magnum's own, as validation does (config.CheckHerdrCoreSession and
// CheckHerdrCoreSocket), for a config that came by another way: the Herdr
// app's own session, or another core session's socket.
func hcSessionOwn(h config.HerdrCore) error {
	if err := config.CheckHerdrCoreSession(h.Session); err != nil {
		return err
	}
	return config.CheckHerdrCoreSocket(h.Session, h.Socket)
}

// hcUp starts the core of [herdr_core] session unless one answers on its
// socket, then waits for it to answer there. Off macOS a loaded user unit
// of the session starts it instead (hcUpOffMac).
func hcUp(ctx context.Context, c *Context, run execx.Runner, dry bool) error {
	if !execx.OnMac() {
		return hcUpOffMac(ctx, c, run, dry)
	}
	hc, userHome, err := hcSetupOf(c)
	if err != nil {
		return err
	}
	if hcAnswers(ctx, c) {
		return nil
	}
	return hcStart(ctx, c, run, hc, userHome, dry)
}

// hcStart runs `hc server start` of [herdr_core] session (hcServerCmd) and
// waits for the core to answer; a dry run prints it.
func hcStart(ctx context.Context, c *Context, run execx.Runner, hc, userHome string, dry bool) error {
	cmd := hcServerCmd(hc, c.Config.HerdrCore.Session, userHome, "start")
	if dry {
		fmt.Fprintf(c.Stdout, "dry-run: would run %s %s\n", cmd.Name, strings.Join(cmd.Args, " "))
		return nil
	}
	return hcRun(ctx, c, run, cmd, "started")
}

// hcUpOffMac is hcUp off macOS. A core that answers is left running before
// systemd is asked anything, so a show that fails (its timeout on a loaded
// machine, a bus error) never reports a core that works as down. Then,
// under the bring-up's lock (hcUpLock: two daemons that start at once
// with the core down take turns, and the second finds the first's core),
// the session's loaded user unit starts the core (hcUserUnit, hcUnitUp),
// or with none hc does, as on macOS.
func hcUpOffMac(ctx context.Context, c *Context, run execx.Runner, dry bool) error {
	h := c.Config.HerdrCore
	if err := hcSessionOwn(h); err != nil {
		return err
	}
	if err := socketTooLong("[herdr_core] socket", h.Socket); err != nil {
		return err
	}
	if hcAnswers(ctx, c) {
		return nil
	}
	if !dry {
		unlock, waited, err := hcUpLock(ctx, c)
		if err != nil {
			return err
		}
		defer unlock()
		if waited && hcAnswers(ctx, c) {
			return nil
		}
	}
	unit, err := hcUserUnit(ctx, c, run)
	if err != nil {
		return err
	}
	if unit.Load == "loaded" {
		return hcUnitUp(ctx, c, run, unit, dry)
	}
	hc, userHome, err := hcSetupOf(c)
	if err != nil {
		return err
	}
	return hcStart(ctx, c, run, hc, userHome, dry)
}

// The bounds of a bring-up of herdr-core's core off macOS. hcHelloTimeout
// bounds one hello to the core (hcHello), hcShowTimeout the unit's show,
// and hcStartTimeout a command that starts the core: `hc server start` or
// `restart`, or the unit's restart. hcUpHoldMax is the most a bring-up
// holds its lock (hcUpLock): a look at the core after a wait for the lock,
// the show, the start, and the wait for the core (paneServerWait by the
// clock, whose last look starts at most a poll past its deadline:
// waitAnswer). hcUpWait bounds another process's wait for the lock: longer
// than any bring-up holds it, with a margin for a loaded machine, so a
// waiter gives up only on a bring-up that hangs.
const (
	hcHelloTimeout = 10 * time.Second
	hcShowTimeout  = 10 * time.Second
	hcStartTimeout = 60 * time.Second
	hcUpHoldMax    = hcHelloTimeout + hcShowTimeout + hcStartTimeout + paneServerWait + paneServerPoll + hcHelloTimeout
	hcUpWait       = 3 * time.Minute
)

// hcUpLock takes the bring-up's lock (Layout.HerdrCoreUpLock), waiting
// while another magnum process holds it, for at most hcUpWait (its polls
// counted: a loaded machine's slow sleeps only make the wait longer);
// waited says whether it waited, so the caller asks the core again, which
// that process may have brought up.
func hcUpLock(ctx context.Context, c *Context) (unlock func(), waited bool, err error) {
	path := c.Layout.HerdrCoreUpLock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	for wait := time.Duration(0); ; wait += paneServerPoll {
		unlock, held, err := engine.AcquireLock(path)
		switch {
		case err != nil:
			return nil, wait > 0, fmt.Errorf("lock %s: %w", inspTilde(path), err)
		case !held:
			return unlock, wait > 0, nil
		case wait == 0:
			fmt.Fprintf(c.Stdout, "herdr-core: another magnum process brings the core up (it holds %s); waiting for it\n", inspTilde(path))
		case wait >= hcUpWait:
			return nil, true, fmt.Errorf("not started: another magnum process's bring-up of the core still runs after %s (it holds %s), "+
				"and one takes %s at most, so it hangs\nfix: `lsof %s` names that process; once it ends, run `magnum panes up herdr-core`",
				hcUpWait, inspTilde(path), hcUpHoldMax, path)
		}
		if err := daemonSys.Sleep(ctx, paneServerPoll); err != nil {
			return nil, true, err
		}
	}
}

// hcAnswers says whether the core of [herdr_core] session answers on its
// socket already, and says so.
func hcAnswers(ctx context.Context, c *Context) bool {
	h := c.Config.HerdrCore
	hello, err := hcHello(ctx, h.Socket)
	if err != nil {
		return false
	}
	fmt.Fprintf(c.Stdout, "herdr-core: the core of session %s answers on %s already (hc %s, core %s); left running\n",
		h.Session, inspTilde(h.Socket), hello.Version, hello.CoreID)
	return true
}

// hcUnderSystemd says whether systemd supervises magnum here
// (MAGNUM_SUPERVISOR=systemd, which the daemons' units set): a core then
// starts only as its session's user unit (hcUnit), never as a child of
// magnum, whose unit's cgroup would hold the core and every agent in it.
func hcUnderSystemd() bool { return daemonSys.Getenv(systemd.SupervisorEnv) == systemd.Name }

// hcUnit is the systemd user unit of herdr-core session: hc-session@<session>.service.
func hcUnit(session string) string { return "hc-session@" + session + ".service" }

// hcUnitState is the user unit of a core session and what systemd says of
// it: its LoadState and ActiveState ("" when systemd was not asked or did
// not answer), whether it has an ExecStop and an ExecStopPost (systemctl
// prints none for an empty one), the units that are PartOf it (ConsistsOf)
// and that BindsTo it (BoundBy), as printed, its TasksCurrent as printed: a
// count, "[not set]" with no cgroup (or no task accounting), "" when not
// printed, its ControlGroup, and the populated flag of that cgroup's
// cgroup.events ("" unread: hcCgroupPopulated).
type hcUnitState struct {
	Name, Load, Active     string
	ExecStop, ExecStopPost bool
	ConsistsOf, BoundBy    string
	Tasks                  string
	Cgroup, Populated      string
}

// hcUnitProperties are the properties of the unit hcUserUnit reads, in one
// show.
const hcUnitProperties = "LoadState,ActiveState,ExecStop,ExecStopPost,ConsistsOf,BoundBy,TasksCurrent,ControlGroup"

// hcCgroupDir is where the cgroup v2 tree is mounted, which
// hcCgroupPopulated reads; tests give it a folder of their own.
var hcCgroupDir = "/sys/fs/cgroup"

// hcUserUnit reads the user unit of [herdr_core] session off macOS
// (`systemctl --user show`). A loaded unit starts the core (hcUnitUp)
// whoever brings it up, a daemon under systemd or an operator's ssh shell,
// so the core always gets the unit's environment (MISE_TRUSTED_CONFIG_PATHS
// among it). No loaded unit, or no user manager to ask, leaves the start
// to hc (hcServerCmd), except under systemd (hcUnderSystemd), where it is
// an error. macOS has no systemd: nothing is asked there.
func hcUserUnit(ctx context.Context, c *Context, run execx.Runner) (hcUnitState, error) {
	if execx.OnMac() {
		return hcUnitState{}, nil
	}
	h := c.Config.HerdrCore
	if err := hcSessionOwn(h); err != nil {
		return hcUnitState{}, err
	}
	u := hcUnitState{Name: hcUnit(h.Session)}
	cmd := hcSystemctl(hcShowTimeout, false, "show", "--property="+hcUnitProperties, u.Name)
	res, err := run.Run(ctx, cmd)
	if err == nil {
		u.read(res.Stdout)
		u.Populated = hcCgroupPopulated(u)
	}
	if u.Load == "loaded" || !hcUnderSystemd() {
		return u, nil
	}
	why := "LoadState " + cmp.Or(u.Load, "unknown")
	if err != nil {
		why = err.Error()
	}
	return u, fmt.Errorf("the user unit %s is not loaded (%s), and under systemd magnum starts no core of its own\n"+
		"fix: install hc-session@.service for this user (`systemctl --user cat %s` shows it)", u.Name, why, u.Name)
}

// read takes the properties hcUserUnit asks for from show's output.
func (u *hcUnitState) read(out []byte) {
	for line := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "LoadState":
			u.Load = v
		case "ActiveState":
			u.Active = v
		case "ExecStop":
			u.ExecStop = u.ExecStop || v != ""
		case "ExecStopPost":
			u.ExecStopPost = u.ExecStopPost || v != ""
		case "ConsistsOf":
			u.ConsistsOf = v
		case "BoundBy":
			u.BoundBy = v
		case "TasksCurrent":
			u.Tasks = v
		case "ControlGroup":
			u.Cgroup = v
		}
	}
}

// hcCgroupPopulated is the populated flag of the cgroup.events of u's
// cgroup ("1": a process runs in it or below it), read only where systemd
// gives no count of its processes (TasksCurrent [not set]: no cgroup, or no
// task accounting) and names its cgroup; "" when it is not read or does not
// read (no such file: no cgroup left, or cgroup v1). The read goes through
// an os.Root of hcCgroupDir, so no ControlGroup leads out of it.
func hcCgroupPopulated(u hcUnitState) string {
	if u.Tasks != "[not set]" || u.Cgroup == "" {
		return ""
	}
	root, err := os.OpenRoot(hcCgroupDir)
	if err != nil {
		return ""
	}
	defer root.Close()
	rel := strings.TrimPrefix(path.Clean("/"+u.Cgroup), "/")
	b, err := root.ReadFile(filepath.Join(filepath.FromSlash(rel), "cgroup.events"))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(b)) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok && k == "populated" {
			return v
		}
	}
	return ""
}

// restartRisk says how a restart of the loaded unit u could end a core
// that runs, and the cure; "" when it cannot. The restart is harmless only
// while nothing it runs, reaches or kills can hold the core: no ExecStop or
// ExecStopPost (a restart runs both, and either could stop the core), no
// unit that is PartOf it or BindsTo it (a restart stops or restarts them
// too, so hc's serve and holder units must be neither), and no process in
// its cgroup (a restart kills them): today hc runs the core and its holder
// in units of their own, so the oneshot's cgroup is empty once its `hc
// server start` ended, but a unit that kept the core would still read
// "active (exited)". A unit whose count systemd did not print counts as
// one that may hold the core.
func (u hcUnitState) restartRisk() (why, fix string) {
	cure := fmt.Sprintf("`systemctl --user status %s` shows what runs in it; once no core runs, `systemctl --user restart %s` starts one",
		u.Name, u.Name)
	linked := fmt.Sprintf("`systemctl --user list-dependencies --reverse %s` names them; no unit that runs the core or its holder may "+
		"be PartOf or BindsTo %s: drop that from its unit file, then run `magnum panes up herdr-core` again", u.Name, u.Name)
	switch {
	case u.ExecStop:
		return "has an ExecStop, which a restart runs", cure
	case u.ExecStopPost:
		return "has an ExecStopPost, which a restart runs", cure
	case u.ConsistsOf != "":
		return "has units that are PartOf it (ConsistsOf=" + u.ConsistsOf + "), which a restart stops or restarts too", linked
	case u.BoundBy != "":
		return "has units bound to it (BoundBy=" + u.BoundBy + "), which a restart stops or restarts too", linked
	}
	if why := u.taskRisk(); why != "" {
		return why, cure
	}
	return "", ""
}

// taskRisk says how the processes in u's cgroup make its restart unsafe,
// "" when none runs there: TasksCurrent 0, or [not set] (no cgroup, or no
// task accounting) with a cgroup.events that does not say populated 1.
func (u hcUnitState) taskRisk() string {
	switch {
	case u.Tasks == "0":
		return ""
	case u.Tasks == "[not set]" && u.Populated == "1":
		return "holds processes in its cgroup (populated 1 in its cgroup.events; TasksCurrent [not set]), which a restart ends"
	case u.Tasks == "[not set]":
		return ""
	case u.Tasks == "":
		return "has no count of the processes in its cgroup (TasksCurrent)"
	}
	if _, err := strconv.ParseUint(u.Tasks, 10, 64); err != nil {
		return fmt.Sprintf("has a count of the processes in its cgroup magnum cannot read (TasksCurrent=%s)", u.Tasks)
	}
	return "holds " + u.Tasks + " processes in its cgroup (TasksCurrent), which a restart ends"
}

// hcSystemctl is `systemctl --user args...` with the user's runtime
// directory as XDG_RUNTIME_DIR (daemonSys.runtimeDir), where systemctl
// reaches the user's manager also for a caller without the variable.
func hcSystemctl(timeout time.Duration, mutates bool, args ...string) execx.Cmd {
	cmd := execx.Cmd{Name: "systemctl", Args: append([]string{"--user"}, args...), Timeout: timeout, Mutates: mutates,
		Label: "systemctl --user " + strings.Join(args, " ")}
	if d := daemonSys.runtimeDir(daemonSys.Getenv); d != "" {
		cmd.Env = map[string]string{"XDG_RUNTIME_DIR": d}
	}
	return cmd
}

// hcUnitUp starts the core of [herdr_core] session through its loaded user
// unit u (the caller found none answering), then waits for it to answer.
// The unit is a oneshot that stays "active (exited)" after the core it
// started dies, so a start would do nothing: `systemctl --user restart`
// runs its `hc server start` again, with the unit's environment, not
// magnum's, but only where no core can run in it (restartRisk: no stop,
// and the core and its holder in units of their own). A unit still
// activating (at boot) is only waited for: a restart would kill its start.
// It needs no hc binary of magnum's: the unit names its own.
func hcUnitUp(ctx context.Context, c *Context, run execx.Runner, u hcUnitState, dry bool) error {
	if u.Active == "activating" {
		fmt.Fprintf(c.Stdout, "herdr-core: the user unit %s is starting the core already (systemd); waiting for it\n", u.Name)
		if dry {
			return nil
		}
		return hcUnitAwait(ctx, c, u.Name, true)
	}
	if why, fix := u.restartRisk(); why != "" {
		return fmt.Errorf("not restarted: the user unit %s %s: it could end a core that runs there and every agent in it\nfix: %s",
			u.Name, why, fix)
	}
	cmd := hcSystemctl(hcStartTimeout, true, "restart", u.Name)
	if dry {
		fmt.Fprintf(c.Stdout, "dry-run: would run %s %s\n", cmd.Name, strings.Join(cmd.Args, " "))
		return nil
	}
	if _, err := run.Run(ctx, cmd); err != nil {
		return fmt.Errorf("not started: %s: %w\nfix: `journalctl --user -u %s` says why", cmd.Label, err, u.Name)
	}
	fmt.Fprintf(c.Stdout, "herdr-core: restarted the user unit %s (systemd)\n", u.Name)
	return hcUnitAwait(ctx, c, u.Name, false)
}

// hcRun runs `hc server start` or `restart` (cmd) and waits for the core to
// answer on [herdr_core] socket.
func hcRun(ctx context.Context, c *Context, run execx.Runner, cmd execx.Cmd, did string) error {
	h := c.Config.HerdrCore
	res, err := run.Run(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd.Label, err)
	}
	st, err := hcterm.ParseServerStatus(res.Stdout)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd.Label, err)
	}
	fmt.Fprintf(c.Stdout, "herdr-core: %s the core of session %s (pid %d, hc %s)\n", did, h.Session, st.PID, st.Version)
	if err := hcAwait(ctx, c); err != nil {
		return fmt.Errorf("no core answers on %s ([herdr_core] socket) within %s: %w\nfix: %s", inspTilde(h.Socket), paneServerWait,
			err, hcSocketHint(h))
	}
	return nil
}

// hcUnitAwait waits for the core that the user unit unit starts (starting:
// one it was starting already) to answer on [herdr_core] socket. A core
// that does not answer is "not started", with the unit's status and journal
// as the places to look, and for a start that still runs the restart that
// ends one that hangs: a oneshot has no start timeout. A start that went
// well (the journal then says so) points at the socket too, when it is not
// where hc keeps the session's.
func hcUnitAwait(ctx context.Context, c *Context, unit string, starting bool) error {
	h := c.Config.HerdrCore
	err := hcAwait(ctx, c)
	if err == nil {
		return nil
	}
	fix := fmt.Sprintf("`systemctl --user status %s` and `journalctl --user -u %s` say why", unit, unit)
	if starting {
		return fmt.Errorf("not started: the user unit %s is still starting the core of session %s after %s, and none answers on %s: %w\n"+
			"fix: %s; a start that hangs (a oneshot has no start timeout) ends with `systemctl --user restart %s`",
			unit, h.Session, paneServerWait, inspTilde(h.Socket), err, fix, unit)
	}
	if h.Socket != config.HerdrCoreSocket(h.Session) {
		fix += "; " + hcSocketHint(h)
	}
	return fmt.Errorf("not started: the user unit %s ran, but no core of session %s answers on %s within %s: %w\nfix: %s",
		unit, h.Session, inspTilde(h.Socket), paneServerWait, err, fix)
}

// hcSocketHint is the fix of a core that started but answers on no
// [herdr_core] socket: hc keeps the session's socket at its own path.
func hcSocketHint(h config.HerdrCore) string {
	return fmt.Sprintf("hc keeps session %s's socket at %s; set [herdr_core] socket to it, or leave it empty", h.Session,
		inspTilde(config.HerdrCoreSocket(h.Session)))
}

// hcAwait waits for the core of [herdr_core] session to answer on its
// socket and says so; the error is the last hello's.
func hcAwait(ctx context.Context, c *Context) error {
	h := c.Config.HerdrCore
	var hello hcterm.Hello
	err := waitAnswer(ctx, func(ctx context.Context) error {
		var err error
		hello, err = hcHello(ctx, h.Socket)
		return err
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "herdr-core: the core answers on %s (core %s)\n", inspTilde(h.Socket), hello.CoreID)
	return nil
}

func runPanesRestart(c *Context, f restartFlags, pos []string) int {
	named, ok := panesBackendArg(c, "panes restart", panesRestartUsage, pos, false)
	if !ok || !f.check(c, "panes restart", panesRestartUsage) {
		return 2
	}
	if !f.drain && !f.now {
		fmt.Fprintf(c.Stderr, "magnum panes restart: pass --drain (wait for the rounds and the factory's work in flight) or --now "+
			"(restart at once: what runs in the panes is cut)\nusage: magnum %s\n", panesRestartUsage)
		return 2
	}
	if !loadDaemonGroupConfig(c, "panes restart") {
		return 1
	}
	backends := selectedPaneServers(c.Config)
	if named != "" {
		backends = []string{named}
	}
	if len(backends) == 0 {
		fmt.Fprintf(c.Stdout, "magnum panes restart: nothing of magnum's to restart: its panes run in herdr ([panes] backend %q), "+
			"which is yours\n", c.Config.PanesBackend())
		return 0
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	run := daemonSys.runner(false, c.Stdout)
	// Each server must be there to restart, before anything is drained.
	for _, b := range backends {
		if err := paneServerReady(ctx, c, b); err != nil {
			fmt.Fprintf(c.Stderr, "magnum panes restart: %v\n", err)
			return 1
		}
	}
	endReview, ok := c.holdRounds(ctx, run, "panes restart", f)
	if !ok {
		return 1
	}
	defer endReview()
	liftFactory, ok := guardFactoryRestart(ctx, c, run, factoryHold{cmd: "panes restart"}, f)
	if !ok {
		return 1
	}
	defer liftFactory()
	// From here on a restart stops a server: an interrupt between its stop
	// and its start would leave none, so each runs to its end, bounded.
	step, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartStepBudget)
	defer cancel()
	for _, b := range backends {
		var err error
		if b == terminal.BackendRex {
			err = rexRestart(step, c, run)
		} else {
			err = hcRestart(step, c, run)
		}
		if err != nil {
			fmt.Fprintf(c.Stderr, "magnum panes restart: %v\n", err)
			return 1
		}
	}
	return 0
}

// paneServerReady refuses a restart of a server magnum has not brought up:
// a Rex job with no plist, or no core answering for herdr-core.
func paneServerReady(ctx context.Context, c *Context, backend string) error {
	if backend == terminal.BackendRex {
		s, err := rexSetupOf(c)
		if err != nil {
			return err
		}
		if !fsx.Exists(s.path) {
			return fmt.Errorf("magnum's Rex server is not set up (no %s)\nfix: `magnum panes up rex` brings it up", inspTilde(s.path))
		}
		return nil
	}
	if _, _, err := hcSetupOf(c); err != nil {
		return err
	}
	if _, err := hcHello(ctx, c.Config.HerdrCore.Socket); err != nil {
		return fmt.Errorf("no core of session %s answers on %s: %w\nfix: `magnum panes up herdr-core` starts it",
			c.Config.HerdrCore.Session, inspTilde(c.Config.HerdrCore.Socket), err)
	}
	return nil
}

// rexRestart writes init.lua and the plist anew and reloads the job
// (launchctl bootout, then bootstrap), which stops the server and every
// program in its panes and starts it again, then waits for it to answer.
func rexRestart(ctx context.Context, c *Context, run execx.Runner) error {
	s, err := rexSetupOf(c)
	if err != nil {
		return err
	}
	if _, err := writeRexInit(c.Config); err != nil {
		return err
	}
	if err := launchd.Install(ctx, run, s.uid, s.path, s.plist); err != nil {
		return fmt.Errorf("%w\nfix: check `launchctl print gui/%d/%s` and %s, then `magnum panes up rex`", err, s.uid, rexLabel,
			rexLaunchdLog(c.Layout))
	}
	fmt.Fprintf(c.Stdout, "rex: restarted %s (every program in magnum's Rex panes ended with it)\n"+
		"rex: each daemon resumes its agents' conversations in their panes once it sees the restart, a factory stage cut "+
		"mid-turn included: the drain waits for no stage's turn, which can run for hours\n", rexLabel)
	return rexAwait(ctx, c, run, s.cli)
}

// hcRestart is `hc server restart` of [herdr_core] session: a new core, its
// programs kept running, on the environment of this command (hcServerCmd).
// Off macOS one line says so: a core the session's user unit started had
// the unit's environment, and this one does not.
func hcRestart(ctx context.Context, c *Context, run execx.Runner) error {
	hc, userHome, err := hcSetupOf(c)
	if err != nil {
		return err
	}
	session := c.Config.HerdrCore.Session
	if !execx.OnMac() {
		fmt.Fprintf(c.Stdout, "herdr-core: a core restarted this way has the environment of this command, not the one of the user unit %s\n",
			hcUnit(session))
	}
	return hcRun(ctx, c, run, hcServerCmd(hc, session, userHome, "restart"), "restarted")
}
