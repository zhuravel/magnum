package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// fakeHerdrSession is a herdr session of a test's own, on a socket of its
// own: it answers session.snapshot with no pane and any other call with an
// empty result, and records the methods it was asked.
type fakeHerdrSession struct {
	socket string
	mu     sync.Mutex
	calls  []string
}

func newFakeHerdrSession(t *testing.T) *fakeHerdrSession {
	t.Helper()
	dir, err := os.MkdirTemp("", "fm") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := &fakeHerdrSession{socket: filepath.Join(dir, "h.sock")}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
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

func (s *fakeHerdrSession) answer(conn net.Conn) {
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
	s.mu.Unlock()
	var result any = map[string]any{}
	if req.Method == "session.snapshot" {
		result = map[string]any{"snapshot": herdr.Snapshot{}}
	}
	b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
	_, _ = conn.Write(append(b, '\n'))
}

func (s *fakeHerdrSession) methods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// movingFakes are the fakes of the panes off herdr a test's factory opens,
// one per destination, made at their first open.
type movingFakes struct {
	mu    sync.Mutex
	fakes map[terminal.Endpoint]*terminaltest.Fake
}

func (m *movingFakes) open(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
	return m.of(b), nil
}

func (m *movingFakes) of(b terminal.Endpoint) *terminaltest.Fake {
	m.mu.Lock()
	defer m.mu.Unlock()
	b.Scope, b.Instance = "", ""
	if m.fakes[b] == nil {
		m.fakes[b] = terminaltest.NewFake(b, terminal.Traits{Splits: true, StatusTimes: true})
	}
	return m.fakes[b]
}

// liveAgentOn gives agents store st a row named node whose live session's
// agent idles in a pane of fake, and quits on the park's keys.
func liveAgentOn(t *testing.T, st *store.Store, fake *terminaltest.Fake, node string, number int) {
	t.Helper()
	ctx := context.Background()
	g, root, err := fake.Open(ctx, terminal.GroupSpec{Label: node})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetForeground(root.ID, terminal.Proc{PID: 9, Name: "claude", Argv: []string{"claude"}})
	fake.SetStatus(root.ID, "claude", terminal.StatusIdle)
	fake.OnInput(func(pane string, typed []string) {
		if slices.ContainsFunc(typed, func(k string) bool { return strings.HasPrefix(k, "key:") }) {
			fake.SetForeground(pane)
		}
	})
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "factory:example/shop", Owner: "factory", Name: "shop", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: node, Number: number, URL: "factory://" + node,
		HeadSHA: "a1", InitialState: store.PRClaiming, Identity: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "fx-writer", AgentName: new(node + "-fx-writer"),
		HerdrWorkspaceID: new(g.ID), HerdrPaneID: new(root.ID), State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
}

// moveConfig is a factory's config whose own herdr session is fake's, your
// herdr session a socket with no server, magnum's review panes in
// herdr-core space reviews (the review side's backend, which the local
// review follows), and Rex and herdr-core on sockets of no server, which
// the test's fakes stand in for.
func moveConfig(t *testing.T, fake *fakeHerdrSession) *config.Config {
	t.Helper()
	cfg := config.Defaults()
	cfg.Herdr.Socket = filepath.Join(t.TempDir(), "yours.sock")
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "factory", fake.socket
	cfg.Panes.Backend, cfg.Panes.Factory = terminal.BackendHerdrCore, terminal.BackendHerdr
	cfg.Rex.Socket, cfg.HerdrCore.Socket = "/nonexistent/rex/magnum.sock", "/nonexistent/hc/magnum.sock"
	return cfg
}

// The factory's panes follow a change of [panes] factory at the next start
// (`magnum factory install --drain`), from herdr to herdr-core, to Rex and
// back to herdr: that start drives its panes where the agents store records
// them and owes a move to the config's destination; the move asks that
// destination (one listing), parks every row's sessions where they are
// (an attempt's and a liaison's, their groups closed), forgets their ids and
// records the new destination; the start after it drives the new
// destination and owes nothing. No agent starts anywhere meanwhile, and the
// local review pings magnum's review panes on the review side's backend
// throughout. Nothing of the move reaches the review space, which shares
// herdr-core's core with the factory's own space.
func TestTheFactoryMovesItsPanesAcrossBackends(t *testing.T) {
	sess := newFakeHerdrSession(t)
	fakes := &movingFakes{fakes: map[terminal.Endpoint]*terminaltest.Fake{}}
	withFactoryBackends(t, fakes.open)
	ctx := context.Background()
	cfg := moveConfig(t, sess)
	c := factoryContext(t, cfg)
	build := func() *factoryDaemon {
		t.Helper()
		d, err := buildFactoryDaemon(c, slog.LevelInfo)
		if err != nil {
			t.Fatalf("the factory daemon does not build: %v", err)
		}
		return d
	}
	d := build()
	if d.deps.PanesMove != nil || !d.deps.Panes.Same(cfg.FactoryPanes()) {
		t.Fatalf("a first start on herdr owes a move %+v, panes %+v", d.deps.PanesMove, d.deps.Panes)
	}
	_ = d.Close()
	review := fakes.of(cfg.ReviewPanes())

	for i, to := range []string{terminal.BackendHerdrCore, terminal.BackendRex, terminal.BackendHerdr} {
		from := cfg.FactoryPanes()
		if from.BackendName() == terminal.BackendHerdr {
			rowWithIDs(t, c.agentsStore(t)) // herdr shows no agent of it: its session is lost, and its ids go
		} else {
			liveAgentOn(t, c.agentsStore(t), fakes.of(from), "factory:task:"+strconv.Itoa(10+i), 10+i)
			liveAgentOn(t, c.agentsStore(t), fakes.of(from), "factory:liaison:"+strconv.Itoa(10+i), 20+i)
		}
		cfg.Panes.Factory = to
		dest := cfg.FactoryPanes()
		d = build()
		mv := d.deps.PanesMove
		launchd := os.Getenv("XPC_SERVICE_NAME") == factory.LaunchLabel // a gate an agent of the factory runs
		if mv == nil || !mv.From.Same(from) || mv.To != dest || !d.deps.Panes.Same(from) || mv.Supervised != launchd {
			t.Fatalf("%s to %s: the start owes %+v on panes %+v, want the move from where the record says", from.Where(), dest.Where(),
				mv, d.deps.Panes)
		}
		if _, shim := d.Runtime.Herdr().(*herdrshim.Shim); shim != (from.BackendName() != terminal.BackendHerdr) {
			t.Fatalf("%s: the runtime reads %T", from.Where(), d.Runtime.Herdr())
		}
		if err := d.deps.ReviewHerdrUp(ctx); err != nil {
			t.Fatalf("the local review's ping of magnum's review panes: %v", err)
		}
		bound := dest // the new destination with its server's ids, which the move binds and records
		switch dest.BackendName() {
		case terminal.BackendRex:
			bound.Scope = "session:0123456789abcdef"
		case terminal.BackendHerdrCore:
			bound.Instance = "core-1"
		}
		if dest.BackendName() != terminal.BackendHerdr {
			fakes.of(dest).SetBinding(bound.Scope, bound.Instance)
		}
		if err := mv.ToUp(ctx); err != nil {
			t.Fatalf("%s: the new destination's answer %v", dest.Where(), err)
		}
		if held, err := d.Runtime.ParkForMove(ctx); err != nil || held != "" {
			t.Fatalf("%s: ParkForMove = %q, %v", from.Where(), held, err)
		}
		if _, err := d.Runtime.ForgetPanes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := mv.Record(ctx); err != nil {
			t.Fatal(err)
		}
		if ids, err := d.Agents.PRsWithHerdrIDs(ctx); err != nil || len(ids) != 0 {
			t.Fatalf("%s: rows %v (%v) still hold ids of the old panes", from.Where(), ids, err)
		}
		if rec, ok, err := app.RecordedPanes(ctx, d.Agents); err != nil || !ok || rec != bound.Recorded() {
			t.Fatalf("the record %+v (%v, %v), want %+v", rec, ok, err, bound.Recorded())
		}
		if from.BackendName() != terminal.BackendHerdr {
			if v, err := fakes.of(from).List(ctx); err != nil || len(v.Groups) != 0 {
				t.Fatalf("%s keeps %+v (%v), want every row's group closed", from.Where(), v.Groups, err)
			}
		}
		if dest.BackendName() != terminal.BackendHerdr {
			for _, call := range fakes.of(dest).Calls() {
				if call.Method != "Bind" {
					t.Fatalf("the move called %s on %s, the new destination: an agent started before the restart", call.Method, dest.Where())
				}
			}
			if binds(fakes.of(dest)) != 1 {
				t.Fatalf("the move asked %s to bind %d times, want once", dest.Where(), binds(fakes.of(dest)))
			}
		}
		_ = d.Close()

		d = build()
		if d.deps.PanesMove != nil || d.deps.Panes.Recorded() != bound.Recorded() {
			t.Fatalf("the start after the move to %s owes %+v on panes %+v, want %+v", dest.Where(), d.deps.PanesMove, d.deps.Panes, bound.Recorded())
		}
		_ = d.Close()
	}
	for _, call := range review.Calls() {
		if call.Method != "List" {
			t.Fatalf("the factory called %s on magnum's review space", call.Method)
		}
	}
	if m := sess.methods(); slices.Contains(m, "server.stop") {
		t.Fatalf("the factory stopped its herdr session's server: %q", m)
	}
}

// `magnum factory status` shows a move of the factory's panes once, its
// reason naming its start (no second "since"), and a task with no wait of
// its own waits on it; off herdr the hold of the factory's panes is
// "panes", in no herdr words.
func TestTheStatusShowsAMoveOfTheFactorysPanesAndTheirHoldOffHerdr(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	holdStatusTasks(t, dt)
	since := time.Now().Add(-5 * time.Minute)
	move := "moving the factory's panes to Rex session factory since " + since.Local().Format("Jan 2 15:04") +
		": nothing new starts; what is in flight ends first: fx-writer turn of PR-12341"
	writeHolds(t, dt, factory.Hold{Kind: factory.HoldPanes, Reason: move, Since: since},
		factory.Hold{Kind: factory.HoldHerdr, Backend: terminal.BackendHerdrCore, Since: since,
			Reason: "no server runs in herdr-core space factory: `magnum panes up herdr-core` starts it"})
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	actContains(t, out, "held: panes: "+move+"\n")
	actContains(t, out, "held: panes: no server runs in herdr-core space factory: `magnum panes up herdr-core` starts it (since ")
	if strings.Contains(out, "held: herdr") {
		t.Fatalf("the status speaks herdr off herdr:\n%s", out)
	}
}

// `magnum resume` leaves a move of the factory's panes and says it still
// holds, until the daemon restarts on the new place; the hold of the
// factory's panes off herdr is "panes", in no herdr words.
func TestResumeSaysAMoveOfTheFactorysPanesStillHolds(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	move := "moving the factory's panes to Rex session factory since Dec 6 10:00: nothing new starts; a park waits: " +
		"PR-12345's liaison: you are in its pane"
	down := "no server runs in herdr-core space factory: `magnum panes up herdr-core` starts it"
	b, err := json.Marshal([]factory.Hold{{Kind: factory.HoldPanes, Reason: move, Since: time.Now()},
		{Kind: factory.HoldHerdr, Backend: terminal.BackendHerdrCore, Reason: down, Since: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(l.FactoryHolds()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(l.FactoryHolds(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	got := factoryStillHeld(l, 4242)
	want := []string{move + ": the daemon restarts there once the move is done", "panes: " + down + ": the factory tries again by itself"}
	if !slices.Equal(got, want) {
		t.Fatalf("still held %q, want %q", got, want)
	}
}

// agentsStore is the factory's agents store at the context's layout, opened
// for the test and closed at its end.
func (c *Context) agentsStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(c.Layout.FactoryAgentsDB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// A move to a Rex session whose label two sessions share is refused, never
// guessed: Rex's own answer (exit 3, "is ambiguous") is the move's ToUp, a
// refusal that is no missing server, so the move waits (factory/panes_move.go)
// and records nothing.
func TestAMoveToARexLabelTwoSessionsShareIsRefused(t *testing.T) {
	sess := newFakeHerdrSession(t)
	bin := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'Error: session target \"factory\" is ambiguous' >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	fakes := &movingFakes{fakes: map[terminal.Endpoint]*terminaltest.Fake{}}
	withFactoryBackends(t, func(cfg *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		if b.BackendName() == terminal.BackendRex {
			return rexterm.New(bin, b)
		}
		return fakes.open(cfg, b)
	})
	cfg := moveConfig(t, sess)
	c := factoryContext(t, cfg)
	d, err := buildFactoryDaemon(c, slog.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	rowWithIDs(t, c.agentsStore(t))
	cfg.Panes.Factory = terminal.BackendRex
	if d, err = buildFactoryDaemon(c, slog.LevelInfo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	err = d.deps.PanesMove.ToUp(context.Background())
	if !errors.Is(err, terminal.ErrUnavailable) || errors.Is(err, terminal.ErrNoServer) || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("the new destination's answer %v, want Rex's refusal of the label", err)
	}
	if rec, _, _ := app.RecordedPanes(context.Background(), d.Agents); rec.BackendName() != terminal.BackendHerdr {
		t.Fatalf("the record %+v, want the old destination's until the move", rec)
	}
}

// The copies' guard reads magnum's review panes as a destination of their
// own where they share the factory's server: Rex's session reviews beside
// the factory's session, herdr-core's space reviews beside the factory's
// space on one core (D5): a binding comparison, never the socket alone.
// While a move waits it reads them beside the panes the runtime drives.
func TestTheGuardSeesTheReviewSpaceOnTheSameSocket(t *testing.T) {
	for _, backend := range []string{terminal.BackendRex, terminal.BackendHerdrCore} {
		t.Run(backend, func(t *testing.T) {
			fakes := &movingFakes{fakes: map[terminal.Endpoint]*terminaltest.Fake{}}
			withFactoryBackends(t, fakes.open)
			cfg := config.Defaults()
			cfg.Herdr.Socket = filepath.Join(t.TempDir(), "yours.sock")
			cfg.Panes.Backend, cfg.Rex.Socket, cfg.HerdrCore.Socket = backend, "/nonexistent/rex/magnum.sock", "/nonexistent/hc/magnum.sock"
			own, review := cfg.FactoryPanes(), cfg.ReviewPanes()
			if own.Socket != review.Socket || own.Same(review) {
				t.Fatalf("the factory's %+v and the review's %+v: want one socket, two destinations", own, review)
			}
			p, err := app.OpenPanesWith(cfg, own, nil, factoryBackends)
			if err != nil {
				t.Fatal(err)
			}
			g, _ := factoryGuard(cfg, p, p.Agents, slog.New(slog.DiscardHandler))
			if g.Review == nil {
				t.Fatal("the guard does not read magnum's review panes on the factory's server")
			}
			if _, err := g.Review.Snapshot(context.Background()); err != nil {
				t.Fatal(err)
			}
			if calls := fakes.of(review).Calls(); len(calls) == 0 {
				t.Fatal("the guard's review view is not the review destination's")
			}

			// A move from herdr waits: the runtime drives herdr, and the
			// guard still reads the review space.
			cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "factory", filepath.Join(t.TempDir(), "factory.sock")
			old, err := app.OpenPanes(cfg, config.HerdrPanes(cfg.FactoryHerdr()), nil)
			if err != nil {
				t.Fatal(err)
			}
			if g, _ = factoryGuard(cfg, old, old.Agents, slog.New(slog.DiscardHandler)); g.Review == nil {
				t.Fatal("the guard does not read magnum's review panes while a move waits")
			}
		})
	}
}

// A move of the factory's panes ends the daemon with a non-zero status, as
// a failure does: launchd's KeepAlive starts it again on a failed exit
// alone, and the next daemon opens the panes where they moved. A stop is 0.
func TestTheFactoryDaemonExitsNonZeroOnceItsPanesMoved(t *testing.T) {
	c := &Context{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	log := slog.New(slog.DiscardHandler)
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"a stop", nil, 0},
		{"a move under launchd", factory.ErrPanesMoved, 1},
		{"a move by hand", fmt.Errorf("start it again by hand: %w", factory.ErrPanesMoved), 1},
		{"a failure", errors.New("the registry is gone"), 1},
	} {
		if got := factoryDaemonExit(c, log, tc.err); got != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.name, got, tc.want)
		}
	}
}

// The factory daemon's command exits with factoryDaemonExit's status of what
// its engine's run ended with (the S11 review's P3-7, C1b): a move of its
// panes ends it non-zero, so launchd starts it again on the new place. Its
// run needs a whole daemon, so the command's source is read: its last
// statement returns factoryDaemonExit of the engine's RunLocked.
func TestTheFactoryDaemonCommandExitsWithItsRunsStatus(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "factory_daemon.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body []ast.Stmt
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "runFactoryDaemonCmd" {
			body = fn.Body.List
		}
	}
	if len(body) == 0 {
		t.Fatal("factory_daemon.go has no runFactoryDaemonCmd")
	}
	ret, ok := body[len(body)-1].(*ast.ReturnStmt)
	var call *ast.CallExpr
	if ok && len(ret.Results) == 1 {
		call, _ = ret.Results[0].(*ast.CallExpr)
	}
	if call == nil || types.ExprString(call.Fun) != "factoryDaemonExit" || len(call.Args) != 3 ||
		!strings.HasSuffix(types.ExprString(call.Args[2]), ".RunLocked(context.Background())") {
		t.Fatalf("runFactoryDaemonCmd's last statement is not `return factoryDaemonExit(c, log, <engine>.RunLocked(ctx))`")
	}
}

// While a move from one herdr session to another waits, the factory's
// runtime drives the panes where the agents store records them (its
// binding is the move's From: the volume heal judges that place), and the
// herdr hold's reveal opens that session, never the config's new one.
func TestAFactoryMovingBetweenHerdrSessionsDrivesAndRevealsTheRecordedOne(t *testing.T) {
	sess := newFakeHerdrSession(t)
	withFactoryBackends(t, (&movingFakes{fakes: map[terminal.Endpoint]*terminaltest.Fake{}}).open)
	var revealed []string
	prev := factoryRevealer
	factoryRevealer = func(_ context.Context, _ execx.Runner, _ config.Terminal, _ string, o reveal.Options) (reveal.Outcome, error) {
		revealed = append(revealed, o.Session)
		return reveal.Outcome{Session: o.Session}, nil
	}
	t.Cleanup(func() { factoryRevealer = prev })
	cfg := moveConfig(t, sess)
	c := factoryContext(t, cfg)
	d, err := buildFactoryDaemon(c, slog.LevelInfo) // records herdr session factory on sess's socket
	if err != nil {
		t.Fatal(err)
	}
	from := d.deps.Panes
	_ = d.Close()
	rowWithIDs(t, c.agentsStore(t))
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "next", filepath.Join(t.TempDir(), "next.sock")

	d, err = buildFactoryDaemon(c, slog.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.deps.PanesMove == nil || !d.Runtime.Binding().Same(from) || d.Runtime.Binding().Name != "factory" {
		t.Fatalf("the runtime drives %+v (move %+v), want the recorded %+v", d.Runtime.Binding(), d.deps.PanesMove, from)
	}
	if d.deps.Reveal == nil {
		t.Fatal("no reveal of the factory's herdr session")
	}
	if err := d.deps.Reveal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(revealed, []string{"factory"}) {
		t.Fatalf("the reveal opened %q, want the recorded session factory", revealed)
	}
}
