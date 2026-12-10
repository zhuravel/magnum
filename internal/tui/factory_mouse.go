package tui

// The factory screen's mouse (spec 9.D, mouse.go): the wheel moves home's
// cursor, the task card's mark and the help's and the log's lines; a click
// selects a row on home and a double click is enter; a right click opens a
// menu built from the view's own keys, dimmed by their refusals, and an
// item runs its key's path, y/N question included. A click while a question
// waits takes it down unanswered (a plan's is held again, any other is
// cancelled) and starts nothing.

import (
	"cmp"
	"slices"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

func (m *factoryModel) updateMouse(msg tea.MouseMsg) tea.Cmd {
	if !m.mouseOn {
		return nil
	}
	ev := msg.Mouse()
	switch msg.(type) {
	case tea.MouseWheelMsg:
		if m.bar.asking == nil && m.bar.choose == nil && !m.menu.open {
			m.wheel(ev.Button)
		}
	case tea.MouseClickMsg:
		// A click is your input, as a key is; it hits what the frame drew (the
		// digest too), and only then is the digest seen.
		home := m.view == fvHome
		cmd := m.click(ev)
		return tea.Batch(m.seeHomeOf(home), cmd)
	}
	return nil
}

// wheel moves by wheelStep rows (or lines); it never acts.
func (m *factoryModel) wheel(b tea.MouseButton) {
	n := 0
	switch b {
	case tea.MouseWheelDown:
		n = wheelStep
	case tea.MouseWheelUp:
		n = -wheelStep
	default:
		return
	}
	switch m.view {
	case fvHome:
		m.moveTo(m.selIdx + n)
	case fvTask:
		c := m.taskCard()
		m.cursors[m.task] = min(max(c.Cursor+n, 0), max(taskStops(c)-1, 0))
	case fvHelp, fvLog:
		m.scroll = max(m.scroll+n, 0)
		m.clampScroll()
	case fvRecap: // a recap longer than its pane, as its keys scroll it
		m.q.scroll = scrollFrom(m.recapWindow(), n)
		m.readRecap()
	case fvQuestion:
		if m.q.files { // a call's files view longer than its pane
			m.q.scroll = scrollFrom(m.filesWindow(), n)
		}
	}
}

// click is a button going down: it takes a question down (a plan's held
// again) and closes E's chooser, works the menu, selects or opens a row,
// or opens the menu.
func (m *factoryModel) click(ev tea.Mouse) tea.Cmd {
	m.filtering = false // a click hands the keys back from the filter, which it keeps
	switch {
	case m.bar.asking != nil || m.bar.choose != nil:
		cmd, _ := m.bar.cancel()
		m.asked = nil
		return cmd
	case m.menu.open:
		return m.menuClick(ev)
	case m.view == fvNew || (m.view == fvQuestion && m.q.typing) || (m.view == fvReady && m.readyState().noting):
		return nil // the keyboard types here
	}
	row, onRow := m.rowAt(ev.Y)
	switch ev.Button {
	case tea.MouseLeft:
		if !onRow {
			return nil
		}
		m.moveTo(slices.Index(m.order(), row))
		if m.clickTwice(m.taskKey(row), m.now()) {
			cmd, _ := m.homeKey("enter")
			return cmd
		}
	case tea.MouseRight:
		if onRow {
			m.moveTo(slices.Index(m.order(), row))
		}
		if len(m.menuItems()) > 0 {
			m.menu = ctxMenu{open: true, x: ev.X, y: ev.Y, rowKey: m.menuOwner()}
		}
	}
	return nil
}

// rowAt is the task drawn on home at screen line y.
func (m factoryModel) rowAt(y int) (int64, bool) {
	if m.view != fvHome {
		return 0, false
	}
	_, lines := renderFactory(m.homeFrame(), m.viewWidth(), m.viewHeight(), m.st, m.g, m.now())
	under := needsLines(m.data.Needs) // the waits line render puts under the title
	for id, l := range lines {
		if l >= 1 {
			l += under
		}
		if l == y {
			return id, true
		}
	}
	return 0, false
}

// menuOwner names what the menu is for: home's row, or the card's task. An
// item runs only while it still is.
func (m factoryModel) menuOwner() string {
	if m.view == fvHome {
		r, ok := m.selectedRow()
		switch {
		case ok && r.yourPR():
			return r.PR.Ref
		case ok:
			return m.taskKey(r.ID)
		}
		return ""
	}
	return m.taskKey(m.task)
}

// callMenu is the menu of call card c's call q: the mark taken, its files
// view (its way back while it shows), its thread, the fixer's report, done
// on GitHub, the previous call and back.
func (m factoryModel) callMenu(c QuestionCard, q CardQuestion, acts bool) []menuItem {
	path, name := m.reportOf(m.task)
	files := menuItem{"show the files", filesKey, filesKey, drawnDetail(q) != nil}
	if c.files {
		files.label = "back to the call"
	}
	return []menuItem{
		{"take the marked one", "enter", "enter", c.Cursor >= 0 && c.Cursor < len(q.Options) && !c.files}, files,
		{"open its thread", "b", "b", acts && q.URL != ""}, {"read " + cmp.Or(name, "the fixer's report"), reportKey, reportKey, path != ""},
		{"mark it done on GitHub", "d", "d", acts && !unraised(c)}, {"previous call", "backspace", "backspace", c.Current > 0},
		{"back", "esc", "esc", true},
	}
}

// menuItems are the view's actions as the menu lists them: the same keys,
// dimmed when the key would be refused. A question's y is never an item: a
// click never confirms.
func (m factoryModel) menuItems() []menuItem {
	acts := m.act != nil
	switch m.view {
	case fvHome:
		sel, row := m.selectedRow()
		_, decision := m.nextDecision()
		c := m.data.Cards[sel.ID].Task
		pr, hasPR := FactoryPR{}, row && sel.PR != nil
		if hasPR {
			pr = *sel.PR
		}
		fixKeys := []menuItem{
			{"fix what is open", "f", "f", acts && hasPR}, {prFixOffVerb(pr), "F", "F", acts && hasPR && (pr.FixOff || pr.Off == "")},
			{"stop magnum's loop", "K", "K", acts && hasPR && pr.Fixing}, {"merge the parent", "P", "P", acts && hasPR && !pr.Fixing},
			m.fixCIItem(sel, row), m.stagingItem(sel, row),
		}
		if pr.RecreateDBs { // only where the fix failed to start for its copy's databases
			fixKeys = slices.Insert(fixKeys, 2, menuItem{"recreate the copy's databases", "D", "D", acts})
		}
		fixKeys = append(fixKeys, m.prMenu(sel, row, true)...)
		if row && sel.yourPR() { // your PR: its PR's card, magnum's pane, no pane of the factory's
			return slices.Concat([]menuItem{{"open its card", "enter", "enter", true}}, fixKeys, []menuItem{
				{"step into magnum's pane", "o", "o", acts}, {"open its PR", "b", "b", acts && c.PRURL != ""},
				{"open its Jira issue", "t", "t", acts && c.IssueURL != ""}, m.reportItem(sel.ID), {"oldest that needs you", "a", "a", decision},
				{"new task", "n", "n", acts},
				{"refresh", "ctrl+r", "ctrl+r", true}, {"action log", logKey, logKey, true}, {"help", "?", "?", true},
			})
		}
		return slices.Concat([]menuItem{
			{"open its card", "enter", "enter", row}, {"oldest that needs you", "a", "a", decision},
			m.oItem(sel, row, acts), {"talk with its liaison", "T", "T", row && acts},
			{"open its PR", "b", "b", row && acts && c.PRURL != ""}, {"open its Jira issue", "t", "t", row && acts && c.IssueURL != ""},
			m.reportItem(sel.ID)}, fixKeys, []menuItem{{"new task", "n", "n", acts},
			{"refresh", "ctrl+r", "ctrl+r", true}, {"action log", logKey, logKey, true}, {"help", "?", "?", true},
		})
	case fvQuestion:
		c, ok := m.questionCard()
		if !ok || len(c.Questions) == 0 {
			return []menuItem{{"back", "esc", "esc", true}}
		}
		q := c.Questions[c.Current]
		if c.Calls != nil {
			return m.callMenu(c, q, acts)
		}
		return []menuItem{
			{"take the marked one", "enter", "enter", c.Cursor >= 0 && c.Cursor < len(q.Options)},
			{"flag it needless", "−", "-", c.Needless}, {"previous question", "backspace", "backspace", c.Current > 0},
			{"step into its pane", "o", "o", acts}, {"talk with its liaison", "T", "T", acts}, {"back", "esc", "esc", true},
		}
	case fvRecap: // a click there answers its standing question with no: no menu
	case fvReady:
		c, _ := m.readyCard()
		items := []menuItem{
			{"read the diff", "d", "d", acts}, {"push + PR", "1", "1", acts && c.NoPush == ""},
			{"send back", "2", "2", acts}, {"drop", "3", "3", acts}, {"read the QA report", reportKey, reportKey, c.QAReport != ""},
		}
		if c.Known > 0 { // the key exists only on a card that counts known defects
			items = append(items, menuItem{"send the known defects back", knownKey, knownKey, acts})
		}
		return append(items, menuItem{"step into its pane", "o", "o", acts}, menuItem{"talk with its liaison", "T", "T", acts},
			menuItem{"back", "esc", "esc", true})
	case fvTask:
		if m.pendingRating() != 0 { // esc and "back" would store the rating with no reason: a click never does
			return nil
		}
		c := m.taskCard()
		r, _ := m.row(m.task)
		pr, hasPR := FactoryPR{}, r.PR != nil
		if hasPR {
			pr = *r.PR
		}
		fixKeys := []menuItem{
			{"fix what is open", "f", "f", acts && hasPR}, {prFixOffVerb(pr), "F", "F", acts && hasPR && (pr.FixOff || pr.Off == "")},
			{"stop magnum's loop", "K", "K", acts && hasPR && pr.Fixing}, m.fixCIItem(r, r.ID != 0), m.stagingItem(r, r.ID != 0),
		}
		fixKeys = append(fixKeys, m.prMenu(r, r.ID != 0, !c.Retry)...)
		if r.yourPR() { // your PR's card: no task to retry, diff or drop
			return slices.Concat(fixKeys, []menuItem{
				{"step into magnum's pane", "o", "o", acts}, {"open its PR", "b", "b", acts && c.PRURL != ""},
				{"open its Jira issue", "t", "t", acts && c.IssueURL != ""}, m.reportItem(m.task), {"back", "esc", "esc", true},
			})
		}
		return slices.Concat([]menuItem{
			{"retry", "r", "r", acts && c.Retry}, acceptItem(c, acts),
			{"end the local review", finishKey, finishKey, acts && c.FinishReview != ""},
			stackItem(c, acts),
			{"diff", "d", "d", acts}, {"rate +", "+", "+", acts && c.Rate}, {"rate −", "−", "-", acts && c.Rate}, {"drop", "x", "x", acts},
			{"step into its pane", "o", "o", acts}, {"talk with its liaison", "T", "T", acts}, {"open its PR", "b", "b", acts && c.PRURL != ""},
			{"open its Jira issue", "t", "t", acts && c.IssueURL != ""}, m.reportItem(m.task)}, fixKeys,
			[]menuItem{{"back", "esc", "esc", true}})
	}
	return nil
}

// fixCIItem is the menu's c on row r (a row the menu is for when ok), in the
// board's words: dimmed where c refuses (the board's refusals of a PR
// merged, in a round or in a fix loop), on a row without a PR and when the
// screen runs no actions; its run asks the plan, as the key does.
func (m factoryModel) fixCIItem(r FactoryRow, ok bool) menuItem {
	d := rowActDefs[actFixCI]
	live := ok && m.act != nil && r.PR != nil && actionRefusal(actFixCI, m.prActRow(r, true)) == ""
	return menuItem{d.label, d.key, d.key, live}
}

// stagingItem is the menu's E on row r (a row the menu is for when ok), in
// the board's words: dimmed where E refuses (stagingRow) or the screen runs
// no actions; its run opens the chooser, as the key does.
func (m factoryModel) stagingItem(r FactoryRow, ok bool) menuItem {
	_, _, why := m.stagingRow(r)
	d := rowActDefs[actStaging]
	return menuItem{d.label, d.key, d.key, ok && m.act != nil && why == ""}
}

// prMenu are the menu's items of r, R, z, M and U on row r (a row the menu
// is for when ok), in the board's words and dimmed where the board's
// predicate refuses them, all dimmed on a row without a PR; reviewOnR
// false leaves the review out (r retries on that card).
func (m factoryModel) prMenu(r FactoryRow, ok, reviewOnR bool) []menuItem {
	acts := factoryPRActs
	if !reviewOnR {
		acts = slices.DeleteFunc(slices.Clone(acts), func(a rowAct) bool { return a == actReview })
	}
	if !ok || r.PR == nil {
		return actionMenu(acts, actRow{}, false, nil)
	}
	return actionMenu(acts, m.prActRow(r, reviewOnR), m.act != nil, nil)
}

// menuKey is a key while the menu is open: move, run the highlighted item
// (enter) or the item whose key it is, or close (esc, q).
func (m *factoryModel) menuKey(k string) tea.Cmd {
	items := m.menuItems()
	switch k {
	case "esc", "q":
		m.menu = ctxMenu{}
		return nil
	case "enter", "space":
		return m.runMenuItem(items, m.menu.sel)
	}
	if sel, ok := menuNav(k, m.menu.sel, len(items)); ok {
		m.menu.sel = sel
		return nil
	}
	if i := menuKeyItem(items, k); i >= 0 {
		return m.runMenuItem(items, i)
	}
	return nil
}

// menuClick runs the item clicked; a click outside the menu, or a right
// click, closes it.
func (m *factoryModel) menuClick(ev tea.Mouse) tea.Cmd {
	items := m.menuItems()
	l := placeMenu(items, m.menu.sel, m.menu.x, m.menu.y, m.viewWidth(), m.screenHeight())
	switch i := l.item(ev.X, ev.Y); {
	case ev.Button != tea.MouseLeft || i == -2:
		m.menu = ctxMenu{}
	case i >= 0:
		m.menu.sel = i
		return m.runMenuItem(items, i)
	}
	return nil
}

// runMenuItem closes the menu and presses item i's key the way the
// keyboard would. A dimmed item does nothing and leaves the menu open.
func (m *factoryModel) runMenuItem(items []menuItem, i int) tea.Cmd {
	if i < 0 || i >= len(items) || !items[i].ok {
		return nil
	}
	owner := m.menu.rowKey
	m.menu = ctxMenu{}
	if m.menuOwner() != owner {
		return m.bar.show("that task is no longer there", factoryFlashFailed)
	}
	return m.viewKey(tea.KeyPressMsg(menuPress(items[i].key)))
}

// menuPress is the key press of a menu item's key.
func menuPress(k string) tea.Key {
	switch k {
	case "enter":
		return tea.Key{Code: tea.KeyEnter}
	case "esc":
		return tea.Key{Code: tea.KeyEscape}
	case "backspace":
		return tea.Key{Code: tea.KeyBackspace}
	case "ctrl+r":
		return tea.Key{Code: 'r', Mod: tea.ModCtrl}
	}
	r, _ := utf8.DecodeRuneInString(k)
	return tea.Key{Code: r, Text: k}
}
