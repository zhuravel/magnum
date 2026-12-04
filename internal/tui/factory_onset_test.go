package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The WAITED cell counts from a row's onset (FactoryRow.Began: the time of
// the fact that made its wait true) when it has one, else from its since,
// and the yellow of a long wait on you follows the same time. A row without
// an onset draws what it drew before.
func TestTheWaitedCellCountsFromTheOnset(t *testing.T) {
	f := fixtureHome()
	f.Cursor = 3 // the cursor's row is drawn in its own colors
	f.Rows[0].Since, f.Rows[0].Began = factoryAgo(factoryNow, 10*time.Minute), factoryAgo(factoryNow, 3*time.Hour)
	frame, lines := factoryFrameOf(f, 140, factoryHomeHeight, true, IconsUnicode, factoryNow)
	rows := strings.Split(ansi.Strip(frame), "\n")
	if got := strings.TrimRight(rows[lines[f.Rows[0].ID]], " "); !strings.HasSuffix(got, " 3h") {
		t.Errorf("a row with an onset 3h ago and a since 10m ago: %q, want WAITED 3h", got)
	}
	if !slices.Contains(warnRuns(t, frame), "3h") {
		t.Errorf("a wait on you 3h old by its onset is not yellow")
	}
	f.Rows[0].Began = time.Time{}
	frame, lines = factoryFrameOf(f, 140, factoryHomeHeight, true, IconsUnicode, factoryNow)
	rows = strings.Split(ansi.Strip(frame), "\n")
	if got := strings.TrimRight(rows[lines[f.Rows[0].ID]], " "); !strings.HasSuffix(got, " 10m") {
		t.Errorf("a row without an onset: %q, want WAITED from its since, 10m", got)
	}
}

// The onset's words come from records: they are cleaned as every row text
// is before they are drawn.
func TestTheOnsetsWordsAreCleaned(t *testing.T) {
	r := cleanFactoryRow(FactoryRow{BeganWhat: "rev-ann\x1b[31m approved\x07"})
	if strings.ContainsAny(r.BeganWhat, "\x1b\x07") {
		t.Errorf("the onset's words keep a control sequence: %q", r.BeganWhat)
	}
}
