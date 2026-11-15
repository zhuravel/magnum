package fixwork

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
)

// shopPage is the shop PR's page.
const shopPage = "https://github.com/example/shop/pull/7"

// decideCall is the call to decide rev-ann's thread the fixer declined.
const decideCall = "decide another reviewer's finding on lib/sandbox.rb:185: the fixer declined it; reply won't fix at " +
	shopPage + "#discussion_r4322458360, or `magnum fix example/shop#7` sends it back"

// Only an attention whose calls are all decisions you made counts as
// decided (the port of the engine's test of this name, whose rule both
// daemons' loop ends read here: the factory's lift, the engine's
// liftDecided and its look): one that also asks something else (here a
// description entry) still needs you.
func TestAnAttentionWithMoreThanDecisionsStillNeedsYou(t *testing.T) {
	call := attention.FixCall{Thread: "4322458360", URL: shopPage + "#discussion_r4322458360", Action: decideCall}
	msg := "fix: " + attention.FixCallsText([]attention.FixCall{call}, "1 more finding needs your call (5808905525 description)", "/state/fx-fixer.md")
	if CallsDecided(msg, func(int64) bool { return true }) {
		t.Error("an attention with a description entry beside the decision counts as decided")
	}
	msg = "fix: " + attention.FixCallsText([]attention.FixCall{call}, "", "/state/fx-fixer.md")
	if !CallsDecided(msg, func(id int64) bool { return id == 4322458360 }) {
		t.Error("an attention of one decided call does not count as decided")
	}
	if CallsDecided(msg, func(int64) bool { return false }) {
		t.Error("an attention whose call you did not decide counts as decided")
	}
}

// A failed run's or the cap's words keep the decision calls of the
// attention they replace, still open, after their own (the engine's
// keepDecisions, which both daemons' loop ends call): a call the fixer
// built goes, and words with calls of their own stay as they are.
func TestAFailedEndKeepsTheDecisionCallsOfTheAttentionItReplaces(t *testing.T) {
	call := attention.FixCall{Thread: "4322458360", URL: shopPage + "#discussion_r4322458360", Action: decideCall}
	old := "fix: " + attention.FixCallsText([]attention.FixCall{call}, "", "/state/fx-fixer.md")
	open := func(string) bool { return true }
	if got := KeepDecisions(old, "fix run failed: no report", open); !strings.HasPrefix(got, "fix run failed: no report; ") ||
		!strings.Contains(got, decideCall) {
		t.Errorf("the failure's words %q, want the call kept after them", got)
	}
	if got := KeepDecisions(old, "fix run failed: no report", func(string) bool { return false }); got != "fix run failed: no report" {
		t.Errorf("the failure's words %q, want a built call gone", got)
	}
	if got := KeepDecisions(old, old, open); got != old {
		t.Errorf("words with calls of their own %q, want them as they are", got)
	}
}
