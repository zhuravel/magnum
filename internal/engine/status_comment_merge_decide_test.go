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

// mergeCase is one combination of what the registries can say of a PR of
// yours whose checks passed and that is approved: the autofix of its watch,
// who fixes it and whether that daemon looks or holds its starts, the PR's
// state, its attention and a reply to magnum's review, its loop, and the
// look's verdict: what it says, how old it is (age) and whose work it
// counted open (open).
type mergeCase struct {
	autofix, state, attention, verdict string
	age                                string // "none", "another head", "before the activity", "read before" (decided after it on a read from before), "current"
	open                               string // "not counted", "nothing", "others", "magnum", "conflict"
	loop, hold                         waits.MergeFixState
	factory, looks, reply              bool
}

const mergeLater = "a_later_builds"

// The answer follows one rule over the whole product: "yes" is the look's
// count of nothing open, not older than the PR's last activity, on a PR
// nobody works on (yes); counted work of anyone is "not yet"; and where
// nothing blocks and no count proves it, "not known yet" is only what a
// running daemon clears by itself, else it is your call.
func TestTheAnswerFollowsTheOneRule(t *testing.T) {
	t.Parallel()
	seen := map[waits.MergeAnswer]int{}
	for _, c := range mergeCases() {
		l := c.line()
		seen[l.Answer]++
		atWork := c.atWork()
		onHead := c.autofix == config.AutofixOpen && c.age != "none" && c.age != "another head" // a stale count of open items still blocks
		switch {
		case (l.Answer == waits.MergeYes) != c.yes():
			t.Fatalf("%+v: %q, want a yes: %v", c, l.Public, c.yes())
		case l.Answer == waits.MergeYes && !strings.HasPrefix(l.Public, "**Merge:** yes. Nobody works on it: "):
			t.Fatalf("%+v: %q", c, l.Public)
		case atWork && l.Answer != waits.MergeNotYet && c.known():
			t.Fatalf("%+v: %q, want not yet: somebody works on it", c, l.Public)
		case onHead && !c.reviewComes() && slices.Contains([]string{"others", "magnum", "conflict"}, c.open) && l.Answer != waits.MergeNotYet:
			t.Fatalf("%+v: %q, want not yet: %s is open", c, l.Public, c.open)
		case l.Answer == waits.MergeNotKnown && c.known() && !c.lookComes():
			t.Fatalf("%+v: %q, and no daemon clears it", c, l.Public)
		case l.Answer == waits.MergeYourCall && c.lookComes() && !c.taken():
			t.Fatalf("%+v: %q, and the look decides on it soon", c, l.Public)
		}
	}
	for _, a := range []waits.MergeAnswer{waits.MergeYes, waits.MergeYourCall, waits.MergeNotYet, waits.MergeNotKnown} {
		if seen[a] == 0 {
			t.Errorf("no combination answers %q", a)
		}
	}
}

// taken reports whether the look took in the PR's last activity: what it
// counted is as old as its read, and what it decided without a count as old
// as the decision.
func (c mergeCase) taken() bool {
	return c.age == "current" || c.age == "read before" && c.open == "not counted"
}

// yes is the rule for a "yes", in its own words.
func (c mergeCase) yes() bool {
	proof := c.autofix == config.AutofixOpen && c.age == "current" && c.open == "nothing"
	return proof && c.known() && !c.atWork() && !c.reply && !c.waitsForYou()
}

// known reports whether this build knows the states of the PR and its loop.
func (c mergeCase) known() bool {
	return c.state != mergeLater && c.state != store.PRReleasing &&
		!slices.Contains([]waits.MergeFixState{waits.MergeFixUnread, waits.MergeFixStale, mergeLater}, c.loop)
}

// lookComes reports whether a daemon looks at the PR again by itself.
func (c mergeCase) lookComes() bool {
	return c.autofix == config.AutofixOpen && (c.looks || !c.factory)
}

// reviewComes reports whether magnum reviews the head, or will.
func (c mergeCase) reviewComes() bool {
	return slices.Contains([]string{store.PRReviewing, store.PRPaused, store.PRQueued, store.PRRereviewPending}, c.state)
}

// atWork reports whether a review or a fixer is at work on the PR or comes
// by itself: the PR's or the loop's record says so, or the look starts a
// loop (or holds work for one) and nothing holds it back: a hold of the
// daemon's, its silence, or your opt-out.
func (c mergeCase) atWork() bool {
	runs := slices.Contains([]waits.MergeFixState{waits.MergeFixWorks, waits.MergeFixQueued, waits.MergeFixPushed, waits.MergeFixRestart}, c.loop)
	if c.loop == waits.MergeFixQueued && c.hold == waits.MergeFixOff { // its daemon starts none of it
		return c.reviewComes()
	}
	starts := (c.verdict == "fixing" || c.verdict == "work") && c.age != "none" && c.age != "another head"
	return c.reviewComes() || runs || starts && c.lookComes() && c.hold == "" && c.loop != waits.MergeFixOff
}

// waitsForYou reports whether the PR is parked for a reason that is not the
// end of its fix loop, which stands for nothing by itself.
func (c mergeCase) waitsForYou() bool {
	ended := slices.Contains([]waits.MergeFixState{waits.MergeFixHeld, waits.MergeFixCapped, waits.MergeFixFailed}, c.loop)
	return c.state == store.PRNeedsAttention && !(ended && c.attention == attention.KindFix)
}

// line is the merge line of c.
func (c mergeCase) line() waits.MergeLine {
	reviewed := time.Date(2026, 10, 5, 7, 10, 0, 0, time.UTC)
	head, activity := statusHead, reviewed.Add(5*time.Minute)
	pr := store.PR{ID: 7, Number: 7, State: c.state, HeadSHA: head, ReviewedSHA: &head, ReviewedAt: &reviewed, ActivityAt: &activity}
	if c.reply {
		pr.Replies = []store.Reply{{At: activity.Add(time.Hour), By: "alice"}}
	}
	v := OpenVerdict{Head: head, At: activity, ReadAt: activity}
	switch c.age {
	case "another head":
		v.Head = statusPush
	case "before the activity":
		v.At, v.ReadAt = activity.Add(-time.Minute), activity.Add(-time.Minute)
	case "read before":
		v.ReadAt = activity.Add(-time.Minute)
	}
	switch v.Verdict = c.verdict; c.verdict {
	case "work":
		v.Verdict, v.Open = OpenWaits, 1
	case "your stop":
		v.Verdict, v.Open, v.Why = OpenWaits, 1, (&fixwork.StopHold{Head: head}).Words()
	case "no fixer":
		v.Verdict, v.Open, v.NoFixer = OpenWaits, 1, true
	case "the day's cap":
		v.Verdict, v.Needs = OpenNeedsYou, []OpenNeed{{Kind: "loop", Reason: fixwork.ReasonLoopsUsed}}
	}
	v.Counted = map[string]*fixwork.OpenCount{"nothing": {}, "others": {Others: 2}, "magnum": {Magnum: 1}, "conflict": {Conflict: true}}[c.open]
	fix := mergeFix{fix: waits.MergeFix{State: c.loop, Cycle: 2, Cap: 5, Optional: true}, read: true, factory: c.factory, looks: c.looks, hold: c.hold}
	if c.factory {
		fix.loop = &factoryread.FixLoop{PhaseAt: reviewed.Add(-time.Hour)}
	}
	fix = fix.held()
	says := mergeSays{autofix: c.autofix, verdict: v, looked: c.age != "none", attention: c.attention}
	f := waits.MergeLineFacts{Head: head, Reviewed: true, Optional: 2, CI: waits.MergeCIPassed, Decision: "APPROVED",
		Verdict: waits.MergeVerdict{Class: waits.MergeYours}, Fresh: true}
	review := &store.ReviewSummary{RunID: "r-1", ReviewID: 1, SHA: head, Event: "COMMENT", At: reviewed, Counts: [4]int{0, 0, 0, 2},
		Verdict: store.VerdictNonBlocking}
	says.decide(&f, pr, &fix, review, reviewed.Add(time.Hour))
	f.Fix = fix.fix
	return waits.MergeLineOf(f)
}

// mergeCases are every combination, with one state of the PR for each of
// its rounds.
func mergeCases() []mergeCase {
	var looked []mergeCase
	for _, autofix := range []string{config.AutofixNever, config.AutofixOwn, "", mergeLater} {
		looked = append(looked, mergeCase{autofix: autofix, age: "none", open: "not counted"})
	}
	looked = append(looked, mergeCase{autofix: config.AutofixOpen, age: "none", open: "not counted"})
	for _, verdict := range []string{OpenIdle, OpenOff, OpenFixing, OpenWaits, OpenNeedsYou, OpenUnknown, "work", "your stop", "no fixer",
		"the day's cap", mergeLater} {
		for _, age := range []string{"another head", "before the activity", "read before", "current"} {
			for _, open := range []string{"not counted", "nothing", "others", "magnum", "conflict"} {
				looked = append(looked, mergeCase{autofix: config.AutofixOpen, verdict: verdict, age: age, open: open})
			}
		}
	}
	type place struct{ state, attention string }
	places := []place{{store.PRNeedsAttention, ""}, {store.PRNeedsAttention, attention.KindFix}, {store.PRNeedsAttention, attention.KindFailed}}
	for _, state := range []string{store.PRReviewed, store.PRIneligible, store.PRQueued, store.PRReviewing, store.PRPaused, store.PRRereviewPending,
		store.PRReleasing, mergeLater} {
		places = append(places, place{state: state})
	}
	loops := []waits.MergeFixState{waits.MergeFixNone, waits.MergeFixWorks, waits.MergeFixPushed, waits.MergeFixQueued, waits.MergeFixHeld,
		waits.MergeFixCapped, waits.MergeFixStopped, waits.MergeFixFailed, waits.MergeFixOff, waits.MergeFixRestart, waits.MergeFixUnread,
		waits.MergeFixStale, mergeLater}
	var out []mergeCase
	for _, c := range looked {
		for _, p := range places {
			c.state, c.attention = p.state, p.attention
			for _, c.loop = range loops {
				for _, c.hold = range []waits.MergeFixState{"", waits.MergeFixPaused, waits.MergeFixOff} {
					for who := range 3 {
						c.factory, c.looks = who > 0, who > 1
						for _, c.reply = range []bool{false, true} {
							out = append(out, c)
						}
					}
				}
			}
		}
	}
	return out
}
