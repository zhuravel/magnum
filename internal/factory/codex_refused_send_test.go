package factory

import (
	"fmt"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// A refusal the runtime read in a session of the task's with no run to end
// (runtime.SurfaceSession: an idle session an observe pass read, an earlier
// one read before a Codex role starts) is the task's, as a liaison's is: it
// marks the task never for Codex, never reaches the stage as a run of its
// own, and drops the agents stage's run, so the next pass quits the task's
// Codex sessions and runs the role as its Claude fallback.
func TestASessionsRefusalWithNoRunMarksTheTaskAndDropsTheAgentsStagesRun(t *testing.T) {
	h := newHarness(t)
	task := h.kindTask("PR-12650", "bug", "investigate")
	h.startStage(task)
	if _, ok := h.e.agentRuns[task.ID]; !ok {
		t.Fatal("no run of the task's agents stage at work")
	}
	h.rt.mu.Lock()
	h.rt.events = append(h.rt.events, runtime.Event{TaskID: task.ID, Role: "fx-cause", Kind: runtime.EventRefused,
		Reason: "codex: helper agent 019d-late: this content was flagged for possible cybersecurity risk", Surface: runtime.SurfaceSession})
	h.rt.mu.Unlock()
	h.e.observe(h.ctx)
	h.rt.setEvents(nil)
	if !h.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked after its session's refusal")
	}
	if box := h.e.inbox[task.ID]; len(box) != 0 {
		t.Fatalf("the task's inbox %+v, want the refusal kept from its stage: it ends no run of the stage's", box)
	}
	if _, ok := h.e.agentRuns[task.ID]; ok {
		t.Fatal("the agents stage's run built before the mark is still kept after the session's refusal")
	}
	h.tick()
	if got := h.rt.codexQuits(); !slices.Equal(got, []int64{task.ID}) {
		t.Fatalf("QuitCodex calls %v, want the task's at the pass after the refusal", got)
	}
	if launches := h.rt.launchedRoles(); len(launches) != 2 || !slices.Equal(launches[1], []string{"fx-cause-claude"}) {
		t.Fatalf("launches %v, want the fallback fx-cause-claude after the first", launches)
	}
}

// A stage's prompt the runtime did not send because the role's Codex
// session holds a refusal (agents.ErrCodexRefused: nothing typed, the run
// ended refused and its event queued) is a wait for the role's fallback,
// never a failed send of the stage's: the task is not failed, its pass is
// held, and the refusal's event, at the next observe pass, runs the role
// as its fallback.
func TestAStagePromptARefusedCodexSessionTookNothingOfIsAWaitForTheFallback(t *testing.T) {
	h := newHarness(t)
	h.rt.mu.Lock()
	h.rt.sendErrFor = map[string]error{"fx-cause": fmt.Errorf("send to fx-cause: %w", &agents.RefusedError{Session: 3, Role: "fx-cause",
		End: agents.TurnError{Message: "this content was flagged for possible cybersecurity risk", Info: "cyber_policy", Helper: "019d-late"}})}
	h.rt.mu.Unlock()
	task := h.kindTask("PR-12651", "bug", "investigate")
	h.startStage(task)
	got := h.reload(task.ID)
	if got.State == registry.TaskFailed || got.State == registry.TaskNeedsYou {
		t.Fatalf("the task is %s (%q), want it held: a refused session's send is no failure", got.State, got.WaitsWhat)
	}
	if want := "the fx-cause agent was refused by Codex; its fallback takes the role"; got.WaitsWho != waitAgent || got.WaitsWhat != want {
		t.Fatalf("the task waits on %q for %q, want %q for %q", got.WaitsWho, got.WaitsWhat, waitAgent, want)
	}
	h.rt.mu.Lock()
	h.rt.sendErrFor = nil
	h.rt.events = append(h.rt.events, runtime.Event{TaskID: task.ID, Role: "fx-cause", RunID: "r-refused", Kind: runtime.EventRefused,
		Reason: "codex: helper agent 019d-late: this content was flagged for possible cybersecurity risk"})
	h.rt.mu.Unlock()
	h.e.observe(h.ctx)
	h.rt.setEvents(nil)
	h.tick()
	if !h.reload(task.ID).CodexNever {
		t.Fatal("the task is not marked after the refusal")
	}
	if launches := h.rt.launchedRoles(); len(launches) < 2 || !slices.Contains(launches[len(launches)-1], "fx-cause-claude") {
		t.Fatalf("launches %v, want the fallback fx-cause-claude launched after the refusal", launches)
	}
}
