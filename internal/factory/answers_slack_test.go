package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// The ids of the tests' Slack workspace and user.
const slackTeam, slackUser = "T0000000000", "U0000000000"

// buttonsOn turns answers from Slack on for the tests' user.
func (h *harness) buttonsOn() {
	h.cfg.Buttons = config.Buttons{Enabled: true, SlackTeam: slackTeam, SlackUser: slackUser}
}

// click is the click receipt of the tests' user on the button of question q
// with option, its label.
func click(q registry.Question, receipt, option string) AnswerPayload {
	return AnswerPayload{TaskID: q.TaskID, Revision: q.Revision, Answers: map[int]string{q.Index: option}, Surface: SurfaceSlack,
		Receipt: receipt, By: &AnswerBy{Team: slackTeam, User: slackUser},
		Expect: &AnswerExpect{TaskID: q.TaskID, Revision: q.Revision, Question: q.Index, TextHash: registry.QuestionTextHash(q.Text),
			Option: option}}
}

// typed is click with words typed into the form instead of an option.
func typed(q registry.Question, receipt, words string) AnswerPayload {
	p := click(q, receipt, words)
	p.Expect.Option, p.Expect.Words = "", words
	return p
}

// slackTask is a task that waits on qs, with answers from Slack on, and its
// questions as asked.
func slackTask(t *testing.T, key string, qs ...QuestionFile) (*harness, []registry.Question) {
	t.Helper()
	h := newHarness(t)
	h.buttonsOn()
	task := h.gateTask(key, "feature", qs...)
	h.tick()
	asked := h.newestQuestions(task.ID)
	return h, asked
}

// refusedClick sends p and fails the test unless it is refused with words
// and leaves the questions of its task as they were.
func (h *harness) refusedClick(p AnswerPayload, words string) {
	h.t.Helper()
	before := h.newestQuestions(p.TaskID)
	q := h.sendAnswers(p)
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, words) {
		h.t.Errorf("the click is %s: %q, want it refused with %q", q.State, q.Result, words)
	}
	for i, x := range h.newestQuestions(p.TaskID) {
		if x.State != before[i].State || x.Answer != before[i].Answer {
			h.t.Errorf("question %d is %s (%q) after a refused click, want %s (%q)", i, x.State, x.Answer, before[i].State, before[i].Answer)
		}
	}
	if h.reload(p.TaskID).State == registry.TaskStopped {
		h.t.Error("a refused click stopped the task")
	}
}

// A question an agent raised is ordinary, and a click on its option, or your
// words in the form, answers it as an answer in magnum does: answers.md, your
// input, and the task goes on.
func TestAClickInSlackAnswersAnOrdinaryQuestion(t *testing.T) {
	h, qs := slackTask(t, "PR-12642", whenQuestion, offQuestion)
	for _, q := range qs {
		if q.Kind != registry.QuestionOrdinary || q.Options[0].Effect != registry.OptionText || q.Options[1].Effect != registry.OptionText {
			t.Fatalf("question %d is %q with options %+v, want ordinary with text options", q.Index, q.Kind, q.Options)
		}
	}
	id := qs[0].TaskID
	first := h.mustAnswer(click(qs[0], "click-1", qs[0].Options[0].Label))
	if string(first.Payload) != "{}" {
		t.Errorf("the request keeps the payload %s, want your words gone", first.Payload)
	}
	if !strings.Contains(first.Result, "1 answer") || !strings.Contains(first.Result, "1 question before coding") {
		t.Errorf("the first click's result %q, want what it did and what is left", first.Result)
	}
	h.mustAnswer(typed(qs[1], "click-2", "Only on the paid plans"))
	if got := h.newestQuestions(id); got[0].AnsweredVia != registry.AnsweredViaSlack || got[1].Answer != "Only on the paid plans" {
		t.Errorf("questions %+v, want both answered from Slack", got)
	}
	if md := h.readTaskFile(id, answersFile); !strings.Contains(md, "Only on the paid plans") || !strings.Contains(md, qs[0].Options[0].Label) {
		t.Errorf("answers.md\n%s\nwant both answers", md)
	}
	if ins := h.answerInputs(id); len(ins) != 2 || ins[0].Surface != SurfaceSlack {
		t.Errorf("inputs %+v, want the two answers, from Slack", ins)
	}
	if got := h.reload(id); got.State != registry.TaskActive {
		t.Errorf("the task is %s waiting %q, want it at work", got.State, got.WaitsWhat)
	}
}

// Of two clicks, and of a click and an answer in magnum, the first one
// answers; the other hears the answer that stands.
func TestALateClickHearsTheAnswerThatStands(t *testing.T) {
	h, qs := slackTask(t, "PR-12643", whenQuestion, offQuestion)
	late := func(p AnswerPayload, want string) {
		t.Helper()
		h.refusedClick(p, alreadyAnsweredPrefix)
		reqs, err := h.reg.RecentRequests(h.ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := AlreadyAnswered(reqs[0].Result); !ok || got != want {
			t.Errorf("AlreadyAnswered(%q) = %q, %v; want %q", reqs[0].Result, got, ok, want)
		}
	}
	for _, p := range []AnswerPayload{click(qs[0], "a", qs[0].Options[0].Label), click(qs[0], "b", qs[0].Options[1].Label)} {
		if _, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, p); err != nil { // both before one tick
			t.Fatal(err)
		}
	}
	h.tick()
	if got := h.newestQuestions(qs[0].TaskID)[0]; got.Answer != qs[0].Options[0].Label {
		t.Fatalf("the question's answer is %q, want the first click's", got.Answer)
	}
	late(click(qs[0], "b", qs[0].Options[1].Label), qs[0].Options[0].Label)
	h.mustAnswer(AnswerPayload{TaskID: qs[1].TaskID, Revision: 1, Answers: map[int]string{1: `With "quotes"`}})
	late(click(qs[1], "c", qs[1].Options[0].Label), `With "quotes"`)
	if _, ok := AlreadyAnswered("the questions changed at 10:00, nothing was sent"); ok {
		t.Error("another refusal reads as already answered")
	}
}

// A click made for a revision that newer questions replaced sends nothing,
// and the question, carried over, keeps its kind for a new button.
func TestAClickForReplacedQuestionsIsRefusedAndTheCarriedOneStaysOrdinary(t *testing.T) {
	h, qs := slackTask(t, "PR-12644", whenQuestion)
	id := qs[0].TaskID
	h.taskFile(id, "questions-fx-critic.json", questionsJSON(t, whoQuestion))
	if _, err := h.e.askQuestions(h.ctx, h.reload(id), true); err != nil {
		t.Fatal(err)
	}
	now := h.newestQuestions(id)
	if len(now) != 2 || now[0].Revision != 2 {
		t.Fatalf("questions %+v, want the first carried into revision 2", now)
	}
	h.refusedClick(click(qs[0], "old", qs[0].Options[0].Label), "the questions changed at")
	if now[0].Kind != registry.QuestionOrdinary || now[0].Options[0].Effect != registry.OptionText {
		t.Fatalf("the carried question is %q with %+v, want it still ordinary", now[0].Kind, now[0].Options)
	}
	h.mustAnswer(click(now[0], "new", now[0].Options[0].Label))
}

// The same click again, after a restart and once its request's words are
// gone, gets its first result and does nothing.
func TestAClickSentAgainAfterARestartGetsItsFirstResult(t *testing.T) {
	h, qs := slackTask(t, "PR-12645", whenQuestion, offQuestion)
	p := click(qs[0], "click", qs[0].Options[0].Label)
	first := h.mustAnswer(p)
	h.mustAnswer(click(qs[1], "other", qs[1].Options[0].Label))
	h.restart()
	if again := h.mustAnswer(p); again.Result != first.Result {
		t.Errorf("the click again says %q, want its first result %q", again.Result, first.Result)
	}
	if ins := h.answerInputs(qs[0].TaskID); len(ins) != 2 {
		t.Errorf("%d answer inputs, want 2: a click sent again is no input", len(ins))
	}
	reused := click(qs[1], "click", qs[1].Options[0].Label)
	if again := h.mustAnswer(reused); again.Result != first.Result {
		t.Errorf("the receipt with another question says %q, want its first result %q", again.Result, first.Result)
	}
	if _, err := h.e.answerRequest(h.ctx, reused); err == nil || !strings.Contains(err.Error(), "this click answered another question before") {
		t.Errorf("the receipt on another question: %v, want it refused", err)
	}
}

// A click the daemon refused never acts later: sent again, once its words
// are gone and what refused it is over, it gets its refusal. A new click
// answers.
func TestARefusedClickSentAgainStaysRefused(t *testing.T) {
	h, qs := slackTask(t, "PR-12650", whenQuestion)
	h.cfg.Buttons = config.Buttons{}
	p := click(qs[0], "click", qs[0].Options[0].Label)
	h.refusedClick(p, "are off")
	h.buttonsOn()
	h.restart()
	h.refusedClick(p, "are off")
	h.mustAnswer(click(qs[0], "another click", qs[0].Options[0].Label))
}

// A restart right after a click's answer was stored loses nothing: the
// request, run again, writes answers.md and lets the task go on.
func TestAClickCutByARestartFinishesWhenItComesAgain(t *testing.T) {
	h, qs := slackTask(t, "PR-12646", whenQuestion)
	p := click(qs[0], "click", qs[0].Options[0].Label)
	o, err := h.e.slackOffer(h.ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, first, err := h.reg.TakeOffer(h.ctx, o); err != nil || !first {
		t.Fatalf("take the offer: %v, %v", first, err)
	}
	h.restart()
	if q := h.mustAnswer(p); !strings.Contains(q.Result, "1 answer; it goes on") {
		t.Errorf("the click again says %q, want what it did", q.Result)
	}
	if md := h.readTaskFile(qs[0].TaskID, answersFile); !strings.Contains(md, qs[0].Options[0].Label) {
		t.Errorf("answers.md\n%s\nwant the answer", md)
	}
	if got := h.reload(qs[0].TaskID); got.State != registry.TaskActive {
		t.Errorf("the task is %s waiting %q, want it at work", got.State, got.WaitsWhat)
	}
}

// Another user, another workspace, a click while the buttons are off, and one
// that does not say exactly what it answers are refused before anything
// happens.
func TestAClickIsRefusedUnlessItIsYoursAndSaysWhatItAnswers(t *testing.T) {
	h, qs := slackTask(t, "PR-12647", whenQuestion, offQuestion)
	for name, tc := range map[string]struct {
		change func(p *AnswerPayload)
		words  string
	}{
		"another user":      {func(p *AnswerPayload) { p.By.User = "U0000000001" }, "only the Slack user"},
		"another workspace": {func(p *AnswerPayload) { p.By.Team = "T0000000001" }, "only the Slack user"},
		"no user":           {func(p *AnswerPayload) { p.By = nil }, "names its receipt"},
		"no receipt":        {func(p *AnswerPayload) { p.Receipt = "" }, "names its receipt"},
		"no expectation":    {func(p *AnswerPayload) { p.Expect = nil }, "names its receipt"},
		"no hash":           {func(p *AnswerPayload) { p.Expect.TextHash = "" }, "names its receipt"},
		"another hash":      {func(p *AnswerPayload) { p.Expect.TextHash = "0" }, "the questions changed at"},
		"another task":      {func(p *AnswerPayload) { p.Expect.TaskID++ }, "not the one its button was made for"},
		"another revision":  {func(p *AnswerPayload) { p.Expect.Revision++ }, "not the one its button was made for"},
		"another question":  {func(p *AnswerPayload) { p.Expect.Question = 1 }, "not the one its button was made for"},
		"another answer":    {func(p *AnswerPayload) { p.Answers[0] = "drop" }, "not the one its button was made for"},
		"two questions":     {func(p *AnswerPayload) { p.Answers[1] = "yes" }, "answers one question"},
		"a flag beside it":  {func(p *AnswerPayload) { p.Needless = map[int]string{1: "obvious"} }, "answers one question"},
		"option and words":  {func(p *AnswerPayload) { p.Expect.Words = "too" }, "one of the two"},
		"no such option":    {func(p *AnswerPayload) { p.Answers[0], p.Expect.Option = "Never", "Never" }, "the questions changed at"},
		"blank words": {func(p *AnswerPayload) { p.Answers[0], p.Expect.Option, p.Expect.Words = " ", "", " " },
			"blank"},
		"not from Slack": {func(p *AnswerPayload) { p.Surface = "cli" }, "come with the surface slack alone"},
	} {
		p := click(qs[0], "click: "+name, qs[0].Options[0].Label)
		tc.change(&p)
		t.Log(name)
		h.refusedClick(p, tc.words)
	}
	for receipt, off := range map[string]config.Buttons{"none": {}, "ids alone": {SlackTeam: slackTeam, SlackUser: slackUser}} {
		h.cfg.Buttons = off
		h.refusedClick(click(qs[0], receipt, qs[0].Options[0].Label), "are off")
	}
	h.buttonsOn()
	h.mustAnswer(click(qs[0], "click", qs[0].Options[0].Label))
}

// Words that some reader of answers takes as a decision are refused from the
// form and from an option an agent gave such a label, on an ordinary
// question too; words that only look near one are an answer.
func TestWordsThatDecideAreRefusedFromSlack(t *testing.T) {
	words := []string{"ask:rev-ann", " ASK: rev-ann why?", "drop", "Drop.", optionDrop, "skip", optionSkip, "accept", optionAccept, "longer",
		optionLonger + ": 40m", "run it, bound 40m", "writer", optionWriter, "without", optionNoBase, "start", optionStart, "fresh", optionFresh,
		optionDirection, optionDirection + ": read the seeds", optionPutBack, changeIt, "Keep it"}
	for _, w := range words {
		if effect := wordsEffect(w); effect == registry.OptionText || effect == "" {
			t.Errorf("%q has the effect %q, want a decision", w, effect)
		}
	}
	for _, w := range []string{"Skip the header on small screens", "Drop the second column", "ask the merchant first", "Yes", "PR-12345", "40m",
		"Keep it as short as the coupon's"} {
		if effect := wordsEffect(w); effect != registry.OptionText {
			t.Errorf("%q has the effect %q, want an answer in words", w, effect)
		}
	}
	h, qs := slackTask(t, "PR-12648", fileQuestion("What about the old column?", -1, "drop", "Rename the column"))
	if qs[0].Kind != registry.QuestionOrdinary || qs[0].Options[0].Effect != decideDrop {
		t.Fatalf("the question is %q with options %+v, want ordinary with a drop that is no text", qs[0].Kind, qs[0].Options)
	}
	h.refusedClick(click(qs[0], "a", "drop"), "decide more than an answer")
	for _, w := range words {
		h.refusedClick(typed(qs[0], "b: "+w, w), "decide more than an answer")
	}
	h.mustAnswer(click(qs[0], "c", "Rename the column"))
}

// decisions are tasks that wait on one question of each kind that decides,
// asked as the factory asks it.
func decisions(t *testing.T) map[string]func() (*harness, registry.Question) {
	t.Helper()
	stop := func(sq stopQuestion) (*harness, registry.Question) {
		h := newHarness(t)
		task := h.task("PR-12649", registry.TaskActive, "coding")
		if err := h.e.askStop(h.ctx, task, sq); err != nil {
			t.Fatal(err)
		}
		return h, h.newestQuestions(task.ID)[0]
	}
	gate := func(kind, stage string, files map[string]string) (*harness, registry.Question) {
		h := newHarness(t)
		task := h.kindTask("PR-12649", kind, stage)
		for name, text := range files {
			h.taskFile(task.ID, name, text)
		}
		h.tick()
		return h, h.newestQuestions(task.ID)[0]
	}
	attempt := registry.Attempt{ID: "a1", Stage: "coding", N: 1}
	notReproduced := reportWith("Proof", "## Proof\nReproduced: no.\n")
	return map[string]func() (*harness, registry.Question){
		"a check's fault": func() (*harness, registry.Question) {
			return stop(faultQuestion(checkFault{key: "precheck.specs", what: "did not end", head: "abc1234", bound: time.Minute}))
		},
		"the base run": func() (*harness, registry.Question) {
			return stop(faultQuestion(checkFault{key: specsBaseKey, what: "did not end", head: "abc1234", bound: time.Minute}))
		},
		"a fix stop": func() (*harness, registry.Question) {
			r := &stageRole{runAs: config.Role{Name: "fx-writer"}, role: config.Role{Name: "fx-writer"}}
			return stop(fixQuestion(attempt, r, &endProblem{file: precheckFile, why: "1 spec fails", check: "precheck.specs", failures: []string{"x"}}, fixBudget{}))
		},
		"a lost pane": func() (*harness, registry.Question) { return stop(lostQuestion(attempt, "fx-writer", "it exits")) },
		"a loop":      func() (*harness, registry.Question) { return stop(loopQuestion(attempt, "fx-writer", "it loops")) },
		"a round's leftovers": func() (*harness, registry.Question) {
			return stop(leftQuestion(registry.Task{Branch: "b"}, registry.Cycle{N: 1, HeadBefore: "abc1234"}, 1, roundLeftovers{}, leftAsk{doubt: "you typed"}))
		},
		"the factory's reproduction question": func() (*harness, registry.Question) {
			return gate("bug", "reproduction", map[string]string{reportFile: notReproduced})
		},
		"the judge's reproduction question": func() (*harness, registry.Question) {
			return gate("bug", "questions", map[string]string{reportFile: notReproduced, questionsFile: reproQuestion})
		},
		"intake's": func() (*harness, registry.Question) {
			h := newHarness(t)
			task := h.task("PR-12649", registry.TaskActive, "questions")
			h.e.storeWhichIssue(h.ctx, task, "remind advocates", nil, nil)
			return h, h.newestQuestions(task.ID)[0]
		},
		"a finding of the local review": func() (*harness, registry.Question) {
			r := newReviewRig(t, result(refundQuestion))
			task, _ := r.reviewTask("PR-12649")
			r.run(5, func() bool { return !isLive(r.reload(task.ID)) })
			return r.harness, r.newestQuestions(task.ID)[0]
		},
		"one asked of someone": func() (*harness, registry.Question) {
			h, qs := slackTask(t, "PR-12649", whenQuestion)
			h.mustAnswer(AnswerPayload{TaskID: qs[0].TaskID, Revision: 1, Answers: map[int]string{0: "ask:rev-ann"}})
			return h, h.newestQuestions(qs[0].TaskID)[0]
		},
	}
}

// Every question whose answer decides something is of that kind from the
// moment it is asked, none of the factory's own options is plain text, and
// neither a button nor the form answers it.
func TestAQuestionThatDecidesTakesNoAnswerFromSlack(t *testing.T) {
	want := map[string]string{"a check's fault": registry.QuestionFault, "the base run": registry.QuestionFault, "a fix stop": registry.QuestionStop,
		"a lost pane": registry.QuestionStop, "a loop": registry.QuestionStop, "a round's leftovers": registry.QuestionStop,
		"the factory's reproduction question": registry.QuestionReproduction, "the judge's reproduction question": registry.QuestionReproduction,
		"intake's": registry.QuestionIntake, "a finding of the local review": registry.QuestionFinding,
		"one asked of someone": registry.QuestionAsked}
	for name, ask := range decisions(t) {
		t.Run(name, func(t *testing.T) {
			h, q := ask()
			h.t = t
			h.buttonsOn()
			if q.Kind != want[name] || q.State != registry.QuestionOpen {
				t.Fatalf("the question is %q, %s; want it open and %q", q.Kind, q.State, want[name])
			}
			for _, o := range q.Options {
				if q.Kind != registry.QuestionAsked && (o.Effect == registry.OptionText || o.Effect == "") {
					t.Errorf("option %q has the effect %q, want what it decides", o.Label, o.Effect)
				}
				p := click(q, "click", o.Label)
				if _, err := h.e.answerRequest(h.ctx, p); err == nil {
					t.Errorf("a button took the option %q", o.Label)
				}
				o := registry.AnswerOffer{Receipt: "click", TaskID: q.TaskID, Revision: q.Revision, Index: q.Index, Answer: o.Label,
					TextHash: registry.QuestionTextHash(q.Text), Option: true}
				if _, _, err := h.reg.TakeOffer(h.ctx, o); err == nil {
					t.Errorf("the registry took the option %q", o.Answer)
				}
			}
			if _, err := h.e.answerRequest(h.ctx, typed(q, "form", "The merchant has two currencies")); err == nil {
				t.Error("the form answered it")
			} else if !strings.Contains(err.Error(), "this answer is a decision: answer in magnum") {
				t.Errorf("the form got %q, want it sent to magnum", err)
			}
			if got := h.newestQuestions(q.TaskID)[0]; got.State != registry.QuestionOpen {
				t.Errorf("the question is %s, want it open", got.State)
			}
		})
	}
}

// An agent's questions file cannot say what its question is or does: the
// keys it adds change nothing, and a question that offers the reproduction
// question's options is that question, whoever asks it.
func TestAnAgentsFileCannotMakeItsQuestionOrdinary(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12650", "feature", "questions")
	h.taskFile(task.ID, reportFile, goodReport)
	h.taskFile(task.ID, acceptanceFile, goodAcceptance)
	h.taskFile(task.ID, questionsFile, `[{"text":"How does it go on?","kind":"ordinary","Kind":"ordinary","raised_by":"fx-judge","options":[
		{"label":"give a hint","effect":"text","Effect":"text"},{"label":"take the other cause"},{"label":"try Docker or a staging"},
		{"label":"drop","effect":"text","Effect":"text"}]},
		{"text":"Which one?","kind":"stop","options":[{"label":"ask:rev-ann","effect":"text"},{"label":"This one","effect":"drop"}]}]`)
	h.tick()
	qs := h.newestQuestions(task.ID)
	if len(qs) != 2 {
		t.Fatalf("questions %+v, want both", qs)
	}
	if qs[0].Kind != registry.QuestionReproduction || qs[0].Options[3].Effect != decideDrop {
		t.Errorf("the first is %q with options %+v, want the reproduction question with its drop", qs[0].Kind, qs[0].Options)
	}
	if qs[1].Kind != registry.QuestionOrdinary || qs[1].Options[0].Effect != effectAsk || qs[1].Options[1].Effect != registry.OptionText {
		t.Errorf("the second is %q with options %+v, want ordinary, an ask and a text", qs[1].Kind, qs[1].Options)
	}
}

// A finding whose title is the text of an ordinary question answered from
// Slack is not dismissed by that answer: it is asked for itself, as a
// finding, and your answer in magnum is its verdict.
func TestAFindingWithTheTitleOfAQuestionAnsweredInSlackIsAskedForItself(t *testing.T) {
	r := newReviewRig(t, result(refundQuestion), result())
	r.buttonsOn()
	task, _ := r.reviewTask("PR-12651")
	ordinary := withKind(registry.Question{Text: refundQuestion.Title, Options: whenQuestion.Options, Recommended: -1, RaisedBy: "fx-judge"},
		registry.QuestionOrdinary)
	if err := r.reg.ReplaceQuestions(r.ctx, task.ID, 1, []registry.Question{ordinary}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.answerRequest(r.ctx, typed(r.newestQuestions(task.ID)[0], "click", "Only refunds of this month")); err != nil {
		t.Fatal(err)
	}
	r.run(8, func() bool { return !isLive(r.reload(task.ID)) || r.reload(task.ID).Stage != "local_review" })
	got := r.reload(task.ID)
	qs := r.newestQuestions(task.ID)
	if got.State != registry.TaskNeedsYou || got.QuestionRev != 2 || len(qs) != 1 || qs[0].State != registry.QuestionOpen ||
		qs[0].Kind != registry.QuestionFinding {
		t.Fatalf("task %s at %s, revision %d, questions %+v; want the finding asked, open", got.State, got.Stage, got.QuestionRev, qs)
	}
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 2, Answers: map[int]string{0: keepIt}})
	if verdicts, err := r.e.answeredQuestions(r.ctx, got); err != nil || verdicts[QuestionKey(refundQuestion.Title)] != keepIt {
		t.Errorf("the findings' verdicts are %q, %v; want your answer in magnum", verdicts, err)
	}
	if got := r.reload(task.ID); got.QuestionRev != 2 {
		t.Errorf("questions at revision %d after your answer, want the finding asked once", got.QuestionRev)
	}
}

// A finding, or a stop, asked in the words of an ordinary question that is
// still open is not asked twice: the open question becomes that decision and
// takes no answer from Slack.
func TestAnOpenQuestionInADecisionsWordsBecomesThatDecision(t *testing.T) {
	for _, kind := range []string{registry.QuestionFinding, registry.QuestionStop} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			h.buttonsOn()
			task := h.kindTask("PR-12652", "feature", "local_review")
			sq := loopQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it loops")
			q := withKind(registry.Question{Text: sq.q.Text, Options: whenQuestion.Options, Recommended: -1, RaisedBy: "fx-judge"},
				registry.QuestionOrdinary)
			if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{q}); err != nil {
				t.Fatal(err)
			}
			if kind == registry.QuestionStop {
				if err := h.e.askStop(h.ctx, h.reload(task.ID), sq); err != nil {
					t.Fatal(err)
				}
			} else {
				h.taskFile(task.ID, roleQuestionsFile("local_review"), questionsJSON(t, reviewQuestion(ReviewItem{Title: q.Text}, 1, 1)))
				if _, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil {
					t.Fatal(err)
				}
			}
			got := h.newestQuestions(task.ID)
			if len(got) != 1 || got[0].Revision != 1 || got[0].Kind != kind {
				t.Fatalf("questions %+v, want the one question, now %s", got, kind)
			}
			if _, err := h.e.answerRequest(h.ctx, click(got[0], "click", got[0].Options[0].Label)); err == nil {
				t.Error("a click answered it")
			}
		})
	}
}

// An answer from Slack to an ordinary question is no answer to a stop in the
// same words that was asked in the same second.
func TestAStopIsNotDecidedByAnAnswerFromSlack(t *testing.T) {
	h := newHarness(t)
	h.buttonsOn()
	task := h.task("PR-12653", registry.TaskActive, "coding")
	sq := lostQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it exits")
	q := withKind(registry.Question{Text: sq.q.Text, Options: whenQuestion.Options, Recommended: -1, RaisedBy: "fx-judge"}, registry.QuestionOrdinary)
	if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{q}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.answerRequest(h.ctx, typed(h.newestQuestions(task.ID)[0], "click", "Look at the seeds")); err != nil {
		t.Fatal(err)
	}
	sq.ask.Text, sq.ask.Asked = sq.q.Text, h.clock.Now() // recorded, and a restart came before its question was stored
	if err := writeStops(h.layout.FactoryTaskDir(task.ID), stopsRecord{Asks: []stopAsk{sq.ask}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.decideStops(h.ctx, h.reload(task.ID)); err != nil {
		t.Fatal(err)
	}
	rec, err := readStops(h.layout.FactoryTaskDir(task.ID))
	if err != nil || len(rec.Asks) != 1 || rec.Asks[0].Decision != "" {
		t.Errorf("stops %+v, %v; want the stop undecided", rec, err)
	}
}
