package factory

// A hold that stops every stage as the wait of a task. The tick lets no stage
// advance while herdr does not answer or an infrastructure hold (SSH, DNS,
// TLS, a MySQL ping, the same failure on two tasks) is between its tries, so
// a task whose stage had no wait to name (a local review between rounds, a
// stage that is about to start) had none to say: `magnum factory status`
// printed "-" under WAITS ON for it and the screen drew the step it would
// run, while the daemon held every stage and printed the hold above the
// table. The hold is that task's wait now, in one place for the status
// command and the screen: "held: MySQL does not answer (since 17:03)". So are
// the drains, `magnum factory install --drain`'s (HoldDrain) and the one for
// a reboot (HoldReboot): the tick still runs the stages, but nothing new
// starts, and what they hold back records no wait (a heldError of
// holdRestart skips waitOn), so a task with none would show "-" for as long
// as a reboot's drain lasts. A task with a wait of its own keeps it, which is
// more specific; the holds that stop launches (disk, memory) or one
// repository's copies, and the pause, name themselves in the wait of the
// launch they stop (heldError).

import (
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/textx"
)

// waitHeld is the who of a wait that is a hold of the daemon's.
const waitHeld = "held"

// StopsEveryStage reports whether hold h stops the next step of every task:
// herdr's hold and the machine's infrastructure hold, which the tick answers
// by advancing no task (Tick's advance): one with no service, or the
// MySQL's, down or waiting for its check (Unchecked; services.go). A
// repository's infrastructure hold (Repo set) holds its copies alone, and
// any other service's (a Redis, a Postgres) the tasks of the repositories
// that need it (stopsTask).
func (h Hold) StopsEveryStage() bool {
	return h.Repo == "" && (h.Kind == HoldInfra && (h.Service.Kind == "" || h.Service.Kind == services.KindMySQL) || h.Kind == HoldHerdr)
}

// stopsTask reports whether hold h, a service's that does not stop every
// stage (any but the MySQL's), stops task t's stages: t's repository needs
// the service.
func (h Hold) stopsTask(t registry.Task) bool { return !h.StopsEveryStage() && h.holdsRepo(t.Repo) }

// isDrain reports whether hold h is a drain (HoldDrain, HoldReboot, and a
// move of the factory's panes, HoldPanes): nothing new starts, and what it
// holds back records no wait of the task's.
func (h Hold) isDrain() bool {
	return h.Kind == HoldDrain || h.Kind == HoldReboot || h.Kind == HoldPanes
}

// StoppingHold is the hold in hs that stops the next step of task t: t is a
// task the loop advances (active, or waiting) that names no wait of its own.
// A hold that stops every stage comes first, then a service's hold that
// stops the task's repository (stopsTask), then a drain (isDrain). false
// for a task with a wait, and for a task the loop leaves alone (it needs
// you, it is published, it ended).
func StoppingHold(hs []Hold, t registry.Task) (Hold, bool) {
	if !isLive(t) || t.WaitsWho != "" || t.WaitsWhat != "" {
		return Hold{}, false
	}
	for _, stops := range []func(Hold) bool{Hold.StopsEveryStage, func(h Hold) bool { return h.stopsTask(t) }, Hold.isDrain} {
		for _, h := range hs {
			if stops(h) {
				return h, true
			}
		}
	}
	return Hold{}, false
}

// HoldWait is the wait a hold gives the task it stops, at now: its who
// ("held") and its what, the hold's reason and since when ("MySQL does not
// answer (since 17:03)"; a hold of another day says the date too:
// textx.Clock, the one form of a down period's since). A drain's
// reason already names its start (restart.go, control.go), so its wait is the
// reason alone, never a second "(since …)"; so is a service's wait for its
// check (Unchecked: "waits for the first check of MySQL on 127.0.0.1:3306").
func HoldWait(h Hold, now time.Time) (who, what string) {
	if h.isDrain() || h.Unchecked {
		return waitHeld, h.Reason
	}
	return waitHeld, h.Reason + " (since " + textx.Clock(h.Since, now) + ")"
}
