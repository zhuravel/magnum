package tui

import (
	"slices"
	"testing"
)

// stackAsk is the y/N a task card offers s with (its Stack), as the factory
// words it.
const stackAsk = "Stack PR-12393 on PR-12392: PR-12393's base becomes PR-12392's reviewed head abc1234abc12; PR-12393 merges it into " +
	"its branch (a conflict goes to its writer) and runs its checks again, and its PR opens on PR-12392's branch once PR-12392 is pushed?"

// The task card's s stacks the task behind the y/N the factory wrote for
// it (the card's Stack, naming both tasks), and only y sends it, with the
// task it goes on; a stacked task's s undoes the stack, and its STACK line
// says what it is stacked on. A card that offers no s asks nothing.
func TestTheTaskCardsStackKeyAsksYNAndSendsTheStack(t *testing.T) {
	h := testFactory(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		c := d.Cards[5]
		c.Task = fixtureRetryCard()
		c.Task.Retry, c.Task.Stack, c.Task.StackOn = false, stackAsk, 4
		d.Cards[5] = c
	})
	h.press("ctrl+r")
	h.open("PR-12330")
	mustContain(t, h.view(), "s stack")
	h.press("s")
	mustContain(t, cardSquash(h.view()), "Stack PR-12393 on PR-12392: PR-12393's base becomes PR-12392's reviewed head")
	h.press("n")
	if h.act.calls() != 0 {
		t.Fatal("s stacked the task before y")
	}
	h.press("s")
	next, send := h.m.Update(keyMsg("y"))
	h.m = next.(factoryModel)
	mustContain(t, cardSquash(h.view()), "sending stack 0:00") // the row's mark while the request runs, as every action key's
	h.run(send)
	if !slices.Equal(h.act.stacks, []factoryStackCall{{task: 5, on: 4}}) || h.act.calls() != 1 {
		t.Fatalf("stacks %+v (%d calls), want task 5 on task 4", h.act.stacks, h.act.calls())
	}

	stacked := testFactory(t, 140, 40)
	stacked.src.change(func(d *FactoryData) {
		c := d.Cards[5]
		c.Task = fixtureRetryCard()
		c.Task.Retry = false
		c.Task.Stack, c.Task.StackLine = "Unstack PR-12393 from PR-12392: its base is the repository's base again?",
			"stacked on PR-12392 (#4501) at abc1234abc12: its PR opens on PR-12392's branch"
		d.Cards[5] = c
	})
	stacked.press("ctrl+r")
	stacked.open("PR-12330")
	v := stacked.view()
	mustContain(t, v, "STACK")
	mustContain(t, v, "stacked on PR-12392 (#4501)")
	mustContain(t, v, "s unstack")
	stacked.press("s", "y")
	if !slices.Equal(stacked.act.stacks, []factoryStackCall{{task: 5, off: true}}) {
		t.Fatalf("stacks %+v, want task 5's stack undone", stacked.act.stacks)
	}

	plain := testFactory(t, 140, 40)
	plain.src.change(func(d *FactoryData) {
		c := d.Cards[5]
		c.Task = fixtureRetryCard()
		d.Cards[5] = c
	})
	plain.press("ctrl+r")
	plain.open("PR-12330")
	plain.press("s", "y")
	if plain.act.calls() != 0 {
		t.Fatalf("s on a card that offers no stack sent %d requests", plain.act.calls())
	}

	// A stacked task whose writer merges its base: s says why it does not
	// unstack now, and asks nothing.
	const no = "PR-12393 is back at its writer to merge PR-12392's head abc1234abc12, as its stack asked: unstack it once that merge " +
		"passed PR-12393's checks (PR-12393 then keeps PR-12392's changes) or PR-12393 waits on you"
	merging := testFactory(t, 140, 40)
	merging.src.change(func(d *FactoryData) {
		c := d.Cards[5]
		c.Task = fixtureRetryCard()
		c.Task.Retry = false
		c.Task.StackLine, c.Task.StackNo = "stacked on PR-12392 (#4501) at abc1234abc12: its PR opens on PR-12392's branch", no
		d.Cards[5] = c
	})
	merging.press("ctrl+r")
	merging.open("PR-12330")
	merging.press("s")
	mustContain(t, cardSquash(merging.view()), "PR-12393 is back at its writer to merge PR-12392's head")
	merging.press("y")
	if merging.act.calls() != 0 {
		t.Fatalf("s while the writer merges the base sent %d requests", merging.act.calls())
	}
}
