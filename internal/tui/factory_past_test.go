package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// pastSourceWords is where the fixture's answer from your past answers
// came from, as the factory names it.
const pastSourceWords = "from your answer in task 11 (revision 1, question 1), Nov 20"

// testPastFactory is testFactory whose PR-12345 answered its first question
// ("Who gets the reminder?") from your past answers, and whose PR-12360's
// ready card lists that one answer, its card of them behind o.
func testPastFactory(t *testing.T) *factoryHarness {
	t.Helper()
	d := fixtureFactoryData()
	cards := d.Cards[2]
	q := *cards.Question
	q.Questions = slices.Clone(q.Questions)
	q.Questions[0].Past, q.Questions[0].Revision, q.Questions[0].Index = pastSourceWords, 3, 0
	cards.Question = &q
	d.Cards[2] = cards

	ready := d.Cards[3]
	r := *ready.Ready
	r.PastAnswers = []string{"question 1 of revision 1, fx-judge: one PR, " + pastSourceWords}
	ready.Ready = &r
	ready.Past = &QuestionCard{TaskKey: "PR-12360", Title: r.Title, Kind: "bug", Override: true, Questions: []CardQuestion{{
		Text: "How many PRs should the fix ship as?", Options: []CardOption{{Label: "one PR"}, {Label: "two PRs"}, {Label: "Type your own answer", Own: true}},
		Recommended: 0, Answer: "one PR", TookRecommendation: true, Past: pastSourceWords, Revision: 1, Index: 0}}}
	d.Cards[3] = ready

	clk := &testClock{at: factoryNow}
	src := &fakeFactorySource{data: d}
	act := &fakeFactoryActions{}
	h := &factoryHarness{t: t, src: src, act: act, clock: clk,
		m: newFactoryModel(t.Context(), src, act, FactoryOptions{Now: clk.now, Tick: instantTick})}
	h.feed(tea.WindowSizeMsg{Width: 160, Height: 44})
	h.run(h.m.Init())
	return h
}

// overrides are the overrides the screen sent.
func (a *fakeFactoryActions) overrideCalls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.overrides)
}

// An answer the factory gave from your past answers is marked on the
// question card with its source; o overrides it with the option marked,
// after its y/N (n sends nothing; the answer it has is no override). On the
// ready card the ANSWERED FOR YOU list names it, and o opens its card,
// where o overrides it the same way and then goes back to the ready card.
func TestTheCardMarksAPastAnswerAndOOverridesIt(t *testing.T) {
	h := testPastFactory(t)
	h.open("PR-12345")
	h.press("backspace") // from the first open question back to the answered one
	v := h.view()
	mustContain(t, v, "Who gets the reminder?", "answered from your past answers: advocates only", pastSourceWords, "o override with the marked one")

	h.press("o") // the mark is on its own answer
	if n := len(h.act.overrideCalls()); n != 0 || h.m.bar.question() != "" {
		t.Fatalf("o on the answer it has sent %d overrides, asked %q; want neither", n, h.m.bar.question())
	}
	h.press("j", "o")
	if ask := h.m.bar.question(); !strings.Contains(ask, `Override the answer to question 1 of revision 3 with "Advocates and their friends"?`) {
		t.Fatalf("the y/N is %q, want the override named", ask)
	}
	h.press("n")
	if n := len(h.act.overrideCalls()); n != 0 {
		t.Fatalf("n sent %d overrides, want none", n)
	}
	h.press("o", "y")
	if got := h.act.overrideCalls(); !slices.Equal(got, []string{"2 3.1 Advocates and their friends"}) {
		t.Fatalf("overrides %q, want task 2's question 3.1 with the marked option", got)
	}

	h.press("esc")
	h.open("PR-12360")
	mustContain(t, h.view(), "ANSWERED FOR YOU (1)", "question 1 of revision 1, fx-judge: one PR", "o override an answer")
	h.press("o")
	mustContain(t, h.view(), "answered for you from your past answers", "How many PRs should the fix ship as?", "answered from your past answers: one PR")
	h.press("j", "o", "y")
	if got := h.act.overrideCalls(); len(got) != 2 || got[1] != "3 1.1 two PRs" {
		t.Fatalf("overrides %q, want task 3's question 1.1 with two PRs", got)
	}
	mustContain(t, h.view(), "PR-12360 · ready to push")
}

// The card of a ready card's answers from your past answers, which o opens,
// stays across the screen's refreshes: its task asks no question, so the
// card is the ready card's (questionSrc), never a question card the
// factory stopped drawing. esc goes back to the ready card, as the
// override's answer does.
func TestThePastCardOfAReadyCardStaysAcrossRefreshes(t *testing.T) {
	h := testPastFactory(t)
	h.open("PR-12360")
	h.press("o")
	h.feed(factoryTickMsg{})
	h.feed(factoryTickMsg{})
	v := h.view()
	mustContain(t, v, "answered for you from your past answers", "How many PRs should the fix ship as?")
	mustNotContain(t, v, "no longer waits on that card")
	if h.m.view != fvQuestion || !h.m.q.past || h.m.task != 3 {
		t.Fatalf("view %v, past %v, task %d after two refreshes; want the past card of task 3 still open", h.m.view, h.m.q.past, h.m.task)
	}
	h.press("esc")
	mustContain(t, h.view(), "PR-12360 · ready to push")
}

// The card of a ready card's answers from your past answers leaves once the
// factory lists none of them (the override was answered through the CLI,
// say): the next refresh goes home and says the task no longer waits on it.
func TestThePastCardLeavesOnceTheFactoryListsNoneOfItsAnswers(t *testing.T) {
	h := testPastFactory(t)
	h.open("PR-12360")
	h.press("o")
	mustContain(t, h.view(), "answered for you from your past answers")
	h.src.change(func(d *FactoryData) {
		c := d.Cards[3]
		r := *c.Ready
		r.PastAnswers = nil
		c.Ready, c.Past = &r, nil
		d.Cards[3] = c
	})
	h.feed(factoryTickMsg{})
	if h.m.view != fvHome {
		t.Fatalf("view %v after the refresh, want home: the card's answers are gone", h.m.view)
	}
	mustContain(t, h.view(), "PR-12360 no longer waits on that card")
}
