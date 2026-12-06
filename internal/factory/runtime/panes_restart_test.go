package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// loseToRestart ends the agent of the role named name as a restart of the
// pane server does, mid-turn, and hands the runtime the observation the
// agents manager makes of it: the session lost at once, naming the restart.
func (g *rig) loseToRestart(name string) {
	g.t.Helper()
	s := g.session(name)
	g.h.losePane(g.agent(name))
	if err := g.st.TransitionSession(g.ctx, s.ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
		g.t.Fatal(err)
	}
	s.State = store.SessionLost
	r := &agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: g.clock.Now(), Why: herdrshim.WhyNewShells}
	if evs := g.r.onObservation(g.ctx, agents.Observation{Kind: agents.ObsLost, PRID: s.PRID, Role: agents.Role(name), Session: s,
		Restart: r}); len(evs) != 0 {
		g.t.Fatalf("the restart's loss gave %+v, want its recovery", evs)
	}
}

// A stage whose turn a restart of the pane server cut (`magnum panes
// restart --drain`, whose drain waits for no stage turn) is not recovered
// while the drain holds: no agent starts and no prompt goes. At the
// watchdog's first pass after the drain is lifted, with no wait of its own,
// it resumes its conversation and is told to go on, and its recovery names
// the restart.
func TestAStageARestartCutMidTurnResumesOnceTheDrainIsLifted(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug") // the turn runs on
	g.observeN(2)
	starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
	g.draining(true)

	g.loseToRestart("fx-repro")
	for range 3 {
		g.clock.Add(30 * time.Second)
		g.watchdog()
	}
	if n := len(g.h.startCalls()); n != starts {
		t.Fatalf("%d agent starts under the drain, want none", n-starts)
	}
	if p := g.h.promptTexts()[prompts:]; len(p) != 0 {
		t.Fatalf("prompts %q under the drain, want none", p)
	}

	g.draining(false)
	g.clock.Add(30 * time.Second)
	g.watchdog()
	s := g.h.startCalls()
	if len(s) != starts+1 || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
		t.Fatalf("starts %+v at the first pass after the drain, want the conversation resumed", s[starts:])
	}
	if p := g.h.promptTexts()[prompts:]; len(p) != 1 || p[0] != resumeText {
		t.Fatalf("prompts %q after the drain, want the resume text once", p)
	}
	if evs := g.recoverEvents("the rex server restarted"); len(evs) != 1 {
		t.Fatalf("recover events naming the restart = %q, want one", evs)
	}
}

// The runtime reads the restarts its agents manager's view counted: none
// over the rig's herdr, which counts none.
func TestTheRuntimeReadsNoRestartOverHerdr(t *testing.T) {
	g := newRig(t)
	if r, ok := g.r.PaneRestart(); ok {
		t.Fatalf("over herdr the runtime reads %+v", r)
	}
}

// Without a drain the stage a restart cut resumes at once, its recovery
// naming the restart.
func TestAStageARestartCutResumesAtOnce(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	starts := len(g.h.startCalls())

	g.loseToRestart("fx-repro")

	s := g.h.startCalls()
	if len(s) != starts+1 || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
		t.Fatalf("starts %+v, want the conversation resumed at once", s[starts:])
	}
	if evs := g.recoverEvents("the rex server restarted"); len(evs) != 1 {
		t.Fatalf("recover events naming the restart = %q, want one", evs)
	}
}
