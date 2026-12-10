package tui

import "testing"

// The menu of a call card magnum has not raised yet dims "mark it done on
// GitHub", as the key is refused there; once raised it is live. Mutant: the
// menu item live whatever the card.
func TestTheMenuOfACardMagnumHasNotRaisedDimsDoneOnGitHub(t *testing.T) {
	for _, unraised := range []bool{true, false} {
		h, _ := testCalls(t, 140, 40)
		withItems(h, false, itemLocal, itemDescription)
		h.src.change(func(d *FactoryData) {
			c := d.Cards[-72]
			q := *c.Question
			calls := *q.Calls
			calls.Unraised = unraised
			q.Calls = &calls
			c.Question = &q
			d.Cards[-72] = c
		})
		h.press("ctrl+r")
		h.open("#4602")
		mustContain(t, h.view(), "#4602 · item 1 of 2")
		if got := menuState(h.m.menuItems())["mark it done on GitHub"]; got == unraised {
			t.Errorf("unraised %v: the menu's done on GitHub is live %v, want live only on a raised card", unraised, got)
		}
	}
}
