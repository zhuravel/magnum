package tui

import (
	"errors"
	"testing"
)

// The rows say "refused" only where a daemon refused an action, as its
// result says (ActionResult.Refused), and "failed" for every other
// failure: a request of magnum's the CLI failed itself, no daemon answering
// its wake-up, came back failed, and is no refusal. Before, any failed
// request in the result read "refused".
func TestARequestTheCLIWithdrewReadsFailed(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.act.fixErr, h.act.fixWithdrawn = errors.New("nothing was queued: no daemon is running"), true
	h.press("g")
	h.selectRow("PR-12320")
	h.press("f", "y", "j")
	line := h.rowLineOf("PR-12320")
	mustContain(t, line, "fix failed "+h.clock.at.Format("15:04")+" (! says why)")
	mustNotContain(t, line, "refused")
}

// A batch of answers the factory daemon refused leaves the task's row
// "answers refused", red, with ! saying why.
func TestARefusedAnswerBatchReadsAnswersRefused(t *testing.T) {
	h := testFactory(t, 200, 40)
	h.act.answerErr, h.act.answerRefused = errors.New("PR-12345 waits on no questions: nothing was answered"), true
	h.open("PR-12345")
	h.press("2", "1", "y", "esc", "esc", "g", "G")
	mustContain(t, h.rowLineOf("PR-12345"), "answers refused "+h.clock.at.Format("15:04")+" (! says why)")
}

// The override from past answers marks its task's row as every request
// does: "sending override" while it runs, "override refused" once the
// factory daemon refused it.
func TestTheOverrideMarksItsTaskRow(t *testing.T) {
	h := testPastFactory(t)
	h.act.overrideErr = errors.New("question 1 of revision 3 is no past answer any more")
	h.open("PR-12345")
	h.press("backspace", "j", "o")
	next, cmd := h.m.Update(keyMsg("y"))
	h.m = next.(factoryModel)
	if m, ok := h.m.rowMarks(fvHome)[2]; !ok || m.long != "sending override 0:00" {
		t.Fatalf("PR-12345's mark while the override runs: %+v, want sending override", m)
	}
	h.run(cmd)
	if m := h.m.rowMarks(fvHome)[2]; m.kind != markFailed || m.long != "override refused "+h.clock.at.Format("15:04")+" (! says why)" {
		t.Errorf("PR-12345's mark after the refusal: %+v, want override refused", m)
	}
}
