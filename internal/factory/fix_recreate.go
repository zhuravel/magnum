package factory

// Your ask to recreate a fix copy's databases (DECISIONS "Failed starts of
// a fix loop that keep failing for one cause wait on you"): the move (2) of
// failed starts of the reset class that wait on you (startFailOptions),
// `magnum fix --recreate-dbs` and the screen's D. The factory takes it only
// while such a run waits on you (recreateWork), records it in the look's
// ledger (fixwork.Ledger.Recreate) and queues your fix (fixQueue, which ends
// the backoff); the claim that carries it recreates the databases of the
// fix copy it takes before it readies them (recreateStep, fix_copies.go),
// and the ask ends with that claim, ok or failed (takeRecreate). The ask is
// bound to the head the failures wait on you at: a claim at another head
// recreates nothing, and the ask ends with the wait it answered (your stop:
// holdAutofix, dropRecreate; fix off; a turn that goes out: endStartFail;
// your fix at another head: endAutofixHolds; a new head:
// fixwork.Ledger.DropStaleHolds; the look leaving the PR: lookCand).

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// recreateWork is the work of PR pr whose failed starts of the reset class
// wait on you (fixwork.StartFail.OnYou, startCauseResetDB) at the PR's head
// now, as magnum's registry reads it open, which your ask to recreate its
// fix copy's databases needs, and that head: any other is refused (a push
// since the failures, a registry that cannot say the head), and nothing is
// queued.
func (e *Engine) recreateWork(ctx context.Context, pr PRRef) (registry.PRWork, string, error) {
	w, err := e.reg.PRWorkOf(ctx, pr.Repo, pr.Number)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return w, "", fmt.Errorf("%s: the factory has no fix work of it, so no fix copy's databases to recreate: nothing was queued",
			prLabel(pr))
	case err != nil:
		return w, "", err
	}
	f := w.Ledger.StartFail
	if f == nil || !f.OnYou(f.Head) || f.Cause != startCauseResetDB {
		return w, "", fmt.Errorf("%s: the factory recreates a fix copy's databases only after %d failed starts in a row of its fix because %s, "+
			"and none wait on you: `magnum fix %s` retries; nothing was queued", prLabel(pr), fixwork.StartFailsOnYou, startCauseResetDB,
			prLabel(pr))
	}
	switch now, open, known := e.fixAlertPR(ctx, w); {
	case !known:
		return w, "", fmt.Errorf("%s: magnum's registry cannot say the PR's head now, which your ask is bound to: ask again; nothing was "+
			"queued", prLabel(pr))
	case !open:
		return w, "", fmt.Errorf("%s: magnum's registry has the PR no longer open: nothing was queued", prLabel(pr))
	case now.HeadSHA != f.Head:
		return w, "", fmt.Errorf("%s: the PR moved to %s since its failed starts at %s, which autofix tries anew: nothing was queued",
			prLabel(pr), textx.ShortSHA(now.HeadSHA), textx.ShortSHA(f.Head))
	}
	return w, f.Head, nil
}

// recreatePlan is a dry run's answer to your ask to recreate the fix copy's
// databases of PR pr, after recreateWork's refusals.
func (e *Engine) recreatePlan(ctx context.Context, pr PRRef) (string, error) {
	if _, _, err := e.recreateWork(ctx, pr); err != nil {
		return "", err
	}
	return fmt.Sprintf("would queue a fix of %s whose claim first recreates the databases of the fix copy it takes (that copy's own, "+
		"through its pool's drop guard) and loads the schema on them", prLabel(pr)), nil
}

// recreateFix takes your ask to recreate the fix copy's databases of PR pr
// (recreateWork's refusals first): the ask in the look's ledger, bound to
// the head the failed starts wait on you at, then your fix (fixQueue). A
// fix that is not queued drops the ask with it. The answer says the claim
// recreates the databases only while the queued fix's head still carries
// the ask: fixQueue reads magnum's head again, and a push between the two
// reads queues the fix at the new head, whose claim recreates nothing (the
// reviewer's P3-2 on e6316b30).
func (e *Engine) recreateFix(ctx context.Context, pr PRRef) (string, error) {
	w, head, err := e.recreateWork(ctx, pr)
	if err != nil {
		return "", err
	}
	ask := fixwork.RecreateAsk{At: e.now().UTC(), Head: head}
	if err := e.setRecreate(ctx, w.ID, &ask); err != nil {
		return "", fmt.Errorf("%s: your ask to recreate the fix copy's databases could not be recorded (%w); nothing was queued", prLabel(pr), err)
	}
	answer, err := e.fixQueue(ctx, pr)
	if err != nil {
		e.takeRecreate(ctx, w.ID, &ask)
		return "", err
	}
	switch queued, ok := e.recreateCarried(ctx, w.ID, ask); {
	case ok:
		return answer + "; its claim first recreates the databases of the fix copy it takes, then loads the schema", nil
	case queued == "":
		e.takeRecreate(ctx, w.ID, &ask)
		return answer + "; your ask to recreate the fix copy's databases is dropped: the queued fix could not be read back", nil
	default:
		e.takeRecreate(ctx, w.ID, &ask)
		return answer + fmt.Sprintf("; your ask to recreate the fix copy's databases is dropped: the PR moved to %s since its failed "+
			"starts at %s, so its claim recreates nothing", textx.ShortSHA(queued), textx.ShortSHA(head)), nil
	}
}

// recreateCarried is the head PR work id's fix is queued at, and whether
// it carries ask: the ledger keeps ask, made at that head. A work that
// cannot be read carries none ("", logged).
func (e *Engine) recreateCarried(ctx context.Context, id int64, ask fixwork.RecreateAsk) (head string, ok bool) {
	cur, err := e.reg.PRWorkByID(ctx, id)
	if err != nil {
		e.log.Warn("fix lane: read back the fix that carries your ask to recreate the fix copy's databases", "work", id, "err", err)
		return "", false
	}
	return cur.Head, cur.Ledger.Recreate.For(cur.Head) && cur.Ledger.Recreate.At.Equal(ask.At)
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

// dropRecreate ends any ask to recreate the fix copy's databases of PR work
// id, whose wait ended before a claim carried it (your stop, fix off: the
// reviewer's P2-1 on W0.5). A ledger that cannot be written is logged.
func (e *Engine) dropRecreate(ctx context.Context, id int64) {
	cur, err := e.reg.PRWorkByID(ctx, id)
	if err == nil && cur.Ledger.Recreate == nil {
		return
	}
	if err == nil {
		l := cur.Ledger
		l.Recreate = nil
		err = e.reg.UpdatePRWork(ctx, id, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) })
	}
	if err != nil {
		e.log.Warn("fix lane: drop your ask to recreate the fix copy's databases", "work", id, "err", err)
	}
}
