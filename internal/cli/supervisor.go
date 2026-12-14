package cli

// What runs the daemons and starts them again: launchd on macOS (the
// LaunchAgents of install.go and factory.go), systemd off it. Under systemd
// the server's infrastructure writes two system units (systemd_unit of
// [daemon] and [factory]; User= the runtime account, Restart=always,
// KillMode=process, OOMPolicy=continue), magnum never writes, enables,
// starts or stops one, and the account restarts a daemon with a SIGTERM to
// the unit's main process, which needs no privilege: Restart=always starts
// it again within RestartSec. What only the admin may do (stop, start,
// remove) magnum names as one verb of the admin's helper
// (systemd.AdminLine), never as a command line to paste into an admin
// shell.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/systemd"
)

const (
	// unitRestartDelay is the units' RestartSec: systemd starts a unit
	// whose main process exited this long after the exit.
	unitRestartDelay = 10 * time.Second
	// unitStartWait bounds the wait for a unit's new main process after a
	// SIGTERM to the old one: the old daemon's shutdown (daemonStopTimeout),
	// RestartSec, and a little more.
	unitStartWait = daemonStopTimeout + unitRestartDelay + 5*time.Second
)

// errUnitNotStarted is waitUnitStarted's answer when no new main process
// ran within unitStartWait.
var errUnitNotStarted = errors.New("no new daemon was running")

// goos is the system the commands act for (execx.HostOS: this machine's,
// macOS in a test binary, whose tests of Linux's ways set it with
// execx.SetHostOS), which picks what runs the daemons (launchd on darwin,
// systemd off it) and where the boot is read.
func (s daemonGroupSys) goos() string { return execx.HostOS() }

// underSystemd reports whether systemd runs the daemons: the system is not
// macOS. On macOS launchd runs them whatever the environment holds, so a
// shell that exported MAGNUM_SUPERVISOR changes nothing there.
func (s daemonGroupSys) underSystemd() bool {
	return s.goos() != "darwin"
}

// supervisedBy reports whether this process is a daemon its supervisor
// starts again when it exits, from its environment (getenv): launchd sets
// XPC_SERVICE_NAME to the job's label, and a systemd unit's environment
// holds MAGNUM_SUPERVISOR=systemd beside systemd's INVOCATION_ID
// (systemd.Supervised, off macOS only; Restart=always starts the daemon
// again after any exit). The restart for a new build, a saved config's and
// a landed skill's restart, and a move of the panes need it.
func supervisedBy(getenv func(string) string, label string) bool {
	return getenv("XPC_SERVICE_NAME") == label || daemonSys.underSystemd() && systemd.Supervised(getenv)
}

// daemonSupervised reports whether the review daemon at pid is the one its
// supervisor starts again: launchd's job runs pid, or off macOS its
// systemd unit's main process is pid. A supervisor that cannot be asked
// supervises nothing.
func daemonSupervised(ctx context.Context, run execx.Runner, cfg *config.Config, pid int) bool {
	if daemonSys.underSystemd() {
		u, err := showUnit(ctx, run, reviewUnitName(cfg))
		return err == nil && u.MainPID > 0 && u.MainPID == pid
	}
	info, err := launchd.Status(ctx, run, os.Getuid(), launchd.DefaultLabel)
	return err == nil && info.PID > 0 && info.PID == pid
}

// notSupervisedText says that the running daemon cannot restart by itself
// on a saved config, and what restarts it.
func notSupervisedText() string {
	if daemonSys.underSystemd() {
		return "the daemon is not its systemd unit's main process, so it cannot restart by itself: run `magnum daemon-restart --when-idle`"
	}
	return "the daemon is not launchd's job, so it cannot restart by itself: run `magnum daemon-restart --when-idle`"
}

// reviewUnitName is the review daemon's unit ([daemon] systemd_unit; its
// default without a config); factoryUnitName the factory daemon's.
func reviewUnitName(cfg *config.Config) string {
	if cfg == nil || cfg.Daemon.SystemdUnit == "" {
		return systemd.DefaultReviewUnit
	}
	return cfg.Daemon.SystemdUnit
}

func factoryUnitName(cfg *config.Config) string {
	if cfg == nil || cfg.Factory.SystemdUnit == "" {
		return systemd.DefaultFactoryUnit
	}
	return cfg.Factory.SystemdUnit
}

// showUnit reads unit's state (systemd.StateProps) through run.
func showUnit(ctx context.Context, run execx.Runner, unit string) (systemd.Unit, error) {
	return systemd.Show(ctx, run, unit, systemd.StateProps...)
}

// unitDaemon is a daemon a systemd unit runs, as the commands that restart
// it see it: its word in the admin helper's verbs ("review", "factory"),
// what the messages call it, its unit, its pidfile's live pid, whether ps
// shows it, its pidfile and its log.
type unitDaemon struct {
	name, what, unit string
	pid              func(paths.Layout) (int, error)
	looks            func(comm, args string) bool
	pidPath, log     string
}

// reviewUnitDaemon is the review daemon under systemd.
func reviewUnitDaemon(c *Context) unitDaemon {
	return unitDaemon{name: daemonReview, what: "daemon", unit: reviewUnitName(loadedConfig(c)), pid: daemonSys.DaemonPID,
		looks: engine.LooksLikeDaemon, pidPath: c.Layout.Pid(), log: c.Layout.DaemonLog()}
}

// factoryUnitDaemon is the factory daemon under systemd.
func factoryUnitDaemon(c *Context) unitDaemon {
	return unitDaemon{name: daemonFactory, what: "factory daemon", unit: factoryUnitName(loadedConfig(c)), pid: daemonSys.factoryPID,
		looks: factory.LooksLikeFactoryDaemon, pidPath: c.Layout.FactoryPid(), log: c.Layout.FactoryLog()}
}

// journal names the unit's capture of its stdout and stderr, which the
// runtime account reads from its own journal.
func (d unitDaemon) journal() string { return "`journalctl _SYSTEMD_UNIT=" + d.unit + "`" }

// adminOnly is the refusal of what only the server's admin may do to d's
// unit: why, then the one verb of the admin's helper, and nothing to paste
// beyond it.
func (d unitDaemon) adminOnly(why, verb string) string {
	return fmt.Sprintf("%s\nfix: only the server's admin can: %s as the admin (never paste a command from magnum's output into an admin shell)",
		why, systemd.AdminLine(verb, d.name))
}

// unitRestart is what restartUnit did: the unit as it ran before (old)
// and with its new main process (now).
type unitRestart struct{ old, now systemd.Unit }

// restartUnit restarts d, whose unit the caller read as u, and returns the
// command's exit status (the error printed). It reads the unit again right
// before it acts, since a drain can wait for hours while the unit restarts
// or the admin stops it, and acts on that read alone (u only tells what
// changed since): a unit stopped, failed or no longer loaded is refused
// (only the admin starts a stopped one, and the infrastructure installs a
// unit); a daemon run by hand that holds the lock is stopped first (the
// unit's copy would exit at once as "already running"); the unit's main
// process gets SIGTERM once ps shows it is d, and the wait for the new main
// process Restart=always starts ends it. built is the binary's
// modification time the caller checked before it read u (zero: none): a
// unit that started another main process since u while the binary kept
// that time already runs that build, so nothing more is restarted
// (install --drain, whose daemon may exit for the new build during the
// drain), unless a daemon run by hand holds the lock: the unit's new main
// process is then a copy about to exit "already running". ctx should
// outlive an interrupt (daemon-restart's step): once the SIGTERM is sent,
// systemd starts the daemon again whatever the command does.
func restartUnit(ctx context.Context, c *Context, run execx.Runner, cmd string, d unitDaemon, u systemd.Unit, built time.Time) (unitRestart, int) {
	cur, ok := unitNow(ctx, c, run, cmd, d)
	r := unitRestart{old: cur}
	if !ok {
		return r, 1
	}
	hand, handErr := d.pid(c.Layout)
	if cur.MainPID != u.MainPID {
		if handErr == nil && (hand == 0 || hand == cur.MainPID) && runsBuild(c, cur, built) {
			fmt.Fprintf(c.Stdout, "systemd restarted %s during the wait (%s, now pid %d) after the binary on disk was built: "+
				"it runs that build, so nothing is restarted again\n", d.unit, mainText(u.MainPID), cur.MainPID)
			r.now = cur
			return r, 0
		}
		fmt.Fprintf(c.Stdout, "systemd's unit %s runs %s now (%s before the wait)\n", d.unit, mainText(cur.MainPID), mainText(u.MainPID))
	}
	fmt.Fprintln(c.Stdout, "restarting: the restart finishes even after ctrl+c, so the daemon is not left down")
	if handErr != nil {
		fmt.Fprintf(c.Stderr, "magnum %s: warning: %v\n", cmd, handErr)
	} else if hand > 0 && hand != cur.MainPID {
		if err := stopDaemonAs(ctx, run, c.Layout, d.daemonProc(), hand); err != nil {
			fmt.Fprintf(c.Stderr, "magnum %s: %v\n", cmd, err)
			return r, 1
		}
		fmt.Fprintf(c.Stdout, "stopped the %s running outside systemd (pid %d)\n", d.what, hand)
	}
	if cur.MainPID > 0 {
		if err := termUnitMain(ctx, run, d, cur.MainPID); err != nil {
			fmt.Fprintf(c.Stderr, "magnum %s: %v\n", cmd, err)
			return r, 1
		}
	}
	now, err := waitUnitStarted(ctx, run, d.unit, cur.MainPID)
	r.now = now
	if err != nil {
		why := fmt.Sprintf("no new %s was running after %s", d.what, unitStartWait)
		if !errors.Is(err, errUnitNotStarted) {
			why = fmt.Sprintf("the wait for the new %s was cut short (%v)", d.what, err)
		}
		fmt.Fprintf(c.Stderr, "magnum %s: %s; systemd's unit %s is %s\nfix: read %s and %s, then `magnum %s` again\n",
			cmd, why, d.unit, now.State(), d.log, d.journal(), cmd)
		return r, 1
	}
	fmt.Fprintf(c.Stdout, "restarted %s via systemd (%s); logs: %s\n", d.unit, now.State(), d.log)
	return r, 0
}

// unitNow reads d's unit right before restartUnit acts on it: false, with
// the error printed, when systemctl does not answer or the unit runs no
// daemon and none is coming (stopped or failed: only the admin starts it;
// no longer loaded: the infrastructure installs it).
func unitNow(ctx context.Context, c *Context, run execx.Runner, cmd string, d unitDaemon) (systemd.Unit, bool) {
	cur, err := showUnit(ctx, run, d.unit)
	switch {
	case err != nil:
		fmt.Fprintf(c.Stderr, "magnum %s: %v\nfix: check that systemctl answers, then `magnum %s` again\n", cmd, err, cmd)
		return cur, false
	case !cur.Loaded():
		fmt.Fprint(c.Stderr, unitNotLoaded(cmd, d.unit, cur))
		return cur, false
	case cur.Stopped():
		fmt.Fprintf(c.Stderr, "magnum %s: %s\n", cmd, d.adminOnly(fmt.Sprintf("systemd's unit %s is %s: it runs no %s, and magnum does not start a unit",
			d.unit, cur.State(), d.what), "start"))
		return cur, false
	}
	return cur, true
}

// unitNotLoaded is cmd's refusal of a unit systemd does not load: the
// admin's verbs cannot start it, and the infrastructure installs it.
func unitNotLoaded(cmd, unit string, u systemd.Unit) string {
	return fmt.Sprintf("magnum %s: systemd does not load %s (%s): the server's infrastructure writes the unit, and magnum never writes a unit\n"+
		"fix: install the unit from the infrastructure repository, then re-run magnum %s\n", cmd, unit, u.State(), cmd)
}

// runsBuild reports whether the unit read as cur runs the binary that had
// the modification time built (zero: none was checked): its main process
// runs, and the binary kept that time.
func runsBuild(c *Context, cur systemd.Unit, built time.Time) bool {
	return !built.IsZero() && cur.Running() && binaryBuilt(c.Layout.Binary()).Equal(built)
}

// mainText names a unit's main process: "pid 4242", or "no main process".
func mainText(pid int) string {
	if pid <= 0 {
		return "no main process"
	}
	return fmt.Sprintf("pid %d", pid)
}

// binaryBuilt is the modification time of the binary at path, zero when it
// cannot be read.
func binaryBuilt(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// termUnitMain sends SIGTERM to pid, d's unit's main process, once ps
// shows it is d: Restart=always then starts the daemon again. A pid that
// ps cannot read is fine only when the unit names another main process by
// then (the old one ended).
func termUnitMain(ctx context.Context, run execx.Runner, d unitDaemon, pid int) error {
	comm, args, err := engine.ProcessCommand(ctx, run, pid)
	if err != nil {
		if u, serr := showUnit(ctx, run, d.unit); serr == nil && u.MainPID != pid {
			return nil
		}
		return fmt.Errorf("cannot check that pid %d, the main process of %s, is a magnum %s (%w)\nfix: `magnum status` shows whether it runs; then retry",
			pid, d.unit, d.what, err)
	}
	if !d.looks(comm, args) {
		return fmt.Errorf("pid %d, the main process of %s, is %q, not a magnum %s; refusing to signal it\nfix: check the unit's ExecStart in the server's infrastructure",
			pid, d.unit, execx.Redact(args), d.what)
	}
	if err := daemonSys.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %s pid %d: %w", d.what, pid, err)
	}
	return nil
}

// waitUnitStarted polls the unit until it runs a main process other than
// old (nil), unitStartWait passes (errUnitNotStarted), or ctx ends (ctx's
// error); it returns the last state read either way. A read that fails is
// polled again.
func waitUnitStarted(ctx context.Context, run execx.Runner, unit string, old int) (systemd.Unit, error) {
	var u systemd.Unit
	for waited := time.Duration(0); ; waited += daemonPollEvery {
		if got, err := showUnit(ctx, run, unit); err == nil {
			u = got
			if u.Running() && u.MainPID != old {
				return u, nil
			}
		}
		if waited >= unitStartWait {
			return u, errUnitNotStarted
		}
		if err := daemonSys.Sleep(ctx, daemonPollEvery); err != nil {
			return u, err
		}
	}
}

// daemonProc is how stopDaemonAs finds and names a daemon.
type daemonProc struct {
	what    string // "daemon", "factory daemon"
	pid     func(paths.Layout) (int, error)
	looks   func(comm, args string) bool
	pidPath string
	log     string
}

// daemonProc is d as stopDaemonAs takes it.
func (d unitDaemon) daemonProc() daemonProc {
	return daemonProc{what: d.what, pid: d.pid, looks: d.looks, pidPath: d.pidPath, log: d.log}
}

// reviewProc is the review daemon as stopMagnumDaemon stops it.
func reviewProc(layout paths.Layout) daemonProc {
	return daemonProc{what: "daemon", pid: daemonSys.DaemonPID, looks: engine.LooksLikeDaemon, pidPath: layout.Pid(), log: layout.DaemonLog()}
}

// stopDaemonAs sends SIGTERM to pid after checking it really is the daemon
// p (the pidfile may name a recycled pid), then waits for it to exit, at
// most daemonStopTimeout, or until ctx ends (an error saying the wait was
// interrupted; the SIGTERM stays sent).
func stopDaemonAs(ctx context.Context, run execx.Runner, layout paths.Layout, p daemonProc, pid int) error {
	comm, args, err := engine.ProcessCommand(ctx, run, pid)
	if err != nil {
		// ps fails for a pid that is gone: the daemon may have exited
		// between the pidfile read and ps (a clean exit removes the pidfile).
		if cur, perr := p.pid(layout); perr == nil && cur != pid {
			return nil
		}
		return fmt.Errorf("cannot check that pid %d from %s is a magnum %s (%w)\nfix: remove the stale pidfile if that process is gone, then retry", pid, p.pidPath, p.what, err)
	}
	if !p.looks(comm, args) {
		return fmt.Errorf("pid %d in %s is %q, not a magnum %s; refusing to signal it\nfix: remove the stale pidfile %s, then retry",
			pid, p.pidPath, execx.Redact(args), p.what, p.pidPath)
	}
	if err := daemonSys.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return fmt.Errorf("signal %s pid %d: %w", p.what, pid, err)
	}
	for waited := time.Duration(0); waited < daemonStopTimeout; waited += daemonPollEvery {
		if cur, err := p.pid(layout); err == nil && cur != pid {
			return nil
		}
		if err := daemonSys.Sleep(ctx, daemonPollEvery); err != nil {
			return fmt.Errorf("interrupted while waiting for %s pid %d to exit after SIGTERM: %w\nfix: `magnum status` shows whether it still runs", p.what, pid, err)
		}
	}
	return fmt.Errorf("%s pid %d did not exit within %s of SIGTERM\nfix: check %s, then `kill %d` again", p.what, pid, daemonStopTimeout, p.log, pid)
}
