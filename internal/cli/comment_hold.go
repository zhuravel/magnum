package cli

// What holds back a reply of `magnum comment` in a thread magnum's review
// started, and what the line says of it (postreview.CommentOptions.Hold).
// Such a reply goes out as a fix reply, the author's answer to magnum's
// finding, which every reader takes as the fixer's (DECISIONS "A chat
// session's reply in magnum's thread is the author's answer"). It must not
// race a fixer at work on the PR, whose pane answers those threads itself.
// A call the fixer left you to decide in that thread holds nothing back
// (the operator's decision, 2026-11-27): the chat's reply, made with your
// approval, is your decision; it closes the call (fixwork.CallOpen), so no
// fixer builds a choice after it, and the line says so, from the PR's
// attention on magnum's row. Both registries are read only, when the reply
// would go out: magnum's through the handle the command opened (its fix
// loop row, then the PR's row and its attention's kind for the note) and
// the factory's through factoryread (the PR work row's phase and lease). A
// registry that cannot be read to tell whether a fixer works refuses the
// reply, with the reason: a read that failed is never taken for "no
// fixer". A failed read of the attention only leaves the note out.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// commentHold is the hold of magnum comment's fix reply on PR number of
// full (owner/name, as the registry names it): magnum's registry st (nil:
// none yet) with the PR's row prID (0: magnum has none), and the
// factory's registry in layout l. It names, each with nothing posted, a
// fix run in flight (magnumFixHold, factoryFixHold) and a registry that
// cannot be read to tell, and notes the fixer's open choice in the thread
// whose first comment is root that the reply of text answers
// (choiceNotes).
func commentHold(st *store.Store, prID int64, l paths.Layout, full string, number int) func(ctx context.Context, root int64, text string) ([]string, []string) {
	return func(ctx context.Context, root int64, text string) ([]string, []string) {
		ref := fmt.Sprintf("%s#%d", full, number)
		problems := append(magnumFixHold(ctx, st, prID, ref), factoryFixHold(ctx, l, full, number, ref, time.Now())...)
		if len(problems) > 0 {
			return problems, nil
		}
		return nil, choiceNotes(ctx, st, prID, ref, root, text)
	}
}

// magnumFixHold is what magnum's registry holds the fix reply back for:
// its fix loop of the PR in phase fixing (its fixer at work), or a read
// that fails (a loop row that does not parse among them). None when
// magnum has no registry or no row of the PR.
func magnumFixHold(ctx context.Context, st *store.Store, prID int64, ref string) []string {
	if st == nil || prID == 0 {
		return nil
	}
	unread := func(err error) []string {
		return []string{fmt.Sprintf("magnum's fix records of %s cannot be read (%v), so whether its fixer works on the PR is unknown; nothing "+
			"posted: run the same line again once they read", ref, err)}
	}
	raw, ok, err := st.GetKV(ctx, engine.KVPRFix(prID))
	switch {
	case err != nil:
		return unread(err)
	case !ok:
		return nil
	}
	loop, parsed := fixwork.ParseFixState(raw)
	switch {
	case !parsed:
		return unread(fmt.Errorf("its fix loop row %s does not parse", engine.KVPRFix(prID)))
	case loop.Phase == fixwork.FixPhaseFixing:
		return []string{fmt.Sprintf("magnum's fixer works on %s now (fix loop cycle %d of %d): its pane answers magnum's threads itself, so "+
			"a reply here now would race it; nothing posted: run the same line again once the loop waits for its re-review or ends "+
			"(`magnum status %s` shows it), or stop the loop with `magnum abort %s`", ref, loop.Cycle, loop.Cap, ref, ref)}
	}
	return nil
}

// choiceNotes are the notes of the fix reply of text in the thread of
// root from the PR's attention of kind fix on magnum's row, which
// magnum's loop and the factory's raise alike (openChoiceNote). A read
// that fails, no registry and no row of the PR say nothing: the note
// holds nothing back.
func choiceNotes(ctx context.Context, st *store.Store, prID int64, ref string, root int64, text string) []string {
	if st == nil || prID == 0 {
		return nil
	}
	pr, err := st.PRByID(ctx, prID)
	if err != nil || pr.State != store.PRNeedsAttention {
		return nil
	}
	kind, _, err := st.GetKV(ctx, engine.KVPRAttention(prID))
	if err != nil {
		return nil
	}
	return openChoiceNote(attention.Explain(kind, store.Deref(pr.LastError), ref), root, text)
}

// factoryFixHold is what the factory's registry in layout l holds the fix
// reply back for at now: the PR's fix loop in a phase with an agent or a
// push (fixing, local_review, pushing: registry.PRWorkBusy), a lease on
// its fixes that runs, or a read that fails. None when the factory has no
// registry, no PR work table or no row of the PR.
func factoryFixHold(ctx context.Context, l paths.Layout, full string, number int, ref string, now time.Time) []string {
	lease, err := factoryread.LeaseOf(ctx, l.FactoryDB(), full, number)
	switch {
	case err != nil:
		return []string{fmt.Sprintf("the factory's fix records of %s cannot be read (%v), so whether its fixer works on the PR is unknown; "+
			"nothing posted: run the same line again once they read", ref, err)}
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
	}
	return nil
}

// openChoiceNote is what the line says of the fix reply of text in the
// thread of root when why, an attention of the PR, asks you to decide a
// call the fixer left there (attention.DecisionCall): the reply answers
// that open choice, and no fixer builds a choice after it (its fix marker
// closes the call, fixwork.CallOpen), so the change it names must be on
// the branch already. A declined call answered "won't fix" or "not a bug"
// (pipeline.ClassifyReply) gets the very answer it asks for, and nothing
// is said. None when no such call is in the thread.
func openChoiceNote(why attention.Reason, root int64, text string) []string {
	thread := strconv.FormatInt(root, 10)
	for _, c := range why.NeedsYou {
		if c.Thread != thread || !attention.DecisionCall(c) {
			continue
		}
		if declinedCall(c) {
			switch pipeline.ClassifyReply(text) {
			case pipeline.ReplyWontFix, pipeline.ReplyNotABug:
				return nil
			}
		}
		short, _, _ := strings.Cut(c.Action, ": ")
		return []string{fmt.Sprintf("this reply answers the fixer's open choice in this thread (%s): no fixer builds a choice after it, so the "+
			"change it names must be on the branch already", short)}
	}
	return nil
}

// declinedCall reports whether c is a call the fixer declined
// (attention.DeclinedCall: "…: the fixer declined it; reply won't fix at
// <url>, …"), not an author's call with options.
func declinedCall(c attention.FixCall) bool {
	return strings.Contains(c.Action, ": the fixer declined it; ")
}
