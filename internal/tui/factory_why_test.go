package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/waits"
)

// The why panel (spec 6.1): three lines under home's list for the row under
// the cursor (FactoryRow.Why): whom it waits on since when with its cause,
// why magnum did not do it or what the one who acts does now, and what
// follows the move. It shows while the list keeps room beside it, in place
// of the help line, whose words it says more of.

// whyOf are the why lines of fixture row r in class c, as the factory
// builds them (waits.WhyLines at factoryNow): the first says the help
// line's words, after the "who: " of a blocker it names (you, magnum, a
// person); a blocker in a column word (agent, memory) gives way to the
// class's actor.
func whyOf(r FactoryRow, c waits.Class, cause string) []string {
	var who, what string
	if len(r.WaitsOn) > 0 {
		who, what = r.WaitsOn[0].Who, r.WaitsOn[0].What
	}
	help := r.Help
	switch a := waits.Info(c).Actor; {
	case who == WaitsOnYou || who == "magnum" || a == waits.ActorReviewers || a == waits.ActorAuthor:
		help = strings.TrimPrefix(help, who+": ")
	default:
		who = ""
	}
	return waits.WhyLines(c, waits.WhyFacts{Who: who, Cause: cmp.Or(cause, help, what), Since: r.Waited(), Began: r.BeganWhat, Move: r.Move},
		factoryNow)
}

// whyClasses are the classes of fixtureHome's rows, by id, and the causes
// the factory would say first ("" for the row's help line).
var whyClasses = map[int64]struct {
	class waits.Class
	cause string
}{
	1: {waits.ClassThreads, ""}, 2: {waits.ClassQuestions, ""}, 3: {waits.ClassReadyCard, ""},
	4: {waits.ClassTaskWorks, ""}, 5: {waits.ClassAsked, ""}, 6: {waits.ClassFactoryHeld, ""}, 7: {waits.ClassDone, ""},
}

// fixtureWhy is fixtureHome with each row's class and why lines.
func fixtureWhy() factoryFrame { return withWhy(fixtureHome(), true) }

// withWhy is f with each row's class and why lines: with home, fixtureHome's
// from whyClasses; else by the row's group.
func withWhy(f factoryFrame, home bool) factoryFrame {
	f.Rows = slices.Clone(f.Rows)
	byGroup := map[FactoryGroup]waits.Class{GroupNeedsYou: waits.ClassVerdictYou, GroupWaits: waits.ClassTaskWorks,
		GroupYours: waits.ClassMuted, GroupDone: waits.ClassDone}
	for i, r := range f.Rows {
		c := whyClasses[r.ID]
		if !home {
			c.class, c.cause = byGroup[r.Group], ""
		}
		f.Rows[i].Class, f.Rows[i].Why = string(c.class), whyOf(r, c.class, c.cause)
	}
	return f
}

// ruleIndex is the index of the footer's rule among a frame's plain lines:
// the last line that starts with the rule's glyphs.
func ruleIndex(lines []string) int {
	for i, l := range slices.Backward(lines) {
		if strings.HasPrefix(l, "──") {
			return i
		}
	}
	return -1
}

// The panel says the why lines of the row under the cursor, between the
// list and the footer's rule, in place of the help line, at 100 and 140
// columns.
func TestThePanelExplainsTheRowUnderTheCursor(t *testing.T) {
	f := fixtureWhy()
	for _, w := range []int{100, 140} {
		frame, rowLines := factoryFrameOf(f, w, 24, true, IconsUnicode, factoryNow)
		lines := strings.Split(ansi.Strip(frame), "\n")
		if len(lines) != 24 {
			t.Fatalf("%d: %d lines, want 24", w, len(lines))
		}
		rule := ruleIndex(lines)
		if rule != len(lines)-2 {
			t.Fatalf("%d: the rule is line %d of %d, want the one above the hints:\n%s", w, rule, len(lines), ansi.Strip(frame))
		}
		for i, want := range f.Rows[0].Why {
			if got := strings.TrimSpace(lines[rule-3+i]); got != truncate(want, w-1) {
				t.Errorf("%d: panel line %d %q, want %q", w, i+1, got, want)
			}
		}
		if at := rowLines[f.Rows[0].ID]; at >= rule-3 {
			t.Errorf("%d: the cursor's row is drawn at line %d, inside or under the panel", w, at)
		}
		if strings.Count(ansi.Strip(frame), "Do we need the deploy list") != 1 { // the panel says it, the help line not again
			t.Errorf("%d: the help line's words are not said once, in the panel:\n%s", w, ansi.Strip(frame))
		}
	}
	if !strings.HasPrefix(f.Rows[0].Why[0], `waits on you since 12:09: alice on #4512: "Do we need the deploy list`) ||
		f.Rows[0].Why[1] != "not automatic: "+waits.Info(waits.ClassThreads).NotAuto {
		t.Errorf("the fixture's why lines are not the class table's: %q", f.Rows[0].Why)
	}
}

// The panel follows the cursor: on another row it says that row's why, never
// the first's.
func TestThePanelFollowsTheCursor(t *testing.T) {
	f := fixtureWhy()
	for cur := range f.Rows {
		f.Cursor = cur
		frame, _ := factoryFrameOf(f, 140, 24, true, IconsUnicode, factoryNow)
		plain := ansi.Strip(frame)
		for i, r := range f.Rows {
			if r.Group == GroupDone {
				continue // the digest's done row: its own words
			}
			if got := strings.Contains(plain, truncate(" "+r.Why[0], 140)); got != (i == cur) {
				t.Errorf("cursor on %s: %s's why drawn %v:\n%s", f.Rows[cur].Key, r.Key, got, plain)
			}
		}
	}
}

// A short screen (8 to 14 lines) keeps the list: no panel, the help line as
// before, the cursor's row drawn, nothing wider than the screen; from 15
// lines the panel shows. Review Focus 4.
func TestAShortScreenDropsThePanelAndKeepsTheCursorRow(t *testing.T) {
	f := fixtureWhy()
	for _, w := range []int{100, 140} {
		for h := 8; h <= 16; h++ {
			for cur := range f.Rows {
				f.Cursor = cur
				frame, rowLines := factoryFrameOf(f, w, h, true, IconsUnicode, factoryNow)
				plain := ansi.Strip(frame)
				lines := strings.Split(plain, "\n")
				if len(lines) != h {
					t.Errorf("%dx%d cursor %d: %d lines", w, h, cur, len(lines))
				}
				for i, l := range strings.Split(frame, "\n") {
					if lw := ansi.StringWidth(l); lw > w {
						t.Errorf("%dx%d cursor %d: line %d is %d cells wide", w, h, cur, i+1, lw)
					}
				}
				if _, ok := rowLines[f.Rows[cur].ID]; !ok && f.Rows[cur].Group != GroupDone {
					t.Errorf("%dx%d cursor %d: the cursor's row is not drawn:\n%s", w, h, cur, plain)
				}
				shown := strings.Contains(plain, "not automatic:") || strings.Contains(plain, "now: ")
				if want := h >= 15; shown != want {
					t.Errorf("%dx%d cursor %d: the panel shows %v, want %v:\n%s", w, h, cur, shown, want, plain)
				}
			}
		}
	}
}

// A question's y/N stays drawn on every height, the panel shown or not, and
// the panel then still explains the row the question is of.
func TestAQuestionStaysDrawnBesideThePanel(t *testing.T) {
	for _, w := range []int{100, 140} {
		for _, ht := range []int{8, 9, 10, 11, 12, 15, 24} {
			h := testYours(t, w, ht)
			h.src.change(func(d *FactoryData) {
				for i, r := range d.Rows {
					d.Rows[i].Class, d.Rows[i].Why = string(waits.ClassFindings), whyOf(r, waits.ClassFindings, "")
				}
			})
			h.press("ctrl+r", "g")
			h.selectRow("#4602")
			h.press("f")
			view := ansi.Strip(h.view())
			if !strings.Contains(view, "y/N") {
				t.Errorf("%dx%d: the question is not drawn:\n%s", w, ht, view)
			}
			if got, want := strings.Contains(view, "not automatic: "+waits.Info(waits.ClassFindings).NotAuto[:30]), ht >= 15; got != want {
				t.Errorf("%dx%d: the panel shows %v beside the question, want %v:\n%s", w, ht, got, want, view)
			}
			for i, l := range strings.Split(h.view(), "\n") {
				if lw := ansi.StringWidth(l); lw > w {
					t.Errorf("%dx%d: line %d is %d cells wide", w, ht, i+1, lw)
				}
			}
			h.press("n")
		}
	}
}

// The panel's words come from the registries and a PR: they are cleaned
// before they are drawn, as every row's words are.
func TestThePanelsWordsAreCleaned(t *testing.T) {
	f := fixtureWhy()
	f.Rows[0].Why = []string{"waits on you since 12:09: reply\x1b[31m to alice\x07", "not automatic: \x1b]8;;https://example.com\x07x", "then: \x1b[2J"}
	frame, _ := factoryFrameOf(f, 140, 24, true, IconsUnicode, factoryNow)
	for _, bad := range []string{"\x1b[31m", "\x07", "\x1b]8", "\x1b[2J"} {
		if strings.Contains(frame, bad) {
			t.Errorf("the panel draws %q from the data", bad)
		}
	}
	if !strings.Contains(ansi.Strip(frame), "waits on you since 12:09: reply to alice") {
		t.Errorf("the cleaned why is not drawn:\n%s", ansi.Strip(frame))
	}
}

// The page keys step by the list the screen draws: the panel's lines come
// off it while it shows, and a short screen keeps them.
func TestThePageStepIsTheListBesideThePanel(t *testing.T) {
	for _, ht := range []int{12, 15, 24} {
		h := testFactory(t, 140, ht)
		before := h.m.homeList()
		h.src.change(func(d *FactoryData) { d.Rows = withWhy(factoryFrame{Rows: d.Rows}, true).Rows })
		h.press("ctrl+r")
		lines := strings.Split(ansi.Strip(h.view()), "\n")
		shown := strings.Contains(strings.Join(lines, "\n"), "not automatic:")
		after, drawn := h.m.homeList(), ruleIndex(lines)-factoryTop
		if shown {
			drawn -= factoryWhy
		}
		if after != drawn {
			t.Errorf("%d lines: the page steps by a list of %d, the screen draws %d:\n%s", ht, after, drawn, strings.Join(lines, "\n"))
		}
		if want := before - (factoryWhy - 1); shown && after != want {
			t.Errorf("%d lines: the list beside the panel is %d, want %d", ht, after, want)
		}
		if shown != (ht >= 15) {
			t.Errorf("%d lines: the panel shows %v", ht, shown)
		}
	}
}

// manyRows are rows and n copies of the first of them in WAITS ON OTHERS,
// each its own task, so that home's list is longer than the screen.
func manyRows(rows []FactoryRow, n int) []FactoryRow {
	i := slices.IndexFunc(rows, func(r FactoryRow) bool { return r.Group == GroupWaits })
	out := slices.Clone(rows)
	for k := range n {
		r := rows[i]
		r.ID, r.Key = int64(100+k), fmt.Sprintf("PR-%d", 13000+k)
		out = append(out, r)
	}
	return out
}

// The page keys move the cursor by the list the screen draws, less one:
// the panel's lines come off it while it shows (from 15 lines), and a short
// screen without the panel steps by its whole list.
func TestThePageKeysStepByTheListTheScreenDraws(t *testing.T) {
	for _, ht := range []int{12, 15, 24, 40} {
		h := testFactory(t, 140, ht)
		h.src.change(func(d *FactoryData) { d.Rows = manyRows(withWhy(factoryFrame{Rows: d.Rows}, true).Rows, 40) })
		h.press("ctrl+r", "g")
		lines := strings.Split(ansi.Strip(h.view()), "\n")
		shown := strings.Contains(strings.Join(lines, "\n"), "not automatic:")
		drawn := ruleIndex(lines) - factoryTop
		if shown {
			drawn -= factoryWhy
		}
		if shown != (ht >= 15) {
			t.Errorf("%d lines: the panel shows %v", ht, shown)
		}
		h.press("pgdown")
		if h.m.selIdx != drawn-1 {
			t.Errorf("%d lines: pgdown moved the cursor to row %d, want %d (the list draws %d lines)", ht, h.m.selIdx, drawn-1, drawn)
		}
		h.press("pgup")
		if h.m.selIdx != 0 {
			t.Errorf("%d lines: pgup moved the cursor to row %d, want 0", ht, h.m.selIdx)
		}
	}
}

// The list home reports, which the page keys step by, is the list it draws
// beside a question that wraps and the panel, at every height: the panel
// shows only while the list keeps its room beside the question's lines,
// and the question's lines come off the list.
func TestTheListHomeReportsIsTheListItDraws(t *testing.T) {
	for _, w := range []int{80, 100} {
		for ht := 10; ht <= 24; ht++ {
			h := testFactory(t, w, ht)
			h.src.change(func(d *FactoryData) { d.Rows = withWhy(factoryFrame{Rows: d.Rows}, true).Rows })
			h.press("ctrl+r", "g")
			h.selectRow("PR-12345")
			h.press("T")
			ask := len(h.m.homeFrame().ask)
			if ask == 0 {
				t.Fatalf("%dx%d: T's question does not wrap above the rule:\n%s", w, ht, h.view())
			}
			lines := strings.Split(ansi.Strip(h.view()), "\n")
			r, _ := h.m.selectedRow()
			shown := strings.Contains(strings.Join(lines, "\n"), r.Why[1][:24])
			drawn := ruleIndex(lines) - factoryTop - ask
			if shown {
				drawn -= factoryWhy
			}
			if got := h.m.homeList(); got != drawn {
				t.Errorf("%dx%d: home reports a list of %d, draws %d (the panel %v, %d question lines):\n%s", w, ht, got, drawn, shown, ask,
					strings.Join(lines, "\n"))
			}
			h.press("n")
		}
	}
}

// The panel follows the cursor through the frame cache: j from one NEEDS
// YOU row to another of the same kind (the same hints, the same marks)
// draws the second row's why, never the first's frame again.
func TestACursorMoveRedrawsThePanel(t *testing.T) {
	h := testFactory(t, 140, 24)
	h.src.change(func(d *FactoryData) {
		rows := withWhy(factoryFrame{Rows: d.Rows}, true).Rows
		twin := rows[0]
		twin.ID, twin.Key, twin.GitHub = 9, "#4513", "#4513"
		twin.Why = slices.Clone(twin.Why)
		twin.Why[0] = strings.Replace(twin.Why[0], "alice on #4512", "rev-ann on #4513", 1)
		d.Rows = slices.Insert(rows, 1, twin)
	})
	h.press("ctrl+r", "g")
	panel := func() string {
		lines := strings.Split(ansi.Strip(h.view()), "\n")
		return strings.TrimSpace(lines[ruleIndex(lines)-factoryWhy])
	}
	first := panel()
	h.press("j")
	if r, ok := h.m.selectedRow(); !ok || r.Key != "#4513" {
		t.Fatalf("j did not move to the twin row: %v", r.Key)
	}
	if second := panel(); second == first || !strings.Contains(second, "rev-ann on #4513") {
		t.Errorf("after j the panel says %q, before it %q", second, first)
	}
}

// A row in LEFT ALONE says why magnum leaves it alone, never "you:" and no
// WAITED: nothing waits on you there (spec rule 3). Under the cursor, its
// help line says why too, with no "you:", or on a screen tall enough the
// why panel in its place does, naming no one.
func TestALeftAloneRowSaysNoYouAndNoWaited(t *testing.T) {
	for _, c := range []struct {
		w, h  int
		panel bool
	}{{100, 40, true}, {140, 40, true}, {100, 12, false}, {140, 12, false}} {
		h := testYours(t, c.w, c.h)
		h.src.change(func(d *FactoryData) { // every row with its why lines, as the factory gives them
			d.Rows = withWhy(factoryFrame{Rows: d.Rows}, false).Rows
			for i, r := range d.Rows {
				if r.Key == "#4606" {
					d.Rows[i].Class, d.Rows[i].Why = string(waits.ClassBaseline), whyOf(r, waits.ClassBaseline, "")
				}
			}
		})
		h.press("ctrl+r", "g")
		h.selectRow("#4606")
		view := ansi.Strip(h.view())
		lines := strings.Split(view, "\n")
		i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "#4606") })
		if i < 0 {
			t.Fatalf("%dx%d: no row of #4606:\n%s", c.w, c.h, view)
		}
		row := strings.TrimSpace(lines[i])
		if strings.Contains(row, "you:") || strings.HasSuffix(row, "1d") || strings.HasSuffix(row, "26h") {
			t.Errorf("%dx%d: the left alone row says you: or how long it waited: %q", c.w, c.h, row)
		}
		if !strings.Contains(row, "#4606 is from before magnum") {
			t.Errorf("%dx%d: the left alone row does not say why: %q", c.w, c.h, row)
		}
		ri := ruleIndex(lines)
		says := lines[ri+1 : ri+2] // the help line, under the rule
		if c.panel {
			says = lines[ri-factoryWhy : ri] // the panel, in its place above the rule
		}
		if !strings.Contains(says[0], "#4606 is from before magnum") || c.panel != strings.HasPrefix(strings.TrimSpace(says[0]), "left alone: ") {
			t.Fatalf("%dx%d: want the %s, which says why #4606 is left alone, got %q:\n%s", c.w, c.h,
				map[bool]string{true: "why panel", false: "help line"}[c.panel], says, view)
		}
		for _, l := range says {
			if strings.Contains(l, "you:") || strings.Contains(l, "waits on you") {
				t.Errorf("%dx%d: %q says you", c.w, c.h, l)
			}
		}
	}
}

// The panel of a PR magnum does not review names the Codex flag that may
// hold it at 100 columns, where it cuts the line, and draws the line whole
// at 140.
func TestANotReviewedRowsPanelNamesTheCodexFlag(t *testing.T) {
	for _, w := range []int{100, 140} {
		h := testYours(t, w, 40)
		h.src.change(func(d *FactoryData) {
			d.Rows = withWhy(factoryFrame{Rows: d.Rows}, false).Rows
			for i, r := range d.Rows {
				if r.Key == "#4606" {
					d.Rows[i].Class = string(waits.ClassNotReviewed)
					d.Rows[i].Why = whyOf(r, waits.ClassNotReviewed, "magnum does not review #4606")
				}
			}
		})
		h.press("ctrl+r", "g")
		h.selectRow("#4606")
		view := ansi.Strip(h.view())
		lines := strings.Split(view, "\n")
		ri := ruleIndex(lines)
		panel := lines[ri-factoryWhy : ri]
		notAuto := strings.TrimSpace(panel[1])
		if !strings.HasPrefix(notAuto, "not automatic: ") || !strings.Contains(notAuto, "Codex flag") {
			t.Errorf("%d columns: the not-automatic line %q does not name the Codex flag:\n%s", w, notAuto, view)
		}
		if w == 140 && strings.HasSuffix(notAuto, "…") {
			t.Errorf("140 columns: the not-automatic line %q is cut", notAuto)
		}
	}
}

// The home frames with the why panel at 100 and 140 columns.
func TestFactoryFramesWithTheWhyPanel(t *testing.T) {
	for _, w := range []int{100, 140} {
		frame, _ := factoryFrameOf(fixtureWhy(), w, 24, true, IconsUnicode, factoryNow)
		checkFactoryFrame(t, fmt.Sprintf("why-%d.txt", w), ansi.Strip(frame), w)
	}
}
