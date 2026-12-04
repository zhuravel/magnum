package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// fixtureYours is home with your own PRs from magnum's registry beside the
// tasks (factory.ScreenData's words and order): one PR needs you, one is
// approved with nothing open, one magnum's fixer works on, one waits for
// CI and one magnum leaves alone (a baseline), drawn dim and last however
// old its wait.
func fixtureYours() factoryFrame {
	now := factoryNow
	return factoryFrame{
		Repos: []string{"example/talkable"},
		Rows: []FactoryRow{
			{
				ID: 2, Key: "PR-12345", Title: "Credit expiry reminder email",
				Group: GroupNeedsYou, Mark: MarkNeedsYou,
				WaitsOn: []WaitsOn{{Who: WaitsOnYou, What: "3 questions before coding", Short: "3 questions", OnYou: true}},
				Move:    "answer 3 questions", MoveShort: "answer them",
				Since: factoryAgo(now, 41*time.Minute),
				Help:  `3 questions before coding · first: "When does the reminder go out?"`,
			},
			{
				ID: -72, Key: "#4602", GitHub: "#4602", Jira: "PR-12400", Title: "Coupon rounding",
				Group: GroupNeedsYou, Mark: MarkNeedsYou,
				WaitsOn: []WaitsOn{{Who: WaitsOnYou, What: "1 item needs you: 1 thread of a person", Short: "1 item needs you", OnYou: true}},
				Move:    "b opens the threads", MoveShort: "b threads",
				Since: factoryAgo(now, 25*time.Minute),
				Help:  "you: 1 item needs you: 1 thread of a person",
				PR:    &FactoryPR{Ref: "example/talkable#4602"},
			},
			{
				ID: -73, Key: "#4603", GitHub: "#4603", Title: "Referral export column order",
				Group: GroupNeedsYou, Mark: MarkNeedsYou,
				WaitsOn: []WaitsOn{{Who: WaitsOnYou, What: "nothing open at a1b2c3d · approved, merge is yours",
					Short: "nothing open at a1b2c3d", OnYou: true}},
				Move: "merge #4603 on GitHub", MoveShort: "merge it",
				Since: factoryAgo(now, 5*time.Minute),
				Help:  "you: nothing open at a1b2c3d · approved, merge is yours",
				PR:    &FactoryPR{Ref: "example/talkable#4603"},
			},
			{
				ID: 4, Key: "PR-12371", Title: "Coupon CSV export times out",
				Group: GroupWaits, Mark: MarkWorking,
				WaitsOn: []WaitsOn{{Who: "agent", What: "finding the cause, 2 of 3 done", Short: "finding the cause"}},
				Since:   factoryAgo(now, 9*time.Minute),
				Help:    "finding the cause: 3 agents read the history and reproduce it",
			},
			{
				ID: -82, Key: "#4612", GitHub: "#4612", Title: "Weekly gem upgrades",
				Group: GroupWaits, Mark: MarkWorking,
				WaitsOn: []WaitsOn{{Who: "agent", What: "magnum fixes #4612 (cycle 1 of 5)", Short: "magnum fixes #4612"}},
				Since:   factoryAgo(now, 3*time.Hour),
				Help:    "agent: magnum fixes #4612 (cycle 1 of 5)",
				PR:      &FactoryPR{Ref: "example/talkable#4612", Fixing: true},
			},
			{
				ID: -81, Key: "#4611", GitHub: "#4611", Jira: "PR-12410", Title: "Cart totals in the widget",
				Group: GroupWaits, Mark: MarkWaits,
				WaitsOn: []WaitsOn{{Who: "CI", What: "CI at a1b2c3d"}},
				Since:   factoryAgo(now, 10*time.Minute),
				Help:    "CI: CI at a1b2c3d",
				PR:      &FactoryPR{Ref: "example/talkable#4611"},
			},
			{
				ID: -76, Key: "#4606", GitHub: "#4606", Title: "Old sync job cleanup",
				Group: GroupYours, Mark: MarkWaits,
				WaitsOn: []WaitsOn{{What: "#4606 is from before magnum: it was open before magnum first synced the repository",
					Short: "#4606 is from before magnum"}},
				Since: factoryAgo(now, 26*time.Hour),
				Help:  "#4606 is from before magnum: it was open before magnum first synced the repository",
				PR:    &FactoryPR{Ref: "example/talkable#4606", Off: "#4606 is from before magnum: it was open before magnum first synced the repository"},
			},
			{
				ID: 6, Key: "PR-12302", GitHub: "#4519", Title: "Remove old sync job",
				Group: GroupDone, Mark: MarkDone,
				WaitsOn: []WaitsOn{{Who: "nothing", What: "merged 13:20"}},
				Help:    "nothing: merged 13:20",
			},
		},
		Decisions: 3,
		Hints:     []hint{{"enter", "answer"}, {"a", "oldest ask"}, {"n", "new task"}, {"?", "more"}},
	}
}

// yoursData is fixtureYours as the screen's source serves it, each PR row
// with its page for b.
func yoursData() FactoryData {
	f := fixtureYours()
	cards := map[int64]FactoryCards{}
	for _, r := range f.Rows {
		c := TaskCard{Key: r.Key, Title: r.Title}
		if r.PR != nil {
			c.PR, c.PRURL = r.GitHub, "https://github.com/example/talkable/pull/"+strings.TrimPrefix(r.GitHub, "#")
		}
		cards[r.ID] = FactoryCards{Task: c}
	}
	q := fixtureQuestionCard()
	q.Current, q.Cursor, q.Revision = 0, -1, 3
	cards[2] = FactoryCards{Task: TaskCard{Key: "PR-12345", Title: q.Title}, Question: &q}
	return FactoryData{Repos: f.Repos, Rows: f.Rows, Decisions: f.Decisions, Cards: cards}
}

// testYours is the screen at w x h over yoursData.
func testYours(t *testing.T, w, h int) *factoryHarness {
	t.Helper()
	hs := testFactory(t, w, h)
	hs.src.change(func(d *FactoryData) { *d = yoursData() })
	hs.press("ctrl+r")
	return hs
}

// Your PRs sit with the tasks in the group their wait says, and the ones
// magnum leaves alone in LEFT ALONE, between the rows that wait on others
// and those done today, at the spec's three widths: a baseline PR is dim
// with its reason, and nothing is cut past the screen.
func TestFactoryFramesWithYourPRs(t *testing.T) {
	for _, w := range []int{100, 140, 200} {
		frame, _ := factoryFrameOf(fixtureYours(), w, 22, true, IconsUnicode, factoryNow)
		checkFactoryFrame(t, fmt.Sprintf("yours-%d.txt", w), ansi.Strip(frame), w)
	}
}

// The chip counts the tasks and the PRs that need you apart ("1 task and
// 2 PRs need you"), the rows that wait on others with those an agent or
// magnum's fixer works on ("3 wait on others, 2 at work"), and your PRs
// magnum leaves alone apart ("1 left alone"), never as at work: a baseline
// asks nothing and nothing works on it. With no task to decide it says "2
// PRs need you". Before, "2 of your PRs at work" counted every PR row that
// was not left alone, whether anything worked on it or not.
func TestTheChipCountsHonestly(t *testing.T) {
	frame, _ := factoryFrameOf(fixtureYours(), 140, 22, true, IconsUnicode, factoryNow)
	chip := strings.Split(ansi.Strip(frame), "\n")[1]
	mustContain(t, chip, "1 task and 2 PRs need you, 3 decisions", "3 wait on others, 2 at work", "1 left alone", "1 done today")
	mustNotContain(t, chip, "of your PRs")

	f := fixtureYours()
	f.Rows = f.Rows[1:] // the task with questions answered
	f.Decisions = 0
	frame, _ = factoryFrameOf(f, 140, 22, true, IconsUnicode, factoryNow)
	chip = strings.Split(ansi.Strip(frame), "\n")[1]
	mustContain(t, chip, "● 2 PRs need you ·")
	mustNotContain(t, chip, "task")

	f.Rows = slices.DeleteFunc(f.Rows, func(r FactoryRow) bool { return r.Mark == MarkWorking || r.Group == GroupYours })
	frame, _ = factoryFrameOf(f, 140, 22, true, IconsUnicode, factoryNow)
	chip = strings.Split(ansi.Strip(frame), "\n")[1]
	mustContain(t, chip, "1 waits on others")
	mustNotContain(t, chip, "at work", "left alone")
}

// A row of your PR that magnum leaves alone is drawn dim, its "you:" too:
// it asks nothing.
func TestAnOffPRRowIsDim(t *testing.T) {
	st := newStyles(true)
	p := newFactoryPainter(fixtureYours(), 140, st, newGlyphs(IconsUnicode), factoryNow)
	for _, r := range p.rows {
		if r.Key != "#4606" {
			continue
		}
		for _, sg := range p.waitsCell(r, factoryLayout{waits: formMid}) {
			if sg.st.Render("x") != st.Dim.Render("x") {
				t.Errorf("the off row's %q is not dim", sg.text)
			}
		}
		return
	}
	t.Fatal("no row #4606")
}

// The cursor keys each PR row by its own id (magnum's, negated): j and k
// move over PR rows and tasks alike, and a new frame keeps the cursor on
// the same PR row though every PR row's id is below zero.
func TestPRRowsKeepTheirOwnCursor(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	var seen []string
	for range 7 {
		r, ok := h.m.selectedRow()
		if !ok {
			t.Fatalf("no row under the cursor:\n%s", h.view())
		}
		seen = append(seen, r.Key)
		h.press("j")
	}
	want := []string{"PR-12345", "#4602", "#4603", "PR-12371", "#4612", "#4611", "#4606"}
	if strings.Join(seen, " ") != strings.Join(want, " ") {
		t.Fatalf("j walks %q, want %q", seen, want)
	}
	h.press("g", "j", "j", "j", "j", "j") // #4611
	h.src.change(func(d *FactoryData) {
		d.Rows = append(d.Rows[:4:4], append([]FactoryRow{{ID: -90, Key: "#4620", GitHub: "#4620", Title: "New one",
			Group: GroupWaits, Mark: MarkWaits, Since: factoryAgo(factoryNow, 4*time.Hour), PR: &FactoryPR{Ref: "example/talkable#4620"}}},
			d.Rows[4:]...)...)
	})
	h.press("ctrl+r")
	if r, _ := h.m.selectedRow(); r.Key != "#4611" {
		t.Errorf("after a new frame the cursor is on %q, want #4611", r.Key)
	}
	h.press("k")
	if r, _ := h.m.selectedRow(); r.Key != "#4612" {
		t.Errorf("k from #4611 lands on %q, want #4612", r.Key)
	}
}

// a walks everything in NEEDS YOU that has a card, oldest first: the task
// cards' decisions and the PRs that need you, yours and a published
// task's, each on its card. On a PR's card a goes on to the next, and so
// does an f, F or K that went through; once nothing is left the footer says
// so. Before, a walked the decision cards only and the footer counted the
// PRs left ("2 of your PRs need you: f, F or b on their rows").
func TestTheWalkVisitsThePRsThatNeedYou(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("a")
	if h.m.view != fvQuestion || h.m.task != 2 {
		t.Fatalf("a opened view %v of task %d, want the questions of PR-12345 (41m)", h.m.view, h.m.task)
	}
	h.src.change(func(d *FactoryData) { // its answers went through: the task moved on
		d.Rows = d.Rows[1:]
		delete(d.Cards, 2)
	})
	h.press("ctrl+r")
	if h.m.view != fvHome {
		h.press("esc")
	}
	h.press("a")
	if h.m.view != fvTask || h.m.task != -72 {
		t.Fatalf("a with PRs that need you opened view %v of %d, want #4602's card (25m)", h.m.view, h.m.task)
	}
	mustContain(t, h.view(), "a next")
	h.press("f", "y")
	if h.m.view != fvTask || h.m.task != -73 {
		t.Fatalf("the fix of #4602 left the walk on view %v of %d, want #4603's card (5m)", h.m.view, h.m.task)
	}
	h.press("a")
	if h.m.view != fvHome {
		t.Fatalf("a on the last card of the walk opened view %v of %d", h.m.view, h.m.task)
	}
	mustContain(t, h.view(), "Nothing else waits on you.")
	mustNotContain(t, h.view(), "of your PRs need you")

	p := testPublished(t, 140, 40)
	p.press("a") // PR-12320's PR has waited 35m, PR-12324's 12m on your merge: the oldest first
	if p.m.view != fvTask || p.m.task != 1 {
		t.Fatalf("a over published tasks opened view %v of %d, want PR-12320's card", p.m.view, p.m.task)
	}
	p.press("a")
	if p.m.view != fvTask || p.m.task != 2 {
		t.Errorf("a on PR-12320's card opened view %v of %d, want PR-12324's", p.m.view, p.m.task)
	}
}

// enter on your PR's row opens its card; on home o steps into magnum's
// pane of it, t opens the Jira issue its title names (none here: it says
// so), b opens the PR's page.
func TestThePRRowsKeysOnHome(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g", "j") // #4602
	h.press("enter")
	if h.m.view != fvTask || h.m.task != -72 {
		t.Fatalf("enter on a PR row opened view %v of %d, want its card", h.m.view, h.m.task)
	}
	h.press("esc", "o")
	if len(h.act.opens) != 0 || len(h.act.openPRs) != 1 || h.act.openPRs[0] != "example/talkable#4602" {
		t.Errorf("o on a PR row: factory panes %v, magnum's %q; want magnum's pane of #4602", h.act.opens, h.act.openPRs)
	}
	h.press("t")
	mustContain(t, h.view(), "#4602 has no Jira issue: its title names no key of the trackers")
	h.press("b")
	if got := h.act.opened(); len(got) != 1 || got[0] != "https://github.com/example/talkable/pull/4602" {
		t.Errorf("b on #4602 opened %q", got)
	}
}

// The help glosses LEFT ALONE (what puts a PR there, and that nothing waits
// on you), WAITED (from the event that began the wait) and the why panel,
// each whole on a 140-column screen.
func TestTheHelpGlossesYourPRs(t *testing.T) {
	h := testFactory(t, 140, 50)
	help := ansi.Strip(strings.Join(h.m.helpContent(140), "\n"))
	mustContain(t, help,
		"LEFT ALONE  muted, a draft, a fork's head, open before magnum watched, not watched, not reviewed: no one named, no WAITED",
		"WAITED  how long it waited, since what began it (a review, CI's pass, an approval, a push after the approval), else its last change",
		"waits on you since 12:09  the why panel of the row under the cursor: who, since when, why (a short screen keeps the help line)",
		"not automatic:, now:  in the panel: why magnum did not do it, or what the one who acts does now; after: what follows the move")
}

// withFixOff adds to the screen's data your PR #4607, switched out of
// autofix, in LEFT ALONE.
func withFixOff(h *factoryHarness) {
	h.src.change(func(d *FactoryData) {
		off := "fix is off for #4607 (F turns it on)"
		d.Rows = append(d.Rows, FactoryRow{ID: -77, Key: "#4607", GitHub: "#4607", Title: "Widget copy", Group: GroupYours,
			Mark: MarkWaits, WaitsOn: []WaitsOn{{What: off}}, Since: factoryAgo(factoryNow, 30*time.Hour),
			PR: &FactoryPR{Ref: "example/talkable#4607", FixOff: true, Off: off}})
	})
	h.press("ctrl+r")
}

// f on your PR's row asks y/N, and only y has magnum's fixer take what is
// open (the board's own fix request); any other key cancels.
func TestFOnAnOwnPRRowAsksAndQueuesMagnumsFix(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	h.selectRow("#4602")
	h.press("f")
	mustContain(t, h.view(), "Fix #4602: magnum's fixer takes what is open now? y/N")
	h.press("n")
	if h.act.calls() != 0 {
		t.Fatal("n ran the fix")
	}
	h.press("f", "y")
	if len(h.act.fixes) != 1 || h.act.fixes[0] != "example/talkable#4602" {
		t.Errorf("Fix calls %q, want example/talkable#4602", h.act.fixes)
	}
	if h.act.calls() != 1 {
		t.Errorf("%d calls, want the fix alone", h.act.calls())
	}
}

// F switches fix off for your PR, behind y/N, and on again for one you
// switched off.
func TestShiftFOnAnOwnPRRowSwitchesFixOff(t *testing.T) {
	h := testYours(t, 140, 40)
	withFixOff(h)
	h.press("g")
	h.selectRow("#4611")
	h.press("F")
	mustContain(t, h.view(), "Switch fix off for #4611: autofix leaves it to you? y/N")
	h.press("y")
	h.selectRow("#4607")
	h.press("F")
	mustContain(t, h.view(), "Switch fix on again for #4607? y/N")
	h.press("y")
	want := []factoryFixOff{{"example/talkable#4611", true}, {"example/talkable#4607", false}}
	if len(h.act.fixOffs) != 2 || h.act.fixOffs[0] != want[0] || h.act.fixOffs[1] != want[1] {
		t.Errorf("FixOff calls %+v, want %+v", h.act.fixOffs, want)
	}
}

// F on a PR magnum leaves alone for another reason than fix off (a
// baseline) says why and runs nothing: fix on would not change it.
func TestShiftFOnABaselinePRRowSaysWhyAndRunsNothing(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	h.selectRow("#4606")
	h.press("F")
	v := h.view()
	mustContain(t, v, "#4606 is from before magnum: it was open before magnum first synced the repository")
	mustNotContain(t, v, "y/N")
	if h.act.calls() != 0 {
		t.Error("F on a baseline PR ran something")
	}
}

// K, not x, stops magnum's loop: x on your PR's row, whose loop runs,
// asks nothing and says K does, as on a task's row (x drops a task, on its
// card). Before, x stopped the loop there, while x on the task card
// dropped the task.
func TestXNoLongerStopsMagnumsLoop(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	h.selectRow("#4612")
	h.press("x")
	v := h.view()
	mustContain(t, v, "K stops magnum's loop on a row with a PR; x drops a task, on its card")
	mustNotContain(t, v, "y/N")
	h.press("enter", "x")
	mustContain(t, h.view(), "x drops a task: #4612 is your PR (K stops magnum's loop)")
	if h.act.calls() != 0 {
		t.Errorf("x ran %d actions", h.act.calls())
	}
}

// f, F and K on a task's row without a PR in magnum's registry start
// nothing and say so, with home's P beside them; x is no key of home's
// task rows (it drops a task on its card) and says K stops magnum's loop.
func TestFOnATaskRowStartsNothing(t *testing.T) {
	h := testYours(t, 140, 40)
	h.press("g")
	h.selectRow("PR-12371")
	for _, k := range []string{"f", "F", "K"} {
		h.press(k)
		v := h.view()
		mustContain(t, v, "f, F, K and P act on a PR in magnum's registry: PR-12371 has none there")
		mustNotContain(t, v, "y/N")
	}
	h.press("x")
	v := h.view()
	mustContain(t, v, "K stops magnum's loop on a row with a PR; x drops a task, on its card")
	mustNotContain(t, v, "y/N")
	if h.act.calls() != 0 || h.m.view != fvHome {
		t.Errorf("f, F, K or x on a task's row did something: %d calls, view %v", h.act.calls(), h.m.view)
	}
}

// A click never starts an action on your PR's row: a double click is
// enter (its card), the card's menu's fix asks the same y/N as f, and a
// click with the question up answers no.
func TestAClickStartsNothingWithoutY(t *testing.T) {
	h := testYours(t, 140, 40)
	_, lines := renderFactory(h.m.homeFrame(), 140, 40, h.m.st, h.m.g, factoryNow)
	y := lines[-72]
	h.feed(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft}, tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft})
	if r, _ := h.m.selectedRow(); r.Key != "#4602" {
		t.Fatalf("the click selected %q, want #4602", r.Key)
	}
	if h.m.view != fvTask || h.m.task != -72 {
		t.Fatalf("a double click on #4602 opened view %v of %d, want its card", h.m.view, h.m.task)
	}
	h.feed(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseRight})
	i := slices.IndexFunc(h.m.menuItems(), func(it menuItem) bool { return it.key == "f" })
	if !h.m.menu.open || i < 0 {
		t.Fatalf("no menu with f on your PR's card: %+v", h.m.menuItems())
	}
	for range i {
		h.press("j")
	}
	h.press("enter")
	mustContain(t, h.view(), "Fix #4602: magnum's fixer takes what is open now? y/N")
	h.feed(tea.MouseClickMsg{X: 5, Y: 5, Button: tea.MouseLeft})
	mustNotContain(t, h.view(), "y/N")
	if h.act.calls() != 0 {
		t.Errorf("a click ran %d actions", h.act.calls())
	}
}

// Without actions (act == nil) f says the screen runs none.
func TestFWithoutActionsSaysTheScreenRunsNone(t *testing.T) {
	h := testYours(t, 140, 40)
	h.m.act = nil
	h.press("g")
	h.selectRow("#4602")
	h.press("f")
	mustContain(t, h.view(), noActions)
}
