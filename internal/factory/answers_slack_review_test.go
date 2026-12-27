package factory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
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
			if err := h.e.storeBatch(h.ctx, h.reload(task.ID), []registry.Question{questionOf(whenQuestion, "fx-judge")}, "a test"); err != nil {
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
			if asked := h.reload(task.ID).QuestionRev == 2; asked == tc.reads {
				t.Errorf("the finding was asked: %t, want %t", asked, !tc.reads)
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

// foundInReview has round 1 of the local review of task id ask q, a product
// question, and reads the task's questions files after it, as the round's
// gate does.
func (h *harness) foundInReview(id int64, q ReviewItem) {
	h.t.Helper()
	if err := h.e.askFindings(h.ctx, h.reload(id), config.FactoryStage{Name: "local_review"}, []ReviewItem{q}, 1, 1); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.e.askQuestions(h.ctx, h.reload(id), true); err != nil {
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
					if kind == registry.QuestionFinding {
						h.foundInReview(task.ID, ReviewItem{Title: open.Text})
					} else if err := h.e.askStop(h.ctx, h.reload(task.ID), sq); err != nil {
						t.Fatal(err)
					}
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

// A finding is a question only the review asks: a file with its title and
// its very options, whatever its name, is an ordinary one, which the
// review's own question, with what it says, replaces whole.
func TestOnlyTheReviewAsksAFinding(t *testing.T) {
	for _, file := range []string{questionsFile, "questions-local_review.json", "questions-" + intakeRole + ".json", "questions-" + factoryAsks + ".json"} {
		t.Run(file, func(t *testing.T) {
			h := newHarness(t)
			task := h.kindTask("PR-12678", "feature", "local_review")
			forged := reviewQuestion(ReviewItem{Title: whenQuestion.Text, Path: "a.rb", Body: "One invoice type."}, 1, 1)
			h.taskFile(task.ID, file, questionsJSON(t, forged))
			if _, err := h.e.askQuestions(h.ctx, h.reload(task.ID), true); err != nil {
				t.Fatal(err)
			}
			if qs := h.newestQuestions(task.ID); len(qs) != 1 || registry.IsDecision(qs[0].Kind) {
				t.Fatalf("questions %+v, want the file's, no decision", qs)
			}
			h.foundInReview(task.ID, ReviewItem{Title: whenQuestion.Text, Path: "a.rb", Body: "Every invoice."})
			qs := h.newestQuestions(task.ID)
			if len(qs) != 1 || qs[0].Kind != registry.QuestionFinding || !strings.Contains(qs[0].Context, "Every invoice.") {
				t.Errorf("questions %+v, want the review's own alone", qs)
			}
		})
	}
}

// The record that coding went on a question says nothing of a decision asked
// later in its words: the decision holds the task, its answer changes no
// plan, and answers.md and the push's wait do not name it.
func TestARecordOfAQuestionIsNoneOfADecisionInItsWords(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12679", "feature", "local_review")
	h.askRevision(task.ID, 1, toQuestion(criticQuestion, "fx-critic"))
	h.recordOf(task.ID, h.newestQuestions(task.ID)[0])
	h.foundInReview(task.ID, ReviewItem{Title: criticQuestion.Text})
	open := h.newestQuestions(task.ID)
	if got := h.e.holding(h.reload(task.ID), open); len(got) != 1 || got[0].Kind != registry.QuestionFinding {
		t.Errorf("%+v holds the task, want the finding", got)
	}
	if went, err := h.e.provisionalOpen(h.ctx, h.reload(task.ID)); err != nil || len(went) != 0 {
		t.Errorf("coding went on %+v (%v), want none", went, err)
	}
	if md := provisionalMarkdown(open, h.provisionals(task.ID)); md != "" {
		t.Errorf("answers.md says %q, want nothing of it", md)
	}
	h.clock.Add(time.Minute)
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 2, Answers: map[int]string{0: keepIt}})
	if cs, err := h.e.pendingChanges(h.ctx, h.reload(task.ID)); err != nil || len(cs) != 0 {
		t.Errorf("changes %+v (%v), want none", cs, err)
	}
}

// A click tried again after the questions changed clears no ask of the new
// revision, whose question at its place is another one.
func TestAClickTriedAgainClearsNoOthersAsk(t *testing.T) {
	h, qs := slackTask(t, "PR-12680", whenQuestion)
	p := click(qs[0], "click", qs[0].Options[0].Label)
	o, err := h.e.slackOffer(h.ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.reg.TakeOffer(h.ctx, o); err != nil {
		t.Fatal(err)
	}
	h.askRevision(qs[0].TaskID, 2, toQuestion(offQuestion, "fx-judge"))
	h.mustAnswer(AnswerPayload{TaskID: qs[0].TaskID, Revision: 2, Answers: map[int]string{0: "ask:alice"}})
	h.mustAnswer(p)
	if asks, err := h.e.readAsks(qs[0].TaskID); err != nil || asks[QuestionKey(offQuestion.Text)].Login != "alice" {
		t.Errorf("asks %+v (%v), want alice still asked", asks, err)
	}
}

// Only a click's request touches the clicks' tries: a talk ends on a
// goroutine of its own, beside the tick.
func TestOnlyAClickTouchesTheClicksTries(t *testing.T) {
	h := newHarness(t)
	id, err := h.reg.EnqueueRequest(h.ctx, ReqTalk, TalkPayload{TaskID: 1})
	if err != nil {
		t.Fatal(err)
	}
	h.e.clickTries[id] = h.clock.Now()
	h.e.complete(h.ctx, registry.Request{ID: id, Kind: ReqTalk}, nil, "talked")
	if _, ok := h.e.clickTries[id]; !ok {
		t.Error("the end of a talk changed the clicks' tries")
	}
}

// A click whose answers.md is written and not recorded stays pending, and
// the next try records the file though it holds the answer already.
func TestAWrittenAnswerIsRecordedToo(t *testing.T) {
	h, db, _, _ := recordHarness(t, "PR-12684", "PR-12685")
	h.buttonsOn()
	id := h.gateTask("PR-12681", "feature", whenQuestion).ID
	h.tick()
	q := h.newestQuestions(id)[0]
	execSQL(t, db, `CREATE TRIGGER lose_answers BEFORE INSERT ON artifacts WHEN NEW.kind = 'answers' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	req, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, click(q, "click", q.Options[0].Label))
	if err != nil {
		t.Fatal(err)
	}
	handled := func(want string, records int) {
		t.Helper()
		h.e.handleRequests(h.ctx)
		as, err := h.reg.Artifacts(h.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		as = slices.DeleteFunc(as, func(a registry.Artifact) bool { return a.Path != answersFile })
		if got, err := h.reg.RequestByID(h.ctx, req); err != nil || got.State != want || len(as) != records {
			t.Errorf("the click is %s %q (%v) with %d records, want it %s with %d", got.State, got.Result, err, len(as), want, records)
		}
	}
	handled(registry.RequestPending, 0)
	if md := h.readTaskFile(id, answersFile); !strings.Contains(md, q.Options[0].Label) {
		t.Fatalf("answers.md\n%s\nwant the answer", md)
	}
	execSQL(t, db, "DROP TRIGGER lose_answers")
	h.clock.Add(clickRetry)
	handled(registry.RequestDone, 1)
}

// An answer in magnum whose answers.md is written and not recorded is done
// all the same: nothing tries it again, so your input is kept and the task
// goes on.
func TestAnAnswerInMagnumGoesOnWithoutTheRecordOfItsFile(t *testing.T) {
	h, db, _, _ := recordHarness(t, "PR-12686", "PR-12687")
	id := h.gateTask("PR-12688", "feature", whenQuestion).ID
	h.tick()
	execSQL(t, db, `CREATE TRIGGER lose_answers BEFORE INSERT ON artifacts WHEN NEW.kind = 'answers' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	h.mustAnswer(AnswerPayload{TaskID: id, Revision: 1, Answers: map[int]string{0: "Only paid orders"}})
	if got := h.reload(id); got.State != registry.TaskActive {
		t.Errorf("the task is %s waiting %q, want it at work", got.State, got.WaitsWhat)
	}
	if ins := h.answerInputs(id); len(ins) != 1 {
		t.Errorf("inputs %+v, want your answer", ins)
	}
}

// A click whose receipt cannot be read waits, and the log says only why the
// read failed: the refusal quotes the answer that stands.
func TestAReceiptThatCannotBeReadLogsNoAnswer(t *testing.T) {
	h := newHarness(t)
	var log bytes.Buffer
	h.e.log = slog.New(slog.NewTextHandler(&log, nil))
	ctx, cancel := context.WithCancel(h.ctx)
	cancel() // the daemon stops
	refusal := errors.New(alreadyAnsweredPrefix + `"Tell the bakery on Main Street"`)
	if !h.e.tryClickAgain(ctx, registry.Request{ID: 1, Kind: ReqAnswer, Receipt: "click"}, refusal) {
		t.Error("the click does not wait for its next try")
	}
	if got := log.String(); !strings.Contains(got, "context canceled") || strings.Contains(got, "bakery") {
		t.Errorf("the log says %s, want the read's error alone", got)
	}
}

// A round that an older build left in review-<n>.json, its questions in a
// file it had not asked yet, has them asked as findings before the writer's
// turn: your "change it" makes the finding the writer's to fix.
func TestARoundOfAnOlderBuildAsksItsFindings(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12690", "feature", "local_review")
	before, err := h.reg.BeginCycle(h.ctx, task.ID, "abc1233", "skill")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.reg.EndCycle(h.ctx, before.ID, "abc1234", "", registry.ExitCap, 0); err != nil {
		t.Fatal(err)
	}
	cy, err := h.reg.BeginCycle(h.ctx, task.ID, "abc1234", "skill") // the first round of a fresh loop
	if err != nil {
		t.Fatal(err)
	}
	item := ReviewItem{ID: "F1", Severity: "P1", Title: whenQuestion.Text, Question: true}
	optional := ReviewItem{ID: "F2", Severity: "P3", Title: "Should the button be blue?", Question: true}
	h.taskFile(task.ID, "questions-local_review.json", questionsJSON(t, reviewQuestion(item, 1, cy.N)))
	rf := ReviewFile{Round: cy.N, Findings: []ReviewItem{item, optional}}
	pass := func() {
		t.Helper()
		if _, err := h.e.fixPhase(h.ctx, h.reload(task.ID), config.FactoryStage{Name: "local_review", Type: config.FactoryStageReview}, cy, rf); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	pass()
	if qs := h.newestQuestions(task.ID); len(qs) != 1 || qs[0].Revision != 1 || qs[0].Kind != registry.QuestionFinding {
		t.Fatalf("questions %+v, want the finding, asked once, and not the optional one", qs)
	} else if !strings.Contains(fmt.Sprintf("%+v", qs[0]), "round 1") {
		t.Errorf("the question is %+v, want it from round 1 of its loop", qs[0])
	}
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{0: changeIt}})
	if live, err := h.e.liveIDs(h.ctx, h.reload(task.ID), rf); err != nil || !slices.Equal(live, []string{"F1"}) {
		t.Errorf("the writer must fix %v (%v), want the finding", live, err)
	}
}

// An optional question that a blocking verdict left with the writer is put
// to you by no stop of the loop either.
func TestAStopAsksNoOptionalQuestion(t *testing.T) {
	left := []ReviewItem{{ID: "F1", Severity: "P2", Question: true}, {ID: "F2", Severity: "P3", Question: true}, {ID: "F3", Severity: "P1"}}
	if qs := stopQuestions(reviewStop{Findings: left}); len(qs) != 1 || qs[0].ID != "F1" {
		t.Errorf("the stop asks %+v, want the P2 question alone", qs)
	}
}

// slowLog moves the clock at each record, as a request that takes minutes.
type slowLog struct {
	slog.Handler
	slow func()
}

func (l slowLog) Handle(context.Context, slog.Record) error { l.slow(); return nil }

func (l slowLog) Enabled(context.Context, slog.Level) bool { return true }

// A request's age counts when its turn comes, not when the batch began, and
// a first answer from Slack counts it again as it is stored: past the limit
// serve said that nothing was done.
func TestARequestExpiresWhenItsTurnComes(t *testing.T) {
	h, qs := slackTask(t, "PR-12682", whenQuestion)
	other := h.gateTask("PR-12683", "feature", offQuestion)
	h.tick()
	h.e.log = slog.New(slowLog{slog.DiscardHandler, func() { h.clock.Add(3 * time.Minute) }})
	dir := h.layout.FactoryTaskDir(qs[0].TaskID)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, click(qs[0], "slow", qs[0].Options[0].Label)); err != nil {
		t.Fatal(err)
	}
	id, err := h.reg.EnqueueRequest(h.ctx, ReqAnswer, AnswerPayload{TaskID: other.ID, Revision: 1, Answers: map[int]string{0: "All of them"}})
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Add(29 * time.Minute)
	h.e.handleRequests(h.ctx)
	if q, err := h.reg.RequestByID(h.ctx, id); err != nil || !Expired(q.Result) {
		t.Errorf("the second request is %s %q (%v), want it expired at its turn", q.State, q.Result, err)
	}

	asked := h.newestQuestions(other.ID)[0]
	if id, err = h.reg.EnqueueRequest(h.ctx, ReqAnswer, click(asked, "late", asked.Options[0].Label)); err != nil {
		t.Fatal(err)
	}
	q, err := h.reg.RequestByID(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Add(requestTTL + time.Second) // after its age was read, before its answer is stored
	h.e.handleRequest(h.ctx, q)
	if q, err = h.reg.RequestByID(h.ctx, id); err != nil || !Expired(q.Result) || h.newestQuestions(other.ID)[0].State != registry.QuestionOpen {
		t.Errorf("the click is %s %q (%v), want it expired and the question open", q.State, q.Result, err)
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
