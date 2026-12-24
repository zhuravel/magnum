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
// flight, and nothing stopped the turn. StopAsk abandons the walker's run and
// sends its agent one esc. It parks nothing and waits for nothing: the daemon's
// stop cuts every walk in flight on its way out, and the stop that parked too
// waited 14 s for a walker that ignored its esc (ten looks a second apart, two
// gaps of 2 s between three parks), per walk, inside the 35 s the stop has. The
// caller's next pass parks the walker once it rests (EndAsk).
func TestStopAskEndsTheTurnAndLeavesTheParkToTheNextPass(t *testing.T) {
	for name, rests := range map[string]bool{"a walker that ignores its esc": false, "a walker that rests at its esc": true} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			agent, live := g.walkerAtWork()
			if err := g.r.EndAsk(g.ctx, g.task, askFixRole); !errors.Is(err, agents.ErrBusy) {
				t.Fatalf("EndAsk of a walker at work = %v, want agents.ErrBusy: the plain park never stops a turn", err)
			}
			g.h.mu.Lock()
			g.h.escRests = rests
			g.h.mu.Unlock()
			slept, began := len(g.sleeps()), g.clock.Now()
			if err := g.r.StopAsk(g.ctx, g.task, askFixRole, true); err != nil {
				t.Fatalf("StopAsk of a walker at work: %v", err)
			}
			if waits := g.sleeps()[slept:]; len(waits) != 0 || !g.clock.Now().Equal(began) {
				t.Errorf("the cut's stop waited %v (%s on the clock), want no wait: it is on the daemon's stop path", waits, g.clock.Now().Sub(began))
			}
			if n := g.escsTo(agent); n != 1 {
				t.Errorf("the walker got %d esc keys, want 1", n)
			}
			runs := g.roleRuns(g.liaisonRowOf(), askFixRole)
			if len(runs) != 1 || runs[0].State != store.RunAbandoned || !strings.Contains(store.Deref(runs[0].Error), "the factory cut its walk") {
				t.Errorf("the walker's runs %+v, want its one run abandoned by the cut", runs)
			}
			if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionLive {
				t.Fatalf("the walker's session after the stop: %+v, %v; want it live: the stop parks nothing", s, err)
			}
			if !rests {
				if err := g.r.EndAsk(g.ctx, g.task, askFixRole); !errors.Is(err, agents.ErrBusy) {
					t.Fatalf("EndAsk of a walker still at work after its esc = %v, want agents.ErrBusy: the pass tries again", err)
				}
				g.h.setStatus(agent, herdr.StatusIdle) // its turn ended by itself
			}
			if err := g.r.EndAsk(g.ctx, g.task, askFixRole); err != nil {
				t.Fatalf("EndAsk of the walker at rest, the next pass's park: %v", err)
			}
			if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionParked {
				t.Fatalf("the walker's session after the pass's park: %+v, %v; want it parked", s, err)
			}
			if err := g.r.StopAsk(g.ctx, g.task, askFixRole, true); err != nil {
				t.Fatalf("StopAsk with no live session = %v, want nothing to stop", err)
			}
		})
	}
}

// The walker of your own PR hangs on the PR work's fix row: StopAskFix ends
// its turn the same way, and a work with no fix row has nothing to stop.
func TestStopAskFixEndsTheTurnOfAWalkerOnAFixRow(t *testing.T) {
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
	slept := len(g.sleeps())
	if err := g.r.StopAskFix(g.ctx, w, askFixRole, true); err != nil {
		t.Fatalf("StopAskFix of a walker at work: %v", err)
	}
	if n := g.escsTo(name); n != 1 {
		t.Errorf("the walker got %d esc keys, want 1", n)
	}
	if runs := g.roleRuns(pr, askFixRole); len(runs) != 1 || runs[0].State != store.RunAbandoned {
		t.Errorf("the walker's runs %+v, want its one run abandoned", runs)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionLive || len(g.sleeps()) != slept {
		t.Fatalf("the walker's session after the stop: %+v, %v, %d waits; want it live and no wait", s, err, len(g.sleeps())-slept)
	}
	if err := g.r.EndAskFix(g.ctx, w, askFixRole); err != nil {
		t.Fatalf("EndAskFix of the walker at rest, the next pass's park: %v", err)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the walker's session after the pass's park: %+v, %v; want it parked", s, err)
	}
	other := registry.PRWork{ID: 9, Repo: "example/shop", Number: 43} // a work whose fix row was never made
	if err := g.r.StopAskFix(g.ctx, other, askFixRole, true); err != nil {
		t.Fatalf("StopAskFix of a work with no fix row = %v, want nothing to stop", err)
	}
}

// A walker whose turn ended gets no esc from its walk's cut, and is left for
// the pass's park as it is.
func TestStopAskOfAWalkerAtRestSendsNoEsc(t *testing.T) {
	g := newRig(t)
	name, live := g.walkerAtWork()
	g.h.setStatus(name, herdr.StatusIdle)
	g.observeN(3) // its turn ended
	keys := len(g.h.keyCalls())
	if err := g.r.StopAsk(g.ctx, g.task, askFixRole, true); err != nil {
		t.Fatalf("StopAsk of a walker at rest: %v", err)
	}
	if n := len(g.h.keyCalls()) - keys; n != 0 {
		t.Errorf("the walker at rest got %d key calls, want none", n)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("the walker's session after the stop: %+v, %v; want it live", s, err)
	}
}

// The walk a daemon that is gone left is cut at the first pass of the next
// one, which cannot know who typed in the walker's pane while no daemon ran
// (the focus it tracks starts empty): that cut sends no key. Its runs are
// abandoned, the walker ends its turn by itself, and the pass parks it then.
func TestStopAskOfACrashCutSendsNoKey(t *testing.T) {
	g := newRig(t)
	name, live := g.walkerAtWork()
	g.restart() // the next daemon: nothing of the pane's focus is known
	keys := len(g.h.keyCalls())
	if err := g.r.StopAsk(g.ctx, g.task, askFixRole, false); err != nil {
		t.Fatalf("StopAsk of a crash cut: %v", err)
	}
	if n := len(g.h.keyCalls()) - keys; n != 0 || g.escsTo(name) != 0 {
		t.Errorf("the walker of a crash cut got %d key calls (%d esc), want none", n, g.escsTo(name))
	}
	if runs := g.roleRuns(g.liaisonRowOf(), askFixRole); len(runs) != 1 || runs[0].State != store.RunAbandoned {
		t.Errorf("the walker's runs %+v, want its one run abandoned", runs)
	}
	if s, err := g.st.SessionByID(g.ctx, live.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("the walker's session after the crash cut: %+v, %v; want it live", s, err)
	}
}

// herdr numbers its panes again after it restarts, so the pane a session
// recorded may be another agent's by now, and an agent under the session's
// name may sit in a pane the session never recorded. The esc goes out only
// while herdr shows the session's agent, by its name, in the session's pane
// (the proof the agents' closeOwnPane holds a close to): otherwise no key is
// sent, and the walker's runs are abandoned all the same.
func TestStopAskSendsNoKeyToAPaneThatIsNotProvenTheSessions(t *testing.T) {
	for name, change := range map[string]func(g *rig, agent string){
		"its agent shows in another pane": func(g *rig, agent string) {
			i, _ := g.h.agentLocked(agent)
			g.h.agents[i].PaneID = "w9:p9"
		},
		"another agent shows in its pane": func(g *rig, agent string) {
			i, _ := g.h.agentLocked(agent)
			g.h.agents[i].Name = "someone"
		},
		"no agent shows in its pane": func(g *rig, agent string) {
			g.h.agents = slices.DeleteFunc(g.h.agents, func(a herdr.AgentInfo) bool { return a.Name == agent })
		},
		"herdr does not answer": func(g *rig, _ string) { g.h.snapErr = errors.New("herdr: no answer") },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			agent, _ := g.walkerAtWork()
			g.h.mu.Lock()
			change(g, agent)
			g.h.mu.Unlock()
			keys := len(g.h.keyCalls())
			err := g.r.StopAsk(g.ctx, g.task, askFixRole, true)
			if n := len(g.h.keyCalls()) - keys; n != 0 {
				t.Errorf("StopAsk = %v: %d key calls, want none to a pane that is not proven the session's", err, n)
			}
			if runs := g.roleRuns(g.liaisonRowOf(), askFixRole); len(runs) != 1 || runs[0].State != store.RunAbandoned {
				t.Errorf("the walker's runs %+v, want its one run abandoned", runs)
			}
		})
	}
}

// You in the walker's pane when its walk is cut: StopAsk and StopAskFix send
// no key and say so (agents.ErrHumanActive): the factory never interrupts a
// pane you type in. The cut walk's run is abandoned all the same, so the row
// is not held busy by a run nobody reads.
func TestACutWalkLeavesAPaneYouTypeInAlone(t *testing.T) {
	g := newRig(t)
	name, live := g.walkerAtWork()
	pr := g.liaisonRowOf()
	if err := g.st.UpdatePR(g.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", g.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	keys := len(g.h.keyCalls())
	err := g.r.StopAsk(g.ctx, g.task, askFixRole, true)
	if !errors.Is(err, agents.ErrHumanActive) {
		t.Fatalf("StopAsk with you in the walker's pane = %v, want agents.ErrHumanActive", err)
	}
	if n := len(g.h.keyCalls()) - keys; n != 0 || g.escsTo(name) != 0 {
		t.Errorf("the pane you are in got %d key calls (%d esc), want none", n, g.escsTo(name))
	}
	if runs := g.roleRuns(pr, askFixRole); len(runs) != 1 || runs[0].State != store.RunAbandoned {
		t.Errorf("the walker's runs %+v, want the cut walk's run abandoned", runs)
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
	err = g.r.StopAskFix(g.ctx, w, askFixRole, true)
	if !errors.Is(err, agents.ErrHumanActive) || !strings.Contains(err.Error(), "example/shop#41") {
		t.Fatalf("StopAskFix with you in the walker's pane = %v, want agents.ErrHumanActive naming example/shop#41", err)
	}
	if n := g.escsTo(fixName); n != 0 {
		t.Errorf("your own PR's walker got %d esc keys with you in its pane, want none", n)
	}
}

// The park of a walker at rest is refused while any run on its row is in
// flight, and the refusal named a run id alone ("run r-… is working"), which
// the walk's end read as the walker's own turn. EndAsk and EndAskFix say whose
// turn it is: another role's on the row (the task's liaison or another asked
// role, the PR's fixer) is a RowBusyError that names the role, still
// agents.ErrBusy; the walker's own turn is the plain refusal.
func TestEndAskNamesTheOtherRoleWhoseTurnRefusesThePark(t *testing.T) {
	t.Run("a task's row", func(t *testing.T) {
		g := newRig(t)
		name, _ := g.walkerAtWork()
		err := g.r.EndAsk(g.ctx, g.task, askFixRole)
		if _, other := errors.AsType[*RowBusyError](err); other || !errors.Is(err, agents.ErrBusy) {
			t.Fatalf("EndAsk of a walker at work = %v, want the plain agents.ErrBusy of its own turn", err)
		}
		if _, err := g.r.Ask(g.ctx, g.task, g.role("fx-cause"), askPrompt); err != nil { // another role beside the liaison
			t.Fatalf("Ask: %v", err)
		}
		g.h.setStatus(name, herdr.StatusIdle)
		g.observeN(3) // the walker's turn ended, the other role's goes on
		err = g.r.EndAsk(g.ctx, g.task, askFixRole)
		busy, other := errors.AsType[*RowBusyError](err)
		if !other || busy.Role != "fx-cause" || !errors.Is(err, agents.ErrBusy) || !strings.Contains(err.Error(), "fx-cause") {
			t.Fatalf("EndAsk of a walker at rest beside fx-cause at work = %v, want a RowBusyError naming fx-cause (agents.ErrBusy)", err)
		}
	})
	t.Run("a PR work's fix row", func(t *testing.T) {
		g := newRig(t)
		g.fixerIdentity()
		g.startFixerTurn(5, 7)
		w := registry.PRWork{ID: 5, Repo: "example/shop", Number: 7}
		if _, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, g.copy, nil); err != nil {
			t.Fatalf("AskFix: %v", err)
		}
		name := askFixAgent(5, askFixRole)
		g.h.setSession(name, "sid-walk")
		g.observe()
		g.h.setStatus(name, herdr.StatusIdle)
		g.observeN(3) // the walker's turn ended, the fixer's goes on
		err := g.r.EndAskFix(g.ctx, w, askFixRole)
		busy, other := errors.AsType[*RowBusyError](err)
		if !other || busy.Role == "" || busy.Role == askFixRole || !errors.Is(err, agents.ErrBusy) {
			t.Fatalf("EndAskFix of a walker at rest beside the fixer at work = %v, want a RowBusyError naming the fixer's role (agents.ErrBusy)", err)
		}
	})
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
