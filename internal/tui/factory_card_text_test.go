package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// stopQuestionTitle is the live case's product question of the local
// review (2026-11-25).
const stopQuestionTitle = "Should the API request log show when collection is disabled?"

// fixtureStopQuestion is a question of the local review as an older build
// stored it: the place and the finding's body on one line, the body
// starting with its title in bold, its reproduction in a fenced block, its
// Fix last, and no recommendation, the reason doubled.
func fixtureStopQuestion() QuestionCard {
	context := "app/controllers/api_request_logs_controller.rb:12: **[P2] " + stopQuestionTitle + "**\n\n" +
		"With collection off, the log page shows an empty table, and a merchant cannot distinguish zero calls from no logging at all.\n\n" +
		"**Reproduce** (`spec/requests/api_request_logs_spec.rb:40`)\n\n" +
		"```ruby\n" +
		"site.update!(api_log_collection: false)\n" +
		"get \"/api_request_logs\"\n" +
		"expect(response.body).to include(\"Collection is disabled\") # fails: the table is empty\n" +
		"```\n\n" +
		"**Fix**\n\n" +
		"Show a note above the table while collection is off, or hide the page. This is the author's call."
	return QuestionCard{TaskKey: "PR-12345", Title: "API request logs", Kind: "feature", Asked: cardQuestionNow.Add(-10 * 60e9),
		Revision: 3, Needless: true, Cursor: -1, After: "the local review goes on",
		Questions: []CardQuestion{{Text: stopQuestionTitle, Context: context, Recommended: -1,
			Why: "no recommendation: it is the product's call, which the ticket leaves open",
			Options: []CardOption{{Label: "change it", Means: "the writer changes the code as the finding asks"},
				{Label: "keep it", Means: "the code stays as it is, and the finding is no defect"}, {Label: "Type your own answer", Own: true}}}}}
}

// The question card draws the whole finding as text: its title once (the
// question), its place on a line of its own, no markdown marks, the
// reproduction indented as code, and every line through the Fix, where the
// card cut the context after two lines.
func TestTheQuestionCardDrawsTheWholeFindingAsText(t *testing.T) {
	frame := ansi.Strip(drawQuestion(fixtureStopQuestion())(100, 0, true, IconsUnicode))
	if n := strings.Count(frame, stopQuestionTitle); n != 1 {
		t.Errorf("the title is drawn %d times, want once:\n%s", n, frame)
	}
	if strings.Contains(frame, "**") || strings.Contains(frame, "```") {
		t.Errorf("raw markdown on the card:\n%s", frame)
	}
	for _, want := range []string{
		"\n app/controllers/api_request_logs_controller.rb:12\n",
		"no logging at all.",
		"\n   site.update!(api_log_collection: false)\n",
		"Show a note above the table while collection is off, or hide the page.",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("the card lacks %q:\n%s", want, frame)
		}
	}
}

// The card's text drops markdown's marks, never what code holds: a code
// span keeps its __ and ** (`__init__`), as a fenced block's lines do, a __
// between two letters stays, and a line that starts with "#" and a word
// ("#123 is open") is text, where a heading's "## " goes. Mutant: today's
// (every ** and __, and every leading #, dropped).
func TestTheCardsTextKeepsWhatCodeHoldsAndANumberSign(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"a code span", "Call `__init__` once and keep `a ** b`: **this** reads plain.", "Call `__init__` once and keep `a ** b`: this reads plain."},
		{"a double-backtick span", "Read ``x__y` `` and __this__.", "Read ``x__y` `` and this."},
		{"a code block", "```python\ndef __init__(self, **kwargs):\n```", "  def __init__(self, **kwargs):"},
		{"a number sign", "#123 is open, and #7 too.", "#123 is open, and #7 too."},
		{"a heading", "## Fix\n\nShow a note.", "Fix\n\nShow a note."},
		{"a word's underscores", "Keep snake__case and __bold__ apart.", "Keep snake__case and bold apart."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(readableLines(tc.in, 200), "\n"); got != tc.want {
				t.Errorf("readableLines(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// On a pane too short for the whole question its text scrolls: a line says
// how many lines are below and that pgdn reads on, the card's keys name it,
// the options stay in view, and pgdn's scroll brings the Fix into view
// with a line saying what is above.
func TestALongQuestionScrollsOnAShortPane(t *testing.T) {
	c := fixtureStopQuestion()
	frame := ansi.Strip(drawQuestion(c)(100, 16, true, IconsUnicode))
	for _, want := range []string{"more lines below · pgdn reads on", "pgdn pgup read on", "1  change it", "2  keep it"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the short card lacks %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "or hide the page.") {
		t.Errorf("the Fix is in view before any scroll:\n%s", frame)
	}
	c.scroll = 40
	frame = ansi.Strip(drawQuestion(c)(100, 16, true, IconsUnicode))
	for _, want := range []string{"lines above · pgup", "or hide the page.", "1  change it"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the scrolled card lacks %q:\n%s", want, frame)
		}
	}
	if n := len(strings.Split(frame, "\n")); n != 16 {
		t.Errorf("%d lines, want 16", n)
	}
}

// pgdn scrolls the question card's text, pgup scrolls it back, and the
// next question starts at its top.
func TestPgdnScrollsTheQuestionCard(t *testing.T) {
	h := testFactory(t, 100, 40)
	h.open("PR-12345")
	h.press("pgdown")
	if h.m.q.scroll == 0 {
		t.Fatal("pgdn scrolled nothing")
	}
	h.press("pgup", "pgup")
	if h.m.q.scroll != 0 {
		t.Errorf("scroll %d after pgup, want 0", h.m.q.scroll)
	}
}

// The header names what goes on after the answer at the task's stage: at
// the local review "the local review goes on", never "coding starts",
// which only a gate before coding says (the factory's default words).
func TestTheQuestionCardSaysWhatGoesOnAfterTheAnswer(t *testing.T) {
	frame := ansi.Strip(drawQuestion(fixtureStopQuestion())(100, 0, true, IconsUnicode))
	if !strings.Contains(frame, "the local review goes on after this answer") || strings.Contains(frame, "coding starts") {
		t.Errorf("the header reads:\n%s", strings.SplitN(frame, "\n", 3)[1])
	}
	c := fixtureStopQuestion()
	c.After = ""
	if frame := ansi.Strip(drawQuestion(c)(100, 0, true, IconsUnicode)); !strings.Contains(frame, "coding starts after this answer") {
		t.Errorf("the default header reads:\n%s", strings.SplitN(frame, "\n", 3)[1])
	}
}

// A question with no recommendation says why once: a reason that starts
// with "no recommendation:" itself is not said twice.
func TestNoRecommendationSaysItsReasonOnce(t *testing.T) {
	frame := ansi.Strip(drawQuestion(fixtureStopQuestion())(100, 0, true, IconsUnicode))
	if !strings.Contains(frame, "no recommendation: it is the product's call, which the ticket leaves open") ||
		strings.Contains(frame, "no recommendation: no recommendation") {
		t.Errorf("the recommendation line:\n%s", frame)
	}
}

// While a role forms a recommendation the card says so in place of "no
// recommendation", and the question takes an answer meanwhile.
func TestTheCardSaysARecommendationIsForming(t *testing.T) {
	c := fixtureStopQuestion()
	c.Questions[0].Forming = "fx-judge, up to 10 minutes"
	frame := ansi.Strip(drawQuestion(c)(100, 0, true, IconsUnicode))
	if !strings.Contains(frame, "recommendation: forming (fx-judge, up to 10 minutes)") || strings.Contains(frame, "no recommendation") ||
		!strings.Contains(frame, "1-3 pick") {
		t.Errorf("the forming card:\n%s", frame)
	}
}
