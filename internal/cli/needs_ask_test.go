package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/tui"
)

// "decide 1 finding" says nothing of what a reviewer asks: under a PR whose
// fixer left you calls, `magnum needs` prints what the first one asks, and
// how many more wait; --json gives it as question. A PR with no call, and
// the staging QA of one with a call, have none.
func TestNeedsSaysWhatTheReviewerAsks(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	pr := func(n int, wait string) needyou.Item {
		return needyou.Item{Key: "example/shop#" + itoa(int64(n)), Kind: needyou.KindPR, Repo: "example/shop", PR: n, Wait: wait, Line: "Upgrade nginx", Since: now.Add(-time.Hour)}
	}
	l := needyou.List{At: now, Factory: true, Review: true, Items: []needyou.Item{pr(7, "your call (fix)"), pr(8, "merge")}}
	ask := "rev-ann asks whether both export jobs build from this repository. The code cannot tell. A yes is enough."
	calls := map[string]*tui.QuestionCard{l.Items[0].PRKey(): {Questions: []tui.CardQuestion{
		{Thread: 4322458360, Text: "app/export.rb:12", Detail: &tui.CallDetail{Question: ask}}, {Thread: 4322458361, Text: "app/export.rb:40"}}}}
	var out bytes.Buffer
	renderNeeds(&out, l, calls, now)
	if got := out.String(); strings.Count(got, "asks: ") != 1 || !strings.Contains(got, "asks: "+ask+" (and 1 more)\n") {
		t.Errorf("needs prints\n%s\nwant what rev-ann asks, once", got)
	}
	qa := l.Items[0]
	qa.From = "qa"
	if got, _ := callAsks(qa, calls); got != "" {
		t.Errorf("the staging QA of a PR asks %q", got)
	}
	qa.Cause = needyou.CauseFix // it hides the PR's own item, whose fixer waits for you
	if got, _ := callAsks(qa, calls); got != ask {
		t.Errorf("the staging QA over a call asks %q, want the call's question", got)
	}
	js := needsJSONOf(l, calls)
	if js.Items[0].Question != ask || js.Items[1].Question != "" {
		t.Errorf("--json asks %q and %q, want the first alone", js.Items[0].Question, js.Items[1].Question)
	}
}

// A PR whose task carries it has its calls on the task's row: they are the
// PR's all the same. The task's own questions are not.
func TestTheCallsOfATasksPRAreKnown(t *testing.T) {
	pr := func(ref string) *tui.FactoryPR { return &tui.FactoryPR{Ref: ref} }
	card := func(calls *tui.CardCalls) tui.FactoryCards {
		return tui.FactoryCards{Question: &tui.QuestionCard{Calls: calls}}
	}
	got := *ownCalls(tui.FactoryData{
		Rows:  []tui.FactoryRow{{ID: -7, PR: pr("example/shop#7")}, {ID: 8, PR: pr("example/shop#8")}, {ID: 9, PR: pr("example/shop#9")}},
		Cards: map[int64]tui.FactoryCards{-7: card(nil), 8: card(&tui.CardCalls{}), 9: card(nil)}})
	if len(got) != 2 || got["example/shop#7"] == nil || got["example/shop#8"] == nil {
		t.Errorf("calls = %v, want those of 7 and 8", got)
	}
}
