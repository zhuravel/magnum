package factory

// Your ask to recreate a fix copy's databases (DECISIONS "Failed starts of
// a fix loop that keep failing for one cause wait on you"): the move (2) of
// failed starts of the reset class that wait on you (startFailOptions),
// `magnum fix --recreate-dbs` and the screen's D. The factory takes it only
// while such a run waits on you (recreateWork), records it in the look's
// ledger (fixwork.Ledger.Recreate) and queues your fix (fixQueue, which ends
// the backoff); the claim that carries it recreates the databases of the
// fix copy it takes before it readies them (recreateStep, fix_copies.go),
// and the ask ends with that claim, ok or failed (takeRecreate).

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// recreateWork is the work of PR pr whose failed starts of the reset class
// wait on you (fixwork.StartFail.OnYou, startCauseResetDB), which your ask
// to recreate its fix copy's databases needs: any other is refused, and
// nothing is queued.
func (e *Engine) recreateWork(ctx context.Context, pr PRRef) (registry.PRWork, error) {
	w, err := e.reg.PRWorkOf(ctx, pr.Repo, pr.Number)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return w, fmt.Errorf("%s: the factory has no fix work of it, so no fix copy's databases to recreate: nothing was queued", prLabel(pr))
	case err != nil:
		return w, err
	}
	if f := w.Ledger.StartFail; f == nil || !f.OnYou(f.Head) || f.Cause != startCauseResetDB {
		return w, fmt.Errorf("%s: the factory recreates a fix copy's databases only after %d failed starts in a row of its fix because %s, "+
			"and none wait on you: `magnum fix %s` retries; nothing was queued", prLabel(pr), fixwork.StartFailsOnYou, startCauseResetDB,
			prLabel(pr))
	}
	return w, nil
}

// recreatePlan is a dry run's answer to your ask to recreate the fix copy's
// databases of PR pr, after recreateWork's refusals.
func (e *Engine) recreatePlan(ctx context.Context, pr PRRef) (string, error) {
	if _, err := e.recreateWork(ctx, pr); err != nil {
		return "", err
	}
	return fmt.Sprintf("would queue a fix of %s whose claim first recreates the databases of the fix copy it takes (that copy's own, "+
		"through its pool's drop guard) and loads the schema on them", prLabel(pr)), nil
}

// recreateFix takes your ask to recreate the fix copy's databases of PR pr
// (recreateWork's refusals first): the ask in the look's ledger, then your
// fix (fixQueue). A fix that is not queued drops the ask with it.
func (e *Engine) recreateFix(ctx context.Context, pr PRRef) (string, error) {
	w, err := e.recreateWork(ctx, pr)
	if err != nil {
		return "", err
	}
	ask := fixwork.RecreateAsk{At: e.now().UTC()}
	if err := e.setRecreate(ctx, w.ID, &ask); err != nil {
		return "", fmt.Errorf("%s: your ask to recreate the fix copy's databases could not be recorded (%w); nothing was queued", prLabel(pr), err)
	}
	answer, err := e.fixQueue(ctx, pr)
	if err != nil {
		e.takeRecreate(ctx, w.ID, &ask)
		return "", err
	}
	return answer + "; its claim first recreates the databases of the fix copy it takes, then loads the schema", nil
}

// setRecreate records ask in the look's ledger of PR work id.
func (e *Engine) setRecreate(ctx context.Context, id int64, ask *fixwork.RecreateAsk) error {
	cur, err := e.reg.PRWorkByID(ctx, id)
	if err != nil {
		return err
	}
	l := cur.Ledger
	l.Recreate = ask
	return e.reg.UpdatePRWork(ctx, id, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) })
}

// takeRecreate ends ask, the ask to recreate the fix copy's databases that
// a claim of PR work id carried (nil: none), once that claim ended ok or
// failed: a newer ask made meanwhile stays for the next claim. A ledger
// that cannot be written is logged.
func (e *Engine) takeRecreate(ctx context.Context, id int64, ask *fixwork.RecreateAsk) {
	if ask == nil {
		return
	}
	cur, err := e.reg.PRWorkByID(ctx, id)
	if err == nil && (cur.Ledger.Recreate == nil || !cur.Ledger.Recreate.At.Equal(ask.At)) {
		return
	}
	if err == nil {
		l := cur.Ledger
		l.Recreate = nil
		err = e.reg.UpdatePRWork(ctx, id, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) })
	}
	if err != nil {
		e.log.Warn("fix lane: end your ask to recreate the fix copy's databases", "work", id, "err", err)
	}
}
