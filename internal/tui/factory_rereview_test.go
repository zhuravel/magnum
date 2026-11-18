package tui

import (
	"slices"
	"strings"
	"testing"
)

// rereviewData is publishedData with PR-12321's fix loop waiting on magnum's
// re-review of its push, numbered as the live row was (#12230, its push
// ea5e85c), in factory.ScreenData's words: with magnum's round of it
// running (runs), else waiting to start.
func rereviewData(runs bool) FactoryData {
	d := publishedData()
	for i, r := range d.Rows {
		if r.Key != "PR-12321" {
			continue
		}
		w := WaitsOn{Who: "magnum", What: "magnum re-reviews #12230 at ea5e85c (fix cycle 1 of 5)", Short: "magnum re-reviews #12230 at ea5e85c"}
		mark := MarkWorking
		if !runs {
			w = WaitsOn{Who: "magnum", What: "magnum re-reviews #12230 at ea5e85c next: its round waits to start (fix cycle 1 of 5)",
				Short: "magnum re-reviews #12230 at ea5e85c next"}
			mark = MarkWaits
		}
		d.Rows[i].GitHub, d.Rows[i].WaitsOn, d.Rows[i].Mark, d.Rows[i].Help = "#12230", []WaitsOn{w}, mark, "magnum: "+w.What
		d.Rows[i].PR = &FactoryPR{Ref: "example/talkable#12230", Fixing: true, Rereview: true, ReviewRuns: runs}
	}
	return d
}

// testRereview is the screen at w x h over rereviewData(runs), PR-12321's
// row under the cursor.
func testRereview(t *testing.T, w, h int, runs bool) *factoryHarness {
	t.Helper()
	hs := testFactory(t, w, h)
	hs.src.change(func(d *FactoryData) { *d = rereviewData(runs) })
	hs.press("ctrl+r", "g")
	hs.selectRow("PR-12321")
	return hs
}

// rowLine is the line of view that draws the row keyed key.
func rowLine(t *testing.T, view, key string) string {
	t.Helper()
	for line := range strings.SplitSeq(view, "\n") {
		if strings.Contains(line, key) {
			return line
		}
	}
	t.Fatalf("no line of %s in:\n%s", key, view)
	return ""
}

// A row whose fix loop waits on magnum's re-review shows the short form whole
// in the narrow column the live row had (100 and 140 columns, where a loop
// at work shows "agent: magnum fixes #4531" and no more): "re-reviews" and
// the pushed head. Its footer names what o opens, the pane of magnum's
// review, and o asks nothing (a PR the factory fixes is never restored) and
// runs magnum's open of the PR, whose rule opens the review's pane, never
// the fixer's. Before, the row read "agent: magnum fixes #12230", and the
// footer offered "o pane magnum fixes #12230".
func TestOOnAReReviewRowOpensMagnumsReview(t *testing.T) {
	for _, w := range []int{100, 140} {
		h := testRereview(t, w, 40, true)
		v := h.view()
		mustContain(t, rowLine(t, v, "PR-12321"), "magnum: magnum re-reviews #12230 at ea5e85c")
		mustContain(t, v, "o pane of magnum's review")
		mustNotContain(t, v, "o pane magnum", "o magnum's pane")
		h.press("o")
		mustNotContain(t, h.view(), "y/N")
		if len(h.act.opens) != 0 || !slices.Equal(h.act.openPRs, []string{"example/talkable#12230"}) {
			t.Errorf("%d columns: o opened the factory's panes %v, magnum's %q; want magnum's open of #12230", w, h.act.opens, h.act.openPRs)
		}
	}
}

// While the re-review waits to start, no pane of it may be live, so the
// footer offers no o (and the menu dims its pane), but o still runs
// magnum's open, which says why no pane opens: the fixer rests while magnum
// re-reviews.
func TestAReReviewThatWaitsOffersNoPane(t *testing.T) {
	h := testRereview(t, 140, 40, false)
	v := h.view()
	mustContain(t, rowLine(t, v, "PR-12321"), "magnum: magnum re-reviews #12230 at ea5e85c next")
	mustNotContain(t, v, "o pane", "o magnum's pane")
	if r, _ := h.m.selectedRow(); h.m.paneHint(r) != "" {
		t.Errorf("the pane o names: %q, want none while the review waits", h.m.paneHint(r))
	}
	h.press("o")
	if len(h.act.opens) != 0 || !slices.Equal(h.act.openPRs, []string{"example/talkable#12230"}) {
		t.Errorf("o opened the factory's panes %v, magnum's %q; want magnum's open of #12230", h.act.opens, h.act.openPRs)
	}
}
