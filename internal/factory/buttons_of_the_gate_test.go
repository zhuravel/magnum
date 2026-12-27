package factory

import (
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/waitact"
)

// What the gate asks is what the message in Slack offers (waitact): an
// agent's question gets a button per option, and the lone question that
// coding went on, which holds the push, gets none.
func TestTheGatesOwnQuestionsGetTheButtonsTheyMay(t *testing.T) {
	shown := func(h *harness, qs []registry.Question) waitact.Ask {
		t.Helper()
		if len(qs) == 0 {
			t.Fatal("the gate asked nothing")
		}
		asked, err := AskedOfOthers(h.layout, qs[0].TaskID, qs[0].Revision, qs)
		if err != nil {
			t.Fatal(err)
		}
		a, ok := waitact.Of(qs, qs[0].Revision, asked)
		if !ok {
			t.Fatalf("no question of %+v is open", qs)
		}
		return a
	}
	h, qs := slackTask(t, "PR-12671", whenQuestion)
	a := shown(h, qs)
	if len(a.Choices) != 6 || a.Choices[0].Option != whenQuestion.Options[0].Label || a.Choices[0].Style != buttonwire.StylePrimary {
		t.Errorf("the choices are %+v, want both options, the form and three reminders", a.Choices)
	}
	h = newHarness(t)
	h.buttonsOn()
	task := h.loneGate("PR-12672", "feature", criticQuestion)
	h.tick()
	qs = h.newestQuestions(task.ID)
	a = shown(h, qs)
	if qs[0].Kind != registry.QuestionPushHold || len(a.Choices) != 0 || slices.ContainsFunc(a.Options, func(o buttonwire.Option) bool { return !o.OnlyInMagnum }) {
		t.Errorf("the question that holds the push is %q with choices %+v and options %+v, want no button", qs[0].Kind, a.Choices, a.Options)
	}
}
