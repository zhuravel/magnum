package engine

import (
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/store"
)

// A refusal the gate found in a session of magnum's registry names that
// session's newest run of the PR; one found in another registry's session
// (the factory's agents store) names no run of magnum's, even where a
// session of magnum's has the same id.
func TestARefusalOfAnotherRegistryNamesNoRunOfMagnums(t *testing.T) {
	h := newHarness(t)
	pr := h.queuedPR(2, "head2")
	s, err := h.st.CreateSession(h.ctx, store.Session{PRID: pr.ID, Role: "codex-judge", AgentKind: new(agents.KindCodex),
		State: store.SessionClosed, StartedAt: h.clock.Now()})
	if err != nil {
		t.Fatal(err)
	}
	run, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: 1, Role: "codex-judge", SessionID: &s.ID, Kind: store.RunRereview,
		TargetSHA: "head2", Identity: "talkable-app", State: store.RunPending, PromptText: "judge"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ registry, want string }{{"", run.ID}, {app.RegistryFactory, ""}} {
		ref, ok := h.e.prRefusalOf(h.ctx, pr.ID, &agents.RefusedError{Session: s.ID, Role: "codex-judge", Registry: c.registry})
		if !ok || ref.RunID != c.want {
			t.Errorf("a refusal in %q: %+v (%v), want run %q", c.registry, ref, ok, c.want)
		}
	}
}
