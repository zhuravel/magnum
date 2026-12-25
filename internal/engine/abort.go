package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Request kinds of `magnum abort` and `magnum ignore` (TargetPayload with a
// PR): see requestAbort.
const (
	ReqAbort  = "abort"
	ReqIgnore = "ignore"
)

// SkipIgnored is the skip_reason `magnum ignore` stores on a muted PR:
// classify keeps it instead of the generic "muted", and the board shows
// such a PR as ignored.
const SkipIgnored = "ignored"

// abortedBy is the error an aborted round's runs carry.
const abortedBy = "aborted by user"

const (
	// abortQuietWait bounds the wait for the PR's agents to stop working
	// after they were interrupted (Park refuses while one works).
	abortQuietWait = 20 * time.Second
	// abortParkTries is how often a stop tries Park while it reports busy
	// (agents.StopParkTries, a pane agent's Close's and the factory's stop
	// of a fix loop's too).
	abortParkTries = agents.StopParkTries
	// abortTimeout bounds a stop that runs after its round's context ended.
	abortTimeout = 3 * time.Minute
)

// keySender is the herdr capability a stop interrupts agents with
// (*herdr.Client has it; a Herdr port without it skips the interrupt, and
// Park then waits for the agents to finish on their own).
type keySender interface {
	AgentSendKeys(ctx context.Context, target string, keys ...string) error
	PaneSendKeys(ctx context.Context, paneID string, keys ...string) error
}

var _ keySender = (*herdr.Client)(nil)

// roundStop is the abort state of a round handle (roundHandle.stop),
// guarded by e.mu.
type roundStop struct {
	ended bool        // the round goroutine is past its round: too late to stop it
	reqs  []stopOrder // abort and ignore requests the round serves when it ends
	// closed: the poll confirmed the PR merged or closed on GitHub while the
	// round ran (stopClosedRound); the round stops as for an abort, with no
	// request to answer.
	closed *closeStop
	// flagged: the PR was flagged for a kind the round runs, through the
	// factory's stack links or by the factory's request, while it ran
	// (stopLinkedRounds, codex_links.go); the round stops as a refused one
	// ends (stopFlagged), with no request to answer.
	flagged *CodexFlag
	// stopping: the reservation is requestAbort's own, a stop (or the take
	// back of a queued review) without a round goroutine, which serves no
	// later request: those are answered at once.
	stopping bool
	// yields: the review, fix and open requests a whiteboard job yields the
	// PR to (yieldWhiteboard), handed back to the request dispatch once the
	// job let go of it (unreserveWhiteboard).
	yields []whiteboardYield
}

// closeStop is why a close stops a round: GitHub's state (MERGED or CLOSED)
// and the confirmations it took (confirmMissing).
type closeStop struct {
	state string
	count int
}

// verb is "merged" or "closed".
func (c closeStop) verb() string {
	if c.state == store.GHMerged {
		return "merged"
	}
	return "closed"
}

// runError is what the runs the stop abandons carry.
func (c closeStop) runError() string { return "stopped: the PR " + c.verb() + " on GitHub" }

// by names the close where an abort names its command (the fix loop's end).
func (c closeStop) by() string {
	if c.state == store.GHMerged {
		return "the PR's merge on GitHub"
	}
	return "the PR's close on GitHub"
}

// stopped heads the round.stopped event: round is the stopped round's
// number (0: none of its runs was active).
func (c closeStop) stopped(round int) string {
	what := "round stopped"
	if round > 0 {
		what = fmt.Sprintf("round %d stopped", round)
	}
	return fmt.Sprintf("%s: the PR %s on GitHub (confirmed %d×)", what, c.verb(), c.count)
}

// stopClosedRound marks the PR's round, which the poll just found merged or
// closed on GitHub (confirmMissing), to stop as `magnum abort` stops one
// (afterRound serves it) and returns the cancel that stops it, or nil when
// there is nothing to stop: no round (an open's restore, a fix job and an
// abort's own stop are none; a whiteboard job stops, its whiteboard of a
// closed PR has no reader), a round past its end or past its pipeline
// (roundHandle.returned: its review posted or not), and a round someone asked
// for (roundHandle.asked: forced, a review request's, a post-merge review),
// which runs on as before. The caller cancels once it recorded the
// close, so the events read in order.
func (e *Engine) stopClosedRound(prID int64, c closeStop) context.CancelFunc {
	e.mu.Lock()
	defer e.mu.Unlock()
	h, held := e.rounds[prID]
	if !held || h.open || h.fix || h.asked || h.stop.ended || h.stop.stopping || h.returned {
		return nil
	}
	if h.stop.closed == nil {
		h.stop.closed = &c
	}
	return h.cancel
}

// stopOrder is one abort (ignore=false) or ignore request; fix: the
// factory's abort, which names its fix (fix_factory.go).
type stopOrder struct {
	id     int64
	ignore bool
	fix    bool
}

// requestAbort handles `magnum abort` (ignore=false) and `magnum ignore`.
//
// abort kills the PR's running review round: its context is cancelled and,
// once the round goroutine is back (still holding the PR's reservation, so
// nothing else touches the slot), stopPR interrupts the agents, abandons the
// runs, parks the sessions, hands a pool slot back (a per-PR worktree is
// kept) and puts the PR in reviewed (it has a reviewed head) or baseline. A
// paused round is stopped the same way. A review that waits in line (queued
// or rereview_pending: forced by `magnum review`, or automatic) is taken back
// before it starts (dropQueued). A PR with no review running or waiting is an
// error.
//
// ignore does the same when a round runs, and also mutes the PR with
// skip_reason "ignored" (state ineligible), so the daemon never queues it
// again until `magnum unmute`; without a round it stops the PR under a
// reservation of its own (like `magnum open`).
func (e *Engine) requestAbort(ctx context.Context, id int64, p TargetPayload, ignore bool) {
	repo, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		e.complete(ctx, id, err, "")
		return
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	verb := map[bool]string{false: "abort", true: "ignore"}[ignore]
	if p.FixRef != nil { // fix_factory.go: the factory's abort stops only the round of its own fix
		e.requestFactoryAbort(ctx, id, repo, pr, *p.FixRef, ignore)
		return
	}

	if e.stopHeld(ctx, id, repo, pr, ignore, nil) {
		return
	}

	// A round's state without its round, or a round paused mid-way: stopped
	// as a running one is. A review waiting in line is taken back.
	stale := slices.Contains(store.InFlightStates, pr.State) || pr.State == store.PRPaused
	queued := pr.State == store.PRQueued || pr.State == store.PRRereviewPending
	switch {
	case !ignore && !stale && !queued:
		if !e.abortFixLoop(ctx, id, repo, pr) { // a loop between its steps (fix_settle.go)
			e.complete(ctx, id, fmt.Errorf("no review of %s is running or queued (state %s)", label, pr.State), "")
		}
		return
	case e.d.DryRun:
		e.rec.Record(ctx, prSubject(repo, pr.Number), verb, "stop the PR's agents, park its sessions and hand back its slot")
		e.complete(ctx, id, nil, fmt.Sprintf("dry run: would %s %s", verb, label))
		return
	}
	rctx, cancel := context.WithCancel(ctx)
	if !e.reserve(pr.ID, &roundHandle{cancel: cancel, stop: roundStop{stopping: true}}) {
		cancel()
		e.complete(ctx, id, fmt.Errorf("%s: %s; run `magnum %s %s` again shortly", label, e.heldReason(pr.ID), verb, label), "")
		return
	}
	if queued && !ignore {
		res, err := e.dropQueued(ctx, repo, pr, "magnum abort")
		if err == nil {
			if note := e.endFixLoop(ctx, repo, pr, "magnum abort"); note != "" { // the loop's re-review taken back
				res += "; " + note
			}
			// A fixer's run no loop backs ends too: the morning list's
			// action for it is this abort (fix_drained.go, C12).
			switch note, oerr := e.endOrphanFixRunsHeld(ctx, repo, pr); {
			case oerr != nil:
				res += "; the fixer's runs no loop backs did not end: " + oerr.Error()
			case note != "":
				res += "; " + note
			}
		}
		e.unreserve(pr.ID)
		cancel()
		e.complete(ctx, id, err, res)
		return
	}
	e.stopReserved(rctx, id, repo, pr, ignore, false)
}

// stopReserved stops pr, whose round's state stays without its round or
// whose round paused mid-way, under the reservation the caller took for
// the stop (rctx, its context): on a goroutine of its own, which drops the
// reservation, stopPR stops it as a running round is, and the stop
// request id (an ignore with ignore; fix: the factory's abort) hears the
// outcome (serveStop).
func (e *Engine) stopReserved(rctx context.Context, id int64, repo store.Repo, pr store.PR, ignore, fix bool) {
	verb := map[bool]string{false: "abort", true: "ignore"}[ignore]
	e.mu.Lock()
	e.inflight[id] = true
	e.mu.Unlock()
	orders := []stopOrder{{id: id, ignore: ignore, fix: fix}}
	e.roundWG.Go(func() {
		defer e.unreserve(pr.ID)
		e.safely(rctx, verb, prSubject(repo, pr.Number), func() { e.serveStop(rctx, pr.ID, orders, false) },
			func(ctx context.Context, msg string) { e.stopsPanicked(ctx, orders, msg) })
	})
}

// stopHeld serves the stop request id (an abort, or an ignore) of a PR that
// a reservation holds, and reports whether one did: a running round or fix
// job gets the order (its context is cancelled; the round's afterRound or
// the fix job's stopFix completes the request), and anything else holding
// the PR (an open, a round already ending, an earlier stop) answers that
// the stop should be asked again shortly. fix is the factory's abort's fix
// (nil: the operator's stop, which stops any round): it stops only a round
// whose request carried that same fix, read under the lock its order goes
// in with, so a round that ended meanwhile and whatever took the PR after
// it (a whiteboard writer) run on, and the request is refused, saying so.
func (e *Engine) stopHeld(ctx context.Context, id int64, repo store.Repo, pr store.PR, ignore bool, fix *fixwork.FixRef) bool {
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	verb := map[bool]string{false: "abort", true: "ignore"}[ignore]
	e.mu.Lock()
	h, held := e.rounds[pr.ID]
	switch {
	case held && fix != nil && (h.fixRef == nil || *h.fixRef != *fix):
		e.mu.Unlock()
		e.complete(ctx, id, fmt.Errorf("%s: the round in flight is not %s: it runs on", label, factoryReReviewWords(*fix)), "")
		return true
	case held && !h.open && !h.stop.ended && !h.stop.stopping:
		h.stop.reqs = append(h.stop.reqs, stopOrder{id: id, ignore: ignore, fix: fix != nil})
		e.inflight[id] = true
		cancel, what := h.cancel, "the running review"
		if h.fix {
			what = "the fixer" // the fix job serves the order (fix.go)
		}
		if h.whiteboard {
			what = "the whiteboard writer" // the whiteboard job serves the order (whiteboard.go)
		}
		e.mu.Unlock()
		cancel()
		e.event(ctx, "info", prSubject(repo, pr.Number), "pr.abort_requested", fmt.Sprintf("magnum %s: stopping %s", verb, what), nil)
		return true
	case held:
		why := "its round is ending"
		switch {
		case h.open:
			why = "a `magnum open` restore is in progress"
		case h.stop.stopping:
			why = "an earlier abort or ignore is stopping it"
		}
		e.mu.Unlock()
		e.complete(ctx, id, fmt.Errorf("%s: %s; run `magnum %s %s` again shortly", label, why, verb, label), "")
		return true
	}
	e.mu.Unlock()
	return false
}

// stopsPanicked fails the stop requests of orders (magnum abort / ignore)
// that a panic left in flight: they leave the in-flight set, and their CLI
// hears why, rather than waiting for an answer that never comes.
func (e *Engine) stopsPanicked(ctx context.Context, orders []stopOrder, msg string) {
	for _, o := range orders {
		e.mu.Lock()
		open := e.inflight[o.id]
		delete(e.inflight, o.id)
		e.mu.Unlock()
		if open {
			e.complete(ctx, o.id, fmt.Errorf("the stop panicked: %s", msg), "")
		}
	}
}

// roundStops are the stop requests the PR's round holds (roundStop.reqs).
func (e *Engine) roundStops(prID int64) []stopOrder {
	e.mu.Lock()
	defer e.mu.Unlock()
	if h := e.rounds[prID]; h != nil {
		return slices.Clone(h.stop.reqs)
	}
	return nil
}

// dropQueued takes back a review that waits in line, before any of it ran:
// the PR leaves the line for reviewed or baseline (a merged PR's post-merge
// review: closed, released after a fresh close grace), its forced mark goes
// and so does what the request asked for this round (fresh sessions, a dry
// run, on-request roles), while its agents, sessions and slot are left as they
// are: nothing started, and a person may be working in its panes. A --as
// identity switch stays, as `magnum review --as` documents it for good. The
// caller holds the PR's reservation, so no round claims it meanwhile; by
// is who takes it back, which fix.factory_round names when the review was
// the factory's re-review of its fix (endFixRef).
func (e *Engine) dropQueued(ctx context.Context, repo store.Repo, pr store.PR, by string) (string, error) {
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	to, err := e.settleStopped(ctx, pr, false)
	if err != nil {
		return "", err
	}
	if to == "" {
		return "", fmt.Errorf("%s moved on meanwhile; `magnum status %s` says where it is", label, label)
	}
	e.endFixRef(ctx, repo, pr, pipeline.OutcomeStopped, by) // fix_factory.go
	e.delKV(ctx, store.KVPRDryRun(pr.ID), store.KVPRFresh(pr.ID), kvPRFreshParkBusy(pr.ID), kvPRReloadQuit(pr.ID), kvPRRedecide(pr.ID), store.KVPRGate(pr.ID), KVPRWait(pr.ID), kvPRFallbackDue(pr.ID))
	e.clearRequested(ctx, pr.ID)
	what := "queued review"
	if pr.Forced {
		what = "forced review"
	}
	res := fmt.Sprintf("took back the %s of %s before it started: PR %s", what, label, to)
	if note := e.stopCompletion(ctx, repo, pr); note != "" { // complete.go: no later pass queues it again
		res += ", " + note
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.aborted", res, map[string]any{"queued": true, "forced": pr.Forced, "state": to, "by": stoppedBy(by == factoryAbortBy)})
	return res, nil
}

// afterRound runs at the end of a round goroutine, before it drops the PR's
// reservation: when abort or ignore requests arrived meanwhile, the PR is
// stopped (stopPR) and the requests are completed; a round the PR's close
// on GitHub stopped (stopClosedRound), and no request did, is stopped the
// same way, with its own event; and a round its PR's flag stopped
// (stopLinkedRounds), and nothing else did, ends as a refused round does
// (stopFlagged).
func (e *Engine) afterRound(ctx context.Context, prID int64) {
	e.mu.Lock()
	var orders []stopOrder
	var closed *closeStop
	var flagged *CodexFlag
	if h := e.rounds[prID]; h != nil {
		h.stop.ended = true
		orders, closed, flagged = h.stop.reqs, h.stop.closed, h.stop.flagged
	}
	e.mu.Unlock()
	if len(orders) == 0 && closed == nil && flagged == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	if len(orders) == 0 && closed == nil {
		e.stopFlagged(ctx, prID, *flagged) // codex_links.go: its round.stopped event says what happened
		return
	}
	if len(orders) == 0 {
		_, _ = e.stopPR(ctx, prID, false, false, true, closed) // its round.stopped event says what happened
		return
	}
	e.serveStop(ctx, prID, orders, true)
}

// serveStop stops the PR for orders and completes them with the outcome.
func (e *Engine) serveStop(ctx context.Context, prID int64, orders []stopOrder, roundRan bool) {
	ignore := slices.ContainsFunc(orders, func(o stopOrder) bool { return o.ignore })
	factory := !slices.ContainsFunc(orders, func(o stopOrder) bool { return !o.fix }) // the factory's abort alone
	res, err := e.stopPR(ctx, prID, ignore, factory, roundRan, nil)
	if ctx.Err() != nil && !roundRan {
		// Daemon shutdown: the requests stay pending for the next start.
		e.mu.Lock()
		for _, o := range orders {
			delete(e.inflight, o.id)
		}
		e.mu.Unlock()
		return
	}
	fctx := context.WithoutCancel(ctx)
	for _, o := range orders {
		e.complete(fctx, o.id, err, res)
		e.mu.Lock()
		delete(e.inflight, o.id)
		e.mu.Unlock()
	}
}

// stopPR ends whatever the PR's agents do and hands its resources back:
// working agents are interrupted (ctrl+c twice) and shell role panes get
// ctrl+c, active runs are abandoned ("aborted by user"), the sessions are
// parked (conversations stay resumable), the slot goes back to held and a
// pool slot is released (a per-PR worktree is kept; a pinned slot stays),
// and the PR moves to reviewed or baseline (ignore: ineligible, muted, with
// skip_reason "ignored"). closed is set when the PR's close on GitHub
// stopped its round (stopClosedRound): the PR stays closed, the runs carry
// the close, a pool slot is released as merged or closed (cleanup's
// reasons) and the event is round.stopped with the outcome closed, not
// pr.aborted. factory: the factory's abort of its own re-review alone asked
// for the stop, which the round's fix.factory_round names (endFixRef). The
// caller holds the PR's reservation. The result says what happened; the
// error is set when a step left something behind (the steps after it still
// ran).
func (e *Engine) stopPR(ctx context.Context, prID int64, ignore, factory, roundRan bool, closed *closeStop) (string, error) {
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		return "", err
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return "", err
	}
	w := e.cfg.WatchFor(repo.FullName())
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	subject := prSubject(repo, pr.Number)

	if !roundRan && slices.Contains(closingStates, pr.State) {
		// Closed: cleanup owns its slot and sessions; ignore only mutes it.
		if _, err := e.settleStopped(ctx, pr, ignore); err != nil {
			return "", err
		}
		// The factory's re-review a closed PR still kept ends with the
		// close: no round of it runs on a closed PR (fix_factory.go).
		e.endFixRef(ctx, repo, pr, pipeline.OutcomeClosed, "magnum "+map[bool]string{false: "abort", true: "ignore"}[ignore])
		res := fmt.Sprintf("ignored %s (%s: muted only, cleanup releases it)", label, pr.State)
		e.event(ctx, "info", subject, "pr.ignored", res, nil)
		return res, nil
	}

	var done []string
	var problems []error
	runErr, releaseAs, by := abortedBy, "aborted", "magnum "+map[bool]string{false: "abort", true: "ignore"}[ignore]
	round := 0
	switch {
	case closed != nil:
		runErr, releaseAs, by = closed.runError(), closed.verb(), closed.by()
		round = e.activeRound(ctx, pr.ID) // read before the runs are abandoned
	case roundRan:
		done = append(done, "round stopped")
	}
	if n := e.interruptPR(ctx, pr, w); n > 0 {
		done = append(done, fmt.Sprintf("%d %s interrupted", n, textx.Plural(n, "agent", "agents")))
		if !e.waitAgentsQuiet(ctx, pr.ID) {
			e.log.Info("agents still working after the interrupt", "subject", subject)
		}
	}
	if n := e.abandonRuns(ctx, pr.ID, runErr); n > 0 {
		done = append(done, fmt.Sprintf("%d %s abandoned", n, textx.Plural(n, "run", "runs")))
	}
	parked := true
	if err := e.parkForStop(ctx, pr); err != nil {
		parked = false
		problems = append(problems, fmt.Errorf("sessions not parked: %w", err))
	} else if e.d.Agents != nil {
		done = append(done, "sessions parked")
	}

	// An abort or an ignore stops the head's completion that waits or runs
	// (a close only drops the one that waits), before the PR leaves the
	// line: an auto-approval pass in between would queue it again.
	stoppedCompletion := ""
	if closed == nil {
		stoppedCompletion = e.stopCompletion(ctx, repo, pr) // complete.go
	}
	to, err := e.settleStopped(ctx, pr, ignore)
	switch {
	case err != nil:
		problems = append(problems, err)
	case to != "":
		done = append(done, "PR "+to)
	}
	if stoppedCompletion != "" {
		done = append(done, stoppedCompletion)
	}
	fixOutcome, fixBy := pipeline.OutcomeStopped, by
	switch {
	case closed != nil:
		fixOutcome = pipeline.OutcomeClosed
	case factory:
		fixBy = factoryAbortBy
	}
	e.endFixRef(ctx, repo, pr, fixOutcome, fixBy) // fix_factory.go: the factory's re-review this round was
	e.delKV(ctx, store.KVPRDryRun(pr.ID), store.KVPRFresh(pr.ID), kvPRFreshParkBusy(pr.ID), kvPRReloadQuit(pr.ID), kvPRRedecide(pr.ID), store.KVPRGate(pr.ID),
		kvPRGateReason(pr.ID), KVPRWait(pr.ID), kvPRFallbackDue(pr.ID))
	e.clearRequested(ctx, pr.ID)
	if note := e.endFixLoop(ctx, repo, pr, by); note != "" {
		done = append(done, note) // the loop whose re-review this was
	}

	if note, err := e.handBack(ctx, repo, pr, parked, label, releaseAs); err != nil {
		problems = append(problems, err)
	} else if note != "" {
		done = append(done, note)
	}

	what, kind := "aborted", "pr.aborted"
	if ignore {
		what, kind = "ignored", "pr.ignored"
	}
	res := what + " " + label
	data := map[string]any{"round_ran": roundRan, "parked": parked, "state": to}
	if closed == nil {
		data["by"] = stoppedBy(factory)
	}
	if len(done) > 0 {
		res += ": " + strings.Join(done, ", ")
	}
	if closed != nil {
		kind, res = "round.stopped", closed.stopped(round)
		if len(done) > 0 {
			res += "; " + strings.Join(done, ", ")
		}
		data["outcome"], data["round"], data["gh_state"], data["confirmed"] = pipeline.OutcomeClosed, round, closed.state, closed.count
	}
	if ignore {
		res += "; muted until `magnum unmute " + label + "`"
	}
	perr := errors.Join(problems...)
	level := "info"
	if perr != nil {
		level = "warn"
		res += "; " + perr.Error()
	}
	e.event(ctx, level, subject, kind, res, data)
	if perr != nil {
		return "", errors.New(res)
	}
	return res, nil
}

// stoppedBy is who asked for a stop, for the data of pr.aborted and
// pr.ignored.
func stoppedBy(factory bool) string {
	if factory {
		return incidents.ByFactory
	}
	return incidents.ByPerson
}

// interruptPR interrupts the PR's live sessions: an agent herdr shows
// working or blocked gets ctrl+c twice, a second apart (an idle one is left
// alone: ctrl+c twice would quit it), and a shell role's pane gets ctrl+c.
// It returns how many sessions it sent keys to.
func (e *Engine) interruptPR(ctx context.Context, pr store.PR, w *config.Watch) int {
	return e.interruptSessions(ctx, pr, w, "")
}

// interruptSessions is interruptPR for the sessions of role ("" = every
// role's): the fix job interrupts its fixer alone.
func (e *Engine) interruptSessions(ctx context.Context, pr store.PR, w *config.Watch, role string) int {
	if e.d.Herdr == nil {
		return 0
	}
	keys, ok := e.d.Herdr.(keySender)
	if !ok {
		return 0
	}
	sessions, err := e.st.SessionsByPR(ctx, pr.ID)
	if err != nil {
		e.log.Warn("stop: sessions", "pr", pr.ID, "err", err)
		return 0
	}
	snap, err := e.d.Herdr.Snapshot(ctx)
	if err != nil {
		e.log.Warn("stop: herdr snapshot", "pr", pr.ID, "err", err)
		return 0
	}
	n := 0
	for _, s := range sessions {
		if s.State != store.SessionLive && s.State != store.SessionStarting || role != "" && s.Role != role {
			continue
		}
		pane := deref(s.HerdrPaneID)
		if a, ok := sessionAgent(snap, s); ok {
			if a.AgentStatus != herdr.StatusWorking && a.AgentStatus != herdr.StatusBlocked {
				continue
			}
			target := deref(s.AgentName)
			if target == "" {
				target = a.PaneID
			}
			var err error
			for i := range 2 {
				if i > 0 {
					_ = e.d.Sleep(ctx, time.Second)
				}
				if err = keys.AgentSendKeys(ctx, target, "ctrl+c"); err != nil {
					break
				}
			}
			if err != nil {
				e.log.Warn("stop: interrupt", "pr", pr.ID, "role", s.Role, "err", err)
				continue
			}
			n++
			continue
		}
		if pane == "" || !e.shellSession(w, s) {
			continue
		}
		if err := keys.PaneSendKeys(ctx, pane, "ctrl+c"); err != nil {
			e.log.Warn("stop: interrupt", "pr", pr.ID, "role", s.Role, "err", err)
			continue
		}
		n++
	}
	return n
}

// shellSession reports whether s is a shell role's pane (no agent).
func (e *Engine) shellSession(w *config.Watch, s store.Session) bool {
	if deref(s.AgentKind) == config.KindShell {
		return true
	}
	r, ok := e.cfg.RoleByNameOrAlias(w, s.Role)
	return ok && r.IsShell()
}

// sessionAgent is the herdr agent of a session: by agent name, else by pane.
func sessionAgent(snap herdr.Snapshot, s store.Session) (herdr.AgentInfo, bool) {
	name, pane := deref(s.AgentName), deref(s.HerdrPaneID)
	for _, a := range snap.Agents {
		if (name != "" && a.Name == name) || (pane != "" && a.PaneID == pane) {
			return a, true
		}
	}
	return herdr.AgentInfo{}, false
}

// waitAgentsQuiet waits up to abortQuietWait (a check a second) for no
// agent of the PR to be working or blocked; it reports whether that
// happened.
func (e *Engine) waitAgentsQuiet(ctx context.Context, prID int64) bool {
	return e.waitAgentsQuietFor(ctx, prID, abortQuietWait)
}

// waitAgentsQuietFor is waitAgentsQuiet bounded by wait, not abortQuietWait
// (agents.WaitQuiet).
func (e *Engine) waitAgentsQuietFor(ctx context.Context, prID int64, wait time.Duration) bool {
	return agents.WaitQuiet(ctx, wait, func(ctx context.Context) bool { return e.agentsQuiet(ctx, prID) }, e.d.Sleep)
}

// agentsQuiet reports whether no live session of the PR has an agent herdr
// shows working or blocked (agents.AtRest; an unreadable snapshot counts as
// not quiet).
func (e *Engine) agentsQuiet(ctx context.Context, prID int64) bool {
	sessions, err := e.st.SessionsByPR(ctx, prID)
	if err != nil {
		return false
	}
	snap, err := e.d.Herdr.Snapshot(ctx)
	if err != nil {
		return false
	}
	return agents.AtRest(snap, sessions)
}

// activeRuns are the run states a stop abandons.
var activeRuns = []string{store.RunPending, store.RunSubmitted, store.RunWorking, store.RunEnded}

// activeRound is the number of the round the PR's active runs belong to
// (the highest; 0 when none is active or they cannot be read).
func (e *Engine) activeRound(ctx context.Context, prID int64) int {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		return 0
	}
	round := 0
	for _, r := range runs {
		if slices.Contains(activeRuns, r.State) {
			round = max(round, r.Round)
		}
	}
	return round
}

// abandonRuns marks the PR's active runs (pending, submitted, working,
// ended) abandoned with why ("aborted by user" for an abort) and returns
// how many it marked.
func (e *Engine) abandonRuns(ctx context.Context, prID int64, why string) int {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		e.log.Warn("stop: runs", "pr", prID, "err", err)
		return 0
	}
	now := e.now()
	n := 0
	for _, r := range runs {
		if !slices.Contains(activeRuns, r.State) {
			continue
		}
		err := e.st.TransitionRun(ctx, r.ID, activeRuns, store.RunAbandoned, func(u *store.RunUpdate) {
			u.Set("error", why)
			u.Set("ended_at", now)
		})
		switch {
		case err == nil:
			n++
		case !errors.Is(err, store.ErrConflict):
			e.log.Warn("stop: abandon run", "run", r.ID, "err", err)
		}
	}
	return n
}

// parkForStop parks the PR's sessions, retrying while Park reports an agent
// still busy; the last try parks hard (agents.Manager.ParkHard), so an
// agent that stays in its pane through ctrl+c and its exit keys has that
// pane closed rather than holding the stop's slot; a park that worked, plain
// or hard, closes the panes of the sessions it retired too
// (closeRetiredPanes).
func (e *Engine) parkForStop(ctx context.Context, pr store.PR) error {
	if e.d.Agents == nil {
		return nil
	}
	var err error
	for try := 1; try <= abortParkTries; try++ {
		park := e.d.Agents.Park
		if try == abortParkTries {
			park = e.d.Agents.ParkHard
		}
		if err = park(ctx, pr); err == nil {
			e.closeRetiredPanes(ctx, pr) // retired_panes.go, as after every park that worked
		}
		if err == nil || !errors.Is(err, agents.ErrBusy) || try == abortParkTries {
			break
		}
		if e.d.Sleep(ctx, 2*time.Second) != nil {
			break
		}
	}
	return err
}

// abortFrom are the states an aborted PR leaves for reviewed or baseline:
// a round's, and the ones its result may have put the PR in meanwhile (back
// in line, paused). needs_attention stays: it is for a human.
var abortFrom = []string{store.PRClaiming, store.PRReviewing, store.PRVerifying, store.PRPaused,
	store.PRQueued, store.PRRereviewPending}

// ignoreFrom are the states an ignored PR leaves for ineligible.
var ignoreFrom = []string{store.PRBaseline, store.PRIneligible, store.PRQueued, store.PRClaiming,
	store.PRReviewing, store.PRVerifying, store.PRReviewed, store.PRRereviewPending, store.PRPaused,
	store.PRNeedsAttention}

// settleStopped moves a stopped PR out of line: reviewed when it has a
// reviewed head, else baseline (ignore: ineligible, muted, skip_reason
// "ignored"); a merged PR (its post-merge round) goes back to closed, muted
// too for ignore, and is released after a fresh close grace. It returns the
// state it set ("" when the PR was elsewhere: an abort leaves a PR that
// needs attention, is reviewed or closed alone).
func (e *Engine) settleStopped(ctx context.Context, pr store.PR, ignore bool) (string, error) {
	to, from := store.PRBaseline, abortFrom
	if deref(pr.ReviewedSHA) != "" {
		to = store.PRReviewed
	}
	if ignore {
		to, from = store.PRIneligible, ignoreFrom
	}
	cur, err := e.st.PRByID(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	merged := postMerge(cur)
	if merged {
		to = store.PRClosed
	}
	set := func(u *store.PRUpdate) {
		u.Set("forced", false)
		u.Set("attempts", 0)
		u.Set("next_attempt_at", nil)
		u.Set("next_eligible_at", nil)
		u.Set("last_error", nil)
		if ignore {
			u.Set("muted", true)
			u.Set("skip_reason", SkipIgnored)
		}
		if merged {
			u.Set("release_after", e.releaseAfter())
		}
	}
	if !slices.Contains(from, cur.State) {
		if !ignore {
			return "", nil
		}
		// Closing: mute it all the same, so a reopened PR stays ignored.
		return "", e.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) {
			u.Set("muted", true)
			u.Set("skip_reason", SkipIgnored)
		})
	}
	if err := e.st.TransitionPR(ctx, pr.ID, []string{cur.State}, to, set); err != nil {
		return "", fmt.Errorf("PR %s → %s: %w", cur.State, to, err)
	}
	return to, nil
}

// handBack returns a stopped PR's slot: claimed or busy back to held, then a
// pool slot is released with reason (sessions parked, nothing pinned) while
// a per-PR worktree is kept. It returns what it did for the result.
func (e *Engine) handBack(ctx context.Context, repo store.Repo, pr store.PR, parked bool, label, reason string) (string, error) {
	slot, has, err := e.slotOf(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	if !has {
		return "", nil
	}
	if err := e.st.TransitionSlot(ctx, slot.ID, []string{store.SlotClaimed, store.SlotBusy}, store.SlotHeld, nil); err == nil {
		slot.State = store.SlotHeld
	} else if !errors.Is(err, store.ErrConflict) {
		return "", fmt.Errorf("slot %s to held: %w", slot.Name, err)
	}
	cur, err := e.st.PRByID(ctx, pr.ID)
	if err == nil {
		pr = cur
	}
	pool := e.cfg.PoolFor(repo.FullName())
	switch {
	case slot.Kind != store.SlotKindPool:
		return "worktree " + slot.Name + " kept", nil
	case pr.Pinned || slot.Pinned || slot.HoldReason != nil:
		return "slot " + slot.Name + " kept: pinned (magnum unpin)", nil
	case !parked:
		return "slot " + slot.Name + " kept until its sessions are parked", nil
	case slot.State != store.SlotHeld:
		return fmt.Sprintf("slot %s kept (%s)", slot.Name, slot.State), nil
	case pool == nil || e.d.Slots == nil:
		return "slot " + slot.Name + " kept: no pool for " + repo.FullName(), nil
	}
	if err := e.releaseSlot(ctx, slot, *pool, reason); err != nil {
		e.event(ctx, "warn", "slot:"+slot.Name, "slot.release_failed", err.Error(), nil)
		return "", fmt.Errorf("release %s: %w", slot.Name, err)
	}
	e.event(ctx, "info", "slot:"+slot.Name, "slot.released", slot.Name+" handed back: "+label+" was stopped", nil)
	return "slot " + slot.Name + " released", nil
}
