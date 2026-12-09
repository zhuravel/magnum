package tui

import (
	"errors"
	"slices"
	"testing"
)

// T on a call card talks about the PR's calls with its call liaison, the
// agent that explains them and posts your decision on your word, as
// `magnum factory talk <owner/name#N>`: y/N first, y sends the talk of the
// card's PR and steps into its pane, any other key sends nothing, and the
// replies you picked stay. Before, a call could only be answered from the
// card, with no one to ask about it.

const callTalkAsk = "Talk about the calls of example/talkable#4602? It starts one Claude agent for this PR in the factory's session, " +
	"or finds the one already there; it posts a reply only on your yes in its pane"

// T on a call card asks; n, then any other key, sends nothing; y sends the
// talk of the card's PR and the footer says you are in its pane. The card's
// keys offer it, and the reply picked before stays.
func TestTOnACallCardAsksThenTalksAboutItsCalls(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.open("#4602")
	mustContain(t, h.hintLine(), "T talk")
	h.press("1")
	h.press("T")
	if got := h.m.bar.question(); got != callTalkAsk {
		t.Fatalf("T asks %q, want %q", got, callTalkAsk)
	}
	h.press("n", "T", "x")
	if got := h.act.prTalked(); len(got) != 0 {
		t.Fatalf("n and x sent talks %v", got)
	}
	h.press("T", "y")
	if got := h.act.prTalked(); !slices.Equal(got, []string{"example/talkable#4602"}) {
		t.Fatalf("y talked about %v, want example/talkable#4602", got)
	}
	if got := h.act.talked(); len(got) != 0 {
		t.Fatalf("y talked with the task liaisons of %v, want none", got)
	}
	mustContain(t, h.view(), "you're in the pane of the call liaison")
	if h.m.view != fvQuestion || h.m.task != -72 {
		t.Fatalf("after the talk: view %v of %d, want #4602's call card", h.m.view, h.m.task)
	}
	if b := h.m.batches[-72]; b == nil || len(b.answers) != 1 {
		t.Fatalf("the replies after the talk: %+v, want the one you picked kept", b)
	}
}

// The recap of a call card takes T too, and a task's call card talks about
// its PR's calls, not with the task's liaison.
func TestTOnACallRecapAndATasksCallCardTalksAboutThePRsCalls(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.toCallsRecap()
	mustContain(t, h.hintLine(), "T talk")
	h.press("T", "y")
	if got := h.act.prTalked(); !slices.Equal(got, []string{"example/talkable#4602"}) {
		t.Fatalf("T on the recap talked about %v, want example/talkable#4602", got)
	}
	if h.m.view != fvRecap {
		t.Fatalf("after the talk: view %v, want the recap kept", h.m.view)
	}

	h2, _ := testCalls(t, 140, 40)
	h2.open("PR-12360")
	h2.press("T", "y")
	if got := h2.act.prTalked(); !slices.Equal(got, []string{"example/talkable#4560"}) {
		t.Fatalf("T on PR-12360's call card talked about %v, want its PR example/talkable#4560", got)
	}
	if got := h2.act.talked(); len(got) != 0 {
		t.Fatalf("T on PR-12360's call card talked with the task liaisons of %v, want none", got)
	}
}

// The daemon's refusal (a PR with no open call) is said, and nothing more
// happens.
func TestACallTalkTheDaemonRefusesIsSaid(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.act.talkErr = errors.New("example/talkable#4602 has no open call of its fixer's: nothing to talk about")
	h.open("#4602")
	h.press("T", "y")
	mustContain(t, h.view(), "has no open call of its fixer's")
	if h.m.view != fvQuestion {
		t.Fatalf("after the refusal: view %v, want the call card kept", h.m.view)
	}
}
