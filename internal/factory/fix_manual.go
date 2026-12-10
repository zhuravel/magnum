package factory

// A person's review on your own PR in a manual repository (DECISIONS "A
// person's review on your own PR in a manual repository"; the operator's
// decision of 2026-11-20). In a repository of its watch's manual_repos
// magnum reviews a PR only when you ask, so its own review is no part of a
// fix loop there: on your own PR of such a repository with no review of
// magnum's that stands at its head (its own head's, or an older head's
// whose verdict the head kept: FixLook.Stands; a review of an older head is
// none, and its findings are neither work nor a wait), a fix answers the
// other reviewers' items alone, through the others-alone path
// (fix_others.go: othersOrMerge, othersAlone), and merges the base alone
// when the PR conflicts with it and no item waits. `magnum fix` and the
// board's f ask it (fixAskable, unreviewedAsk), and under autofix = "open"
// the look starts it (fixwork.Facts.Manual: the settle waits for no review
// of magnum's but a round of the head you asked for, and magnum_late_after
// never fires there), with every guard the look has. Such a PR is
// ineligible in magnum's registry ("manual repository (manual_repos)"),
// a reason that hides every later filter, so the factory covers it only when
// eligibility.Classify with the manual rule waived lets it through
// (manualCovers; never the reason's text): never a bot's, a skip_authors
// author's, one with a skip_labels label, a draft (but for a fix you ask by
// hand, as in any repository: the look leaves drafts off), a fork's, a
// departed author's, nor yours where the watch leaves your PRs out
// (include_own); and only your own (manualRefusal). The loop's record
// (fixLoop.NoReview) says it has no review: the run's PR carries none
// (withoutReview), its turn's prompt names none (FixPromptInput.NoReview),
// magnum's files of an older head's review are not placed beside its
// report, and its push gets no re-review of magnum's: the loop ends after
// its cycle (unreviewedPushed), and the next person's review or comment
// starts a new one, while an item the fixer left you stays handed (the
// look's rule 8). A review of magnum's that stands at the head (you asked
// with r) makes the loop today's, with magnum's findings and the re-review.
// The factory's local review of the fixer's commits (HoldPush) runs as in
// every loop: it posts nothing, and the findings a safe stop at its cap
// pushes with, which no re-review reads here, end the loop needing you,
// each named (localLeft). A loop's end that needs you asks magnum to raise
// nothing on an ineligible PR of a manual repository, whose row takes no
// attention of the factory's (magnum's engine raises it on a reviewed PR
// alone): the factory keeps it (loopAttention.Kept, keptHead), and the
// look's verdict says it as the PR's attention (rule 2: keptAttention)
// while the PR's head is the one the end kept it at or one the factory
// pushed, beside the end's event and its alert; an end that asks for the
// fixer's calls alone is held by the handed rule instead, as the items
// they are in.

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// manualRepo reports whether repo (owner/name) is in its watch's
// manual_repos.
func (e *Engine) manualRepo(repo string) bool {
	w := e.cfg.WatchFor(repo)
	_, name, _ := strings.Cut(repo, "/")
	return w != nil && w.ManualRepo(name)
}

// manualCovers is the decision of watch's filters on pr, of repository
// full, with the manual rule waived (eligibility.Classify, whose Repo ""
// is never a manual repository): every other filter, in Classify's order.
func (e *Engine) manualCovers(watch config.Watch, full string, pr store.PR) eligibility.Decision {
	login := store.Deref(pr.AuthorLogin)
	bot := github.IsBot(store.Deref(pr.AuthorType), login)
	return eligibility.Classify(watch, eligibility.PRFacts{Number: pr.Number, AuthorLogin: login, AuthorIsBot: bot,
		AllowedBot: bot && e.cfg.AllowsBotAuthor(full, login), IsDraft: pr.IsDraft, IsCrossRepo: pr.IsCrossRepo,
		AuthorAssociation: store.Deref(pr.AuthorAssociation), Labels: pr.Labels, Own: login != "" && e.cfg.SelfMatch()(login), Muted: pr.Muted})
}

// manualRefusal is why the factory leaves pr (ref's) alone in a manual
// repository with no review of magnum's at its head, nil when it covers
// it: your own PR alone, and only one its watch's other filters let
// through (manualCovers). A fix you ask by hand (hand: `magnum fix`, f,
// --decide, and its queued start) waives the draft rule too, as a hand fix
// of a reviewed draft runs in any other repository; the look keeps drafts
// off (openOff's OpenOffDraft).
func (e *Engine) manualRefusal(ref PRRef, pr store.PR, hand bool) error {
	watch := e.cfg.WatchFor(ref.Repo)
	author := store.Deref(pr.AuthorLogin)
	switch {
	case watch == nil:
		return fmt.Errorf("%s is not watched (no [[watch]] covers it)", ref.Repo)
	case author == "" || !e.cfg.SelfMatch()(author):
		return fmt.Errorf("%s is %s's, not yours: in a manual repository the factory answers the other reviewers of your own PRs alone",
			prLabel(ref), cmp.Or(author, "someone else"))
	}
	if hand {
		pr.IsDraft = false
	}
	if d := e.manualCovers(*watch, ref.Repo, pr); !d.Eligible {
		return fmt.Errorf("%s: its watch leaves it out (%s), so the factory answers none of its reviewers without magnum's review; `magnum "+
			"review %s` reviews it", prLabel(ref), d.Reason, prLabel(ref))
	}
	return nil
}

// manualCovered reports whether the look covers pr, of repository full,
// which is ineligible for its manual repository alone: your own PR its
// watch's other filters let through (manualRefusal).
func (e *Engine) manualCovered(full string, pr store.PR) bool {
	return e.manualRefusal(PRRef{Repo: full, Number: pr.Number}, pr, false) == nil
}

// unreviewedAsk reports whether a fix asked of PR ref answers the other
// reviewers alone because ref's repository is manual and no review of
// magnum's stands at its head (magnum's registry read now, FixLook), or
// why such a fix is refused there (manualRefusal, by hand: a draft of
// yours is covered); a read of magnum's registry that fails refuses too. A
// PR of any other repository, and one magnum reviewed at the head, is no
// such fix: false, nil.
func (e *Engine) unreviewedAsk(ctx context.Context, ref PRRef) (bool, error) {
	if !e.manualRepo(ref.Repo) {
		return false, nil
	}
	look, err := e.d.Fixes.FixLook(ctx, ref)
	switch {
	case err != nil:
		return false, fmt.Errorf("magnum's registry cannot read %s (%w): nothing was done; ask again", prLabel(ref), err)
	case !look.Found:
		return false, fmt.Errorf("magnum's registry has no %s", prLabel(ref))
	case look.Stands != nil: // you asked magnum's review of the head (r): the loop is today's, on its findings
		return false, nil
	}
	return true, e.manualRefusal(ref, look.PR, true)
}

// unreviewedStands is why PR work w's queued fix on a head no review of
// magnum's stood at (fixAsk.NoReview) does not start (fixStartable), each
// dropping it: magnum reviewed the head since (you asked with r: its
// findings come first, and `magnum fix` asks a fix of them), the repository
// is no longer manual, or the factory no longer covers the PR there
// (manualRefusal, which waives the draft rule for a fix asked by hand, as
// its ask did: hand is false for the look's). A read that fails is tried
// again.
func (e *Engine) unreviewedStands(ctx context.Context, w registry.PRWork, ref PRRef, hand bool) startRefusal {
	const lead = "the fix on a head magnum had not reviewed is dropped: "
	if !e.manualRepo(ref.Repo) {
		return startRefusal{why: lead + ref.Repo + " is no longer in its watch's manual_repos", dropped: true}
	}
	look, err := e.d.Fixes.FixLook(ctx, ref)
	switch {
	case err != nil:
		return startRefusal{why: "magnum's registry cannot read the PR (" + err.Error() + ")", retry: true}
	case !look.Found:
		return startRefusal{why: "magnum's registry has the PR closed or has no row of it"}
	case look.Stands != nil:
		return startRefusal{why: fmt.Sprintf("%smagnum reviewed %s since; `magnum fix %s` asks a fix of its review", lead,
			textx.ShortSHA(look.Stands.SHA), workKey(w)), dropped: true}
	}
	if err := e.manualRefusal(ref, look.PR, hand); err != nil {
		return startRefusal{why: lead + err.Error(), dropped: true}
	}
	return startRefusal{}
}

// withoutReview is fp, the PR a loop with no review of magnum's works on
// (fixLoop.NoReview), with no review: an older head's review of magnum's is
// none of its work, and nothing of the loop names it (the prompt, the
// files beside its report, its cycle's record, the local round's text).
func withoutReview(fp FixPR) FixPR {
	fp.HasReview, fp.Review = false, store.ReviewSummary{}
	return fp
}

// unreviewedPushed ends PR work w's loop l on a head no review of magnum's
// stood at (NoReview), whose fixer's push t GitHub confirmed: no re-review
// of magnum's is asked (magnum reviews the repository's PRs only when you
// ask), the pushed head joins the factory's pushes (the look's fixer heads,
// which hands_off_after_push holds no start on), and the loop ends, needing
// you for what the cycle's local review left at a safe stop at its cap
// (localLeft: magnum's re-review reads that round in any other repository,
// and none follows here), and for the calls its fixer left and the ones it
// carries, quietly otherwise. The answer under a colleague's change request
// and the review request (fix_summary.go) are the look's, once every thread
// of the review has its answer; the next person's review or comment starts
// a new loop.
func (e *Engine) unreviewedPushed(ctx context.Context, w registry.PRWork, l fixLoop, t fixerTurn) {
	if !slices.ContainsFunc(w.Pushed, func(p fixwork.CIPush) bool { return p.Head == t.Confirmed }) {
		pushed := append(slices.Clone(w.Pushed), fixwork.CIPush{Head: t.Confirmed, At: e.now().UTC()})
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.Pushed(pushed)
			u.Worked()
		}); err != nil {
			e.log.Warn("fix lane: record the push of a loop with no review", "work", w.ID, "err", err)
		}
	}
	key := workKey(w)
	var needs []string
	if left := e.localLeft(w, t); left != "" { // the loop's own words, before the fixer's calls
		needs = append(needs, left)
	}
	if l.calls() {
		needs = append(needs, fixwork.LoopNeedsText(l.Carried, l.NeedsYou, l.answeredSet(), l.Report, e.prURLOf(ctx, w), key, len(l.Carried) > 0))
	}
	if len(needs) > 0 {
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: " + strings.Join(needs, "; "),
			calls: len(needs) == 1 && l.calls()}) // heldOnCalls: the loop's own words name another cause
		return
	}
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: fmt.Sprintf("the fix loop ends: the fixer pushed %s and answered the other "+
		"reviewers' items; no re-review of magnum's follows in a manual repository (`magnum review %s` reviews it)", textx.ShortSHA(t.Confirmed),
		key)})
}

// localLeftNamed bounds the findings localLeft names; it counts the rest.
const localLeftNamed = 5

// localLeft says what the local review of turn t's cycle (PR work w's) left
// in the push of t.Confirmed at a safe stop at its cap (cycleLocal.Stop:
// stopAtLocalCap's cap_go_on, after a last round that still blocks or one
// the fixer then committed nothing on): the cap round's findings by
// priority, place and title (localItems), which magnum's re-review reads in
// any other repository and none reads in a manual one, and the round's
// file. "" for a cycle that stopped at no cap.
func (e *Engine) localLeft(w registry.PRWork, t fixerTurn) string {
	lc := t.Local
	p := lc.last()
	if p == nil || lc.Stop == "" {
		return ""
	}
	dir := e.workDir(w)
	var named []string
	n := max(p.Blocking, 1)
	if res, ok, err := readRoundResult(dir, p.N); err == nil && ok {
		items := localItems(res, "")
		n = len(items)
		for _, it := range items[:min(len(items), localLeftNamed)] {
			named = append(named, localLeftWords(it))
		}
		if more := len(items) - len(named); more > 0 {
			named = append(named, fmt.Sprintf("and %d more", more))
		}
	}
	what := fmt.Sprintf("the fixer pushed %s with %s of the factory's local review left at its cap, which no re-review of magnum's reads "+
		"in a manual repository", textx.ShortSHA(t.Confirmed), textx.Count(n, "finding", "findings"))
	if len(named) > 0 {
		what += ": " + strings.Join(named, ", ")
	}
	return what + " (read " + filepath.Join(dir, reviewRoundFile(p.N)) + ")"
}

// localLeftWords names a local round's finding it: its priority, its place
// and its title on one line, cut: `P2 app/models/offer.rb:50 "the total
// skips the last item"`.
func localLeftWords(it ReviewItem) string {
	title := `"` + strings.ReplaceAll(textx.Clip(strings.Join(strings.Fields(it.Title), " "), 100), `"`, "'") + `"`
	place := it.Path
	if place != "" && it.Line > 0 {
		place += fmt.Sprintf(":%d", it.Line)
	}
	return strings.Join(slices.DeleteFunc([]string{it.Severity, place, title}, func(s string) bool { return s == "" }), " ")
}

// keptHead is PR work w's head as magnum's registry has it when magnum's row
// of the PR takes no attention of the factory's: an ineligible PR of a
// manual repository (magnum's engine raises the factory's attention on a
// reviewed PR alone, and such a PR is reviewed only when you ask). The
// loop's end then keeps its attention (raiseAttention: loopAttention.Kept).
// "" for any other PR, and when magnum's registry cannot be read: the raise
// is asked as before, and magnum answers it.
func (e *Engine) keptHead(ctx context.Context, w registry.PRWork) string {
	if !e.manualRepo(w.Repo) || e.d.Fixes == nil {
		return ""
	}
	look, err := e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil || !look.Found || look.PR.State != store.PRIneligible {
		return ""
	}
	return look.PR.HeadSHA
}

// keptAttention is the message of the attention the end of in's loop kept
// (loopAttention.Kept), as magnum would store it (fixwork.AttentionMessage),
// while it stands: the loop is held for you with it, not lifted, and pr's
// head is the head it was kept at or one the factory pushed (magnum's poll
// may read the end's push after the end); someone else's push moves the PR
// on, as it moves magnum's row out of an attention. The look takes it as
// the PR's attention of kind fix (lookFacts), so its verdict needs you
// (rule 2) as for every other end that needs you. An end that asks for the
// fixer's calls alone (attention.FixCallsAlone) is not taken: its calls are
// in the other reviewers' items the loop was handed, which the look's
// handed rule (rule 8) holds, and a new item of a person's starts the next
// loop beside them. "" for none.
func keptAttention(in lookInput, pr store.PR) string {
	a := in.loop.Attention
	switch {
	case !in.hasLoop || in.w.Phase != registry.PRWorkHeld || a == nil || a.Kept == "" || !a.Lifted.IsZero() || !in.loop.leftToYou():
		return ""
	case pr.HeadSHA != a.Kept && !slices.ContainsFunc(in.w.Pushed, func(p fixwork.CIPush) bool { return p.Head == pr.HeadSHA }):
		return ""
	}
	if msg := fixwork.AttentionMessage(a.Why); !attention.FixCallsAlone(msg) {
		return msg
	}
	return ""
}
