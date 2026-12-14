package cli

import (
	"context"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
)

// daemonShellRead is a running daemon's read of the login shell's PATH as
// it recorded it (doctorShellPATH): who it is, how to restart it, and the
// read.
type daemonShellRead struct {
	who, restart string
	s            engine.ShellPATH
}

// doctorShellPATH checks each running daemon's read of the login shell's
// PATH ([daemon] shell_path), from the record the daemon keeps: the review
// daemon's row in the registry (engine.KVDaemonShellPATH), the factory
// daemon's in its agents store (factoryDaemonPATH.Shell). A WARN while
// either read failed, which names the next try's time while the daemon
// tries again by itself (the tools only the shell's exports find are
// missing from its commands until then); a PASS once each running daemon's
// read gave the PATH, at its start or on a retry. It runs no shell of its
// own: a new ask would say what a new start finds, not what the daemons
// run with. A SKIP with the key off, and while no running daemon recorded
// a read (none runs, or an older build's).
func doctorShellPATH(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "shell PATH"
	if d.Config == nil || !d.Config.Daemon.ShellPath {
		return []doctorCheck{doctorSkipped(name, "[daemon] shell_path is off: the daemons keep the PATH "+doctorSupervisorStarts()+" and ask no shell")}
	}
	var reads []daemonShellRead
	if s, ok := doctorReviewShellPATH(ctx, d); ok {
		reads = append(reads, daemonShellRead{"the review daemon", "`magnum daemon-restart --drain`", s})
	}
	if rec, ok := doctorFactoryRecord(ctx, d); ok && rec.Shell != nil {
		reads = append(reads, daemonShellRead{"the factory daemon", "`magnum factory install --drain`", *rec.Shell})
	}
	if len(reads) == 0 {
		return []doctorCheck{doctorSkipped(name, "no running daemon recorded its read of the login shell's PATH (none runs, or an older build)")}
	}
	now := time.Now()
	var parts, fixes []string
	for _, r := range reads {
		parts = append(parts, r.who+": "+shellPATHText(r.s, now))
		switch {
		case r.s.Retrying():
			fixes = append(fixes, r.who+" asks the shell again by itself at "+inspClock(now, r.s.Next)+"; to read it now, restart it with "+r.restart)
		case r.s.Failed != "":
			fixes = append(fixes, "let `$SHELL -ilc` print your PATH, then restart "+r.who+" with "+r.restart)
		}
	}
	detail := strings.Join(parts, "; ")
	if len(fixes) > 0 {
		return []doctorCheck{doctorWarned(name, detail+": the tools only your shell's exports put on PATH are missing from its commands until a read gives it",
			strings.Join(fixes, "; "))}
	}
	return []doctorCheck{doctorOK(name, detail)}
}

// doctorReviewShellPATH is the running review daemon's read of the login
// shell's PATH (engine.ReadShellPATH): false when no review daemon runs or
// it recorded none.
func doctorReviewShellPATH(ctx context.Context, d doctorDeps) (engine.ShellPATH, bool) {
	if d.DaemonPID == nil || d.Store == nil {
		return engine.ShellPATH{}, false
	}
	if pid, err := d.DaemonPID(); err != nil || pid <= 0 {
		return engine.ShellPATH{}, false
	}
	return engine.ReadShellPATH(ctx, d.Store)
}

// doctorFactoryRecord is the running factory daemon's record of the PATH it
// runs with (factoryDaemonPATH): false when no factory daemon runs, or the
// record is another process's (an earlier daemon's, which stays in the
// store until the running one writes its own) or missing.
func doctorFactoryRecord(ctx context.Context, d doctorDeps) (factoryDaemonPATH, bool) {
	if d.FactoryPID == nil {
		return factoryDaemonPATH{}, false
	}
	pid, err := d.FactoryPID()
	if err != nil || pid <= 0 {
		return factoryDaemonPATH{}, false
	}
	rec, ok := readFactoryDaemonPATH(ctx, d.Layout.FactoryAgentsDB())
	return rec, ok && rec.PID == pid
}

// doctorSupervisorStarts names what starts the daemons, for a line that
// runs on either system: launchd on macOS, their systemd units off it.
func doctorSupervisorStarts() string {
	if execx.OnMac() {
		return "launchd starts them with"
	}
	return "their systemd units start them with"
}
