package tui

import (
	"slices"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// HomeRows are the rows home draws, in its order and cleaned as its
// painter draws them: by group, each group in the data's order, without a
// done row whose line the digest draws in its place. `magnum factory status
// --json` lists them, so its rows are the screen's.
func TestHomeRowsAreTheRowsHomeDrawsInItsOrder(t *testing.T) {
	d := FactoryData{Rows: []FactoryRow{
		{ID: 1, Key: "PR-1", Title: "Done and digested", Group: GroupDone, Mark: MarkDone},
		{ID: 2, Key: "PR-2", Title: "Waits", Group: GroupWaits, Mark: MarkWorking},
		{ID: 3, Key: "PR-3", Title: "Needs\x1b[31m you", Group: GroupNeedsYou, Mark: MarkNeedsYou},
		{ID: -4, Key: "#4", Title: "Your PR", Group: GroupYours, Mark: MarkWaits},
		{ID: 5, Key: "PR-5", Title: "Done today", Group: GroupDone, Mark: MarkDone},
		{ID: 6, Key: "PR-6", Title: "Waits too", Group: GroupWaits, Mark: MarkWaits},
	}, Digest: &Digest{Done: []string{"PR-1 Done and digested · merged 21:15"}}}
	var ids []int64
	for _, r := range HomeRows(d) {
		ids = append(ids, r.ID)
	}
	if want := []int64{3, 2, 6, -4, 5}; !slices.Equal(ids, want) {
		t.Errorf("rows %v, want %v", ids, want)
	}
	if got := HomeRows(d)[0].Title; got != "Needs you" {
		t.Errorf("title %q, want it cleaned as the painter draws it", got)
	}

	p := newFactoryPainter(factoryFrame{Rows: d.Rows, Digest: d.Digest, Cursor: -1}, factoryDefaultW, newStyles(true), newGlyphs(IconsUnicode), factoryNow)
	var drawn []int64
	for _, r := range p.rows {
		drawn = append(drawn, r.ID)
	}
	if !slices.Equal(drawn, ids) {
		t.Errorf("the painter draws %v, HomeRows lists %v", drawn, ids)
	}
}

// The groups' and the marks' words are stable lowercase words, one per
// group and mark, which readers of the JSON key on.
func TestTheFactoryGroupsAndMarksHaveStableWords(t *testing.T) {
	var groups, marks []string
	for g := GroupNeedsYou; g <= GroupDone; g++ {
		groups = append(groups, g.Word())
	}
	for m := MarkNeedsYou; m <= MarkDone; m++ {
		marks = append(marks, m.Word())
	}
	if want := []string{"needs_you", "waits_on_others", "left_alone", "done_today"}; !slices.Equal(groups, want) {
		t.Errorf("groups %q, want %q", groups, want)
	}
	if want := []string{"needs_you", "working", "waits", "done"}; !slices.Equal(marks, want) {
		t.Errorf("marks %q, want %q", marks, want)
	}
}

// What the status JSON says of a row's CI and findings is what their cells
// draw, by the same code: the CI's state is the worst required check's (a
// CI of an older commit keeps them pending, and ⟳ follows), not the
// rollup, and the findings count the earlier ones still open with those
// the review posted, in the verdict's word.
func TestTheShownCIAndFindingsAreWhatTheCellsDraw(t *testing.T) {
	p := newFactoryPainter(factoryFrame{Cursor: -1}, factoryDefaultW, newStyles(true), newGlyphs(IconsUnicode), factoryNow)
	for _, tc := range []struct {
		name, want, cell string
		ci               CIInfo
	}{
		{"a push magnum has not read the checks of", "pending", "◌ ⟳",
			CIInfo{State: "passed", Total: 5, Passed: 5, Stale: true, Required: []CheckState{{Name: "Completion", State: "pending"}}}},
		{"an optional check failed, the required ones passed", "passed", "✓",
			CIInfo{State: "failed", Total: 5, Passed: 4, Failed: 1, Required: []CheckState{{Name: "Completion", State: "passed"}}}},
		{"no required checks", "failed", "✗", CIInfo{State: "failed", Total: 5, Passed: 4, Failed: 1}},
	} {
		if got := tc.ci.ShownState(); got != tc.want {
			t.Errorf("%s: shown %q, want %q", tc.name, got, tc.want)
		}
		if got := ansi.Strip(p.ciText(FactoryRow{CI: &tc.ci}, formShort).render(nil)); got != tc.cell {
			t.Errorf("%s: the short cell %q, want %q", tc.name, got, tc.cell)
		}
	}
	open := [4]int{0, 1, 0, 0}
	for _, tc := range []struct {
		name    string
		f       FindingsInfo
		counts  [4]int
		open    int
		verdict string
		cell    string
	}{
		{"a re-review found nothing new, a P1 stays open", FindingsInfo{Verdict: "blocking", Open: 1, OpenCounts: &open},
			[4]int{0, 1, 0, 0}, 0, "blocking", "✗ P1"},
		{"earlier findings open without priorities", FindingsInfo{Verdict: "blocking", Open: 3}, [4]int{}, 3, "blocking", "✗ 3 open"},
		{"new and open findings", FindingsInfo{Verdict: "non_blocking", Counts: [4]int{0, 0, 2, 0}, Open: 1, OpenCounts: &open},
			[4]int{0, 1, 2, 0}, 0, "non_blocking", "● P1"},
		{"a review that held its approval", FindingsInfo{Verdict: "clean", Held: true}, [4]int{}, 0, "held", "✔ held"},
	} {
		if got := tc.f.ShownCounts(); got != tc.counts {
			t.Errorf("%s: counts %v, want %v", tc.name, got, tc.counts)
		}
		if got := tc.f.ShownOpen(); got != tc.open {
			t.Errorf("%s: open %d, want %d", tc.name, got, tc.open)
		}
		if got := tc.f.ShownVerdict(); got != tc.verdict {
			t.Errorf("%s: verdict %q, want %q", tc.name, got, tc.verdict)
		}
		if got := ansi.Strip(p.findingsText(FactoryRow{Findings: &tc.f}, formShort).render(nil)); got != tc.cell {
			t.Errorf("%s: the short cell %q, want %q", tc.name, got, tc.cell)
		}
	}
}

// A row in LEFT ALONE waits on nothing: no WAITED cell, and no since in the
// status JSON; any other row with a time has both.
func TestALeftAloneRowShowsNoWait(t *testing.T) {
	since := factoryNow.Add(-time.Hour)
	if got := (FactoryRow{Group: GroupYours, Since: since}).ShownWaited(); !got.IsZero() {
		t.Errorf("LEFT ALONE: since %v, want none", got)
	}
	if got := (FactoryRow{Group: GroupWaits, Since: since}).ShownWaited(); !got.Equal(since) {
		t.Errorf("WAITS ON OTHERS: since %v, want %v", got, since)
	}
}
