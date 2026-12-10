package tui

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/zhuravel/magnum/internal/needyou"
)

// boardGoto is a board w x h on its fixture with the waits of waitsList,
// asking q for requests, opened with first (nil: none), loaded.
func boardGoto(t *testing.T, q *gotoQueue, first *needyou.Item, opts PRBoardOptions) prBoardModel {
	t.Helper()
	l := waitsList(boardNow, 4)
	opts.Needs = func(context.Context) needyou.List { return l }
	opts.Goto, opts.GotoFirst = q.take, first
	m, _, _ := newBoard(t, 200, 24, opts)
	m, _ = send(t, m, m.loadCmd()())
	return m
}

// gotoBoard feeds the board the second at which it asks for a request, and
// what that ask takes.
func gotoBoard(t *testing.T, m prBoardModel) prBoardModel {
	t.Helper()
	m, cmd := send(t, m, prbGotoMsg{})
	for _, msg := range execCmd(t, cmd) {
		m, _ = send(t, m, msg)
	}
	return m
}

// A request of `magnum goto` that the board takes on its next second puts
// the cursor on the wait's PR, from the card too (which follows it); each
// request is taken once.
func TestTheBoardSelectsThePRofAGotoRequest(t *testing.T) {
	q := &gotoQueue{}
	m := boardGoto(t, q, nil, PRBoardOptions{})
	m, _ = send(t, m, keyMsg("G"))
	q.push(needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" || q.asks != 1 {
		t.Fatalf("the cursor on %s after %d asks, want talkable/talkable#11931 after one", r.Ref, q.asks)
	}
	m, _ = send(t, m, keyMsg("enter"))
	q.push(needyou.Item{Key: "talkable/talkable#11920", Repo: "talkable/talkable", PR: 11920})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11920" || m.mode != prbDetail {
		t.Fatalf("on the card: the cursor on %s in mode %v, want the card of talkable/talkable#11920", r.Ref, m.mode)
	}
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11920" {
		t.Fatalf("a request taken twice: the cursor on %s", r.Ref)
	}
}

// A board `magnum tui --goto` opened selects the PR it names once its rows
// load; a PR the view hides widens the board to show it, and a PR that no
// longer waits is still selected, the footer saying so.
func TestTheBoardOpenedWithGotoSelectsThePROnceItsRowsLoad(t *testing.T) {
	m := boardGoto(t, &gotoQueue{}, &needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931}, PRBoardOptions{})
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" {
		t.Fatalf("the cursor on %s, want talkable/talkable#11931", r.Ref)
	}
	var views []PRView
	q := &gotoQueue{}
	m = boardGoto(t, q, nil, PRBoardOptions{DefaultView: ViewMine, ViewChanged: func(v PRView) { views = append(views, v) }})
	if m.waitRow(needyou.Item{Repo: "talkable/talkable", PR: 11931}) >= 0 {
		t.Fatal("the fixture's mine view shows talkable/talkable#11931: the test shows nothing")
	}
	q.push(needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" || m.boardView != ViewAll || len(views) != 1 || views[0] != ViewAll {
		t.Fatalf("the cursor on %s in view %v (told %v), want the PR in the view of all", r.Ref, m.boardView, views)
	}
	mustContain(t, viewOf(m), "the board shows every PR of every owner to show it")
	q.push(needyou.Item{Key: "talkable/talkable#11902", Repo: "talkable/talkable", PR: 11902})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11902" {
		t.Fatalf("the cursor on %s, want talkable/talkable#11902", r.Ref)
	}
	mustContain(t, viewOf(m), "talkable/talkable#11902 no longer waits on you")
	q.push(needyou.Item{Key: "acme/none#1", Repo: "acme/none", PR: 1})
	m = gotoBoard(t, m)
	mustContain(t, viewOf(m), "acme/none#1 is not on the board")
}

// The filter's line is never taken away: the board stays and its footer
// says what waits and that n jumps to it. A request before the first load
// waits for it.
func TestTheBoardKeepsTheFilterYouType(t *testing.T) {
	q := &gotoQueue{}
	m := boardGoto(t, q, nil, PRBoardOptions{})
	m, _ = send(t, m, keys("/", "r")...)
	before, _ := m.selected()
	q.push(needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); !m.filtering || r.Ref != before.Ref {
		t.Fatalf("filtering %v on %s, want the filter kept on %s", m.filtering, r.Ref, before.Ref)
	}
	mustContain(t, viewOf(m), "talkable/talkable#11931 waits on you: n jumps to it once you are done here")

	fresh := testPRBoard(context.Background(), &fakeBoardSource{rows: boardRows()}, nil, PRBoardOptions{Now: func() time.Time { return boardNow }})
	fresh, _ = fresh.gotoWait(needyou.Item{Key: "talkable/talkable#11931"})
	if fresh.gotoPending == nil {
		t.Fatal("a request before the first load was dropped")
	}
}

// The board asks its terminal for focus reports only when opts.Focused
// hears them, and tells it each one.
func TestTheBoardTellsItsFocus(t *testing.T) {
	m, _, _ := newBoard(t, 200, 24, PRBoardOptions{})
	if m.View().ReportFocus {
		t.Fatal("a board with no Focused asks for focus reports")
	}
	var got []bool
	m, _, _ = newBoard(t, 200, 24, PRBoardOptions{Focused: func(f bool, at time.Time) {
		if !at.Equal(boardNow) {
			t.Errorf("focus at %v, want the board's clock", at)
		}
		got = append(got, f)
	}})
	if !m.View().ReportFocus {
		t.Fatal("the board does not ask for focus reports")
	}
	for _, msg := range []tea.Msg{tea.FocusMsg{}, tea.BlurMsg{}} {
		_, cmd := send(t, m, msg)
		execCmd(t, cmd)
	}
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("focus reports %v, want gained then lost", got)
	}
}
