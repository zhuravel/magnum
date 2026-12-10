package tui

import (
	"slices"
	"strings"
	"testing"
)

// T on a task's row (home's) and on its task card talks with the task's
// liaison, as `magnum factory talk`: y/N first, y sends the talk and steps
// into the liaison's pane, any other key sends nothing. A done task is
// talked about too (why it ended, what it left), and a row of your PR has
// no task: no T there. Before, the liaison was reachable only through the command, and
// the screen never said it exists.

const talkAsk = "Talk with PR-12371's liaison? It starts one Claude agent for this task in the factory's session, or finds the one already there"

// T on a task's row asks; n, then any other key, sends nothing; y sends the
// talk and the footer says you are in the liaison's pane. The task card's T
// asks the same, and its hints offer it.
func TestTOnATaskRowAsksThenTalksWithItsLiaison(t *testing.T) {
	h := testFactory(t, 140, 40)
	h.press("g")
	h.selectRow("PR-12371")
	id := h.m.selID
	h.press("T")
	if got := h.m.bar.question(); got != talkAsk {
		t.Fatalf("T asks %q, want %q", got, talkAsk)
	}
	h.press("n", "T", "x")
	if got := h.act.talked(); len(got) != 0 {
		t.Fatalf("n and x sent talks %v", got)
	}
	h.press("T", "y")
	if got := h.act.talked(); !slices.Equal(got, []int64{id}) {
		t.Fatalf("y talked with %v, want task %d", got, id)
	}
	mustContain(t, h.view(), "you're in the pane of the liaison")

	h.press("enter")
	if h.m.view != fvTask {
		t.Fatalf("view %v, want PR-12371's task card", h.m.view)
	}
	mustContain(t, h.hintLine(), "T talk")
	h.press("T")
	if got := h.m.bar.question(); got != talkAsk {
		t.Fatalf("T on the task card asks %q, want %q", got, talkAsk)
	}
	h.press("y")
	if got := h.act.talked(); !slices.Equal(got, []int64{id, id}) {
		t.Errorf("y on the card talked with %v, want task %d twice", got, id)
	}
}

// T on a done task's row asks about how it ended, and y talks with its
// liaison, which explains what happened and records nothing; the done
// task's card offers T too. Before, T refused a task that ended: the one
// time you ask "why did this fail?" had no agent to ask.
func TestTOnADoneTaskTalksAboutHowItEnded(t *testing.T) {
	h := testFactory(t, 140, 40)
	h.press("g")
	h.selectRow("PR-12302")
	id := h.m.selID
	h.press("T")
	want := "Talk with PR-12302's liaison about how it ended? It starts one Claude agent for this task in the factory's session, " +
		"or finds the one already there; it explains and records nothing"
	if got := h.m.bar.question(); got != want {
		t.Fatalf("T on a done task asks %q, want %q", got, want)
	}
	h.press("y")
	if got := h.act.talked(); !slices.Equal(got, []int64{id}) {
		t.Fatalf("y talked with %v, want task %d", got, id)
	}
	h.press("enter")
	if h.m.view != fvTask {
		t.Fatalf("view %v, want PR-12302's task card", h.m.view)
	}
	mustContain(t, h.hintLine(), "T talk")
}

// A row of your PR has no task: T asks nothing and sends nothing there,
// and your PR's card offers no T.
func TestNoTOnAPRRowWithoutATask(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	h.selectRow("#4602")
	h.press("T")
	if q := h.m.bar.question(); q != "" {
		t.Fatalf("T on your PR's row asks %q", q)
	}
	mustContain(t, h.view(), "T talks with a task's liaison: #4602 is a PR with no task")
	h.press("y", "enter")
	mustNotContain(t, h.hintLine(), "T talk")
	h.press("T", "y")
	if got := h.act.talked(); len(got) != 0 {
		t.Errorf("your PR talked: %v", got)
	}
	if !strings.Contains(h.m.cardName, "#4602") {
		t.Errorf("the card open is %q, want #4602's", h.m.cardName)
	}
}
