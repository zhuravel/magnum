package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// loseToRestart ends the agent of the role named name as a restart of the
// pane server does, mid-turn, and hands the runtime the observation the
// agents manager makes of it: the session lost at once, naming the restart.
func (g *rig) loseToRestart(name string) {
	g.t.Helper()
	if evs := g.restartLoss(name, 1); len(evs) != 0 {
		g.t.Fatalf("the restart's loss gave %+v, want its recovery", evs)
	}
}

// restartLoss is loseToRestart for the server's restart n (from 1): the
// events the runtime gives for it.
func (g *rig) restartLoss(name string, n int) []Event {
	g.t.Helper()
	s := g.session(name)
	g.h.losePane(g.agent(name))
	if err := g.st.TransitionSession(g.ctx, s.ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
		g.t.Fatal(err)
	}
	s.State = store.SessionLost
	r := &agents.PaneRestart{Backend: terminal.BackendRex, N: n, At: g.clock.Now(), Why: herdrshim.WhyNewShells}
	return g.r.onObservation(g.ctx, agents.Observation{Kind: agents.ObsLost, PRID: s.PRID, Role: agents.Role(name), Session: s,
		Restart: r})
}

// cutRuns are the role named name's runs a restart's cut abandoned.
func (g *rig) cutRuns(name string) []store.Run {
	g.t.Helper()
	runs, err := g.st.RunsByPR(g.ctx, g.owner().ID)
	if err != nil {
		g.t.Fatal(err)
	}
	var out []store.Run
	for _, run := range runs {
		if run.Role == name && run.State == store.RunAbandoned && strings.Contains(store.Deref(run.Error), "cut by the restart") {
			out = append(out, run)
		}
	}
	return out
}

// A stage whose turn a restart of the pane server cut is no turn in flight
// any more: the restart ended its run ("cut by the restart"), so a hold of
// new prompts (MayPrompt: the drain for a reboot, `magnum drain`, or a move
// of the factory's panes that waits) goes quiet and never waits for a turn
// that waits for it. While the hold lasts no agent starts and no prompt
// goes; at the watchdog's first pass after its lift, with no wait of its
// own, the role resumes its conversation and is told to go on, and its
// recovery names the restart.
func TestAStageARestartCutUnderAHoldOfPromptsIsNoTurnInFlightAndResumesOnceItIsLifted(t *testing.T) {
	for _, hold := range []struct{ name, who, what string }{
		{"the drain for a reboot", "restart", "the factory drains for a reboot"},
		{"a move of the factory's panes", "panes", "the factory's panes move from herdr session factory to Rex session factory"},
	} {
		t.Run(hold.name, func(t *testing.T) {
			g := newRig(t)
			g.launch("fx-repro")
			g.h.setSession(g.agent("fx-repro"), "sid-1")
			g.send("fx-repro", "reproduce the bug") // the turn runs on
			g.observeN(2)
			starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
			g.r.d.MayPrompt = func() (string, string, bool) { return hold.who, hold.what, false }

			g.loseToRestart("fx-repro")
			turns, err := g.r.TurnsInFlight(g.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(turns) != 0 {
				t.Fatalf("turns in flight %+v after the restart cut the turn: the hold would wait for it", turns)
			}
			if cut := g.cutRuns("fx-repro"); len(cut) != 1 {
				t.Fatalf("%d runs cut by the restart, want the turn's one", len(cut))
			}
			for range 3 {
				g.clock.Add(30 * time.Second)
				g.watchdog()
			}
			if n := len(g.h.startCalls()); n != starts {
				t.Fatalf("%d agent starts under the hold, want none", n-starts)
			}
			if p := g.h.promptTexts()[prompts:]; len(p) != 0 {
				t.Fatalf("prompts %q under the hold, want none", p)
			}

			g.r.d.MayPrompt = nil
			g.clock.Add(30 * time.Second)
			g.watchdog()
			s := g.h.startCalls()
			if len(s) != starts+1 || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
				t.Fatalf("starts %+v at the first pass after the lift, want the conversation resumed", s[starts:])
			}
			if p := g.h.promptTexts()[prompts:]; len(p) != 1 || p[0] != resumeText {
				t.Fatalf("prompts %q after the lift, want the resume text once", p)
			}
			if evs := g.recoverEvents("the rex server restarted"); len(evs) != 1 || !strings.Contains(evs[0], "restart recovery 1 of 5 (resume)") {
				t.Fatalf("recover events naming the restart = %q, want one, counted apart", evs)
			}
		})
	}
}

// The prompt of a turn a restart of the pane server cut, whose delivery no
// proof settled yet, is let go with its run (the S11 review's P3-7): the
// agent that would have proven it ended with the restart, and an entry left
// unknown would hold the recovery's prompt to the role (a prompt of unknown
// delivery is never sent again) where nothing will ever settle it. The run
// says the restart cut it, also when its prompt was never submitted: a run
// ended as one whose prompt you let go (LetGoWhy) would leave the stage
// waiting on you instead of recovering the role.
func TestTheUnprovenPromptOfATurnARestartCutIsLetGo(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	e := g.pendingPrompt("fx-repro", "reproduce the bug", true)

	g.loseToRestart("fx-repro")

	run, err := g.st.RunByID(g.ctx, e.RunID)
	if err != nil || run.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(run.Error), RecoveryPrefix+restartCutWord) {
		t.Fatalf("the unproven prompt's run after the restart = %s %q, %v; want it abandoned as cut by the restart", run.State,
			store.Deref(run.Error), err)
	}
	for _, got := range g.ledger() {
		if got.ID == e.ID && got.Delivered != registry.DeliveredAbandoned {
			t.Fatalf("the cut turn's prompt is %s, want it let go (%s)", got.Delivered, registry.DeliveredAbandoned)
		}
	}
}

// `magnum panes restart --drain` holds new launches (MayStart), never the
// recoveries: the stage whose turn the restart cut resumes as soon as the
// factory sees the restart, while that drain still holds.
func TestUnderThePanesRestartDrainAStageARestartCutResumesOnceTheFactorySeesIt(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	starts, prompts := len(g.h.startCalls()), len(g.h.promptTexts())
	g.hold("restart", "the factory drains for the restart of its pane server")

	g.loseToRestart("fx-repro")

	s := g.h.startCalls()
	if len(s) != starts+1 || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
		t.Fatalf("starts %+v under the restart's drain, want the conversation resumed at once", s[starts:])
	}
	if p := g.h.promptTexts()[prompts:]; len(p) != 1 || p[0] != resumeText {
		t.Fatalf("prompts %q under the restart's drain, want the resume text once", p)
	}
}

// A recovery a restart of the pane server caused is counted apart from the
// role's MaxRecoveries: MaxRestartRecoveries of them in the stage each
// resume the conversation and spend none of the three, so the role's next
// loss of its own is still its first recovery; one more restart in the
// stage sends the task to you as running out does (EventLost).
func TestARestartsRecoveriesAreCountedApartFromTheRolesOwn(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	starts := len(g.h.startCalls())
	for n := 1; n <= MaxRestartRecoveries; n++ {
		if evs := g.restartLoss("fx-repro", n); len(evs) != 0 {
			t.Fatalf("restart %d gave %+v, want its recovery", n, evs)
		}
		s := g.h.startCalls()
		if len(s) != starts+n || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
			t.Fatalf("starts %+v after restart %d, want each a resume", s[starts:], n)
		}
		g.observeN(2)
	}
	last := fmt.Sprintf("restart recovery %d of %d (resume)", MaxRestartRecoveries, MaxRestartRecoveries)
	if evs := g.recoverEvents(last); len(evs) != 1 {
		t.Fatalf("recover events %q, want the last restart's recovery counted apart", g.recoverEvents("recovery"))
	}

	g.h.losePane(g.agent("fx-repro")) // a loss of its own: its first recovery of three, at once
	g.observe()
	if evs := g.recoverEvents("fx-repro in " + g.attempt.ID + ": recovery 1 of 3 (resume): its pane was lost"); len(evs) != 1 {
		t.Fatalf("recover events %q, want the role's own first recovery", g.recoverEvents("recovery"))
	}
	g.observeN(2)

	evs := g.restartLoss("fx-repro", MaxRestartRecoveries+1)
	if lost := only(evs, EventLost); len(lost) != 1 || !strings.Contains(lost[0].Reason, "restart") {
		t.Fatalf("events %+v after restart %d in the stage, want the task sent to you naming the restarts", evs,
			MaxRestartRecoveries+1)
	}
}

// A stage rebuilt after a daemon restart finds the run a restart of the
// pane server cut (RecoveryPrefix) and has the runtime recover the role
// (RecoverLost): that recovery is the restart's, counted apart, never one
// of the role's three.
func TestARebuiltStageCountsTheRecoveryOfARestartsCutApart(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	g.draining(true)
	g.loseToRestart("fx-repro")

	g.restart() // the daemon restarts under the drain; the stage is rebuilt
	if err := g.r.RecoverLost(g.ctx, g.task, g.attempt, g.role("fx-repro")); err != nil {
		t.Fatal(err)
	}
	if evs := g.recoverEvents(fmt.Sprintf("restart recovery 1 of %d (resume)", MaxRestartRecoveries)); len(evs) != 1 {
		t.Fatalf("recover events %q, want the cut's recovery counted apart", g.recoverEvents("recovery"))
	}
	if n := g.r.countRecoveries(g.ctx, g.task.ID, g.attempt.ID, "fx-repro"); n != 0 {
		t.Fatalf("the role's own recoveries = %d, want none spent", n)
	}
}

// A recovery of a restart taken after its wait forgets the restart: the
// role's next waited recovery of its own names its own cause and is one of
// its three.
func TestARecoveryOfARestartTakenForgetsTheRestart(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	g.draining(true)
	g.loseToRestart("fx-repro")
	g.draining(false)
	g.clock.Add(30 * time.Second)
	g.watchdog() // the restart's recovery, after the lift
	g.observeN(2)

	for n := 1; n <= 2; n++ { // the role's own losses: the first at once, the second after its wait
		g.h.losePane(g.agent("fx-repro"))
		g.observe()
		g.afterWait(n)
		g.observeN(2)
	}
	if evs := g.recoverEvents("fx-repro in " + g.attempt.ID + ": recovery 2 of 3 (resume): its pane was lost"); len(evs) != 1 {
		t.Fatalf("recover events %q, want the role's own second recovery in its own words", g.recoverEvents("recovery"))
	}
}

// A wait that is void forgets the restart that made it due.
func TestAVoidWaitForgetsTheRestart(t *testing.T) {
	g := newRig(t)
	st := &roleState{dueAt: g.clock.Now(), lostTo: "its pane was lost (the rex server restarted)"}
	g.r.mu.Lock()
	g.r.voidDue(st)
	g.r.mu.Unlock()
	if st.lostTo != "" || !st.dueAt.IsZero() {
		t.Fatalf("a void wait keeps %q due %v", st.lostTo, st.dueAt)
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

// The same for a role that took no prompt yet: the restart's recovery
// relaunches it and sends nothing, so no new run voids the restart its wait
// named; the recovery taken forgets it all the same, and the role's next
// waited recovery is one of its own three, in its own words.
func TestARelaunchOfARestartTakenForgetsTheRestart(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.observeN(2)
	g.draining(true)
	g.loseToRestart("fx-repro")
	g.draining(false)
	g.clock.Add(30 * time.Second)
	g.watchdog() // the restart's recovery, after the lift
	if evs := g.recoverEvents(fmt.Sprintf("restart recovery 1 of %d (relaunch)", MaxRestartRecoveries)); len(evs) != 1 {
		t.Fatalf("recover events %q, want the restart's relaunch", g.recoverEvents("recovery"))
	}
	g.observeN(2)

	for n := 1; n <= 2; n++ { // the role's own losses: the first at once, the second after its wait
		g.h.losePane(g.agent("fx-repro"))
		g.observe()
		g.afterWait(n)
		g.observeN(2)
	}
	if evs := g.recoverEvents("fx-repro in " + g.attempt.ID + ": recovery 2 of 3 (relaunch): its pane was lost"); len(evs) != 1 {
		t.Fatalf("recover events %q, want the role's own second recovery in its own words", g.recoverEvents("recovery"))
	}
}

// A start over (your answer's fresh start, your retry once they ran out)
// starts the restarts' count over with the role's own: once the restarts
// spent theirs, the next restart after a start over is recovered again,
// its first.
func TestAStartOverStartsTheRestartsRecoveriesOverToo(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	for n := 1; n <= MaxRestartRecoveries; n++ {
		if evs := g.restartLoss("fx-repro", n); len(evs) != 0 {
			t.Fatalf("restart %d gave %+v, want its recovery", n, evs)
		}
		g.observeN(2)
	}
	if err := g.r.StartOver(g.ctx, g.task, g.attempt, g.role("fx-repro"), "your answer"); err != nil {
		t.Fatal(err)
	}

	if evs := g.restartLoss("fx-repro", MaxRestartRecoveries+1); len(only(evs, EventLost)) != 0 {
		t.Fatalf("events %+v after a start over, want the restart recovered", evs)
	}
	first := fmt.Sprintf("restart recovery 1 of %d", MaxRestartRecoveries)
	if evs := g.recoverEvents(first); len(evs) != 2 {
		t.Fatalf("recover events %q, want the count started over at the restart after the start over", g.recoverEvents("recovery"))
	}
}

// A stage rebuilt after a daemon restart whose recovery of the restart's
// cut waits (a hold of prompts) is due at once when the hold is lifted:
// the watchdog's first pass after the lift resumes the conversation as the
// restart's recovery, and the role spends none of its own.
func TestARebuiltStageUnderAHoldResumesTheRestartsCutOnceItIsLifted(t *testing.T) {
	g := newRig(t)
	g.launch("fx-repro")
	g.h.setSession(g.agent("fx-repro"), "sid-1")
	g.send("fx-repro", "reproduce the bug")
	g.observeN(2)
	g.draining(true)
	g.loseToRestart("fx-repro")

	g.restart() // the daemon restarts under the drain; the stage is rebuilt
	g.draining(true)
	starts := len(g.h.startCalls())
	if err := g.r.RecoverLost(g.ctx, g.task, g.attempt, g.role("fx-repro")); err == nil {
		t.Fatal("RecoverLost under the hold recovered the role")
	}
	g.draining(false)
	g.clock.Add(30 * time.Second)
	g.watchdog()
	s := g.h.startCalls()
	if len(s) != starts+1 || !strings.Contains(strings.Join(s[len(s)-1].Args, " "), "--resume sid-1") {
		t.Fatalf("starts %+v at the first pass after the lift, want the conversation resumed", s[starts:])
	}
	if evs := g.recoverEvents(fmt.Sprintf("restart recovery 1 of %d (resume)", MaxRestartRecoveries)); len(evs) != 1 {
		t.Fatalf("recover events %q, want the cut's recovery counted apart", g.recoverEvents("recovery"))
	}
	if n := g.r.countRecoveries(g.ctx, g.task.ID, g.attempt.ID, "fx-repro"); n != 0 {
		t.Fatalf("the role's own recoveries = %d, want none spent", n)
	}
}
