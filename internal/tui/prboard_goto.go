package tui

import (
	"cmp"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/zhuravel/magnum/internal/needyou"
)

// `magnum goto` on the PR board, as on the factory screen
// (factory_goto.go): a request the running board asks for every second
// (PRBoardOptions.Goto), or the wait `magnum tui --goto` names
// (PRBoardOptions.GotoFirst), puts the cursor on the wait's PR.

type (
	// prbGotoMsg is the second at which the board asks for a request.
	prbGotoMsg struct{}
	// prbGotoTakenMsg is a request taken: the wait to show.
	prbGotoTakenMsg struct{ it needyou.Item }
)

// gotoTick asks for the next request in a second; none without
// opts.Goto.
func (m prBoardModel) gotoTick() tea.Cmd {
	if m.opts.Goto == nil {
		return nil
	}
	return m.opts.Tick(gotoEvery, func(time.Time) tea.Msg { return prbGotoMsg{} })
}

// takeGoto asks opts.Goto for a request off the board's goroutine.
func (m prBoardModel) takeGoto() tea.Cmd {
	take := m.opts.Goto
	if take == nil {
		return nil
	}
	return func() tea.Msg {
		if it, ok := take(); ok {
			return prbGotoTakenMsg{it: it}
		}
		return nil
	}
}

// focusedCmd tells opts.Focused that the board's terminal gained or lost
// the focus; none without it.
func (m prBoardModel) focusedCmd(focused bool) tea.Cmd {
	tell := m.opts.Focused
	if tell == nil {
		return nil
	}
	at := m.opts.Now()
	return func() tea.Msg {
		tell(focused, at)
		return nil
	}
}

// gotoWait puts the cursor on the row of want's PR, as n does (the card,
// when open, follows it); a PR the view, the owner scope, the filter or h
// hides is shown by widening the board to every PR of every owner, and the
// footer says so. A wait the list no longer holds still selects its PR,
// and the footer says it no longer waits; one of no PR on the board says
// that. Before the first load the request waits for it. While a y/N, E's
// chooser, the menu or the filter has the keyboard the board is not moved:
// the footer says what waits and that n jumps to it.
func (m prBoardModel) gotoWait(want needyou.Item) (prBoardModel, tea.Cmd) {
	if !m.haveData {
		m.gotoPending = &want
		return m, nil
	}
	m.gotoPending = nil
	it, waits := want, false
	if m.needs != nil {
		for _, x := range m.needs.Items {
			if x.Key == want.Key {
				it, waits = x, true
				break
			}
		}
	}
	name := cmp.Or(it.PRKey(), it.Key)
	if m.confirm != nil || m.choose != nil || m.menu.open || m.filtering || m.leaving {
		cmd := m.note(name + " waits on you: " + boardWaitsKey + " jumps to it once you are done here")
		return m, cmd
	}
	i := m.waitRow(it)
	widened := false
	if i < 0 && it.PRKey() != "" && m.loadedRow(it.PRKey()) {
		m.widen()
		i, widened = m.waitRow(it), true
	}
	if i < 0 {
		cmd := m.note(name + " is not on the board")
		return m, cmd
	}
	if m.mode != prbDetail {
		m.mode = prbTable
	}
	m.moveTo(i)
	m.waitAt, m.detailScroll = it.PRKey(), 0
	var note string
	switch {
	case !waits:
		note = name + " no longer waits on you"
	case widened:
		note = name + ": the board shows every PR of every owner to show it"
	}
	if note == "" {
		return m, nil
	}
	cmd := m.note(note)
	return m, cmd
}

// loadedRow reports whether the last load has a row of the PR key k.
func (m prBoardModel) loadedRow(k string) bool {
	for _, r := range m.loaded {
		if boardPRKey(r) == k {
			return true
		}
	}
	return false
}

// widen shows every row the last load has: every owner, the view of all,
// no filter, nothing hidden; each change told as its own key tells it.
func (m *prBoardModel) widen() {
	if m.owner != "" {
		m.setOwner("")
	}
	if m.boardView != ViewAll {
		m.boardView = ViewAll
		if m.opts.ViewChanged != nil {
			m.opts.ViewChanged(ViewAll)
		}
	}
	m.filter.SetValue("")
	if m.hide {
		m.hide = false
		if m.opts.HideToggled != nil {
			m.opts.HideToggled(false)
		}
	}
	m.rebuild()
}
