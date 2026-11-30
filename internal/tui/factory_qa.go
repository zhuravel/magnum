package tui

// Visual QA's key on the factory screen: the task card's A accepts what QA
// left you at the task's head, as `magnum factory retry --accept-qa`,
// behind y/N: the QA defects the writer declined, which QA's fix loop
// stopped on, the fixes a QA run did not walk again, or the states a walk
// could not reach. The card's AcceptQA names them; the factory sets it only
// where the accept goes on. At the local review's stop at the round limit
// or by your end, the same A accepts the findings the writer declined in
// its loop instead, as `magnum factory retry --accept-declined`: the card's
// AcceptDeclined names them and what follows (the factory sets at most one
// of the two). The ready card's e, the QA run's report, is the report key's
// (factory_report.go).

import (
	"context"

	tea "charm.land/bubbletea/v2"
)

// acceptQAKey accepts what QA left you: the writer's declines, its fixes QA
// did not walk again, or the states QA could not reach; or, at the local
// review's stop, the findings the writer declined in its loop.
const acceptQAKey = "A"

// acceptItem is the menu's A on task card c, live when the card offers it
// and acts (the screen runs actions): the local review's accept of the
// writer's declines, else QA's.
func acceptItem(c TaskCard, acts bool) menuItem {
	if c.AcceptDeclined != "" {
		return menuItem{"accept the writer's declines", acceptQAKey, acceptQAKey, acts}
	}
	return menuItem{"accept for QA", acceptQAKey, acceptQAKey, acts && c.AcceptQA != ""}
}

// askAccept asks y/N for the accept task card c offers on A: the local
// review's (AcceptDeclined), else QA's (AcceptQA); a card with nothing to
// accept asks nothing.
func (m *factoryModel) askAccept(c TaskCard) tea.Cmd {
	if c.AcceptDeclined != "" {
		return m.askAcceptDeclined(c)
	}
	return m.askAcceptQA(c)
}

// askAcceptQA asks y/N for the accept of what task card c's AcceptQA names;
// a card with nothing to accept asks nothing.
func (m *factoryModel) askAcceptQA(c TaskCard) tea.Cmd {
	if c.AcceptQA == "" {
		return nil
	}
	task, act, head := m.task, m.act, c.AcceptHead
	return m.ask(&factoryFollow{kind: followTask, task: task}, onRow(task, "QA accept"),
		"Accept for "+c.Key+": "+c.AcceptQA+", which the PR body then names as accepted by you?",
		func(ctx context.Context) (ActionResult, error) { return act.AcceptQA(ctx, task, head) })
}

// askAcceptDeclined asks y/N for the accept of the writer's declines task
// card c's AcceptDeclined names, with what follows: the task goes to its
// ready card, or what still keeps it with you. The question wraps over the
// card's footer, so all of it shows before y.
func (m *factoryModel) askAcceptDeclined(c TaskCard) tea.Cmd {
	task, act, head := m.task, m.act, c.AcceptHead
	was := m.bar.asking
	cmd := m.ask(&factoryFollow{kind: followTask, task: task}, onRow(task, "review accept"),
		"Accept for "+c.Key+" at its local review's stop: "+c.AcceptDeclined+"?",
		func(ctx context.Context) (ActionResult, error) { return act.AcceptDeclined(ctx, task, head) })
	if was == nil && m.bar.asking != nil {
		m.bar.asking.wrap = true
	}
	return cmd
}
