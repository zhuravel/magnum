package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// askPrompt is the prompt the rig's asks hand the role.
const askPrompt = "You recommend answers to the local review's product questions: read recommend-questions.json in the task's folder."

// askAgent is the name of role's agent that Ask starts for the rig's task,
// on its liaison's row.
func (g *rig) askAgent(role string) string {
	return agents.TaggedAgentName(Tag, "factory-liaison/liaison", int(g.task.ID), agents.Role(role))
}

// Ask asks the engine's check first (GuardAsks; DECISIONS "The
// recommendation turn honors the Codex flag"), with the role as the task
// runs it: a refusal starts and prompts nothing and says why, and a wait
// (the flag cannot be read) is a *WaitError, as a pause's. A check that lets
// it start starts the role beside the task's liaison and prompts it once.
func TestAskAsksTheEnginesCheckFirst(t *testing.T) {
	g := newRig(t)
	role := g.role("fx-cause")
	refused := errors.New("fx-cause is off for this task (it runs on Codex, and example/shop#7 is flagged)")
	var asked []string
	g.r.GuardAsks(func(_ context.Context, task registry.Task, r config.Role) error {
		if task.ID != g.task.ID {
			t.Errorf("the check was asked of task %d, want %d", task.ID, g.task.ID)
		}
		asked = append(asked, r.Name)
		return refused
	})
	if _, err := g.r.Ask(g.ctx, g.task, role, askPrompt); !errors.Is(err, refused) {
		t.Fatalf("Ask with the check refusing = %v, want the refusal", err)
	}
	if !slices.Equal(asked, []string{"fx-cause"}) {
		t.Fatalf("the check was asked of %v, want fx-cause once", asked)
	}
	if s := g.h.startCalls(); len(s) != 0 {
		t.Fatalf("agents %v started past a refusal", s)
	}
	if p := g.h.promptTexts(); len(p) != 0 {
		t.Fatalf("prompts %q went out past a refusal", p)
	}

	g.r.GuardAsks(func(context.Context, registry.Task, config.Role) error {
		return &WaitError{Who: "codex flag", What: "whether Codex flagged example/shop#7 cannot be read"}
	})
	var wait *WaitError
	if _, err := g.r.Ask(g.ctx, g.task, role, askPrompt); !errors.As(err, &wait) || wait.Who != "codex flag" {
		t.Fatalf("Ask while the check waits = %v, want its wait", err)
	}
	if s := g.h.startCalls(); len(s) != 0 {
		t.Fatalf("agents %v started while the check waits", s)
	}

	g.r.GuardAsks(func(context.Context, registry.Task, config.Role) error { return nil })
	pane, err := g.r.Ask(g.ctx, g.task, role, askPrompt)
	if err != nil || pane == "" {
		t.Fatalf("Ask with the check letting it start = %q, %v", pane, err)
	}
	if s := g.h.startCalls(); len(s) != 1 || s[0].Name != g.askAgent("fx-cause") {
		t.Fatalf("agents started %+v, want fx-cause's beside the liaison", s)
	}
	if p := g.h.promptTexts(); len(p) != 1 || p[0] != askPrompt {
		t.Fatalf("prompts %q, want the ask's once", p)
	}
}

// A Codex refusal of a turn Ask started (a recommendation's, on the task's
// liaison's row) is the task's refusal, as a stage agent's is: the task
// gets one EventRefused of the role's run on the liaison's surface, the
// session gets no prompt again, and the role runs as its Claude fallback
// from then on, before the engine marks the task.
func TestACodexRefusalOfAnAskedTurnIsItsTasksRefusal(t *testing.T) {
	g := newRig(t)
	role := g.role("fx-cause")
	if _, err := g.r.Ask(g.ctx, g.task, role, askPrompt); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	name := g.askAgent("fx-cause")
	g.observe() // at work on it
	g.h.screen(name, "■ This content was flagged for possible cybersecurity risk.\n")
	g.h.setStatus(name, herdr.StatusIdle)
	evs := g.observeN(3)

	refused := only(evs, EventRefused)
	if len(refused) != 1 || refused[0].TaskID != g.task.ID || refused[0].Role != "fx-cause" || refused[0].RunID == "" ||
		refused[0].Surface != SurfaceLiaison || refused[0].Work != 0 {
		t.Fatalf("events %+v, want one refusal of fx-cause's turn for the task, on the liaison's surface", evs)
	}
	if run := g.storeRun(refused[0].RunID); run.EndedAt == nil {
		t.Fatalf("the refused turn's run is %s and never ended", run.State)
	}
	if n := len(g.h.promptTexts()); n != 1 {
		t.Fatalf("%d prompts, want no retry", n)
	}
	runAs, err := g.r.RunsAs(g.task, role)
	if err != nil || runAs.Name != "fx-cause-claude" {
		t.Fatalf("fx-cause runs as %q (%v) after its refusal, want its Claude fallback", runAs.Name, err)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, g.liaisonRowOf().ID, "fx-cause"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused session %+v (%v), want it quit", s, err)
	}
}
