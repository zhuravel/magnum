package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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
	mustContain(t, h.view(), "#4602 · call 1 of 2", "Coupon rounding · left 25m ago · claude-fix starts after your y",
		"P2   Colliding records publish another record's settings", "app/models/merger.rb:287 · claude-fix: not fixed",
		"THE AUTHOR'S CALL · pick one", "1  (a) decide a renamed record as a whole", "2  (b) keep field choices, show every conflicting setting",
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
	mustContain(t, h.view(), "PR-12360 · the fixer left you a call", "P1   ", "app/a.rb:9")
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

// replyWords are replies as the fake records them.
func replyWords(replies []CallReply) string {
	parts := make([]string, len(replies))
	for i, r := range replies {
		parts[i] = fmt.Sprintf("%d=%s", r.Thread, r.Text)
	}
	return strings.Join(parts, " | ")
}

func (a *fakeFactoryActions) FixDecidePlan(_ context.Context, ref string, replies []CallReply) (ActionResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.callPlans = append(a.callPlans, ref+" "+replyWords(replies))
	if a.callPlanErr != nil {
		return ActionResult{Text: a.callPlanErr.Error()}, a.callPlanErr
	}
	res := ActionResult{Text: "dry run", Ask: cmp.Or(a.callAsk, "Reply in 2 threads as zhuravel, then start fixing talkable#4602?")}
	if a.callBind != nil {
		b := *a.callBind
		res.Decide = &b
	}
	return res, nil
}

func (a *fakeFactoryActions) FixDecide(_ context.Context, ref string, replies []CallReply, asked *DecideAsked) (ActionResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	call := ref + " " + replyWords(replies)
	if asked != nil {
		call += fmt.Sprintf(" bound %s %s %s %v %s", asked.Ref, asked.Kind, asked.Head, asked.Threads, asked.At.UTC().Format(time.RFC3339))
	}
	a.callPosts = append(a.callPosts, call)
	if a.callPostErr != nil {
		return ActionResult{}, a.callPostErr
	}
	return ActionResult{Text: fmt.Sprintf("replied in %d threads as zhuravel", len(replies))}, nil
}

// callCalls are the plans and the posts of call cards' replies.
func (a *fakeFactoryActions) callCalls() (plans, posts []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.callPlans), slices.Clone(a.callPosts)
}

// wantCalls checks the plans and the posts the screen asked for.
func (h *factoryHarness) wantCalls(plans, posts []string) {
	h.t.Helper()
	gotPlans, gotPosts := h.act.callCalls()
	if !slices.Equal(gotPlans, plans) || !slices.Equal(gotPosts, posts) {
		h.t.Errorf("plans %q and posts %q, want %q and %q", gotPlans, gotPosts, plans, posts)
	}
}

// The replies of #4602's card as the tests answer it: the author's call's
// option (b), and won't fix with a reason.
const callReplies4602 = "example/talkable#4602 4322458360=(b) keep field choices, show every conflicting setting | " +
	"4322458400=Won't fix: no migration here"

// toCallsRecap answers #4602's two calls from home: its recap.
func (h *factoryHarness) toCallsRecap() {
	h.t.Helper()
	h.open("#4602")
	h.press("2", "2")
	h.typeText("no migration here")
	h.press("enter")
	if h.m.view != fvRecap {
		h.t.Fatalf("view %v, want the recap:\n%s", h.m.view, h.view())
	}
}

// factoryDecideAsked is the factory's plan of #4602's replies.
var factoryDecideAsked = DecideAsked{Ref: "example/talkable#4602", Kind: "fix_decide", Head: "a1b2c3d4e5f6",
	Threads: []int64{4322458360, 4322458400}, At: factoryNow.Add(-time.Minute)}

// boundPost is #4602's replies as the fake records them bound to the
// factory's plan.
func boundPost() string {
	return callReplies4602 + " bound example/talkable#4602 fix_decide a1b2c3d4e5f6 [4322458360 4322458400] " +
		factoryDecideAsked.At.UTC().Format(time.RFC3339)
}

// On the recap of the calls enter asks the PR's daemon for its plan (a
// dry run, "Plan your replies on #4602"), whose words go up as the y/N; n
// posts nothing, and y posts the same replies in the same order, bound to
// the factory's plan as it came.
func TestEnterOnTheCallsRecapPlansAndYPostsTheRepliesBoundToThePlan(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.act.callBind = &factoryDecideAsked
	h.act.callAsk = "Reply in 2 threads as zhuravel, then queue a fix of magnum's review on example/talkable#4602 at a1b2c3d (cycle 1 of 3)?"
	h.toCallsRecap()
	h.press("enter")
	mustContain(t, h.view(), "Reply in 2 threads as zhuravel, then queue a fix", "y/N")
	h.wantCalls([]string{callReplies4602}, nil)
	h.press("n")
	h.wantCalls([]string{callReplies4602}, nil)
	h.press("enter", "y")
	h.wantCalls([]string{callReplies4602, callReplies4602}, []string{boundPost()})
	mustContain(t, h.view(), "replied in 2 threads as zhuravel")
}

// The replies posted leave the batch and the card: off a walk, home; on a
// walk, the next card that needs you.
func TestTheRepliesPostedLeaveTheCallCardAndTheWalkGoesOn(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.press("a") // PR-12360's call card, the oldest
	h.press("1")
	h.typeText("keep the old key")
	h.press("enter", "enter", "y")
	if h.m.view != fvQuestion || h.m.task != -72 {
		t.Fatalf("after the post: view %v of %d, want the walk on #4602's call card", h.m.view, h.m.task)
	}
	if h.m.batches[3] != nil {
		t.Errorf("the posted replies stay in the batch: %+v", h.m.batches[3])
	}

	h2, _ := testCalls(t, 140, 40)
	h2.toCallsRecap()
	h2.press("enter", "y")
	if h2.m.view != fvHome || h2.m.batches[-72] != nil {
		t.Errorf("after the post: view %v, batch %+v; want home and no batch", h2.m.view, h2.m.batches[-72])
	}
}

// A refused post keeps the replies on the recap, with the refusal in the
// footer: nothing was posted, so nothing leaves.
func TestARefusedDecideKeepsTheRepliesOnTheRecap(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.act.callPostErr = errors.New("example/talkable#4602: the fixer left you no call in thread 4322458400; nothing was posted")
	h.toCallsRecap()
	h.press("enter", "y")
	if h.m.view != fvRecap || h.m.task != -72 {
		t.Fatalf("after a refusal: view %v of %d, want the recap", h.m.view, h.m.task)
	}
	c, _ := h.m.questionCard()
	if answers, _ := h.m.batchOf(c); len(answers) != 2 {
		t.Errorf("the batch %v, want both replies kept", answers)
	}
	mustContain(t, h.view(), "failed: example/talkable#4602: the fixer left you no call in thread 4322458400", "(b) keep field choices",
		"Won't fix: no migration here")
}

// startCallsPlan presses enter on #4602's recap and gives back the plan's
// command without running it: its answer comes when the test runs it.
func (h *factoryHarness) startCallsPlan() tea.Cmd {
	h.t.Helper()
	h.toCallsRecap()
	next, cmd := h.m.Update(keyMsg("enter"))
	h.m = next.(factoryModel)
	if h.m.bar.busy == "" {
		h.t.Fatalf("enter started no plan:\n%s", h.view())
	}
	return cmd
}

// A plan that answers away from the recap (here: after esc to home) is
// held, and the rule says enter on its recap asks; enter there puts it up
// without a second plan, and its y posts and leaves the card, as at once.
// A plan of replies you changed since never goes up, not even on the
// recap, and enter plans the replies anew, whether you were back on the
// recap or still on a call when it answered.
func TestAPlanThatAnswersAwayFromTheRecapIsHeldForEnterThere(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.act.callBind = &factoryDecideAsked
	plan := h.startCallsPlan()
	h.press("esc", "esc")
	h.run(plan)
	if h.m.view != fvHome || h.m.bar.asking != nil {
		t.Fatalf("view %v asking %+v, want home with the plan held", h.m.view, h.m.bar.asking)
	}
	h.expireNote()
	mustContain(t, h.view(), "plan of #4602 ready: enter on its recap asks")
	h.open("#4602")
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	mustNotContain(t, h.view(), "y/N")
	h.press("enter")
	mustContain(t, h.view(), "y/N")
	h.press("y")
	h.wantCalls([]string{callReplies4602}, []string{boundPost()})
	if h.m.view != fvHome || h.m.batches[-72] != nil {
		t.Errorf("after the post: view %v, batch %+v; want home and no batch", h.m.view, h.m.batches[-72])
	}

	for name, back := range map[string]bool{"back on the recap": true, "still on the call": false} {
		h2, _ := testCalls(t, 140, 40)
		plan = h2.startCallsPlan()
		h2.press("1") // to the first call: its reply changes while the plan runs
		if back {
			h2.press("1") // option (a): the recap again, before the plan answers
		}
		h2.run(plan)
		if !back {
			h2.press("1")
		}
		if h2.m.view != fvRecap || h2.m.bar.asking != nil {
			t.Fatalf("%s: view %v asking %+v, want the recap with the old plan held", name, h2.m.view, h2.m.bar.asking)
		}
		h2.press("enter")
		plans, _ := h2.act.callCalls()
		if len(plans) != 2 || !strings.Contains(plans[1], "4322458360=(a) decide a renamed record as a whole") {
			t.Errorf("%s: plans %q, want the changed replies planned anew", name, plans)
		}
	}
}

// A plan of the factory's binds its y to it for ten minutes: one that old
// posts nothing, and the footer says so.
func TestADecidePlanTenMinutesOldPostsNothing(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.act.callBind = &factoryDecideAsked
	h.toCallsRecap()
	h.press("enter")
	mustContain(t, h.view(), "y/N")
	h.clock.add(heldPlanFor)
	h.press("y")
	h.wantCalls([]string{callReplies4602}, nil)
	mustContain(t, h.view(), "taken down, the plan waited 10 min")
}

// Magnum's plan binds nothing: a y on magnum's PR after its plan was held
// and raised on the recap posts the same replies, unbound, as `magnum fix
// --decide` on a terminal; magnum's own refusals guard it.
func TestAMagnumPRsYAfterAHeldPlanPostsTheSameRepliesUnbound(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	plan := h.startCallsPlan()
	h.press("esc", "esc")
	h.run(plan)
	h.open("#4602")
	h.press("enter", "y")
	h.wantCalls([]string{callReplies4602}, []string{callReplies4602})
}

func (a *fakeFactoryActions) FixDone(_ context.Context, ref, seen string) (ActionResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dones = append(a.dones, ref+" seen "+seen)
	return ActionResult{Text: ref + " is back to reviewed: you did what the fixer left"}, nil
}

// donesOf are FixDone's calls.
func (a *fakeFactoryActions) donesOf() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.dones)
}

// calledFacts makes every PR row of the calls' screen carry magnum's
// facts of it: needs attention for the fixer's calls, at a1b2c3d, with the
// digest of the attention the screen read.
func calledFacts(d *FactoryData) {
	for i, r := range d.Rows {
		if r.PR != nil {
			pr := *r.PR
			pr.Facts = &FactoryPRFacts{State: "needs_attention", GHState: "OPEN", Head: "a1b2c3d4e5f6", Reviewed: "a1b2c3d4e5f6",
				AttentionKind: "fix", AttentionSum: "5e5e5e5e"}
			d.Rows[i].PR = &pr
		}
	}
}

// testCalledFacts is testCalls with magnum's facts of every PR read.
func testCalledFacts(t *testing.T) *factoryHarness {
	t.Helper()
	h, _ := testCalls(t, 140, 40)
	h.src.change(calledFacts)
	h.press("ctrl+r")
	return h
}

// d on home's row with a PR asks the board's question and, on y, sends
// `magnum fix --done` with the digest of the attention the row showed.
func TestDOnAPRRowAsksTheBoardsDoneQuestionAndSendsTheAttentionYouSaw(t *testing.T) {
	h := testCalledFacts(t)
	h.press("g")
	h.selectRow("#4602")
	h.press("d")
	mustContain(t, h.view(), "Mark what the fixer left on #4602 done: back to reviewed at a1b2c3d, no review runs? y/N")
	h.press("n")
	if got := h.act.donesOf(); len(got) != 0 {
		t.Fatalf("n sent %q", got)
	}
	h.press("d", "y")
	if got := h.act.donesOf(); !slices.Equal(got, []string{"example/talkable#4602 seen 5e5e5e5e"}) {
		t.Errorf("d sent %q, want the attention the row showed", got)
	}
}

// d on home's row of a PR whose factory loop kept an attention that
// magnum's row does not hold (an ineligible PR of a manual repository)
// asks y/N, as the board's d does, instead of refusing it as needing
// nothing of you: the question names the kept attention whole (it wraps),
// and y sends its digest (the facts' AttentionSum, which the screen's
// source makes of it) as the attention you saw. Mutant: today's
// fixDoneRefusal.
func TestDOnAPRRowWithAnAttentionTheFactoryKeptAsksWithItsWords(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		for i, r := range d.Rows {
			if r.PR != nil {
				pr := *r.PR
				pr.KeptAttention = "fix: the fixer of the loop on example/talkable#4602 failed (its run ended with no report)"
				pr.Facts = &FactoryPRFacts{State: "ineligible", GHState: "OPEN", Head: "a1b2c3d4e5f6", AttentionSum: "7b7b7b7b"}
				d.Rows[i].PR = &pr
			}
		}
	})
	h.press("ctrl+r", "g")
	h.selectRow("#4602")
	h.press("d")
	const ask = "Mark what the fixer's loop left on #4602 done (fix: the fixer of the loop on example/talkable#4602 failed (its run " +
		"ended with no report)): the factory lifts the attention it kept, no review runs?"
	if got := h.m.bar.question(); got != ask || !h.m.bar.asksWrapped() {
		t.Fatalf("d asked %q (wrapped %v), want %q, wrapped", got, h.m.bar.asksWrapped(), ask)
	}
	h.press("y")
	if got := h.act.donesOf(); !slices.Equal(got, []string{"example/talkable#4602 seen 7b7b7b7b"}) {
		t.Errorf("d sent %q, want the kept attention's digest", got)
	}
}

// d on a call card and on its recap marks the calls done on GitHub: its
// replies not posted are dropped and the card leaves. On a typed reply d
// is a letter: "done bad" stays your words, and nothing is asked.
func TestDOnACallCardMarksTheCallsDoneAndLeavesTheCard(t *testing.T) {
	h := testCalledFacts(t)
	h.open("#4602")
	h.press("1", "1")
	h.typeText("done bad")
	if h.m.bar.asking != nil {
		t.Fatalf("typing d asked %q", h.m.bar.question())
	}
	h.press("enter")
	c, _ := h.m.questionCard()
	if c.Questions[1].Answer != "done bad" || h.m.view != fvRecap {
		t.Fatalf("the typed reply %q (view %v), want your words on the recap", c.Questions[1].Answer, h.m.view)
	}
	h.press("d")
	mustContain(t, h.view(), "Mark what the fixer left on #4602 done: back to reviewed at a1b2c3d, no review runs?")
	h.press("y")
	if got := h.act.donesOf(); !slices.Equal(got, []string{"example/talkable#4602 seen 5e5e5e5e"}) {
		t.Errorf("d sent %q", got)
	}
	if h.m.view != fvHome || h.m.batches[-72] != nil {
		t.Errorf("after d: view %v, batch %+v; want home and the replies dropped", h.m.view, h.m.batches[-72])
	}

	h2 := testCalledFacts(t)
	h2.press("a") // a walk: PR-12360's card first
	h2.press("d", "y")
	if h2.m.view != fvQuestion || h2.m.task != -72 {
		t.Errorf("after d on a walk: view %v of %d, want the next card", h2.m.view, h2.m.task)
	}
}

// A task's card keeps d for its diff, PR or not: d marks nothing done there.
func TestDOnATasksCardStillOpensItsDiff(t *testing.T) {
	h := testCalledFacts(t)
	h.act.diffCmd = exec.Command("true")
	h.m.view, h.m.task = fvTask, 3 // PR-12360's task card
	h.press("d")
	if got := h.act.donesOf(); len(got) != 0 || h.m.bar.asking != nil {
		t.Errorf("d on a task's card sent %q, asked %q", got, h.m.bar.question())
	}
	h.act.mu.Lock()
	diffs := slices.Clone(h.act.diffs)
	h.act.mu.Unlock()
	if !slices.Equal(diffs, []int64{3}) {
		t.Errorf("d opened the diffs of %v, want PR-12360's", diffs)
	}
}

// d refuses, in the board's words, a PR that needs you for another reason
// than the fixer's calls, or none: nothing is asked or sent.
func TestDRefusesAPRThatNeedsYouForAnotherReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*FactoryPRFacts)
		want string
	}{
		{"another attention", func(f *FactoryPRFacts) { f.AttentionKind = "blocked" },
			"#4602 needs attention for blocked, not for what the fixer left you"},
		{"no attention", func(f *FactoryPRFacts) { f.State, f.AttentionKind = "reviewed", "" },
			"#4602 does not need you (reviewed): the fixer left you nothing to mark done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := testCalledFacts(t)
			h.src.change(func(d *FactoryData) {
				for i, r := range d.Rows {
					if r.Key == "#4602" {
						pr := *r.PR
						f := *pr.Facts
						tc.edit(&f)
						pr.Facts = &f
						d.Rows[i].PR = &pr
					}
				}
			})
			h.press("ctrl+r", "g")
			h.selectRow("#4602")
			h.press("d")
			mustContain(t, h.view(), tc.want)
			if h.m.bar.asking != nil || len(h.act.donesOf()) != 0 {
				t.Errorf("asked %q, sent %q", h.m.bar.question(), h.act.donesOf())
			}
		})
	}
}

// Without magnum's record of the PR read, d says so and asks nothing: the
// digest of the attention you saw is not known, and the command refuses
// every d without it.
func TestDWithoutMagnumsRecordOfThePRSaysSoAndAsksNothing(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.press("g")
	h.selectRow("#4602")
	h.press("d")
	mustContain(t, h.view(), "magnum's record of #4602 is not read: ctrl+r reads it again")
	if h.m.bar.asking != nil || len(h.act.donesOf()) != 0 {
		t.Errorf("asked %q, sent %q", h.m.bar.question(), h.act.donesOf())
	}
}
