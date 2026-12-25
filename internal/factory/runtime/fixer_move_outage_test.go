package runtime

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// A pane server that goes away while the fixer is resumed after its
// checkout's move ends no loop: the turn waits, and once the server answers
// it goes on in the same conversation, whether the server went before the
// pane was made, in the start itself (whose row stays "starting" and is no
// fixer to prompt), or with every pane it had.
func TestAResumeAfterAMoveWaitsOutAPaneServersOutage(t *testing.T) {
	down := fmt.Errorf("herdr agent.start: %w: connection refused", herdr.ErrUnavailable)
	for name, outage := range map[string]func(g *rig) (back func()){
		"before the pane": func(g *rig) func() {
			g.h.mu.Lock()
			defer g.h.mu.Unlock()
			g.h.snapErr = down
			return g.h.serverBack
		},
		"in the start": func(g *rig) func() {
			g.h.mu.Lock()
			defer g.h.mu.Unlock()
			g.h.startErr = func(herdr.AgentStartOptions) error { return down }
			return func() {
				g.h.mu.Lock()
				defer g.h.mu.Unlock()
				g.h.startErr = nil
			}
		},
		"in the start, its panes gone with it": func(g *rig) func() {
			g.h.mu.Lock()
			defer g.h.mu.Unlock()
			g.h.startErr = func(herdr.AgentStartOptions) error {
				g.h.workspaces, g.h.panes, g.h.agents = nil, nil, nil // the fake holds its lock here
				return down
			}
			return func() {
				g.h.mu.Lock()
				defer g.h.mu.Unlock()
				g.h.startErr = nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.fixerIdentities(noreply("99"))
			turn := g.startFixerTurn(5, 7)
			g.projectLoaded()
			g.endFixerTurn(5, "fix-conversation")
			if _, err := g.r.ParkReloading(g.ctx, 5); err != nil {
				t.Fatal(err)
			}
			starts, runs, prompts := len(g.h.startCalls()), len(g.runsOf(5)), len(g.h.promptTexts())
			back := outage(g)
			for range 3 {
				_, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, g.fixerRole("fixer-app")))
				if wait, ok := errors.AsType[*WaitError](err); !ok || !strings.Contains(wait.What, "does not answer") {
					t.Fatalf("the next turn during the outage = %v, want a wait", err)
				}
			}
			if len(g.runsOf(5)) != runs || len(g.h.promptTexts()) != prompts {
				t.Fatalf("%d runs and %d prompts during the outage, want none new", len(g.runsOf(5))-runs, len(g.h.promptTexts())-prompts)
			}
			back()
			next, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, g.fixerRole("fixer-app")))
			if err != nil {
				t.Fatalf("the next turn after the outage: %v", err)
			}
			calls := g.h.startCalls()
			if len(calls) != starts+1 || !slices.Contains(calls[starts].Args, "fix-conversation") {
				t.Fatalf("starts after the outage %+v, want one that resumes the conversation", calls[starts:])
			}
			if texts := g.h.promptTexts(); texts[len(texts)-1] != "the next turn of "+next.Run {
				t.Errorf("the last prompt is %q, want the next turn's", texts[len(texts)-1])
			}
			if s := g.fixerLive(5); s.State != store.SessionLive {
				t.Errorf("the fixer is %s, want live", s.State)
			}
		})
	}
}

// Any other error of a resume after an outage still ends the turn, with no
// fresh fixer in its place.
func TestAResumeThatFailsAfterAnOutageStillFails(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	turn := g.startFixerTurn(5, 7)
	g.projectLoaded()
	g.endFixerTurn(5, "fix-conversation")
	if _, err := g.r.ParkReloading(g.ctx, 5); err != nil {
		t.Fatal(err)
	}
	starts := len(g.h.startCalls())
	for _, c := range []struct {
		err  error
		wait bool
	}{
		{fmt.Errorf("herdr agent.start: %w", herdr.ErrUnavailable), true},
		{errors.New("claude: no conversation found"), false},
	} {
		g.h.mu.Lock()
		g.h.startErr = func(herdr.AgentStartOptions) error { return c.err }
		g.h.mu.Unlock()
		_, err := g.r.ContinueFixer(g.ctx, g.turnAfter(turn, g.fixerRole("fixer-app")))
		if _, wait := errors.AsType[*WaitError](err); err == nil || wait != c.wait || errors.Is(err, ErrFixerGone) {
			t.Errorf("the next turn after %v = %v, want a wait: %v", c.err, err, c.wait)
		}
	}
	if n := len(g.h.startCalls()); n != starts {
		t.Errorf("%d fixers started, want none", n-starts)
	}
}
