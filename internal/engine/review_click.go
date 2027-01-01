package engine

// "Review again" from a click in Slack (clicks.go; DECISIONS "magnum takes
// a review from a click in Slack"): the forced review of `magnum review`,
// of a PR that needs attention. The click is bound to the head and the
// attention its button was made for only until the daemon takes it, and it
// lifts nothing that `magnum review` lifts or interrupts: while a pause, a
// snooze, a mute, a pin, a Codex flag, the memory hold or other work on the
// PR stands, it is refused and nothing changes (clickHeld).

import (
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
)

// ReviewAgainFacts are what decides whether a button may offer another
// review of a PR (ReviewAgainFactsOf reads them).
type ReviewAgainFacts struct {
	PRID       int64
	State      string // automation state (prs.state)
	GHState    string
	Head       string
	Attention  string    // the kind of its attention (attention.Kinds)
	Since      time.Time // since when it is up (store.BoardRow.AttentionSince)
	Failure    attention.Failure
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
		why = "Magnum does not know since when the PR needs your attention"
	case !f.Watched:
		why = "Magnum does not watch the PR's repository"
	case f.CodexHeld:
		why = "Codex flagged the PR: Magnum does not review it again"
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
		return "a command keeps its slot busy: Magnum reviews the PR once that ends"
	case attention.KindReviewHeld:
		return "a held review waits for you to edit or post it"
	case attention.KindAgentBusy:
		return "an agent of the PR is still busy: Magnum reviews the PR once it is idle"
	}
	return "Magnum does not know why the PR needs your attention"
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
	data, err := st.AttentionRaiseData(ctx, prID)
	if err != nil {
		return ReviewAgainFacts{}, err
	}
	f.Failure = attention.FailureOf(data)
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

// reviewClicked answers a click for another review: refused with nothing
// changed, or taken, and from then on it is the forced review of `magnum
// review`. The registry compares the offer with the PR in the transaction
// that forces it.
func (e *Engine) reviewClicked(ctx context.Context, p ReviewPayload) (string, error) {
	if !reflect.DeepEqual(p, ReviewPayload{PRTarget: p.PRTarget, Click: p.Click, Expect: p.Expect}) {
		return "", errors.New("a review from Slack takes no options: use `magnum review`")
	}
	if err := e.mayClick(ctx, p.Click); err != nil {
		return "", err
	}
	x := *p.Expect
	take := store.ReviewTake{MaxAge: clickTTL, AttentionKey: KVPRAttention(x.PRID), To: store.PRQueued, Set: forcedNow,
		Drop:  []string{store.KVPRDryRun(x.PRID)}, // a forced review posts, whatever an earlier one was (markDryRun)
		Click: store.Click{Receipt: p.Receipt, PRID: x.PRID, Head: x.Head, Attention: x.Attention, AttentionSince: x.Since}}
	if _, taken, err := e.st.ClickByReceipt(ctx, p.Receipt); err != nil || taken {
		if err != nil {
			return "", e.clickFailed(ctx, err, p.Click)
		}
		c, _, err := e.st.TakeReviewClick(ctx, take) // its first result, and nothing done
		return c.Result, e.clickRefused(ctx, err, p.Click)
	}
	repo, pr, err := e.reviewOffered(ctx, p)
	if err != nil {
		return "", err
	}
	take.To = claimableState(pr)
	take.Click.Result = fmt.Sprintf("queued %s#%d (%s, forced)", repo.FullName(), pr.Number, take.To)
	c, first, err := e.st.TakeReviewClick(ctx, take)
	if err != nil {
		return "", e.clickRefused(ctx, err, p.Click)
	}
	if !first {
		return c.Result, nil
	}
	e.reviewForced(ctx, repo, pr, ReviewPayload{}, nil, "a click in Slack", take.To)
	if ok, _ := e.identityHealthy(ctx, pr.Identity); !ok {
		e.warmIdentities(ctx, false) // as requestReview: the round does not wait for the periodic check
	}
	return c.Result, nil
}

// reviewOffered is the PR of p when the button of p would be made for it
// now and nothing holds the click (clickHeld), else why not, in words that
// hold no error (clickFailed).
func (e *Engine) reviewOffered(ctx context.Context, p ReviewPayload) (store.Repo, store.PR, error) {
	repo, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		return repo, pr, e.clickFailed(ctx, err, p.Click)
	}
	if pr.ID != p.Expect.PRID {
		return repo, pr, errors.New("the button was made for another PR")
	}
	f, err := ReviewAgainFactsOf(ctx, e.st, e.cfg, pr.ID)
	if err != nil {
		return repo, pr, e.clickFailed(ctx, err, p.Click)
	}
	now, why := OfferReviewAgain(f)
	switch {
	case why != "":
		return repo, pr, errors.New(why)
	case now.Head != p.Expect.Head:
		return repo, pr, errors.New(store.NewerCommit)
	case now.Attention != p.Expect.Attention || !now.Since.Equal(p.Expect.Since):
		return repo, pr, errors.New("the PR needs your attention again since, so this button is of an earlier time")
	}
	why, err = e.clickHeld(ctx, repo, pr)
	if err != nil {
		return repo, pr, e.clickFailed(ctx, err, p.Click)
	}
	if why != "" {
		return repo, pr, errors.New(why)
	}
	return repo, pr, nil
}

// clickHeld is what holds a click for a review of pr back, in fixed words
// ("" = nothing): what `magnum review` lifts, passes or interrupts, which
// only a person in magnum may do. The reason you or magnum gave a hold is
// left out: it can hold a path or an error.
func (e *Engine) clickHeld(ctx context.Context, repo store.Repo, pr store.PR) (string, error) {
	for _, key := range []string{store.KVDaemonPaused, store.KVWatchPaused(repo.WatchOwner), KVPRSnooze(pr.ID)} {
		if _, _, err := e.st.GetKV(ctx, key); err != nil { // the looks below take a failed read for no hold
			return "", err
		}
	}
	if why, err := e.clickFlagged(ctx, pr); why != "" || err != nil {
		return why, err
	}
	if why, err := e.clickBusy(ctx, repo, pr); why != "" || err != nil {
		return why, err
	}
	// The pins are read once no other work holds the PR: a `magnum open` pins
	// it right before it lets go of it.
	pr, err := e.st.PRByID(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	slot, has, err := e.slotOf(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	if e.userPause(ctx) != "" {
		return "Magnum is paused: resume it first", nil
	}
	if v, _ := e.getKV(ctx, store.KVWatchPaused(repo.WatchOwner)); v != "" {
		return "the reviews of the PR's repository are paused: resume them in Magnum first", nil
	}
	// The roles of the forced round, as dispatch picks them: a forced round is
	// no delta check, completion or local check.
	kind := kindFor(pr)
	toRun, err := e.jobRoles(ctx, e.cfg.WatchFor(repo.FullName()), &roundJob{pr: pr, kind: kind,
		sameHead: kind == pipeline.KindRereview && e.sameHeadDue(ctx, pr)})
	if err != nil {
		return "", err
	}
	if kind, _ := e.kindPause(ctx, agentKinds(toRun)); kind != "" {
		return "Magnum paused " + kind + ", which reviews the PR: wait for the end of the pause, or resume it in Magnum", nil
	}
	if s, ok := e.snoozeOf(ctx, pr.ID, e.now()); ok {
		return "the PR is snoozed until " + waitClock(s.Until, e.now()), nil
	}
	if isPinned(pr, slot, has) {
		return "the PR is pinned: unpin it in Magnum first", nil
	}
	if e.mem.hold.on.Load() != nil { // also one that lets a round start: dispatch counts no forced round against it
		return "the machine is short of memory, so Magnum takes no review from Slack now: try again later", nil
	}
	return "", nil
}

// clickFlagged is clickHeld for the PR's Codex flag, its own or one that the
// factory's stack links give it, read now.
func (e *Engine) clickFlagged(ctx context.Context, pr store.PR) (string, error) {
	f, ok := e.codexFlagNow(ctx, pr.ID)
	if !ok {
		return "", nil
	}
	held, ok := f.Held(e.cfg)
	switch {
	case !ok: // its fallback judge reviews the PR
		return "", nil
	case held.unread:
		return "", errors.New(held.Sentence(fmt.Sprintf("PR %d", pr.ID)))
	}
	return "Codex flagged the PR: Magnum does not review it again", nil
}

// clickBusy is clickHeld for other work on the PR.
func (e *Engine) clickBusy(ctx context.Context, repo store.Repo, pr store.PR) (string, error) {
	if e.factoryReviewRefusal(ctx, pr, fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)) != "" {
		if v, ok := e.leaseOf(ctx, pr); ok && v.err != nil {
			return "", fmt.Errorf("the factory's fix loop: %w", v.err)
		}
		return "the factory works on the PR and asks for its own review", nil
	}
	switch {
	case e.whiteboardHolds(pr.ID):
		return "Magnum writes a whiteboard of the PR: try again when it is done", nil
	case slices.Contains(store.InFlightStates, pr.State) || e.reserved(pr.ID):
		return "Magnum works on the PR already", nil
	}
	return "", nil
}
