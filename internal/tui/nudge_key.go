package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
)

// The nudges (`magnum nudge`: the voice and the notifications of what waits
// on you) on both screens: Z snoozes them for NudgeSnoozeFor after y/N, and
// the waits line says till when while they are snoozed.

// nudgeSnoozeKey snoozes the nudges, on the PR board and the factory screen.
const nudgeSnoozeKey = "Z"

// NudgeSnoozeFor is how long Z snoozes the nudges.
const NudgeSnoozeFor = time.Hour

const (
	nudgeSnoozeQuestion = "Snooze the nudges (the voice and the notifications of what waits on you) for 1 hour?"
	nudgeSnoozeWhat     = "snooze the nudges"
)

// nudgeSnoozeText is what the waits line says of a snooze till until,
// "nudges snoozed till 14:30" ("till Fri 14:30" on another day); "" when
// the nudges are not snoozed at now.
func nudgeSnoozeText(until, now time.Time) string {
	if !until.After(now) {
		return ""
	}
	u, n := until.Local(), now.Local()
	if y, mo, d := u.Date(); y == n.Year() && mo == n.Month() && d == n.Day() {
		return "nudges snoozed till " + u.Format("15:04")
	}
	return "nudges snoozed till " + u.Format("Mon 15:04")
}

// snoozeNudges is Z's action: snooze runs, and the result says till when.
func snoozeNudges(snooze func(ctx context.Context) (time.Time, error), now func() time.Time) func(ctx context.Context) (ActionResult, error) {
	return func(ctx context.Context) (ActionResult, error) {
		until, err := snooze(ctx)
		if err != nil {
			return ActionResult{}, err
		}
		return ActionResult{Text: nudgeSnoozeText(until, now()) + "; `magnum nudge snooze off` ends it"}, nil
	}
}

// askSnoozeNudges is Z on the board: y/N, then the snooze
// (PRBoardOptions.SnoozeNudges).
func (m prBoardModel) askSnoozeNudges() (prBoardModel, tea.Cmd) {
	if m.opts.SnoozeNudges == nil {
		return m.fail("nudges: not available on this screen")
	}
	if why := m.refusal(nudgeSnoozeWhat); why != "" {
		return m.fail(why)
	}
	run := snoozeNudges(m.opts.SnoozeNudges, m.opts.Now)
	m.confirm = &pendingAction{question: nudgeSnoozeQuestion, what: nudgeSnoozeWhat,
		fn: func(ctx context.Context, _ DashboardActions) (ActionResult, error) { return run(ctx) }}
	return m, nil
}

// snoozeNudges is Z on the factory screen: y/N, then the snooze
// (FactoryOptions.SnoozeNudges).
func (m *factoryModel) snoozeNudges() tea.Cmd {
	if m.opts.SnoozeNudges == nil {
		return m.note("nudges: not available on this screen")
	}
	was := m.bar.asking
	cmd := m.ask(nil, nil, nudgeSnoozeQuestion, factoryAction(snoozeNudges(m.opts.SnoozeNudges, m.now)))
	if q := m.bar.asking; was == nil && q != nil {
		q.label = nudgeSnoozeWhat
	}
	return cmd
}
