package factory

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// Only a round of the local review that is certain to run before the next
// card keeps a question ordinary: the stage is ahead and the task had no
// round yet. QA never does, since it may find nothing to test, and a review
// that ran once may pass the stage without another round.
func TestOnlyAReviewCertainToRunLiftsTheHoldOfThePush(t *testing.T) {
	for name, tc := range map[string]struct {
		check string // the stage between the PR body and the card
		ran   bool   // a round of the review ran
		want  string
	}{
		"QA ahead":                        {check: "qa", want: pushHold},
		"the review still to run":         {check: "local_review", want: registry.QuestionOrdinary},
		"the review ran":                  {check: "local_review", ran: true, want: pushHold},
		"a check only after the decision": {want: pushHold},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.buttonsOn()
			h.cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop",
				QA: &config.FactoryQA{When: "bin/user-facing", URL: "http://app.example.localhost:{port}", Ready: "/up"}}}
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
			if tc.ran {
				if _, err := h.reg.BeginCycle(h.ctx, task.ID, "abc1234", "skill"); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.e.storeBatch(h.ctx, h.reload(task.ID), []registry.Question{questionOf(whenQuestion, "fx-judge", nil)}, "a test"); err != nil {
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

// What follows a stored click fails (a task's directory that cannot be
// written): the request stays pending, is not tried again before clickRetry
// and says so once, however long it takes, and is done once it can be.
func TestAStoredClickWaitsForWhatFollowsItsAnswer(t *testing.T) {
	h, qs := slackTask(t, "PR-12676", whenQuestion)
	var log bytes.Buffer
	h.e.log = slog.New(slog.NewTextHandler(&log, nil))
	dir := h.layout.FactoryTaskDir(qs[0].TaskID)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	id, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, click(qs[0], "click", qs[0].Options[0].Label))
	if err != nil {
		t.Fatal(err)
	}
	pending := func(when string) {
		t.Helper()
		h.e.handleRequests(h.ctx)
		if q, err := h.reg.RequestByID(h.ctx, id); err != nil || q.State != registry.RequestPending || string(q.Payload) == "{}" {
			t.Fatalf("%s: the request is %s %q with payload %s (%v), want it pending, whole", when, q.State, q.Result, q.Payload, err)
		}
	}
	pending("at first")
	h.clock.Add(clickRetry)
	pending("a try later")
	h.clock.Add(requestTTL)
	pending("past a request's life")
	if n := strings.Count(log.String(), "tried again until it is done"); n != 1 {
		t.Errorf("%d warnings, want one:\n%s", n, log.String())
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pending("before the next try")
	h.clock.Add(clickRetry)
	h.e.handleRequests(h.ctx)
	if q, err := h.reg.RequestByID(h.ctx, id); err != nil || q.State != registry.RequestDone {
		t.Errorf("the request is %s %q (%v), want it done", q.State, q.Result, err)
	}
	if got := h.reload(qs[0].TaskID); got.State != registry.TaskActive {
		t.Errorf("the task is %s waiting %q, want it at work", got.State, got.WaitsWhat)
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

// The audit event of an answer says which request it was and how it ended,
// never the words of an answer, on every surface: the refusal of one that
// lost quotes the answer that stands. The request keeps them for whoever
// sent it, with a Slack token masked.
func TestTheEventOfAnAnswerHoldsNoWords(t *testing.T) {
	h, qs := slackTask(t, "PR-12671", whenQuestion, offQuestion)
	const app = "xapp-1-A00000000-0000000000000-abcdef0123456789"
	first := h.mustAnswer(AnswerPayload{TaskID: qs[0].TaskID, Revision: 1, Answers: map[int]string{0: "Tell the bakery on Main Street " + app}})
	lost := h.sendAnswers(click(qs[0], "late", qs[0].Options[0].Label))
	if !strings.Contains(lost.Result, "the bakery on Main Street") || strings.Contains(lost.Result, app) {
		t.Errorf("the clicker hears %q, want the answer that stands without its token", lost.Result)
	}
	won := h.mustAnswer(typed(qs[1], "words", "Only the florist on High Street"))
	late := h.sendAnswers(AnswerPayload{TaskID: qs[1].TaskID, Revision: 1, Answers: map[int]string{1: "All of them"}})
	if !strings.Contains(late.Result, "the florist on High Street") {
		t.Errorf("the screen hears %q, want the answer that stands", late.Result)
	}
	evs := h.eventTexts(0, "request")
	for _, words := range []string{"bakery", "florist", "xapp", qs[0].Options[0].Label} {
		if slices.ContainsFunc(evs, func(s string) bool { return strings.Contains(s, words) }) {
			t.Errorf("events %q hold %q", evs, words)
		}
	}
	for id, end := range map[int64]string{first.ID: "answered", lost.ID: "refused (a click in Slack)", won.ID: "answered (a click in Slack)", late.ID: "refused"} {
		if want := fmt.Sprintf("request %d (answer): %s", id, end); !slices.Contains(evs, want) {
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
		"one not told apart": {registry.QuestionUnknown, false}, "a finding": {registry.QuestionFinding, true}, "from before the kinds": {"", true}} {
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
			h.foundInReview(task.ID, ReviewItem{Title: whenQuestion.Text})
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

// foundInReview has a round of the local review of task id raise q, a
// product question, and write it as the stage's question.
func (h *harness) foundInReview(id int64, q ReviewItem) {
	h.t.Helper()
	cy, err := h.reg.BeginCycle(h.ctx, id, "abc1234", "skill")
	if err != nil {
		h.t.Fatal(err)
	}
	res := evalrun.LocalResult{Findings: []evalrun.LocalFinding{{Severity: "P1", Title: q.Title, Question: true}}}
	if _, err := h.e.seeFindings(h.ctx, cy, res); err != nil {
		h.t.Fatal(err)
	}
	if err := h.e.writeReviewQuestions(h.layout.FactoryTaskDir(id), config.FactoryStage{Name: "local_review"}, []ReviewItem{q}, 1, 1); err != nil {
		h.t.Fatal(err)
	}
}

// A decision in the words of an open question that is none (one of an
// agent's, one the push waits for, one you asked of someone) is asked for
// itself in a new revision, with its own options, and waits on you: the
// card you had open is of the old revision and answers nothing. The next
// pass asks nothing again.
func TestADecisionInTheWordsOfAnOpenQuestionIsAskedForItself(t *testing.T) {
	sq := lostQuestion(registry.Attempt{ID: "a1", Stage: "coding", N: 1}, "fx-writer", "it exits")
	for _, from := range []string{registry.QuestionOrdinary, pushHold, registry.QuestionAsked, registry.QuestionUnknown} {
		for _, kind := range []string{registry.QuestionStop, registry.QuestionFinding} {
			t.Run(from+" to "+kind, func(t *testing.T) {
				h := newHarness(t)
				h.buttonsOn()
				task := h.task("PR-12674", registry.TaskActive, "coding")
				open := withKind(registry.Question{Text: sq.q.Text, Options: whenQuestion.Options, Recommended: -1, RaisedBy: "fx-judge"}, from)
				other := withKind(toQuestion(offQuestion, "fx-judge"), registry.QuestionOrdinary)
				if err := h.reg.ReplaceQuestions(h.ctx, task.ID, 1, []registry.Question{open, other}); err != nil {
					t.Fatal(err)
				}
				h.taskFile(task.ID, "questions-fx-judge.json", questionsJSON(t, QuestionFile{Text: open.Text, Options: open.Options}))
				if from == registry.QuestionAsked {
					if err := h.e.writeAsks(task.ID, map[string]ask{QuestionKey(open.Text): {Text: open.Text, Login: "alice"}}); err != nil {
						t.Fatal(err)
					}
				}
				decide := func() {
					t.Helper()
					var err error
					if kind == registry.QuestionStop {
						err = h.e.askStop(h.ctx, h.reload(task.ID), sq)
					} else {
						_, err = h.e.askQuestions(h.ctx, h.reload(task.ID), true)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if kind == registry.QuestionFinding {
					h.foundInReview(task.ID, ReviewItem{Title: open.Text})
				}
				decide()
				decide()
				qs := h.newestQuestions(task.ID)
				if len(qs) != 2 || qs[0].Text != offQuestion.Text || qs[1].Revision != 2 || qs[1].Kind != kind || qs[1].Options[0].Label == open.Options[0].Label {
					t.Fatalf("questions %+v, want the other one and the %s in its own words, once", qs, kind)
				}
				if asks, err := h.e.readAsks(task.ID); err != nil || len(asks) != 0 {
					t.Errorf("asks %+v (%v), want the decision to wait on you", asks, err)
				}
				old := AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{0: open.Options[0].Label}}
				if q := h.sendAnswers(old); q.State != registry.RequestFailed || !strings.Contains(q.Result, "the questions changed") {
					t.Errorf("the card you had open is %s %q, want it refused", q.State, q.Result)
				}
			})
		}
	}
}

// Of one batch, the decision wins whole over an agent's question in its
// words, whichever file comes first.
func TestADecisionOfABatchKeepsItsOwnOptions(t *testing.T) {
	for _, file := range []string{questionsFile, "questions-zz.json"} { // read before, and after, questions-local_review.json
		t.Run(file, func(t *testing.T) {
			h := newHarness(t)
			task := h.kindTask("PR-12677", "feature", "local_review")
			h.taskFile(task.ID, file, questionsJSON(t, whenQuestion))
			h.foundInReview(task.ID, ReviewItem{Title: whenQuestion.Text})
			if _, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil {
				t.Fatal(err)
			}
			qs := h.newestQuestions(task.ID)
			if len(qs) != 1 || qs[0].Kind != registry.QuestionFinding || len(qs[0].Options) != 2 || qs[0].Options[0].Label != changeIt {
				t.Errorf("questions %+v, want the finding with its own options", qs)
			}
		})
	}
}

// A file named for the review's stage, or for the factory's own roles, that
// no review's result is behind holds an ordinary question: with the options
// of a finding before any round, and with others in a finding's words after
// one. The next real finding of that title is asked for itself.
func TestAFileNamedForTheReviewMakesNoFinding(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12678", "feature", "coding")
	forged := reviewQuestion(ReviewItem{Title: whenQuestion.Text}, 1, 1)
	reviewed := map[string]bool{titleHash(whenQuestion.Text): true}
	for name, q := range map[string]registry.Question{"before any round": questionOf(forged, "local_review", nil), "with other options": questionOf(whenQuestion, "local_review", reviewed),
		"named for intake": questionOf(whenQuestion, intakeRole, nil), "named for the factory": questionOf(whenQuestion, factoryAsks, nil)} {
		if q.Kind != registry.QuestionOrdinary {
			t.Errorf("%s: the question is %q, want ordinary", name, q.Kind)
		}
	}
	h.taskFile(task.ID, "questions-local_review.json", questionsJSON(t, forged))
	if _, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil {
		t.Fatal(err)
	}
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{0: keepIt}})
	if got, err := h.e.answeredQuestions(h.ctx, h.reload(task.ID)); err != nil || len(got) != 0 {
		t.Errorf("the review reads %v (%v), want no verdict", got, err)
	}
	h.foundInReview(task.ID, ReviewItem{Title: whenQuestion.Text})
	if asked, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil || !asked || h.newestQuestions(task.ID)[0].Kind != registry.QuestionFinding {
		t.Errorf("the finding was asked: %t (%v), %+v", asked, err, h.newestQuestions(task.ID))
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
