package runtime

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// turnAfter is the next held turn of PR 7's cycle after turn, in the rig's
// copy.
func (g *rig) turnAfter(turn FixerTurn, role config.Role) FixerContinue {
	return FixerContinue{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1, Paused: turn.Run,
		Text: func(run store.Run) string { return "the next turn of " + run.ID }}
}

// projectLoaded makes the live fixer of PR 7's work one that loaded the
// checkout's project config: the rig's copy is no git checkout, so its start
// left the config out and marked the session so (agents' noteSessionProject).
func (g *rig) projectLoaded() {
	g.t.Helper()
	if err := g.st.DeleteKV(g.ctx, fmt.Sprintf("session.%d.project_out", g.fixerLive(5).ID)); err != nil {
		g.t.Fatal(err)
	}
	if kinds, err := g.r.FixReloads(g.ctx, 5); err != nil || !slices.Equal(kinds, []string{config.KindClaude}) {
		g.t.Fatalf("FixReloads = %v, %v; want the Claude fixer's kind", kinds, err)
	}
}

// Before a fix checkout moves, the fixer that loaded the checkout's project
// config is parked, its conversation kept, and the cycle's next turn resumes
// that conversation: Claude Code reloads its settings while it runs, so the
// hooks a push to the PR brings would load in the live session. One at work
// is not parked, and the checkout must wait (agents.ErrBusy).
func TestAFixerParkedForItsCheckoutsMoveGoesOnInItsConversation(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	role := g.fixerRole("fixer-app")
	if got, err := g.r.ParkReloading(g.ctx, 5); err != nil || len(got) != 0 {
		t.Fatalf("ParkReloading of a work with no row = %v, %v; want nothing", got, err)
	}
	turn := g.startFixerTurn(5, 7)
	if got, err := g.r.ParkReloading(g.ctx, 5); err != nil || len(got) != 0 {
		t.Fatalf("ParkReloading of a fixer started without the project config = %v, %v; want it left", got, err)
	}
	g.projectLoaded()
	if got, err := g.r.ParkReloading(g.ctx, 5); !errors.Is(err, agents.ErrBusy) || len(got) != 0 {
		t.Fatalf("ParkReloading while the fixer works = %v, %v; want agents.ErrBusy", got, err)
	}
	g.endFixerTurn(5, "fix-conversation")
	before := g.fixerLive(5)
	if got, err := g.r.ParkReloading(g.ctx, 5); err != nil || !slices.Equal(got, []string{config.FactoryFixerRole}) {
		t.Fatalf("ParkReloading of the fixer at rest = %v, %v; want it parked", got, err)
	}
	if s, err := g.st.SessionByID(g.ctx, before.ID); err != nil || s.State != store.SessionParked || store.Deref(s.SessionID) != "fix-conversation" {
		t.Fatalf("the fixer is %s (%v), want parked with its conversation", s.State, err)
	}
	starts := len(g.h.startCalls())
	next, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, role))
	if err != nil {
		t.Fatalf("the next turn after the move: %v", err)
	}
	calls := g.h.startCalls()
	if len(calls) != starts+1 || !slices.Contains(calls[starts].Args, "fix-conversation") {
		t.Fatalf("starts for the next turn %+v, want one that resumes the conversation", calls[starts:])
	}
	if texts := g.h.promptTexts(); texts[len(texts)-1] != "the next turn of "+next.Run {
		t.Errorf("the last prompt is %q, want the next turn's", texts[len(texts)-1])
	}
}

// A fixer that ended any other way than the park for a move is gone, as
// before, and one whose resume fails starts no fresh fixer: a held turn
// goes on in its conversation or not at all.
func TestOnlyAFixerParkedForAMoveIsResumedForItsNextTurn(t *testing.T) {
	t.Run("parked otherwise", func(t *testing.T) {
		g := newRig(t)
		g.fixerIdentities(noreply("99"))
		turn := g.startFixerTurn(5, 7)
		g.projectLoaded()
		g.endFixerTurn(5, "fix-conversation")
		if err := g.r.ParkFixer(g.ctx, 5); err != nil {
			t.Fatal(err)
		}
		if _, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, g.fixerRole("fixer-app"))); !errors.Is(err, ErrFixerGone) {
			t.Errorf("the next turn of a fixer parked otherwise = %v, want ErrFixerGone", err)
		}
	})
	t.Run("the resume fails", func(t *testing.T) {
		g := newRig(t)
		g.fixerIdentities(noreply("99"))
		turn := g.startFixerTurn(5, 7)
		g.projectLoaded()
		g.endFixerTurn(5, "fix-conversation")
		if _, err := g.r.ParkReloading(g.ctx, 5); err != nil {
			t.Fatal(err)
		}
		starts, runs := len(g.h.startCalls()), len(g.runsOf(5))
		g.h.mu.Lock()
		g.h.startErr = func(herdr.AgentStartOptions) error { return fmt.Errorf("claude: no conversation found") }
		g.h.mu.Unlock()
		if _, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, g.fixerRole("fixer-app"))); err == nil || errors.Is(err, ErrFixerGone) {
			t.Errorf("the next turn = %v, want the failed resume named", err)
		}
		for _, c := range g.h.startCalls()[starts:] {
			if !slices.Contains(c.Args, "fix-conversation") {
				t.Errorf("a fresh fixer was started: %+v", c)
			}
		}
		if n := len(g.runsOf(5)); n != runs {
			t.Errorf("%d runs after the failed resume, want %d", n, runs)
		}
	})
}
