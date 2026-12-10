package tui

import (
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

type (
	// factoryGotoMsg is the second at which the screen asks for a request.
	factoryGotoMsg struct{}
	// factoryGotoTakenMsg is a request taken: the wait to show.
	factoryGotoTakenMsg struct{ it needyou.Item }
)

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
		if it, ok := take(); ok {
			return factoryGotoTakenMsg{it: it}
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

// gotoWait shows the wait want: its card, on home's row of it (waitRow),
// with the cursor on that row; a wait the list no longer holds still shows
// its row's card when home has one, and the footer says it no longer
// waits. Before the first load the request waits for it. A screen where
// something is typed or asked (the new task's form, a filter, an answer, a
// note, a y/N) is not moved: the footer says what waits and that a jumps
// to it.
func (m *factoryModel) gotoWait(want needyou.Item) tea.Cmd {
	if !m.haveData {
		m.gotoPending = &want
		return nil
	}
	m.gotoPending = nil
	it, waits := want, false
	if l := m.data.Needs; l != nil {
		for _, x := range l.Items {
			if x.Key == want.Key {
				it, waits = x, true
				break
			}
		}
	}
	name, _ := it.Parts()
	if !waits {
		name = want.Key
	}
	if m.gotoBusy() {
		return m.note(name + " waits on you: " + factoryWaitsKey + " jumps to it once you are done here")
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
// which a goto must not take away.
func (m factoryModel) gotoBusy() bool {
	if m.view == fvNew || m.filtering || m.q.typing || m.q.reasons || m.q.overriding || m.bar.asking != nil || m.bar.choose != nil {
		return true
	}
	if rs := m.readies[m.task]; rs != nil && (m.view == fvReady || m.view == fvTask) && (rs.reasons || rs.noting) {
		return true
	}
	return false
}
