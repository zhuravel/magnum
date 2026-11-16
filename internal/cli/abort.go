package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

// stopKind is `magnum abort` or `magnum ignore`: both hand the daemon a
// request that stops the PR's agents, parks its sessions and frees its slot.
type stopKind struct {
	name, req string
	running   bool // only a PR with a review running or waiting in line is a target (abort)
}

var (
	stopAbort  = stopKind{name: "abort", req: engine.ReqAbort, running: true}
	stopIgnore = stopKind{name: "ignore", req: engine.ReqIgnore}
)

type stopOpts struct {
	timeout time.Duration
	json    bool
	// surface is where the stop was asked, as the factory records its stop
	// of a loop ("screen" from the screens; "" is the CLI).
	surface string
}

// stopTimeout bounds the wait for the daemon: interrupting the agents,
// parking the sessions and releasing a pool slot take a while.
const stopTimeout = 3 * time.Minute

func stopUsage(k stopKind) string { return k.name + " <ref> [--timeout d] [--json]" }

func newAbortCmd(c *Context) *cobra.Command {
	return newStopCmd(c, stopAbort, "kill a PR's running review, or take back a queued one",
		"Kill the running (or paused) review of a PR: the daemon cancels the round, interrupts its agents (ctrl+c), "+
			"marks its runs abandoned (\"aborted by user\"), parks the sessions (conversations stay resumable) and "+
			"hands a pool slot back (a per-PR worktree is kept). A review that waits in line (one `magnum review` "+
			"asked for, or an automatic one) is taken back before it starts: its forced mark and what it asked for "+
			"(fresh sessions, roles, a dry run) go, and nothing else is touched. Either way the PR goes back to "+
			"reviewed, or baseline when it was never reviewed (a merged PR's post-merge review: back to closed), "+
			"and the next push queues it again. A fix loop (`magnum fix`) is stopped too, whether its fixer works (the PR "+
			"stays reviewed meanwhile) or the loop waits for its re-review or next cycle: the fixer is interrupted, its "+
			"slot put back and the loop ended. A whiteboard job (`magnum whiteboard`, or the one after a posted review) is "+
			"stopped the same way: the writer is interrupted, its run abandoned and the slot put back. On a PR the factory "+
			"fixes, its fix loop (in any phase but idle, or whose record does not read) is stopped by the factory daemon, "+
			"which must run (nothing is queued without it), and magnum's abort goes too only for a round of magnum's that is "+
			"not the loop's re-review. Exits 1 when no review of the PR runs or waits and it has no fix loop or whiteboard job.")
}

func newStopCmd(c *Context, k stopKind, short, long string) *cobra.Command {
	o := stopOpts{timeout: stopTimeout}
	cmd := newCommand(groupAct, stopUsage(k), short, long, func(pos []string) int { return runStop(c, k, o, pos) })
	fs := cmd.Flags()
	fs.DurationVar(&o.timeout, "timeout", stopTimeout, "how long to wait for the daemon (0 = no limit)")
	fs.BoolVar(&o.json, "json", false, "print the request outcome as JSON")
	cmd.ValidArgsFunction = completeFirst(c.completePRs)
	return cmd
}

func runStop(c *Context, k stopKind, o stopOpts, pos []string) int {
	switch {
	case len(pos) == 0:
		return actUsage(c, k.name, "which PR?", stopUsage(k))
	case len(pos) > 1:
		return actUsage(c, k.name, "one PR at a time", stopUsage(k))
	}
	if k.req == engine.ReqIgnore {
		if code, refused := refuseInAgentPane(c, k.name); refused {
			return code
		}
	}
	d, err := actNewDeps(c, actFull)
	if err != nil {
		return cmdFail(c, k.name, err)
	}
	defer d.Close()
	ctx, stop := signalContext()
	defer stop()
	return stopMain(ctx, c, d, k, pos[0], o)
}

// abortable are the PR states abort takes a review from: a round running
// (claiming, reviewing, verifying) or paused, and a review waiting in line
// (queued, rereview_pending). A PR in any state with a fix loop is a target
// too (hasFixLoop).
var abortable = []string{store.PRClaiming, store.PRReviewing, store.PRVerifying, store.PRPaused, store.PRQueued, store.PRRereviewPending}

// hasFixLoop reports whether the PR has a fix loop of magnum's in either
// phase: its engine.KVPRFix row exists (an unreadable one too, which the
// daemon's abort clears). The PR stays reviewed while the fixer works, so
// its state alone would refuse the abort that stops the loop. A PR the
// factory fixes is a target by its factory loop too (factoryLoopTarget).
func hasFixLoop(ctx context.Context, st *store.Store, prID int64) bool {
	if st == nil {
		return false
	}
	_, ok, err := st.GetKV(ctx, engine.KVPRFix(prID))
	return ok && err == nil
}

// stopMain hands an abort or ignore of ref to the daemon and waits for it.
// An abort of a PR with no review running or waiting and no fix loop fails
// here, before any request; without a daemon nothing runs, so an abort fails, and an ignore is
// queued for the next start (like mute). On a PR the factory fixes whose
// factory loop is a target (fix_route.go: factoryLoopTarget), the factory's
// stop of its loop goes first (stopFactoryLoop); an owner row that does not
// parse refuses either (fixOwnerOf).
func stopMain(ctx context.Context, c *Context, d *actDeps, k stopKind, ref string, o stopOpts) int {
	t, err := d.resolve(ctx, ref, "", "")
	if err != nil {
		return cmdFail(c, k.name, verbFix(k.name, err))
	}
	label := d.actLabel(t.full(), t.PR.Number)
	owned, err := fixOwnerOf(ctx, d.Store, t.PR.ID)
	if err != nil {
		return cmdFail(c, k.name, fmt.Errorf("%s: %w", label, err))
	}
	if owned {
		if loop, lerr := factoryLoopOf(ctx, d, t); factoryLoopTarget(loop, lerr) {
			return stopFactoryLoop(ctx, c, d, k, t, label, abortsRound(t, loop), o)
		}
	}
	if k.running && !slices.Contains(abortable, t.PR.State) && !hasFixLoop(ctx, d.Store, t.PR.ID) {
		return cmdFail(c, k.name, fmt.Errorf("no review of %s is running or queued (state %s)", label, t.PR.State))
	}
	code, _, err := stopMagnum(ctx, c, d, k, t, label, o, false)
	if err != nil {
		return cmdFail(c, k.name, err)
	}
	return code
}

// stopMagnum sends magnum's daemon the abort or ignore of PR t and waits for
// it, printing its answer (as JSON with o.json, unless half: stopFactoryLoop
// prints the requests of both halves). Its error is a failure not printed
// yet (code 1); view is the request as --json gives it, when one was
// queued. Nothing runs without a daemon: an abort is refused then (the next
// daemon must not act on it); an ignore is queued for its start.
func stopMagnum(ctx context.Context, c *Context, d *actDeps, k stopKind, t actTarget, label string, o stopOpts, half bool) (int, *actRequestJSON, error) {
	rc := d.reqs()
	out, err := rc.send(ctx, k.req, engine.TargetPayload{PRTarget: t.prTarget()}, reqSend{NeedDaemon: k.running})
	switch {
	case errors.Is(err, errNoDaemon):
		return 1, nil, fmt.Errorf("nothing was queued for %s: %w", label, err)
	case err != nil:
		return 1, nil, err
	}
	writeOut := func() {
		if !half {
			_ = writeJSON(c.Stdout, out.view())
		}
	}
	id := out.ID()
	if out.PID == 0 && out.Pending() {
		if o.json {
			writeOut()
		} else {
			out.printNotes(c.Stderr)
			fmt.Fprintf(c.Stderr, "%s %s is queued as request %d and applies when the daemon starts: %s\n", k.name, label, id, actDaemonFix)
		}
		v := out.view()
		return 0, &v, nil
	}
	if !o.json {
		fmt.Fprintf(c.Stderr, "asked the daemon (pid %d) to %s %s (request %d)…\n", out.PID, k.name, label, id)
	}
	if out.Pending() {
		if err := rc.wait(ctx, &out, o.timeout, d.quickPoll()); err != nil && out.Pending() {
			v := out.view()
			return 1, &v, err
		}
	}
	v := out.view()
	if o.json {
		writeOut()
		switch {
		case out.Req.State == store.RequestDone:
			return 0, &v, nil
		case !half: // the JSON says why
			return 1, &v, nil
		case out.Pending():
			return 1, &v, fmt.Errorf("request %d is still running after %s", id, o.timeout)
		}
		return 1, &v, errors.New(out.Result())
	}
	if out.Pending() {
		return 1, &v, fmt.Errorf("request %d is still running after %s (`magnum logs request:%d` follows it)", id, o.timeout, id)
	}
	if half && out.Failed() {
		out.printNotes(c.Stderr)
		return 1, &v, errors.New(out.Result())
	}
	return out.print(c.Stdout, c.Stderr), &v, nil
}
