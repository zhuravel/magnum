package factory

// What keeps autofix off a PR the factory fixes beside the verdict's own
// rules (DECISIONS "An operator's stop holds autofix off that head, and a
// failed start backs off"): your stop of its fix loop holds that head
// (holdAutofix), and loops that ended as failed before their first turn
// went out back off (failedStart, fix_start_trouble.go). The look's ledger
// keeps both (fixwork.Ledger.Stopped, StartFail), so a restart keeps them;
// its verdict reads them, and they end at a new head, a new review of
// magnum's (the hold), a turn that goes out (the backoff) or your own fix
// (endAutofixHolds), which they never hold.

import (
	"context"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// holdAutofix records your stop of PR work w's loop at its head in the
// look's ledger (fixwork.StopHold): autofix starts no loop on that head
// until it moves, magnum reviews the PR again, or you ask for a fix. It
// raises no attention or alert: you made the stop. Your ask to recreate the
// fix copy's databases ends with the stop (fix_recreate.go). It returns the
// hold in the stop's words ("" when nothing was held: no head, or a ledger
// that cannot be written, logged).
func (e *Engine) holdAutofix(ctx context.Context, w registry.PRWork) string {
	if w.Head == "" {
		e.dropRecreate(ctx, w.ID)
		return ""
	}
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err == nil {
		l := cur.Ledger
		l.Stopped, l.Recreate = &fixwork.StopHold{Head: w.Head, At: e.now().UTC()}, nil
		err = e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) })
	}
	if err != nil {
		e.log.Warn("fix lane: record your stop's hold of autofix", "work", w.ID, "err", err)
		return ""
	}
	return "; autofix starts no loop on " + textx.ShortSHA(w.Head) + " until the head moves, magnum reviews it again, or you ask for a fix"
}

// endAutofixHolds ends what keeps autofix off PR work w (your stop's hold,
// the failed starts' backoff) when you ask for a fix (`magnum fix`, its
// decide, `--on`): your own fix is never held, and autofix goes on after it.
// Your ask to recreate the fix copy's databases (fix_recreate.go) stays only
// for a fix queued at the head it was asked at (head; "" for none: `--on`).
// true once a hold ended.
func (e *Engine) endAutofixHolds(ctx context.Context, w registry.PRWork, head string) bool {
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	keep := cur.Ledger.Recreate.For(head)
	if err != nil || cur.Ledger.Stopped == nil && cur.Ledger.StartFail == nil && (cur.Ledger.Recreate == nil || keep) {
		return false
	}
	l := cur.Ledger
	l.Stopped, l.StartFail = nil, nil
	if !keep {
		l.Recreate = nil
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		e.log.Warn("fix lane: end the holds of autofix at your fix", "work", w.ID, "err", err)
		return false
	}
	return true
}
