package pipeline

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// leftoverEvents are the round's round.leftovers_ended events.
func (e *env) leftoverEvents() []store.Event { return e.eventsOf(eventLeftoversEnded) }

// A reviewer that ignored its stop note keeps its background work running
// past StopGrace: the round then ends the processes it left
// (Agents.EndLeftovers: the shells its agent started, never the agent),
// says how many in the warning, and records an event that names the role
// and the count.
func TestTheLeftoversOfAReviewerThatIgnoresItsStopNoteAreEnded(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleClaude] = []behavior{hang()}
	e.ag.background = map[agents.Role]int{agents.RoleClaude: 2}
	e.ag.leftovers = map[agents.Role]int{agents.RoleClaude: 3}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(602, "COMMENTED", "COMMENT").behavior(t)}

	if _, err := e.r.RunRound(e.ctx, e.input(KindInitial)); err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	run := e.runOf(agents.RoleClaude, store.RunInitial)
	if len(e.ag.endLeftovers) != 1 || e.ag.endLeftovers[0].ID != run.ID {
		t.Fatalf("EndLeftovers calls = %+v, want one for claude-review's run %s", e.ag.endLeftovers, run.ID)
	}
	evs := e.leftoverEvents()
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "claude-review") || !strings.Contains(evs[0].Message, "3 leftover processes") {
		t.Fatalf("%s events = %+v", eventLeftoversEnded, evs)
	}
	warns := e.reviewerWarnings(agents.RoleClaude)
	if len(warns) != 1 || !strings.Contains(warns[0], "2 still run after 2 minutes; ended its 3 leftover processes") {
		t.Fatalf("claude warnings: %q", warns)
	}
}

// At the round's end, a cut reviewer whose stop note herdr refuses
// (agent_not_ready: the agent still shows at work) has its leftover
// processes ended the same way; one that stops its work when told keeps
// them all, and no event says otherwise.
func TestARoundsEndEndsTheLeftoversOfAReviewerItCouldNotTellToStop(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused bool
	}{{"herdr refuses the note", true}, {"the note stops its work", false}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			in := e.cutClaude(false)
			e.ag.background = map[agents.Role]int{agents.RoleClaude: 1}
			e.ag.leftovers = map[agents.Role]int{agents.RoleClaude: 2}
			if tc.refused {
				e.ag.tellErr = &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "agent is working"}
			} else {
				e.stopsWhenTold(StopBackgroundText)
			}

			res, err := e.r.RunRound(e.ctx, in)
			if err != nil {
				t.Fatalf("RunRound: %v", err)
			}
			if !tc.refused {
				if len(e.ag.endLeftovers) != 0 || len(e.leftoverEvents()) != 0 {
					t.Fatalf("EndLeftovers calls %+v, events %+v, want none: the note stopped its work", e.ag.endLeftovers, e.leftoverEvents())
				}
				return
			}
			run := e.runOf(agents.RoleClaude, store.RunInitial)
			if len(e.ag.endLeftovers) != 1 || e.ag.endLeftovers[0].ID != run.ID {
				t.Fatalf("EndLeftovers calls = %+v, want one for claude-review's run %s", e.ag.endLeftovers, run.ID)
			}
			if evs := e.leftoverEvents(); len(evs) != 1 || !strings.Contains(evs[0].Message, "claude-review") ||
				!strings.Contains(evs[0].Message, "2 leftover processes") {
				t.Fatalf("%s events = %+v", eventLeftoversEnded, evs)
			}
			found := false
			for _, w := range res.Warnings {
				found = found || strings.Contains(w, "could not ask it to stop") && strings.Contains(w, "ended its 2 leftover processes")
			}
			if !found {
				t.Fatalf("warnings = %q", res.Warnings)
			}
		})
	}
}
