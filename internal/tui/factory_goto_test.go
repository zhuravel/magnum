package tui

import (
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/zhuravel/magnum/internal/needyou"
)

// gotoQueue is a screen's FactoryOptions.Goto and PRBoardOptions.Goto over
// a queue of requests: each ask takes the oldest, as the cli's TakeGoto
// takes the file.
type gotoQueue struct {
	mu    sync.Mutex
	items []GotoRequest
	asks  int
}

// push queues a request of it with no time of its own: the screen counts
// its age from when it took it.
func (q *gotoQueue) push(it needyou.Item) { q.pushAt(it, time.Time{}) }

// pushAt queues a request of it that goto left at at.
func (q *gotoQueue) pushAt(it needyou.Item, at time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, GotoRequest{Item: it, At: at})
}

func (q *gotoQueue) take() (GotoRequest, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asks++
	if len(q.items) == 0 {
		return GotoRequest{}, false
	}
	r := q.items[0]
	q.items = q.items[1:]
	return r, true
}

// factoryGoto is the factory screen on its fixture with the waits of
// factoryWaits, asking q for requests, opened with first (nil: none).
func factoryGoto(t *testing.T, q *gotoQueue, first *needyou.Item) *factoryHarness {
	t.Helper()
	d := fixtureFactoryData()
	l := factoryWaits(factoryNow)
	d.Needs = &l
	return testFactoryWith(t, 140, 40, FactoryOptions{Goto: q.take, GotoFirst: first}, d)
}

// A request of `magnum goto` that the screen takes on its next second opens
// the wait's card, with home's cursor on its row: a task's questions open
// its question card, a ready task its ready card, from any view where
// nothing is typed; each request is taken once.
func TestTheFactoryScreenOpensTheCardOfAGotoRequest(t *testing.T) {
	q := &gotoQueue{}
	h := factoryGoto(t, q, nil)
	h.feed(factoryGotoMsg{})
	if h.m.view != fvHome || q.asks != 1 {
		t.Fatalf("no request: view %v after %d asks, want home after one", h.m.view, q.asks)
	}
	q.push(needyou.Item{Key: "2", Task: 2})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvQuestion || h.m.task != 2 || h.m.selID != 2 {
		t.Fatalf("view %v of task %d, cursor on %d; want task 2's question card:\n%s", h.m.view, h.m.task, h.m.selID, h.view())
	}
	mustContain(t, h.view(), "PR-12345 · question")
	h.press("?") // the help: nothing typed there
	q.push(needyou.Item{Key: "3", Task: 3})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvReady || h.m.task != 3 || h.m.selID != 3 {
		t.Fatalf("view %v of task %d; want task 3's ready card", h.m.view, h.m.task)
	}
	h.feed(factoryGotoMsg{})
	if h.m.view != fvReady || h.m.task != 3 {
		t.Fatalf("a request taken twice: view %v of task %d", h.m.view, h.m.task)
	}
}

// A screen `magnum factory --goto` opened shows the wait it names once home
// loads; one asked before the load waits for it.
func TestTheFactoryScreenOpenedWithGotoShowsTheWaitOnceHomeLoads(t *testing.T) {
	h := factoryGoto(t, &gotoQueue{}, &needyou.Item{Key: "3", Task: 3})
	if h.m.view != fvReady || h.m.task != 3 {
		t.Fatalf("view %v of task %d, want task 3's ready card:\n%s", h.m.view, h.m.task, h.view())
	}
	m := newFactoryModel(t.Context(), &fakeFactorySource{data: fixtureFactoryData()}, nil, FactoryOptions{Now: func() time.Time { return factoryNow }, Tick: instantTick})
	m.gotoWait(needyou.Item{Key: "2", Task: 2}, time.Time{})
	if m.gotoPending == nil || m.gotoPending.Key != "2" || m.view != fvHome {
		t.Fatalf("before the load: pending %+v, view %v; want it kept for the load", m.gotoPending, m.view)
	}
}

// A wait that no longer waits (answered meanwhile) still opens its row's
// card when home has the row, and the footer says it no longer waits; one
// with no row says so on home; the factory's own blocker, which has no row,
// goes home with its words.
func TestAGotoOfAWaitThatIsGoneSaysSo(t *testing.T) {
	q := &gotoQueue{}
	h := factoryGoto(t, q, nil)
	q.push(needyou.Item{Key: "5", Task: 5})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvTask || h.m.task != 5 {
		t.Fatalf("view %v of task %d, want task 5's card", h.m.view, h.m.task)
	}
	mustContain(t, h.view(), "5 no longer waits on you")
	q.push(needyou.Item{Key: "99", Task: 99})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvTask || h.m.task != 5 {
		t.Fatalf("a wait with no row moved the screen: view %v of task %d", h.m.view, h.m.task)
	}
	mustContain(t, h.view(), "99 no longer waits on you")
	q.push(needyou.Item{Key: "factory:disk"})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvHome {
		t.Fatalf("the blocker: view %v, want home", h.m.view)
	}
}

// A PR's waits are one item of the list, under the key of one of them,
// which keeps the key of each (needyou.Merge): a request of the key of
// another of its waits shows that item, and says nothing of it no longer
// waiting; the key of a wait that is gone says that it no longer waits,
// though its PR still waits on something else.
func TestAGotoOfAnotherWaitOfAPRShowsItsItem(t *testing.T) {
	q := &gotoQueue{}
	d := fixtureFactoryData()
	l := factoryWaits(factoryNow)
	l.Items[2].Keys = []string{"example/shop#7", "example/shop#7 QA on void"}
	d.Needs = &l
	h := testFactoryWith(t, 140, 40, FactoryOptions{Goto: q.take}, d)
	q.push(needyou.Item{Key: "example/shop#7 QA on void", Repo: "example/shop", PR: 7})
	h.feed(factoryGotoMsg{})
	if v := h.view(); strings.Contains(v, "no longer waits") {
		t.Fatalf("a wait of the PR's item said to be gone:\n%s", v)
	}
	q.push(needyou.Item{Key: "example/shop#7 QA on bart", Repo: "example/shop", PR: 7})
	h.feed(factoryGotoMsg{})
	mustContain(t, h.view(), "example/shop#7 QA on bart no longer waits on you")
}

// What you type is never taken away: with the new task's form open the
// screen stays, its footer says what waits, and the request is kept: the
// wait's card opens on the first second after you leave the form.
func TestAGotoNeverTakesAwayWhatYouType(t *testing.T) {
	q := &gotoQueue{}
	h := factoryGoto(t, q, nil)
	h.press("n")
	h.feed(tea.PasteMsg{Content: "rename the helper"})
	q.push(needyou.Item{Key: "2", Task: 2})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvNew {
		t.Fatalf("view %v, want the new task's form kept", h.m.view)
	}
	mustContain(t, h.view(), "PR-12345 waits on you: its card opens once you are done here")
	h.feed(factoryGotoMsg{})
	if h.m.view != fvNew {
		t.Fatalf("view %v on the next second, want the form kept while it is open", h.m.view)
	}
	h.press("esc")
	h.feed(factoryGotoMsg{})
	if h.m.view != fvQuestion || h.m.task != 2 {
		t.Fatalf("view %v of task %d once the form closed, want task 2's question card", h.m.view, h.m.task)
	}
}

// A request kept while you are busy is dropped once it is older than
// GotoKeep: leaving the form an hour after the click moves nothing.
func TestAGotoKeptLongerThanGotoKeepIsDropped(t *testing.T) {
	q := &gotoQueue{}
	h := factoryGoto(t, q, nil)
	h.press("n")
	q.pushAt(needyou.Item{Key: "2", Task: 2}, factoryNow.Add(-10*time.Second))
	h.feed(factoryGotoMsg{})
	if h.m.view != fvNew || h.m.gotoPending == nil {
		t.Fatalf("view %v, pending %+v: want the request kept under the form", h.m.view, h.m.gotoPending)
	}
	h.clock.add(GotoKeep)
	h.press("esc")
	h.feed(factoryGotoMsg{})
	if h.m.view != fvHome || h.m.gotoPending != nil {
		t.Fatalf("view %v of task %d, pending %+v: want a request older than GotoKeep dropped", h.m.view, h.m.task, h.m.gotoPending)
	}
}

// A rating that waits for its reason is not taken away either: the request
// is kept until the rating is given.
func TestAGotoWaitsForARatingsReason(t *testing.T) {
	h := testRatable(t)
	q := &gotoQueue{}
	h.m.opts.Goto = q.take
	h.open("PR-12330")
	h.press("+")
	q.push(needyou.Item{Key: "2", Task: 2})
	h.feed(factoryGotoMsg{})
	if h.m.view != fvTask || h.m.task != 5 || h.m.pendingRating() != 1 {
		t.Fatalf("view %v of task %d, rating %d: want the rating kept waiting for its reason", h.m.view, h.m.task, h.m.pendingRating())
	}
	h.press("4")
	h.feed(factoryGotoMsg{})
	if h.m.task != 2 || len(h.act.rated()) != 1 {
		t.Fatalf("task %d after the rating (%+v), want task 2's card once it is given", h.m.task, h.act.rated())
	}
}

// The settings screen over the factory screen keeps a request until it
// closes: the wait's card opens then.
func TestAGotoWaitsForTheSettingsScreen(t *testing.T) {
	q := &gotoQueue{}
	s := &SettingsScreen{Source: newFakeSettings(), Runtime: newFakeRuntime()}
	d := fixtureFactoryData()
	l := factoryWaits(factoryNow)
	d.Needs = &l
	h := testFactoryWith(t, 140, 40, FactoryOptions{Goto: q.take, Settings: s}, d)
	host := hostPump(t, withSettings(t.Context(), h.m, s), keyMsg(","))
	if host.(settingsHost).settings == nil {
		t.Fatal(", opened no settings")
	}
	q.push(needyou.Item{Key: "2", Task: 2})
	host = hostPump(t, host, factoryGotoMsg{})
	if m := unwrapSettings(host).(factoryModel); m.view != fvHome || m.gotoPending == nil {
		t.Fatalf("under settings: view %v, pending %+v; want the request kept", m.view, m.gotoPending)
	}
	host = hostPump(t, host, keyMsg("esc"))
	if host.(settingsHost).settings != nil {
		t.Fatal("esc left settings open")
	}
	host = hostPump(t, host, factoryGotoMsg{})
	if m := unwrapSettings(host).(factoryModel); m.view != fvQuestion || m.task != 2 {
		t.Fatalf("after settings: view %v of task %d, want task 2's question card", m.view, m.task)
	}
}

// The screen tells opts.Focused each focus report of its terminal, with the
// event's time, beside the factory's own focus request.
func TestTheFactoryScreenTellsItsFocus(t *testing.T) {
	var mu sync.Mutex
	var got []bool
	d := fixtureFactoryData()
	h := testFactoryWith(t, 140, 40, FactoryOptions{Focused: func(f bool, at time.Time) {
		mu.Lock()
		defer mu.Unlock()
		if !at.Equal(factoryNow) {
			t.Errorf("focus at %v, want the screen's clock", at)
		}
		got = append(got, f)
	}}, d)
	h.feed(tea.FocusMsg{}, tea.BlurMsg{})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("focus reports %v, want gained then lost", got)
	}
}
