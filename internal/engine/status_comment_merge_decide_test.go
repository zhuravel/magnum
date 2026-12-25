package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// The facts a merge line is decided from, over the whole product of what
// the registries can say: the autofix, who fixes the PR, what holds its
// starts, the PR's state, its loop's state, the look's verdict, the record
// of autofix = "own", an attention and a reply. The answer is "yes" exactly
// for the combinations mergeMayBeYes lists; a word of a later build in any
// of them is never one.
func TestTheDecisionIsYesOnlyForTheListedFacts(t *testing.T) {
	t.Parallel()
	const later = "a_later_builds"
	at := time.Date(2026, 10, 5, 7, 10, 0, 0, time.UTC)
	head := statusHead
	review := &store.ReviewSummary{RunID: "r-1", ReviewID: 1, SHA: head, Event: "COMMENT", At: at, Counts: [4]int{0, 0, 0, 2},
		Verdict: store.VerdictNonBlocking}
	verdict := func(v OpenVerdict) OpenVerdict {
		v.Head, v.At = head, at.Add(2*time.Minute)
		return v
	}
	verdicts := map[string]OpenVerdict{
		"none": {}, "idle": verdict(OpenVerdict{Verdict: OpenIdle}), "off": verdict(OpenVerdict{Verdict: OpenOff}),
		"fixing": verdict(OpenVerdict{Verdict: OpenFixing, Open: 1}), "work": verdict(OpenVerdict{Verdict: OpenWaits, Open: 1}),
		"stop":     verdict(OpenVerdict{Verdict: OpenWaits, Open: 1, Why: (&fixwork.StopHold{Head: head}).Words()}),
		"no fixer": verdict(OpenVerdict{Verdict: OpenWaits, Open: 1, NoFixer: true}), "waits": verdict(OpenVerdict{Verdict: OpenWaits}),
		"end": verdict(OpenVerdict{Verdict: OpenNeedsYou, Why: fixwork.AttentionWhy(attention.KindFix)}),
		"cap": verdict(OpenVerdict{Verdict: OpenNeedsYou, Needs: []OpenNeed{{Kind: "loop", Reason: fixwork.ReasonLoopsUsed}}}),
		"you": verdict(OpenVerdict{Verdict: OpenNeedsYou, Needs: []OpenNeed{{Kind: "thread"}}}), "unknown": verdict(OpenVerdict{Verdict: OpenUnknown}),
		later: verdict(OpenVerdict{Verdict: later}),
	}
	records := map[string]factoryread.Autofix{"none": {}, "queued": {Review: "r-1", At: at}, "refused": {Refused: "r-1", Why: factoryread.AutofixNoFixer}}
	states := []string{store.PRBaseline, store.PRIneligible, store.PRQueued, store.PRClaiming, store.PRReviewing, store.PRVerifying, store.PRReviewed,
		store.PRRereviewPending, store.PRPaused, store.PRNeedsAttention, store.PRClosed, store.PRReleasing, store.PRReleased, later}
	loops := []waits.MergeFixState{waits.MergeFixNone, waits.MergeFixWorks, waits.MergeFixPushed, waits.MergeFixQueued, waits.MergeFixHeld,
		waits.MergeFixCapped, waits.MergeFixStopped, waits.MergeFixFailed, waits.MergeFixOff, waits.MergeFixRestart, waits.MergeFixUnread,
		waits.MergeFixStale, later}
	seen := map[bool]int{}
	check := func(c mergeCase) {
		pr := store.PR{ID: 7, Number: 7, State: c.state, HeadSHA: head, ReviewedSHA: &head, ReviewedAt: &at}
		if c.reply {
			pr.Replies = []store.Reply{{At: at.Add(time.Minute), By: "alice"}}
		}
		fix := mergeFix{fix: waits.MergeFix{State: c.loop, Cycle: 2, Cap: 5, Optional: c.loop == waits.MergeFixHeld}, read: true, factory: c.factory,
			looks: c.looks, hold: c.hold, undecided: c.undecided}
		if c.factory {
			fix.loop = &factoryread.FixLoop{PhaseAt: at.Add(time.Minute), Autofix: records[c.record]}
			if c.record == "none" {
				fix.loop.PhaseAt = at.Add(-time.Hour)
			}
		}
		fix = fix.held()
		c.loop = fix.fix.State
		v := verdicts[c.verdict]
		says := mergeSays{autofix: c.autofix, verdict: v, looked: v.Verdict != "", roundOver: c.over, attention: c.attention}
		f := waits.MergeLineFacts{Head: head, Reviewed: true, Optional: 2, CI: waits.MergeCIPassed, Decision: "APPROVED",
			Verdict: waits.MergeVerdict{Class: waits.MergeYours}, Fresh: true}
		f.Round, f.Look = says.decide(pr, &fix, review)
		f.Fix = fix.fix
		l := waits.MergeLineOf(f)
		got, want := l.Answer == waits.MergeYes, mergeMayBeYes(c)
		if got != want {
			t.Fatalf("%+v: %q, want a yes: %v", c, l.Public, want)
		}
		if got && !strings.HasPrefix(l.Public, "**Merge:** yes. Nobody works on it: ") {
			t.Fatalf("%+v: %q", c, l.Public)
		}
		seen[got]++
	}
	each := func(c mergeCase) { // what every autofix has
		for _, c.factory = range []bool{false, true} {
			for _, c.hold = range []waits.MergeFixState{"", waits.MergeFixPaused, waits.MergeFixOff} {
				for _, c.state = range states {
					for _, c.attention = range []string{"", attention.KindFix, attention.KindFailed} {
						for _, c.loop = range loops {
							for _, c.undecided = range []bool{false, true} {
								for _, c.reply = range []bool{false, true} {
									check(c)
								}
							}
						}
					}
				}
			}
		}
	}
	for _, autofix := range []string{config.AutofixNever, "", later} {
		each(mergeCase{autofix: autofix, verdict: "none", record: "none"})
	}
	for _, looks := range []bool{false, true} {
		for name := range verdicts {
			each(mergeCase{autofix: config.AutofixOpen, verdict: name, record: "none", looks: looks})
		}
		for name := range records {
			for _, over := range []bool{false, true} {
				each(mergeCase{autofix: config.AutofixOwn, verdict: "none", record: name, looks: looks, over: over})
			}
		}
	}
	if seen[true] == 0 || seen[false] == 0 {
		t.Errorf("the product has %d yes and %d others", seen[true], seen[false])
	}
}

// mergeCase is one combination of TestTheDecisionIsYesOnlyForTheListedFacts:
// over says that the end of the review's round is over for magnum's own
// loop, record what the factory's autofix = "own" recorded of the review.
type mergeCase struct {
	autofix, state, attention, verdict, record string
	loop, hold                                 waits.MergeFixState
	factory, looks, undecided, reply, over     bool
}

// mergeMayBeYes lists the facts under which nobody still comes to a PR
// whose checks, approval and findings are clear.
func mergeMayBeYes(c mergeCase) bool {
	ended := c.loop == waits.MergeFixHeld || c.loop == waits.MergeFixCapped || c.loop == waits.MergeFixFailed
	startable := c.loop == waits.MergeFixNone || c.loop == waits.MergeFixStopped
	switch {
	case !ended && !startable && c.loop != waits.MergeFixOff: // a fixer works, waits in line or cannot be told
		return false
	case c.undecided: // the review of its push is not taken in yet
		return false
	case c.state == store.PRNeedsAttention && (c.attention != attention.KindFix || !ended): // parked for something else than the loop's end
		return false
	case c.state != store.PRNeedsAttention && !slices.Contains([]string{store.PRReviewed, store.PRIneligible, store.PRBaseline}, c.state):
		return false
	}
	held := c.hold != "" && (startable || c.loop == c.hold) // a loop that is due does not start
	switch c.autofix {
	case config.AutofixNever:
		return !c.reply
	case config.AutofixOpen:
		switch c.verdict {
		case "idle":
			return true // it decided with the reply
		case "off":
			return !c.reply
		case "fixing", "work":
			return !c.reply && held
		case "stop", "no fixer":
			return !c.reply && (held || startable)
		case "end":
			return !c.reply && ended
		case "cap":
			return !c.reply && startable
		}
	case config.AutofixOwn:
		switch {
		case c.reply:
			return false
		case !startable:
			return true
		case !c.factory:
			return c.over
		}
		return c.record != "none" || c.hold == waits.MergeFixOff
	}
	return false
}
