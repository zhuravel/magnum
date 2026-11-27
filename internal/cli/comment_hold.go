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
// fixer builds a choice after it, and the line says so. Both registries
// are read only, when the reply would go out: magnum's through the handle
// the command opened (its fix loop row, the PR's row and its attention's
// kind) and the factory's through factoryread (the PR work row's phase and
// lease, and the loop's record for the attention it keeps itself). A
// registry that cannot be read refuses the reply too, with the reason: a
// read that failed is never taken for "no fixer".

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
// cannot be read, and notes the fixer's open choice in the thread whose
// first comment is root that the reply of text answers (openChoiceNote).
func commentHold(st *store.Store, prID int64, l paths.Layout, full string, number int) func(ctx context.Context, root int64, text string) ([]string, []string) {
	return func(ctx context.Context, root int64, text string) ([]string, []string) {
		ref := fmt.Sprintf("%s#%d", full, number)
		problems, notes := magnumFixHold(ctx, st, prID, ref, root, text)
		more, also := factoryFixHold(ctx, l, full, number, ref, root, text, time.Now())
		return append(problems, more...), append(notes, also...)
	}
}

// magnumFixHold is what magnum's registry holds the fix reply of text back
// for: its fix loop of the PR in phase fixing (its fixer at work), or a
// read that fails (a loop row that does not parse among them); and what it
// notes: the PR's attention of kind fix naming the fixer's open choice in
// the thread of root (openChoiceNote). Nothing when magnum has no registry
// or no row of the PR.
func magnumFixHold(ctx context.Context, st *store.Store, prID int64, ref string, root int64, text string) (problems, notes []string) {
	if st == nil || prID == 0 {
		return nil, nil
	}
	unread := func(err error) []string {
		return []string{fmt.Sprintf("magnum's fix records of %s cannot be read (%v), so whether its fixer works on the PR or left you a call in "+
			"this thread is unknown; nothing posted: run the same line again once they read", ref, err)}
	}
	raw, ok, err := st.GetKV(ctx, engine.KVPRFix(prID))
	if err != nil {
		return unread(err), nil
	}
	if ok {
		loop, parsed := fixwork.ParseFixState(raw)
		switch {
		case !parsed:
			return unread(fmt.Errorf("its fix loop row %s does not parse", engine.KVPRFix(prID))), nil
		case loop.Phase == fixwork.FixPhaseFixing:
			return []string{fmt.Sprintf("magnum's fixer works on %s now (fix loop cycle %d of %d): its pane answers magnum's threads itself, so "+
				"a reply here now would race it; nothing posted: run the same line again once the loop waits for its re-review or ends "+
				"(`magnum status %s` shows it), or stop the loop with `magnum abort %s`", ref, loop.Cycle, loop.Cap, ref, ref)}, nil
		}
	}
	pr, err := st.PRByID(ctx, prID)
	if err != nil {
		return unread(err), nil
	}
	if pr.State != store.PRNeedsAttention {
		return nil, nil
	}
	kind, _, err := st.GetKV(ctx, engine.KVPRAttention(prID))
	if err != nil {
		return unread(err), nil
	}
	return nil, openChoiceNote(attention.Explain(kind, store.Deref(pr.LastError), ref), root, text)
}

// factoryFixHold is what the factory's registry in layout l holds the fix
// reply of text back for at now: the PR's fix loop in a phase with an agent
// or a push (fixing, local_review, pushing: registry.PRWorkBusy), a lease
// on its fixes that runs, or a read that fails; and what it notes: the
// attention the loop kept for you itself (factoryread.FixLoop.KeptAttention,
// an ineligible PR of a manual repository) naming the fixer's open choice
// in the thread of root (openChoiceNote). Nothing when the factory has no
// registry, no PR work table or no row of the PR.
func factoryFixHold(ctx context.Context, l paths.Layout, full string, number int, ref string, root int64, text string,
	now time.Time) (problems, notes []string) {
	unread := func(err error) []string {
		return []string{fmt.Sprintf("the factory's fix records of %s cannot be read (%v), so whether its fixer works on the PR or left you a "+
			"call in this thread is unknown; nothing posted: run the same line again once they read", ref, err)}
	}
	lease, err := factoryread.LeaseOf(ctx, l.FactoryDB(), full, number)
	switch {
	case err != nil:
		return unread(err), nil
	case lease.ID == 0:
		return nil, nil
	case registry.PRWorkBusy(lease.Phase):
		return []string{fmt.Sprintf("the factory's fixer works on %s now (its fix loop is in phase %s, cycle %d of %d): its pane answers "+
			"magnum's threads itself, so a reply here now would race it; nothing posted: run the same line again once the loop waits for "+
			"magnum's re-review or ends (`magnum status %s` shows it)", ref, lease.Phase, lease.Cycle, lease.Cap, ref)}, nil
	case lease.Holder != "" && lease.Until.After(now):
		return []string{fmt.Sprintf("the factory holds the lease on the fixes of %s (its fix loop is in phase %s): its fixer may start on "+
			"magnum's threads at any moment, so a reply here now would race it; nothing posted: run the same line again once the lease "+
			"ends (`magnum status %s` shows the loop)", ref, lease.Phase, ref)}, nil
	case lease.Phase != registry.PRWorkHeld:
		return nil, nil // only a loop held for you keeps an attention of its own
	}
	loops, err := readFactoryLoops(ctx, l, []factoryread.PR{{Repo: full, Number: number}})
	if err != nil {
		return unread(err), nil
	}
	loop, _ := loops.Of(full, number)
	if loop.Unread != "" {
		return unread(fmt.Errorf("%s", loop.Unread)), nil
	}
	msg := loop.KeptAttention()
	if msg == "" {
		return nil, nil
	}
	return nil, openChoiceNote(attention.Explain(attention.KindFix, msg, ref), root, text)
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
