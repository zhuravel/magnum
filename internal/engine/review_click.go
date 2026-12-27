package engine

// "Review again" from a click in Slack (clicks.go; DECISIONS "magnum takes
// a review from a click in Slack"): an ordinary forced round of a PR that
// needs attention, bound to the head and the attention its button was made
// for. While the click is open (store.OpenReviewClick) and the PR is forced,
// every round of the PR is the click's, also after a restart of the daemon:
// one that finds another head stops before it posts (offeredHead), and the
// tick then ends the click and gives the PR back to its usual course
// (endReviewClicks). A pin, a pause, a mute, a snooze and the memory hold
// keep their force over it, which a `magnum review` passes.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// errNewerCommit ends a round that a click asked for and that found another
// head than the one offered.
var errNewerCommit = errors.New(store.NewerCommit)

// newerCommitRetry is how long a PR waits for the poll to see the head its
// clicked round found: the push then takes its usual course, as any other.
const newerCommitRetry = 2 * time.Minute

// ReviewAgainFacts are what decides whether a button may offer another
// review of a PR (ReviewAgainFactsOf reads them).
type ReviewAgainFacts struct {
	PRID       int64
	State      string // automation state (prs.state)
	GHState    string
	Head       string
	Attention  string    // the kind of its attention (attention.Kinds)
	Since      time.Time // since when it is up (store.BoardRow.AttentionSince)
	Watched    bool
	Muted      bool
	CodexHeld  bool // Codex flagged it, and no fallback judge takes it over
	HeldReview bool // a held review waits for you
	Fixing     bool // a fix loop works on its findings
}

// OfferReviewAgain is what a button for another review of the PR of f is
// made for, or why it gets none, in plain words ("" when it may have one).
// Only an attention that another round of the same head can end is offered
// one: a round that failed (attention.KindFailed), an agent's API that was
// overloaded (KindOverloaded) and a judge that posted nothing
// (KindNoReview). Each other kind waits for another act of yours, and so
// does one this build does not know.
func OfferReviewAgain(f ReviewAgainFacts) (ReviewExpect, string) {
	why := ""
	switch {
	case f.GHState != store.GHOpen:
		why = "the PR is not open"
	case f.State != store.PRNeedsAttention:
		why = "the PR does not need your attention"
	case otherAct(f.Attention) != "":
		why = otherAct(f.Attention)
	case f.Since.IsZero() || f.Head == "":
		why = "magnum does not know since when the PR needs your attention"
	case !f.Watched:
		why = "magnum does not watch the PR's repository"
	case f.CodexHeld:
		why = "Codex flagged the PR: magnum does not review it again"
	case f.HeldReview:
		why = otherAct(attention.KindReviewHeld)
	case f.Fixing:
		why = "a fix of the PR's findings is under way"
	case f.Muted:
		why = "the PR is muted"
	default:
		return ReviewExpect{PRID: f.PRID, Head: f.Head, Attention: f.Attention, Since: f.Since}, ""
	}
	return ReviewExpect{}, why
}

// otherAct is what an attention of kind waits for when that is not another
// review ("" when a review may end it).
func otherAct(kind string) string {
	switch kind {
	case attention.KindFailed, attention.KindOverloaded, attention.KindNoReview:
		return ""
	case attention.KindBlocked:
		return "the judge reported a blocker or waits on a dialog: look at its pane first"
	case attention.KindIdentityError:
		return "the judge's identity check failed: it needs a login first"
	case attention.KindIdentityLeak:
		return "a review was posted under another login: check it and the token first"
	case attention.KindFix:
		return "the fix of its findings needs your decision"
	case attention.KindShellHold:
		return "a command keeps its slot busy: magnum reviews the PR once that ends"
	case attention.KindReviewHeld:
		return "a held review waits for you to edit or post it"
	case attention.KindAgentBusy:
		return "an agent of the PR is still busy: magnum reviews the PR once it is idle"
	}
	return "magnum does not know why the PR needs your attention"
}

// ReviewAgainFactsOf reads the facts of the PR prID from the registry.
func ReviewAgainFactsOf(ctx context.Context, st *store.Store, cfg *config.Config, prID int64) (ReviewAgainFacts, error) {
	pr, err := st.PRByID(ctx, prID)
	if err != nil {
		return ReviewAgainFacts{}, err
	}
	repo, err := st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return ReviewAgainFacts{}, err
	}
	f := ReviewAgainFacts{PRID: pr.ID, State: pr.State, GHState: pr.GHState, Head: pr.HeadSHA, Muted: pr.Muted,
		Watched: cfg.WatchFor(repo.FullName()) != nil}
	if f.Since, err = st.AttentionRaisedAt(ctx, prID); err != nil {
		return ReviewAgainFacts{}, err
	}
	if f.Attention, _, err = st.GetKV(ctx, KVPRAttention(prID)); err != nil {
		return ReviewAgainFacts{}, err
	}
	if _, f.HeldReview, err = st.GetKV(ctx, KVPRScopeHold(prID)); err != nil {
		return ReviewAgainFacts{}, err
	}
	if _, f.Fixing, err = st.GetKV(ctx, KVPRFix(prID)); err != nil {
		return ReviewAgainFacts{}, err
	}
	raw, flagged, err := st.GetKV(ctx, store.KVPRCodexFlag(prID))
	if err != nil {
		return ReviewAgainFacts{}, err
	}
	if flagged {
		_, f.CodexHeld = ParseCodexFlag(raw).Held(cfg)
	}
	return f, nil
}

// reviewClicked answers a click for another review. Everything a `magnum
// review` refuses is refused here too, and the registry compares the offer
// with the PR in the transaction that forces it.
func (e *Engine) reviewClicked(ctx context.Context, p ReviewPayload) (string, error) {
	if !reflect.DeepEqual(p, ReviewPayload{PRTarget: p.PRTarget, Click: p.Click, Expect: p.Expect}) {
		return "", errors.New("a review from Slack takes no options: use `magnum review`")
	}
	if err := e.mayClick(ctx, p.Click); err != nil {
		return "", err
	}
	x := *p.Expect
	take := store.ReviewTake{MaxAge: clickTTL, AttentionKey: KVPRAttention(x.PRID), To: store.PRQueued,
		Click: store.Click{Receipt: p.Receipt, PRID: x.PRID, Head: x.Head, Attention: x.Attention, AttentionSince: x.Since}}
	if _, taken, err := e.st.ClickByReceipt(ctx, p.Receipt); err != nil || taken {
		if err != nil {
			return "", err
		}
		c, _, err := e.st.TakeReviewClick(ctx, take) // its first result, and nothing done
		return c.Result, clickRefused(err)
	}
	t, err := e.reviewOffered(ctx, p)
	if err != nil {
		return "", err
	}
	e.endReviewClick(ctx, t.pr.ID, "the review ended, and the PR needs your attention again") // an earlier click, whose round is over
	if _, err := e.markDryRun(ctx, t.pr, false); err != nil {
		return "", err
	}
	e.delKV(ctx, kvPRRedecide(t.pr.ID)) // this request is a review, whatever an earlier one asked
	take.To = claimableState(t.pr)
	take.Click.Result = fmt.Sprintf("queued %s#%d (%s, forced) at %s", t.repo.FullName(), t.pr.Number, take.To, textx.ShortSHA(x.Head)) + e.clickWaits(ctx, t)
	take.Set = forcedNow
	c, first, err := e.st.TakeReviewClick(ctx, take)
	if err != nil {
		return "", clickRefused(err)
	}
	if !first {
		return c.Result, nil
	}
	const by = "a click in Slack"
	e.keepFixRef(ctx, t.repo, t.pr, ReviewPayload{}, by)
	e.event(ctx, "info", prSubject(t.repo, t.pr.Number), "pr.forced", fmt.Sprintf("%s: %s → %s (forced, %s alone)", by, t.pr.State, take.To, textx.ShortSHA(x.Head)),
		map[string]any{"by": forcedBy(by, p), "head_sha": x.Head, "surface": SurfaceSlack})
	if ok, _ := e.identityHealthy(ctx, t.pr.Identity); !ok {
		e.warmIdentities(ctx, false) // as requestReview: the round does not wait for the periodic check
	}
	return c.Result, nil
}

// reviewOffered is the PR of p when the button of p would be made for it
// now, else why not.
func (e *Engine) reviewOffered(ctx context.Context, p ReviewPayload) (reviewTarget, error) {
	_, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		return reviewTarget{}, err
	}
	if pr.ID != p.Expect.PRID {
		return reviewTarget{}, errors.New("the button was made for another PR")
	}
	f, err := ReviewAgainFactsOf(ctx, e.st, e.cfg, pr.ID)
	if err != nil {
		return reviewTarget{}, err
	}
	now, why := OfferReviewAgain(f)
	switch {
	case why != "":
		return reviewTarget{}, errors.New(why)
	case now.Head != p.Expect.Head:
		return reviewTarget{}, errNewerCommit
	case now.Attention != p.Expect.Attention || !now.Since.Equal(p.Expect.Since):
		return reviewTarget{}, errors.New("the PR needs your attention again since, so this button is of an earlier time")
	}
	return e.reviewTarget(ctx, p)
}

// forcedNow makes a PR's next round a forced one, due now.
func forcedNow(u *store.PRUpdate) {
	u.Set("forced", true)
	u.Set("next_eligible_at", nil)
	u.Set("next_attempt_at", nil)
	u.Set("attempts", 0)
	u.Set("skip_reason", nil)
	u.Set("last_error", nil)
}

// clickWaits is reviewWaits for a clicked round, which your own holds hold
// too.
func (e *Engine) clickWaits(ctx context.Context, t reviewTarget) string {
	res := e.reviewWaits(ctx, t.w, t.pr, t.pr.Identity)
	if why := e.userPause(ctx); why != "" {
		res += "; waiting: " + why
	}
	if s, ok := e.snoozeOf(ctx, t.pr.ID, e.now()); ok {
		res += "; waiting: snoozed until " + waitClock(s.Until, e.now())
	}
	if t.pr.Pinned {
		res += "; waiting: the PR is pinned"
	}
	return res
}

// endReviewClick ends the open click for a review of PR prID, when it has
// one.
func (e *Engine) endReviewClick(ctx context.Context, prID int64, outcome string) {
	c, ok, err := e.st.OpenReviewClick(ctx, prID)
	if err == nil && ok {
		err = e.st.EndClick(ctx, c.Receipt, outcome)
	}
	if err != nil {
		e.warnUnlessStopped(ctx, err, "end a click's review", "pr", prID)
	}
}

// clickedReview reports whether a click in Slack forced pr's next round. A
// registry that cannot be read answers yes, which holds a round, never
// starts one.
func (e *Engine) clickedReview(ctx context.Context, pr store.PR) bool {
	if !pr.Forced {
		return false
	}
	_, ok, err := e.st.OpenReviewClick(ctx, pr.ID)
	return ok || err != nil
}

// clickedReviews are the PRs whose review a click asked for and that has
// not ended.
func (e *Engine) clickedReviews(ctx context.Context) map[int64]bool {
	clicks, err := e.st.OpenReviewClicks(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "dispatch: clicks")
	}
	out := map[int64]bool{}
	for _, c := range clicks {
		out[c.PRID] = true
	}
	return out
}

// bindClick binds job to the click that asked for its round, if one did. It
// reports false for a click that is over, or that cannot be read: no round
// starts then, and the next tick ends the click (endReviewClicks).
func (e *Engine) bindClick(ctx context.Context, job *roundJob) bool {
	if !job.pr.Forced {
		return true
	}
	c, ok, err := e.st.OpenReviewClick(ctx, job.pr.ID)
	switch {
	case err != nil:
		e.warnUnlessStopped(ctx, err, "dispatch: a click", "pr", job.pr.ID)
		return false
	case !ok:
		return true
	case job.pr.GHState != store.GHOpen || e.clickMoved(ctx, c, job.pr):
		return false
	}
	job.click = &c
	return true
}

// offeredHead is errNewerCommit when a click asked for job's round and head,
// which the round found ("" = none yet), is not the one it was offered for.
// The click then remembers it, so no later round of it starts, also when the
// daemon restarts before the poll sees the push.
func (e *Engine) offeredHead(ctx context.Context, job *roundJob, head string) error {
	if job.click == nil || head == "" || head == job.click.Head {
		return nil
	}
	if err := e.st.NoteClickMoved(ctx, job.click.Receipt, head); err != nil {
		e.warnUnlessStopped(ctx, err, "a click's review found a newer commit", "pr", job.pr.ID)
	}
	return errNewerCommit
}

// setupMoved settles a clicked round whose checkout found another head: no
// failure and no attempt, and its slot is held again.
func (e *Engine) setupMoved(ctx context.Context, job *roundJob) pipeline.RoundResult {
	if job.hasSlot {
		_ = e.st.TransitionSlot(ctx, job.slot.ID, []string{store.SlotClaimed}, store.SlotHeld, nil)
	}
	if pr, err := e.st.PRByID(ctx, job.pr.ID); err != nil {
		e.log.Warn("a clicked round found a newer commit and the PR is gone", "pr", job.pr.ID, "err", err)
	} else {
		e.retryOrAttention(ctx, job, pr, []string{store.PRClaiming}, claimableState(pr), store.NewerCommit, false, time.Time{})
	}
	return pipeline.RoundResult{Outcome: pipeline.OutcomeStopped, Error: store.NewerCommit}
}

// clickMoved reports whether the review of c is over because pr's head is
// not the offered one. A paused round whose judge may have posted its
// review already, or may be about to, is not: that review is of the offered
// head, and continuing the round adopts it.
func (e *Engine) clickMoved(ctx context.Context, c store.Click, pr store.PR) bool {
	if !c.Moved(pr.HeadSHA) {
		return false
	}
	return pr.State != store.PRPaused || c.MovedTo != "" || !e.judgeMayPost(ctx, pr)
}

// judgeMayPost reports whether the judge of pr's paused round has posted
// its review, or may be at work on it: anything but a turn that a limit, a
// login or an overload ended without one.
func (e *Engine) judgeMayPost(ctx context.Context, pr store.PR) bool {
	if !e.judgePrompted(ctx, pr) {
		return false
	}
	runs, err := e.st.RunsByPR(ctx, pr.ID)
	if err != nil {
		return true
	}
	j := e.latestJudge(runs)
	if j.prompted == nil {
		return false
	}
	if j.prompted.State != store.RunFailed || deref(j.prompted.Outcome) == pipeline.OutcomeStopped {
		return true
	}
	role, ok := e.cfg.RoleByNameOrAlias(nil, j.prompted.Role)
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	return !ok || err != nil || e.judgePosted(repo, pr, j, role)
}

// endReviewClicks ends, on the tick and before dispatch, the clicks whose
// review is over: its round ended, the PR closed, or the PR's head is not
// the offered one any more, which gives the PR back to its usual course.
func (e *Engine) endReviewClicks(ctx context.Context) {
	if e.d.DryRun {
		return
	}
	clicks, err := e.st.OpenReviewClicks(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the clicks in Slack")
		return
	}
	for _, c := range clicks {
		if e.roundActive(c.PRID) {
			continue
		}
		pr, err := e.st.PRByID(ctx, c.PRID)
		switch {
		case err != nil:
			e.warnUnlessStopped(ctx, err, "a click's PR", "pr", c.PRID)
		case !pr.Forced:
			e.endReviewClick(ctx, pr.ID, clickedEnd(c, pr))
		case pr.GHState != store.GHOpen:
			if err := e.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) { u.Set("forced", false) }); err != nil {
				e.warnUnlessStopped(ctx, err, "a click's PR closed", "pr", pr.ID)
				continue
			}
			e.endReviewClick(ctx, pr.ID, "the PR was closed")
		case slices.Contains([]string{store.PRQueued, store.PRRereviewPending, store.PRPaused}, pr.State) && e.clickMoved(ctx, c, pr):
			if err := e.returnMoved(ctx, c, pr); err != nil {
				e.log.Info("a clicked review found a newer commit: the PR moved on", "pr", pr.ID, "err", err)
			}
		}
	}
}

// clickedEnd is how the review of c ended, from its PR, which no round of
// the click holds any more.
func clickedEnd(c store.Click, pr store.PR) string {
	switch {
	case pr.ReviewedAt != nil && !pr.ReviewedAt.Before(c.At) && deref(pr.ReviewedSHA) == c.Head:
		return "reviewed"
	case c.Moved(pr.HeadSHA):
		return store.NewerCommit
	case pr.State == store.PRNeedsAttention:
		return "the review ended, and the PR needs your attention again"
	}
	return "the review was stopped"
}

// returnMoved ends the review of c, whose PR has a newer commit: the PR is
// no longer forced, and the push takes its usual course, at once when the
// poll saw it, else once it does.
func (e *Engine) returnMoved(ctx context.Context, c store.Click, pr store.PR) error {
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return err
	}
	seen, now := pr.HeadSHA != c.Head, e.now()
	err = e.st.TransitionPR(ctx, pr.ID, []string{pr.State}, claimableState(pr), func(u *store.PRUpdate) {
		u.Where("head_sha", pr.HeadSHA)
		u.Set("forced", false)
		u.Set("attempts", 0)
		u.Set("last_error", nil)
		if seen {
			u.Set("next_attempt_at", nil)
		} else {
			u.Set("next_attempt_at", now.Add(newerCommitRetry))
		}
	})
	if err != nil {
		return err
	}
	e.endReviewClick(ctx, pr.ID, store.NewerCommit)
	e.delKV(ctx, KVPRDeltaCheck(pr.ID), kvPRFullPassRound(pr.ID), kvPRApprovalHoldRound(pr.ID)) // a paused round's kind ends with it (finish)
	head := cmp.Or(c.MovedTo, pr.HeadSHA)
	if seen {
		head = pr.HeadSHA
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.click_moved",
		fmt.Sprintf("the review a click in Slack asked for ended: %s, %s after the offered %s; the PR takes its usual course",
			store.NewerCommit, textx.ShortSHA(head), textx.ShortSHA(c.Head)), map[string]any{"offered_sha": c.Head, "head_sha": head})
	w := e.cfg.WatchFor(repo.FullName())
	if !seen || w == nil {
		return nil
	}
	if pr, err = e.st.PRByID(ctx, pr.ID); err != nil {
		return err
	}
	return e.settleNewHead(ctx, repo, *w, pr, now)
}
