package runtime

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// walkerAtWork asks the staging walker beside the rig's task's liaison and
// leaves its turn at work: its conversation known, its run working. It
// returns the agent's name and its live session.
func (g *rig) walkerAtWork() (string, store.Session) {
	g.t.Helper()
	if _, err := g.r.AskIn(g.ctx, g.task, g.role(askFixRole), askPrompt, nil); err != nil {
		g.t.Fatalf("AskIn: %v", err)
	}
	name := g.askAgent(askFixRole)
	g.h.setSession(name, "sid-walk")
	g.observe() // at work on it
	s, err := g.st.LiveSessionByPRRole(g.ctx, g.liaisonRowOf().ID, askFixRole)
	if err != nil {
		g.t.Fatalf("the walker's live session: %v", err)
	}
	return name, s
}

// roleRuns are the runs of role on owner row pr.
func (g *rig) roleRuns(pr store.PR, role string) []store.Run {
	g.t.Helper()
	runs, err := g.st.RunsByPR(g.ctx, pr.ID)
	if err != nil {
		g.t.Fatal(err)
	}
	return slices.DeleteFunc(runs, func(r store.Run) bool { return r.Role != role })
}

// A walk that is cut (its PR merged while the walker walked) left its walker
// at work until the turn ended by itself: the plain park refuses a run in
// flight, and nothing stopped the turn. StopAsk abandons the walker's run,
// sends its agent an esc, waits for herdr to show it at rest and parks it,
// its conversation kept; the task's liaison row has no other session to
// touch.
func TestStopAskInterruptsAWalkerAtWorkAndParksIt(t *testing.T) {
	g := newRig(t)
	name, live := g.walkerAtWork()
	if err := g.r.EndAsk(g.ctx, g.task, askFixRole); !errors.Is(err, agents.ErrBusy) {
		t.Fatalf("EndAsk of a walker at work = %v, want agents.ErrBusy: the plain park never stops a turn", err)
	}
	g.h.mu.Lock()
	g.h.escRests = true
	g.h.mu.Unlock()
	if err := g.r.StopAsk(g.ctx, g.task, askFixRole); err != nil {
		t.Fatalf("StopAsk of a walker at work: %v", err)
	}
	if n := g.escsTo(name); n != 1 {
		t.Errorf("the walker got %d esc keys, want 1", n)
	}
	runs := g.roleRuns(g.liaisonRowOf(), askFixRole)
	if len(runs) != 1 || runs[0].State != store.RunAbandoned || !strings.Contains(store.Deref(runs[0].Error), "the factory cut its walk") {
		t.Errorf("the walker's runs %+v, want its one run abandoned by the cut", runs)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the walker's session after the stop: %+v, %v; want it parked", s, err)
	}
	if err := g.r.StopAsk(g.ctx, g.task, askFixRole); err != nil {
		t.Fatalf("StopAsk with no live session = %v, want nothing to stop", err)
	}
}

// The walker of your own PR hangs on the PR work's fix row: StopAskFix stops
// it the same way, and a work with no fix row has nothing to stop.
func TestStopAskFixInterruptsAWalkerAtWorkAndParksIt(t *testing.T) {
	g := newRig(t)
	w, pr := g.askFixWork(7, 41)
	if _, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, g.copy, nil); err != nil {
		t.Fatalf("AskFix: %v", err)
	}
	name := askFixAgent(7, askFixRole)
	g.h.setSession(name, "sid-walk")
	g.observe() // at work on it
	live, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, askFixRole)
	if err != nil {
		t.Fatal(err)
	}
	g.h.mu.Lock()
	g.h.escRests = true
	g.h.mu.Unlock()
	if err := g.r.StopAskFix(g.ctx, w, askFixRole); err != nil {
		t.Fatalf("StopAskFix of a walker at work: %v", err)
	}
	if n := g.escsTo(name); n != 1 {
		t.Errorf("the walker got %d esc keys, want 1", n)
	}
	if runs := g.roleRuns(pr, askFixRole); len(runs) != 1 || runs[0].State != store.RunAbandoned {
		t.Errorf("the walker's runs %+v, want its one run abandoned", runs)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the walker's session after the stop: %+v, %v; want it parked", s, err)
	}
	other := registry.PRWork{ID: 9, Repo: "example/shop", Number: 43} // a work whose fix row was never made
	if err := g.r.StopAskFix(g.ctx, other, askFixRole); err != nil {
		t.Fatalf("StopAskFix of a work with no fix row = %v, want nothing to stop", err)
	}
}

// A walker whose turn ended gets no esc from its walk's cut: it is parked as
// the plain park parks it.
func TestStopAskOfAWalkerAtRestSendsNoEsc(t *testing.T) {
	g := newRig(t)
	name, live := g.walkerAtWork()
	g.h.setStatus(name, herdr.StatusIdle)
	g.observeN(3) // its turn ended
	if err := g.r.StopAsk(g.ctx, g.task, askFixRole); err != nil {
		t.Fatalf("StopAsk of a walker at rest: %v", err)
	}
	if n := g.escsTo(name); n != 0 {
		t.Errorf("the walker at rest got %d esc keys, want none", n)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the walker's session after the stop: %+v, %v; want it parked", s, err)
	}
}

// You in the walker's pane when its walk is cut: StopAsk and StopAskFix send
// no key and park nothing (agents.ErrHumanActive), and the walker's run stays
// as it was: the factory never interrupts a pane you type in.
func TestACutWalkLeavesAPaneYouTypeInAlone(t *testing.T) {
	g := newRig(t)
	name, live := g.walkerAtWork()
	pr := g.liaisonRowOf()
	if err := g.st.UpdatePR(g.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", g.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	keys := len(g.h.keyCalls())
	err := g.r.StopAsk(g.ctx, g.task, askFixRole)
	if !errors.Is(err, agents.ErrHumanActive) {
		t.Fatalf("StopAsk with you in the walker's pane = %v, want agents.ErrHumanActive", err)
	}
	if n := len(g.h.keyCalls()) - keys; n != 0 || g.escsTo(name) != 0 {
		t.Errorf("the pane you are in got %d key calls (%d esc), want none", n, g.escsTo(name))
	}
	if runs := g.roleRuns(pr, askFixRole); len(runs) != 1 || !inFlight(runs[0]) {
		t.Errorf("the walker's runs %+v, want its run left in flight", runs)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("the walker's session with you in its pane: %+v, %v; want it live", s, err)
	}

	w, fix := g.askFixWork(7, 41)
	if _, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, g.copy, nil); err != nil {
		t.Fatalf("AskFix: %v", err)
	}
	fixName := askFixAgent(7, askFixRole)
	g.h.setSession(fixName, "sid-own-walk")
	g.observe()
	if err := g.st.UpdatePR(g.ctx, fix.ID, func(u *store.PRUpdate) { u.Set("human_active_at", g.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	err = g.r.StopAskFix(g.ctx, w, askFixRole)
	if !errors.Is(err, agents.ErrHumanActive) || !strings.Contains(err.Error(), "example/shop#41") {
		t.Fatalf("StopAskFix with you in the walker's pane = %v, want agents.ErrHumanActive naming example/shop#41", err)
	}
	if n := g.escsTo(fixName); n != 0 {
		t.Errorf("your own PR's walker got %d esc keys with you in its pane, want none", n)
	}
}

// LiveAsks reads the agents store, which a restart of the daemon keeps: the
// tasks whose liaison row and the PR works whose fix row hold a live session
// of the role, oldest first, and no other role's and no parked one.
func TestLiveAsksNameTheTasksAndWorksWhoseRoleIsLive(t *testing.T) {
	g := newRig(t)
	if got, err := g.r.LiveAsks(g.ctx, askFixRole); err != nil || len(got) != 0 {
		t.Fatalf("LiveAsks with no ask = %+v, %v; want none", got, err)
	}
	name, _ := g.walkerAtWork()
	if _, err := g.r.Ask(g.ctx, g.task, g.role("fx-cause"), askPrompt); err != nil { // another role beside the liaison
		t.Fatalf("Ask: %v", err)
	}
	w, _ := g.askFixWork(7, 41)
	if _, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, g.copy, nil); err != nil {
		t.Fatalf("AskFix: %v", err)
	}
	g.h.setSession(askFixAgent(7, askFixRole), "sid-own-walk")
	want := []LiveAsk{{Task: g.task.ID}, {Work: 7}}
	if got, err := g.r.LiveAsks(g.ctx, askFixRole); err != nil || !slices.Equal(got, want) {
		t.Fatalf("LiveAsks = %+v, %v; want %+v", got, err, want)
	}
	g.restart() // a new daemon reads the same store
	if got, err := g.r.LiveAsks(g.ctx, askFixRole); err != nil || !slices.Equal(got, want) {
		t.Fatalf("LiveAsks after a restart = %+v, %v; want %+v", got, err, want)
	}
	g.h.setStatus(name, herdr.StatusIdle)
	g.h.setStatus(g.askAgent("fx-cause"), herdr.StatusIdle)
	g.h.setStatus(askFixAgent(7, askFixRole), herdr.StatusIdle)
	g.observeN(3) // their turns ended
	if err := g.r.EndAsk(g.ctx, g.task, askFixRole); err != nil {
		t.Fatalf("EndAsk: %v", err)
	}
	if got, err := g.r.LiveAsks(g.ctx, askFixRole); err != nil || !slices.Equal(got, want[1:]) {
		t.Fatalf("LiveAsks once the task's walker is parked = %+v, %v; want %+v", got, err, want[1:])
	}
}
