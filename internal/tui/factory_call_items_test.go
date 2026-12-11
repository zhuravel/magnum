package tui

import (
	"slices"
	"testing"
)

// earlierReport is the report of a loop's earlier cycle, which holds the
// items the loop carried.
const earlierReport = "/home/op/.local/share/magnum/reviews/factory-fix/fix/1/cdcdcdcd0000/claude-fix.md"

// The live case's items as the factory gives them: a local review's finding
// and the PR's description, no thread, no option, both from the first
// cycle's report.
var (
	itemLocal = CardQuestion{Text: "the local review's F1 at deploy/app/values-production.yaml:63",
		Place: "P2 deploy/app/values-production.yaml:63", Recommended: -1, Item: "local finding F1 P2 deploy/app/values-production.yaml:63",
		Context: "claude-fix: not fixed. The value lives in the deploy repository, and this run cannot push to another repository.",
		Report:  earlierReport}
	itemDescription = CardQuestion{Text: "the PR's description", URL: "https://github.com/example/talkable/pull/4602", Recommended: -1,
		Item: "description", Context: "claude-fix: not fixed. The missing item is a template checklist line, which only the author ticks.",
		Report: earlierReport}
)

// withItems puts questions on #4602's call card, after its calls when
// calls, else alone.
func withItems(h *factoryHarness, calls bool, items ...CardQuestion) {
	h.t.Helper()
	h.src.change(func(d *FactoryData) {
		c := d.Cards[-72]
		q := *c.Question
		if !calls {
			q.Questions = nil
		}
		q.Questions = append(slices.Clone(q.Questions), items...)
		c.Question = &q
		d.Cards[-72] = c
	})
	h.press("ctrl+r")
}

// An item beside the calls is a question of the card with its words and no
// option: it says it is yours to do and that no reply goes out, e opens the
// report that holds it (the earlier cycle's), enter goes on to the recap,
// which names it as yours to do, and the post of the replies sends the
// calls' replies alone.
func TestAnItemOnACallCardIsYoursToDoAndSendsNoReply(t *testing.T) {
	h, opened := testCalls(t, 140, 40)
	withItems(h, true, itemLocal)
	h.open("#4602")
	h.press("e")
	h.press("2", "2")
	h.typeText("no migration here")
	h.press("enter")
	if h.m.view != fvQuestion || h.m.q.cur != 2 {
		t.Fatalf("view %v at question %d, want the item", h.m.view, h.m.q.cur)
	}
	mustContain(t, h.view(), "#4602 · item 3 of 3", "the local review's F1 at", "YOURS TO DO", "no reply goes out", "The value lives in the deploy")
	h.press("e")
	if want := []string{callsReport, earlierReport}; !slices.Equal(*opened, want) {
		t.Errorf("e opened %q, want the call's report, then the item's own", *opened)
	}
	h.press("enter")
	if h.m.view != fvRecap {
		t.Fatalf("enter on the item: view %v, want the recap", h.m.view)
	}
	mustContain(t, h.view(), "yours to do: no reply goes out", "When you send: 2 replies go out")
	h.press("enter")
	h.wantCalls([]string{callReplies4602}, nil)
}

// A card of the items alone (the live case: the loop's last cycle left
// none, and it carried two): each is a question with its words, the card
// says no reply goes out, e opens the earlier cycle's report, enter walks
// them to the recap, and the recap plans no post: it says the items are
// yours to do and that d marks them done.
func TestACardOfItemsAloneWalksThemAndPostsNothing(t *testing.T) {
	h, opened := testCalls(t, 140, 40)
	withItems(h, false, itemLocal, itemDescription)
	h.open("#4602")
	mustContain(t, h.view(), "#4602 · item 1 of 2", "yours to do: no reply goes out", "YOURS TO DO")
	mustNotContain(t, h.view(), "starts after your y", "pick")
	h.press("e")
	if !slices.Equal(*opened, []string{earlierReport}) {
		t.Errorf("e opened %q, want the earlier cycle's report", *opened)
	}
	h.press("enter")
	mustContain(t, h.view(), "#4602 · item 2 of 2", "the PR's description", "only the author ticks")
	h.press("b")
	if got := h.act.opened(); !slices.Equal(got, []string{"https://github.com/example/talkable/pull/4602"}) {
		t.Errorf("b opened %q, want the PR's page", got)
	}
	h.press("enter")
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	h.press("enter")
	h.wantCalls(nil, nil)
	mustContain(t, h.view(), "no reply goes out for the fixer's items")
}

// A card the factory drew from its loop's own record while magnum's row
// does not hold the fixer's attention yet (CardCalls.Unraised) offers no d
// and no T, in its hints, its words and its recap, since magnum refuses
// both until the raise lands: d and T say they wait for it, ask nothing
// and send nothing.
func TestACardMagnumHasNotRaisedOffersNoDoneAndNoTalk(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	withItems(h, false, itemLocal, itemDescription)
	h.src.change(func(d *FactoryData) {
		c := d.Cards[-72]
		q := *c.Question
		calls := *q.Calls
		calls.Unraised = true
		q.Calls = &calls
		c.Question = &q
		d.Cards[-72] = c
	})
	h.press("ctrl+r")
	h.open("#4602")
	mustContain(t, h.view(), "#4602 · item 1 of 2", "YOURS TO DO", "Do it on GitHub or in the code")
	mustNotContain(t, h.view(), "done on GitHub", "T talk", "d marks")
	for _, k := range []string{"d", "T"} {
		h.press(k)
		if h.m.bar.asking != nil {
			t.Fatalf("%s asked %q", k, h.m.bar.question())
		}
		mustContain(t, h.view(), "d and T wait until magnum")
	}
	h.press("enter", "enter")
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	mustNotContain(t, h.view(), "done on GitHub", "T talk", "d marks")
	h.press("enter")
	mustContain(t, h.view(), "no reply goes out for the fixer's items")
	mustNotContain(t, h.view(), "d marks")
	for _, k := range []string{"d", "T"} {
		h.press(k)
		if h.m.bar.asking != nil {
			t.Fatalf("%s on the recap asked %q", k, h.m.bar.question())
		}
	}
	if got := h.act.donesOf(); len(got) != 0 {
		t.Errorf("d sent %q, want nothing", got)
	}
}
