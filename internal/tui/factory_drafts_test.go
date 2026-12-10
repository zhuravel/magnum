package tui

import (
	"errors"
	"maps"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// memDrafts is a FactoryDrafts in memory: what the screen saved last, and
// how many saves it made.
type memDrafts struct {
	saved map[int64]FactoryDraft
	saves int
}

func (d *memDrafts) Load() (map[int64]FactoryDraft, error) { return maps.Clone(d.saved), nil }

func (d *memDrafts) Save(all map[int64]FactoryDraft) error {
	d.saved, d.saves = maps.Clone(all), d.saves+1
	return nil
}

// testFactoryDrafts is testFactory with its drafts kept in d.
func testFactoryDrafts(t *testing.T, d *memDrafts) *factoryHarness {
	t.Helper()
	clk := &testClock{at: factoryNow}
	src := &fakeFactorySource{data: fixtureFactoryData()}
	act := &fakeFactoryActions{}
	h := &factoryHarness{t: t, src: src, act: act, clock: clk,
		m: newFactoryModel(t.Context(), src, act, FactoryOptions{Now: clk.now, Tick: instantTick, Drafts: d})}
	h.feed(tea.WindowSizeMsg{Width: 100, Height: 40})
	h.run(h.m.Init())
	return h
}

// The answers not sent yet outlive the screen: a change of them is saved
// (FactoryOptions.Drafts), and the next screen opens with them, so home
// counts them and the recap sends them as you left them. A sent batch is
// saved away. Before, a quit, a crash or a restart of the screen lost every
// answer you had given and not sent.
func TestUnsentAnswersOutliveTheScreen(t *testing.T) {
	d := &memDrafts{}
	h := testFactoryDrafts(t, d)
	h.open("PR-12345")
	h.press("2", "esc")
	saved, ok := d.saved[2]
	if !ok || saved.Rev != 3 || len(saved.Answers) != 1 {
		t.Fatalf("saved drafts %+v, want task 2's answer to question 2 at revision 3", d.saved)
	}
	saves := d.saves
	h.press("j", "k") // a move changes no answer: nothing to save
	if d.saves != saves {
		t.Errorf("a move saved the drafts again (%d saves, want %d)", d.saves, saves)
	}

	next := testFactoryDrafts(t, d)
	next.press("g")
	next.selectRow("PR-12345")
	mustContain(t, next.view(), "2 answered, 1 to go")
	next.press("enter", "1", "y")
	if len(next.act.answers) != 1 || len(next.act.answers[0].answers) != 2 {
		t.Fatalf("the next screen sent %+v, want the kept answer and the new one", next.act.answers)
	}
	if _, ok := d.saved[2]; ok {
		t.Errorf("a sent batch is still saved: %+v", d.saved)
	}
}

// A saved batch of a task whose question card the factory no longer shows
// (you answered through the liaison, the task ended) is dropped once the
// factory was read, so the kept drafts never grow; a load before that read
// keeps it, since which cards stand is not known yet.
func TestSavedAnswersOfQuestionsNoLongerShownAreDropped(t *testing.T) {
	gone := FactoryDraft{Rev: 1, Answers: map[string]FactoryDraftAnswer{"When?": {Option: 0, Text: "Now"}}}
	d := &memDrafts{saved: map[int64]FactoryDraft{99: gone}}
	h := testFactoryDrafts(t, d)
	h.press("j")
	if _, ok := d.saved[99]; ok || d.saves == 0 {
		t.Fatalf("drafts after the read %+v (%d saves), want task 99's dropped", d.saved, d.saves)
	}
}

// A screen whose read of the factory fails (a registry it may not migrate
// under a running daemon, say) does not know which cards stand: it saves
// nothing, so the saved answers outlive it, even after a key.
func TestAScreenThatCouldNotReadTheFactoryKeepsTheSavedAnswers(t *testing.T) {
	kept := FactoryDraft{Rev: 1, Answers: map[string]FactoryDraftAnswer{"When?": {Option: 0, Text: "Now"}}}
	d := &memDrafts{saved: map[int64]FactoryDraft{2: kept}}
	clk := &testClock{at: factoryNow}
	src := &fakeFactorySource{err: errors.New("the registry needs a migration")}
	h := &factoryHarness{t: t, src: src, act: &fakeFactoryActions{}, clock: clk,
		m: newFactoryModel(t.Context(), src, &fakeFactoryActions{}, FactoryOptions{Now: clk.now, Tick: instantTick, Drafts: d})}
	h.feed(tea.WindowSizeMsg{Width: 100, Height: 40})
	h.run(h.m.Init())
	h.press("j")
	if _, ok := d.saved[2]; !ok || d.saves != 0 {
		t.Fatalf("drafts %+v after %d saves, want task 2's kept and nothing saved", d.saved, d.saves)
	}
}
