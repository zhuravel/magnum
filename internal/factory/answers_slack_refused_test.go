package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// sendRaw sends payload as a request of kind, as any program that writes the
// requests table could, and returns it as the tick left it.
func (h *harness) sendRaw(kind string, payload map[string]any) registry.Request {
	h.t.Helper()
	id, err := h.reg.EnqueueRequest(h.ctx, kind, payload)
	if err != nil {
		h.t.Fatal(err)
	}
	h.tick()
	q, err := h.reg.RequestByID(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return q
}

// An answer that says it comes from Slack and names no click, no user and no
// button is refused, and the question stays open.
func TestAnAnswerFromSlackThatNamesNoClickIsRefused(t *testing.T) {
	h := newHarness(t)
	task := h.gateTask("PR-12640", "feature", whenQuestion)
	h.tick()
	q := h.sendRaw(ReqAnswer, map[string]any{"TaskID": task.ID, "Revision": 1, "Surface": "slack",
		"Answers": map[int]string{0: whenQuestion.Options[0].Label}})
	if q.State != registry.RequestFailed {
		t.Fatalf("the request is %s: %q, want it refused", q.State, q.Result)
	}
	if qs := h.newestQuestions(task.ID); qs[0].State != registry.QuestionOpen {
		t.Errorf("the question is %s (%q), want it open", qs[0].State, qs[0].Answer)
	}
}

// Only an answer comes from Slack: any other request of that surface does
// nothing.
func TestNoOtherRequestIsTakenFromSlack(t *testing.T) {
	h := newHarness(t)
	task := h.gateTask("PR-12641", "feature", whenQuestion)
	h.tick()
	before := h.reload(task.ID)
	for _, kind := range []string{ReqStop, ReqRetry, ReqDecide, ReqOverride, ReqTalk, ReqLetGo, ReqFixDecide} {
		q := h.sendRaw(kind, map[string]any{"TaskID": task.ID, "Surface": "slack"})
		if q.State != registry.RequestFailed || !strings.Contains(q.Result, "Slack") {
			t.Errorf("a %s from Slack is %s: %q, want it refused as one", kind, q.State, q.Result)
		}
	}
	if got := h.reload(task.ID); got.State != before.State || got.WaitsWhat != before.WaitsWhat {
		t.Errorf("the task is %s waiting %q, want %s waiting %q", got.State, got.WaitsWhat, before.State, before.WaitsWhat)
	}
}
