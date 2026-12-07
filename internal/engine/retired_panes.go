package engine

// Closing the panes of retired sessions (DECISIONS "A parked session's pane
// is closed at every park and at the restart"): a park, a hard park or an
// agent that went away leaves its session's pane as a shell ("Resume this
// session with: …"), and the next workspace splits a new pane per role.
// Spec 52 closed them only after a fresh start's park, so talkable#11932's
// workspace held 21 panes for 4 live sessions on 2026-10-17. Every park
// that works now closes the panes it retired, a lost session's pane closes
// at the tick that marks it lost, and the reconcile (at the start, then
// every reconcile_interval) closes what is left for every PR with a pane.

import (
	"context"
	"fmt"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// closeRetiredPanes closes, after a park that worked (the idle park, an
// early park, a restart mark's park, a Codex-flagged PR's release, an
// eviction, a failed open's release, a fresh start's park, a stop's park),
// the panes of the PR's retired sessions (closePanes). A parked session
// keeps its conversation, resumed later in a new pane. The sessions a
// restart of the pane server ended that wait to resume in their panes
// (restartLost) wait no more: the park retired the PR's agents, so its next
// round resumes their conversations in new panes (ResumeID), as after any
// park, and their panes close with the rest (dropRestartLost). Otherwise
// the reconcile would resume them in their old panes, after an eviction as
// agents of a PR that holds no slot (the T2 review's P3-3). A fresh
// start's park (parkFresh) ends their wait the same way (closeFreshPanes),
// and so does the move's (parkForMove: endWaitsAndClose).
func (e *Engine) closeRetiredPanes(ctx context.Context, pr store.PR) {
	e.closeParkedPanes(ctx, pr, false)
}

// closeFreshPanes is closeRetiredPanes after a fresh start's park: its
// event says that the round starts the roles anew, since the fresh start
// resumes none of the conversations (the T3 review's P3-4).
func (e *Engine) closeFreshPanes(ctx context.Context, pr store.PR) {
	e.closeParkedPanes(ctx, pr, true)
}

// closeParkedPanes is endWaitsAndClose with the close's failure logged:
// the park that retired the panes held.
func (e *Engine) closeParkedPanes(ctx context.Context, pr store.PR, fresh bool) {
	if err := e.endWaitsAndClose(ctx, pr, fresh); err != nil {
		e.warnUnlessStopped(ctx, err, "close the panes of retired sessions", "pr", pr.ID)
	}
}

// endWaitsAndClose ends the wait of PR pr's sessions a restart of the pane
// server ended (dropRestartLost; fresh after a fresh start's park) and
// closes the PR's retired panes (agents.Manager.CloseRetiredPanes),
// returning the close's error: the move's park holds the move on it
// (parkForMove).
func (e *Engine) endWaitsAndClose(ctx context.Context, pr store.PR, fresh bool) error {
	e.dropRestartLost(ctx, pr, fresh)
	return e.d.Agents.CloseRetiredPanes(ctx, pr)
}

// closePanes closes the panes of PR pr's retired sessions
// (agents.Manager.CloseRetiredPanes: an idle shell no starting or live
// session records; a shell the operator opened is never one). A failure is
// only logged: the park or the loss that retired them held.
func (e *Engine) closePanes(ctx context.Context, pr store.PR) {
	if err := e.d.Agents.CloseRetiredPanes(ctx, pr); err != nil {
		e.warnUnlessStopped(ctx, err, "close the panes of retired sessions", "pr", pr.ID)
	}
}

// dropRestartLost takes the sessions of PR pr a restart of the pane server
// ended that wait to resume in their panes, after a park of the PR that
// worked, and says what becomes of them (evResumeWaits): its next round
// resumes their conversations, or, after a fresh start's park (fresh),
// that round starts the roles anew. With none waiting it says nothing.
func (e *Engine) dropRestartLost(ctx context.Context, pr store.PR, fresh bool) {
	ids := e.takeRestartLost(pr.ID)
	if len(ids) == 0 {
		return
	}
	parked, next := "the PR was parked", "the PR's next round resumes "+textx.Plural(len(ids), "its conversation", "their conversations")
	if fresh {
		parked, next = "the PR was parked for a fresh start", "its round starts the roles anew"
	}
	e.event(ctx, "info", e.prLabelSubject(ctx, pr), evResumeWaits, fmt.Sprintf("%s: %s the pane server's restart ended no "+
		"longer %s in %s; %s", parked, textx.Count(len(ids), "session", "sessions"), textx.Plural(len(ids), "resumes", "resume"),
		textx.Plural(len(ids), "its pane", "their panes"), next), map[string]any{"sessions": ids})
}

// retiredPanesHeld is what dispatch shows (heldReason) for a PR whose
// retired panes are being closed.
const retiredPanesHeld = "the panes of its retired sessions are being closed"

// closePanesJob closes the retired panes of PR prID, whose session the
// tick just marked lost, under the PR's slot-work reservation (closePanes).
// A round, an open, a fix or a whiteboard job holding the PR skips it: its
// setup reuses or replaces the lost pane, and the reconcile closes what is
// left once it let go. While a session a restart of the pane server ended
// waits to resume in its pane (restartWaits), it closes nothing, since that
// pane is one of those shells; the reconcile leaves them the same way
// (closeLeftoverPanesOf) and closes them once nothing waits (the S13 fix
// review's P3-4).
func (e *Engine) closePanesJob(prID int64) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !e.reserveSlotWork(prID, retiredPanesHeld) {
			return nil
		}
		defer e.endEviction(prID)
		if e.restartWaits(prID) {
			e.log.Debug("retired panes stay: a session the pane server's restart ended waits to resume in its pane", "pr", prID)
			return nil
		}
		pr, err := e.st.PRByID(ctx, prID)
		if err != nil {
			return err
		}
		e.closePanes(ctx, pr)
		return nil
	}
}

// closeLostPanes queues closePanesJob for the PR of a session the tick
// marked lost (onObservation).
func (e *Engine) closeLostPanes(prID int64) {
	if e.d.DryRun || e.d.Agents == nil {
		return
	}
	e.enqueueHeavy(fmt.Sprintf("close-panes:%d", prID), e.closePanesJob(prID))
}

// closeLeftoverPanes closes, at every reconcile, the retired panes of every
// PR a session of which records a pane herdr has: one herdr snapshot, one
// query for those PRs, then one sessions query each (agents.Manager.
// CloseRetiredPanesIn), each under the PR's slot-work reservation; a PR a
// round, an open, a fix, a whiteboard job or a park holds is left for the
// next reconcile. A PR with nothing to close records nothing; herdr down
// skips the pass.
func (e *Engine) closeLeftoverPanes(ctx context.Context) {
	if e.d.DryRun || e.d.Agents == nil || e.d.Herdr == nil {
		return
	}
	snap, err := e.d.Herdr.Snapshot(ctx)
	if err != nil {
		e.log.Debug("reconcile: no herdr snapshot; retired panes wait", "err", err)
		return
	}
	ids, err := e.st.PRsWithPanes(ctx, paneIDs(snap))
	if err != nil {
		e.warnUnlessStopped(ctx, err, "reconcile: PRs with panes")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		e.closeLeftoverPanesOf(ctx, id, snap)
	}
}

// closeLeftoverPanesOf is closeLeftoverPanes for one PR. The sessions a
// restart of the pane server ended that still wait (other work held the
// PR: resumePanesJob) resume in their panes first (panes_restart.go), so
// their panes are not closed as retired. One pass: a session that waits
// still (its destination not listed, its place marked gone) is put back,
// and while one does the PR's retired panes stay, since a lost session's
// pane is one and it waits to resume there (the S13 fix review's P3-3).
func (e *Engine) closeLeftoverPanesOf(ctx context.Context, prID int64, snap herdr.Snapshot) {
	if !e.reserveSlotWork(prID, retiredPanesHeld) {
		return
	}
	defer e.endEviction(prID)
	ids := e.takeRestartLost(prID)
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		e.keepRestartLost(prID, ids)
		e.warnUnlessStopped(ctx, err, "reconcile: retired panes", "pr", prID)
		return
	}
	waiting, _ := e.resumeInPanes(ctx, pr, ids, snap) // a pane a session resumed in is recorded live: no retired pane
	if len(waiting) > 0 {
		e.keepRestartLost(prID, waiting)
		return
	}
	if err := e.d.Agents.CloseRetiredPanesIn(ctx, pr, snap); err != nil {
		e.warnUnlessStopped(ctx, err, "reconcile: close the panes of retired sessions", "pr", prID)
	}
}

// paneIDs are the ids of the panes in snap.
func paneIDs(snap herdr.Snapshot) []string {
	out := make([]string, 0, len(snap.Panes))
	for _, p := range snap.Panes {
		out = append(out, p.ID)
	}
	return out
}
