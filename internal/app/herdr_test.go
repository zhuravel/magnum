package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The herdr sessions an App talks to: the one of magnum's panes, whose ids
// the registry records, and yours ([herdr] socket), where the toasts show
// and whose agents the slot guard and the inventory read too.

// herdrServer is a herdr API socket of a test's own, answering the calls
// the App's layers make: a snapshot it is given, a toast, sidebar tokens,
// and the screen of every agent and pane (answerWith). It records the
// method of every call.
type herdrServer struct {
	socket string
	snap   herdr.Snapshot

	mu    sync.Mutex
	calls []string
	// screen is the text agent.read and pane.read answer, and refuse the
	// methods answered with an error (answerWith).
	screen string
	refuse []string
}

// answerWith has s answer agent.read and pane.read with screen and each of
// the methods refuse with an error.
func (s *herdrServer) answerWith(screen string, refuse ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.screen, s.refuse = screen, refuse
}

func newHerdrServer(t *testing.T, snap herdr.Snapshot) *herdrServer {
	t.Helper()
	dir, err := os.MkdirTemp("", "ap") //nolint:usetesting // t.TempDir() can pass the 104 bytes of a socket path on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &herdrServer{socket: filepath.Join(dir, "h.sock"), snap: snap}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.answer(conn)
		}
	}()
	return s
}

func (s *herdrServer) answer(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct{ ID, Method string }
	if json.Unmarshal(line, &req) != nil {
		return
	}
	s.mu.Lock()
	s.calls = append(s.calls, req.Method)
	screen, refused := s.screen, slices.Contains(s.refuse, req.Method)
	s.mu.Unlock()
	if refused {
		b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]string{"code": "internal", "message": "refused"}})
		conn.Write(append(b, '\n'))
		return
	}
	var result any = map[string]any{}
	switch req.Method {
	case "session.snapshot":
		result = map[string]any{"snapshot": s.snap}
	case "notification.show":
		result = herdr.NotificationResult{Shown: true}
	case "agent.read", "pane.read":
		result = map[string]any{"read": herdr.ReadResult{Text: screen}}
	}
	b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
	conn.Write(append(b, '\n'))
}

// methods lists the methods called so far.
func (s *herdrServer) methods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// herdrConfig is testConfig with your herdr session on yours and, for a
// review socket, magnum's review panes in session reviews on it.
func herdrConfig(yours, review string) string {
	keys := fmt.Sprintf("socket = %q", yours)
	if review != "" {
		keys += fmt.Sprintf("\nreview_session = \"reviews\"\nreview_socket = %q", review)
	}
	return strings.Replace(testConfig, `socket = "/nonexistent/herdr.sock"`, keys, 1)
}

// recordPanes returns a seed for testAppSeeded that records, as the daemon
// does, the herdr session the registry's ids belong to.
func recordPanes(s herdr.Session) func(t *testing.T, layout paths.Layout) {
	return func(t *testing.T, layout paths.Layout) {
		t.Helper()
		st := storetest.OpenFile(t, layout.DB())
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(context.Background(), store.KVHerdrPanes, string(b)); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// recordBinding is recordPanes of any binding, as Recorded writes it.
func recordBinding(b terminal.Endpoint) func(t *testing.T, layout paths.Layout) {
	return func(t *testing.T, layout paths.Layout) {
		t.Helper()
		st := storetest.OpenFile(t, layout.DB())
		raw, err := json.Marshal(b.Recorded())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(context.Background(), store.KVHerdrPanes, string(raw)); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A registry that names no session for its ids is one every earlier build
// kept in your session: the App opens its panes there, whatever
// review_session says, until the daemon has moved them.
func TestAnUnrecordedRegistryKeepsThePanesOnYourSocket(t *testing.T) {
	yours, reviews := newHerdrServer(t, herdr.Snapshot{}), newHerdrServer(t, herdr.Snapshot{})
	a, _ := testAppWith(t, herdrConfig(yours.socket, reviews.socket), Options{})
	if want := a.Config.YourHerdr(); a.PaneSession != want || a.Herdr.Socket != yours.socket {
		t.Fatalf("panes in %+v on %s, want your session %+v", a.PaneSession, a.Herdr.Socket, want)
	}
	if a.Yours != nil {
		t.Fatalf("a second client of your session on %s", a.Yours.Socket)
	}
	if _, err := a.Herdr.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := reviews.methods(); len(got) != 0 {
		t.Fatalf("the review session was called (%v) before any pane moved there", got)
	}
}

// The untagged App, on the real registry, opens its panes where the
// registry's ids came from (store.KVHerdrPanes), not where the config says
// they go: each herdr server numbers its own ids, and only the daemon's move
// takes the panes from one session to another.
func TestTheAppOpensPanesWhereTheRegistrysSessionsAre(t *testing.T) {
	yours, reviews := newHerdrServer(t, herdr.Snapshot{}), newHerdrServer(t, herdr.Snapshot{})
	recorded := herdr.Session{Name: "reviews", Socket: reviews.socket}
	// review_session is "" again (a rollback), and the move back waits.
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{}, recordPanes(recorded))
	if a.PaneSession != recorded || a.Herdr.Socket != reviews.socket {
		t.Fatalf("panes in %+v on %s, want the recorded %+v", a.PaneSession, a.Herdr.Socket, recorded)
	}
	if a.Yours == nil || a.Yours.Socket != yours.socket {
		t.Fatalf("your session's client = %+v, want one on %s", a.Yours, yours.socket)
	}

	// The same holds under --dry-run, which reads a copy of the registry.
	d, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{DryRun: true}, recordPanes(recorded))
	if d.PaneSession != recorded {
		t.Fatalf("a dry run's panes in %+v, want the recorded %+v", d.PaneSession, recorded)
	}
}

// A registry whose record names no session is refused: the App cannot tell
// whose panes its ids are, and the wrong server's would be someone else's.
func TestARecordOfNoHerdrSessionIsRefused(t *testing.T) {
	home := t.TempDir()
	layout := paths.Layout{Home: home}
	st := storetest.OpenFile(t, layout.DB())
	if err := st.SetKV(context.Background(), store.KVHerdrPanes, "reviews"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := newTestApp(t, layout, Options{})
	if err == nil {
		a.Close()
		t.Fatalf("an App on a registry whose %s holds no session: panes on %s", store.KVHerdrPanes, a.Herdr.Socket)
	}
	if !strings.Contains(err.Error(), store.KVHerdrPanes) {
		t.Fatalf("the error does not name the record: %v", err)
	}
}

// A tagged App (an eval replay, the factory's local review) runs on a
// scratch registry of its own, so its panes open in the configured review
// session directly.
func TestATaggedAppOpensItsPanesInTheConfiguredReviewSession(t *testing.T) {
	yours, reviews := newHerdrServer(t, herdr.Snapshot{}), newHerdrServer(t, herdr.Snapshot{})
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, reviews.socket), Options{AgentTag: "eval"},
		recordPanes(herdr.Session{Name: "default", Socket: yours.socket}))
	if want := (herdr.Session{Name: "reviews", Socket: reviews.socket}); a.PaneSession != want || a.Herdr.Socket != reviews.socket {
		t.Fatalf("a tagged App's panes in %+v on %s, want %+v", a.PaneSession, a.Herdr.Socket, want)
	}
}

// Toasts show in your session, the one you look at, the agents' too; the
// sidebar tokens label magnum's workspaces, which are in the panes' session.
func TestTheAppToastsInYourSessionAndLabelsWorkspacesInThePaneSession(t *testing.T) {
	yours, reviews := newHerdrServer(t, herdr.Snapshot{}), newHerdrServer(t, herdr.Snapshot{})
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, reviews.socket), Options{},
		recordPanes(herdr.Session{Name: "reviews", Socket: reviews.socket}))
	ctx := context.Background()
	if shown, err := a.Notify.Toast(ctx, "", "talkable#2: COMMENTED", "", 0); err != nil || !shown {
		t.Fatalf("toast: %v, %v", shown, err)
	}
	if err := a.Sidebar.Sidebar(ctx, "w1", map[string]string{"magnum": "reviewing abc1234"}); err != nil {
		t.Fatalf("sidebar: %v", err)
	}
	a.toastAsync(ctx, "agent:1", "codex-judge needs you", "")
	deadline := time.Now().Add(10 * time.Second)
	for len(yours.methods()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got, want := yours.methods(), []string{"notification.show", "notification.show"}; !slices.Equal(got, want) {
		t.Errorf("your session got %v, want the App's and the agents' toasts %v", got, want)
	}
	if got, want := reviews.methods(), []string{"workspace.report_metadata"}; !slices.Equal(got, want) {
		t.Errorf("the panes' session got %v, want the sidebar tokens %v", got, want)
	}
}

// Your herdr session with no socket file (no herdr server of yours, as once
// magnum's panes run on herdr-core) is no session for the toasts: they show
// with osascript at once, never in the panes' session, while the slot guards
// still read your session (the agents herdr saved there). An urgent toast's
// push program is [herdr] urgent_push.
func TestTheToastsOfYourSessionWithNoSocketShowWithOsascript(t *testing.T) {
	const yours = `socket = "/nonexistent/herdr.sock"`
	reviews := newHerdrServer(t, herdr.Snapshot{})
	cfgText := strings.Replace(herdrConfig("/nonexistent/herdr.sock", reviews.socket), yours, yours+"\nurgent_push = \"phone-push\"", 1)
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"/usr/bin/osascript"}}}}
	a, _ := testAppSeeded(t, cfgText, Options{Runner: run}, recordPanes(herdr.Session{Name: "reviews", Socket: reviews.socket}))
	if a.Yours == nil || a.Guard.Yours == nil {
		t.Fatalf("your session %v, the guards' read of it %v: the slot guards lose the agents herdr saved there",
			a.Yours, a.Guard.Yours)
	}
	if shown, err := a.Notify.Toast(context.Background(), "", "talkable#2: COMMENTED", "", 0); err != nil || !shown {
		t.Fatalf("toast: %v, %v", shown, err)
	}
	if calls := run.CallsWithPrefix("/usr/bin/osascript"); len(calls) != 1 {
		t.Errorf("osascript ran %d times, want the toast once: %v", len(calls), run.Calls)
	}
	if got := reviews.methods(); slices.Contains(got, "notification.show") {
		t.Errorf("the panes' session got %v: the toast belongs to yours, or osascript", got)
	}
	if a.Notify.UrgentPush != "phone-push" {
		t.Errorf("the toasts' push program = %q, want [herdr] urgent_push's", a.Notify.UrgentPush)
	}
}

// The slot guard and the inventory read both sessions: magnum's panes,
// whose ids the registry records, and yours, its ids prefixed, so your agent
// in a slot holds it even when its pane has the id of magnum's own.
func TestTheSlotGuardAndInventoryReadThePaneSessionAndYours(t *testing.T) {
	const slot = "/nonexistent/talkable.review1"
	reviews := newHerdrServer(t, herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", Cwd: slot}},
		Agents: []herdr.AgentInfo{{Name: "mg-talkable-1-codex-judge", Agent: "codex", PaneID: "w1:p1", WorkspaceID: "w1",
			Cwd: slot, AgentStatus: herdr.StatusIdle}},
	})
	yours := newHerdrServer(t, herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", Cwd: slot}},
		Agents: []herdr.AgentInfo{{Name: "alice", Agent: "claude", PaneID: "w1:p1", WorkspaceID: "w1", Cwd: slot,
			AgentStatus: herdr.StatusWorking}},
	})
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, reviews.socket), Options{},
		recordPanes(herdr.Session{Name: "reviews", Socket: reviews.socket}))
	ctx := context.Background()
	repo, err := a.Store.UpsertRepo(ctx, store.Repo{NodeID: "R", Owner: "talkable", Name: "talkable", Mode: store.RepoModePool})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Store.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "P", Number: 1, URL: "u",
		HeadSHA: "abc", InitialState: store.PRReviewed, Identity: "talkable-app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.CreateSession(ctx, store.Session{PRID: res.PR.ID, Role: store.RoleJudge,
		AgentName: new("mg-talkable-1-codex-judge"), HerdrWorkspaceID: new("w1"), HerdrPaneID: new("w1:p1"),
		Cwd: new(slot), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}

	err = a.Slots.GuardLive(ctx, store.Slot{Name: "review1", Path: slot})
	var hold slots.ErrHold
	if !errors.As(err, &hold) || hold.Reason != slots.HoldForeignAgent || !strings.Contains(hold.Detail, herdr.YourPrefix+"w1:p1") {
		t.Fatalf("the slot guard = %v, want your agent in pane %sw1:p1 to hold the slot", err, herdr.YourPrefix)
	}

	snap, err := a.Inventory.Herdr.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var panes []string
	for _, ag := range snap.Agents {
		panes = append(panes, ag.PaneID)
	}
	if want := []string{"w1:p1", herdr.YourPrefix + "w1:p1"}; !slices.Equal(panes, want) {
		t.Fatalf("the inventory sees agents in panes %v, want magnum's and yours %v", panes, want)
	}
}

// herdr restores your stopped session's panes when its server starts, and
// resumes their agents in their conversations: with no server of yours
// running, an agent herdr saved in a slot (session.json beside your socket)
// holds the slot as a live one does, so a slot's switch or a worktree's
// removal never takes the tree from under it.
func TestAnAgentHerdrSavedInYourStoppedSessionHoldsItsSlot(t *testing.T) {
	const slot = "/nonexistent/talkable.review1"
	reviews := newHerdrServer(t, herdr.Snapshot{})
	dir, err := os.MkdirTemp("", "hy") //nolint:usetesting // a dial of a longer path fails EINVAL, not ENOENT
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	saved := `{"version": 3, "workspaces": [{"id": "w2", "tabs": [{"panes": {"4": {"cwd": "` + slot + `",
		"agent_session": {"agent": "claude", "kind": "id", "source": "herdr:claude", "value": "conv-1"}}}}]}]}`
	if err := os.WriteFile(filepath.Join(dir, herdr.SavedFile), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := testAppSeeded(t, herdrConfig(filepath.Join(dir, "herdr.sock"), reviews.socket), Options{},
		recordPanes(herdr.Session{Name: "reviews", Socket: reviews.socket}))

	err = a.Slots.GuardLive(context.Background(), store.Slot{Name: "review1", Path: slot})
	var hold slots.ErrHold
	if !errors.As(err, &hold) || hold.Reason != slots.HoldForeignAgent || !strings.Contains(hold.Detail, herdr.YourPrefix+herdr.SavedPrefix) {
		t.Fatalf("the slot guard = %v, want the agent herdr saved in your session to hold the slot", err)
	}
}

// While the panes are in your session, one client reads it: the guard does
// not list each of its panes twice (once as yours, which would hold every
// slot for magnum's own agents), and the toasts and the sidebar share it.
func TestOneSessionIsOneClient(t *testing.T) {
	yours := newHerdrServer(t, herdr.Snapshot{
		Panes:  []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex"}},
		Agents: []herdr.AgentInfo{{Name: "mg-talkable-1-codex-judge", Agent: "codex", PaneID: "w1:p1", WorkspaceID: "w1"}},
	})
	for name, seed := range map[string]func(*testing.T, paths.Layout){
		"no record":         nil,
		"your session kept": recordPanes(herdr.Session{Name: "default", Socket: yours.socket}),
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{}, seed)
			if a.Yours != nil || a.Guard.Yours != nil {
				t.Fatalf("a second client of the one session: %+v, guard %+v", a.Yours, a.Guard.Yours)
			}
			if a.Notify.Herdr != a.Herdr || a.Sidebar.Herdr != a.Herdr {
				t.Fatalf("toasts on %v and sidebar on %v, want the one client %v", a.Notify.Herdr, a.Sidebar.Herdr, a.Herdr)
			}
			snap, err := a.Guard.Snapshot(context.Background())
			if err != nil || len(snap.Agents) != 1 || snap.Agents[0].PaneID != "w1:p1" {
				t.Fatalf("the guard's snapshot = %+v, %v; want the one agent once, as the registry records it", snap.Agents, err)
			}
		})
	}
}

// The App's terminal seam is the panes' session through the one client the
// layers drive: its endpoint names that session, herdr's, and its listing is
// that server's, a pane in its workspace's group; the other session is not
// asked.
func TestTheTerminalSeamIsThePaneSessionsServer(t *testing.T) {
	snap := herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "talkable-5"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking}},
	}
	for name, review := range map[string]bool{"panes in your session": false, "panes in a review session": true} {
		t.Run(name, func(t *testing.T) {
			yours, reviews := newHerdrServer(t, snap), newHerdrServer(t, snap)
			panes, other, cfg, seed := yours, reviews, herdrConfig(yours.socket, ""), recordPanes(herdr.Session{Name: "default", Socket: yours.socket})
			if review {
				panes, other = reviews, yours
				cfg, seed = herdrConfig(yours.socket, reviews.socket), recordPanes(herdr.Session{Name: "reviews", Socket: reviews.socket})
			}
			a, _ := testAppSeeded(t, cfg, Options{}, seed)
			want := terminal.Endpoint{Backend: "herdr", Name: a.PaneSession.Name, Socket: a.PaneSession.Socket}
			if a.Terminal == nil {
				t.Fatal("the App has no terminal seam")
			}
			if a.Terminal.Endpoint() != want || want.Socket != panes.socket || a.Herdr.Socket != panes.socket {
				t.Fatalf("the seam %v at %+v, the client at %s; want %+v, the panes' session", a.Terminal, a.Terminal.Endpoint(), a.Herdr.Socket, want)
			}
			v, err := a.Terminal.List(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			wantView := terminal.View{Groups: []terminal.Group{{ID: "w1", Label: "talkable-5"}},
				Panes: []terminal.Pane{{ID: "w1:p1", Group: "w1", Program: "codex", Status: terminal.StatusWorking}}}
			if !reflect.DeepEqual(v, wantView) {
				t.Fatalf("List = %+v, want %+v", v, wantView)
			}
			if !slices.Contains(panes.methods(), "session.snapshot") || slices.Contains(other.methods(), "session.snapshot") {
				t.Fatalf("the snapshot went to %v (the panes' server) and %v (the other); want the panes' alone", panes.methods(), other.methods())
			}
		})
	}
}

// On herdr the App's stack is today's: one client of the panes' session,
// which the agents, the rounds' keys, the guard's own side and the sidebar
// share, its session the binding a record of every build names, with no
// backend.
func TestOnHerdrTheAppsPanesAreTodaysClient(t *testing.T) {
	yours, reviews := newHerdrServer(t, herdr.Snapshot{}), newHerdrServer(t, herdr.Snapshot{})
	recorded := herdr.Session{Name: "reviews", Socket: reviews.socket}
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, reviews.socket), Options{}, recordPanes(recorded))
	if a.Panes.Herdr != a.Herdr || a.Herdr == nil || a.Herdr.Socket != reviews.socket || a.PaneSession != recorded {
		t.Fatalf("the panes' client %v and the App's %v (session %+v), want one of %+v", a.Panes.Herdr, a.Herdr, a.PaneSession, recorded)
	}
	if a.Panes.Binding != (terminal.Endpoint{Name: "reviews", Socket: reviews.socket}) || a.Panes.Binding.BackendName() != terminal.BackendHerdr {
		t.Fatalf("the binding %+v, want the record as it was written, herdr's", a.Panes.Binding)
	}
	if c, ok := a.Panes.Agents.(*herdr.Client); !ok || c != a.Herdr || a.Agents.Herdr() != a.Panes.Agents {
		t.Fatalf("the agents drive %v, want the one client", a.Panes.Agents)
	}
	if a.Guard.Own != a.Panes.Agents || a.Sidebar == nil || a.Sidebar.Herdr != a.Herdr || a.Terminal != a.Panes.Terminal {
		t.Fatalf("the guard reads %v, the sidebar %v; want the one client", a.Guard.Own, a.Sidebar)
	}
	for name, r := range a.Pipeline {
		if c, ok := r.Keys.(*herdr.Client); !ok || c != a.Herdr {
			t.Fatalf("the %s rounds' keys go to %v, want the one client", name, r.Keys)
		}
	}
}

// On herdr the stack is herdr's one client: the agents layer drives it, the
// seam wraps it, and the binding is the session's, as every build opened
// it; a binding that names no backend (the record as every build wrote it)
// is herdr's.
func TestOpenPanesOnHerdrIsHerdrsOneClient(t *testing.T) {
	cfg := config.Defaults()
	for _, b := range []terminal.Endpoint{
		{Name: "reviews", Socket: "/tmp/talkable-herdr.sock"},
		{Backend: terminal.BackendHerdr, Name: "reviews", Socket: "/tmp/talkable-herdr.sock"},
	} {
		p, err := OpenPanes(cfg, b, nil)
		if err != nil || p.Herdr == nil || p.Herdr.Socket != "/tmp/talkable-herdr.sock" {
			t.Fatalf("OpenPanes(%+v) = %+v, %v; want herdr's client of the session", b, p, err)
		}
		if c, ok := p.Agents.(*herdr.Client); !ok || c != p.Herdr {
			t.Fatalf("the agents drive %T %v, want the one client %v", p.Agents, p.Agents, p.Herdr)
		}
		want := terminal.Endpoint{Backend: "herdr", Name: "reviews", Socket: "/tmp/talkable-herdr.sock"}
		if p.Terminal == nil || p.Terminal.Endpoint() != want || p.Binding != b {
			t.Fatalf("the seam at %v, the binding %+v; want %+v and %+v", p.Terminal, p.Binding, want, b)
		}
	}
}

// A binding of a backend this build does not have opens nothing: no client,
// no seam, and an error that names it.
func TestOpenPanesRefusesABackendItDoesNotHave(t *testing.T) {
	p, err := OpenPanes(config.Defaults(), terminal.Endpoint{Backend: "tmux", Name: "reviews", Socket: "/tmp/tmux.sock"}, nil)
	if p != (Panes{}) || err == nil || !strings.Contains(err.Error(), `"tmux"`) {
		t.Fatalf("OpenPanes of tmux = %+v, %v; want nothing and an error naming tmux", p, err)
	}
}

// Off herdr the stack is the backend's adapter and the terminal bridge over
// it, with no herdr client: herdr-core's adapter of the binding's space on
// its core's socket (made without a call: no core is reached), Rex's through
// the [rex] binary (one that is not there opens nothing), or what a test
// opens in their place.
func TestOpenPanesOffHerdrIsTheBridgeOverTheBackendsAdapter(t *testing.T) {
	cfg := config.Defaults()
	dir := t.TempDir()
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: filepath.Join(dir, "magnum.sock")}
	p, err := OpenPanes(cfg, hc, nil)
	if err != nil || p.Herdr != nil || p.Binding != hc {
		t.Fatalf("OpenPanes(herdr-core) = %+v, %v; want no herdr client", p, err)
	}
	if _, ok := p.Terminal.(*hcterm.Backend); !ok || p.Terminal.Endpoint() != hc {
		t.Fatalf("the terminal is %T at %+v, want herdr-core's adapter of %+v", p.Terminal, p.Terminal.Endpoint(), hc)
	}
	if _, ok := p.Agents.(*herdrshim.Shim); !ok {
		t.Fatalf("the agents drive %T, want the terminal bridge", p.Agents)
	}

	cfg.Rex.Binary = filepath.Join(dir, "no-rex")
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock")}
	if p, err := OpenPanes(cfg, rex, nil); err == nil || p != (Panes{}) || !strings.Contains(err.Error(), "rex") {
		t.Fatalf("OpenPanes(rex) with no rex binary = %+v, %v; want nothing and the error", p, err)
	}

	// An empty [rex] binary is rex on PATH, else (macOS) the CLI inside Rex
	// for Mac's server bundle, which is not on PATH: as `magnum panes up rex`
	// finds it (rexterm.FindCLI).
	if runtime.GOOS == "darwin" {
		storetest.Serial(t) // t.Setenv
		home := t.TempDir()
		bundled := filepath.Join(home, rexterm.MacCLI)
		if err := os.MkdirAll(filepath.Dir(bundled), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bundled, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("PATH", t.TempDir())
		cfg.Rex.Binary = ""
		if p, err := OpenPanes(cfg, rex, nil); err != nil || p.Binding != rex {
			t.Fatalf("OpenPanes(rex) with the bundle's CLI alone = %+v, %v; want Rex's adapter", p, err)
		}
	}

	for _, b := range []terminal.Endpoint{rex, hc} {
		fake := terminaltest.NewFake(b, terminal.Traits{})
		var asked terminal.Endpoint
		p, err := OpenPanesWith(cfg, b, nil, func(_ *config.Config, e terminal.Endpoint) (terminal.Backend, error) {
			asked = e
			return fake, nil
		})
		if err != nil || p.Herdr != nil || p.Terminal != fake || asked != b || p.Binding != b {
			t.Fatalf("OpenPanesWith(%s) = %+v, %v (asked for %+v); want the fake and no herdr client", b.Backend, p, err, asked)
		}
		if _, err := p.Agents.Snapshot(context.Background()); err != nil {
			t.Fatalf("the bridge over %s: %v", b.Backend, err)
		}
		if calls := fake.Calls(); len(calls) == 0 || calls[0].Method != "List" {
			t.Fatalf("the bridge's snapshot made the calls %+v, want the fake's List", calls)
		}
	}
}

// A registry whose record names Rex (as a move will write it) opens its
// panes there: the bridge over the backend, bound to the App's agents
// manager's names (the one the rounds' keys, the guard and the engine
// read), no herdr client and no herdr session of the panes, your herdr
// session for the toasts and the guard, and no sidebar tokens. The record
// as every build wrote it stays herdr's.
func TestAnAppOnARexBindingDrivesTheBridgeAndNoHerdrClient(t *testing.T) {
	yours := newHerdrServer(t, herdr.Snapshot{})
	dir := t.TempDir()
	rec := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(dir, "rex.sock"), Scope: "session:1"}
	fake := terminaltest.NewFake(rec, terminal.Traits{Splits: true, StatusTimes: true})
	open := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		if b != rec {
			return nil, fmt.Errorf("asked for %+v", b)
		}
		return fake, nil
	}
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{Backends: open}, recordBinding(rec))
	if a.Herdr != nil || a.Panes.Herdr != nil || a.PaneSession != (herdr.Session{}) || a.Sidebar != nil {
		t.Fatalf("herdr on a rex binding: client %v, session %+v, sidebar %v", a.Herdr, a.PaneSession, a.Sidebar)
	}
	if a.Panes.Binding != rec || a.Terminal != fake || a.Panes.Terminal != fake {
		t.Fatalf("the panes at %+v through %v, want %+v through the fake", a.Panes.Binding, a.Terminal, rec)
	}
	if _, ok := a.Panes.Agents.(*herdrshim.Shim); !ok || a.Panes.Agents != a.Agents.Herdr() {
		t.Fatalf("the panes' agents are %T, want the bridge bound to the App's manager", a.Panes.Agents)
	}
	for name, r := range a.Pipeline {
		if r.Keys != a.Panes.Agents {
			t.Fatalf("the %s rounds' keys go to %v, want the bound bridge", name, r.Keys)
		}
	}
	if a.Guard.Own != a.Panes.Agents || a.Yours == nil || a.Yours.Socket != yours.socket || a.Guard.Yours != a.Yours {
		t.Fatalf("the guard reads %v and %v, yours %v; want the bound bridge and your session", a.Guard.Own, a.Guard.Yours, a.Yours)
	}
	if a.Notify.Herdr != a.Yours {
		t.Fatalf("toasts go to %v, want your herdr session", a.Notify.Herdr)
	}

	// The manager's names reach every reader: an agent it records in a pane
	// of the backend is listed by its name in the guard's view.
	ctx := context.Background()
	_, root, err := fake.Open(ctx, terminal.GroupSpec{Label: "talkable-1"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetForeground(root.ID, terminal.Proc{PID: 9, Name: "codex", Argv: []string{"codex"}})
	repo, err := a.Store.UpsertRepo(ctx, store.Repo{NodeID: "R", Owner: "talkable", Name: "talkable", Mode: store.RepoModePool})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Store.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "P", Number: 1, URL: "u", HeadSHA: "abc",
		InitialState: store.PRReviewed, Identity: "talkable-app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.CreateSession(ctx, store.Session{PRID: res.PR.ID, Role: store.RoleJudge, AgentName: new("mg-talkable-1-codex-judge"),
		HerdrWorkspaceID: new("g1"), HerdrPaneID: new(root.ID), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	snap, err := a.Guard.Snapshot(ctx)
	if ag, ok := snap.AgentByName("mg-talkable-1-codex-judge"); err != nil || !ok || ag.PaneID != root.ID {
		t.Fatalf("the guard's snapshot = %+v, %v; want the judge's agent by its name in %s", snap.Agents, err, root.ID)
	}
}

// Your herdr session is told apart from the panes' binding by the binding,
// not by the socket's path: a Rex server at the very path of your herdr's
// socket is still not your session, so the App opens a client of yours for
// the toasts and the guard.
func TestABindingOffHerdrIsNeverYourSessionWhateverItsSocket(t *testing.T) {
	yours := newHerdrServer(t, herdr.Snapshot{})
	rec := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: yours.socket}
	open := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		return terminaltest.NewFake(b, terminal.Traits{}), nil
	}
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{Backends: open}, recordBinding(rec))
	if a.Yours == nil || a.Yours.Socket != yours.socket || a.Notify.Herdr != a.Yours {
		t.Fatalf("yours = %v, toasts to %v; want a client of your session on %s", a.Yours, a.Notify.Herdr, yours.socket)
	}
}

// A tagged App (an eval replay, the factory's local review) opens its panes
// where the config puts the review panes, on [panes] backend: herdr-core's
// review space there, through the bridge, set in code (Validate refuses it
// for now).
func TestATaggedAppOpensItsPanesWhereTheBackendPutsTheReviewPanes(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	layout := paths.Layout{Home: home}
	storetest.Seed(t, layout.DB())
	cfg, err := config.Load(layout, filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Panes.Backend = terminal.BackendHerdrCore
	var asked terminal.Endpoint
	a, err := New(cfg, layout, Options{AgentTag: "eval", Runner: &execx.Fake{}, Logger: slog.New(slog.DiscardHandler),
		Backends: func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
			asked = b
			return terminaltest.NewFake(b, terminal.Traits{}), nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	want := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: cfg.HerdrCore.Socket}
	if asked != want || a.Panes.Binding != want || a.Herdr != nil {
		t.Fatalf("a tagged App on herdr-core opened %+v (binding %+v, herdr %v); want %+v and no herdr client", asked, a.Panes.Binding, a.Herdr, want)
	}
}

// A tagged App on a scratch registry of its own (an eval replay, the
// factory's local review) reaches the review panes by the ids the review
// registry records of them (S13 commit 1, the ruling of item 7): a record of
// the place the config puts them in lends its Scope and Instance, so the
// replay finds the review daemon's Rex session by its full id and its
// herdr-core core by its id. A record of another place, none, or no review
// registry at all leave the config's place unbound, as before, and a
// destination of its own (`eval run --panes`) keeps its label. The review
// registry is only read: it stays as it was, and a missing one is not made.
func TestATaggedAppReachesTheReviewPanesByTheReviewRegistrysIDs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend string
		rec     func(cfg *config.Config) *terminal.Endpoint // the review registry's record; nil for no registry
		own     terminal.Endpoint
		want    func(cfg *config.Config) terminal.Endpoint
	}{
		{"a bound herdr-core core", terminal.BackendHerdrCore,
			func(cfg *config.Config) *terminal.Endpoint {
				b := cfg.ReviewPanes()
				b.Instance = "core-1"
				return &b
			}, terminal.Endpoint{},
			func(cfg *config.Config) terminal.Endpoint { b := cfg.ReviewPanes(); b.Instance = "core-1"; return b }},
		{"a bound Rex session", terminal.BackendRex,
			func(cfg *config.Config) *terminal.Endpoint {
				b := cfg.ReviewPanes()
				b.Scope = "session:0123456789abcdef"
				return &b
			}, terminal.Endpoint{},
			func(cfg *config.Config) terminal.Endpoint {
				b := cfg.ReviewPanes()
				b.Scope = "session:0123456789abcdef"
				return b
			}},
		{"a record of another place", terminal.BackendRex,
			func(cfg *config.Config) *terminal.Endpoint {
				b := cfg.ReviewPanes()
				b.Name, b.Scope = "other", "session:0123456789abcdef"
				return &b
			}, terminal.Endpoint{},
			func(cfg *config.Config) terminal.Endpoint { return cfg.ReviewPanes() }},
		{"no record", terminal.BackendRex,
			func(*config.Config) *terminal.Endpoint { return &terminal.Endpoint{} }, terminal.Endpoint{},
			func(cfg *config.Config) terminal.Endpoint { return cfg.ReviewPanes() }},
		{"no review registry", terminal.BackendRex,
			func(*config.Config) *terminal.Endpoint { return nil }, terminal.Endpoint{},
			func(cfg *config.Config) terminal.Endpoint { return cfg.ReviewPanes() }},
		{"a destination of its own", terminal.BackendRex,
			func(cfg *config.Config) *terminal.Endpoint {
				b := cfg.ReviewPanes()
				b.Scope = "session:0123456789abcdef"
				return &b
			}, terminal.Endpoint{Backend: terminal.BackendRex, Name: "eval", Socket: "/tmp/magnum-test-rex.sock"},
			func(*config.Config) terminal.Endpoint {
				return terminal.Endpoint{Backend: terminal.BackendRex, Name: "eval", Socket: "/tmp/magnum-test-rex.sock"}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(testConfig), 0o600); err != nil {
				t.Fatal(err)
			}
			live := paths.Layout{Home: home}
			cfg, err := config.Load(live, filepath.Join(home, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Panes.Backend, cfg.Rex.Socket, cfg.HerdrCore.Socket = tc.backend, "/tmp/magnum-test-rex-reviews.sock", "/tmp/magnum-test-hc.sock"
			rec := tc.rec(cfg)
			switch {
			case rec != nil && rec.Name != "":
				recordBinding(*rec)(t, live)
			case rec != nil:
				storetest.Seed(t, live.DB())
			}
			var before []byte
			if rec != nil {
				before, _ = os.ReadFile(live.DB())
			}
			scratch := live
			scratch.Scratch = t.TempDir()
			storetest.Seed(t, scratch.DB())
			var asked []terminal.Endpoint
			a, err := New(cfg, scratch, Options{AgentTag: "eval-abcdef", Panes: tc.own, Runner: &execx.Fake{}, Logger: slog.New(slog.DiscardHandler),
				Backends: func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
					asked = append(asked, b)
					return terminaltest.NewFake(b, terminal.Traits{}), nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if want := tc.want(cfg); len(asked) != 1 || asked[0] != want || a.Panes.Binding != want {
				t.Fatalf("opened %+v (binding %+v), want %+v once", asked, a.Panes.Binding, want)
			}
			after, err := os.ReadFile(live.DB())
			switch {
			case rec == nil && err == nil:
				t.Fatal("a tagged App made the review registry it read")
			case rec != nil && !bytes.Equal(before, after):
				t.Fatal("a tagged App changed the review registry it read")
			}
		})
	}
}

// A record that names a backend this build does not have is refused: its
// ids are that server's, and no backend here reads them.
func TestARecordOfAnUnknownBackendIsRefused(t *testing.T) {
	home := t.TempDir()
	layout := paths.Layout{Home: home}
	recordBinding(terminal.Endpoint{Backend: "tmux", Name: "reviews", Socket: "/tmp/tmux.sock"})(t, layout)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := newTestApp(t, layout, Options{})
	if err == nil {
		a.Close()
		t.Fatal("an App on a registry bound to tmux opened")
	}
	if !strings.Contains(err.Error(), `"tmux"`) || !strings.Contains(err.Error(), store.KVHerdrPanes) {
		t.Fatalf("the error does not name the backend and the record: %v", err)
	}
}
