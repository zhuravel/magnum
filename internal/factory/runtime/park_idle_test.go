package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// idleFor is [factory] park_idle_after's default, the time the tests wait.
const idleFor = 15 * time.Minute

// parkIdle runs the idle park of the rig's task, as the engine's tick does
// for a task that waits on you.
func (g *rig) parkIdle() bool {
	g.t.Helper()
	parked, err := g.r.ParkIdle(g.ctx, g.task, idleFor)
	if err != nil {
		g.t.Fatalf("ParkIdle: %v", err)
	}
	return parked
}

// sessionState is the state of the rig's session of role, the newest one.
func (g *rig) sessionState(role string) string {
	g.t.Helper()
	sessions, err := g.st.SessionsByPR(g.ctx, g.owner().ID)
	if err != nil {
		g.t.Fatal(err)
	}
	state := ""
	for _, s := range sessions {
		if s.Role == role {
			state = s.State
		}
	}
	return state
}

// A task that waits on you leaves its agents idle for hours (on 2026-12-17
// two staging walkers were live and idle for 2 and 6 days). Once an agent
// has been idle for [factory] park_idle_after, with no turn, prompt, dialog
// or you in its pane, its session parks; its conversation stays, and the
// next prompt resumes it.
func TestAnIdleAgentOfATaskThatWaitsParksAfterTheIdleTimeAndTheNextPromptResumesIt(t *testing.T) {
	g := newRig(t)
	g.idleAfterATurn("fx-repro", "sid-1")

	g.clock.Add(idleFor - time.Minute)
	if g.parkIdle() || g.sessionState("fx-repro") != store.SessionLive {
		t.Fatal("the idle park took an agent that idled less than the time")
	}

	g.clock.Add(time.Minute)
	if !g.parkIdle() {
		t.Fatal("the idle park took nothing from an agent that idled the whole time")
	}
	if got := g.sessionState("fx-repro"); got != store.SessionParked {
		t.Fatalf("the agent's session is %s, want parked: its conversation stays", got)
	}
	g.h.mu.Lock()
	_, running := g.h.agentLocked(g.agent("fx-repro"))
	g.h.mu.Unlock()
	if running {
		t.Fatal("herdr still runs the parked agent")
	}

	starts := len(g.h.startCalls())
	g.send("fx-repro", "go on")
	s := g.h.startCalls()
	if len(s) != starts+1 || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
		t.Fatalf("starts %+v after the park, want the next prompt to resume the conversation", s[starts:])
	}
}

// Nothing live is nothing to park, and nothing is said of it.
func TestTheIdleParkOfATaskWithNoLiveAgentTakesNothing(t *testing.T) {
	g := newRig(t)
	g.clock.Add(24 * time.Hour)
	if g.parkIdle() {
		t.Fatal("the idle park took an agent of a task that launched none")
	}
}

// An agent at work, one on a dialog or a question, and one whose prompt is
// pending or submitted are never parked, however long ago their status
// changed: the work or the question would be lost.
func TestTheIdleParkLeavesAnAgentAtWorkOnADialogOrWithAPromptInFlight(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setUp func(g *rig)
	}{
		{"at work", func(g *rig) {
			g.launch("fx-repro")
			g.send("fx-repro", "reproduce")
			g.observe()
		}},
		{"on a dialog", func(g *rig) {
			g.idleAfterATurn("fx-repro", "sid-1")
			g.h.setStatus(g.agent("fx-repro"), herdr.StatusBlocked)
			g.observe()
		}},
		{"with a prompt in flight", func(g *rig) { // idle at its first reading: the run ends only at a second
			g.launch("fx-repro")
			g.send("fx-repro", "reproduce")
			g.observe()
			g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
			g.observe()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			tc.setUp(g)
			g.clock.Add(24 * time.Hour)

			if g.parkIdle() {
				t.Fatalf("the idle park took an agent %s", tc.name)
			}
			if got := g.sessionState("fx-repro"); got != store.SessionLive {
				t.Fatalf("the session of an agent %s is %s, want live", tc.name, got)
			}
		})
	}
}

// You in the agent's pane (typed into it, or focused on it) keep it live
// for the human cooldown, though its idle time is long past: here the idle
// time (5m) is shorter than the cooldown (15m), so the cooldown decides.
func TestTheIdleParkLeavesAnAgentYouAreIn(t *testing.T) {
	g := newRig(t)
	g.idleAfterATurn("fx-repro", "sid-1")
	g.clock.Add(2 * time.Minute) // past a start's grace: herdr showing the agent at work is you
	g.h.focus(g.agent("fx-repro"))
	g.h.setStatus(g.agent("fx-repro"), herdr.StatusWorking) // you typed into it
	g.observe()
	g.h.setStatus(g.agent("fx-repro"), herdr.StatusIdle)
	g.observeN(2)

	g.clock.Add(6 * time.Minute)
	if parked, err := g.r.ParkIdle(g.ctx, g.task, 5*time.Minute); err != nil || parked {
		t.Fatalf("ParkIdle with you in the agent's pane = %v, %v, want nothing parked", parked, err)
	}

	g.h.focus("")
	g.clock.Add(g.cfg.Factory.HumanCooldown.Duration)
	g.observe()
	if parked, err := g.r.ParkIdle(g.ctx, g.task, 5*time.Minute); err != nil || !parked {
		t.Fatalf("ParkIdle a human cooldown after you left = %v, %v, want the agent parked", parked, err)
	}
}

// Background work an idle Claude agent started (a command run in the
// background, an agent launched asynchronously) keeps it live: parking it
// would quit the work. The observer holds the agent's run open for it
// (agents.Observation.Background), and a run in flight is never parked.
func TestTheIdleParkLeavesAnAgentWithBackgroundWork(t *testing.T) {
	g := newRig(t)
	g.idleTurn("reproduce", func(sent time.Time) []transcriptLine {
		return []transcriptLine{backgroundUse(sent.Add(time.Second), "toolu_bg1")}
	})
	g.clock.Add(24 * time.Hour)

	if g.parkIdle() {
		t.Fatal("the idle park took an agent with background work running")
	}
	if got := g.sessionState("fx-repro"); got != store.SessionLive {
		t.Fatalf("the session of the agent with background work is %s, want live", got)
	}
}

// An agent that was told to stop its background work (its run ended, the
// work is still in its transcript) is not parked while the work runs.
func TestTheIdleParkLeavesAnAgentWhoseBackgroundWorkWasToldToStop(t *testing.T) {
	g := newRig(t)
	g.idleTurn("reproduce", func(sent time.Time) []transcriptLine {
		return []transcriptLine{backgroundUse(sent.Add(time.Second), "toolu_bg1")}
	})
	runs, err := g.st.RunsByPR(g.ctx, g.owner().ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("the task's runs: %v, %v", runs, err)
	}
	if err := g.r.mgr.Tell(g.ctx, runs[len(runs)-1], "stop the background work"); err != nil {
		t.Fatalf("Tell: %v", err)
	}
	g.goIdle() // its run ends, the work still in the transcript
	g.clock.Add(24 * time.Hour)

	if g.parkIdle() {
		t.Fatal("the idle park took an agent whose background work still runs")
	}
}

// The liaison of the task, on its own row, is parked with the task's
// agents once it too idled the whole time; while you are in its pane the
// task's agents stay live too, as the task's park leaves them with it.
func TestTheIdleParkTakesTheTasksLiaisonWithItsAgents(t *testing.T) {
	g := newRig(t)
	g.idleAfterATurn("fx-repro", "sid-1")
	g.talk()
	g.h.setSession(g.liaisonAgent(), "sid-liaison")
	g.endLiaisonTurn()

	g.clock.Add(idleFor - time.Minute)
	if g.parkIdle() || !g.liaisonLive() {
		t.Fatal("the idle park took a liaison that idled less than the time")
	}

	g.clock.Add(time.Minute)
	if !g.parkIdle() {
		t.Fatal("the idle park took nothing")
	}
	if g.liaisonLive() || g.sessionState("fx-repro") != store.SessionParked {
		t.Fatalf("liaison live %v, fx-repro %s: want both parked", g.liaisonLive(), g.sessionState("fx-repro"))
	}
}

// An agent whose status change nobody timed (a session no pass saw change)
// idles from its start: the park does not wait for a time it cannot read.
func TestTheIdleParkCountsASessionWithNoStatusTimeFromItsStart(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	s := g.session("fx-repro")
	if err := g.st.TransitionSession(g.ctx, s.ID, []string{store.SessionStarting, store.SessionLive}, store.SessionLive,
		func(u *store.SessionUpdate) { u.Set("agent_status_at", nil) }); err != nil {
		t.Fatal(err)
	}

	g.clock.Add(idleFor - time.Minute)
	if g.parkIdle() {
		t.Fatal("the idle park took a session with no status time before the time since its start")
	}
	g.clock.Add(time.Minute)
	if !g.parkIdle() {
		t.Fatal("the idle park left a session with no status time past the time since its start")
	}
}
