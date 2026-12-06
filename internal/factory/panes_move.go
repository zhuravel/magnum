package factory

// The move of the factory's panes to another destination (bridge S14, the
// operator's D4). Each server numbers its own ids, so the factory's agents
// store holds ids that are good only where it records its panes (kv
// herdr.panes, compared as bindings: terminal.Endpoint.Same). A daemon
// that starts with that record naming another destination than the
// config's ([panes] factory, else [panes] backend; herdr's [factory]
// herdr_session) while rows hold ids of it (with none, the config's is
// recorded at once: cli's factoryPanesAt) drives its panes where the
// record says, and owes a move
// (Deps.PanesMove), which `magnum factory install --drain` brings: the
// drain ended the work of the daemon before it. While the move waits
// nothing new starts (drainsHeld: no launch, effect, round, check, claim or
// talk) and no prompt goes (MayPrompt), so the turns in flight end; it is
// a hold of the machine (HoldPanes), which the screen and `magnum factory
// status` show. At the first tick with nothing in flight (the reboot
// drain's measure, rebootDrainWork: the work off the loop and every
// agent's turn), the move asks the new destination whether it is one
// (PanesMove.ToUp: a Rex label two sessions share is refused, never
// guessed), parks every row's sessions in the old one
// (runtime.Runtime.ParkForMove), forgets their ids (ForgetPanes), records
// the new destination (PanesMove.Record) and exits (ErrPanesMoved), for
// launchd to start the daemon there; the conversations resume there when
// their stages, talks or fixes need them. The record changes last, so a
// move cut short starts again at the next start, where the steps done
// already change nothing. A move waits while the old server does not run
// and ids are recorded, as the review daemon's does: herdr restores its
// agents when it starts (the herdr hold opens its session, checkHerdr),
// and the move parks them then. It never stops or starts a server: one
// herdr-core core session holds both daemons' spaces (D5), and magnum's
// Rex server and that core restart only through `magnum panes restart`.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

// HoldPanes is a move of the factory's panes that waits (panes_move.go):
// nothing new starts and no prompt goes until the daemon restarts on the
// new destination.
const HoldPanes = "panes"

// ErrPanesMoved is what Tick and RunLocked return once the daemon moved the
// factory's panes: the exit is non-zero, so launchd starts the daemon
// again, on the destination the agents store now records.
var ErrPanesMoved = errors.New("the factory's panes moved and nothing is in flight; exiting for launchd to start the daemon there")

// panesMovedByHand is ErrPanesMoved for a daemon launchd does not run
// (`magnum factory daemon` in a terminal): it exits all the same, since its
// runtime drives the old destination, and says to start it again by hand.
type panesMovedByHand struct{}

func (panesMovedByHand) Error() string {
	return "the factory's panes moved and nothing is in flight; launchd does not run this daemon, so nothing starts it on the " +
		"new destination: start it again by hand (`magnum factory daemon`)"
}

func (panesMovedByHand) Is(target error) bool { return target == ErrPanesMoved }

// PanesMove is the move of the factory's panes a daemon owes from its
// start: the agents store records them in From, where its runtime drives
// them, and the config puts them in To. Supervised says launchd runs the
// daemon and starts it again when it exits. ToUp asks To whether it is one
// destination magnum's panes may open in (nil asks nothing): an answer, or
// no server running there (the next daemon's hold of its panes waits for
// one), lets the move go on; any other refusal holds it (a Rex label that
// two sessions share: nothing guesses which one is meant). Record writes
// To as the agents store's record of the factory's panes, the move's last
// step.
type PanesMove struct {
	From, To   terminal.Endpoint
	Supervised bool
	ToUp       func(ctx context.Context) error
	Record     func(ctx context.Context) error
}

// panesMover is the runtime's part of the move (runtime.Runtime's).
type panesMover interface {
	ParkForMove(ctx context.Context) (held string, err error)
	ForgetPanes(ctx context.Context) (int64, error)
}

// panesMoveWhat is why nothing new starts while a move of the factory's
// panes waits ("" for none), a held start's words.
func (e *Engine) panesMoveWhat() string {
	mv := e.d.PanesMove
	if mv == nil {
		return ""
	}
	return "the factory's panes move from " + terminal.Between(mv.From, mv.To)
}

// tendPanesMove tries the move the daemon owes (Deps.PanesMove), at the end
// of a tick: what the move waits on is its hold's reason (panesMoveWaits),
// and a move done is ErrPanesMoved (panesMovedByHand when launchd does not
// run the daemon). A stop's drain leaves it to the next start.
func (e *Engine) tendPanesMove(ctx context.Context, tasks []registry.Task) error {
	mv := e.d.PanesMove
	if mv == nil || e.draining.Load() || ctx.Err() != nil {
		return nil //nolint:nilerr // no move, or the daemon stops: the next start moves them
	}
	if !e.moveBegun {
		e.moveBegun = true
		e.event(ctx, 0, "panes", registry.PhaseBegin, fmt.Sprintf("moving the factory's panes from %s: nothing new starts and no "+
			"prompt goes; once nothing is in flight every task's sessions are parked in %s, their ids forgotten and %s recorded, "+
			"and the daemon restarts there", terminal.Between(mv.From, mv.To), mv.From.Where(), mv.To.Where()))
	}
	if work := e.rebootDrainWork(ctx, tasks); len(work) > 0 {
		return e.panesMoveWaitsFor(ctx, false, "what is in flight ends first: "+strings.Join(work, "; "))
	}
	if mv.ToUp != nil {
		if err := mv.ToUp(ctx); err != nil && !paneServerDown(err) {
			return e.panesMoveWaits(ctx, fmt.Sprintf("%s is not one destination the factory can open its panes in (%s): fix it, "+
				"the move never guesses", mv.To.Where(), textx.FirstLine(err.Error())))
		}
	}
	pm, ok := e.d.Runtime.(panesMover)
	if !ok {
		return e.panesMoveWaits(ctx, "this runtime cannot park its sessions for a move")
	}
	held, err := pm.ParkForMove(ctx)
	switch {
	case ctx.Err() != nil:
		return nil //nolint:nilerr // the daemon stops: the next start moves them
	case err != nil && paneServerDown(err):
		return e.panesMoveWaits(ctx, fmt.Sprintf("no server runs in %s, whose ids the agents store records: start it (`%s`), "+
			"and the move parks what it restores there", mv.From.Where(), startCommand(mv.From)))
	case err != nil:
		return e.panesMoveWaits(ctx, fmt.Sprintf("%s does not answer: %s", mv.From.Where(), textx.FirstLine(err.Error())))
	case held != "":
		return e.panesMoveWaits(ctx, "a park waits: "+held)
	}
	n, err := pm.ForgetPanes(ctx)
	if err != nil {
		return e.panesMoveWaits(ctx, err.Error())
	}
	if mv.Record != nil {
		if err := mv.Record(ctx); err != nil {
			return e.panesMoveWaits(ctx, "the agents store cannot record "+mv.To.Where()+": "+err.Error())
		}
	}
	delete(e.holds, HoldPanes)
	e.clearBlocker(ctx, HoldPanes)
	next := "the daemon restarts there"
	if !mv.Supervised {
		next = "launchd does not run this daemon: start it again by hand (`magnum factory daemon`)"
	}
	e.event(ctx, 0, "panes", registry.PhaseOK, fmt.Sprintf("the factory's panes moved from %s to %s (%s forgot their ids and resume "+
		"by their conversations); %s", mv.From.Where(), mv.To.Where(), textx.Count(int(n), "session", "sessions"), next))
	e.log.Info("the factory's panes moved", "from", mv.From.Where(), "to", mv.To.Where(), "sessions", n)
	if mv.Supervised {
		return ErrPanesMoved
	}
	return panesMovedByHand{}
}

// panesMoveWaits is panesMoveWaitsFor of a wait on something you can act
// on: the old server down, you in a pane, a destination refused, a store
// that fails.
func (e *Engine) panesMoveWaits(ctx context.Context, reason string) error {
	return e.panesMoveWaitsFor(ctx, true, reason)
}

// panesMoveWaitsFor records why the move's try stopped short as its hold's
// reason (HoldPanes), says it in an event when it changes, and makes it a
// NEEDS YOU blocker once the move has waited holdNeedsYou on things you can
// act on (yours). Work in flight is not one: a turn ends by itself, and a
// writer's turn of more than half an hour is ordinary at a switch, so it
// resets that count. A new reason clears a blocker raised, which comes
// again naming the current one, as an infrastructure hold's new cause does
// (copyHolds). It returns nil: a wait is no failure of the tick.
func (e *Engine) panesMoveWaitsFor(ctx context.Context, yours bool, reason string) error {
	if ctx.Err() != nil {
		return nil //nolint:nilerr // the daemon stops: no wait to say
	}
	mv := e.d.PanesMove
	now := e.now()
	h := e.holds[HoldPanes]
	if h == nil {
		h = &Hold{Kind: HoldPanes, Since: now}
		e.holds[HoldPanes] = h
	}
	line := "moving the factory's panes to " + mv.To.Where() + " since " + h.Since.Local().Format("Jan 2 15:04") +
		": nothing new starts; " + reason
	if h.Reason != line {
		h.Reason = line
		e.log.Info("the move of the factory's panes waits", "from", mv.From.Where(), "to", mv.To.Where(), "why", reason)
		e.event(ctx, 0, "panes", registry.PhaseInfo, "the move of the factory's panes from "+terminal.Between(mv.From, mv.To)+
			" waits: "+reason)
		e.clearBlocker(ctx, HoldPanes)
	}
	switch {
	case !yours:
		e.moveNeedsSince = time.Time{}
		return nil
	case e.moveNeedsSince.IsZero():
		e.moveNeedsSince = now
	}
	if now.Sub(e.moveNeedsSince) >= holdNeedsYou {
		e.raiseBlocker(ctx, HoldPanes, "the factory's panes wait to move to "+mv.To.Where()+" since "+h.Since.Local().Format("15:04")+
			": "+reason)
	}
	return nil
}

// paneServerDown reports whether err says that no server runs where the
// panes are: herdr's shape (herdr.NoServer, the bridge's errors' too) or
// the contract's class.
func paneServerDown(err error) bool {
	return herdr.NoServer(err) || errors.Is(err, terminal.ErrNoServer)
}

// startCommand is the command that starts the server of the panes at p:
// herdr's client of its session, which starts its server, or magnum's own
// server of the backend.
func startCommand(p terminal.Endpoint) string {
	if p.BackendName() != terminal.BackendHerdr {
		return "magnum panes up " + p.BackendName()
	}
	if p.Name == "" || p.Name == "default" {
		return "herdr"
	}
	return "herdr --session " + p.Name
}
