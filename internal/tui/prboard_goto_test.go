package tui

import (
	"context"
	"strings"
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
	var told []string // a click changes no saved setting: the view, the owner and h stay as they were saved
	q := &gotoQueue{}
	m = boardGoto(t, q, nil, PRBoardOptions{DefaultView: ViewMine,
		ViewChanged:  func(v PRView) { told = append(told, "view") },
		OwnerChanged: func(string) { told = append(told, "owner") },
		HideToggled:  func(bool) { told = append(told, "h") }})
	m.owner, m.hide = "talkable", true
	m.rebuild()
	if m.waitRow(needyou.Item{Repo: "talkable/talkable", PR: 11931}) >= 0 {
		t.Fatal("the fixture's mine view shows talkable/talkable#11931: the test shows nothing")
	}
	q.push(needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" || m.boardView != ViewAll || m.owner != "" || m.hide || len(told) != 0 {
		t.Fatalf("the cursor on %s in view %v, owner %q, hide %v (told %v): want the PR in the view of all, nothing saved",
			r.Ref, m.boardView, m.owner, m.hide, told)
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

// A PR's waits are one item of the list, under the key of one of them,
// which keeps the key of each (needyou.Merge): a request of the key of
// another of its waits selects the PR and says nothing of it no longer
// waiting; the key of a wait that is gone selects the PR and says that it
// no longer waits, though the PR still waits on something else.
func TestTheBoardShowsAPRsItemByTheKeyOfAnotherOfItsWaits(t *testing.T) {
	q := &gotoQueue{}
	l := waitsList(boardNow, 4)
	l.Items[2].Keys = []string{"talkable/talkable#11931", "talkable/talkable#11931 QA on void"}
	m, _, _ := newBoard(t, 200, 24, PRBoardOptions{Goto: q.take, Needs: func(context.Context) needyou.List { return l }})
	m, _ = send(t, m, m.loadCmd()())
	q.push(needyou.Item{Key: "talkable/talkable#11931 QA on void", Repo: "talkable/talkable", PR: 11931})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" {
		t.Fatalf("the cursor on %s, want talkable/talkable#11931", r.Ref)
	}
	if v := viewOf(m); strings.Contains(v, "no longer waits") {
		t.Fatalf("a wait of the PR's item said to be gone:\n%s", v)
	}
	q.push(needyou.Item{Key: "talkable/talkable#11931 QA on bart", Repo: "talkable/talkable", PR: 11931})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != "talkable/talkable#11931" {
		t.Fatalf("the cursor on %s, want talkable/talkable#11931", r.Ref)
	}
	mustContain(t, viewOf(m), "talkable/talkable#11931 QA on bart no longer waits on you")
}

// A pause has no row on the board: a request of one leaves the cursor where
// it is, and the footer says what you do about it.
func TestTheBoardSaysTheLineOfAPauseAGotoAsksFor(t *testing.T) {
	q := &gotoQueue{}
	it := needyou.Pause("codex", needyou.CauseLogin, boardNow.Add(-time.Hour), boardNow)
	l := waitsList(boardNow, 4)
	l.Items = append([]needyou.Item{it}, l.Items...)
	m, _, _ := newBoard(t, 200, 24, PRBoardOptions{Goto: q.take, Needs: func(context.Context) needyou.List { return l }})
	m, _ = send(t, m, m.loadCmd()())
	before, _ := m.selected()
	q.push(needyou.Item{Key: it.Key})
	m = gotoBoard(t, m)
	if r, _ := m.selected(); r.Ref != before.Ref {
		t.Fatalf("the cursor on %s, want it kept on %s", r.Ref, before.Ref)
	}
	if v := viewOf(m); strings.Count(v, it.Line) != 2 {
		t.Fatalf("want the pause's line in the waits line and in the footer:\n%s", v)
	}
}

// The filter's line is never taken away: the board stays, its footer says
// what waits, and the request is kept: the board moves to the PR on the
// first second after the filter's line closes. A request before the first
// load waits for it.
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
	mustContain(t, viewOf(m), "talkable/talkable#11931 waits on you: the board moves to it once you are done here")
	m = gotoBoard(t, m)
	if !m.filtering {
		t.Fatal("the filter's line closed on the next second")
	}
	m, _ = send(t, m, keyMsg("esc"))
	m = gotoBoard(t, m)
	if r, _ := m.selected(); m.filtering || r.Ref != "talkable/talkable#11931" {
		t.Fatalf("filtering %v on %s once the line closed, want the PR selected", m.filtering, r.Ref)
	}

	fresh := testPRBoard(context.Background(), &fakeBoardSource{rows: boardRows()}, nil, PRBoardOptions{Now: func() time.Time { return boardNow }})
	fresh, _ = fresh.gotoWait(needyou.Item{Key: "talkable/talkable#11931"}, time.Time{})
	if fresh.gotoPending == nil {
		t.Fatal("a request before the first load was dropped")
	}
}

// A request the board keeps while the filter's line is open is dropped once
// it is older than GotoKeep.
func TestTheBoardDropsAGotoKeptLongerThanGotoKeep(t *testing.T) {
	q := &gotoQueue{}
	m := boardGoto(t, q, nil, PRBoardOptions{})
	m, _ = send(t, m, keys("/", "r")...)
	before, _ := m.selected()
	q.pushAt(needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931}, boardNow)
	m = gotoBoard(t, m)
	if m.gotoPending == nil {
		t.Fatal("the request was not kept under the filter's line")
	}
	m.opts.Now = func() time.Time { return boardNow.Add(GotoKeep + time.Second) }
	m, _ = send(t, m, keyMsg("esc"))
	m = gotoBoard(t, m)
	if r, _ := m.selected(); m.gotoPending != nil || r.Ref == "talkable/talkable#11931" && before.Ref != r.Ref {
		t.Fatalf("pending %+v, the cursor on %s: want a request older than GotoKeep dropped", m.gotoPending, r.Ref)
	}
}

// The settings screen over the board keeps a request until it closes: the
// board moves to the PR then.
func TestTheBoardWaitsForTheSettingsScreen(t *testing.T) {
	q := &gotoQueue{}
	s := &SettingsScreen{Source: newFakeSettings(), Runtime: newFakeRuntime()}
	m := boardGoto(t, q, nil, PRBoardOptions{Settings: s})
	m, _ = send(t, m, keyMsg("G"))
	before, _ := m.selected()
	host := hostPump(t, withSettings(t.Context(), m, s), keyMsg(","))
	q.push(needyou.Item{Key: "talkable/talkable#11931", Repo: "talkable/talkable", PR: 11931})
	host = hostPump(t, host, prbGotoMsg{})
	if b := unwrapSettings(host).(prBoardModel); b.gotoPending == nil {
		t.Fatal("the request was not kept under settings")
	} else if r, _ := b.selected(); r.Ref != before.Ref {
		t.Fatalf("the board moved to %s under settings", r.Ref)
	}
	host = hostPump(t, host, keyMsg("esc"))
	host = hostPump(t, host, prbGotoMsg{})
	if r, _ := unwrapSettings(host).(prBoardModel).selected(); r.Ref != "talkable/talkable#11931" {
		t.Fatalf("the cursor on %s after settings, want talkable/talkable#11931", r.Ref)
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
