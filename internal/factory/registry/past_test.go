package registry_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// answeredOnce stores askTwo as revision 1 of a new task and answers its
// first question with its recommended option.
func answeredOnce(t *testing.T, r *registry.Registry, key string) registry.Task {
	t.Helper()
	task := createTask(t, r, key)
	if err := r.ReplaceQuestions(t.Context(), task.ID, 1, askTwo()); err != nil {
		t.Fatal(err)
	}
	if err := r.AnswerBatch(t.Context(), task.ID, 1, map[int]string{0: "Seven days before it expires"}); err != nil {
		t.Fatal(err)
	}
	return task
}

// questionOf is the question idx of revision rev of task id.
func questionOf(t *testing.T, r *registry.Registry, id int64, rev, idx int) registry.Question {
	t.Helper()
	qs, err := r.Questions(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.Revision == rev && q.Index == idx {
			return q
		}
	}
	t.Fatalf("task %d has no question %d of revision %d", id, idx, rev)
	return registry.Question{}
}

// An answer the answerer gives from a past answer of yours closes the
// question as the answerer's, its cite and its history row kept: never
// yours, so ReviseAnswer refuses it, and it is refused once the question is
// answered, on another revision, or citing itself.
func TestAnAnswerFromPastAnswersIsTheAnswerersWithItsCite(t *testing.T) {
	t.Parallel()
	r, clk := openAt(t)
	ctx := t.Context()
	old := answeredOnce(t, r, "PR-12801")
	cite := questionOf(t, r, old.ID, 1, 0)
	task := createTask(t, r, "PR-12802")
	if err := r.ReplaceQuestions(ctx, task.ID, 1, askTwo()); err != nil {
		t.Fatal(err)
	}
	self := questionOf(t, r, task.ID, 1, 0)
	if err := r.AnswerFromPast(ctx, task.ID, 1, 0, "Seven days before it expires", self.ID); !errors.Is(err, registry.ErrConflict) {
		t.Errorf("an answer citing its own question: %v, want ErrConflict", err)
	}
	if err := r.AnswerFromPast(ctx, task.ID, 2, 0, "Seven days before it expires", cite.ID); !errors.Is(err, registry.ErrStaleRevision) {
		t.Errorf("an answer to revision 2: %v, want ErrStaleRevision", err)
	}
	clk.Add(time.Minute)
	if err := r.AnswerFromPast(ctx, task.ID, 1, 0, "Seven days before it expires", cite.ID); err != nil {
		t.Fatal(err)
	}
	q := questionOf(t, r, task.ID, 1, 0)
	if !q.FromPast() || q.Overridden() || q.CiteID != cite.ID || q.State != registry.QuestionAnswered || !q.TookRecommendation ||
		!q.Answered.Equal(t0.Add(time.Minute)) {
		t.Fatalf("the question %+v, want answered from past answers, citing %d, its recommendation taken", q, cite.ID)
	}
	if h, err := r.AnswerHistory(ctx, q.ID); err != nil || len(h) != 1 || h[0].By != registry.AnsweredByPast {
		t.Fatalf("history %+v, %v: want the answerer's one row", h, err)
	}
	if err := r.AnswerFromPast(ctx, task.ID, 1, 0, "One day before it expires", cite.ID); !errors.Is(err, registry.ErrConflict) {
		t.Errorf("a second answer from past answers: %v, want ErrConflict", err)
	}
	if err := r.ReviseAnswer(ctx, task.ID, 1, 0, "One day before it expires"); !errors.Is(err, registry.ErrConflict) {
		t.Errorf("ReviseAnswer of the answerer's answer: %v, want ErrConflict", err)
	}
	if mine := questionOf(t, r, old.ID, 1, 0); mine.AnsweredBy != registry.AnsweredByYou || mine.CiteID != 0 {
		t.Errorf("your own answer %+v, want yours, citing nothing", mine)
	}
}

// Your override makes the answer yours from its time, keeps the cite it
// overrode (Overridden) and both rows of the history, in any revision; an
// answer that is yours already, or an open question, is refused.
func TestAnOverrideMakesTheAnswerYoursAndKeepsTheCite(t *testing.T) {
	t.Parallel()
	r, clk := openAt(t)
	ctx := t.Context()
	old := answeredOnce(t, r, "PR-12803")
	cite := questionOf(t, r, old.ID, 1, 0)
	task := createTask(t, r, "PR-12804")
	if err := r.ReplaceQuestions(ctx, task.ID, 1, askTwo()); err != nil {
		t.Fatal(err)
	}
	if err := r.AnswerFromPast(ctx, task.ID, 1, 0, "Seven days before it expires", cite.ID); err != nil {
		t.Fatal(err)
	}
	q := questionOf(t, r, task.ID, 1, 0)
	if err := r.OverrideAnswer(ctx, questionOf(t, r, task.ID, 1, 1).ID, "Yes"); !errors.Is(err, registry.ErrConflict) {
		t.Errorf("an override of an open question: %v, want ErrConflict", err)
	}
	if err := r.ReplaceQuestions(ctx, task.ID, 2, nil); err != nil { // a newer revision: the override works on any
		t.Fatal(err)
	}
	clk.Add(time.Hour)
	if err := r.OverrideAnswer(ctx, q.ID, "One day before it expires"); err != nil {
		t.Fatal(err)
	}
	got := questionOf(t, r, task.ID, 1, 0)
	if got.FromPast() || !got.Overridden() || got.CiteID != cite.ID || got.Answer != "One day before it expires" || got.TookRecommendation ||
		!got.Answered.Equal(t0.Add(time.Hour)) {
		t.Fatalf("the question %+v, want your answer from the override's time, the cite kept", got)
	}
	h, err := r.AnswerHistory(ctx, q.ID)
	if err != nil || len(h) != 2 || h[0].By != registry.AnsweredByPast || h[1].By != registry.AnsweredByYou {
		t.Fatalf("history %+v, %v: want the answerer's row, then yours", h, err)
	}
	if err := r.OverrideAnswer(ctx, q.ID, "Seven days before it expires"); !errors.Is(err, registry.ErrConflict) {
		t.Errorf("a second override: %v, want ErrConflict (the answer is yours)", err)
	}
	if err := r.OverrideAnswer(ctx, 9999, "Yes"); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("an override of no question: %v, want ErrNotFound", err)
	}
}

// The outcomes the answerer's fall back to shadow counts, newest first:
// each answer it gave (missed once you overrode it), and each shadow answer
// once you answered its question (the newest row of its text), missed when
// your answer is not its label; one you have not answered is not settled.
func TestPastOutcomesSettleLiveAndShadowAnswersNewestFirst(t *testing.T) {
	t.Parallel()
	r, clk := openAt(t)
	ctx := t.Context()
	old := answeredOnce(t, r, "PR-12805")
	cite := questionOf(t, r, old.ID, 1, 0)

	kept := createTask(t, r, "PR-12806")
	if err := r.ReplaceQuestions(ctx, kept.ID, 1, askTwo()); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	if err := r.AnswerFromPast(ctx, kept.ID, 1, 0, "Seven days before it expires", cite.ID); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	if err := r.AnswerFromPast(ctx, kept.ID, 1, 1, "Yes", cite.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.OverrideAnswer(ctx, questionOf(t, r, kept.ID, 1, 1).ID, "No"); err != nil {
		t.Fatal(err)
	}

	shadow := createTask(t, r, "PR-12807")
	if err := r.ReplaceQuestions(ctx, shadow.ID, 1, askTwo()); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	for idx, label := range []string{"Seven days before it expires", "Yes"} {
		if err := r.RecordShadow(ctx, questionOf(t, r, shadow.ID, 1, idx).ID, label, cite.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Carried to revision 2 before your answer: the newest row settles it.
	if err := r.ReplaceQuestions(ctx, shadow.ID, 2, askTwo()); err != nil {
		t.Fatal(err)
	}
	if err := r.AnswerBatch(ctx, shadow.ID, 2, map[int]string{0: "one day before it expires."}); err != nil {
		t.Fatal(err)
	}
	got, err := r.PastOutcomes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, o := range got {
		w := "live"
		if o.Shadow {
			w = "shadow"
		}
		if o.Missed {
			w += " missed"
		}
		words = append(words, w)
	}
	if want := "shadow missed, live missed, live"; strings.Join(words, ", ") != want {
		t.Fatalf("outcomes %s, want %s (the shadow of a question you did not answer is not settled)", strings.Join(words, ", "), want)
	}
	if got[0].Cite != cite.ID || got[0].TaskID != shadow.ID || !got[0].At.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("the newest outcome %+v, want the shadow's at its time, citing %d", got[0], cite.ID)
	}
}

// answers.md names the answer the answerer gave by its cite's place, never
// its words: in this task by its revision and position, in another by the
// task's id too; an unknown cite is "another question".
func TestAnswersMarkdownNamesACitedAnswerByPlace(t *testing.T) {
	t.Parallel()
	q := registry.Question{ID: 9, TaskID: 2, Revision: 2, Index: 0, Text: "One PR or two?", State: registry.QuestionAnswered,
		Answer: "One PR", AnsweredBy: registry.AnsweredByPast, CiteID: 4, RaisedBy: "fx-judge"}
	other := map[int64]registry.Question{4: {ID: 4, TaskID: 11, Revision: 1, Index: 1, Text: "SECRET WORDS of task 11", Answer: "MORE WORDS"}}
	md := registry.AnswersMarkdownCited([]registry.Question{q}, other)
	if !strings.Contains(md, "from the operator's answer in task 11 (revision 1, question 2), not his word on this question") ||
		strings.Contains(md, "WORDS") {
		t.Errorf("answers.md:\n%s\nwant the cite by its place in task 11, none of its words", md)
	}
	same := map[int64]registry.Question{4: {ID: 4, TaskID: 2, Revision: 1, Index: 0}}
	if md := registry.AnswersMarkdownCited([]registry.Question{q}, same); !strings.Contains(md, "to question 1 of revision 1 of this task") {
		t.Errorf("answers.md:\n%s\nwant the cite by its place in this task", md)
	}
	if md := registry.AnswersMarkdown([]registry.Question{q}); !strings.Contains(md, "from the operator's answer to another question") {
		t.Errorf("answers.md:\n%s\nwant an unknown cite named as another question", md)
	}
}

// Migration 12 on a file an older binary left: every answer there is
// yours, with no cite, and no shadow answer is recorded.
func TestThePastAnswersMigrationMakesEveryOlderAnswerYours(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "factory.db")
	writeVersion1(t, path)
	r, err := registry.Open(path, registry.Options{})
	if err != nil {
		t.Fatalf("Open of a version 1 file: %v", err)
	}
	defer r.Close()
	qs, err := r.AnsweredSince(t.Context(), time.Time{})
	if err != nil || len(qs) == 0 {
		t.Fatalf("AnsweredSince = %d rows, %v; want the older file's answers", len(qs), err)
	}
	for _, q := range qs {
		if q.AnsweredBy != registry.AnsweredByYou || q.CiteID != 0 {
			t.Errorf("question %d answered by %q citing %d, want yours, no cite", q.ID, q.AnsweredBy, q.CiteID)
		}
		h, err := r.AnswerHistory(t.Context(), q.ID)
		if err != nil || len(h) == 0 || h[0].By != registry.AnsweredByYou {
			t.Errorf("question %d history %+v, %v: want yours", q.ID, h, err)
		}
	}
	if out, err := r.PastOutcomes(t.Context()); err != nil || len(out) != 0 {
		t.Errorf("PastOutcomes = %+v, %v; want none", out, err)
	}
}
