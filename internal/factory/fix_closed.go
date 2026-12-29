package factory

// The end of a fix loop whose PR merged or closed while it worked
// (DECISIONS "A fix loop at work ends when its PR merges or closes"). Each
// pass of the lane reads the PRs of its loops at work in magnum's registry
// first (Magnum.PRStates, as payFixDebts reads the reserved checkouts'),
// and ends the loops of the closed ones as your stop ends one (cutLoop):
// the fixer interrupted and parked, the local round cancelled, a re-review
// asked of magnum taken back, the checkout let go with its unpushed commits
// kept. Unlike your stop it holds no autofix (a closed PR may open again),
// says fix.ended with why, and nothing of it waits on you.

import (
	"context"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// closedPRWhy is why the fix work of a PR in GitHub's state ghState ends,
// "" for an open PR and one magnum's registry does not have.
func closedPRWhy(ghState string) string {
	switch ghState {
	case store.GHMerged:
		return "the PR merged"
	case store.GHClosed:
		return "the PR closed"
	}
	return ""
}

// endsWithPR reports whether the lane ends PR work w's loop itself once its
// PR merged or closed (endClosedLoops): a loop in fixing, in its local
// review or in magnum's re-review. The push of a merge held for you
// (pushing) ends by its own job, which reads the PR (heldPushEnd); a queued
// fix is dropped at its start, and a held one goes idle (healClosedHeld).
func (e *Engine) endsWithPR(w registry.PRWork) bool {
	if e.d.Fixes == nil || e.d.Runtime == nil || e.d.Magnum == nil {
		return false // no lane runs, or none that knows the PR's state
	}
	return w.Phase == registry.PRWorkFixing || w.Phase == registry.PRWorkLocalReview || w.Phase == registry.PRWorkReviewing
}

// endClosedLoops ends the loops among loops, the lane's loops at work, whose
// PR merged or closed as magnum's registry says, and returns the others,
// which the pass tends. A loop whose end waits (its fixer still at work) is
// not tended: its run was cut, which would read as the fixer's failure. A
// read that fails ends none, and tends none whose stop is owed (stopOwed). A
// PR open again owes no stop.
func (e *Engine) endClosedLoops(ctx context.Context, loops []registry.PRWork) []registry.PRWork {
	var refs []PRRef
	for _, w := range loops {
		if e.endsWithPR(w) {
			refs = append(refs, PRRef{Repo: w.Repo, Number: w.Number})
		}
	}
	if len(refs) == 0 {
		return loops
	}
	states, err := e.d.Magnum.PRStates(ctx, refs)
	if err != nil {
		e.log.Warn("fix lane: read the PRs of the loops at work in magnum's registry", "err", err)
		return slices.DeleteFunc(slices.Clone(loops), func(w registry.PRWork) bool { return e.stopOwed(w.ID) })
	}
	open := make([]registry.PRWork, 0, len(loops))
	for _, w := range loops {
		why := closedPRWhy(states[PRRef{Repo: w.Repo, Number: w.Number}].GHState)
		if why == "" || !e.endsWithPR(w) {
			e.clearStopDebt(w.ID)
			open = append(open, w)
			continue
		}
		e.endClosedLoop(ctx, w, why)
	}
	return open
}

// endClosedLoop ends PR work w's loop because its PR merged or closed (why).
// Its fixer is parked, one at work interrupted first (Runtime.StopFixer);
// you in its pane between two turns are left there, and the park is owed as
// at any end of a loop (owePark). While a run of it is in flight the
// interrupt comes also with you in its pane (rowAtWork answers the run
// before it looks for you): its commits are kept, and its session can be
// resumed. A fixer still at work after the interrupt keeps the loop: the
// stop is tried again after claimBackoff, as a release debt of its checkout
// (releaseDebt.stop), which alerts once it lasted releaseAlertAfter (oweFix).
func (e *Engine) endClosedLoop(ctx context.Context, w registry.PRWork, why string) {
	e.claimMu.Lock()
	d := e.fixDebts[w.ID]
	e.claimMu.Unlock()
	if d != nil && e.now().Before(d.next) {
		return
	}
	left := e.parkLeft(ctx, w, config.Role{}, nil)
	if left.wait != "" && left.wait != startWaitYourPane {
		left = leftPark{}
		if err := e.d.Runtime.StopFixer(ctx, w.ID, why); err != nil {
			e.oweFix(ctx, w, e.fixCheckoutOf(ctx, w.ID), fmt.Errorf("%s, and its fixer could not be parked, so its loop is stopped again: %w", why, err))
			e.claimMu.Lock()
			e.fixDebts[w.ID].stop = true
			e.claimMu.Unlock()
			return
		}
	}
	cut, err := e.cutLoop(ctx, w, loopCut{ended: "ended", cycle: cycleEndLoop, why: why, release: why, left: left})
	if err != nil {
		e.log.Warn("fix lane: end the loop of a closed PR", "work", w.ID, "err", err)
		return
	}
	what := fmt.Sprintf("%s: the fix loop ends: %s (%s, cycle %d of %d)", workKey(w), why, w.Phase, w.Cycle, w.Cap)
	if cut.tookBack {
		what += "; " + takenBackWords
	}
	what += cut.laterWords(w) + keptClause(cut.kept)
	e.event(ctx, w.TaskID, "fix.ended", registry.PhaseInfo, what)
}

// stopOwed reports whether the stop of PR work id's loop is owed
// (endClosedLoop): its fixer's run was cut, and nothing tends the loop.
func (e *Engine) stopOwed(id int64) bool {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	d := e.fixDebts[id]
	return d != nil && d.stop
}

// clearStopDebt forgets the stop PR work id's loop owes, once the loop ended
// or its PR is open again.
func (e *Engine) clearStopDebt(id int64) {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	if d := e.fixDebts[id]; d != nil && d.stop {
		delete(e.fixDebts, id)
	}
}

// fixCheckoutOf names the checkout PR work id holds, "" for none, or when
// the copies cannot say.
func (e *Engine) fixCheckoutOf(ctx context.Context, id int64) string {
	if e.d.Copies == nil {
		return ""
	}
	res, err := e.d.Copies.FixReserved(ctx)
	if err != nil {
		return ""
	}
	for _, r := range res {
		if r.WorkID == id {
			return r.Checkout
		}
	}
	return ""
}

// takenBackWords say, in an end's words, that magnum was asked to take back
// the loop's re-review.
const takenBackWords = "magnum is asked to take back its re-review"

// loopCut is how a loop that is cut short ends (cutLoop): the end its record
// says (ended), the cause its open cycles end with (cycle: cycleEndStopped,
// cycleEndLoop), the CI fix's outcome ("" for lost), why its re-review is
// taken back (why) and its checkout let go (release, the release's reason),
// and what the park of its fixer left to do (left: a wait is owed by the
// loop's record). yours says it is your stop, which takes the re-review
// back whatever magnum's registry says of it.
type loopCut struct {
	ended, cycle, ci, why, release string
	left                           leftPark
	yours                          bool
}

// loopCutDone is what cutLoop did: whether magnum was asked to take back the
// re-review, the other reviewers' items open in the cut cycles' files, the
// clause that says an unreadable loop record was cleared, the commits the
// release kept, and whether the checkout went.
type loopCutDone struct {
	tookBack   bool
	openOthers int
	cleared    string
	kept       []fixwork.KeptCommit
	released   bool
}

// laterWords say, after the words of a cut of PR work w's loop whose
// checkout is still held (a pane in it, a claim still running), that it goes
// later: the keep is a step of the release, so nothing is kept yet, and the
// release that goes through records what it keeps on the PR's work. ""
// once it went, or with commits kept already.
func (d loopCutDone) laterWords(w registry.PRWork) string {
	if d.released || len(d.kept) > 0 {
		return ""
	}
	return "; its checkout goes once nothing holds it" + keptLaterWords(w)
}

// keptLaterWords say where the commits a later release keeps are named.
func keptLaterWords(w registry.PRWork) string {
	return fmt.Sprintf(": what its fixer committed and did not push is kept under a ref then, and `magnum status %s` names it", workKey(w))
}

// cutLoop ends PR work w's loop short of an end of its own, its fixer
// parked by the caller (c.left): the phase idle, compared against w's, its
// cycles, its record and its CI fix ended, a re-review that may be in
// magnum's requests table taken back, its lease released, everything of it
// that runs off the loop stopped (a merge of the parent, the local round, a
// retake's walk), and its checkout let go, its commits on no remote kept. A
// queued first fix never began: it writes no loop record, so the next start
// begins from what this one would have (R-P3-1 of the review of T4a.3a's
// fix round: a record here made the next loop skip magnum's imported
// calls). It writes no event of its own end and alerts nothing.
func (e *Engine) cutLoop(ctx context.Context, w registry.PRWork, c loopCut) (done loopCutDone, err error) {
	began := w.Phase != registry.PRWorkQueued || w.Cycle > 1
	if began { // fix_open_loops.go: the cycle cut hands nothing, recorded before the phase moves; a final one stands
		done.openOthers = e.endOpenFixCycles(w, e.loopOf(w).StartedAt, c.cycle)
	}
	if l := e.loopOf(w); l.Ended == causeFailed || l.Late != nil { // fix_late.go: before the phase, so no later loop takes up what this end leaves to you
		l.Late, l.LateLeft = nil, true
		if err := e.writeLoop(w, l); err != nil {
			return done, fmt.Errorf("the loop's end cannot be recorded (%w)", err)
		}
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkIdle, nil); err != nil {
		return done, err
	}
	e.clearStopDebt(w.ID)
	e.noteDrainWait(w, "", "") // restart.go: a loop that ended waits on no drain
	done.cleared = e.clearUnreadLoop(w)
	l := e.loopOf(w)
	// its forced re-review goes too, in line or in its round, from the answer wait on (the reviewer's P3-3, the review's P3-3)
	if reReviewAsked(w, l) && (c.yours || !e.reReviewOver(ctx, w, l)) {
		done.tookBack = true
		e.abortReReview(ctx, w, l, c.why)
	}
	if began {
		l.Ended = c.ended
		l.closeSpan(e.now().UTC())
		e.owePark(ctx, w, &l, c.left) // fix_park.go: you in the fixer's pane
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record a loop cut short", "work", w.ID, "err", err)
		}
	}
	switch { // fix_ci.go: a CI fix cut short, or one whose turn never went out
	case began && l.CIHead != "" && !l.Unstarted:
		e.ciLoopEnd(ctx, w, l, c.ci, "", "")
	default:
		e.ciUnstarted(ctx, w)
	}
	if err := e.reg.ReleasePRWorkLease(ctx, w.ID, w.LeaseHolder); err != nil {
		e.log.Warn("fix lane: release the lease of a loop cut short", "work", w.ID, "err", err)
	}
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	e.dropCompaction(w.ID)
	e.dropParent(w)                   // fix_parent.go: a merge of the parent off the loop stops with it, quietly
	e.dropQAFix(w)                    // fix_qa.go: a QA fix still queued stops with it
	e.stopFixRound(ctx, w)            // fix_local.go: no local round runs on in a checkout let go
	e.endRetakeSession(ctx, w, false) // retake.go: no walk's server runs on in a checkout let go; the retake walks again later
	done.kept, done.released = e.releaseFixKept(ctx, w, "", c.release)
	e.liftStartTrouble(ctx, w, false) // fix_start_trouble.go: a wait's attention lifts at the loop's end
	return done, nil
}

// reReviewOver reports whether magnum is done with the re-review PR work w's
// loop l asked: its round ended, or magnum refused the request, so an abort
// would only fail. A read that fails says no.
func (e *Engine) reReviewOver(ctx context.Context, w registry.PRWork, l fixLoop) bool {
	rr := l.ReReview
	got, err := e.d.Fixes.FixReReview(ctx, PRRef{Repo: w.Repo, Number: w.Number}, rr.Ref, rr.Request, rr.Intent)
	return err == nil && (got.End != nil || got.State == store.RequestFailed)
}
