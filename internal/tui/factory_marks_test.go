package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The screen's own actions show on their rows wherever the cursor is, and
// on the task card's WAITING FOR line: an action in flight with its timer,
// a plan that waits for your y, and for 10 minutes after it a plan dropped,
// an action refused (red, the log says why) or left queued at magnum; one
// mark a row, the most pressing first. The chips count the plans that wait
// for your y. Before, home's rows drew none of the screen's own actions: a
// plan that answered while the cursor was elsewhere was held out of sight,
// dropped after 10 minutes, and the row kept "outdated" with nothing saying
// why.

// rowLineOf is home's line of the row keyed key.
func (h *factoryHarness) rowLineOf(key string) string {
	h.t.Helper()
	return lineOf(h.t, h.view(), " "+key+" ")
}

// planHeldOn plans the staging deploy to void of the row keyed key, which
// answers on the help: the plan is held, and home is back with the cursor
// on the first row.
func (h *factoryHarness) planHeldOn(key string) {
	h.t.Helper()
	h.press("g")
	h.selectRow(key)
	h.press("E", "1")
	next, plan := h.m.Update(keyMsg("enter"))
	h.m = next.(factoryModel)
	h.press("?")
	h.run(plan)
	h.press("esc", "g")
	if len(h.m.bar.held) == 0 {
		h.t.Fatalf("the plan of %s is not held:\n%s", key, h.view())
	}
}

const readyE = "deploy plan ready · E then y"

// A held plan marks its row on home wherever the cursor is, not the row
// under the cursor, and the row's task card says it first on WAITING FOR.
func TestAHeldPlanMarksItsRowWhereverTheCursorIs(t *testing.T) {
	h := testStaged(t, 160, 40)
	h.planHeldOn("PR-12320")
	h.press("j")
	r, _ := h.m.selectedRow()
	if r.Key == "PR-12320" {
		t.Fatal("the cursor is still on PR-12320's row")
	}
	mustContain(t, h.rowLineOf("PR-12320"), readyE+" · you:")
	mustNotContain(t, h.rowLineOf(r.Key), "plan ready")
	h.open("PR-12320")
	if h.m.view != fvTask {
		t.Fatalf("view %v, want PR-12320's task card", h.m.view)
	}
	mustContain(t, lineOf(t, h.view(), "WAITING FOR"), "WAITING FOR  "+readyE)
}

// The chips count the plans that wait for your y, held or up: two held,
// one held and one up, one after the y, none after an n; short below 140
// columns.
func TestTheChipsCountHeldPlans(t *testing.T) {
	h := testPlanned(t, 140, 40)
	chips := func() string { return strings.Split(h.view(), "\n")[1] }
	mustNotContain(t, chips(), "for your y")
	h.planHeldOn("PR-12345")
	plan := h.startHeld("P")
	h.press("?")
	h.run(plan)
	h.press("esc")
	mustContain(t, chips(), "● 3 tasks need you, 5 decisions · 2 plans wait for your y · 3 wait on others")
	h.press("g")
	h.selectRow("PR-12345")
	h.press("P")
	if h.m.bar.question() == "" {
		t.Fatalf("P on its row asks nothing:\n%s", h.view())
	}
	mustContain(t, chips(), "2 plans wait for your y")
	h.press("y")
	mustContain(t, chips(), "1 plan waits for your y")
	h.press("E", "n")
	mustNotContain(t, chips(), "for your y")

	n := testPlanned(t, 100, 40)
	n.planHeldOn("PR-12345")
	mustContain(t, strings.Split(n.view(), "\n")[1], "· 1 plan: y ·")
}

// The action in flight marks its row with its timer, wherever the cursor
// is: a plan's own run says what it plans, the y's what it sends; the mark
// goes when the action ends (a plan held then marks the row as ready).
func TestTheActionInFlightMarksItsRow(t *testing.T) {
	h := testStaged(t, 160, 40)
	h.press("g")
	h.selectRow("PR-12320")
	h.press("E", "1")
	next, plan := h.m.Update(keyMsg("enter"))
	h.m = next.(factoryModel)
	mustContain(t, h.rowLineOf("PR-12320"), "planning deploy 0:00 · you:")
	h.clock.add(14 * time.Second)
	h.press("j")
	mustContain(t, h.rowLineOf("PR-12320"), "planning deploy 0:14 · you:")
	h.run(plan)
	line := h.rowLineOf("PR-12320")
	mustContain(t, line, readyE)
	mustNotContain(t, line, "planning")

	h.press("k", "E")
	next, deploy := h.m.Update(keyMsg("y"))
	h.m = next.(factoryModel)
	h.clock.add(3 * time.Second)
	mustContain(t, h.rowLineOf("PR-12320"), "sending deploy 0:03 · you:")
	h.run(deploy)
	mustNotContain(t, h.rowLineOf("PR-12320"), "sending", "plan")

	s := testStaged(t, 100, 40)
	s.press("g")
	s.selectRow("PR-12320")
	s.press("E", "1")
	next, _ = s.m.Update(keyMsg("enter"))
	s.m = next.(factoryModel)
	s.clock.add(7 * time.Second)
	mustContain(t, s.rowLineOf("PR-12320"), "planning 0:07")
}

// A plan dropped leaves its row a line saying so, with when and that
// nothing ran, for 10 minutes; then the line goes.
func TestADroppedPlanLeavesItsRowALineForTenMinutes(t *testing.T) {
	h := testPlanned(t, 200, 40)
	h.planOnRow()
	dropped := "deploy plan dropped " + h.clock.at.Format("15:04") + ", nothing deployed · you:"
	h.press("n", "j")
	mustContain(t, h.rowLineOf("PR-12345"), dropped)
	h.clock.add(rowNoteFor - time.Second)
	h.feed(factoryTickMsg{})
	mustContain(t, h.rowLineOf("PR-12345"), dropped)
	h.clock.add(time.Second)
	h.feed(factoryTickMsg{})
	mustNotContain(t, h.rowLineOf("PR-12345"), "dropped")

	o := testPlanned(t, 200, 40)
	o.planHeldOn("PR-12345")
	o.clock.add(heldPlanFor)
	o.press("j")
	mustContain(t, o.rowLineOf("PR-12345"), "deploy plan dropped "+o.clock.at.Format("15:04")+", nothing deployed")
}

// An action on a row that fails leaves the row a red line, the action and
// when it failed, with ! for why, for 10 minutes: E's plan the daemon
// refused (its request answered failed) says its plan refused and that
// nothing deployed, f's fix that failed with no request of the daemon's
// answered says failed.
func TestAFailedRowActionLeavesItsRowARedLine(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.act.stagingPlanErr = errors.New("example/talkable#4530 is merged: nothing to deploy")
	h.act.stagingRefused = true
	h.press("g")
	h.selectRow("PR-12320")
	h.press("E", "1", "enter", "j")
	refused := "deploy plan refused " + h.clock.at.Format("15:04") + ", nothing deployed (! says why)"
	styled := lineWith(t, h.m.View().Content, " PR-12320 ")
	if !strings.Contains(styled, h.m.st.Err.Render(refused)) {
		t.Errorf("PR-12320's row has no red %q:\n%q", refused, styled)
	}
	h.clock.add(time.Minute)
	h.press("k", "f", "y", "j")
	failed := "fix failed " + h.clock.at.Format("15:04") + " (! says why)"
	h.act.fixErr = errors.New("example/talkable#4530: magnum has not reviewed its head")
	h.press("k", "f", "y", "j")
	styled = lineWith(t, h.m.View().Content, " PR-12320 ")
	if !strings.Contains(styled, h.m.st.Err.Render(failed)) {
		t.Errorf("PR-12320's row has no red %q:\n%q", failed, ansi.Strip(styled))
	}
	h.clock.add(rowNoteFor)
	h.feed(factoryTickMsg{})
	mustNotContain(t, h.rowLineOf("PR-12320"), "failed")
}

// A plan the daemon did not answer within the wait, an error of the
// screen's and not the daemon's answer, failed: the row never says the
// daemon refused it, and names the plan, never a deploy that was not
// asked, and that nothing deployed; short at 100 columns. Before, E's plan
// read "deploy failed 14:09 (! says why)", as a deploy that failed would.
func TestAFailureNoDaemonAnsweredIsNoRefusal(t *testing.T) {
	for _, c := range []struct {
		w    int
		want string
	}{{200, "deploy plan failed %s, nothing deployed (! says why)"}, {100, "plan failed %s (!)"}} {
		h := testStaged(t, c.w, 40)
		h.act.stagingPlanErr = errors.New("magnum's daemon has not planned the staging deploy of example/talkable#4530 within 10m0s")
		h.press("g")
		h.selectRow("PR-12320")
		h.press("E", "1", "enter", "j")
		line := h.rowLineOf("PR-12320")
		mustContain(t, line, fmt.Sprintf(c.want, h.clock.at.Format("15:04")))
		mustNotContain(t, line, "refused", "deploy failed")
	}
}

// A deploy magnum's daemon has not answered when the action ends leaves
// its row a line naming the request, for 10 minutes.
func TestADeployLeftQueuedMarksItsRow(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.act.stagingPending = true
	h.press("g")
	h.selectRow("PR-12320")
	h.press("E", "1", "enter", "y", "j")
	mustContain(t, h.rowLineOf("PR-12320"), "deploy queued at magnum (request 7) · you:")
}

// A row's mark keeps the row one line, at 100 columns (its short form) and
// at 140 (its long one): the next row is the next line, and no line is
// wider than the screen.
func TestARowMarkKeepsTheRowOneLine(t *testing.T) {
	for _, c := range []struct {
		w    int
		mark string
	}{{100, "plan: E, y"}, {140, readyE}} {
		h := testPlanned(t, c.w, 40)
		h.planHeldOn("PR-12345")
		lines := strings.Split(h.view(), "\n")
		i := 0
		for i < len(lines) && !strings.Contains(lines[i], " PR-12345 ") {
			i++
		}
		if i+1 >= len(lines) {
			t.Fatalf("%d: no row of PR-12345:\n%s", c.w, h.view())
		}
		mustContain(t, lines[i], c.mark+" · you:")
		if !strings.Contains(lines[i+1], " PR-12360 ") {
			t.Errorf("%d: the line after PR-12345's row is not PR-12360's: %q", c.w, lines[i+1])
		}
		for n, l := range lines {
			if w := ansi.StringWidth(l); w > c.w {
				t.Errorf("%d: line %d is %d cells wide: %q", c.w, n+1, w, l)
			}
		}
	}
}

// Home at 140 columns with a plan held: its row says so with the cursor on
// another row, the chips count it, the rule names its key.
func TestFactoryHomeWithAHeldPlanAt140(t *testing.T) {
	h := testPlanned(t, 140, 24)
	h.planHeldOn("PR-12345")
	h.expireNote()
	checkFactoryFrame(t, "held-140.txt", h.view(), 140)
}

// A row has one mark, the most pressing of what it has: E's plan held and
// f refused on one row show the refusal; a new action started on that row
// takes the place of what the last one left, so it shows sending, never
// the old refusal.
func TestARowShowsItsMostPressingMarkAndANewActionReplacesTheOld(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.planHeldOn("PR-12320")
	h.act.fixErr, h.act.fixRefuse = errors.New("example/talkable#4530: a fix loop runs on it"), true
	h.selectRow("PR-12320")
	h.press("f", "y", "j")
	line := h.rowLineOf("PR-12320")
	mustContain(t, line, "fix refused "+h.clock.at.Format("15:04"))
	mustNotContain(t, line, "plan ready")
	if len(h.m.bar.held) != 1 {
		t.Fatalf("the held plan is gone: %+v", h.m.bar.held)
	}

	n := testStaged(t, 200, 40)
	n.act.fixErr, n.act.fixRefuse = errors.New("example/talkable#4530: a fix loop runs on it"), true
	n.press("g")
	n.selectRow("PR-12320")
	n.press("f", "y", "j")
	mustContain(t, n.rowLineOf("PR-12320"), "fix refused")
	n.act.fixErr = nil
	n.press("k", "f")
	next, fix := n.m.Update(keyMsg("y"))
	n.m = next.(factoryModel)
	line = n.rowLineOf("PR-12320")
	mustContain(t, line, "sending fix 0:00")
	mustNotContain(t, line, "refused")
	n.run(fix)
	mustNotContain(t, n.rowLineOf("PR-12320"), "refused")
}

// While a row's action runs, a tick a second redraws its timer: the clock
// message alone moves it on and schedules the next second; once the action
// ended, the tick on its way schedules none.
func TestTheTimerTicksEachSecondWhileARowsActionRuns(t *testing.T) {
	h := testStaged(t, 200, 40)
	clocks := 0
	h.m.opts.Tick = func(_ time.Duration, fn func(time.Time) tea.Msg) tea.Cmd {
		if _, ok := fn(time.Time{}).(factoryClockMsg); ok {
			clocks++
		}
		return nil // the test fires the ticks it wants
	}
	h.press("g")
	h.selectRow("PR-12320")
	h.press("E", "1")
	if clocks != 0 {
		t.Fatalf("%d ticks before any action ran", clocks)
	}
	next, plan := h.m.Update(keyMsg("enter"))
	h.m = next.(factoryModel)
	if clocks != 1 {
		t.Fatalf("the plan started %d ticks, want 1", clocks)
	}
	h.clock.add(time.Second)
	h.feed(factoryClockMsg{})
	if clocks != 2 {
		t.Fatalf("the tick scheduled %d more, want the next second", clocks-1)
	}
	mustContain(t, h.rowLineOf("PR-12320"), "planning deploy 0:01")
	h.run(plan)
	h.feed(factoryClockMsg{}) // the tick on its way when the plan answered
	if clocks != 2 || h.m.clocking {
		t.Errorf("after the action: %d ticks scheduled, one on its way %v; want none more", clocks-2, h.m.clocking)
	}
}

// A plan's mark names the key that asks it again where the mark is drawn:
// P's on home "P then y", on the task card, where P is no key, "P on its
// row on home"; a call card's replies on home, where enter opens the card,
// "enter on its recap"; so does a plan unanswered.
func TestAPlansMarkNamesTheKeyThatWorksWhereItIsDrawn(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.press("g")
	h.selectRow("PR-12320")
	next, plan := h.m.Update(keyMsg("P"))
	h.m = next.(factoryModel)
	h.press("?")
	h.run(plan)
	h.press("esc", "j")
	mustContain(t, h.rowLineOf("PR-12320"), "parent merge plan ready · P then y")
	h.open("PR-12320")
	mustContain(t, lineOf(t, h.view(), "WAITING FOR"), "parent merge plan ready · P on its row on home, then y")

	c, _ := testCalls(t, 200, 40)
	c.act.callBind = &factoryDecideAsked
	plan = c.startCallsPlan()
	c.press("esc", "esc")
	c.run(plan)
	c.press("g")
	mustContain(t, c.rowLineOf("#4602"), "replies plan ready · enter on its recap, then y")

	u := testStaged(t, 200, 40)
	u.act.planPending = true
	u.press("g")
	u.selectRow("PR-12320")
	u.press("P", "j")
	mustContain(t, u.rowLineOf("PR-12320"), "· P plans again")
	u.open("PR-12320")
	mustContain(t, lineOf(t, u.view(), "WAITING FOR"), "· P on its row on home plans again")
}

// pendingPlan is a plan's dry run magnum's daemon has not answered within
// the wait: request 812, pending, and no question.
func pendingPlan() ActionResult {
	return ActionResult{Text: "the daemon has not answered request 812 yet", Requests: []Request{{ID: 812, Kind: "fix", State: RequestPending}}}
}

// A plan's own dry run that magnum's daemon has not answered when the screen
// stops waiting marks its row as a plan unanswered that nothing follows,
// never as the merge or the CI fix queued: only the plan was asked, and
// the screen follows no request.
func TestAnUnansweredPlanIsNeverMarkedAsItsActionQueued(t *testing.T) {
	p := testStaged(t, 200, 40)
	p.act.planPending = true
	p.press("g")
	p.selectRow("PR-12320")
	p.press("P", "j")
	line := p.rowLineOf("PR-12320")
	mustContain(t, line, "parent merge plan unanswered (request 812), nothing merged")
	mustNotContain(t, line, "parent merge queued")

	c := testYours(t, 200, 40)
	c.act.planPending = true
	c.press("g")
	c.selectRow("#4602")
	c.press("c", "g")
	line = c.rowLineOf("#4602")
	mustContain(t, line, "CI fix plan unanswered (request 812), nothing started")
	mustNotContain(t, line, "CI fix queued")
}
