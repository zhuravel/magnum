package tui

import (
	"slices"
	"testing"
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
