package agents

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// Retell types into the agent of a run whose turn ended, within that run,
// and puts the run back at work: the observe pass ends the same run again
// once the agent ends the turn the text starts. A run still at work is no
// run to retell: nothing is typed.
func TestRetellPutsAnEndedRunBackAtWorkUntilItsNextTurnEnds(t *testing.T) {
	e := newEnv(t)
	tr := e.claudeTranscript()
	id := e.promptClaude()
	at := e.clock.Now()
	if err := e.m.Retell(e.ctx, e.run1(id), "Rewrite your report."); err == nil {
		t.Fatal("Retell of a run at work typed into it")
	}
	tr.add(humanPrompt(at, reviewPrompt), assistantSays(at.Add(time.Minute), "Report written."), turnEnded(at.Add(time.Minute)))
	e.clock.Add(4 * time.Minute)
	if o := e.idleTicks(2); o.Kind != ObsCompleted || o.Run == nil || o.Run.ID != id {
		t.Fatalf("the run's end = %+v, want completed", o)
	}
	const text = "Your report does not fit the format: rewrite it."
	if err := e.m.Retell(e.ctx, e.run1(id), text); err != nil {
		t.Fatal(err)
	}
	if r := e.run1(id); r.State != store.RunWorking || r.EndedAt != nil {
		t.Fatalf("the retold run is %s, ended at %v; want it at work", r.State, r.EndedAt)
	}
	at = e.clock.Now()
	tr.add(humanPrompt(at, text), assistantSays(at.Add(time.Minute), "Rewritten."), turnEnded(at.Add(time.Minute)))
	e.clock.Add(4 * time.Minute)
	if o := e.idleTicks(2); o.Kind != ObsCompleted || o.Run == nil || o.Run.ID != id {
		t.Fatalf("the retold run's end = %+v, want the same run completed", o)
	}
	if e.m.TypedDuringRun(e.ctx, e.run1(id)) {
		t.Error("magnum's retold text read as someone's typing")
	}
}

// Retell of a run still at work types nothing: the run's state is checked
// before the text goes to its agent, not after it, where the failed
// transition would leave the text typed into a turn that has not ended.
// Mutant: the check of the run's state removed.
func TestRetellOfARunAtWorkTypesNothing(t *testing.T) {
	e := newEnv(t)
	id := e.promptClaude()
	before := e.typedCounts()
	if err := e.m.Retell(e.ctx, e.run1(id), "Rewrite your report."); err == nil {
		t.Fatal("Retell of a run at work was accepted")
	}
	if after := e.typedCounts(); after != before {
		t.Errorf("magnum typed %+v into the pane of a run at work, had typed %+v", after, before)
	}
	if r := e.run1(id); r.State != store.RunWorking {
		t.Errorf("the run is %s, want it still at work", r.State)
	}
}
