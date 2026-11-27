package tui

// The task card's s: stack the task on another task of its repository, so
// its PR opens on that task's branch, or undo its stack, as `magnum factory
// stack`, behind the y/N the factory wrote for it (the card's Stack, which
// names both tasks and what happens), and its STACK line.

import (
	"context"

	tea "charm.land/bubbletea/v2"
)

// stackKey stacks a task on another, or undoes its stack.
const stackKey = "s"

// askStack asks the y/N of task card c's Stack, and its y stacks the task
// (or undoes its stack); a card that offers none says why (StackNo) or so,
// and asks nothing. The question wraps, as S's does: it names both tasks
// and what follows.
func (m *factoryModel) askStack(c TaskCard) tea.Cmd {
	switch {
	case c.Stack == "" && c.StackNo != "":
		return m.note(c.StackNo)
	case c.Stack == "":
		return m.note(stackKey + " stacks a task on another of its repository with a ready card: " + c.Key + " has none to stack on")
	}
	task, act, on := m.task, m.act, c.StackOn
	was := m.bar.asking
	noun := "stack"
	if on == 0 {
		noun = "unstack"
	}
	cmd := m.ask(&factoryFollow{kind: followTask, task: task}, onRow(task, noun), c.Stack,
		func(ctx context.Context) (ActionResult, error) { return act.Stack(ctx, task, on, on == 0) })
	if was == nil && m.bar.asking != nil {
		m.bar.asking.wrap = true
	}
	return cmd
}

// stackItem is the menu's s on task card c, live when the card offers it
// and acts (the screen runs actions): undo its stack on a stacked task's
// card, else stack it.
func stackItem(c TaskCard, acts bool) menuItem {
	label := "stack it on another task"
	if c.Stack != "" && c.StackOn == 0 {
		label = "unstack it"
	}
	return menuItem{label, stackKey, stackKey, acts && c.Stack != ""}
}

// stackRows is the STACK line under the task card's facts: none without
// one.
func (p *cardPainter) stackRows(line string) []string {
	if line == "" {
		return nil
	}
	const x = 1 + len("WAITING FOR") + 2
	return p.labelRowsAs("STACK", p.st.Section, x, []cell{cell{{line, noStyle}}.fit(max(p.width-1-x, 1))})
}
