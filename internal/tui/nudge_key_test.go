package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/needyou"
)

// Z on the board asks y/N first; any other key cancels it, y snoozes the
// nudges and says till when, and the waits line says it from the next load.
func TestBoardZSnoozesTheNudgesAfterYes(t *testing.T) {
	calls, until := 0, boardNow.Add(time.Hour)
	var snoozed time.Time
	m, _, _ := newBoard(t, 200, 24, PRBoardOptions{
		Needs:        func(context.Context) needyou.List { return waitsList(boardNow, 2) },
		NudgeSnoozed: func() time.Time { return snoozed },
		SnoozeNudges: func(context.Context) (time.Time, error) {
			calls++
			snoozed = until
			return until, nil
		},
	})
	m, _ = send(t, m, m.loadCmd()())
	mustNotContain(t, frameLine(viewOf(m), 1), "snoozed")
	m, _ = send(t, m, keyMsg(nudgeSnoozeKey))
	if m.confirm == nil || calls != 0 {
		t.Fatalf("Z did not ask first (calls %d)", calls)
	}
	mustContain(t, viewOf(m), "Snooze the nudges", "y/N")
	m, _ = send(t, m, keyMsg("enter"))
	if m.confirm != nil || calls != 0 {
		t.Fatalf("enter after Z snoozed (calls %d)", calls)
	}
	m, _ = send(t, m, keyMsg(nudgeSnoozeKey))
	m, _ = boardAct(t, m, "y")
	if calls != 1 {
		t.Fatalf("y after Z snoozed %d times", calls)
	}
	text := nudgeSnoozeText(until, boardNow)
	mustContain(t, viewOf(m), text)
	m, _ = send(t, m, m.loadCmd()())
	mustContain(t, frameLine(viewOf(m), 1), "n jumps to it · "+text)
}

// Z on the factory screen asks y/N first, y snoozes the nudges; the waits
// line says till when while they are snoozed.
func TestFactoryZSnoozesTheNudgesAfterYes(t *testing.T) {
	calls := 0
	d := fixtureFactoryData()
	l := factoryWaits(factoryNow)
	d.Needs = &l
	h := testFactoryWith(t, 160, 40, FactoryOptions{SnoozeNudges: func(context.Context) (time.Time, error) {
		calls++
		return factoryNow.Add(time.Hour), nil
	}}, d)
	h.press(nudgeSnoozeKey)
	if got := h.m.bar.question(); got != nudgeSnoozeQuestion || calls != 0 {
		t.Fatalf("Z asks %q (calls %d)", got, calls)
	}
	h.press("x")
	if calls != 0 {
		t.Fatal("x after Z snoozed")
	}
	h.press(nudgeSnoozeKey, "y")
	if calls != 1 {
		t.Fatalf("y after Z snoozed %d times", calls)
	}
	text := nudgeSnoozeText(factoryNow.Add(time.Hour), factoryNow)
	mustContain(t, h.view(), text)

	d.NudgeSnoozed = factoryNow.Add(time.Hour)
	s := testFactoryWith(t, 160, 40, FactoryOptions{}, d)
	mustContain(t, strings.Split(s.view(), "\n")[1], "a jumps to it · "+text)
}

// The snooze follows the hint on the waits line and goes after it when the
// line does not fit; nothing waiting ends the dim line with it; a snooze
// that ended says nothing.
func TestWaitsLineSaysTheNudgesSnoozeAfterTheHint(t *testing.T) {
	st, g := newStyles(true), newGlyphs(IconsUnicode)
	l := waitsList(boardNow, 2)
	snooze := nudgeSnoozeText(boardNow.Add(30*time.Minute), boardNow)
	full := ansi.Strip(waitsLineWith(st, g, l, boardNow, 0, "n jumps to it", snooze))
	if !strings.HasSuffix(full, "· n jumps to it · "+snooze) {
		t.Fatalf("full line %q", full)
	}
	narrow := ansi.Strip(waitsLineWith(st, g, l, boardNow, ansi.StringWidth(full)-5, "n jumps to it", snooze))
	if !strings.HasSuffix(narrow, "(fix) · "+snooze) {
		t.Errorf("a narrower line %q, want the hint gone and the snooze kept", narrow)
	}
	none := ansi.Strip(waitsLineWith(st, g, needyou.List{Factory: true, Review: true}, boardNow, 200, "", snooze))
	if strings.TrimSpace(none) != "nothing waits on you · "+snooze {
		t.Errorf("nothing waits: %q", none)
	}
	if got := nudgeSnoozeText(boardNow.Add(-time.Minute), boardNow); got != "" {
		t.Errorf("an ended snooze says %q", got)
	}
	if got := nudgeSnoozeText(boardNow.Add(30*time.Hour), boardNow); !strings.HasPrefix(got, "nudges snoozed till ") ||
		len(strings.Fields(got)) != 5 {
		t.Errorf("a snooze to another day: %q, want its weekday", got)
	}
}
