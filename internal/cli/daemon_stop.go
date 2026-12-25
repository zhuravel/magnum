package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/needyou"
)

func newDaemonStopCmd(c *Context) *cobra.Command {
	var now bool
	cmd := newCommand(groupDaemon, "daemon-stop [--now]", "stop the daemon and unload its launchd job (keeps the plist; `magnum install` loads it again)",
		"Stop the daemon for development: the launchd job is unloaded with `launchctl bootout` so launchd does not "+
			"restart it, and a daemon started by hand gets SIGTERM. The plist stays in place; `magnum install` (or "+
			"`launchctl bootstrap`) brings launchd back. `mise run dev` calls this before starting air. While review "+
			"rounds, a notes curation or critique, the retro, a skill edit or gate, a fix job, a whiteboard job, a job on the heavy worker or a GitHub write as you (an automatic approval or its withdrawal) are in flight the stop is refused, because it abandons them; --now stops anyway (a GitHub write as you that started gets 30s to finish). Off macOS systemd runs the daemon and only the server's admin may stop its unit: daemon-stop refuses and names the admin's helper verb, and stops only a daemon started by hand while the unit runs none.",
		func(pos []string) int { return runDaemonStopCmd(c, pos, now) })
	cmd.Flags().BoolVar(&now, "now", false, "stop even while review rounds, a notes curation or critique, the retro, a skill edit or gate, a fix job, a whiteboard job, a heavy job or a GitHub write as you are in flight (rounds start over)")
	return cmd
}

func runDaemonStopCmd(c *Context, pos []string, now bool) int {
	if !daemonGroupNoArgs(c, "daemon-stop", "daemon-stop [--now]", pos) {
		return 2
	}
	ctx := context.Background()
	run := daemonSys.runner(false, c.Stdout)
	if daemonSys.underSystemd() {
		return stopUnderSystemd(ctx, c, run, now)
	}
	if !c.refuseWhileRoundsRun("daemon-stop", now) {
		return 1
	}
	uid := daemonSys.UID()
	label := launchd.DefaultLabel

	// A Status error leaves the job's state unknown: bootout anyway, so
	// launchctl's own error (or its success) decides.
	st, statusErr := launchd.Status(ctx, run, uid, label)
	if statusErr != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon-stop: warning: %v\n", statusErr)
	}
	stopped := false
	if statusErr != nil || st.Loaded() {
		if err := launchd.Bootout(ctx, run, uid, label); err != nil {
			fmt.Fprintf(c.Stderr, "magnum daemon-stop: %v\n", err)
			return 1
		}
		fmt.Fprintf(c.Stdout, "unloaded %s from launchd (plist kept; `magnum install` loads it again)\n", label)
		stopped = true
	}
	pid, err := daemonSys.DaemonPID(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon-stop: warning: %v\n", err)
		pid = 0
	}
	if pid > 0 && pid != st.PID {
		if err := stopMagnumDaemon(ctx, run, c.Layout, pid); err != nil {
			fmt.Fprintf(c.Stderr, "magnum daemon-stop: %v\n", err)
			return 1
		}
		fmt.Fprintf(c.Stdout, "stopped the daemon running outside launchd (pid %d)\n", pid)
		stopped = true
	}
	if !stopped {
		fmt.Fprintln(c.Stdout, "the daemon is not running and launchd does not manage it")
	}
	markStopped(c, needyou.DaemonReview)
	return 0
}

// stopUnderSystemd is daemon-stop under systemd: only the server's admin
// stops the review daemon's unit, so while systemd loads it and it is not
// stopped the command refuses, signals nothing and names the admin
// helper's verb, before it looks at the rounds in flight (--now would not
// help). A daemon run by hand while the unit runs none (it is not loaded,
// or the admin stopped it) is the account's own, and gets SIGTERM as on the
// Mac, behind the same guard of the rounds in flight.
func stopUnderSystemd(ctx context.Context, c *Context, run execx.Runner, now bool) int {
	d := reviewUnitDaemon(c)
	u, err := showUnit(ctx, run, d.unit)
	switch {
	case err != nil:
		fmt.Fprintf(c.Stderr, "magnum daemon-stop: %v\nfix: check that systemctl answers (`systemctl show %s`), then retry\n", err, d.unit)
		return 1
	case u.Loaded() && !u.Stopped():
		fmt.Fprintf(c.Stderr, "magnum daemon-stop: %s\n", d.adminOnly(fmt.Sprintf("systemd runs the daemon (%s is %s) and starts it again "+
			"whenever it exits: magnum does not stop a unit", d.unit, u.State()), "stop"))
		return 1
	}
	if !c.refuseWhileRoundsRun("daemon-stop", now) {
		return 1
	}
	pid, err := daemonSys.DaemonPID(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon-stop: warning: %v\n", err)
		pid = 0
	}
	if pid == 0 {
		fmt.Fprintf(c.Stdout, "the daemon is not running and systemd does not run it (%s is %s)\n", d.unit, u.State())
		return 0
	}
	if err := stopMagnumDaemon(ctx, run, c.Layout, pid); err != nil {
		fmt.Fprintf(c.Stderr, "magnum daemon-stop: %v\n", err)
		return 1
	}
	fmt.Fprintf(c.Stdout, "stopped the daemon running outside systemd (pid %d)\n", pid)
	return 0
}
