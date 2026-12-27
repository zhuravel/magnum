package engine

// Visible wait reasons: every PR waiting for a round (queued,
// rereview_pending) carries why and until when in one place, KVPRWait,
// which the engine rewrites after each dispatch. The screens read it: the
// dashboard's queue and the board show the compact form (Wait.Short), the
// card and `magnum status <ref>` the sentence with the override hint
// (Wait.Sentence). Before this a PR could sit for hours behind the daily
// cap with no word of it anywhere.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVPRAttention holds why the engine parked a PR in needs_attention (the
// kind attention.Explain takes: failed, blocked, identity_error, …); read
// only while the PR is in that state.
func KVPRAttention(prID int64) string { return fmt.Sprintf("pr.%d.attention", prID) }

// KVPRWait holds why a waiting PR has no round yet (Wait as JSON).
func KVPRWait(prID int64) string { return fmt.Sprintf("pr.%d.wait", prID) }

// Wait reasons (Wait.Reason).
const (
	WaitQuiet         = "quiet"          // the push quiet period
	WaitBurst         = "burst"          // the longer quiet period after a burst of pushes
	WaitInterval      = "interval"       // the minimum re-review interval since the last round
	WaitDraftInterval = "draft_interval" // the same for a draft
	WaitOwnInterval   = "own_interval"   // the same for the operator's own PR
	WaitSnoozed       = "snoozed"        // magnum snooze: no automatic round until it ends
	WaitCap           = "cap"            // the daily round cap
	WaitDelta         = "delta"          // the re-review threshold: a small delta waits for more
	WaitRequested     = "requested"      // a review request (or ready for review): the debounce, then the next dispatch
	WaitReplies       = "replies"        // replies on the review: the reply debounce after the last one
	WaitReplyInterval = "reply_interval" // one reply round per PR and head every reply_min_interval
	WaitCIRed         = "ci_red"         // CI turned red after the review: its judge check starts at the next dispatch
	WaitRetry         = "retry"          // the backoff after a failed round
	WaitMuted         = "muted"          // magnum mute
	WaitQuietHours    = "quiet_hours"    // [daemon] quiet_hours
	WaitPaused        = "paused"         // magnum pause, or an infrastructure pause past its probe time
	WaitDraining      = "draining"       // magnum daemon-restart --drain: no round starts until the restart
	WaitInfra         = "infra"          // an infrastructure failure paused dispatch
	WaitHerdr         = "herdr"          // herdr is unreachable
	WaitKind          = "kind"           // an agent kind the round needs is paused
	WaitBudget        = "budget"         // the Codex budget's soft cap holds full re-reviews
	WaitGitHub        = "github"         // an identity's GitHub budget is below [github] budget_floor: no round starts until its reset
	WaitIdentity      = "identity"       // the posting identity is unhealthy
	WaitSlot          = "slot"           // the PR's slot, or a free pool slot
	WaitService       = "service"        // a service of the machine its pool's slots need (MySQL, Redis) is down, or its answer unknown (services.go)
	WaitMemory        = "memory"         // the memory pressure stayed at warn or critical: no new automatic round until it is normal, but [daemon] memory_hold_rounds at a time at warn (memory_hold.go)
	WaitPinned        = "pinned"         // the PR's slot is pinned (magnum open, magnum pin): the round waits for the unpin
	WaitCapacity      = "capacity"       // max_concurrent_reviews or max_total_working_codex
	WaitFixing        = "fixing"         // the fix job's fixer works on the PR (fix.go): its re-review comes after
	WaitWhiteboard    = "whiteboard"     // the whiteboard job writes the PR's whiteboard (whiteboard.go): the round comes after
	WaitPanes         = "panes"          // its watch's review panes move to another destination (watch_move.go): the round comes after
	WaitOther         = "other"          // any other dispatch gate (details, a human, a paused watch, ...)
	WaitNext          = "next"           // nothing holds it: the next dispatch starts it
)

// Wait is why a PR waiting for a round has none yet (KVPRWait).
type Wait struct {
	Reason   string    `json:"reason"`
	Rereview bool      `json:"rereview"`
	Forced   bool      `json:"forced,omitempty"`
	Until    time.Time `json:"until,omitzero"`  // when it ends, when known
	Count    int       `json:"count,omitempty"` // WaitCap: automatic rounds today; WaitDelta: changed lines; WaitRetry: the attempt to come; WaitFixing: the fix cycle
	Max      int       `json:"max,omitempty"`   // WaitCap: the cap; WaitDelta: rereview_min_lines; WaitRetry: the attempts allowed; WaitFixing: fix_cycles
	// Subject is WaitKind's paused kind, WaitRequested's Request.Phrase,
	// WaitRetry's cause in a word or two (retryCause), WaitPinned's pin
	// origin ("magnum open"; "" when unknown), WaitGitHub's identity and
	// WaitService's kind of service ("MySQL").
	Subject string `json:"subject,omitempty"`
	// Detail is the reason in words, without the round's kind or the time
	// ("the push quiet period (5m)").
	Detail string `json:"detail"`
	// PostMerge: GitHub merged the PR; the round it waits for is a
	// post-merge review (`magnum review` of a merged PR, always forced).
	PostMerge bool `json:"post_merge,omitempty"`
	// Since is when WaitPinned's pin was set (zero when unknown).
	Since time.Time `json:"since,omitzero"`
	// DeltaCheck: the round it waits for is a delta check, the judge alone
	// on a small delta (deltaCheckDue).
	DeltaCheck bool `json:"delta_check,omitempty"`
	// Replies: the round it waits for is a reply round re-deciding that
	// many replies on the review (replyTrigger).
	Replies int `json:"replies,omitempty"`
	// CIRed: the round it waits for is a judge check of the reviewed head's
	// CI, which turned red after the review (ciRedWait).
	CIRed bool `json:"ci_red,omitempty"`
	// Complete: the round it waits for completes the clean review of the
	// reviewed head, which went without some reviewers' reports
	// (completionWait, complete.go).
	Complete bool `json:"complete,omitempty"`
	// Unchecked: WaitService's service has no answer this daemon trusts yet
	// (services.State.Trusted: none since its start, or one too old): the
	// round waits for its check, which runs, not for a service that is down
	// ("review · MySQL check"; Detail says "waits for the first check of
	// MySQL on 127.0.0.1:3306").
	Unchecked bool `json:"unchecked,omitempty"`
	// Starting: WaitFixing's loop is the factory's and has sent no turn yet
	// (fix_lease.go): it waits to start and no fixer works, so the short
	// form says it starts (fixwork.StartingWord), never fixing.
	Starting bool `json:"starting,omitempty"`
}

// ParseWait reads a KVPRWait value; ok is false for "" or a value it cannot
// read.
func ParseWait(s string) (Wait, bool) {
	var w Wait
	if s == "" || json.Unmarshal([]byte(s), &w) != nil || w.Reason == "" {
		return Wait{}, false
	}
	return w, true
}

func (w Wait) kind() string {
	switch {
	case w.PostMerge:
		return "post-merge review"
	case w.DeltaCheck:
		return "delta check"
	case w.Complete:
		return "completion"
	case w.CIRed:
		return "CI check"
	case w.Replies > 0:
		return "re-decision"
	case w.Rereview:
		return "re-review"
	}
	return "review"
}

// Short is the compact form for a table cell, e.g. "re-review · cap 6/6 →
// 00:00", "re-review · quiet → 14:09", "review · codex paused → 15:00",
// "re-review · small delta 8/30 lines → 16:40", "re-review · requested by
// alice → now", "delta check · quiet → 14:09", "re-review · retry 2/3 setup
// → 22:57", "re-review · pinned → u" (u: the screens' unpin key),
// "re-review · held → 03:21" (an open's hold, which ends by itself).
func (w Wait) Short(now time.Time) string { return w.short(now, true) }

// fixingWhat is WaitFixing in the short form: "fixing" while a fixer
// works, "fix starting" while the factory's loop has sent no turn yet
// (Starting: it waits to start, fixwork.StartingWord).
func (w Wait) fixingWhat() string {
	if w.Starting {
		return "fix " + fixwork.StartingWord
	}
	return "fixing"
}

// Narrow is Short for a narrower cell: a retry drops its cause first
// ("re-review · retry 2/3 → 22:57"); any other wait is its Short.
func (w Wait) Narrow(now time.Time) string { return w.short(now, false) }

// short is Short, with a retry's cause only when cause is set.
func (w Wait) short(now time.Time, cause bool) string {
	var what string
	switch w.Reason {
	case WaitRequested:
		s := w.kind() + " · " + cmp.Or(w.Subject, "review requested")
		if w.Until.After(now) {
			return s + " → " + waitClock(w.Until, now)
		}
		return s + " → now"
	case WaitDelta:
		what = fmt.Sprintf("small delta %d/%d lines", w.Count, w.Max)
	case WaitReplies:
		what = textx.Count(w.Count, "reply", "replies")
	case WaitReplyInterval:
		what = "reply interval"
	case WaitCIRed:
		what = "CI red"
	case WaitQuiet:
		what = "quiet"
	case WaitBurst:
		what = "burst quiet"
	case WaitInterval:
		what = "interval"
	case WaitDraftInterval:
		what = "draft interval"
	case WaitOwnInterval:
		what = "own PR interval"
	case WaitSnoozed:
		what = "snoozed"
	case WaitCap:
		what = fmt.Sprintf("cap %d/%d", w.Count, w.Max)
	case WaitRetry:
		what = "retry"
		if w.Count > 0 && w.Max > 0 {
			what += fmt.Sprintf(" %d/%d", w.Count, w.Max)
		}
		if cause && w.Subject != "" {
			what += " " + w.Subject
		}
	case WaitPinned:
		if w.Until.IsZero() {
			return w.kind() + " · pinned → u" // a pin has no end: the unpin key instead of a time
		}
		what = "held" // an open's hold ends by itself, at Until
	case WaitMuted:
		what = "muted"
	case WaitQuietHours:
		what = "quiet hours"
	case WaitPaused:
		what = "paused"
	case WaitDraining:
		what = "draining"
	case WaitInfra:
		what = "infra pause"
	case WaitHerdr:
		what = "herdr down"
	case WaitKind:
		what = strings.TrimSpace(w.Subject + " paused")
	case WaitBudget:
		what = "Codex soft cap"
	case WaitGitHub:
		what = "github budget"
	case WaitIdentity:
		what = "identity"
	case WaitSlot:
		what = "slot"
	case WaitService:
		what = cmp.Or(w.Subject, "a service") + " down"
		if w.Unchecked {
			what = cmp.Or(w.Subject, "a service") + " check"
		}
	case WaitMemory:
		what = "memory pressure"
	case WaitCapacity:
		what = "capacity"
	case WaitFixing:
		what = w.fixingWhat()
	case WaitWhiteboard:
		what = strings.TrimSuffix("whiteboard in progress · "+w.Subject, " · ")
	case WaitPanes:
		what = "panes moving"
	case WaitNext:
		what = "next tick"
	default:
		what = "waiting"
	}
	s := w.kind() + " · " + what
	switch {
	case w.Until.IsZero():
	case w.Until.After(now):
		s += " → " + waitClock(w.Until, now)
	default:
		s += " → now" // over; the next tick records what holds it next, if anything
	}
	return s
}

// overridable reports whether `magnum review` starts the round despite the
// reason (it forces a round past the timing rules, quiet hours and the soft
// budget cap, but not past pauses, the identity or capacity).
func (w Wait) overridable() bool {
	switch w.Reason {
	case WaitQuiet, WaitBurst, WaitInterval, WaitDraftInterval, WaitOwnInterval, WaitSnoozed, WaitCap, WaitDelta,
		WaitRequested, WaitRetry, WaitQuietHours, WaitBudget, WaitMemory, WaitNext:
		return true
	}
	return false
}

// Sentence is the full account for a card or `magnum status <ref>`, with
// the hint that lifts it: "re-review waits for the daily round cap (6 of 6
// today) until 00:00; `magnum review talkable#729` runs it now". ref is how
// the PR is named on the command line.
func (w Wait) Sentence(ref string, now time.Time) string {
	s := w.kind()
	if w.Forced {
		s = "forced " + s
	}
	if w.Reason == WaitRequested {
		s += " " + cmp.Or(w.Subject, "review requested")
	}
	requestedNow := w.Reason == WaitRequested && !w.Until.After(now)
	switch {
	case w.Reason == WaitNext, requestedNow:
		s += " starts at the next dispatch"
	case w.Reason == WaitCIRed:
		s += " starts at the next dispatch: " + w.Detail
	case w.Reason == WaitService && w.Unchecked:
		s += " " + w.Detail // "waits for the first check of MySQL on 127.0.0.1:3306"
	case w.fromGate():
		s += " waits: " + w.Detail // the dispatcher's own words, with any time in them
	default:
		s += " waits for " + w.Detail
		if !w.Until.IsZero() {
			s += " until " + waitClock(w.Until, now)
		}
	}
	switch {
	case w.Forced || w.Reason == WaitNext || requestedNow:
	case (w.Reason == WaitReplies || w.Reason == WaitReplyInterval) && ref != "":
		s += "; `magnum review --replies " + ref + "` runs it now"
	case w.Reason == WaitSnoozed && ref != "":
		s += "; `magnum snooze " + ref + " --off` lifts it, `magnum review " + ref + "` runs it now"
	case w.overridable() && ref != "":
		s += "; `magnum review " + ref + "` runs it now"
	case w.Reason == WaitMuted && ref != "":
		s += "; `magnum unmute " + ref + "` brings it back"
	case w.Reason == WaitPinned && ref != "" && !w.Until.IsZero():
		s += "; `magnum unpin " + ref + "` lets it run now (the hold ends by itself)"
	case w.Reason == WaitPinned && ref != "":
		s += "; `magnum unpin " + ref + "` lets it run (a pin never lapses by itself)"
	case w.Reason == WaitPaused || w.Reason == WaitInfra:
		s += "; `magnum resume` lifts the pause"
	case w.Reason == WaitKind:
		s += "; `magnum resume --tool " + cmp.Or(w.Subject, "all") + "` lifts the pause"
	case w.Reason == WaitFixing && w.Subject == waitFactory: // fix_lease.go: magnum stops no fixer of the factory's
	case w.Reason == WaitFixing && ref != "":
		s += "; `magnum abort " + ref + "` stops the fixer"
	case w.Reason == WaitWhiteboard && ref != "":
		s += "; `magnum abort " + ref + "` stops the writer"
	}
	return s
}

// noteWaits records, after the dispatch of a tick, why every PR still
// waiting for a round waits (KVPRWait, rewritten only when it changed).
func (e *Engine) noteWaits(ctx context.Context, ts tickState) {
	e.sweepFreshParkBusy(ctx) // fresh_park.go: a PR out of the round states keeps no busy count
	prs, err := e.st.ListPRs(ctx, store.PRFilter{States: waitingStates})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "wait reasons")
		return
	}
	now := e.now()
	global := e.globalWait(ctx, ts, now)
	waits := make([]prWait, 0, len(prs))
	for _, pr := range prs {
		w := e.waitFor(ctx, pr, global, now)
		waits = append(waits, prWait{pr: pr, wait: w})
		b, err := json.Marshal(w)
		if err != nil {
			continue
		}
		if prev, _ := e.getKV(ctx, KVPRWait(pr.ID)); prev != string(b) {
			e.setKV(ctx, KVPRWait(pr.ID), string(b))
		}
	}
	e.noteOperatorWaits(ctx, waits, now) // operator.go
}

// globalWait is what holds every PR this tick (nil = nothing): the daemon
// draining, an infrastructure pause, herdr unreachable. `magnum pause` holds
// only the PRs nobody asked to review (waitFor).
func (e *Engine) globalWait(ctx context.Context, ts tickState, now time.Time) *Wait {
	if p, ok := e.infraPause(ctx); ok && now.Before(p.Until) {
		return &Wait{Reason: WaitInfra, Until: p.Until, Detail: "an infrastructure pause (" + p.Reason + "); the probe runs"}
	}
	if v, ok := e.getKV(ctx, KVDaemonDraining); ok && v != "" {
		return &Wait{Reason: WaitDraining, Detail: "the restart (magnum daemon-restart --drain), which follows the end of the rounds in flight"}
	}
	if e.rebootDraining(ctx) {
		return &Wait{Reason: WaitDraining, Detail: "the end of the drain for a reboot (magnum drain): the first start after the reboot, or magnum resume"}
	}
	if why := e.panesMoving(); why != "" {
		return &Wait{Reason: WaitDraining, Detail: "the restart after " + why + ", which follows the end of the rounds in flight"}
	}
	if why := e.holdReason(ctx); why != "" {
		return &Wait{Reason: WaitPaused, Detail: "the " + why}
	}
	if !ts.herdrUp {
		return &Wait{Reason: WaitHerdr, Detail: "herdr, which is unreachable"}
	}
	return nil
}

// waitFor is why pr waits: its fix loop's fixer at work (fixWaitOf), its
// retry backoff, then the timing rules
// (eligibility.Throttle, unless forced), then a mute, quiet hours (unless
// the round runs the judge alone: a delta check, or a re-review of the same
// head, a reply round's included, but no completion; quietHoursGate), what
// holds every PR (global), and finally the reason the last dispatch gave
// (store.KVPRGate); with none of them it starts at the next dispatch (a
// judge check of red CI says so: WaitCIRed). The wait says whether the
// round is a delta check (deltaCheckDue), a completion (completionWait) or
// a judge check of red CI (ciRedWait).
func (e *Engine) waitFor(ctx context.Context, pr store.PR, global *Wait, now time.Time) Wait {
	base := Wait{Rereview: deref(pr.ReviewedSHA) != "", Forced: pr.Forced, PostMerge: postMerge(pr)}
	repo, _ := e.st.RepoByID(ctx, pr.RepoID)
	w := e.cfg.WatchFor(repo.FullName())
	var f eligibility.PRFacts
	if w != nil {
		f = e.throttleFacts(ctx, pr, e.factsFor(ctx, pr, *w, now))
		base.DeltaCheck = base.Rereview && e.deltaCheckDue(ctx, *w, pr, f, !f.RequestedAt.IsZero())
	}
	if !f.RepliedAt.IsZero() {
		_, base.Replies, _ = e.replyTrigger(ctx, pr)
	}
	base.CIRed, base.Complete = !f.CIRedAt.IsZero(), !f.CompleteAt.IsZero()
	with := func(w Wait) Wait {
		w.Rereview, w.Forced, w.PostMerge, w.DeltaCheck, w.Replies = base.Rereview, base.Forced, base.PostMerge, base.DeltaCheck, base.Replies
		w.CIRed, w.Complete = base.CIRed, base.Complete
		return w
	}
	if fw, ok := e.fixWaitOf(ctx, pr.ID); ok {
		return with(fw) // nothing starts while the fixer works (fixHolds)
	}
	if fw, ok := e.factoryWaitOf(ctx, pr); ok {
		return with(fw) // nor while the factory's does, or its lease cannot be read within the grace (fix_lease.go)
	}
	if ww, ok := e.whiteboardWaitOf(pr.ID, w); ok {
		return with(ww) // nor while the whiteboard is being written (its reservation)
	}
	if pr.NextAttemptAt != nil && pr.NextAttemptAt.After(now) {
		n := e.busyTries(ctx, pr) // fresh_park.go: an agent that did not quit counts its tries, which charge none
		return with(Wait{Reason: WaitRetry, Until: *pr.NextAttemptAt, Count: n, Max: maxAttempts,
			Subject: retryCause(deref(pr.LastError)), Detail: fmt.Sprintf("a retry (attempt %d) after: %s", n, clipRunes(strings.Join(strings.Fields(deref(pr.LastError)), " "), 120))})
	}
	if !pr.Forced && w != nil {
		if td := eligibility.Throttle(e.cfg.ThrottleFor(w), f, now.Local()); !td.Ready {
			return with(e.throttleWait(ctx, pr, *w, f, td, now))
		}
	}
	forced := pr.Forced && !e.clickedReview(ctx, pr) // review_click.go: a click in Slack passes no hold of yours
	if s, ok := e.snoozeOf(ctx, pr.ID, now); ok && pr.Forced && !forced {
		return with(Wait{Reason: WaitSnoozed, Until: s.Until, Detail: "the end of its snooze"})
	}
	if pr.Muted && !forced {
		return with(Wait{Reason: WaitMuted, Detail: "nothing: the PR is muted"})
	}
	if spec := e.cfg.Daemon.QuietHours; !pr.Forced && f.FallbackAt.IsZero() && quietHoursHold(spec, now, base.DeltaCheck || e.sameHeadDue(ctx, pr) && !base.Complete) {
		return with(Wait{Reason: WaitQuietHours, Until: quietHoursEnd(spec, now), Detail: "the end of quiet hours (" + spec + ")"})
	}
	if global != nil {
		return with(*global)
	}
	if why := e.userPause(ctx); why != "" && !forced {
		return with(Wait{Reason: WaitPaused, Detail: "the " + why})
	}
	if gate, ok := e.getKV(ctx, store.KVPRGate(pr.ID)); ok && gate != "" {
		return with(e.gateWait(ctx, pr.ID, gate))
	}
	if req, ok := e.pendingRequest(ctx, pr); ok && !pr.Forced {
		return with(Wait{Reason: WaitRequested, Subject: req.Phrase(), Detail: "the next dispatch"})
	}
	if mw, ok := e.memoryWait(); ok && !forced {
		return with(mw) // memory_hold.go: a requested round, above, still runs
	}
	if base.CIRed {
		return with(Wait{Reason: WaitCIRed, Detail: ciRedText})
	}
	return with(Wait{Reason: WaitNext, Detail: "the next dispatch"})
}

// throttleWait maps an eligibility.Throttle decision for the facts f onto a
// Wait.
func (e *Engine) throttleWait(ctx context.Context, pr store.PR, w config.Watch, f eligibility.PRFacts, td eligibility.ThrottleDecision, now time.Time) Wait {
	d := e.cfg.ThrottleFor(&w)
	until := td.NextEligibleAt
	switch td.Rule {
	case eligibility.RuleRequested:
		req, _ := e.pendingRequest(ctx, pr)
		return Wait{Reason: WaitRequested, Until: until, Subject: req.Phrase(),
			Detail: fmt.Sprintf("the request debounce (%s after the request or the last push)", humanDuration(d.RequestDebounce.Duration))}
	case eligibility.RuleReplies:
		_, n, _ := e.replyTrigger(ctx, pr)
		return Wait{Reason: WaitReplies, Until: until, Count: n,
			Detail: fmt.Sprintf("the reply debounce (%s after the last reply)", humanDuration(d.ReplyDebounce.Duration))}
	case eligibility.RuleReplyInterval:
		return Wait{Reason: WaitReplyInterval, Until: until,
			Detail: fmt.Sprintf("the reply interval (one reply round per head every %s)", humanDuration(d.ReplyMinInterval.Duration))}
	case eligibility.RuleSmallDelta:
		return Wait{Reason: WaitDelta, Until: until, Count: f.DeltaLines, Max: d.RereviewMinLines,
			Detail: fmt.Sprintf("a larger delta (%d of %d changed lines since the review) or %s after its first push",
				f.DeltaLines, d.RereviewMinLines, humanDuration(d.RereviewMaxWait.Duration))}
	case eligibility.RuleBurst:
		return Wait{Reason: WaitBurst, Until: until, Detail: fmt.Sprintf("the burst quiet period (%s after %d pushes within %s)",
			humanDuration(d.BurstQuietPeriod.Duration), d.BurstPushes, humanDuration(d.BurstWindow.Duration))}
	case eligibility.RuleQuiet:
		return Wait{Reason: WaitQuiet, Until: until, Detail: fmt.Sprintf("the push quiet period (%s)", humanDuration(d.PushQuietPeriod.Duration))}
	case eligibility.RuleDraftInterval:
		return Wait{Reason: WaitDraftInterval, Until: until, Detail: fmt.Sprintf("the draft re-review interval (%s since the last round)", humanDuration(d.DraftMinRereviewInterval.Duration))}
	case eligibility.RuleOwnInterval:
		return Wait{Reason: WaitOwnInterval, Until: until, Detail: fmt.Sprintf("the own PR interval (%s since the last round)", humanDuration(d.OwnMinRereviewInterval.Duration))}
	case eligibility.RuleSnoozed:
		return Wait{Reason: WaitSnoozed, Until: until, Detail: "the end of its snooze"}
	case eligibility.RuleInterval:
		return Wait{Reason: WaitInterval, Until: until, Detail: fmt.Sprintf("the minimum re-review interval (%s since the last round)", humanDuration(d.MinRereviewInterval.Duration))}
	case eligibility.RuleCap:
		rounds := pr.RoundsToday
		if deref(pr.RoundsDay) != store.DayKey(now) {
			rounds = 0
		}
		return Wait{Reason: WaitCap, Until: until, Count: rounds, Max: d.MaxRoundsPerPRPerDay,
			Detail: fmt.Sprintf("the daily round cap (%d of %d automatic rounds today)", rounds, d.MaxRoundsPerPRPerDay)}
	}
	return Wait{Reason: WaitOther, Until: until, Detail: td.Reason}
}

// fromGate reports whether the wait is the dispatcher's own reason
// (gateWait): Detail is its sentence, not a phrase after "waits for".
func (w Wait) fromGate() bool {
	switch w.Reason {
	case WaitKind, WaitBudget, WaitGitHub, WaitIdentity, WaitSlot, WaitService, WaitPinned, WaitCapacity, WaitPanes, WaitOther:
		return true
	}
	return false
}

// gate is why the dispatcher skips a PR (prGate, startRound and the capacity
// check return it, noteGate records it): the sentence `magnum status` shows
// (store.KVPRGate), the Wait reason it becomes (WaitIdentity, WaitBudget,
// WaitGitHub, WaitCapacity, WaitSlot, WaitPinned, WaitKind, WaitPanes or WaitOther),
// for WaitKind the paused agent kind, for WaitPinned who pinned the slot
// ("" when unknown) and for WaitGitHub the identity whose budget is low and
// when it resets. The zero gate lets the round start.
type gate struct {
	reason   string
	text     string
	kind     string
	by       string
	at       time.Time // WaitPinned: when the slot was pinned (zero when unknown)
	identity string    // WaitGitHub: the identity whose GitHub budget is below the floor
	until    time.Time // WaitGitHub: when its budget resets; WaitPinned: when an open's hold ends (zero: a lasting pin)
	// unchecked: WaitService's answer is unknown, not down (services.go)
	unchecked bool
}

// otherGate is a gate of no reason of its own (WaitOther).
func otherGate(text string) gate { return gate{reason: WaitOther, text: text} }

// gateCode is what kvPRGateReason keeps of a gate.
type gateCode struct {
	Reason   string    `json:"reason"`
	Kind     string    `json:"kind,omitempty"`
	By       string    `json:"by,omitempty"`       // WaitPinned: who pinned the slot
	At       time.Time `json:"at,omitzero"`        // WaitPinned: when
	Identity string    `json:"identity,omitempty"` // WaitGitHub: whose budget is low
	Until    time.Time `json:"until,omitzero"`     // WaitGitHub: when it resets; WaitPinned: when an open's hold ends
	// Unchecked: WaitService's answer is unknown, not down (services.go)
	Unchecked bool `json:"unchecked,omitempty"`
}

// gateWait is the wait of the reason the last dispatch gave for skipping
// the PR, text, built from the code recorded with it (kvPRGateReason): a
// kind pause takes its end from the pause recorded now (none for the hooks
// review's), or from the kind's hold (kindHoldOf; none while a probe runs),
// and is another reason when neither is; a gate without a code (an
// older daemon's) is another reason until the next dispatch records it
// again.
func (e *Engine) gateWait(ctx context.Context, prID int64, text string) Wait {
	w := Wait{Reason: WaitOther, Detail: text}
	v, _ := e.getKV(ctx, kvPRGateReason(prID))
	var c gateCode
	if v == "" || json.Unmarshal([]byte(v), &c) != nil {
		return w
	}
	switch c.Reason {
	case WaitIdentity, WaitBudget, WaitCapacity, WaitSlot, WaitPanes:
		w.Reason = c.Reason
	case WaitService: // services.go: the service's kind, "MySQL", down or its answer unknown
		w.Reason, w.Subject, w.Unchecked = c.Reason, c.Kind, c.Unchecked
	case WaitPinned:
		w.Reason, w.Subject, w.Since, w.Until = c.Reason, c.By, c.At, c.Until
	case WaitGitHub:
		w.Reason, w.Subject, w.Until = c.Reason, c.Identity, c.Until
	case WaitKind:
		if p, ok := e.toolPause(ctx, c.Kind); ok {
			w.Reason, w.Subject = WaitKind, c.Kind
			if p.Reason != HooksReviewPauseReason { // it ends when the hooks are trusted, not at the time the check renews
				w.Until = p.Until
			}
		} else if h, ok := e.kindHoldOf(ctx, c.Kind); ok { // kind_hold.go: a shared launch failure's hold
			w.Reason, w.Subject = WaitKind, c.Kind
			if e.now().Before(h.Until) {
				w.Until = h.Until
			}
		}
	}
	return w
}

// Gates dispatch records besides the ones its checks return.
const (
	gateCapacity   = "review capacity: "    // max_concurrent_reviews is reached
	gateNoFreeSlot = "no free slot in the " // every slot of the pool is taken
)

// lostRe finds the role whose session a round lost ("judge session lost").
var lostRe = regexp.MustCompile(`([\w-]+) session lost`)

// retryCause is what a retry waits after, in a word or two for its cell,
// read from the error the failed attempt left (prs.last_error): the outcome
// of a round that ran ("timeout", "judge lost", "error", "stopped") or why
// one could not start ("human active", "agent busy", "infra", else
// "setup"). A round outcome leads its error with the outcome's name
// (round_settle.go); a setup error is the setup's own chain.
func retryCause(lastError string) string {
	l := strings.ToLower(strings.TrimSpace(lastError))
	switch {
	case l == "":
		return ""
	case strings.HasPrefix(l, "timeout:"):
		return "timeout"
	case strings.HasPrefix(l, "error:"):
		if m := lostRe.FindStringSubmatch(l); m != nil {
			return m[1] + " lost"
		}
		return "error"
	case strings.HasPrefix(l, "round stopped"):
		return "stopped"
	case strings.Contains(l, "found the pr closed"):
		return "found closed"
	case strings.Contains(l, agents.ErrHumanActive.Error()):
		return "human active"
	case strings.Contains(l, agents.ErrBusy.Error()):
		return "agent busy"
	case strings.HasPrefix(l, "infrastructure ("):
		return "infra"
	}
	return "setup"
}

// humanDuration is d without zero units: "5m", "2h", "1h30m", "45s".
func humanDuration(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
