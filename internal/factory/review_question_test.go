package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
)

// logFindingBody is a judge's finding in its comment form: its title in
// bold, its trigger, its reproduction in a fenced block and its Fix.
func logFindingBody(fix string) string {
	return "**[P2] Should the API request log show when collection is disabled?**\n\n" +
		"With collection off, the log page shows an empty table, and a merchant cannot distinguish zero calls from no logging at all. " +
		strings.Repeat("The page reads the same for a quiet week and for a site that turned logging off. ", 6) + "\n\n" +
		"**Reproduce** (`spec/requests/api_request_logs_spec.rb:40`)\n\n" +
		"```ruby\nsite.update!(api_log_collection: false)\nget \"/api_request_logs\"\n```\n\n" +
		"**Fix**\n\n" + fix
}

// logQuestion is the finding of logFindingBody with fix as a review item.
func logQuestion(fix string) ReviewItem {
	return ReviewItem{ID: "F3", Severity: "P2", Title: "Should the API request log show when collection is disabled?",
		Path: "app/controllers/api_request_logs_controller.rb", Line: 12, Question: true, Body: logFindingBody(fix)}
}

// A question raised from a finding keeps the whole finding: its place on a
// line of its own, then the body without its title (the question's text is
// the title), every line of it, where the context was clipped at 600 runes
// with the place and the title on its first line. Only a context past 16
// KB, which no real finding reaches, is cut, saying so and naming the
// review file that keeps it whole.
func TestAQuestionFromAFindingKeepsTheWholeFinding(t *testing.T) {
	q := logQuestion("Show a note above the table while collection is off. This is the author's call.")
	got := reviewQuestion(q, 8, 8)
	body := strings.TrimPrefix(logFindingBody("Show a note above the table while collection is off. This is the author's call."),
		"**[P2] Should the API request log show when collection is disabled?**\n\n")
	if want := "app/controllers/api_request_logs_controller.rb:12\n\n" + body; got.Context != want {
		t.Errorf("context:\n%s\nwant:\n%s", got.Context, want)
	}
	if got.Text != q.Title || strings.Contains(got.Context, q.Title) || got.Evidence != "round 8 of the local review (review-8.json)" {
		t.Errorf("text %q, evidence %q, context naming the title: %v", got.Text, got.Evidence, strings.Contains(got.Context, q.Title))
	}
	q.Body = strings.Repeat("x", 20<<10)
	if got := reviewQuestion(q, 3, 3); len(got.Context) > questionContextMax+100 ||
		!strings.HasSuffix(got.Context, "(cut at 16 KB: the whole finding is in review-3.json)") {
		t.Errorf("a context of %d bytes ends %q, want it cut at 16 KB naming review-3.json", len(got.Context), got.Context[len(got.Context)-80:])
	}
}

// A finding whose Fix names one change, leaving nothing to the author,
// recommends "change it", its why the Fix's first sentence on one line; one
// whose Fix ends with the author's call, its apostrophe typed or
// typographic ("author’s", U+2019, as a judge may write it), or that has
// none, recommends nothing and says why once, never "no recommendation:"
// again.
func TestAFindingsFixRecommendsChangeIt(t *testing.T) {
	got := reviewQuestion(logQuestion("Show a note above the table while\ncollection is off. Keep the table as it is."), 1, 1)
	if got.Recommended == nil || got.Options[*got.Recommended].Label != changeIt || got.Why != "Show a note above the table while collection is off." {
		t.Errorf("recommended %v, why %q, want change it with the Fix's first sentence", got.Recommended, got.Why)
	}
	for fix, why := range map[string]string{
		"Show a note, or hide the page. This is the author's call.": "the review's fix leaves the choice to the author",
		"Show a note, or hide the page. This is the author’s call.": "the review's fix leaves the choice to the author",
		"": "the review names no fix to recommend",
	} {
		q := logQuestion(fix)
		if fix == "" {
			q.Body = "The ticket says nothing of it."
		}
		got := reviewQuestion(q, 1, 1)
		if got.Recommended != nil || got.Why != why || strings.HasPrefix(got.Why, "no recommendation") {
			t.Errorf("fix %q: recommended %v, why %q, want none: %q", fix, got.Recommended, got.Why, why)
		}
	}
}

// The question card's header names what goes on after the answers at the
// task's stage: coding starts after a gate before coding, the local review
// goes on at the local review.
func TestTheQuestionCardNamesWhatGoesOnAfterTheAnswersAtItsStage(t *testing.T) {
	cfg := &config.Config{}
	cfg.Factory.Kinds = map[string]config.FactoryKind{"bug": {Stages: []config.FactoryStage{
		{Name: "report", Type: config.FactoryStageAgents}, {Name: "questions", Type: config.FactoryStageGate},
		{Name: "coding", Type: config.FactoryStageAgents}, {Name: "local_review", Type: config.FactoryStageReview}}}}
	s := &screen{cfg: cfg}
	for stage, want := range map[string]string{"questions": "coding starts", "local_review": "the local review goes on", "coding": "coding goes on"} {
		if got := s.questionsAfter(registry.Task{Kind: "bug", Stage: stage}); got != want {
			t.Errorf("at %s: %q, want %q", stage, got, want)
		}
	}
}
