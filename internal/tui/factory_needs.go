package tui

import (
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/needyou"
)

// factoryWaitsKey is the factory screen's key to the oldest wait on you:
// its walk of what needs you (nextDecision), oldest first.
const factoryWaitsKey = "a"

// withLineUnder is frame with line under its first line (the title) when
// shown; frame itself otherwise.
func withLineUnder(frame, line string, shown bool) string {
	if !shown {
		return frame
	}
	title, rest, ok := strings.Cut(frame, "\n")
	if !ok {
		return frame + "\n" + line
	}
	return title + "\n" + line + "\n" + rest
}

// waitsLine is the factory screen's waits line (needs.go) at width w; ""
// without the list.
func (m factoryModel) waitsLine(w int) string {
	if m.data.Needs == nil {
		return ""
	}
	return waitsLineWith(m.st, m.g, *m.data.Needs, m.now(), w, m.waitsHint(), nudgeSnoozeText(m.data.NudgeSnoozed, m.now()))
}

// waitsHint is what the waits line says of the oldest wait: that a jumps
// to it while this screen has its row, else that a jumps to the oldest one
// it has, else where it is (the review daemon's PR on the PR board; the
// factory's own blocker in the title's facts, which needs no hint).
func (m factoryModel) waitsHint() string {
	items := m.data.Needs.Items
	switch {
	case len(items) == 0:
		return ""
	case m.waitRowOK(items[0]):
		return factoryWaitsKey + " jumps to it"
	case slices.ContainsFunc(items[1:], m.waitRowOK):
		return factoryWaitsKey + " jumps to the oldest here"
	case items[0].Daemon == needyou.DaemonReview:
		return "on the PR board"
	}
	return ""
}

// waitRowOK reports whether home has a row of item it (waitRow).
func (m factoryModel) waitRowOK(it needyou.Item) bool {
	_, ok := m.waitRow(it)
	return ok
}

// waitRow is the id of home's row of item it: its task's, else the row of
// its PR (your own PR's, or a task's that carries it); ok is false when
// home has none (a blocker, another's PR).
func (m factoryModel) waitRow(it needyou.Item) (int64, bool) {
	if it.Task > 0 && slices.ContainsFunc(m.data.Rows, func(r FactoryRow) bool { return r.ID == it.Task }) {
		return it.Task, true
	}
	k := it.PRKey()
	if k == "" {
		return 0, false
	}
	for _, r := range m.data.Rows {
		if r.ID != 0 && r.PR != nil && needsPRKey(r.PR.Ref) == k {
			return r.ID, true
		}
	}
	return 0, false
}
