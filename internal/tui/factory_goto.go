package tui

import (
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/zhuravel/magnum/internal/needyou"
)

// `magnum goto` on the factory screen (DECISIONS "`magnum goto <key>` shows where
// you act on a wait"): a click on an alert, or on a row of Needs you, shows
// the wait's card. The command leaves the running screen a request, which
// the screen asks for every second (FactoryOptions.Goto); a screen the
// command opened names it on its command line (FactoryOptions.GotoFirst).

// gotoEvery is how often a screen asks for a request of `magnum goto`.
const gotoEvery = time.Second

// GotoKeep is how long a request of `magnum goto` holds: a screen takes
// none older, and drops one it kept that long while you were busy.
const GotoKeep = time.Minute

// GotoRequest is a request of `magnum goto` a screen takes: the wait to
// show, and when goto left it (zero: when the screen took it).
type GotoRequest struct {
	Item needyou.Item
	At   time.Time
}

type (
	// factoryGotoMsg is the second at which the screen asks for a request.
	factoryGotoMsg struct{}
	// factoryGotoTakenMsg is a request taken: the wait to show.
	factoryGotoTakenMsg struct{ r GotoRequest }
)

// gotoAsked is when a request was left: at, else (no time) now.
func gotoAsked(at, now time.Time) time.Time {
	if at.IsZero() {
		return now
	}
	return at
}

// gotoIn is the item of l that a request of want shows: the one of its
// key or that joins a wait of its key (needyou.Item.Keys: a PR's waits are
// one item under the key of one of them), else, for a bare PR key
// (owner/repo#N), the one of its PR; ok is false for none, so the whole
// key of a wait that is gone names none while its PR waits on something
// else.
func gotoIn(l *needyou.List, want needyou.Item) (needyou.Item, bool) {
	if l == nil {
		return needyou.Item{}, false
	}
	if i := slices.IndexFunc(l.Items, func(x needyou.Item) bool { return x.Key == want.Key || slices.Contains(x.Keys, want.Key) }); i >= 0 {
		return l.Items[i], true
	}
	if pr := want.PRKey(); pr != "" && !strings.Contains(want.Key, " ") {
		if i := slices.IndexFunc(l.Items, func(x needyou.Item) bool { return x.PRKey() == pr }); i >= 0 {
			return l.Items[i], true
		}
	}
	return needyou.Item{}, false
}

// gotoStale reports whether a request kept since at is older than
// GotoKeep at now; one kept with no time (before the first load) is not.
func gotoStale(at, now time.Time) bool {
	return !at.IsZero() && now.Sub(at) > GotoKeep
}

// gotoTick asks for the next request in a second; none without
// opts.Goto.
func (m factoryModel) gotoTick() tea.Cmd {
	if m.opts.Goto == nil {
		return nil
	}
	return m.opts.Tick(gotoEvery, func(time.Time) tea.Msg { return factoryGotoMsg{} })
}

// takeGoto asks opts.Goto for a request off the screen's goroutine (it
// reads and removes a file).
func (m factoryModel) takeGoto() tea.Cmd {
	take := m.opts.Goto
	if take == nil {
		return nil
	}
	return func() tea.Msg {
		if r, ok := take(); ok {
			return factoryGotoTakenMsg{r: r}
		}
		return nil
	}
}

// focusedCmd tells opts.Focused that the screen's terminal gained or lost
// the focus at the event's time; none without it.
func (m factoryModel) focusedCmd(focused bool) tea.Cmd {
	tell := m.opts.Focused
	if tell == nil {
		return nil
	}
	at := m.now()
	return func() tea.Msg {
		tell(focused, at)
		return nil
	}
}

// gotoKept shows the wait kept in gotoPending once home loaded and nothing
// is typed or asked any more; none before. One kept longer than GotoKeep
// is dropped: a click long ago does not move the screen now.
func (m *factoryModel) gotoKept() tea.Cmd {
	if m.gotoPending == nil || !m.haveData || m.gotoBusy() {
		return nil
	}
	if gotoStale(m.gotoPendingAt, m.now()) {
		m.gotoPending = nil
		return nil
	}
	return m.gotoWait(*m.gotoPending, m.gotoPendingAt)
}

// gotoWait shows the wait want: its card, on home's row of it (waitRow),
// with the cursor on that row; a wait the list no longer holds still shows
// its row's card when home has one, and the footer says it no longer
// waits. Before the first load the request waits for it. A screen where
// something is typed or asked (gotoBusy) is not moved: the footer says
// what waits, and the request is kept (gotoPending, with at, when goto
// left it) until nothing is, when the next second shows it (gotoKept).
func (m *factoryModel) gotoWait(want needyou.Item, at time.Time) tea.Cmd {
	if !m.haveData {
		m.gotoPending, m.gotoPendingAt = &want, at
		return nil
	}
	m.gotoPending = nil
	it, waits := gotoIn(m.data.Needs, want)
	if !waits {
		it = want
	}
	name, _ := it.Parts()
	if !waits {
		name = want.Key
	}
	if m.gotoBusy() {
		m.gotoPending, m.gotoPendingAt = &want, gotoAsked(at, m.now())
		return m.note(name + " waits on you: its card opens once you are done here")
	}
	id, ok := m.waitRow(it)
	if !ok {
		if waits {
			m.goHome()
			return m.note(it.Words)
		}
		return m.note(name + " no longer waits on you")
	}
	m.goHome()
	m.openCard(id)
	if !waits {
		return m.note(name + " no longer waits on you")
	}
	return nil
}

// gotoBusy reports whether something is typed or asked on the screen,
// which a goto must not take away: the new task's form, a filter, an
// answer, a note, a y/N, a chooser, a rating that waits for its reason,
// the settings screen over this one.
func (m factoryModel) gotoBusy() bool {
	if m.view == fvNew || m.filtering || m.q.typing || m.q.reasons || m.q.overriding || m.bar.asking != nil || m.bar.choose != nil ||
		m.settingsOpen || m.pendingRating() != 0 {
		return true
	}
	if rs := m.readies[m.task]; rs != nil && (m.view == fvReady || m.view == fvTask) && (rs.reasons || rs.noting) {
		return true
	}
	return false
}
