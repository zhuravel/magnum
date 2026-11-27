package stats_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/stats"
)

// prsQuestion is a process question, its first option recommended.
func prsQuestion(text string) registry.Question {
	return registry.Question{Text: text, Options: []registry.Option{{Label: "one PR"}, {Label: "two PRs"}}, Recommended: 0, RaisedBy: "fx-judge"}
}

// The answers the factory's answerer gave from your past answers stay out of
// the take rate, which counts your own answers: a line of their own counts
// them, those you overrode and the share kept. One you overrode is your
// answer, counted in the take rate by what you answered; one it kept is no
// batch of yours.
func TestStatsKeepTheTakeRateApartFromPastAnswers(t *testing.T) {
	t.Parallel()
	r, clk := openClocked(t)
	ctx := t.Context()
	old := createTask(t, r, "PR-12840")
	if err := r.ReplaceQuestions(ctx, old.ID, 1, []registry.Question{prsQuestion("How many PRs should the export ship as?")}); err != nil {
		t.Fatal(err)
	}
	if err := r.AnswerBatch(ctx, old.ID, 1, map[int]string{0: "one PR"}); err != nil {
		t.Fatal(err)
	}
	qs, err := r.Questions(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	cite := qs[0].ID

	task := createTask(t, r, "PR-12841")
	clk.Set(t0.Add(time.Hour))
	if err := r.ReplaceQuestions(ctx, task.ID, 1, []registry.Question{prsQuestion("How many PRs should the reminder ship as?")}); err != nil {
		t.Fatal(err)
	}
	if err := r.AnswerFromPast(ctx, task.ID, 1, 0, "one PR", cite); err != nil {
		t.Fatal(err)
	}
	mine, err := r.Questions(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.OverrideAnswer(ctx, mine[0].ID, "two PRs"); err != nil { // overridden: your answer, which took no recommendation
		t.Fatal(err)
	}
	clk.Set(t0.Add(2 * time.Hour))
	if err := r.ReplaceQuestions(ctx, task.ID, 2, []registry.Question{prsQuestion("Does the reminder ship as one PR with the export?")}); err != nil {
		t.Fatal(err)
	}
	if err := r.AnswerFromPast(ctx, task.ID, 2, 0, "one PR", cite); err != nil { // kept
		t.Fatal(err)
	}

	rep, err := stats.ComputeAt(ctx, r, time.Time{}, t0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Take == nil || rep.Take.Questions != (stats.Take{Of: 2, Took: 1}) {
		t.Fatalf("take %+v, want your two answers alone: 1 of 2 took the recommendation", rep.Take)
	}
	if rep.Past == nil || *rep.Past != (stats.PastTotals{Answered: 2, Overridden: 1, Kept: 1}) {
		t.Fatalf("past answers %+v, want 2 answered, 1 overridden, 1 kept", rep.Past)
	}
	i := slices.IndexFunc(rep.Tasks, func(ts stats.TaskStats) bool { return ts.Key == "PR-12841" })
	if i < 0 || rep.Tasks[i].AnswerBatches != 1 {
		t.Fatalf("tasks %+v, want PR-12841 with 1 batch of yours (its kept answer is none)", rep.Tasks)
	}
	if md := rep.Markdown(); !strings.Contains(md, "Answered from your past answers: 2, overridden 1 (50% kept).") ||
		!strings.Contains(md, "Questions that carried a recommendation and were answered: 1 of 2 took it (50%).") {
		t.Errorf("the markdown lacks the past answers' line or the take rate of yours:\n%s", md)
	}
	js, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"past_answers":{"answered":2,"overridden":1,"kept":1}`; !strings.Contains(string(js), want) {
		t.Errorf("the JSON lacks %s:\n%s", want, js)
	}
}
