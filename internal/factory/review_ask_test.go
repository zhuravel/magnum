package factory

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// refundQuestion is a product question of the judge's, as a finding of a
// local round.
var refundQuestion = evalrun.LocalFinding{Severity: "P2", Title: "Should a refund take back the points it gave?", Path: "app/credit.rb", Line: 12,
	Question: true, Body: "The ticket says nothing of refunds."}

// stopWait is the NEEDS YOU line of a stop's product questions whose
// answers are its go-on.
const stopWait = "1 product question from the local review's last round"

// questionRevs are the revisions of the task's questions so far.
func (r *reviewRig) questionRevs(id int64) int {
	r.t.Helper()
	return r.reload(id).QuestionRev
}

// toStopAtLimit runs task until its local review stops for you at
// max_rounds: the writer fixes round 1 (when the limit is 2), and the
// second round's findings are the stop's.
func (r *reviewRig) toStopAtLimit(task registry.Task, limit int) registry.Task {
	r.t.Helper()
	r.cfg.Factory.LocalReview.MaxRounds = limit
	if limit > 1 {
		first := r.toFixPrompt(task, 1)
		r.writerFixes(task, first.N, fixedCredit(1), nil)
	}
	r.run(12, func() bool { return !isLive(r.reload(task.ID)) || r.reload(task.ID).Stage != "local_review" })
	got := r.reload(task.ID)
	if cs := r.cycles(task.ID); got.State != registry.TaskNeedsYou || len(cs) != limit || cs[limit-1].Exit != registry.ExitCap {
		r.t.Fatalf("task %s at %s waits %q; cycles %+v, want it stopped for you at round %d", got.State, got.Stage, got.WaitsWhat, cs, limit)
	}
	return got
}

// A stop at max_rounds whose only reason not to be safe is an open product
// question raises that question at once, as a round that goes on raises its
// own: one revision, the task waits on its card (its NEEDS YOU line names
// it, an alert says so), and a retry is refused, since only your answer
// moves it. The live case: a task's 8th round ended with 3 P2s, one of them
// the judge's product question, and sent you to `r` to see the question.
func TestAStopAtTheRoundLimitAsksItsProductQuestionAtOnce(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), capFinding(2, "P2"), refundQuestion))
	task, _ := r.reviewTask("PR-12611")
	got := r.toStopAtLimit(task, 1)
	if got.WaitsWho != waitsYou || got.WaitsWhat != stopWait {
		t.Fatalf("task waits on %s for %q, want you for %q", got.WaitsWho, got.WaitsWhat, stopWait)
	}
	qs := r.newestQuestions(task.ID)
	if got.QuestionRev != 1 || len(qs) != 1 || qs[0].Text != refundQuestion.Title || qs[0].State != registry.QuestionOpen || qs[0].RaisedBy != "local_review" {
		t.Fatalf("revision %d, questions %+v, want the stop's question asked once, open", got.QuestionRev, qs)
	}
	if alerts := r.eventTexts(task.ID, "alert"); len(alerts) != 1 || alerts[0] != "PR-12611: you: "+stopWait {
		t.Errorf("alerts %q, want one naming the question", alerts)
	}
	if err := retryRefusal(r.ctx, r.reg, r.layout, got); err == nil || !strings.Contains(err.Error(), "waits for your answers to 1 question") {
		t.Errorf("a retry is %v, want it refused: the question waits for your answer", err)
	}
	row, cards := r.screenRow(got)
	if cards.Question == nil || len(cards.Question.Questions) != 1 || row.Move != "answer 1 question" {
		t.Fatalf("row move %q, question card %+v, want the question's card on NEEDS YOU", row.Move, cards.Question)
	}
	if q := cards.Question.Questions[0]; cards.Question.After != "the local review goes on" || q.Context != "app/credit.rb:12\n\n"+refundQuestion.Body {
		t.Errorf("the card goes on with %q, its context %q, want the local review's words and the finding's place and body", cards.Question.After, q.Context)
	}
	if w := cards.Task.WaitingFor; !strings.Contains(w, "you: "+stopWait+"; your answer is the go-on: the writer fixes the findings, then one round") ||
		len(cards.Task.Findings) != 3 || cards.Task.Retry {
		t.Errorf("the task card waits for %q with findings %q (retry %v), want the question as the go-on and the stop's findings",
			w, cards.Task.Findings, cards.Task.Retry)
	}
}

// Your answer to a stop's product question is its go-on, as your retry
// was: with no retry the writer gets the stop round's findings, the one
// round past the limit reviews its fix and ends the loop, and the question
// is asked once (the go-on's capFix raises no revision). The go-on's event
// names that one round, never a fresh loop.
func TestTheAnswerToAStopsProductQuestionIsItsGoOn(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFinding(3, "P2"), capFinding(4, "P2"), refundQuestion), result())
	task, _ := r.reviewTask("PR-12612")
	r.toStopAtLimit(task, 2)
	rev := r.questionRevs(task.ID)
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: rev, Answers: map[int]string{0: "keep it"}})
	second := r.toFixPrompt(task, 2)
	if cs := r.cycles(task.ID); second.ID != cs[1].ID {
		t.Fatalf("the fix turn after your answer is of cycle %d, want the stop's %d", second.ID, cs[1].ID)
	}
	if got := r.questionRevs(task.ID); got != rev {
		t.Errorf("questions at revision %d after the go-on, want %d: the stop's question is asked once", got, rev)
	}
	if ins := r.inputsOf(task.ID, registry.InputRetry); len(ins) != 0 {
		t.Errorf("retries %+v, want none: your answer was the go-on", ins)
	}
	events := r.eventTexts(task.ID, "review")
	if !slices.ContainsFunc(events, func(s string) bool {
		return strings.HasPrefix(s, "your answers let the loop go on") && strings.Contains(s, "which cycle 2 reviewed at the round limit") &&
			strings.HasSuffix(s, "before one round that reviews the fix, which the round limit ends")
	}) || slices.ContainsFunc(events, func(s string) bool { return strings.Contains(s, "before a fresh loop") }) {
		t.Errorf("review events %q, want the go-on naming one round, not a fresh loop", events)
	}
	r.writerFixes(task, second.N, fixedCredit(2), nil)
	r.run(12, func() bool { return r.reload(task.ID).Stage != "local_review" || !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	if got.Stage != "pr_body" || len(r.rv.calls()) != 3 {
		t.Fatalf("task %s at %s waits %q after %d rounds, want past the review after the one round of the fix", got.State, got.Stage,
			got.WaitsWhat, len(r.rv.calls()))
	}
}

// The last answer to a stop's product question goes on through your
// retry's own path (goOn), whoever gave it, you or a colleague you asked in
// Jira (you give their answer): its cleanup drops what the loop remembered
// of the task, so a panic of its stage before the stop and one after the
// go-on are no "the factory failed twice". Mutant: the go-on branch cut
// (the plain move to work keeps the count).
func TestTheAnswersGoOnIsTheRetrysWhoeverAnswered(t *testing.T) {
	for _, via := range []string{"you", "a colleague in Jira"} {
		t.Run(via, func(t *testing.T) {
			r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion), result())
			task, _ := r.reviewTask("PR-12631")
			if err := r.e.panicked(r.ctx, task, "the round's result parser exploded", nil); err == nil {
				t.Fatal("a panic settled as no error")
			}
			got := r.toStopAtLimit(task, 1)
			if via != "you" {
				r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: askPrefix + "rev-ann"}})
				if w := r.reload(task.ID); w.State != registry.TaskWaiting || w.WaitsWho != "rev-ann" {
					t.Fatalf("task %s waits on %s for %q, want rev-ann's answer in Jira", w.State, w.WaitsWho, w.WaitsWhat)
				}
			}
			r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: keepIt}})
			after := r.reload(task.ID)
			if after.State != registry.TaskActive {
				t.Fatalf("task %s waits %q after the last answer, want it gone on", after.State, after.WaitsWhat)
			}
			_ = r.e.panicked(r.ctx, after, "the round's result parser exploded again", nil)
			if w := r.reload(task.ID); w.State == registry.TaskNeedsYou {
				t.Fatalf("task waits %q: the go-on kept the panic before the stop", w.WaitsWhat)
			}
			r.toFixPrompt(task, 1)
		})
	}
}

// Your end of the local review stays in force across the fix of the stop it
// made (the operator's answer of 2026-11-26): you end the review while
// round 1 runs, the round ends with a P2 and a product question open, so the
// stop waits on the question; your answer keep it is its go-on, the writer
// fixes the P2, and one round reviews the fix, which your end ends: a safe
// stop, its P2 left under KNOWN, and the stage passes. No fresh loop
// starts, and the go-on's words name the one round. Mutant: a fresh loop
// (today's: the writer gets round 2's P2 and round 3 follows).
func TestYourEndStaysInForceAcrossTheFixOfItsStop(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion), result(capFinding(2, "P2")), result())
	ch := make(chan struct{})
	r.rv.block = ch
	task, _ := r.reviewTask("PR-12632")
	r.startBlockedRound()
	r.finish(task.ID)
	r.unblock()
	close(ch)
	r.run(12, func() bool { return !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	if cs := r.cycles(task.ID); got.State != registry.TaskNeedsYou || got.WaitsWhat != stopWait || len(cs) != 1 || cs[0].Exit != registry.ExitOperator {
		t.Fatalf("task %s waits %q; cycles %+v, want your end's stop on its product question", got.State, got.WaitsWhat, cs)
	}
	then := "then one round that reviews the fix, which your end ends"
	if _, cards := r.screenRow(got); !strings.Contains(cards.Task.WaitingFor, then) {
		t.Errorf("the task card waits for %q, want %q", cards.Task.WaitingFor, then)
	}
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: keepIt}})
	fix := r.toFixPrompt(task, 1)
	events := r.eventTexts(task.ID, "review")
	if !slices.ContainsFunc(events, func(s string) bool {
		return strings.HasPrefix(s, "your answers let the loop go on") && strings.Contains(s, "which cycle 1 reviewed at your end") &&
			strings.HasSuffix(s, "before one round that reviews the fix, which your end ends")
	}) || slices.ContainsFunc(events, func(s string) bool { return strings.Contains(s, "before a fresh loop") }) {
		t.Errorf("review events %q, want the go-on naming one round that your end ends, not a fresh loop", events)
	}
	r.writerFixes(task, fix.N, fixedCredit(1), nil)
	r.run(12, func() bool { return r.reload(task.ID).Stage != "local_review" || !isLive(r.reload(task.ID)) })
	got = r.reload(task.ID)
	if got.Stage != "pr_body" || len(r.rv.calls()) != 2 || r.fixPrompts() != 1 {
		t.Fatalf("task %s at %s waits %q after %d rounds and %d fix turns, want past the review at the one round after the fix",
			got.State, got.Stage, got.WaitsWhat, len(r.rv.calls()), r.fixPrompts())
	}
	if sum := r.summary(task.ID); sum.Exit != exitByYou || !slices.Contains(leftTitles(sum), capFinding(2, "P2").Title) {
		t.Errorf("summary %+v, want your end's, round 2's P2 left under KNOWN", sum)
	}
	if cs := r.cycles(task.ID); len(cs) != 2 || cs[1].Exit != registry.ExitOperator {
		t.Errorf("cycles %+v, want round 2 ended by your end", cs)
	}
}

// inputsOf are the task's inputs of kind.
func (r *reviewRig) inputsOf(id int64, kind string) []registry.Input {
	r.t.Helper()
	ins, err := r.reg.Inputs(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return slices.DeleteFunc(ins, func(in registry.Input) bool { return in.Kind != kind })
}

// With cap_go_on 0 a stop at the cap waits on you, and one whose round has
// a product question raises it at once: the task waits on the question,
// never on a retry, and your answer goes on as your retry would have: the
// writer fixes the cap round's findings, and a fresh loop reviews the fix.
func TestAQuestionAtTheCapWithNoGoOnsIsAskedAtOnce(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion), result())
	r.shortCap(0)
	task, _ := r.reviewTask("PR-12613")
	r.run(8, func() bool { return !isLive(r.reload(task.ID)) })
	got := r.reload(task.ID)
	if cs := r.cycles(task.ID); got.State != registry.TaskNeedsYou || got.WaitsWhat != stopWait || len(cs) != 1 || cs[0].Exit != registry.ExitCap {
		t.Fatalf("task %s waits %q; cycles %+v, want it stopped at the cap on the question", got.State, got.WaitsWhat, cs)
	}
	if qs := r.newestQuestions(task.ID); len(qs) != 1 || qs[0].Text != refundQuestion.Title {
		t.Fatalf("questions %+v, want the cap round's question", qs)
	}
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: "keep it"}})
	fix := r.toFixPrompt(task, 1)
	if !slices.ContainsFunc(r.eventTexts(task.ID, "review"), func(s string) bool {
		return strings.HasPrefix(s, "your answers let the loop go on") && strings.HasSuffix(s, "before a fresh loop")
	}) {
		t.Errorf("review events %q, want your answers' go-on before a fresh loop", r.eventTexts(task.ID, "review"))
	}
	r.writerFixes(task, fix.N, fixedCredit(1), nil)
	r.run(12, func() bool { return r.reload(task.ID).Stage != "local_review" || !isLive(r.reload(task.ID)) })
	if got := r.reload(task.ID); got.Stage != "pr_body" || len(r.rv.calls()) != 2 {
		t.Fatalf("task %s at %s after %d rounds, want a fresh loop's clean round to pass it", got.State, got.Stage, len(r.rv.calls()))
	}
}

// A stop that is not safe for another reason too (a P1 open) raises its
// product question at once all the same, and waits on its own line beside
// it: the card names both, your answer alone leaves the task waiting on
// you for the stop, and your retry after it hands the findings to the
// writer.
func TestAStopWithAP1AndAProductQuestionAsksItAndStillWaitsForYourRetry(t *testing.T) {
	r := newReviewRig(t, result(capFindings(1, 2)...), result(capFinding(3, "P1"), refundQuestion), result())
	task, _ := r.reviewTask("PR-12614")
	got := r.toStopAtLimit(task, 2)
	if !strings.Contains(got.WaitsWhat, "not a safe stop: a P0 or P1 is open") {
		t.Fatalf("the wait %q, want the stop's own line", got.WaitsWhat)
	}
	if qs := r.newestQuestions(task.ID); len(qs) != 1 || qs[0].State != registry.QuestionOpen {
		t.Fatalf("questions %+v, want the stop's question asked at once", qs)
	}
	row, cards := r.screenRow(got)
	if cards.Question == nil || row.Move != "answer 1 question" || !strings.Contains(cards.Task.WaitingFor, "answer 1 product question first") ||
		!strings.Contains(cards.Task.WaitingFor, "your answers alone do not lift it: after them, r lets the writer fix the findings") {
		t.Fatalf("row move %q, card waits for %q, want the question first and the retry after it", row.Move, cards.Task.WaitingFor)
	}
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: "keep it"}})
	r.run(4, nil)
	after := r.reload(task.ID)
	if after.State != registry.TaskNeedsYou || after.WaitsWhat != got.WaitsWhat || r.fixPrompts() != 1 {
		t.Fatalf("task %s waits %q after your answer with %d writer prompts, want it still on the stop: the P1 needs your retry",
			after.State, after.WaitsWhat, r.fixPrompts())
	}
	if _, cards := r.screenRow(after); !cards.Task.Retry || !strings.Contains(cards.Task.WaitingFor, "its product questions are answered: r lets the writer fix") {
		t.Errorf("the card waits for %q (retry %v), want the retry offered", cards.Task.WaitingFor, cards.Task.Retry)
	}
	r.letGoOn(task.ID)
	if second := r.toFixPrompt(task, 2); second.ID != r.cycles(task.ID)[1].ID {
		t.Fatalf("your retry's fix turn is of cycle %d, want the stop's", second.ID)
	}
}

// Your answer "change it" to a stop's product question makes its change the
// writer's: the fix turn owes a commit for it, as for any finding; "keep it"
// leaves the code as it is, and the one round past the limit that finds the
// question again leaves it for the card as one you decided.
func TestAChangeItAnswerAtAStopIsTheWritersAndKeepItIsLeftForTheCard(t *testing.T) {
	for _, tc := range []struct {
		answer string
		rounds int
	}{{changeIt, 1}, {"keep it", 2}} {
		t.Run(tc.answer, func(t *testing.T) {
			r := newReviewRig(t, rounds(2, result(refundQuestion))...)
			task, _ := r.reviewTask("PR-12615")
			got := r.toStopAtLimit(task, 1)
			r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: tc.answer}})
			fix := r.toFixPrompt(task, 1)
			r.writerFixes(task, fix.N, nil, nil) // no commit: the code stays as the round reviewed it
			r.run(8, func() bool { return r.fixPrompts() > 1 || r.reload(task.ID).Stage != "local_review" })
			if n := len(r.rv.calls()); n != tc.rounds {
				t.Fatalf("%d rounds after the writer's fix with no commit, want %d", n, tc.rounds)
			}
			if tc.answer == changeIt {
				ps := r.rt.promptsTo("fx-writer")
				if len(ps) != 2 || !strings.Contains(ps[1].Text, "commit") {
					t.Fatalf("the writer's prompts %d, want a fix turn asking for the change you asked for", len(ps))
				}
				return
			}
			if got := r.reload(task.ID); got.Stage != "pr_body" {
				t.Fatalf("task %s at %s, want past the review", got.State, got.Stage)
			}
			sum := r.summary(task.ID)
			if !slices.Contains(leftTitles(sum), refundQuestion.Title) || len(knownDefects(sum)) != 0 {
				t.Errorf("summary %+v, want the question left for the card as you decided it, no defect", sum)
			}
		})
	}
}

// The sidebar token of a task's workspaces names the task and what waits on
// you, as home's narrow row says it: a stop's product question by its
// count, never only "questions" or a clip of the stop's long line, beside
// herdr's own status of the workspace's agent (which may say "blocked").
func TestTheSidebarTokenNamesTheTaskAndWhatWaitsOnYou(t *testing.T) {
	for what, want := range map[string]string{
		stopWait: "needs you: PR-12345: 1 product question",
		"2 product questions" + stopQuestionsFrom: "needs you: PR-12345: 2 product questions",
		"3 questions before coding":               "needs you: PR-12345: 3 questions",
		"3 blocking findings at the round limit (8 rounds) (blocking 4 → 3, P1 0 → 0; verdict non_blocking), not a safe stop: " +
			"a P0 or P1 is open: P2 …": "needs you: PR-12345: 3 blocking findings at the round limit",
		readyWait + " (card 2): Points for refunds": "needs you: PR-12345: " + readyWait,
	} {
		task := registry.Task{ID: 7, JiraKey: "PR-12345", State: registry.TaskNeedsYou, WaitsWho: waitsYou, WaitsWhat: what}
		if got := sidebarWait(task); got != want {
			t.Errorf("the token of %q = %q, want %q", what, got, want)
		}
	}
}

// A stop a build before this one made, its product question never raised
// (it waits on you on the stop's line for your retry), gets the question
// raised on the first tick: one revision, the task waits on the question as
// a stop of this build does, one alert; the ticks after it raise nothing
// again.
func TestAStopOfAnOlderBuildRaisesItsQuestionOnTheFirstTickOnce(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	task, _ := r.reviewTask("PR-12616")
	r.toStopAtLimit(task, 1)
	dir := r.layout.FactoryTaskDir(task.ID)
	// As an older build left it: no question asked, the stop's line the wait.
	s, _ := readReviewStop(dir)
	s.Asked, s.ByAnswers = false, false
	if err := writeJSON(filepath.Join(dir, reviewStopFile), s); err != nil {
		t.Fatal(err)
	}
	old := r.reload(task.ID)
	if err := r.reg.ReplaceQuestions(r.ctx, task.ID, old.QuestionRev+1, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskNeedsYou, func(u *registry.TaskUpdate) { u.Set("waits_what", s.Why) }); err != nil {
		t.Fatal(err)
	}
	before := r.reload(task.ID).QuestionRev
	alerts := len(r.eventTexts(task.ID, "alert"))

	r.run(3, nil)
	got := r.reload(task.ID)
	if got.QuestionRev != before+1 || got.State != registry.TaskNeedsYou || got.WaitsWhat != stopWait {
		t.Fatalf("revision %d (was %d), task %s waits %q, want the question raised once and the task on it", got.QuestionRev, before,
			got.State, got.WaitsWhat)
	}
	if qs := r.newestQuestions(task.ID); len(qs) != 1 || qs[0].Text != refundQuestion.Title || qs[0].State != registry.QuestionOpen {
		t.Fatalf("questions %+v, want the stop's question open", qs)
	}
	if n := len(r.eventTexts(task.ID, "alert")) - alerts; n != 1 {
		t.Errorf("%d alerts since, want one", n)
	}
	raised := slices.DeleteFunc(r.eventTexts(task.ID, "review"), func(s string) bool { return !strings.Contains(s, "raised its 1 product question") })
	if len(raised) != 1 {
		t.Errorf("raise events %q, want one", raised)
	}
}
