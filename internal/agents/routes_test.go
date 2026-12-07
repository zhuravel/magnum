package agents

import (
	"context"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// routerFake is the herdr fake as the review daemon's router over two
// destinations (bridge S13, app.Router): the panes in rex are on Rex,
// whose agents report their status through the pane and whose server
// restarted as restart says; every other pane is herdr's, whose server
// counts no restart.
type routerFake struct {
	*fakeHerdr
	rex     map[string]bool
	restart herdrshim.Restart
	// stops: an agent at work on Rex stops before a note (its Send types
	// only at rest), one on herdr never does.
	stops bool
}

func (r *routerFake) HintBackendOf(pane string) string {
	if r.rex[pane] {
		return terminal.BackendRex
	}
	return ""
}

func (r *routerFake) RestartsOf(pane string) herdrshim.Restart {
	if r.rex[pane] {
		return r.restart
	}
	return herdrshim.Restart{}
}

func (r *routerFake) StopsToTellAt(pane string) bool { return r.stops && r.rex[pane] }

// leaderRouter is routerFake with the router's keys to a leader
// (LeaderKeys, app.Router's): the pane's process must show leader leading
// its foreground right before them, else nothing is pressed
// (agent_not_ready).
type leaderRouter struct{ *routerFake }

func (r leaderRouter) PaneSendKeysToLeader(ctx context.Context, pane string, leader int, keys ...string) error {
	pi, err := r.PaneProcessInfo(ctx, pane)
	switch {
	case err != nil:
		return err
	case pi.ForegroundPGID != leader:
		return &herdr.Error{Method: "pane.send_keys", Code: herdr.CodeAgentNotReady, Message: "another process leads the pane"}
	}
	return r.PaneSendKeys(ctx, pane, keys...)
}

// newRouterEnv is newEnv whose Manager drives the herdr fake as a router
// whose panes in rex are on Rex.
func newRouterEnv(t *testing.T) (*env, *routerFake) {
	t.Helper()
	e := newEnv(t)
	d := e.m.d
	rf := &routerFake{fakeHerdr: e.h, rex: map[string]bool{}}
	d.Herdr = leaderRouter{rf}
	sleep := e.m.sleep
	e.m = New(d)
	e.m.sleep = sleep
	return e, rf
}

// Over the router, the Manager decides what differs between the backends
// by each session's pane, never once for all: a prompt to the review, on
// Rex, is recorded as Rex's (the records decide there), the judge's, on
// herdr, as herdr's; a restart of Rex loses the review's session at once,
// naming the restart, while the judge's agent that is gone from herdr
// waits LostGrace as every herdr agent does, no restart named.
func TestAManagerOverARouterDecidesEachSessionByItsPanesBackend(t *testing.T) {
	e, rf := newRouterEnv(t)
	ws := e.started()
	rf.rex[ws.Panes[RoleClaude]] = true
	e.clock.Add(time.Minute)
	e.observe()
	review, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunInitial, "/code-review https://x high")
	if err != nil {
		t.Fatal(err)
	}
	judge, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "judge https://x")
	if err != nil {
		t.Fatal(err)
	}
	if d := e.deliveries(review); len(d) != 1 || d[0].Backend != terminal.BackendRex {
		t.Fatalf("the review's prompt on Rex: records %+v, want one of rex", d)
	}
	if d := e.deliveries(judge); len(d) != 1 || d[0].Backend != terminal.BackendHerdr {
		t.Fatalf("the judge's prompt on herdr: records %+v, want one of herdr", d)
	}

	e.clock.Add(time.Minute)
	rf.restart = herdrshim.Restart{N: 1, At: e.clock.Now(), Why: herdrshim.WhyNewShells}
	e.h.removeAgent(store.Deref(e.session(RoleClaude).AgentName))
	e.h.removeAgent(store.Deref(e.session(RoleJudge).AgentName))
	obs := e.observe()
	if o := obs[RoleClaude]; o.Kind != ObsLost || o.Restart == nil || o.Restart.Backend != terminal.BackendRex || o.Restart.N != 1 {
		t.Fatalf("the review on Rex after Rex's restart: %+v (restart %+v), want lost at once to Rex's restart", o, o.Restart)
	}
	if o := obs[RoleJudge]; o.Restart != nil {
		t.Fatalf("the judge on herdr after Rex's restart: %+v names restart %+v, want none: herdr restarted nothing", o, o.Restart)
	}
}

// ownTeller is the own binding's stack as a stopTeller: its agents at work
// are told without a stop (herdr).
type ownTeller struct{ stopTeller }

func (ownTeller) StopsToTell() bool { return false }

// Whether an agent at work stops its turn before a note is its pane's
// stack's, never the own binding's for all: over a router, a session on
// Rex whose stack stops first is stopped, one on herdr is not.
func TestWhetherATellStopsTheAgentFirstIsItsPanesStacks(t *testing.T) {
	e, rf := newRouterEnv(t)
	rf.stops = true
	rf.rex["rex:p1"] = true
	for pane, want := range map[string]bool{"rex:p1": true, "w1:p1": false} {
		s := store.Session{HerdrPaneID: &pane}
		if got := e.m.stopsToTell(s, ownTeller{}); got != want {
			t.Errorf("stops to tell on %s = %v, want %v", pane, got, want)
		}
	}
}
