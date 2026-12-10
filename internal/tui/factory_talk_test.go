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

// T is offered wherever a task shows: home's hint line and right-click menu
// on a task's row, and its question card and ready card, whose T asks the
// same y/N as home's and talks with the same liaison. Before, T worked only
// on home and the task card, and no hint line of home and no menu named it:
// the key that opens an agent that knows the task was found only in ?.
func TestTIsOfferedWhereverATaskShows(t *testing.T) {
	h := testFactory(t, 160, 40)
	h.press("g")
	h.selectRow("PR-12371")
	mustContain(t, h.hintLine(), "T talk")
	if ok, in := menuState(h.m.menuItems())["talk with its liaison"]; !ok || !in {
		t.Errorf("home's menu on a task's row: talk %v, offered %v", ok, in)
	}

	for _, c := range []struct {
		key  string
		view factoryView
	}{{"PR-12345", fvQuestion}, {"PR-12360", fvReady}} {
		h.press("esc", "esc", "g")
		h.selectRow(c.key)
		id := h.m.selID
		h.press("enter")
		if h.m.view != c.view {
			t.Fatalf("enter on %s opened view %v, want %v", c.key, h.m.view, c.view)
		}
		mustContain(t, h.hintLine(), "T talk")
		if ok, in := menuState(h.m.menuItems())["talk with its liaison"]; !ok || !in {
			t.Errorf("%s's card menu: talk %v, offered %v", c.key, ok, in)
		}
		before := len(h.act.talked())
		h.press("T")
		want := "Talk with " + c.key + "'s liaison? It starts one Claude agent for this task in the factory's session, or finds the one already there"
		if got := h.m.bar.question(); got != want {
			t.Fatalf("T on %s's card asks %q, want %q", c.key, got, want)
		}
		h.press("y")
		if got := h.act.talked(); len(got) != before+1 || got[before] != id {
			t.Fatalf("y on %s's card talked with %v, want task %d", c.key, got, id)
		}
	}
}

// Your PR's row has no task: home's menu there offers no talk.
func TestHomesMenuOffersNoTalkOnYourPR(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	h.selectRow("#4602")
	if _, in := menuState(h.m.menuItems())["talk with its liaison"]; in {
		t.Errorf("home's menu offers a talk on your PR's row")
	}
	mustNotContain(t, h.hintLine(), "T talk")
}

// The task card offers o in home's words for its task (the pane it steps
// into, or the output it follows), beside T: the two keys that reach an
// agent of the task. Before, the card took o but its hints left it out.
func TestTheTaskCardOffersO(t *testing.T) {
	h := testFactory(t, 160, 40)
	h.press("g")
	h.selectRow("PR-12371")
	mustContain(t, h.hintLine(), "o pane finding the cause")
	h.press("enter")
	if h.m.view != fvTask {
		t.Fatalf("view %v, want PR-12371's task card", h.m.view)
	}
	mustContain(t, h.hintLine(), "o pane finding the cause", "T talk")
}
