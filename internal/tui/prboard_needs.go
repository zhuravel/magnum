package tui

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/zhuravel/magnum/internal/needyou"
)

// boardWaitsKey moves the board's cursor to the oldest wait on you its view
// shows, then to the next on each press (a walk, oldest first).
const boardWaitsKey = "n"

// waitsLine is the board's waits line (needs.go) at width w; "" without
// the list.
func (m prBoardModel) waitsLine(w int) string {
	if m.needs == nil {
		return ""
	}
	return waitsLineWith(m.st, m.g, *m.needs, m.opts.Now(), w, m.waitsHint(), nudgeSnoozeText(m.nudgeSnoozed, m.opts.Now()))
}

// waitsHint is what the waits line says of the oldest wait on the board:
// that n jumps to it while its PR is in view, else that n jumps to the
// oldest one in view, else where it is (the factory's own, and your own PR
// the board leaves to the factory screen, on the factory screen; another
// PR of the review daemon outside this view).
func (m prBoardModel) waitsHint() string {
	items := m.needs.Items
	switch {
	case len(items) == 0:
		return ""
	case m.waitRow(items[0]) >= 0:
		return boardWaitsKey + " jumps to it"
	case slices.ContainsFunc(items[1:], func(it needyou.Item) bool { return m.waitRow(it) >= 0 }):
		return boardWaitsKey + " jumps to the " + leadWord(items) + " here"
	case items[0].Kind == needyou.KindPause: // its line says what to do; no screen has a row of it
		return ""
	case m.onFactory(items[0]):
		return "on the factory screen"
	}
	return "not in this view"
}

// onFactory reports whether wait it is on the factory screen rather than
// the board: the factory's own, home's wait of your own PR that is the
// factory's (its lane, needyou.Item.From), or your own PR the board leaves
// there (PRBoardOptions.OwnOnFactory).
func (m prBoardModel) onFactory(it needyou.Item) bool {
	if it.Daemon != needyou.DaemonReview || it.From != "" {
		return true
	}
	k := it.PRKey()
	return k != "" && m.opts.OwnOnFactory != nil && m.opts.OwnOnFactory(k)
}

// waitRow is the index in view of the row of item it's PR, -1 when the
// view shows none.
func (m prBoardModel) waitRow(it needyou.Item) int {
	k := it.PRKey()
	if k == "" {
		return -1
	}
	return slices.IndexFunc(m.view, func(r PRBoardRow) bool { return boardPRKey(r) == k })
}

// boardPRKey is row r's PR as needyou.PRKey says it.
func boardPRKey(r PRBoardRow) string {
	if r.Owner != "" && r.Repo != "" && r.Number > 0 {
		return needyou.PRKey(r.Owner+"/"+r.Repo, r.Number)
	}
	return needsPRKey(r.Ref)
}

// jumpWait is n: the cursor to the row of the oldest wait on you the view
// shows, or, when it stands on the row the last n put it on, to the next
// one after it in the list (wrapping); a note when the view shows none.
// The card, when open, follows the cursor.
func (m prBoardModel) jumpWait() (prBoardModel, tea.Cmd) {
	if m.needs == nil || m.needs.Len() == 0 {
		cmd := m.note("Nothing waits on you.")
		return m, cmd
	}
	items := m.needs.Items
	start := 0
	if r, ok := m.selected(); ok && m.waitAt != "" && boardPRKey(r) == m.waitAt {
		if i := slices.IndexFunc(items, func(it needyou.Item) bool { return it.PRKey() == m.waitAt }); i >= 0 {
			start = i + 1
		}
	}
	for j := range items {
		it := items[(start+j)%len(items)]
		if i := m.waitRow(it); i >= 0 {
			m.moveTo(i)
			m.waitAt, m.detailScroll = it.PRKey(), 0
			return m, nil
		}
	}
	text := "Nothing that waits on you is in this view."
	if m.onFactory(items[0]) {
		text = "Nothing that waits on you is in this view: the " + leadWord(items) + " is on the factory screen."
	}
	cmd := m.note(text)
	return m, cmd
}
