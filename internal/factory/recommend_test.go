package factory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// planner is the role a recommendation turn of task asks, as it runs.
func (r *reviewRig) planner(task registry.Task) string {
	r.t.Helper()
	role, ok := r.e.recommender(task)
	if !ok {
		r.t.Fatal("the kind has no planner")
	}
	runAs, err := r.rt.RunsAs(task, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return runAs.Name
}

// recommends writes the role's recommendations.json for task: recs, each
// [question, option, why].
func (r *reviewRig) recommends(task registry.Task, recs ...[3]string) {
	r.t.Helper()
	var out []recommendation
	for _, rec := range recs {
		out = append(out, recommendation{Question: rec[0], Option: rec[1], Why: rec[2]})
	}
	b, err := json.Marshal(out)
	if err != nil {
		r.t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.taskFile(task.ID, recommendOutFile, string(b))
}

// cardQuestion is the first question of task's question card.
func (r *reviewRig) cardQuestion(task registry.Task) (forming, why string, recommended int) {
	r.t.Helper()
	_, cards := r.screenRow(r.reload(task.ID))
	if cards.Question == nil || len(cards.Question.Questions) == 0 {
		r.t.Fatal("no question card")
	}
	q := cards.Question.Questions[0]
	return q.Forming, q.Why, q.Recommended
}

// A product question whose finding gives no recommendation shows at once,
// its card saying that the planner forms one (up to 10 minutes): one short
// turn of the planner, as the task runs it, beside the task's liaison, gets
// the question and writes its recommendation, which reaches the card with
// its why, and the planner's session is parked after it.
func TestAFormedRecommendationReachesTheCard(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	task, _ := r.reviewTask("PR-12621")
	r.toStopAtLimit(task, 1)
	role := r.planner(task)
	asks := r.rt.askCalls()
	if len(asks) != 1 || asks[0].role != role || !strings.Contains(asks[0].prompt, recommendInFile) || !strings.Contains(asks[0].prompt, recommendOutFile) {
		t.Fatalf("asks %+v, want one of %s naming %s and %s", asks, role, recommendInFile, recommendOutFile)
	}
	if forming, _, rec := r.cardQuestion(task); forming != role+", up to 10 minutes" || rec != -1 {
		t.Fatalf("the card forms %q (recommended %d), want %q while the turn runs", forming, rec, role+", up to 10 minutes")
	}
	r.recommends(task, [3]string{refundQuestion.Title, keepIt, "The ticket keeps refunds out of this change."})
	r.run(2, nil)
	forming, why, rec := r.cardQuestion(task)
	if forming != "" || rec != 1 || why != "The ticket keeps refunds out of this change." {
		t.Errorf("the card forms %q, recommends %d (%q), want keep it with its why", forming, rec, why)
	}
	if ends := r.rt.endAskCalls(); !slices.Equal(ends, []string{itoa(task.ID) + "/" + role}) {
		t.Errorf("parks %q, want the planner's", ends)
	}
	r.run(2, nil)
	if n := len(r.rt.askCalls()); n != 1 {
		t.Errorf("%d asks, want one: a question gets one turn", n)
	}
}

// A turn that gives no recommendation within its 10 minutes ends: the card
// says so, once, and the question waits for your answer as it did.
func TestARecommendationNoneWithinItsBoundSaysSo(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	task, _ := r.reviewTask("PR-12622")
	r.toStopAtLimit(task, 1)
	role := r.planner(task)
	r.clock.Add(recommendBound + time.Second)
	r.run(2, nil)
	forming, why, rec := r.cardQuestion(task)
	if forming != "" || rec != -1 || why != role+" gave none within 10 minutes" {
		t.Errorf("the card forms %q, recommends %d (%q), want none, with the bound's words", forming, rec, why)
	}
	if got := r.reload(task.ID); got.WaitsWhat != stopWait {
		t.Errorf("task waits %q, want the question", got.WaitsWhat)
	}
}

// An answer you give before the recommendation arrives stands: the late
// recommendation changes nothing of the answered question, and the stop
// went on by your answer.
func TestAnAnswerBeforeTheRecommendationStands(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	task, _ := r.reviewTask("PR-12623")
	got := r.toStopAtLimit(task, 1)
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: got.QuestionRev, Answers: map[int]string{0: changeIt}})
	r.recommends(task, [3]string{refundQuestion.Title, keepIt, "The ticket keeps refunds out of this change."})
	r.run(2, nil)
	qs := r.newestQuestions(task.ID)
	if len(qs) != 1 || qs[0].State != registry.QuestionAnswered || qs[0].Answer != changeIt || qs[0].Recommended != -1 {
		t.Fatalf("questions %+v, want your change it standing, no recommendation after it", qs)
	}
	if r.fixPrompts() != 1 {
		t.Errorf("%d writer prompts, want the go-on's fix turn", r.fixPrompts())
	}
}

// A planner that declines to recommend an answer gives its own reason (the
// prompt asks it to say what you must decide), and the card shows that
// reason, once, never the turn's count ("recommended an answer to 0 of
// 1"): the turn's words are only for a question it did not answer.
func TestAPlannersReasonForNoRecommendationReachesTheCard(t *testing.T) {
	r := newReviewRig(t, result(capFinding(1, "P2"), refundQuestion))
	task, _ := r.reviewTask("PR-12629")
	r.toStopAtLimit(task, 1)
	own := "Whether refunds show here is the product's call: the ticket and the plan say nothing of it."
	r.recommends(task, [3]string{refundQuestion.Title, "", own})
	r.run(2, nil)
	if qs := r.newestQuestions(task.ID); len(qs) != 1 || qs[0].Recommended != -1 || qs[0].Why != own {
		t.Fatalf("questions %+v, want no option, with the planner's reason", qs)
	}
	if forming, why, rec := r.cardQuestion(task); forming != "" || rec != -1 || why != own {
		t.Errorf("the card forms %q, recommends %d with why %q, want none with the planner's reason %q", forming, rec, why, own)
	}
}
