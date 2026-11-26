package cli

// What holds back a reply of `magnum comment` in a thread magnum's review
// started (postreview.CommentOptions.Hold). Such a reply goes out as a fix
// reply, the author's answer to magnum's finding, which every reader takes
// as the fixer's (DECISIONS "A chat session's reply in magnum's thread is
// the author's answer"). It must not race a fixer at work on the PR, whose
// pane answers those threads itself, nor close a call the fixer left you
// to decide in that thread: a fix-marked reply after the call closes it
// (fixwork.CallOpen) with no decision of yours, so no fixer would build
// it. Both registries are read only, when the reply would go out: magnum's
// through the handle the command opened (its fix loop row, the PR's row
// and its attention's kind) and the factory's through factoryread (the PR
// work row's phase and lease, and the loop's record for the attention it
// keeps itself). A registry that cannot be read refuses the reply too,
// with the reason: a read that failed is never taken for "no fixer".

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// commentHold is the hold of magnum comment's fix reply on PR number of
// full (owner/name, as the registry names it): magnum's registry st (nil:
// none yet) with the PR's row prID (0: magnum has none), and the
// factory's registry in layout l. It names, each with nothing posted, a
// fix run in flight (magnumFixHold, factoryFixHold), the fixer's open call
// in the thread whose first comment is root, and a registry that cannot be
// read.
func commentHold(st *store.Store, prID int64, l paths.Layout, full string, number int) func(ctx context.Context, root int64) []string {
	return func(ctx context.Context, root int64) []string {
		ref := fmt.Sprintf("%s#%d", full, number)
		return append(magnumFixHold(ctx, st, prID, ref, root), factoryFixHold(ctx, l, full, number, ref, root, time.Now())...)
	}
}

// magnumFixHold is what magnum's registry holds the fix reply back for:
// its fix loop of the PR in phase fixing (its fixer at work), the PR's
// attention of kind fix naming a call to decide in the thread of root, or
// a read that fails (a loop row that does not parse among them). None when
// magnum has no registry or no row of the PR.
func magnumFixHold(ctx context.Context, st *store.Store, prID int64, ref string, root int64) []string {
	if st == nil || prID == 0 {
		return nil
	}
	unread := func(err error) []string {
		return []string{fmt.Sprintf("magnum's fix records of %s cannot be read (%v), so whether its fixer works on the PR or left you a call in "+
			"this thread is unknown; nothing posted: run the same line again once they read", ref, err)}
	}
	raw, ok, err := st.GetKV(ctx, engine.KVPRFix(prID))
	if err != nil {
		return unread(err)
	}
	if ok {
		loop, parsed := fixwork.ParseFixState(raw)
		switch {
		case !parsed:
			return unread(fmt.Errorf("its fix loop row %s does not parse", engine.KVPRFix(prID)))
		case loop.Phase == fixwork.FixPhaseFixing:
			return []string{fmt.Sprintf("magnum's fixer works on %s now (fix loop cycle %d of %d): its pane answers magnum's threads itself, so "+
				"a reply here now would race it; nothing posted: run the same line again once the loop waits for its re-review or ends "+
				"(`magnum status %s` shows it), or stop the loop with `magnum abort %s`", ref, loop.Cycle, loop.Cap, ref, ref)}
		}
	}
	pr, err := st.PRByID(ctx, prID)
	if err != nil {
		return unread(err)
	}
	if pr.State != store.PRNeedsAttention {
		return nil
	}
	kind, _, err := st.GetKV(ctx, engine.KVPRAttention(prID))
	if err != nil {
		return unread(err)
	}
	return openCallHold(attention.Explain(kind, store.Deref(pr.LastError), ref), ref, root, "the attention of "+ref)
}

// factoryFixHold is what the factory's registry in layout l holds the fix
// reply back for at now: the PR's fix loop in a phase with an agent or a
// push (fixing, local_review, pushing: registry.PRWorkBusy), a lease on
// its fixes that runs, the attention the loop kept for you itself
// (factoryread.FixLoop.KeptAttention, an ineligible PR of a manual
// repository) naming a call to decide in the thread of root, or a read
// that fails. None when the factory has no registry, no PR work table or
// no row of the PR.
func factoryFixHold(ctx context.Context, l paths.Layout, full string, number int, ref string, root int64, now time.Time) []string {
	unread := func(err error) []string {
		return []string{fmt.Sprintf("the factory's fix records of %s cannot be read (%v), so whether its fixer works on the PR or left you a "+
			"call in this thread is unknown; nothing posted: run the same line again once they read", ref, err)}
	}
	lease, err := factoryread.LeaseOf(ctx, l.FactoryDB(), full, number)
	switch {
	case err != nil:
		return unread(err)
	case lease.ID == 0:
		return nil
	case registry.PRWorkBusy(lease.Phase):
		return []string{fmt.Sprintf("the factory's fixer works on %s now (its fix loop is in phase %s, cycle %d of %d): its pane answers "+
			"magnum's threads itself, so a reply here now would race it; nothing posted: run the same line again once the loop waits for "+
			"magnum's re-review or ends (`magnum status %s` shows it)", ref, lease.Phase, lease.Cycle, lease.Cap, ref)}
	case lease.Holder != "" && lease.Until.After(now):
		return []string{fmt.Sprintf("the factory holds the lease on the fixes of %s (its fix loop is in phase %s): its fixer may start on "+
			"magnum's threads at any moment, so a reply here now would race it; nothing posted: run the same line again once the lease "+
			"ends (`magnum status %s` shows the loop)", ref, lease.Phase, ref)}
	case lease.Phase != registry.PRWorkHeld:
		return nil // only a loop held for you keeps an attention of its own
	}
	loops, err := readFactoryLoops(ctx, l, []factoryread.PR{{Repo: full, Number: number}})
	if err != nil {
		return unread(err)
	}
	loop, _ := loops.Of(full, number)
	if loop.Unread != "" {
		return unread(fmt.Errorf("%s", loop.Unread))
	}
	msg := loop.KeptAttention()
	if msg == "" {
		return nil
	}
	return openCallHold(attention.Explain(attention.KindFix, msg, ref), ref, root, "the attention the factory keeps for "+ref)
}

// openCallHold refuses the fix reply when why, an attention of the PR
// (whose words name names), asks you to decide a call the fixer left in
// the thread of root (attention.DecisionCall): the fix reply would close
// that call with no decision, so no fixer would build it. The refusal
// names what decides it, and the fixer then builds your decision and
// answers the thread: one answer there.
func openCallHold(why attention.Reason, ref string, root int64, names string) []string {
	thread := strconv.FormatInt(root, 10)
	for _, c := range why.NeedsYou {
		if c.Thread == thread && attention.DecisionCall(c) {
			return []string{fmt.Sprintf("the fixer left you a call to decide in this thread (%s names it): a fix reply here would close it "+
				"with no decision of yours, so no fixer would build it; nothing posted: decide it with `magnum fix %s --decide %s=\"<your "+
				"choice>\"` (or the factory screen's call card), and the fixer builds your decision and answers the thread", names, ref, thread)}
		}
	}
	return nil
}
