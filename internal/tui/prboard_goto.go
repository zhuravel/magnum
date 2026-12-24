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
	prbGotoTakenMsg struct{ r GotoRequest }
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
		if r, ok := take(); ok {
			return prbGotoTakenMsg{r: r}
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

// gotoKept shows the wait kept in gotoPending once the rows loaded and the
// keyboard is free (gotoBusy); none before. One kept longer than GotoKeep
// is dropped: a click long ago does not move the board now.
func (m prBoardModel) gotoKept() (prBoardModel, tea.Cmd) {
	if m.gotoPending == nil || !m.haveData || m.gotoBusy() {
		return m, nil
	}
	if gotoStale(m.gotoPendingAt, m.opts.Now()) {
		m.gotoPending = nil
		return m, nil
	}
	return m.gotoWait(*m.gotoPending, m.gotoPendingAt)
}

// gotoBusy reports whether something has the board's keyboard, which a
// goto must not take away: a y/N, E's chooser, the menu, the filter's
// line, the settings screen over the board.
func (m prBoardModel) gotoBusy() bool {
	return m.confirm != nil || m.choose != nil || m.menu.open || m.filtering || m.leaving || m.settingsOpen
}

// gotoWait puts the cursor on the row of want's PR, as n does (the card,
// when open, follows it); a PR the view, the owner scope, the filter or h
// hides is shown by widening this board to every PR of every owner (no
// saved setting changes), and the footer says so. A wait the list no
// longer holds still selects its PR, and the footer says it no longer
// waits; one of no PR on the board says that. Before the first load the
// request waits for it. While something has the keyboard (gotoBusy) the
// board is not moved: the footer says what waits, and the request is kept
// (gotoPending, with at, when goto left it) until nothing has it, when the
// next second shows it (gotoKept).
func (m prBoardModel) gotoWait(want needyou.Item, at time.Time) (prBoardModel, tea.Cmd) {
	if !m.haveData {
		m.gotoPending, m.gotoPendingAt = &want, at
		return m, nil
	}
	m.gotoPending = nil
	it, waits := gotoIn(m.needs, want)
	name := cmp.Or(it.PRKey(), it.Key)
	if !waits {
		it, name = want, want.Key // a wait that is gone by its own key, not its PR's
	}
	if m.gotoBusy() {
		m.gotoPending, m.gotoPendingAt = &want, gotoAsked(at, m.opts.Now())
		cmd := m.note(name + " waits on you: the board moves to it once you are done here")
		return m, cmd
	}
	if waits && it.Kind == needyou.KindPause { // no row of the board: its line says what to do
		cmd := m.note(it.Line)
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

// widen shows every row the last load has on this board alone: every
// owner, the view of all, no filter, nothing hidden. A click changes no
// saved setting, so none of it is told (OwnerChanged, ViewChanged,
// HideToggled): the next board opens as you left it.
func (m *prBoardModel) widen() {
	m.owner, m.boardView, m.hide = "", ViewAll, false
	m.filter.SetValue("")
	m.rebuild()
}
