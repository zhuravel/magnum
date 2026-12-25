package factory

// A carry's move that something in the fix checkout holds (carryMoveTo): a
// fixer that reloads the project config and cannot be parked (a text in its
// composer that nobody sends holds the park for good), a run of it in
// flight, you in its pane, a guard. The move is tried again each tick with
// no end, so a wait of releaseAlertAfter alerts you once (DECISIONS "A held
// move of a fix checkout alerts after 30 minutes"). Since when it waits is
// in the carry's record, so a restart counts on; a move that went, or that
// failed for another reason, ends the wait, and the next one counts anew.

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/textx"
)

// heldMoveLead starts, after "needs you: ", the alert of a held move, which
// the delivery reads its kind by (readFixAlert).
const heldMoveLead = "its fix cannot go on: "

// heldMove is the wait of carry record rec's move, which by holds (an error
// claimWaitWhat names), for the job of PR work w's carry: the wait's first
// try writes when it began.
func (e *Engine) heldMove(w registry.PRWork, job *parentJob, rec carryRecord, by error) (carryResult, error) {
	if rec.HeldSince.IsZero() {
		rec.HeldSince, rec.Alerted = e.now().UTC(), false
		if err := e.writeCarry(w, job, rec); errors.Is(err, context.Canceled) {
			return carryResult{}, err
		} else if err != nil { // the next try begins the wait again
			e.log.Warn("fix lane: record a carry's held move", "work", w.ID, "err", err)
		}
	}
	res := carryWaits("move held", fmt.Sprintf("the checkout's move to the merge %s of the PR's new head %s waits: %s", textx.ShortSHA(rec.Merge),
		textx.ShortSHA(rec.To), claimWaitWhat(by)))
	res.heldBy = by
	return res, nil
}

// alertHeldMove alerts you, on the tick, of the move of PR work w's carry c
// that its ended job found held, once the wait lasted releaseAlertAfter and
// once per wait: the record says so first, which nothing else writes now.
func (e *Engine) alertHeldMove(ctx context.Context, w registry.PRWork, c localCarry, job *parentJob) {
	if job.carry.heldBy == nil {
		return
	}
	rec, ok := e.readCarry(w, c)
	if !ok || rec.HeldSince.IsZero() || rec.Alerted || e.now().Sub(rec.HeldSince) < releaseAlertAfter {
		return
	}
	rec.Alerted = true
	if err := e.writeCarry(w, job, rec); err != nil {
		e.log.Warn("fix lane: record the alert of a carry's held move; the next tick tries again", "work", w.ID, "err", err)
		return
	}
	do := "clear what holds it"
	if errors.Is(job.carry.heldBy, ErrPaneInCopy) {
		do = "look at the fixer's pane, in the factory's pane session: send or clear a text left in its prompt, answer what it asks, and leave the pane"
	}
	e.alert(ctx, w.TaskID, fmt.Sprintf("%s%s%sthe checkout has waited %s to move to the merge of someone else's push %s: %s; %s, and the fix goes on "+
		"by itself, or stop it with `magnum fix --stop %s`", workKey(w), fixNeedsYouWords, heldMoveLead, shortAge(e.now().Sub(rec.HeldSince)),
		textx.ShortSHA(rec.To), claimWaitWhat(job.carry.heldBy), do, workKey(w)))
}

// heldMoveStands reports whether the held move of PR work w that alert ev
// named still waits: the turn's carry is the one that alerted, in the wait
// that did. A record that cannot be read says it does.
func (e *Engine) heldMoveStands(w registry.PRWork, ev registry.Event) bool {
	if !registry.PRWorkBusy(w.Phase) {
		return false
	}
	t, ok, err := e.readTurn(w)
	switch {
	case err != nil:
		return true
	case !ok || t.Local == nil || t.Local.Carry == nil:
		return false
	}
	rec, ok := e.readCarry(w, *t.Local.Carry)
	return ok && rec.Alerted && !rec.HeldSince.IsZero() && !rec.HeldSince.After(ev.At)
}
