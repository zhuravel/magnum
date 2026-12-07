// Package runtime is the factory's agent runtime: the owner rows of its
// tasks in the factory's own agents store, the launches it records before
// any workspace exists, the prompt ledger that never sends a prompt of
// unknown delivery twice, the pauses that are not failures, and a watchdog
// with its recovery steps (docs/superpowers/specs/2026-11-03-factory-design.md,
// sections 4.3, 10 and 10.1).
//
// The factory engine (package factory) drives it through its Runtime
// interface; this file holds the events that interface reports, which the
// engine declares before the runtime itself exists.
package runtime

// EventKind is what happened to a run of a factory agent.
type EventKind string

// The kinds of Event.
const (
	// EventEnded: the run ended (its pane went idle); the stage checks its
	// end fact.
	EventEnded EventKind = "ended"
	// EventBlocked: the pane shows a dialog the factory does not answer.
	EventBlocked EventKind = "blocked"
	// EventPaused: a usage limit, a login or an overload screen; Reason says
	// which and until when, when known. A pause is not a failure.
	EventPaused EventKind = "paused"
	// EventLost: the pane is gone and its recoveries ran out.
	EventLost EventKind = "lost"
	// EventStuck: the watchdog's steps ran out on a hung turn; Reason holds
	// the pane's last line.
	EventStuck EventKind = "stuck"
	// EventNoProgress: a loop without progress outlived its compaction and
	// its fresh session.
	EventNoProgress EventKind = "no_progress"
	// EventRefused: a Codex cybersecurity warning; the task never runs on
	// Codex again.
	EventRefused EventKind = "refused"
	// EventHooksTrust: a Codex session shows the hooks-trust dialog.
	EventHooksTrust EventKind = "hooks_trust"
	// EventDeliveryUnknown: a prompt to the role may or may not have
	// arrived, and no transcript can tell (Runtime.Reconcile): the role gets
	// no prompt until the operator looked at its pane and let it go
	// (Runtime.LetGo).
	EventDeliveryUnknown EventKind = "delivery_unknown"
	// EventUndelivered: a prompt of unknown delivery is proven never to
	// have arrived (Runtime.Reconcile's no): its entry is settled no and its
	// run abandoned, and the stage sends the role what it is due once more.
	EventUndelivered EventKind = "undelivered"
	// EventDelivered: a prompt of unknown delivery is found in its
	// transcript by a later read (Runtime.Reconcile's yes): its entry is
	// settled yes and its run watched as submitted; nothing is sent again,
	// and a wait on you for it is settled.
	EventDelivered EventKind = "delivered"
	// EventTyped: a read of the role's transcript found turns the factory
	// did not send (Turns): typed into its pane by the operator, or by
	// somebody nothing proves. Each read hands every such turn the
	// transcript holds, recorded or not; the engine records each once. It is
	// a record, nothing a stage waits for.
	EventTyped EventKind = "typed"
	// EventVolumeDenied: macOS still blocks the factory's herdr server from
	// reading the volume of the task's copy after the one heal, or the
	// factory may not heal it (volume.go): Reason is the line the task
	// waits on you for (DeniedLine), until your retry.
	EventVolumeDenied EventKind = "volume_denied"
	// EventHerdrStopped: a heal stopped the factory's herdr server (Reason
	// names the volume it could not read): the engine opens the session
	// again at once, whenever it opened it last, so the fresh server the
	// task's roles are relaunched in comes up. It is no task's to wait for.
	EventHerdrStopped EventKind = "herdr_stopped"
)

// PausedPrefix leads the error of a run its CLI's pause ended (a usage
// limit, a login, an overload): the run is abandoned with "paused: " and
// the pause's wait ("usage: claude limit until 16:00"), which RunState
// returns, so a stage rebuilt after a restart knows the role is to go on
// once the pause is over.
const PausedPrefix = "paused: "

// RecoveryPrefix leads the error of a run a recovery gave up: the watchdog
// quit its session (or found it gone) to resume the role or start it
// afresh. While such a run is the role's last whose prompt may have
// arrived, no turn took its place (a step failed after the quit, or the new
// turn's prompt is proven never to have arrived), so the role is due a
// recovery: a stage rebuilt after a restart, or on EventUndelivered, calls
// Runtime.RecoverLost for it.
const RecoveryPrefix = "recovery: "

// SurfaceLiaison is the Surface of an EventTyped of the turns typed into a
// task's liaison's pane (Runtime.Talk), and the surface the liaison records
// your answers and decisions with.
const SurfaceLiaison = "liaison"

// SurfaceSession is the surface of an EventRefused of a task's Codex
// session with no turn of a run to end: an idle session an observe pass
// read, or an earlier session read before a Codex role of the task
// starts (refused.go). The task's refusal, as SurfaceLiaison's, no run of
// its stage: the engine marks the task and rebuilds its stage's run, whose
// Codex sessions quit.
const SurfaceSession = "session"

// Event is one thing the runtime saw on a run of a task's role. Turns are
// an EventTyped's, and Surface where they were typed: SurfaceLiaison for
// the task's liaison's pane, "" for a pane of the task's roles. An
// EventRefused on SurfaceLiaison is a Codex refusal of a turn on the task's
// liaison's row (the liaison's, or a role's Ask started there): the task's
// refusal, no run of its stage; on SurfaceSession, one of a session of
// the task's with no run to end. Work is the pr_work id of an event of a
// PR's fixer (fixer.go), whose TaskID is 0.
type Event struct {
	TaskID  int64
	Work    int64
	Role    string
	RunID   string
	Kind    EventKind
	Reason  string
	Turns   []Turn
	Surface string
}
