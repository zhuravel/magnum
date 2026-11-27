package tui

import (
	"slices"
	"strings"
	"testing"
)

// While a plan's question is up (E's staging deploy, P's merge of the
// parent, c's CI fix, a call card's replies), only y runs it; n and esc
// drop it, and say so in the footer and the action log; any other key
// holds it again, for its key on its row as a plan that answered elsewhere
// waits, and does what it does without a question: j and k move. A
// refresh or a click that takes the question down holds it again too,
// unless its row or its PR is gone. The action log never draws a plan's
// own run as done: it says the plan waits for your y until the y or the
// drop. Before, any key but y cancelled the plan and threw it away (j did
// not even move the cursor), unlogged, a refresh did the same, and the log
// ticked the plan's run as if something had run.

// planOnRow plans PR-12345's staging deploy to void on its home row: its
// question goes up at once there.
func (h *factoryHarness) planOnRow() {
	h.t.Helper()
	h.press("g")
	h.selectRow("PR-12345")
	h.press("E", "1", "enter")
	if q := h.m.bar.question(); !strings.HasPrefix(q, "Deploy example/talkable#4545's head") {
		h.t.Fatalf("E on PR-12345's row asks %q:\n%s", q, h.view())
	}
}

// logEntries are the action log's entries, newest first.
func (h *factoryHarness) logEntries() []logEntry {
	entries, _ := h.m.bar.log.snapshot()
	return entries
}

// A key that is not y, n or esc on a plan's question holds the plan again
// and moves: j goes to the next row with nothing run, the rule says the
// plan waits for E on its row, and E there asks it again, with no second
// plan; its y deploys bound to the plan. The plan's 10 minutes run on from
// its answer: held again, it is dropped when they end.
func TestAMoveKeyOnAPlansQuestionHoldsItAgain(t *testing.T) {
	h := testPlanned(t, 140, 40)
	h.planOnRow()
	mustContain(t, h.view(), "y/N  y confirms, n or esc drops it")
	mustNotContain(t, h.view(), "any other key cancels")
	at := h.m.selIdx
	h.press("j")
	if r, _ := h.m.selectedRow(); h.m.selIdx != at+1 || r.Key == "PR-12345" {
		t.Fatalf("j on the plan's question did not move: cursor %d (was %d) on %s", h.m.selIdx, at, r.Key)
	}
	if q := h.m.bar.question(); q != "" || len(h.m.bar.held) != 1 {
		t.Fatalf("after j: asks %q, holds %d plans; want none asked and the plan held", q, len(h.m.bar.held))
	}
	mustContain(t, h.view(), heldE)
	mustNotContain(t, h.view(), "cancelled")
	h.wantStaging([]string{"example/talkable#4545 void"}, nil)

	h.press("k", "E")
	mustContain(t, h.view(), stagingAsk("example/talkable#4545", []string{"void"})+" y/N")
	h.press("y")
	h.wantStaging([]string{"example/talkable#4545 void"}, []string{stagedHeld})

	o := testPlanned(t, 140, 40)
	o.planOnRow()
	o.clock.add(heldPlanFor / 2)
	o.press("j")
	o.clock.add(heldPlanFor / 2)
	o.press("k")
	if len(o.m.bar.held) != 0 {
		t.Errorf("a plan held again 10 min after it answered is still held")
	}
	mustContain(t, o.view(), "the plan waited 10 min", "nothing was run")
}

// n and esc on a plan's question drop the plan: nothing runs, the footer
// and the action log say it was dropped because you said no, no plan is
// held, and E on its row opens its chooser to plan again.
func TestNOrEscDropsAPlan(t *testing.T) {
	for _, k := range []string{"n", "esc"} {
		h := testPlanned(t, 140, 40)
		h.planOnRow()
		h.press(k)
		const dropped = "Deploy PR-12345 to staging: dropped, you said no; nothing was run (E on its row plans again)"
		if q := h.m.bar.question(); q != "" || len(h.m.bar.held) != 0 {
			t.Errorf("%s: asks %q, holds %d plans; want the plan dropped", k, q, len(h.m.bar.held))
		}
		mustContain(t, h.view(), dropped)
		if !slices.ContainsFunc(h.logEntries(), func(e logEntry) bool { return e.text == dropped }) {
			t.Errorf("%s: the action log lacks the drop: %+v", k, h.logEntries())
		}
		h.press("E")
		if h.m.bar.choose == nil {
			t.Errorf("%s, then E: no chooser, the plan was not dropped:\n%s", k, h.view())
		}
		h.wantStaging([]string{"example/talkable#4545 void"}, nil)
	}
}

// The plan's own run in the action log says the plan waits for your y, in
// the waiting mark and never ✓, while it is held and while its question is
// up; after the y it says you said y, after a drop why, and neither is ✓.
func TestTheLogNeverTicksAPlan(t *testing.T) {
	h := testPlanned(t, 140, 40)
	plan := h.startHeld("E", "1", "enter")
	h.press("?")
	h.run(plan)
	h.press("esc", logKey)
	clock := h.clock.at.Local().Format("15:04:05")
	run := clock + " Plan the staging deploy of PR-12345"
	v := h.view()
	mustContain(t, v, h.m.g.queued+" "+run+" · plan answered: waits for your y")
	mustNotContain(t, v, h.m.g.ok+" "+run)
	h.press(logKey, "g")
	h.selectRow("PR-12345")
	h.press("E", logKey)
	mustContain(t, h.view(), h.m.g.queued+" "+run+" · plan answered: waits for your y")
	h.press(logKey, "E", "y", logKey)
	v = h.view()
	mustContain(t, v, h.m.g.dash+" "+run+" · plan answered: you said y")
	mustNotContain(t, v, h.m.g.ok+" "+run)

	n := testPlanned(t, 140, 40)
	n.planOnRow()
	n.press("n", logKey)
	mustContain(t, n.view(), n.m.g.dash+" "+run+" · plan answered: dropped, you said no")
}

// A refresh that draws the call card again for a new revision of its
// questions, with the same replies, holds the plan's question that was up
// on its recap, never drops it: enter there asks it again with no second
// plan, and y posts the replies bound to the plan. A refresh that takes the
// plan's row away drops it, saying why.
func TestARefreshThatRebindsTheCardHoldsThePlansQuestionAgain(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.act.callBind = &factoryDecideAsked
	h.toCallsRecap()
	h.press("enter")
	mustContain(t, h.view(), "y/N")
	h.src.change(func(d *FactoryData) {
		c := d.Cards[-72]
		q := *c.Question
		q.Revision++
		c.Question = &q
		d.Cards[-72] = c
	})
	h.feed(factoryTickMsg{}) // the screen's own refresh: a key would hold the question itself
	if q := h.m.bar.question(); q != "" || len(h.m.bar.held) != 1 {
		t.Fatalf("after the rebind: asks %q, holds %d plans; want the plan held", q, len(h.m.bar.held))
	}
	if h.m.view != fvRecap {
		t.Fatalf("after the rebind: view %v, want the recap of the same replies", h.m.view)
	}
	h.press("enter")
	mustContain(t, h.view(), "y/N")
	h.wantCalls([]string{callReplies4602}, nil)
	h.press("y")
	h.wantCalls([]string{callReplies4602}, []string{boundPost()})

	g, _ := testCalls(t, 140, 40)
	g.act.callBind = &factoryDecideAsked
	g.toCallsRecap()
	g.press("enter")
	g.src.change(func(d *FactoryData) {
		d.Rows = slices.DeleteFunc(d.Rows, func(r FactoryRow) bool { return r.ID == -72 })
		delete(d.Cards, -72)
	})
	g.feed(factoryTickMsg{})
	if q := g.m.bar.question(); q != "" || len(g.m.bar.held) != 0 {
		t.Errorf("after its row left: asks %q, holds %d plans; want the plan dropped", q, len(g.m.bar.held))
	}
	if !slices.ContainsFunc(g.logEntries(), func(e logEntry) bool {
		return strings.Contains(e.text, "Post your replies on #4602: dropped, its row left home")
	}) {
		t.Errorf("the action log lacks why the plan was dropped: %+v", g.logEntries())
	}
}
