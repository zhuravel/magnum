package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// Only a check that still runs before the next card keeps a question
// ordinary: a qa stage after the PR body counts for a repository that has
// QA, not for one without it, whose stage is skipped, nor once QA or the
// review passed the head, which it does not look at again.
func TestACheckThatDoesNotRunAgainLeavesTheQuestionHoldingThePush(t *testing.T) {
	const head = "abc1234abc1234abc1234abc1234abc1234abcd"
	qa := &config.FactoryQA{When: "bin/user-facing", URL: "http://app.example.localhost:{port}", Ready: "/up"}
	for name, tc := range map[string]struct {
		check string // the stage between the PR body and the card
		qa    *config.FactoryQA
		file  string // what the check left in the task's directory
		text  string
		want  string
	}{
		"QA still to run":                 {check: "qa", qa: qa, want: registry.QuestionOrdinary},
		"QA skipped":                      {check: "qa", want: pushHold},
		"QA passed the head":              {check: "qa", qa: qa, file: qaSummaryFile, text: `{"version": 1, "head": "` + head + `", "outcome": "clean"}`, want: pushHold},
		"QA passed another head":          {check: "qa", qa: qa, file: qaSummaryFile, text: `{"version": 1, "head": "0", "outcome": "clean"}`, want: registry.QuestionOrdinary},
		"the review still to run":         {check: "local_review", want: registry.QuestionOrdinary},
		"the review of the head":          {check: "local_review", file: reviewSummaryFile, text: `{"exit": "clean", "head": "` + head + `"}`, want: pushHold},
		"a review that cannot be read":    {check: "local_review", file: reviewSummaryFile, text: "not json", want: pushHold},
		"the review of another head":      {check: "local_review", file: reviewSummaryFile, text: `{"exit": "clean", "head": "0"}`, want: registry.QuestionOrdinary},
		"a check only after the decision": {want: pushHold},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.buttonsOn()
			h.cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", QA: tc.qa}}
			kind := h.cfg.Factory.Kinds["feature"]
			by := map[string]config.FactoryStage{}
			for _, st := range kind.Stages {
				by[st.Name] = st
			}
			kind.Stages = []config.FactoryStage{by["coding"], by["pr_body"]}
			if tc.check != "" {
				kind.Stages = append(kind.Stages, by[tc.check])
			}
			kind.Stages = append(kind.Stages, by["ready"], by["publish"], by["local_review"])
			h.cfg.Factory.Kinds["feature"] = kind
			task := h.kindTask("PR-12668", "feature", "pr_body")
			h.moveTo(task.ID, registry.TaskActive, "pr_body", func(u *registry.TaskUpdate) { u.Set("head_sha", head) })
			if tc.file != "" {
				h.taskFile(task.ID, tc.file, tc.text)
			}
			if err := h.e.storeBatch(h.ctx, h.reload(task.ID), []registry.Question{h.e.questionOf(task, whenQuestion, "fx-judge", stopsRecord{})}, "a test"); err != nil {
				t.Fatal(err)
			}
			q := h.newestQuestions(task.ID)[0]
			if q.Kind != tc.want {
				t.Errorf("the question is %q, want %q", q.Kind, tc.want)
			}
			if _, err := h.e.answerRequest(h.ctx, click(q, "click", q.Options[0].Label)); (err != nil) != (tc.want == pushHold) {
				t.Errorf("a click: %v", err)
			}
		})
	}
}

// A restart right after a click's answer was stored, longer than a request
// lives, loses nothing: the answer reaches answers.md, your inputs hold it
// once, and the task goes on, also when the buttons were turned off since.
// A click whose answer was not stored expires as before.
func TestAStoredClickIsFinishedHoweverLongTheRestartTook(t *testing.T) {
	for name, down := range map[string]time.Duration{"a short restart": time.Minute, "a long one": requestTTL + time.Minute} {
		t.Run(name, func(t *testing.T) {
			h, qs := slackTask(t, "PR-12669", whenQuestion)
			p := click(qs[0], "click", qs[0].Options[0].Label)
			id, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, p)
			if err != nil {
				t.Fatal(err)
			}
			o, err := h.e.slackOffer(h.ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.reg.TakeOffer(h.ctx, o); err != nil {
				t.Fatal(err)
			}
			h.cfg.Buttons = config.Buttons{}
			h.clock.Add(down)
			h.restart()
			h.tick()
			q, err := h.reg.RequestByID(h.ctx, id)
			if err != nil || q.State != registry.RequestDone || !strings.Contains(q.Result, "1 answer; it goes on") {
				t.Errorf("the request is %s %q (%v), want it done", q.State, q.Result, err)
			}
			if md := h.readTaskFile(qs[0].TaskID, answersFile); !strings.Contains(md, qs[0].Options[0].Label) {
				t.Errorf("answers.md\n%s\nwant the answer", md)
			}
			if got := h.reload(qs[0].TaskID); got.State != registry.TaskActive {
				t.Errorf("the task is %s waiting %q, want it at work", got.State, got.WaitsWhat)
			}
			if ins := h.answerInputs(qs[0].TaskID); len(ins) != 1 || ins[0].Surface != SurfaceSlack || ins[0].Text != o.Answer ||
				ins[0].Role != qs[0].RaisedBy || ins[0].Stage != "questions" || ins[0].Class == "" {
				t.Errorf("inputs %+v, want the click's one", ins)
			}
		})
	}
	h, qs := slackTask(t, "PR-12670", whenQuestion)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, click(qs[0], "click", qs[0].Options[0].Label))
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Add(requestTTL + time.Minute)
	h.tick()
	if q, err := h.reg.RequestByID(h.ctx, id); err != nil || !Expired(q.Result) || h.newestQuestions(qs[0].TaskID)[0].State != registry.QuestionOpen {
		t.Errorf("an old click with no answer stored is %s %q (%v), want it expired", q.State, q.Result, err)
	}
}

// The audit event of a click says which request it was and how it ended,
// never the words of an answer; the request keeps them for the clicker,
// with a Slack token masked.
func TestTheEventOfAClickHoldsNoWords(t *testing.T) {
	h, qs := slackTask(t, "PR-12671", whenQuestion, offQuestion)
	const app = "xapp-1-A00000000-0000000000000-abcdef0123456789"
	h.mustAnswer(AnswerPayload{TaskID: qs[0].TaskID, Revision: 1, Answers: map[int]string{0: "Tell the bakery on Main Street " + app}})
	lost := h.sendAnswers(click(qs[0], "late", qs[0].Options[0].Label))
	if !strings.Contains(lost.Result, "the bakery on Main Street") || strings.Contains(lost.Result, app) {
		t.Errorf("the clicker hears %q, want the answer that stands without its token", lost.Result)
	}
	won := h.mustAnswer(typed(qs[1], "words", "Only the florist on High Street"))
	evs := h.eventTexts(0, "request")
	for _, words := range []string{"bakery", "florist", "xapp", qs[0].Options[0].Label} {
		if slices.ContainsFunc(evs, func(s string) bool { return strings.Contains(s, words) }) {
			t.Errorf("events %q hold %q", evs, words)
		}
	}
	for id, end := range map[int64]string{lost.ID: "refused", won.ID: "answered"} {
		if want := clickEvent(id, end); !slices.Contains(evs, want) {
			t.Errorf("events %q, want %q", evs, want)
		}
	}
}

// An answer you gave in magnum to an ordinary question is no verdict on a
// later finding of the same title either: the finding is asked for itself.
// A row from before the kinds is read by its words, as before.
func TestAnOrdinaryAnswerInMagnumIsNoVerdictOnAFinding(t *testing.T) {
	for name, tc := range map[string]struct {
		kind  string
		reads bool
	}{"ordinary": {registry.QuestionOrdinary, false}, "holding the push": {pushHold, false}, "asked of someone": {registry.QuestionAsked, false},
		"a finding": {registry.QuestionFinding, true}, "from before the kinds": {"", true}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			task := h.kindTask("PR-12672", "feature", "local_review")
			if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{withKind(toQuestion(whenQuestion, "fx-writer"), tc.kind)}); err != nil {
				t.Fatal(err)
			}
			if err := h.reg.AnswerBatch(h.ctx, task.ID, 1, map[int]string{0: "Only paid orders"}); err != nil {
				t.Fatal(err)
			}
			got, err := h.e.answeredQuestions(h.ctx, h.reload(task.ID))
			if _, read := got[QuestionKey(whenQuestion.Text)]; err != nil || read != tc.reads {
				t.Errorf("the review reads %v (%v), want the answer read: %t", got, err, tc.reads)
			}
			h.taskFile(task.ID, "questions-local_review.json", questionsJSON(t, whenQuestion))
			if asked, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil || asked == tc.reads {
				t.Errorf("the finding was asked: %t (%v), want %t", asked, err, !tc.reads)
			}
		})
	}
}

// A question of an agent's file is asked once, whatever its answered row
// became: one that held the push, or that you asked of someone, is not asked
// again as the file is read again.
func TestAnAnsweredQuestionIsNotAskedAgainForItsKind(t *testing.T) {
	for _, kind := range []string{registry.QuestionOrdinary, pushHold, registry.QuestionAsked, registry.QuestionFinding, ""} {
		h := newHarness(t)
		task := h.kindTask("PR-12673", "feature", "coding")
		if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{withKind(toQuestion(whenQuestion, "fx-writer"), kind)}); err != nil {
			t.Fatal(err)
		}
		if err := h.reg.AnswerBatch(h.ctx, task.ID, 1, map[int]string{0: "Only paid orders"}); err != nil {
			t.Fatal(err)
		}
		h.taskFile(task.ID, "questions-fx-writer.json", questionsJSON(t, whenQuestion))
		if asked, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil || asked {
			t.Errorf("answered as %q: asked again: %t (%v)", kind, asked, err)
		}
	}
}

// A stop asked in the words of an open question that holds the push, or that
// you asked of someone, is decided by your answer to it.
func TestAStopInTheWordsOfAHeldQuestionIsDecided(t *testing.T) {
	for _, kind := range []string{registry.QuestionOrdinary, pushHold, registry.QuestionAsked} {
		h := newHarness(t)
		task := h.task("PR-12674", registry.TaskActive, "coding")
		sq := lostQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it exits")
		if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{withKind(sq.q, kind)}); err != nil {
			t.Fatal(err)
		}
		if err := h.e.askStop(h.ctx, h.reload(task.ID), sq); err != nil {
			t.Fatal(err)
		}
		if qs := h.newestQuestions(task.ID); len(qs) != 1 || qs[0].Kind != registry.QuestionStop {
			t.Errorf("from %q: questions %+v, want the one, a stop now", kind, qs)
		}
	}
}

// A batch from the screen or the CLI that loses to a click is refused whole,
// also when it says what the click said: it is no replay of its own.
func TestABatchThatLostToAClickIsRefusedWhole(t *testing.T) {
	h, qs := slackTask(t, "PR-12675", whenQuestion, offQuestion)
	h.mustAnswer(click(qs[0], "click", qs[0].Options[0].Label))
	batch := AnswerPayload{TaskID: qs[0].TaskID, Revision: 1, Answers: map[int]string{0: qs[0].Options[0].Label, 1: qs[1].Options[0].Label}}
	if q := h.sendAnswers(batch); q.State != registry.RequestFailed || !strings.Contains(q.Result, "answered already") {
		t.Errorf("the batch is %s %q, want it refused", q.State, q.Result)
	}
	if got := h.newestQuestions(qs[0].TaskID)[1]; got.State != registry.QuestionOpen {
		t.Errorf("the other question is %s, want it open", got.State)
	}
	batch.Answers = map[int]string{1: qs[1].Options[0].Label}
	h.mustAnswer(batch)
	h.mustAnswer(batch) // its own replay, after a restart
}
