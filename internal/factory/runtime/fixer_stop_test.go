package runtime

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// escsTo counts the esc keys the rig's herdr got for target.
func (g *rig) escsTo(target string) int {
	n := 0
	for _, k := range g.h.keyCalls() {
		if k.Target == target && slices.Equal(k.Keys, []string{"esc"}) {
			n++
		}
	}
	return n
}

// A stop of a fix loop whose fixer is at work (`magnum abort` on a PR the
// factory fixes) ends the fixer's turn and parks it, as the engine's stop
// of a pane agent does: on a PR, six aborts over four minutes each answered
// "run … is working: agent busy", since the plain park refuses a run in
// flight. StopFixer abandons the run, sends the agent an esc, waits for
// herdr to show it at rest and parks it, its conversation kept.
func TestStopFixerInterruptsAFixerAtWorkAndParksIt(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	turn := g.startFixerTurn(5, 7)
	g.observe() // its run at work
	name := fixerAgent(5)
	g.h.setSession(name, "fix-conversation")
	live := g.fixerLive(5)
	g.h.mu.Lock()
	g.h.escRests = true
	g.h.mu.Unlock()
	if err := g.r.StopFixer(g.ctx, 5, "you stopped its fix loop"); err != nil {
		t.Fatalf("StopFixer of a fixer at work: %v", err)
	}
	if n := g.escsTo(name); n != 1 {
		t.Errorf("the fixer got %d esc keys, want 1", n)
	}
	run, err := g.st.RunByID(g.ctx, turn.Run)
	if err != nil {
		t.Fatal(err)
	}
	if run.State != store.RunAbandoned || !strings.Contains(store.Deref(run.Error), "you stopped its fix loop") {
		t.Errorf("the fixer's run is %s (%q), want abandoned by your stop", run.State, store.Deref(run.Error))
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the fixer's session after the stop: %+v, %v; want it parked", s, err)
	}
}

// A fixer that herdr still shows at work after the stop's esc, its wait and
// Park's tries is not parked: StopFixer answers Park's agents.ErrBusy, which
// the fix lane's refusal names. It waited for the agent to rest
// (agents.StopQuietWait, a look a second) and tried Park
// agents.StopParkTries times, agents.StopParkGap apart.
func TestStopFixerRefusesAFixerStillAtWorkAfterTheEscAndTheTries(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	g.startFixerTurn(5, 7)
	g.observe()
	name := fixerAgent(5)
	live := g.fixerLive(5)
	slept := len(g.sleeps())
	err := g.r.StopFixer(g.ctx, 5, "you stopped its fix loop")
	if !errors.Is(err, agents.ErrBusy) {
		t.Fatalf("StopFixer of a fixer that stays at work = %v, want agents.ErrBusy", err)
	}
	if n := g.escsTo(name); n != 1 {
		t.Errorf("the fixer got %d esc keys, want 1", n)
	}
	var seconds, gaps int
	for _, d := range g.sleeps()[slept:] {
		switch d {
		case time.Second:
			seconds++
		case agents.StopParkGap:
			gaps++
		}
	}
	if seconds != int(agents.StopQuietWait/time.Second) || gaps != agents.StopParkTries-1 {
		t.Errorf("the stop waited %d seconds for the fixer to rest and %d gaps between parks, want %d and %d", seconds, gaps,
			int(agents.StopQuietWait/time.Second), agents.StopParkTries-1)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("the fixer's session after the refused stop: %+v, %v; want it live", s, err)
	}
}
