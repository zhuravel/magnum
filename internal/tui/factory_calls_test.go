package tui

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The call card's tests: your PR #4602 and the published task PR-12360,
// whose fixers left you decision calls (factory.ScreenData's call cards),
// beside the PR #4603 that waits on your merge.

// callsReport is the fixer's report the call cards' rows name.
const callsReport = "/home/op/.local/share/magnum/reviews/example/talkable/4602/a1b2c3d00000/claude-fix.md"

// callOptions are a call's options after the fixer's: your words, won't fix.
var callOwnOptions = []CardOption{{Label: "Type your own answer", Own: true}, {Label: "Won't fix (say why)", Own: true, Lead: "Won't fix: "}}

// fixtureCallCard is your PR #4602's call card: an author's call naming two
// options (the design's sketch) and a finding the fixer declined.
func fixtureCallCard() QuestionCard {
	url := "https://github.com/example/talkable/pull/4602#discussion_r"
	return QuestionCard{TaskKey: "#4602", Title: "Coupon rounding", Asked: factoryNow.Add(-25 * time.Minute), Revision: 7,
		Calls: &CardCalls{Ref: "example/talkable#4602", Fixer: "claude-fix"}, Cursor: -1,
		Questions: []CardQuestion{
			{Text: "Colliding records publish another record's settings", Thread: 4322458360, URL: url + "4322458360",
				Place: "P2 app/models/merger.rb:287", Recommended: -1,
				Context: "claude-fix: not fixed. The author's call: (a) decide a renamed record as a whole, or (b) keep field choices, " +
					"show every conflicting setting?",
				Options: append([]CardOption{{Label: "(a) decide a renamed record as a whole"},
					{Label: "(b) keep field choices, show every conflicting setting"}}, callOwnOptions...)},
			{Text: "magnum's P2 at app/models/merger.rb:301", Thread: 4322458400, URL: url + "4322458400",
				Place: "P2 app/models/merger.rb:301", Recommended: -1,
				Context: "claude-fix: not fixed. it needs a migration this PR does not have", Options: slices.Clone(callOwnOptions)},
		}}
}

// callsData is the screen's data with the call cards: #4602's two calls,
// PR-12360's one (older), and #4603's merge.
func callsData() FactoryData {
	now := factoryNow
	task := fixtureCallCard()
	task.TaskKey, task.Title, task.Revision = "PR-12360", "Merge records", 9
	task.Calls = &CardCalls{Ref: "example/talkable#4560", Fixer: "claude-fix"}
	task.Questions = []CardQuestion{{Text: "Colliding records publish another record's settings", Thread: 4100,
		URL: "https://github.com/example/talkable/pull/4560#discussion_r4100", Place: "P1 app/a.rb:9", Recommended: -1,
		Options: slices.Clone(callOwnOptions)}}
	own := fixtureCallCard()
	rows := []FactoryRow{
		{ID: 3, Key: "PR-12360", GitHub: "#4560", Title: "Merge records", Group: GroupNeedsYou, Mark: MarkNeedsYou,
			WaitsOn: []WaitsOn{{Who: WaitsOnYou, What: "P1 app/a.rb:9: not fixed.", OnYou: true}}, Move: "enter answers its call",
			MoveShort: "enter call", Since: factoryAgo(now, 30*time.Minute), PR: &FactoryPR{Ref: "example/talkable#4560"}},
		{ID: -72, Key: "#4602", GitHub: "#4602", Title: "Coupon rounding", Group: GroupNeedsYou, Mark: MarkNeedsYou,
			WaitsOn: []WaitsOn{{Who: WaitsOnYou, What: "P2 app/models/merger.rb:287: not fixed. The author's call · 1 more", OnYou: true}},
			Move:    "enter answers its 2 calls", MoveShort: "enter calls", Since: factoryAgo(now, 25*time.Minute),
			PR: &FactoryPR{Ref: "example/talkable#4602"}},
		{ID: -73, Key: "#4603", GitHub: "#4603", Title: "Referral export column order", Group: GroupNeedsYou, Mark: MarkNeedsYou,
			WaitsOn: []WaitsOn{{Who: WaitsOnYou, What: "approved, merge is yours", OnYou: true}}, Move: "merge #4603 on GitHub",
			Since: factoryAgo(now, 5*time.Minute), PR: &FactoryPR{Ref: "example/talkable#4603"}},
	}
	cards := map[int64]FactoryCards{
		3:   {Task: TaskCard{Key: "PR-12360", Title: "Merge records", FixReport: callsReport}, Question: &task},
		-72: {Task: TaskCard{Key: "#4602", Title: "Coupon rounding", FixReport: callsReport}, Question: &own},
		-73: {Task: TaskCard{Key: "#4603", Title: "Referral export column order"}},
	}
	return FactoryData{Repos: []string{"example/talkable"}, Rows: rows, Cards: cards, Decisions: 3}
}

// testCalls is the screen at w x h over callsData, its pager recorded.
func testCalls(t *testing.T, w, h int) (*factoryHarness, *[]string) {
	t.Helper()
	hs := testFactory(t, w, h)
	hs.src.change(func(d *FactoryData) { *d = callsData() })
	hs.press("ctrl+r")
	var opened []string
	hs.m.pager = func(_ context.Context, path string) *exec.Cmd {
		opened = append(opened, path)
		return exec.Command("true")
	}
	return hs, &opened
}

// enter on your PR's row whose fixer left you calls opens its call card
// (not the PR's card): the first call, its place, the fixer's words and
// options, and home offers enter as the answer.
func TestEnterOnAPRRowWithCallsOpensItsCallCard(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.press("g")
	h.selectRow("#4602")
	mustContain(t, h.view(), "enter answer")
	h.press("enter")
	if h.m.view != fvQuestion || h.m.task != -72 {
		t.Fatalf("enter opened view %v of %d, want #4602's call card", h.m.view, h.m.task)
	}
	mustContain(t, h.view(), "#4602 · call 1 of 2 · P2 app/models/merger.rb:287", "Coupon rounding · left 25m ago · claude-fix starts after your y",
		"Colliding records publish another record's settings", "claude-fix: not fixed. The author's call",
		"1  (a) decide a renamed record as a whole", "2  (b) keep field choices, show every conflicting setting",
		"3  Type your own answer", "4  Won't fix (say why)", "b thread", "e claude-fix.md", "d done on GitHub")
	mustNotContain(t, h.view(), "recommended", "no recommendation", "needless")
}

// a walks the cards that need you oldest first, the call cards with them:
// PR-12360's (30 minutes), then #4602's, then #4603's PR card.
func TestTheWalkOpensCallCardsOldestFirst(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.press("a")
	if h.m.view != fvQuestion || h.m.task != 3 {
		t.Fatalf("a opened view %v of %d, want PR-12360's call card", h.m.view, h.m.task)
	}
	mustContain(t, h.view(), "PR-12360 · the fixer left you a call · P1 app/a.rb:9")
	h.m.walked[3] = true
	h.m.walkOn(3)
	if h.m.view != fvQuestion || h.m.task != -72 {
		t.Fatalf("the walk went on to view %v of %d, want #4602's call card", h.m.view, h.m.task)
	}
}

// A digit picks the fixer's option, nothing is sent, and the recap shows
// the reply exactly as it will be posted: the option's label as drawn, its
// first letter kept, with no tag.
func TestADigitOnACallCardPicksTheFixersOptionAsTheReply(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.open("#4602")
	h.press("2")
	if h.m.view != fvQuestion || h.m.q.cur != 1 {
		t.Fatalf("after 2: view %v, call %d; want the next call", h.m.view, h.m.q.cur)
	}
	h.press("2")
	mustContain(t, h.view(), "Why won't you fix it · enter takes it · esc drops it")
	h.typeText("no migration here")
	h.press("enter")
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	v := h.view()
	mustContain(t, v, "#4602 · your replies", "Coupon rounding · nothing is posted yet", "(b) keep field choices, show every conflicting setting",
		"Won't fix: no migration here", "When you send: 2 replies go out as you in their threads, and claude-fix builds them",
		"enter plans the post")
	mustNotContain(t, v, "recommended", "your answer", "y/N")
	if n := h.act.calls(); n != 0 {
		t.Errorf("%d requests before any y", n)
	}
}

// Won't fix asks why and the reply starts "Won't fix: "; your own words are
// the reply as typed.
func TestWontFixAsksWhyAndTheReplyStartsWithWontFix(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.open("#4602")
	h.press("4")
	if !h.m.q.typing {
		t.Fatal("won't fix asks for nothing typed")
	}
	mustContain(t, h.view(), "Why won't you fix it · enter takes it · esc drops it")
	h.typeText("the old key is gone")
	h.press("enter")
	c, _ := h.m.questionCard()
	if got := c.Questions[0].Answer; got != "Won't fix: the old key is gone" {
		t.Errorf("the reply %q, want it led by Won't fix", got)
	}
}

func TestYourOwnWordsAreTheReplyAsTyped(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.open("#4602")
	h.press("3")
	mustContain(t, h.view(), "Your reply · enter takes it · esc drops it")
	h.typeText("Decide it as a whole, bed")
	h.press("enter")
	c, _ := h.m.questionCard()
	if got := c.Questions[0].Answer; got != "Decide it as a whole, bed" {
		t.Errorf("the reply %q, want your words as typed", got)
	}
	if got := h.act.opened(); len(got) != 0 || len(h.execs) != 0 {
		t.Errorf("typing b and e opened %q (%d pagers), want nothing", got, len(h.execs))
	}
}

// b opens the call's thread in the browser, asking nothing; e opens the
// fixer's report in the pager, on the call card and on its recap. A task's
// question card has neither.
func TestBOnACallOpensItsThreadAndEItsFixersReport(t *testing.T) {
	h, opened := testCalls(t, 140, 40)
	h.open("#4602")
	h.press("j", "b")
	if got := h.act.opened(); !slices.Equal(got, []string{"https://github.com/example/talkable/pull/4602#discussion_r4322458360"}) {
		t.Errorf("b opened %q, want the first call's thread", got)
	}
	mustNotContain(t, h.view(), "y/N")
	h.press("e")
	h.press("1", "2")
	h.typeText("no")
	h.press("enter")
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	h.press("e")
	if want := []string{callsReport, callsReport}; !slices.Equal(*opened, want) {
		t.Errorf("e opened %q, want the fixer's report on the card and its recap", *opened)
	}

	t2 := testFactory(t, 140, 40) // a task's questions: no thread, and no report though its task has one
	t2.src.change(func(d *FactoryData) {
		c := d.Cards[2]
		c.Task.FixReport = callsReport
		d.Cards[2] = c
	})
	t2.press("ctrl+r")
	t2.open("PR-12345")
	t2.press("b", "e")
	if got := t2.act.opened(); len(got) != 0 || len(t2.execs) != 0 {
		t.Errorf("a task's question card opened %q and %d pagers", got, len(t2.execs))
	}
}

// The recap of the calls asks nothing by itself (a task's recap puts its
// y/N up at once): its y/N is the daemon's plan's, which enter asks for.
func TestTheRecapOfCallsAsksNothingByItself(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.open("PR-12360")
	h.press("1")
	h.typeText("keep it")
	h.press("enter")
	if h.m.view != fvRecap || h.m.bar.asking != nil {
		t.Fatalf("view %v asking %+v, want the recap asking nothing", h.m.view, h.m.bar.asking)
	}
	mustNotContain(t, h.view(), "y/N", "Send 1 answer")
	h.press("y")
	if n := h.act.calls(); n != 0 {
		t.Errorf("y on the recap sent %d requests", n)
	}
}

// Two calls with one text keep their own replies: the batch keeps a call's
// reply by its thread.
func TestTwoCallsWithOneTextKeepTheirOwnReplies(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		c := *d.Cards[-72].Question
		c.Questions = slices.Clone(c.Questions)
		c.Questions[1].Text = c.Questions[0].Text
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &c}
	})
	h.press("ctrl+r")
	h.open("#4602")
	h.press("1", "1")
	h.typeText("my own")
	h.press("enter")
	c, _ := h.m.questionCard()
	if a, b := c.Questions[0].Answer, c.Questions[1].Answer; a != "(a) decide a renamed record as a whole" || b != "my own" {
		t.Errorf("the replies %q and %q, want each call's own", a, b)
	}
	answers, _ := h.m.batchOf(c)
	if len(answers) != 2 {
		t.Errorf("the batch %v, want two replies", answers)
	}
}

// An option's reply is its label as the card draws it: a control
// character the fixer's words carried is not in the reply.
func TestAnOptionsReplyIsPostedAsDrawn(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		c := *d.Cards[-72].Question
		c.Questions = slices.Clone(c.Questions)
		c.Questions[0].Options = slices.Clone(c.Questions[0].Options)
		c.Questions[0].Options[0].Label = "(a) decide\x1b[31m a renamed\x07 record"
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &c}
	})
	h.press("ctrl+r")
	h.open("#4602")
	h.press("1")
	c, _ := h.m.questionCard()
	want := cleanText("(a) decide\x1b[31m a renamed\x07 record")
	if got := c.Questions[0].Answer; got != want || strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("the reply %q, want the label as drawn %q", got, want)
	}
	mustContain(t, h.view(), want)
}

// A new parse on the same head and threads gives the card a new revision:
// a picked option whose label changed is dropped, your own words stay.
func TestANewLabelDropsAPickedOption(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.open("#4602")
	h.press("1", "1")
	h.typeText("mine")
	h.press("enter")
	h.src.change(func(d *FactoryData) {
		c := *d.Cards[-72].Question
		c.Revision = 8
		c.Questions = slices.Clone(c.Questions)
		c.Questions[0].Options = slices.Clone(c.Questions[0].Options)
		c.Questions[0].Options[0].Label = "(a) decide the renamed record as one"
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &c}
	})
	h.press("ctrl+r")
	c, _ := h.m.questionCard()
	if c.Questions[0].Answer != "" || c.Questions[1].Answer != "mine" {
		t.Errorf("the replies %q and %q, want the relabelled pick dropped and your words kept", c.Questions[0].Answer, c.Questions[1].Answer)
	}
}

// cleanQuestionCard carries the call card's parts: its PR and fixer, each
// call's thread, link and place, and an own option's lead.
func TestCleaningACallCardKeepsItsParts(t *testing.T) {
	c := cleanQuestionCard(fixtureCallCard())
	q := c.Questions[0]
	if c.Calls == nil || *c.Calls != (CardCalls{Ref: "example/talkable#4602", Fixer: "claude-fix"}) || q.Thread != 4322458360 ||
		q.URL == "" || q.Place != "P2 app/models/merger.rb:287" || q.Options[3].Lead != "Won't fix: " {
		t.Errorf("the cleaned card lost a part: %+v %+v", c.Calls, q)
	}
}

// The call card and its recap, at 100 and 140 columns.
func TestCallCardFrames(t *testing.T) {
	checkCardGolden(t, "calls", drawQuestion(fixtureCallCard()))
	r := fixtureCallCard()
	r.Questions[0].Answer = "(b) keep field choices, show every conflicting setting"
	r.Questions[1].Answer = "Won't fix: the rename keeps the old key, so no migration is needed"
	checkCardGolden(t, "calls-recap", drawRecap(r))
	for _, w := range factoryWidths(40) {
		for name, d := range map[string]cardDraw{"card": drawQuestion(fixtureCallCard()), "recap": drawRecap(r)} {
			for i, l := range strings.Split(plainCard(d, w), "\n") {
				if ansi.StringWidth(l) > w {
					t.Errorf("%s at %d: line %d is %d cells wide", name, w, i+1, ansi.StringWidth(l))
				}
			}
		}
	}
}
