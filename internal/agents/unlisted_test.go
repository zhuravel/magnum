package agents

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// A destination of the router that did not answer its last list (bridge
// S13, the review's P3-2): its panes are neither there nor gone in the
// snapshot (herdr.Snapshot.Unlisted), so the Manager neither observes nor
// parks nor closes nor retires anything of the sessions whose panes are
// there; the sessions of every other destination go on.

// unlistedHerdr is the herdr fake as a router one of whose destinations
// did not answer: while unlisted names prefixes, its snapshot names them
// (Unlisted) and leaves out what carries one of them, or keeps it as it
// last was when stale (the router's last snapshot of that destination).
type unlistedHerdr struct {
	*fakeHerdr
	unlisted []string
	stale    bool
}

func (u *unlistedHerdr) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	s, err := u.fakeHerdr.Snapshot(ctx)
	if err != nil || len(u.unlisted) == 0 {
		return s, err
	}
	s.Unlisted = slices.Clone(u.unlisted)
	if !u.stale {
		s.Panes = slices.DeleteFunc(s.Panes, func(p herdr.Pane) bool { return s.Unknown(p.ID) })
		s.Agents = slices.DeleteFunc(s.Agents, func(a herdr.AgentInfo) bool { return s.Unknown(a.PaneID) })
	}
	return s, nil
}

// newUnlistedEnv is newEnv whose Manager reads its snapshots through an
// unlistedHerdr, which names nothing unlisted until a test sets it.
func newUnlistedEnv(t *testing.T) (*env, *unlistedHerdr) {
	t.Helper()
	e := newEnv(t)
	d := e.m.d
	u := &unlistedHerdr{fakeHerdr: e.h}
	d.Herdr = u
	sleep := e.m.sleep
	e.m = New(d)
	e.m.sleep = sleep
	return e, u
}

// The observe pass leaves a session whose pane is on a destination that
// did not answer as it is: an empty view of it is never its agent gone
// (no session lost), and a stale one is never its agent's news (no status
// taken, no blocked agent said).
func TestTheObservePassLeavesTheSessionsOfAnUnlistedDestinationAsTheyAre(t *testing.T) {
	e, u := newUnlistedEnv(t)
	ws := e.started()
	e.clock.Add(time.Minute)
	e.observe()
	judge := e.session(RoleJudge)

	before := statesOf(e.sessions())
	u.unlisted = []string{ws.WorkspaceID + ":"}
	e.clock.Add(LostGrace + time.Second)
	for role, o := range e.observe() {
		if o.Kind != "" {
			t.Fatalf("%s on a destination that did not answer: %+v, want no observation", role, o)
		}
	}
	if after := statesOf(e.sessions()); !maps.Equal(after, before) {
		t.Fatalf("sessions %v on a destination that did not answer, want them as they were: %v", after, before)
	}

	u.stale = true
	e.h.setAgentStatus(store.Deref(judge.AgentName), herdr.StatusBlocked)
	e.clock.Add(time.Minute)
	if o := e.observe()[RoleJudge]; o.Kind != "" {
		t.Fatalf("the judge in a stale view: %+v, want no observation", o)
	}
	if s := e.session(RoleJudge); store.Deref(s.AgentStatus) == string(herdr.StatusBlocked) {
		t.Fatal("the judge took its status from a stale view")
	}

	u.unlisted = nil // listed again: observed as ever
	e.clock.Add(time.Minute)
	if o := e.observe()[RoleJudge]; o.Kind != ObsBlocked {
		t.Fatalf("the judge listed again: %+v, want it blocked", o)
	}
}

// A park of a PR whose sessions' panes are on a destination that did not
// answer is refused, as a herdr that does not answer refuses it: nothing
// is quit, closed or retired from a view that is empty or stale, and the
// sessions stay live until the destination answers.
func TestAParkOfAPRWhosePanesAreNotListedIsRefused(t *testing.T) {
	for _, tc := range []struct {
		stale, lost bool // lost: the PR's one session to park is lost, the rest parked
	}{{false, false}, {true, false}, {false, true}, {true, true}} {
		stale := tc.stale
		e, u := newUnlistedEnv(t)
		ws := e.started()
		e.clock.Add(time.Minute)
		e.observe()
		if tc.lost {
			for _, s := range e.sessions() {
				to := store.SessionParked
				if Role(s.Role) == RoleJudge {
					to = store.SessionLost
				}
				if err := e.st.TransitionSession(e.ctx, s.ID, nil, to, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		before := statesOf(e.sessions())
		u.unlisted, u.stale = []string{ws.WorkspaceID + ":"}, stale
		err := e.m.Park(e.ctx, e.pr)
		if err == nil || !errors.Is(err, herdr.ErrUnavailable) || !strings.Contains(err.Error(), ws.WorkspaceID+":") {
			t.Fatalf("%+v: park = %v, want it refused as a destination that does not answer, naming it", tc, err)
		}
		if len(e.h.closed) != 0 || len(e.h.paneCloses) != 0 || len(e.h.callsWith("PaneSendKeys")) != 0 || len(e.h.callsWith("AgentSendKeys")) != 0 {
			t.Fatalf("stale %v: closed %v, pane closes %v, keys %v %v; want nothing", stale, e.h.closed, e.h.paneCloses,
				e.h.callsWith("PaneSendKeys"), e.h.callsWith("AgentSendKeys"))
		}
		if after := statesOf(e.sessions()); !maps.Equal(after, before) {
			t.Fatalf("stale %v: sessions %v after a refused park, want them as they were: %v", stale, after, before)
		}
	}
}

// statesOf maps each session's role to its state.
func statesOf(sessions []store.Session) map[string]string {
	out := map[string]string{}
	for _, s := range sessions {
		out[s.Role] = s.State
	}
	return out
}

// The close of a PR's retired panes leaves a pane on a destination that
// did not answer alone, even where a stale view still shows it as the
// session's idle shell, and a retired row's ids there are never dropped
// as someone else's from such a view.
func TestTheRetiredPanesOfAnUnlistedDestinationAreLeftAlone(t *testing.T) {
	e, u := newUnlistedEnv(t)
	ws := e.started()
	e.h.removeAgent(store.Deref(e.session(RoleJudge).AgentName)) // the judge's agent exited: a shell again
	e.clock.Add(LostGrace + time.Second)
	if obs := e.observe(); obs[RoleJudge].Kind != ObsLost {
		t.Fatalf("judge = %+v, want lost", obs[RoleJudge])
	}
	claude := e.session(RoleClaude)
	e.h.setAgentStatus(store.Deref(claude.AgentName), herdr.StatusIdle)
	e.h.addAgent(herdr.AgentInfo{Name: "someone-else", PaneID: store.Deref(claude.HerdrPaneID), WorkspaceID: ws.WorkspaceID,
		AgentStatus: herdr.StatusIdle}) // a stale view would read the claude row's pane as another agent's
	if err := e.st.TransitionSession(e.ctx, claude.ID, nil, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
	u.unlisted, u.stale = []string{ws.WorkspaceID + ":"}, true
	if err := e.m.CloseRetiredPanes(e.ctx, e.pr); err != nil {
		t.Fatalf("close retired panes: %v", err)
	}
	if len(e.h.paneCloses) != 0 || len(e.h.closed) != 0 || len(e.h.callsWith("PaneProcessInfo")) != 0 {
		t.Fatalf("pane closes %v, workspace closes %v, process asks %v: want nothing of the unlisted destination's",
			e.h.paneCloses, e.h.closed, e.h.callsWith("PaneProcessInfo"))
	}
	if e.herdrIDsCleared(claude.ID) {
		t.Fatal("the parked row's ids were dropped as someone else's from a stale view")
	}

	u.unlisted = nil // listed again: the lost judge's pane closes as ever
	if err := e.m.CloseRetiredPanes(e.ctx, e.pr); err != nil {
		t.Fatalf("close retired panes: %v", err)
	}
	if !slices.Contains(e.h.paneCloses, ws.Panes[RoleJudge]) {
		t.Fatalf("pane closes %v once listed again, want the lost judge's", e.h.paneCloses)
	}
}

// Every act on a PR whose sessions' panes are on a destination that did
// not answer is refused as on a herdr that does not answer (wrapping
// herdr.ErrUnavailable), whether the router gave that destination's last
// snapshot (stale) or none (a cold start): no key goes, no row is marked
// lost, moved or started, no pane is laid out, split or closed. Each act
// reads the PR's panes from one snapshot and would otherwise read a pane it
// could not list as gone (a quit as done, a workspace laid out anew, a
// start in a pane it cannot see).
func TestEveryActOnAPRWhosePanesAreNotListedIsRefused(t *testing.T) {
	penv := map[string]string{"WT_BRANCH": "review1"}
	for _, a := range []struct {
		name string
		act  func(e *env, ws Workspace) error
	}{
		{"quit", func(e *env, _ Workspace) error { return e.m.Quit(e.ctx, e.session(RoleJudge)) }},
		{"a key's look", func(e *env, ws Workspace) error {
			_, err := e.m.beforeKeys(e.ctx, e.session(RoleJudge), ws.Panes[RoleJudge])
			return err
		}},
		{"recover", func(e *env, _ Workspace) error { _, err := e.m.Recover(e.ctx, e.pr); return err }},
		{"park sessions", func(e *env, _ Workspace) error {
			_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{e.session(RoleJudge).ID})
			return err
		}},
		{"start", func(e *env, ws Workspace) error {
			return e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], "")
		}},
		{"workspace", func(e *env, _ Workspace) error {
			_, err := e.m.EnsureWorkspace(e.ctx, e.pr, shellCheckout, penv, "talkable#11920", e.coreRoles())
			return err
		}},
		{"pane", func(e *env, ws Workspace) error {
			_, err := e.m.EnsurePane(e.ctx, e.pr, ws, shellCheckout, penv, e.spec(RoleClaude))
			return err
		}},
		{"a dead launch", func(e *env, _ Workspace) error {
			_, err := e.m.ClearDeadLaunch(e.ctx, e.session(RoleJudge))
			return err
		}},
		{"the shell panes", func(e *env, _ Workspace) error { return e.m.ClearShellPanes(e.ctx, e.pr, shellCheckout) }},
		{"a shell pane's look", func(e *env, ws Workspace) error {
			s := e.session(RoleCodexReview)
			return e.m.tokenlessPane(e.ctx, e.pr, s, store.Deref(s.HerdrPaneID))
		}},
	} {
		for _, stale := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stale %v", a.name, stale), func(t *testing.T) {
				e, u := newUnlistedEnv(t)
				ws := e.started()
				e.clock.Add(time.Minute)
				e.observe()
				before := statesOf(e.sessions())
				e.h.mu.Lock()
				e.h.calls, e.h.splits, e.h.paneCloses, e.h.keys, e.h.starts = nil, nil, nil, nil, nil
				e.h.mu.Unlock()
				u.unlisted, u.stale = []string{ws.WorkspaceID + ":"}, stale
				err := a.act(e, ws)
				if !errors.Is(err, herdr.ErrUnavailable) && !errors.Is(err, ErrHerdrUnread) || !strings.Contains(err.Error(), ws.WorkspaceID+":") {
					t.Fatalf("%s = %v, want it refused as a destination that does not answer, naming it", a.name, err)
				}
				if after := statesOf(e.sessions()); !maps.Equal(after, before) {
					t.Fatalf("sessions %v after a refused %s, want them as they were: %v", after, a.name, before)
				}
				e.h.mu.Lock()
				defer e.h.mu.Unlock()
				if len(e.h.splits) != 0 || len(e.h.paneCloses) != 0 || len(e.h.closed) != 0 || len(e.h.keys) != 0 || len(e.h.starts) != 0 {
					t.Fatalf("splits %v, pane closes %v, closed %v, keys %v, starts %v; want nothing", e.h.splits, e.h.paneCloses,
						e.h.closed, e.h.keys, e.h.starts)
				}
			})
		}
	}
}

// A row is never pointed at a pane of a destination that did not answer:
// a stale view that shows a parked session's conversation in such a pane
// restores nothing there, and a lost session's agent in it is no news.
func TestNoRowIsPointedAtAPaneThatIsNotListed(t *testing.T) {
	e, u := newUnlistedEnv(t)
	ws := e.started()
	e.h.setAgentSession(store.Deref(e.session(RoleJudge).AgentName), "judge-uuid")
	e.clock.Add(time.Minute)
	e.observe()
	judge := e.session(RoleJudge)
	if store.Deref(judge.SessionID) != "judge-uuid" {
		t.Fatalf("the judge's conversation %q, want judge-uuid", store.Deref(judge.SessionID))
	}
	for _, s := range e.sessions() {
		if err := e.st.TransitionSession(e.ctx, s.ID, nil, store.SessionParked, nil); err != nil {
			t.Fatal(err)
		}
	}
	u.unlisted, u.stale = []string{ws.WorkspaceID + ":"}, true
	if _, err := e.m.Recover(e.ctx, e.pr); !errors.Is(err, herdr.ErrUnavailable) {
		t.Fatalf("recover = %v, want the restore of a parked session into a pane that is not listed refused", err)
	}
	if s, err := e.st.SessionByID(e.ctx, judge.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the judge %s (%v) after a refused restore, want it parked", s.State, err)
	}
	if err := e.st.TransitionSession(e.ctx, judge.ID, nil, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.m.rebindLost(e.ctx, e.pr.ID, string(RoleJudge)); ok {
		t.Fatal("a lost judge was made live again from a stale view of a pane that is not listed")
	}
	if s, err := e.st.SessionByID(e.ctx, judge.ID); err != nil || s.State != store.SessionLost {
		t.Fatalf("the judge %s (%v), want it lost still", s.State, err)
	}
}
