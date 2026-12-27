package factory

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// pushHold is the kind of a question that holds the push
// (registry.QuestionPushHold), as the registry keeps it.
const pushHold = "push_hold"

// lonePass takes a new task of r at its coding stage through the pass of its
// questions gate on the recommended answer of the critic's lone question
// (record: as the factory does it now, or as a build before the kinds did,
// which wrote the record alone), and returns the task and the question.
func lonePass(t *testing.T, r *readyRig, key string, record func(registry.Task, registry.Question)) (registry.Task, registry.Question) {
	t.Helper()
	task := r.codingTask(key, "bug")
	r.askRevision(task.ID, 1, toQuestion(whenQuestion, "fx-judge"))
	r.clock.Add(time.Minute)
	if err := r.reg.AnswerBatch(r.ctx, task.ID, 1, map[int]string{0: whenQuestion.Options[0].Label}); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.askRevision(task.ID, 2, toQuestion(criticQuestion, "fx-critic"))
	record(r.reload(task.ID), r.newestQuestions(task.ID)[0])
	return r.reload(task.ID), r.newestQuestions(task.ID)[0]
}

// askRevision stores qs as revision rev of task id's questions, each
// ordinary with text options.
func (h *harness) askRevision(id int64, rev int, qs ...registry.Question) {
	h.t.Helper()
	for i := range qs {
		qs[i] = withKind(qs[i], registry.QuestionOrdinary)
	}
	if err := h.reg.ReplaceQuestions(h.ctx, id, rev, qs); err != nil {
		h.t.Fatal(err)
	}
}

// recordOf keeps a record of question q of task id, as a build before the
// kinds did.
func (h *harness) recordOf(id int64, q registry.Question) {
	h.t.Helper()
	if err := writeProvisional(h.layout.FactoryTaskDir(id), map[string]provisional{QuestionKey(q.Text): {Text: q.Text, RaisedBy: q.RaisedBy,
		Revision: q.Revision, Index: q.Index, Label: q.Options[0].Label, Gate: "questions", At: h.clock.Now()}}); err != nil {
		h.t.Fatal(err)
	}
}

// A click in Slack never leads to the push of a finished change: with your
// standing rule on, the answer to the question that holds the ready card is
// refused, the question stays open and nothing is pushed, also when a build
// before the kinds recorded it. The same answer in magnum draws the card,
// and the rule pushes it.
func TestAClickNeverLiftsTheHoldOfAPush(t *testing.T) {
	for name, old := range map[string]bool{"recorded now": false, "recorded by a build before the kinds": true} {
		t.Run(name, func(t *testing.T) {
			r := newReadyRig(t)
			r.buttonsOn()
			r.cfg.Factory.PushWhenRecommended = true
			task, q := lonePass(t, r, "PR-12661", func(task registry.Task, q registry.Question) {
				if old {
					r.recordOf(task.ID, q)
					return
				}
				if passed, err := r.e.passOnRecommendation(r.ctx, task, config.FactoryStage{Name: "questions"}, []registry.Question{q}); err != nil || !passed {
					t.Fatalf("the gate passed: %t (%v), want it on the recommended answer", passed, err)
				}
			})
			if want := map[bool]string{false: pushHold, true: registry.QuestionOrdinary}[old]; q.Kind != want {
				t.Errorf("the question is %q, want %q", q.Kind, want)
			}
			held := func(when string) {
				t.Helper()
				got := r.reload(task.ID)
				if got.State != registry.TaskNeedsYou || got.WaitsWhat != provisionalWhat(1) {
					t.Fatalf("%s: task %s at %s waits %q, want on you: %q", when, got.State, got.Stage, got.WaitsWhat, provisionalWhat(1))
				}
				if ds := r.decisionsOf(task.ID); len(ds) != 0 || len(r.gh.createCalls()) != 0 || r.remoteHead(got.Branch) != "" {
					t.Fatalf("%s: decisions %+v, %d PRs opened: want nothing pushed", when, ds, len(r.gh.createCalls()))
				}
			}
			r.cardOf(task)
			held("before the click")
			r.refusedClick(click(q, "click", q.Options[0].Label), "this answer is a decision: answer in magnum")
			r.refusedClick(typed(q, "form", "The paused ones too"), "this answer is a decision: answer in magnum")
			r.run(4, nil)
			held("after the clicks")
			if got := r.newestQuestions(task.ID)[0]; got.State != registry.QuestionOpen {
				t.Fatalf("the question is %s, want it open", got.State)
			}

			r.clock.Add(time.Minute)
			r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: q.Revision, Answers: map[int]string{0: q.Options[0].Label}})
			r.run(8, func() bool { return r.reload(task.ID).State == registry.TaskPublished })
			if got := r.reload(task.ID); got.State != registry.TaskPublished || len(r.gh.createCalls()) != 1 {
				t.Fatalf("after your answer in magnum: task %s at %s waits %q, want it published by your rule", got.State, got.Stage, got.WaitsWhat)
			}
		})
	}
}

// The gate binds the question it goes on before it records it, so no moment
// leaves it recorded and ordinary: a record that cannot be written leaves a
// question that already takes no answer from Slack.
func TestAQuestionHoldsThePushBeforeItsRecordIsWritten(t *testing.T) {
	h := newHarness(t)
	task := h.loneGate("PR-12662", "feature")
	h.askRevision(task.ID, 2, toQuestion(criticQuestion, "fx-critic"))
	dir := h.layout.FactoryTaskDir(task.ID)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := h.e.passOnRecommendation(h.ctx, h.reload(task.ID), config.FactoryStage{Name: "questions"}, h.newestQuestions(task.ID))
	if err == nil || len(h.provisionals(task.ID)) != 0 {
		t.Fatalf("the pass: %v, want its record not written", err)
	}
	if q := h.newestQuestions(task.ID)[0]; q.Kind != pushHold {
		t.Errorf("the question is %q before its record, want %q", q.Kind, pushHold)
	}
}

// The record of an answer from your past answers makes an open question in
// the same words hold the push too.
func TestTheRecordOfAPastAnswerHoldsThePush(t *testing.T) {
	h := newHarness(t)
	_, cite := h.yourAnswer("PR-12663", "Does the export skip paused plans?", "send it anyway", "skip them", "send it anyway")
	task := h.kindTask("PR-12664", "feature", "questions")
	h.askRevision(task.ID, 1, toQuestion(pausedAgain, "fx-critic"))
	if err := h.reg.AnswerFromPast(h.ctx, task.ID, 1, 0, "send it anyway", cite); err != nil {
		t.Fatal(err)
	}
	h.askRevision(task.ID, 2, toQuestion(pausedAgain, "fx-critic"))
	if err := h.e.recordPastAtGate(h.ctx, h.reload(task.ID), config.FactoryStage{Name: "questions"}); err != nil {
		t.Fatal(err)
	}
	if len(h.provisionals(task.ID)) != 1 {
		t.Fatalf("records %+v, want the past answer's", h.provisionals(task.ID))
	}
	if q := h.newestQuestions(task.ID)[0]; q.Kind != pushHold {
		t.Errorf("the open question is %q, want %q", q.Kind, pushHold)
	}
}

// A new revision keeps the kind, a question asked while a record holds its
// text gets it, and so does a carried one a build before the kinds recorded;
// another question of the batch stays ordinary, and while the record cannot
// be read none is known to be.
func TestARevisionKeepsAndGivesTheHoldOfThePush(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12665", "feature", "coding")
	kinds := func(want ...string) {
		t.Helper()
		qs := h.newestQuestions(task.ID)
		if len(qs) != len(want) {
			t.Fatalf("questions %+v, want %d", qs, len(want))
		}
		for i, q := range qs {
			if q.Kind != want[i] {
				t.Errorf("question %q is %q, want %q", q.Text, q.Kind, want[i])
			}
		}
	}
	store := func(q QuestionFile) {
		t.Helper()
		if err := h.e.storeBatch(h.ctx, h.reload(task.ID), []registry.Question{h.e.questionOf(h.reload(task.ID), q, "fx-writer", stopsRecord{})}, "a test"); err != nil {
			t.Fatal(err)
		}
	}
	h.askRevision(task.ID, 1, toQuestion(criticQuestion, "fx-critic"))
	h.recordOf(task.ID, h.newestQuestions(task.ID)[0]) // as a build before the kinds left it
	store(whenQuestion)
	kinds(pushHold, registry.QuestionOrdinary)
	store(offQuestion)
	kinds(pushHold, registry.QuestionOrdinary, registry.QuestionOrdinary)

	if err := h.reg.AnswerBatch(h.ctx, task.ID, 3, map[int]string{0: "skip them", 1: whenQuestion.Options[0].Label}); err != nil {
		t.Fatal(err)
	}
	store(criticQuestion) // asked anew, its record still there
	kinds(registry.QuestionOrdinary, pushHold)

	h.taskFile(task.ID, provisionalFile, "not json")
	store(whenQuestion)
	kinds("", pushHold, "")
}

// Past the last stage that reviews or tests the change, any open question
// holds the push: one asked there (the PR body's role) is no ordinary one,
// and one that reached it ordinary takes no answer from Slack either.
func TestNoQuestionPastTheLastReviewTakesAnAnswerFromSlack(t *testing.T) {
	for stage, want := range map[string]string{"coding": registry.QuestionOrdinary, "local_review": registry.QuestionOrdinary,
		"qa": registry.QuestionOrdinary, "pr_body": pushHold, "ready": pushHold, "publish": pushHold} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t)
			h.buttonsOn()
			h.cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", QA: &config.FactoryQA{When: "bin/user-facing",
				URL: "http://app.example.localhost:{port}", Ready: "/up"}}}
			task := h.kindTask("PR-12666", "feature", stage)
			if err := h.e.storeBatch(h.ctx, task, []registry.Question{h.e.questionOf(task, whenQuestion, "fx-judge", stopsRecord{})}, "a test"); err != nil {
				t.Fatal(err)
			}
			if q := h.newestQuestions(task.ID)[0]; q.Kind != want {
				t.Errorf("a question asked at %s is %q, want %q", stage, q.Kind, want)
			}
			h.askRevision(task.ID, 2, toQuestion(whenQuestion, "fx-judge"))
			q := h.newestQuestions(task.ID)[0]
			_, err := h.e.answerRequest(h.ctx, click(q, "click", q.Options[0].Label))
			if refused := err != nil && strings.Contains(err.Error(), "this answer is a decision: answer in magnum"); refused != (want == pushHold) {
				t.Errorf("a click at %s: %v", stage, err)
			}
		})
	}
}

// A question a build before the kinds recorded takes no answer from Slack
// while the task still codes: the push waits for it later.
func TestARecordOfAnOlderBuildHoldsThePushInCoding(t *testing.T) {
	h := newHarness(t)
	h.buttonsOn()
	task := h.kindTask("PR-12667", "feature", "coding")
	h.askRevision(task.ID, 1, toQuestion(criticQuestion, "fx-critic"))
	q := h.newestQuestions(task.ID)[0]
	h.recordOf(task.ID, q)
	if _, err := h.e.answerRequest(h.ctx, click(q, "click", "skip them")); err == nil ||
		!strings.Contains(err.Error(), "this answer is a decision: answer in magnum") {
		t.Errorf("the click: %v, want it refused", err)
	}
	if got := h.newestQuestions(task.ID)[0]; got.State != registry.QuestionOpen {
		t.Errorf("the question is %s, want it open", got.State)
	}
}
