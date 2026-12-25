package eligibility

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// replyDaemon is schedDaemon with the shipped reply keys: a 3m debounce and
// one reply round per PR and head every 2h.
func replyDaemon() config.Daemon {
	d := schedDaemon()
	d.ReplyDebounce = dur(3 * time.Minute)
	d.ReplyMinInterval = dur(2 * time.Hour)
	return d
}

// A reply on the reviewed head waits only the reply debounce after the last
// reply: the quiet period, the re-review interval and the daily cap do not
// hold it (the round re-decides threads; no code changed).
func TestThrottleRepliesWaitOnlyTheDebounceAfterTheLastReply(t *testing.T) {
	d := replyDaemon()
	d.MaxRoundsPerPRPerDay = 2
	f := PRFacts{ReviewedSHA: reviewed, HeadChangedAt: ago(time.Minute), PendingSince: ago(time.Minute),
		LastRoundStartedAt: ago(5 * time.Minute), RoundsToday: 2}

	f.RepliedAt = ago(time.Minute)
	got := Throttle(d, f, now)
	wantDecision(t, got, false, now.Add(2*time.Minute), ReasonReplies)
	if got.Rule != RuleReplies {
		t.Fatalf("rule = %q, want %q", got.Rule, RuleReplies)
	}

	f.RepliedAt = ago(3 * time.Minute)
	wantDecision(t, Throttle(d, f, now), true, now, "")
}

// At most one reply round per PR and head every reply_min_interval, counted
// from the start of the last one on that head.
func TestThrottleRepliesComeAtMostOncePerHeadEveryInterval(t *testing.T) {
	d := replyDaemon()
	f := reviewedFacts()
	f.RepliedAt = ago(10 * time.Minute)
	f.ReplyRoundAt = ago(30 * time.Minute)
	got := Throttle(d, f, now)
	wantDecision(t, got, false, now.Add(90*time.Minute), ReasonReplies)
	if got.Rule != RuleReplyInterval {
		t.Fatalf("rule = %q, want %q", got.Rule, RuleReplyInterval)
	}
	f.ReplyRoundAt = ago(2 * time.Hour)
	wantDecision(t, Throttle(d, f, now), true, now, "")

	d.ReplyMinInterval = dur(0)
	f.ReplyRoundAt = ago(time.Minute)
	wantDecision(t, Throttle(d, f, now), true, now, "")
}

// A review request wins over replies: it skips the reply interval too, and
// waits its own debounce.
func TestThrottleARequestWinsOverReplies(t *testing.T) {
	d := replyDaemon()
	f := reviewedFacts()
	f.RepliedAt = ago(10 * time.Second)
	f.ReplyRoundAt = ago(time.Minute)
	f.RequestedAt = ago(2 * time.Minute)
	wantDecision(t, Throttle(d, f, now), true, now, "")
}

// The live case (talkable#11483, 2026-10-13): CI finished red on the head
// magnum had just reviewed, and nothing looked at it again. A judge check of
// that red CI (CIRedAt) is no push and has nothing to wait for: the quiet
// period, the re-review interval, the daily cap and the reply debounce and
// interval do not hold it; a snooze does, and a review request still wins
// with its own debounce.
func TestThrottleACIFollowUpWaitsOnlyForASnooze(t *testing.T) {
	d := replyDaemon()
	d.MaxRoundsPerPRPerDay = 2
	f := PRFacts{ReviewedSHA: reviewed, HeadChangedAt: ago(time.Minute), PendingSince: ago(time.Minute),
		LastRoundStartedAt: ago(5 * time.Minute), RoundsToday: 2,
		RepliedAt: ago(time.Minute), ReplyRoundAt: ago(10 * time.Minute)}
	if got := Throttle(d, f, now); got.Ready {
		t.Fatalf("without CI red: %+v, want the reply debounce", got)
	}

	f.CIRedAt = ago(30 * time.Second)
	wantDecision(t, Throttle(d, f, now), true, now, "")
	f.RepliedAt, f.ReplyRoundAt = time.Time{}, time.Time{}
	wantDecision(t, Throttle(d, f, now), true, now, "")

	f.SnoozedUntil = now.Add(time.Hour)
	got := Throttle(d, f, now)
	wantDecision(t, got, false, now.Add(time.Hour), ReasonSnoozed)
	if got.Rule != RuleSnoozed {
		t.Fatalf("rule = %q, want %q", got.Rule, RuleSnoozed)
	}

	f.RequestedAt = ago(10 * time.Second)
	wantDecision(t, Throttle(d, f, now), false, f.RequestedAt.Add(time.Minute), ReasonRequested)
}

// A completion of a clean review that went without a reviewer (CompleteAt)
// runs that reviewer again on the head the review covered: no push came,
// so the quiet period, the re-review interval and the daily cap do not
// hold it; a snooze does.
func TestThrottleACompletionWaitsOnlyForASnooze(t *testing.T) {
	d := replyDaemon()
	d.MaxRoundsPerPRPerDay = 2
	f := PRFacts{ReviewedSHA: reviewed, HeadChangedAt: ago(time.Minute), PendingSince: ago(time.Minute),
		LastRoundStartedAt: ago(5 * time.Minute), RoundsToday: 2}
	if got := Throttle(d, f, now); got.Ready {
		t.Fatalf("without a completion: %+v, want the quiet period, the interval or the cap", got)
	}
	f.CompleteAt = ago(30 * time.Second)
	wantDecision(t, Throttle(d, f, now), true, now, "")
	f.SnoozedUntil = now.Add(time.Hour)
	wantDecision(t, Throttle(d, f, now), false, now.Add(time.Hour), ReasonSnoozed)
}

// The round that adopts a judge's late review (LateAt: the judge posted the
// head's review after its round ended without its result) prompts nothing:
// the quiet period, the re-review interval (the operator's own 2 hours on
// 2026-11-05) and the daily cap do not hold it; a snooze does.
func TestThrottleTheRoundOfALateResultWaitsOnlyForASnooze(t *testing.T) {
	d := replyDaemon()
	d.MaxRoundsPerPRPerDay = 2
	d.OwnMinRereviewInterval.Duration = 2 * time.Hour
	f := PRFacts{ReviewedSHA: reviewed, HeadChangedAt: ago(time.Minute), PendingSince: ago(time.Minute), Own: true,
		LastRoundStartedAt: ago(30 * time.Minute), RoundsToday: 2}
	if got := Throttle(d, f, now); got.Ready {
		t.Fatalf("without a late result: %+v, want the quiet period, the interval or the cap", got)
	}
	f.LateAt = ago(10 * time.Second)
	wantDecision(t, Throttle(d, f, now), true, now, "")
	f.SnoozedUntil = now.Add(time.Hour)
	wantDecision(t, Throttle(d, f, now), false, now.Add(time.Hour), ReasonSnoozed)
}

// A round the judge's provider refused is done again by the PR's other judge
// at once (FallbackAt): the interval, the daily cap, the small delta and the
// reply rules do not hold it, a snooze does, and a push holds it for its
// quiet period only when it came after the refusal.
func TestARefusedRoundsFollowUpPassesTheReReviewRules(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	d := config.Daemon{PushQuietPeriod: config.Duration{Duration: 5 * time.Minute}, MinRereviewInterval: config.Duration{Duration: time.Hour},
		DraftMinRereviewInterval: config.Duration{Duration: 2 * time.Hour}, MaxRoundsPerPRPerDay: 1, ReplyDebounce: config.Duration{Duration: 10 * time.Minute}}
	f := PRFacts{ReviewedSHA: "a", IsDraft: true, RoundsToday: 1, LastRoundStartedAt: now.Add(-3 * time.Minute),
		HeadChangedAt: now.Add(-4 * time.Minute), RepliedAt: now.Add(-time.Minute), FallbackAt: now.Add(-time.Minute)}
	if td := Throttle(d, f, now); !td.Ready {
		t.Errorf("held by %s until %s", td.Reason, td.NextEligibleAt)
	}
	f.HeadChangedAt = now.Add(-30 * time.Second)
	if td := Throttle(d, f, now); td.Ready || td.Rule != RuleQuiet {
		t.Errorf("a push after the refusal: %+v, want its quiet period", td)
	}
	f.SnoozedUntil = now.Add(time.Hour)
	if td := Throttle(d, f, now); td.Ready || td.Rule != RuleSnoozed {
		t.Errorf("a snoozed PR: %+v, want the snooze", td)
	}
}
