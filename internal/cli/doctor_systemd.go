package cli

// Doctor's checks of the daemons' systemd units off macOS, in place of the
// launchd job and the plists (supervisor.go): what systemctl show says of
// each unit, with each fix a change in the server's infrastructure (which
// writes the units) or a verb of the admin's helper, never a command line.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/systemd"
)

// doctorUnitInfra is the fix of a unit's text: the server's infrastructure
// writes the units, and magnum never writes one.
const doctorUnitInfra = "the server's infrastructure repository writes the units (magnum never writes one)"

// doctorUnitShow reads a unit's state and options through run, doctor's
// doctorDeps.Systemd off macOS.
func doctorUnitShow(run execx.Runner) func(ctx context.Context, unit string) (systemd.Unit, error) {
	return func(ctx context.Context, unit string) (systemd.Unit, error) {
		return systemd.Show(ctx, run, unit, slices.Concat(systemd.StateProps, systemd.OptionProps)...)
	}
}

// doctorSystemd checks the daemons' units (doctorDeps.Systemd; nil on
// macOS, where launchd runs them): the review daemon's state ("systemd")
// and the factory daemon's ("systemd factory", a SKIP while systemd loads
// no unit of it), then the options of each loaded unit ("systemd unit").
func doctorSystemd(ctx context.Context, d doctorDeps) []doctorCheck {
	if d.Systemd == nil {
		return nil
	}
	review, factory := reviewUnitName(d.Config), factoryUnitName(d.Config)
	var out []doctorCheck
	ru, rerr := d.Systemd(ctx, review)
	out = append(out, doctorUnitState("systemd", "the review daemon", "review", ru, rerr, true))
	fu, ferr := d.Systemd(ctx, factory)
	out = append(out, doctorUnitState("systemd factory", "the factory daemon", "factory", fu, ferr, false))
	for _, u := range []struct {
		unit systemd.Unit
		err  error
	}{{ru, rerr}, {fu, ferr}} {
		if u.err == nil && u.unit.Loaded() {
			out = append(out, doctorUnitOptions(u.unit, d.RunUser))
		}
	}
	return out
}

// doctorUnitState is a unit's state: PASS while its main process runs; a
// WARN when systemctl cannot tell, when systemd does not load the unit (a
// SKIP for a daemon you may leave off, must false), when it is stopped
// (the admin's helper starts it) and in any other state (its journal and
// magnum's log say why).
func doctorUnitState(name, who, verbOf string, u systemd.Unit, err error, must bool) doctorCheck {
	switch {
	case err != nil:
		return doctorWarned(name, "could not ask systemctl about "+u.Name+": "+err.Error(), "")
	case u.Running():
		return doctorOK(name, fmt.Sprintf("%s's systemd unit %s is %s", who, u.Name, u.State()))
	case !u.Loaded() && !must:
		return doctorSkipped(name, fmt.Sprintf("systemd loads no unit %s (%s): %s does not run on this server", u.Name, u.State(), who))
	case !u.Loaded():
		return doctorWarned(name, fmt.Sprintf("systemd loads no unit %s (%s): %s does not run in the background", u.Name, u.State(), who),
			doctorUnitInfra+": add "+u.Name+" there and apply it, or name the unit it writes in systemd_unit")
	case u.Stopped():
		return doctorWarned(name, fmt.Sprintf("%s's systemd unit %s is %s: nothing runs %s", who, u.Name, u.State(), who),
			"only the server's admin can start it: "+systemd.AdminLine("start", verbOf)+" as the admin "+
				"(never paste a command from magnum's output into an admin shell)")
	}
	detail := fmt.Sprintf("%s's systemd unit %s is %s", who, u.Name, u.State())
	if u.NRestarts > 0 {
		detail += fmt.Sprintf("; systemd restarted it %d times", u.NRestarts)
	}
	return doctorWarned(name, detail, "read `magnum logs` and `journalctl _SYSTEMD_UNIT="+u.Name+"` (systemd's capture of its output)")
}

// doctorUnitOptions checks a loaded unit's options as the daemons need
// them: User the account doctor runs as (user; "" skips it), KillMode=process
// (a restart leaves the processes the daemon started, as launchd does),
// OOMPolicy=continue (one child's OOM death does not stop the daemon),
// Restart=always (every restart of magnum's is an exit the unit starts
// again, exit 0 included) and MAGNUM_SUPERVISOR=systemd in its Environment
// (without it the daemon never counts as supervised, so it never exits to
// restart by itself, while status and the settings screen, which compare
// its pid with the unit's main process, say it does).
func doctorUnitOptions(u systemd.Unit, user string) doctorCheck {
	const name = "systemd unit"
	var wrong, want []string
	if user != "" && u.User != user {
		wrong = append(wrong, fmt.Sprintf("it runs as %s, not as %s, the account doctor runs as: the daemon reads another home's config and registry",
			cmp.Or(u.User, "root (no User=)"), user))
		want = append(want, "User="+user)
	}
	if u.KillMode != "process" {
		wrong = append(wrong, fmt.Sprintf("KillMode=%s: a restart of the daemon kills the commands and servers it started, and the rounds in flight with them",
			cmp.Or(u.KillMode, "(none)")))
		want = append(want, "KillMode=process")
	}
	if u.OOMPolicy != "continue" {
		wrong = append(wrong, fmt.Sprintf("OOMPolicy=%s: one child the kernel ends for memory (a bundle install, a test run) stops the whole daemon",
			cmp.Or(u.OOMPolicy, "(none)")))
		want = append(want, "OOMPolicy=continue")
	}
	if u.Restart != "always" {
		wrong = append(wrong, fmt.Sprintf("Restart=%s: magnum restarts a daemon by ending it (exit 0 or 1) and needs systemd to start it again",
			cmp.Or(u.Restart, "(none)")))
		want = append(want, "Restart=always")
	}
	if u.Supervisor != systemd.Name {
		wrong = append(wrong, "its Environment has no "+systemd.SupervisorEnv+"="+systemd.Name+": the daemon never restarts by itself "+
			"(for a new build, a saved config, a landed skill or a move of its panes), while status says it does")
		want = append(want, "Environment="+systemd.SupervisorEnv+"="+systemd.Name)
	}
	if len(wrong) == 0 {
		return doctorOK(name, fmt.Sprintf("%s runs as %s with KillMode=process, OOMPolicy=continue, Restart=always and %s=%s in its Environment",
			u.Name, cmp.Or(u.User, "root"), systemd.SupervisorEnv, systemd.Name))
	}
	return doctorWarned(name, u.Name+": "+strings.Join(wrong, "; "),
		doctorUnitInfra+": set "+strings.Join(want, ", ")+" in "+u.Name+" there and apply it")
}
