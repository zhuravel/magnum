package agents

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The terminal shim is agents.Herdr: a Manager drives any terminal backend
// through it. (The shim imports neither this package nor its registry; a
// Manager hands it the names its rows record.)
var _ Herdr = (*herdrshim.Shim)(nil)

// shellBackend is the terminal fake with a shell in each pane: a line Run
// types is echoed as typed, one that prints a shell role's done marker
// (ShellLine's final printf) prints the marker on a line of its own, with
// status, and the driver's probe line prints its sum and then a prompt.
// onRun, when set, runs each line after its echo (a program a test
// launches); busyAt makes the n-th Process of a pane find a program in its
// foreground (a shell still running its rc files), unread blanks fields of
// each Process it answers (a backend that names no shell or foreground for
// a moment), onRead runs before each Read and onList before each List. It
// keeps the specs Open and Split were given (the fake's calls show no env).
type shellBackend struct {
	*terminaltest.Fake
	mu        sync.Mutex
	status    int
	opens     []terminal.GroupSpec
	splits    []terminal.PaneSpec
	onRun     func(pane, line string)
	onRead    func(pane string)
	onList    func()
	busyAt    map[string]int
	processes map[string]int
	unread    func(*terminal.Process)
	// now is the env's clock, which stamps the panes' reports (stamp):
	// stamps is each pane's last stamp, reported its last status and kind.
	now      func() time.Time
	stamps   map[string]time.Time
	reported map[string]string
	// newCore is the core a wiped state started (wipe): "" until then.
	newCore string
	// muteProbes is how many probe lines still print nothing (a shell that
	// has not drawn its prompt yet): the shim's probe gets no answer.
	muteProbes int
	// endedHere are the pids whose program ended on this machine while the
	// backend's Process still names them (herdr-core's sample): coreKeys
	// refuses keys to them.
	endedHere map[int]bool
	// processErr, when set, is asked before each Process of a pane, and an
	// error it gives fails that Process (a backend that cannot read the pane
	// from some point on); coreKeys' own look on this machine never asks it.
	processErr func(pane string) error
}

// coreKeys is shellBackend as herdr-core's adapter: it looks at a pane's
// foreground leader on this machine right before a leader's keys
// (terminal.LeaderKeyer), where a program can have ended (endedHere) while
// Process, the core's sample, still names it, and presses nothing then.
type coreKeys struct{ *shellBackend }

func (b coreKeys) KeysToLeader(ctx context.Context, pane string, leader int, keys ...terminal.Key) error {
	pi, err := b.Fake.Process(ctx, pane)
	if err != nil {
		return err
	}
	b.mu.Lock()
	ended := b.endedHere[leader]
	b.mu.Unlock()
	if ended || leader <= 0 || pi.ForegroundGroup != leader {
		return fmt.Errorf("hc terminal.keys: %s names not process %d leading its foreground; nothing was typed: %w", pane, leader,
			terminal.ErrNotReady)
	}
	return b.Keys(ctx, pane, keys...)
}

// endHere has the program of pid end on this machine while the backend's
// Process still names it.
func (b *shellBackend) endHere(pid int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.endedHere == nil {
		b.endedHere = map[int]bool{}
	}
	b.endedHere[pid] = true
}

// SetStatus has the pane's program report st as the fake does, and stamps
// the report (stamp).
func (b *shellBackend) SetStatus(pane, program string, st terminal.Status) {
	b.Fake.SetStatus(pane, program, st)
	b.stamp(pane, string(st))
}

// SetBlocked has the pane's program report itself blocked as the fake
// does, and stamps the report (stamp).
func (b *shellBackend) SetBlocked(pane, program, kind string) {
	b.Fake.SetBlocked(pane, program, kind)
	b.stamp(pane, string(terminal.StatusBlocked)+"/"+kind)
}

// stamp gives a report that changed the pane's status (state, with its
// kind) the env's time, a millisecond past the pane's last stamp at least,
// as the fake stamps it by a clock of its own (which starts in another
// year) under Traits.StatusTimes: List and Get give it as StatusAt, so a
// report reads as from before or after a prompt as it was, and the shim's
// driver still tells a newer report from an older one.
func (b *shellBackend) stamp(pane, state string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.now == nil || !b.Traits().StatusTimes || b.reported[pane] == state {
		return
	}
	if b.stamps == nil {
		b.stamps, b.reported = map[string]time.Time{}, map[string]string{}
	}
	at := b.now()
	if last := b.stamps[pane]; !at.After(last) {
		at = last.Add(time.Millisecond)
	}
	b.stamps[pane], b.reported[pane] = at, state
}

// stamped is p with its report's stamp (stamp) as its StatusAt, where the
// fake stamped one.
func (b *shellBackend) stamped(p terminal.Pane) terminal.Pane {
	b.mu.Lock()
	defer b.mu.Unlock()
	if at, ok := b.stamps[p.ID]; ok && !p.StatusAt.IsZero() {
		p.StatusAt = at
	}
	return p
}

// wipe has the fake answer as hcterm's backend bound to a core answers once
// the core's state is wiped and a core of id core started at the socket:
// its List an empty view of the new core, every other call ErrGone with
// nothing done.
func (b *shellBackend) wipe(core string) {
	b.mu.Lock()
	b.newCore = core
	b.mu.Unlock()
	gone := fmt.Errorf("hc: herdr-core space reviews is bound to core core-1, and the core at the socket is core %s: %w", core, terminal.ErrGone)
	for _, m := range []string{"Get", "Open", "Split", "Label", "Run", "Send", "Keys", "Read", "Process", "ClosePane", "CloseGroup"} {
		b.Fail(m, gone)
	}
}

func (b *shellBackend) List(ctx context.Context) (terminal.View, error) {
	b.mu.Lock()
	core, onList := b.newCore, b.onList
	b.mu.Unlock()
	if onList != nil {
		onList()
	}
	if core != "" {
		return terminal.View{Instance: core}, nil
	}
	v, err := b.Fake.List(ctx)
	for i := range v.Panes {
		v.Panes[i] = b.stamped(v.Panes[i])
	}
	return v, err
}

func (b *shellBackend) Get(ctx context.Context, pane string) (terminal.Pane, error) {
	p, err := b.Fake.Get(ctx, pane)
	return b.stamped(p), err
}

// Restart restarts the fake server, whose panes then report nothing yet.
func (b *shellBackend) Restart() {
	b.Fake.Restart()
	b.mu.Lock()
	b.stamps, b.reported = nil, nil
	b.mu.Unlock()
}

var (
	markerPrintf = regexp.MustCompile(`(` + donePrefix + `[A-Za-z0-9._-]+) %d`)
	probePrint   = regexp.MustCompile(`^ echo (magnum-ready-)\$\(\((\d+)\+1\)\)$`)
)

func (b *shellBackend) Run(ctx context.Context, pane, line string) error {
	if err := b.Fake.Run(ctx, pane, line); err != nil {
		return err
	}
	b.Print(pane, "% "+line)
	if m := markerPrintf.FindStringSubmatch(line); m != nil {
		b.mu.Lock()
		status := b.status
		b.mu.Unlock()
		b.Print(pane, "codex review: done\n"+m[1]+" "+strconv.Itoa(status))
	}
	if m := probePrint.FindStringSubmatch(line); m != nil {
		b.mu.Lock()
		mute := b.muteProbes > 0
		if mute {
			b.muteProbes--
		}
		b.mu.Unlock()
		if !mute {
			n, _ := strconv.Atoi(m[2])
			b.Print(pane, m[1]+strconv.Itoa(n+1)+"\n% ")
		}
	}
	if b.onRun != nil {
		b.onRun(pane, line)
	}
	return nil
}

func (b *shellBackend) Process(ctx context.Context, pane string) (terminal.Process, error) {
	b.mu.Lock()
	fail := b.processErr
	b.mu.Unlock()
	if fail != nil {
		if err := fail(pane); err != nil {
			return terminal.Process{}, err
		}
	}
	pi, err := b.Fake.Process(ctx, pane)
	b.mu.Lock()
	if b.processes == nil {
		b.processes = map[string]int{}
	}
	b.processes[pane]++
	busy, unread := b.busyAt[pane] == b.processes[pane], b.unread
	b.mu.Unlock()
	if err == nil && busy {
		pi.ForegroundGroup, pi.Foreground = 999, []terminal.Proc{{PID: 999, Name: "mise", Argv: []string{"mise", "hook-env"}}}
	}
	if err == nil && unread != nil {
		unread(&pi)
	}
	return pi, err
}

func (b *shellBackend) Read(ctx context.Context, pane string, r terminal.ReadSpec) (terminal.Screen, error) {
	if b.onRead != nil {
		b.onRead(pane)
	}
	return b.Fake.Read(ctx, pane, r)
}

func (b *shellBackend) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	b.mu.Lock()
	b.opens = append(b.opens, g)
	b.mu.Unlock()
	return b.Fake.Open(ctx, g)
}

func (b *shellBackend) Split(ctx context.Context, anchor string, p terminal.PaneSpec) (terminal.Pane, error) {
	b.mu.Lock()
	b.splits = append(b.splits, p)
	b.mu.Unlock()
	return b.Fake.Split(ctx, anchor, p)
}

// shimClock is the env's clock as the shim's: a wait's sleep moves it.
type shimClock struct{ c *storetest.Clock }

func (s shimClock) Now() time.Time { return s.c.Now() }

func (s shimClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.c.Add(d)
	return nil
}

// newShimEnv is newEnv whose Manager drives the terminal fake (Rex's
// traits) through the shim instead of the herdr fake (which then must see
// no call); New binds the shim to the Manager's registry, so the agents'
// names come from its starting and live rows.
func newShimEnv(t *testing.T) (*env, *shellBackend) {
	t.Helper()
	return newShimEnvWith(t, terminal.Traits{Splits: true, IDsSurviveRestart: true, StatusTimes: true})
}

// newShimEnvWith is newShimEnv over a fake of traits tr.
func newShimEnvWith(t *testing.T, tr terminal.Traits) (*env, *shellBackend) {
	t.Helper()
	return newShimEnvOn(t, terminal.BackendRex, tr)
}

// newShimEnvOn is newShimEnv over a fake of backend and traits tr; on
// herdr-core the fake looks at a leader's foreground on this machine as the
// adapter does (coreKeys).
func newShimEnvOn(t *testing.T, backend string, tr terminal.Traits) (*env, *shellBackend) {
	t.Helper()
	e := newEnv(t)
	b := &shellBackend{Fake: terminaltest.NewFake(terminal.Endpoint{Backend: backend, Name: "reviews", Socket: "/tmp/" + backend + "-test.sock"}, tr),
		now: e.clock.Now}
	d := e.m.d
	var tb terminal.Backend = b
	if backend == terminal.BackendHerdrCore {
		tb = coreKeys{b} // herdr-core's adapter looks on this machine before a leader's keys
	}
	d.Herdr = herdrshim.New(tb, herdrshim.Options{Programs: map[string]string{"claude": KindClaude, "codex": KindCodex},
		Clock: shimClock{e.clock}})
	sleep := e.m.sleep
	e.m = New(d)
	e.m.sleep = sleep
	t.Cleanup(func() {
		if calls := e.h.callsWith(""); len(calls) != 0 {
			t.Errorf("the herdr fake got the calls %v, want none: the Manager drives the shim", calls)
		}
	})
	return e, b
}

func backendCalls(b *shellBackend, since int) []string {
	var out []string
	for _, c := range b.Calls()[since:] {
		out = append(out, c.Method+" "+c.Target)
	}
	return out
}

// EnsureWorkspace lays out a PR's workspace over the terminal shim as over
// herdr: one group labeled for the PR, its root shell the judge's, the
// review right of it and the codex-review shell below that, each pane in the
// checkout with the PR's env and named "PR #N <role>", each recorded in a
// starting session row by the backend's ids (the group its own tab). A
// second call reuses the workspace by its snapshot alone, with an agent of
// the judge's row running in its pane (the shim lists it under the row's
// name).
func TestEnsureWorkspaceRunsOverTheTerminalShim(t *testing.T) {
	e, b := newShimEnv(t)
	ws := e.workspace()
	if !ws.Created || ws.WorkspaceID != "g1" || ws.TabID != "g1" ||
		ws.Panes[RoleJudge] != "p1" || ws.Panes[RoleClaude] != "p2" || ws.Panes[RoleCodexReview] != "p3" {
		t.Fatalf("workspace %+v, want g1 with the judge in p1, the review in p2 and codex-review in p3", ws)
	}
	want := []string{"List ", "Open ", "Label p1", "Split p1", "Label p2", "Split p2", "Label p3"}
	if got := backendCalls(b, 0); !slices.Equal(got, want) {
		t.Fatalf("backend calls %q, want %q", got, want)
	}
	if g := b.opens[0]; g.Label != "talkable#11920" || g.Cwd != "/Users/x/Projects/talkable.review1" || g.Env["WT_BRANCH"] != "review1" || g.Focus {
		t.Fatalf("Open got %+v", g)
	}
	if b.splits[0].Place != terminal.Right || b.splits[1].Place != terminal.Below || b.splits[1].Env["MAGNUM_PR_URL"] != e.pr.URL {
		t.Fatalf("splits %+v, want the review right of the judge and codex-review below it, with the PR's env", b.splits)
	}
	v, err := b.List(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, p := range v.Panes {
		labels = append(labels, p.ID+"="+p.Label)
	}
	if want := []string{"p1=PR #11920 codex-judge", "p2=PR #11920 claude-review", "p3=PR #11920 codex-review"}; !slices.Equal(labels, want) {
		t.Fatalf("pane labels %q, want %q", labels, want)
	}
	for _, r := range []Role{RoleJudge, RoleClaude, RoleCodexReview} {
		s := e.session(r)
		if s.State != store.SessionStarting || store.Deref(s.HerdrWorkspaceID) != "g1" || store.Deref(s.HerdrTabID) != "g1" ||
			store.Deref(s.HerdrPaneID) != ws.Panes[r] || store.Deref(s.Cwd) != "/Users/x/Projects/talkable.review1" {
			t.Fatalf("%s session %+v", r, s)
		}
	}

	judge := e.session(RoleJudge)
	b.SetForeground("p1", terminal.Proc{PID: 7001, Name: "codex", Argv: []string{"codex"}})
	b.SetStatus("p1", "codex", terminal.StatusIdle)
	snap, err := e.m.d.Herdr.Snapshot(e.ctx)
	if a, ok := snap.AgentByName(store.Deref(judge.AgentName)); err != nil || !ok || a.PaneID != "p1" || a.Agent != KindCodex {
		t.Fatalf("the judge's agent in the snapshot: %+v (%v), %v; want %s in p1", a, ok, err, store.Deref(judge.AgentName))
	}
	n := len(b.Calls())
	again := e.workspace()
	if again.Created || again.WorkspaceID != "g1" || !slices.Equal(sortedKeys(again.Panes), sortedKeys(ws.Panes)) || again.Panes[RoleJudge] != "p1" {
		t.Fatalf("the second EnsureWorkspace = %+v, want g1 reused", again)
	}
	if got := backendCalls(b, n); !slices.Equal(got, []string{"List "}) {
		t.Fatalf("the reuse made the backend calls %q, want one snapshot: the List alone, which shows each pane's foreground", got)
	}
}

// The Manager's herdr is the one it drives: herdr's own client as it was
// given, and over the shim the copy bound to this Manager's registry, so a
// caller that reads the Manager's agents elsewhere (the engine's snapshots,
// a round's keys, the slot guard) finds them by their names; the shim it was
// given knows none.
func TestTheManagersHerdrKnowsItsAgentsNames(t *testing.T) {
	plain := newEnv(t)
	if got := plain.m.Herdr(); got != plain.m.d.Herdr || got == nil {
		t.Fatalf("on herdr Herdr() = %v, want the client the Manager was given", got)
	}

	e, b := newShimEnv(t)
	given := e.m.d.Herdr // New replaced it with the bound copy
	e.workspace()
	judge := e.session(RoleJudge)
	b.SetForeground("p1", terminal.Proc{PID: 7001, Name: "codex", Argv: []string{"codex"}})
	b.SetStatus("p1", "codex", terminal.StatusIdle)
	snap, err := e.m.Herdr().Snapshot(e.ctx)
	if a, ok := snap.AgentByName(store.Deref(judge.AgentName)); err != nil || !ok || a.PaneID != "p1" {
		t.Fatalf("the Manager's herdr lists %+v (%v), %v; want the judge's agent in p1 by its name", snap.Agents, ok, err)
	}
	if e.m.Herdr() != given {
		t.Fatal("Herdr() is not the copy the Manager drives")
	}
	unbound := herdrshim.New(b, herdrshim.Options{})
	snap, err = unbound.Snapshot(e.ctx)
	if _, ok := snap.AgentByName(store.Deref(judge.AgentName)); err != nil || ok {
		t.Fatalf("a shim bound to no registry lists the judge by its name (%v): the test proves nothing", err)
	}
}

// EnsurePane adds an on-demand role's pane over the shim as over herdr:
// claude-simplify below the judge, in the checkout, named and recorded by
// the backend's id; a second call finds it in the snapshot and splits
// nothing.
func TestEnsurePaneRunsOverTheTerminalShim(t *testing.T) {
	e, b := newShimEnv(t)
	ws := e.workspace()
	n := len(b.Calls())
	env := map[string]string{"WT_BRANCH": "review1", "MAGNUM_PR_URL": e.pr.URL}
	out, err := e.m.EnsurePane(e.ctx, e.pr, ws, "/Users/x/Projects/talkable.review1", env, e.spec(RoleSimplify))
	if err != nil || out.Panes[RoleSimplify] != "p4" {
		t.Fatalf("EnsurePane = %+v, %v; want claude-simplify in p4", out, err)
	}
	got := backendCalls(b, n)
	if !slices.Equal(got, []string{"List ", "Split p1", "Label p4"}) {
		t.Fatalf("backend calls %q, want a snapshot, a split of the judge's pane and the label", got)
	}
	if sp := b.splits[len(b.splits)-1]; sp.Place != terminal.Below || sp.Cwd != "/Users/x/Projects/talkable.review1" || sp.Env["WT_BRANCH"] != "review1" {
		t.Fatalf("Split got %+v, want below the judge in the checkout with the PR's env", sp)
	}
	if s := e.session(RoleSimplify); s.State != store.SessionStarting || store.Deref(s.HerdrPaneID) != "p4" || store.Deref(s.HerdrWorkspaceID) != "g1" {
		t.Fatalf("claude-simplify session %+v", s)
	}
	if p, err := b.Get(e.ctx, "p4"); err != nil || p.Label != "PR #11920 claude-simplify" {
		t.Fatalf("p4 = %+v, %v; want it named for claude-simplify", p, err)
	}
	n = len(b.Calls())
	again, err := e.m.EnsurePane(e.ctx, e.pr, out, "/Users/x/Projects/talkable.review1", env, e.spec(RoleSimplify))
	if err != nil || again.Panes[RoleSimplify] != "p4" || slices.Contains(backendCalls(b, n), "Split p1") {
		t.Fatalf("the second EnsurePane = %+v, %v after %q; want p4 and no split", again, err, backendCalls(b, n))
	}
}

// A shell role's command runs over the shim as over herdr: the idle shell
// is checked (Process, then WaitIdleShell's poll), the line editor cleared,
// the line typed once, and the done marker found on a line of its own by
// polling the screen (the echo of the typed line never matches), its status
// returned; the session goes live. A command that never prints its marker
// times out as herdr's wait does (ErrTimeout).
func TestRunShellRunsOverTheTerminalShim(t *testing.T) {
	e, b := newShimEnv(t)
	ws := e.workspace()
	role := e.spec(RoleCodexReview)
	pane := ws.Panes[RoleCodexReview]
	line, err := ShellLine(role, ShellData{BaseRef: "origin/master", ReportPath: "/tmp/codex.md", Marker: DoneMarker("r-1")})
	if err != nil {
		t.Fatal(err)
	}
	n := len(b.Calls())
	status, err := e.m.RunShell(e.ctx, e.pr, role, pane, line, DoneMarker("r-1"), 40*time.Minute)
	if err != nil || status != 0 {
		t.Fatalf("RunShell = %d, %v; want 0", status, err)
	}
	want := []string{"Process " + pane, "Process " + pane, "Keys " + pane, "Run " + pane, "Read " + pane}
	if got := backendCalls(b, n); !slices.Equal(got, want) {
		t.Fatalf("backend calls %q, want %q", got, want)
	}
	if got := b.Typed(pane); !slices.Equal(got, []string{"key:ctrl+u", "run: " + line}) {
		t.Fatalf("typed %q, want the line editor cleared and the line once", got)
	}
	if s := e.session(RoleCodexReview); s.State != store.SessionLive || s.LastPromptAt == nil || store.Deref(s.AgentKind) != KindShell {
		t.Fatalf("codex-review session %+v, want live", s)
	}

	b.mu.Lock()
	b.status = 2
	b.mu.Unlock()
	line2, err := ShellLine(role, ShellData{BaseRef: "origin/master", ReportPath: "/tmp/codex.md", Marker: DoneMarker("r-2")})
	if err != nil {
		t.Fatal(err)
	}
	if status, err := e.m.RunShell(e.ctx, e.pr, role, pane, line2, DoneMarker("r-2"), time.Minute); err != nil || status != 2 {
		t.Fatalf("a second run = %d, %v; want its own status 2, not the first run's marker", status, err)
	}
	if _, err := e.m.RunShell(e.ctx, e.pr, role, pane, "true", DoneMarker("r-3"), time.Minute); !errors.Is(err, ErrTimeout) {
		t.Fatalf("a command that never prints its marker: err = %v, want ErrTimeout", err)
	}
}
