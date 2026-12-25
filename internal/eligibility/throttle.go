package eligibility

import (
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// ThrottleDecision is Throttle's verdict.
type ThrottleDecision struct {
	Ready bool
	// NextEligibleAt is the earliest time every timing rule is satisfied. When
	// Ready it equals the now that was passed in, never the zero time.
	NextEligibleAt time.Time
	// Reason names the rule that is holding the PR back (the one that clears
	// last); empty when Ready.
	Reason string
	// Rule is that rule as a code, for callers that tell the rules apart
	// (the engine's wait reasons); empty when Ready.
	Rule Rule
}

// Rule is a timing rule of Throttle (ThrottleDecision.Rule).
type Rule string

// The rules Throttle applies.
const (
	RuleRequested     Rule = "requested"      // a requested round's debounce
	RuleQuiet         Rule = "quiet"          // the push quiet period
	RuleBurst         Rule = "burst"          // the longer quiet period after a burst of pushes
	RuleInterval      Rule = "interval"       // the minimum re-review interval since the last round
	RuleDraftInterval Rule = "draft_interval" // the same for a draft
	RuleOwnInterval   Rule = "own_interval"   // the same for the operator's own PR
	RuleCap           Rule = "cap"            // the daily round cap
	RuleSmallDelta    Rule = "small_delta"    // the re-review threshold
	RuleReplies       Rule = "replies"        // the reply debounce
	RuleReplyInterval Rule = "reply_interval" // one reply round per PR and head per reply_min_interval
	RuleSnoozed       Rule = "snoozed"        // magnum snooze
)

// Throttle decides whether a PR that is already eligible may start a review
// round at now. It only looks at timing: Muted, filters and quiet hours are
// other decisions. HeadChangedAt, PendingSince and LastRoundStartedAt are
// compared against now; the daily cap day is the calendar day of now in its own
// location, so pass a local time.
//
//   - First review (ReviewedSHA == ""): ready once the head has been quiet for
//     PushQuietPeriod, i.e. HeadChangedAt + PushQuietPeriod <= now. The
//     re-review interval and the daily cap do not apply.
//   - Burst: when at least BurstPushes of PushTimes fall within BurstWindow
//     of the latest one, the quiet period is BurstQuietPeriod instead (when
//     longer). A zero BurstPushes, BurstWindow or BurstQuietPeriod turns
//     the rule off.
//   - Re-review: the same quiet period (counted from the later of HeadChangedAt
//     and PendingSince), and LastRoundStartedAt + MinRereviewInterval
//     (DraftMinRereviewInterval for drafts; zero = MinRereviewInterval) <= now,
//     and RoundsToday < MaxRoundsPerPRPerDay. A cap of zero or less means no
//     cap; a daily cap that is reached holds the PR until the next local
//     midnight. The operator's own PR (Own) waits OwnMinRereviewInterval
//     instead (zero = the interval above); an own draft the longer of it and
//     the draft interval.
//   - Small delta (re-review only): while the unreviewed delta is known
//     (DeltaKnown), adds no file and has fewer than RereviewMinLines changed
//     lines, the PR waits until DeltaSince + RereviewMaxWait; a later push
//     that reaches the threshold is measured again by the caller. A zero
//     RereviewMinLines turns the rule off, and so does a delta that gets a
//     delta check (DeltaCheck): it is cheap, so it does not wait.
//   - Requested (RequestedAt set): every rule above is skipped; the PR waits
//     only RequestDebounce after the later of RequestedAt and HeadChangedAt.
//   - Snoozed (SnoozedUntil after now, no request): the PR waits until then,
//     whatever round it waits for, a reply round's included.
//   - Replies (RepliedAt set, no request): every rule above but the snooze
//     is skipped; the PR waits ReplyDebounce after RepliedAt and
//     ReplyMinInterval after ReplyRoundAt (the caller sets RepliedAt only
//     while no push came since the review: a push wins, and its re-review
//     reads the replies).
//   - CI red (CIRedAt set, no request): a check of the reviewed head failed
//     after its judge was prompted, and a judge check of it is due: every
//     rule above but the snooze is skipped, the reply debounce and interval
//     too, so the PR is ready (the caller sets CIRedAt only while no push
//     came since the review).
//   - A completion (CompleteAt set, no request): the clean review of the
//     reviewed head went without some reviewers' reports, which run again
//     on that head: as for CI red, only the snooze holds it.
//   - A late result (LateAt set, no request): the judge posted the head's
//     review after its round ended without its result, and the next round
//     adopts it: as for CI red, only the snooze holds it.
//   - A refused round (FallbackAt set, no request): the PR's other judge does
//     it again, so the interval, the daily cap, the small delta and the reply
//     rules do not hold it, and the quiet period counts only for a push that
//     came after the refusal.
//   - Forced bypasses all of it: always ready.
//
// A zero timestamp or zero duration never blocks. When several rules hold the
// PR back, NextEligibleAt is the latest of them and Reason names that one
// (ties go to the snooze, then quiet period, then interval, then cap, then
// small delta).
func Throttle(d config.Daemon, f PRFacts, now time.Time) ThrottleDecision {
	if f.Forced {
		return ThrottleDecision{Ready: true, NextEligibleAt: now}
	}
	rereview := f.ReviewedSHA != ""

	var holdUntil time.Time
	var reason string
	var rule Rule
	hold := func(until time.Time, r Rule, why string) {
		if until.After(now) && until.After(holdUntil) {
			holdUntil, rule, reason = until, r, why
		}
	}
	decide := func() ThrottleDecision {
		if holdUntil.IsZero() {
			return ThrottleDecision{Ready: true, NextEligibleAt: now}
		}
		return ThrottleDecision{NextEligibleAt: holdUntil, Reason: reason, Rule: rule}
	}

	if !f.RequestedAt.IsZero() {
		anchor := f.RequestedAt
		if f.HeadChangedAt.After(anchor) {
			anchor = f.HeadChangedAt
		}
		if debounce := d.RequestDebounce.Duration; debounce > 0 {
			hold(anchor.Add(debounce), RuleRequested, fmt.Sprintf("%s (%s)", ReasonRequested, debounce))
		}
		return decide()
	}
	hold(f.SnoozedUntil, RuleSnoozed, ReasonSnoozed)
	if !f.CIRedAt.IsZero() || !f.CompleteAt.IsZero() || !f.LateAt.IsZero() {
		return decide()
	}
	refused := !f.FallbackAt.IsZero()
	if !f.RepliedAt.IsZero() && !refused {
		if debounce := d.ReplyDebounce.Duration; debounce > 0 {
			hold(f.RepliedAt.Add(debounce), RuleReplies, fmt.Sprintf("%s (%s after the last)", ReasonReplies, debounce))
		}
		if gap := d.ReplyMinInterval.Duration; gap > 0 && !f.ReplyRoundAt.IsZero() {
			hold(f.ReplyRoundAt.Add(gap), RuleReplyInterval, fmt.Sprintf("%s (one round per head every %s)", ReasonReplies, gap))
		}
		return decide()
	}

	quiet, quietRule, why := d.PushQuietPeriod.Duration, RuleQuiet, "push quiet period"
	if n := burst(d, f.PushTimes); n > 0 && d.BurstQuietPeriod.Duration > quiet {
		quiet, quietRule = d.BurstQuietPeriod.Duration, RuleBurst
		why = fmt.Sprintf("burst quiet period after %d pushes within %s", n, d.BurstWindow.Duration)
	}
	anchor := f.HeadChangedAt
	if rereview && f.PendingSince.After(anchor) {
		anchor = f.PendingSince
	}
	if quiet > 0 && !anchor.IsZero() && (!refused || anchor.After(f.FallbackAt)) {
		hold(anchor.Add(quiet), quietRule, fmt.Sprintf("waiting for %s (%s)", why, quiet))
	}

	if rereview && !refused {
		interval, intervalRule, name := d.MinRereviewInterval.Duration, RuleInterval, "min re-review interval"
		if f.IsDraft && d.DraftMinRereviewInterval.Duration > 0 {
			interval, intervalRule, name = d.DraftMinRereviewInterval.Duration, RuleDraftInterval, "draft re-review interval"
		}
		if own := d.OwnMinRereviewInterval.Duration; f.Own && own > 0 && (!f.IsDraft || own > interval) {
			interval, intervalRule, name = own, RuleOwnInterval, "own PR interval"
		}
		if interval > 0 && !f.LastRoundStartedAt.IsZero() {
			hold(f.LastRoundStartedAt.Add(interval), intervalRule, fmt.Sprintf("waiting for %s (%s)", name, interval))
		}
		if limit := d.MaxRoundsPerPRPerDay; limit > 0 && f.RoundsToday >= limit {
			hold(nextMidnight(now), RuleCap, fmt.Sprintf("daily round cap reached (%d per day)", limit))
		}
		if SmallDeltaHold(d, f) {
			hold(f.DeltaSince.Add(d.RereviewMaxWait.Duration), RuleSmallDelta, fmt.Sprintf("%s %d/%d lines since the review (at most %s)",
				ReasonSmallDelta, f.DeltaLines, d.RereviewMinLines, d.RereviewMaxWait.Duration))
		}
	}
	return decide()
}

// Reason prefixes of two rules (ThrottleDecision.Rule is the code to tell
// the rules apart by).
const (
	// ReasonRequested starts the reason of a requested round's debounce.
	ReasonRequested = "review requested"
	// ReasonSmallDelta starts the reason of the re-review threshold.
	ReasonSmallDelta = "small delta"
	// ReasonReplies starts the reasons of the reply debounce and interval.
	ReasonReplies = "replies to the review"
	// ReasonSnoozed is the reason of a snooze (magnum snooze).
	ReasonSnoozed = "snoozed"
)

// smallDelta reports whether a measured delta stays under the re-review
// threshold: known, no added file, fewer changed lines than
// RereviewMinLines (0 = no threshold).
func smallDelta(d config.Daemon, f PRFacts) bool {
	return d.RereviewMinLines > 0 && f.DeltaKnown && f.DeltaAddedFiles == 0 && f.DeltaLines < d.RereviewMinLines
}

// SmallDeltaHold reports whether the re-review threshold holds a re-review
// of f: its measured delta is small (smallDelta), gets no delta check
// (DeltaCheck) and has the first push to count the wait from (DeltaSince).
// Throttle holds such a PR until DeltaSince + RereviewMaxWait; the
// dispatcher asks it to know that a re-review it starts is one that waited.
func SmallDeltaHold(d config.Daemon, f PRFacts) bool {
	return smallDelta(d, f) && !DeltaCheck(d, f) && !f.DeltaSince.IsZero()
}

// DeltaCheck reports whether a re-review's delta gets a delta check, a
// judge-only round on the commits since the review, instead of a full round
// after the threshold's wait: DeltaCheck (delta_check) and the threshold
// (RereviewMinLines) are on, and the delta since the reviewed commit is
// readable (DeltaReadable), adds no file and has more than 0 and fewer than
// RereviewMinLines changed code lines. Whether the round is forced or
// requested (then it runs in full) is the caller's business.
func DeltaCheck(d config.Daemon, f PRFacts) bool {
	return d.DeltaCheck && d.RereviewMinLines > 0 && f.ReviewedSHA != "" && f.DeltaReadable &&
		f.DeltaAddedFiles == 0 && f.DeltaLines > 0 && f.DeltaLines < d.RereviewMinLines
}

// burst counts the pushes within d.BurstWindow of the latest one (that one
// included) and returns the count when it reaches d.BurstPushes; 0 otherwise
// or when the rule is off.
func burst(d config.Daemon, pushes []time.Time) int {
	window := d.BurstWindow.Duration
	if d.BurstPushes <= 0 || window <= 0 || d.BurstQuietPeriod.Duration <= 0 || len(pushes) < d.BurstPushes {
		return 0
	}
	var last time.Time
	for _, p := range pushes {
		if p.After(last) {
			last = p
		}
	}
	n := 0
	for _, p := range pushes {
		if !p.IsZero() && last.Sub(p) <= window {
			n++
		}
	}
	if n < d.BurstPushes {
		return 0
	}
	return n
}

// nextMidnight is the start of the day after now, in now's location.
func nextMidnight(now time.Time) time.Time {
	y, m, day := now.Date()
	return time.Date(y, m, day+1, 0, 0, 0, 0, now.Location())
}
