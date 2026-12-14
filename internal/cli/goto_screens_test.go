package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/screens"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// onPanes puts e's magnum's panes on b, a new screen there shown as
// `magnum open` shows a pane (failing with showErr when it is set).
func (e *gotoEnv) onPanes(b terminal.Endpoint) {
	e.d.Binding = b
	e.tb = terminaltest.NewFake(b, terminal.Traits{})
	e.d.Show = func(_ context.Context, on terminal.Endpoint, pane string, _ bool) (app.Shown, error) {
		if e.showErr != nil {
			return app.Shown{}, e.showErr
		}
		return app.Shown{Where: terminal.Location{Backend: on.BackendName(), Server: "magnum", Place: on.Name, Group: "g1", Pane: pane}, Focused: true}, nil
	}
}

// A screen goto cannot show (here the one you focused last, in a terminal
// app's own tab) never has every click open another: the first click opens
// one in magnum's panes, marked as goto's, and waits for it to record
// itself; the next clicks show that one and hand it the request, also when
// it cannot be shown either (magnum's Herdr window closed), and on herdr,
// which focuses no screen, reveal magnum's session.
func TestThreeClicksWithAScreenGotoCannotShowOpenOneScreen(t *testing.T) {
	core := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/s/magnum/magnum.sock"}
	for _, tc := range []struct {
		name    string
		b       terminal.Endpoint
		showErr error
		want    string
	}{
		{"herdr-core", core, nil, "PR-12345 questions: the factory screen shows it at herdr-core session default, space main, tab t3, pane p1"},
		{"herdr-core with magnum's window closed", core, errors.New("no Herdr window shows core session magnum"),
			"PR-12345 questions: the factory screen goto opened takes it in pane p1 of herdr-core space reviews (not shown: no Herdr window shows core session magnum)"},
		{"herdr", terminal.Endpoint{Name: "reviews", Socket: "/s/herdr.sock"}, nil,
			"PR-12345 questions: the factory screen goto opened takes it in a tab of herdr session reviews; "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newGotoEnv(t)
			e.onPanes(tc.b)
			e.showErr, e.starts = tc.showErr, true
			at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
			e.running(screens.KindFactory, 501, at, at.Add(time.Hour), nil)
			var lines []string
			for range 3 {
				e.errb.Reset()
				if code := e.cmd("goto", "7"); code != 0 {
					t.Fatalf("exit %d: %s", code, e.errb.String())
				}
				lines = append(lines, e.line())
			}
			if labels, _ := e.opened(); !slices.Equal(labels, []string{"magnum-factory"}) || !slices.Equal(e.started, []int{901}) {
				t.Fatalf("opened %v, started %v: want one new screen in three clicks:\n%s", labels, e.started, strings.Join(lines, "\n"))
			}
			if e.envs[0][screens.EnvOpenedBy] != screens.OpenedByGoto {
				t.Fatalf("the new tab's environment %v names no goto", e.envs[0])
			}
			if g, ok := e.request(901); !ok || g.Key != "7" {
				t.Fatalf("the request of the screen goto opened: %+v %v", g, ok)
			}
			for _, l := range lines[1:] {
				if !strings.HasPrefix(l, "magnum goto: "+tc.want) || !strings.Contains(l, "pid 501 was not shown: it runs in no pane magnum knows") {
					t.Errorf("goto said %q, want %q and why pid 501 was not shown", l, tc.want)
				}
			}
		})
	}
}

// Two clicks at once open one screen: goto finds or opens a screen under a
// lock, so a click that comes while another opens one waits for it, then
// shows the screen the other opened.
func TestTwoClicksAtOnceOpenOneScreen(t *testing.T) {
	e := newGotoEnv(t)
	b := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/s/magnum/magnum.sock"}
	e.onPanes(b)
	unlock, err := screens.Lock(t.Context(), e.d.Layout.Screens())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- e.cmd("goto", "7") }()
	select {
	case code := <-done:
		unlock()
		t.Fatalf("the click did not wait for the other (exit %d): %s", code, e.errb.String())
	case <-time.After(300 * time.Millisecond):
	}
	// The other click's screen records itself, and that click lets go.
	e.record(screens.Record{Kind: screens.KindFactory, PID: 901, Started: time.Now().UTC(), ByGoto: true,
		Pane: &screens.Pane{Backend: screens.BackendHerdrCore, ID: "t7", Socket: b.Socket}})
	unlock()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if labels, _ := e.opened(); len(labels) != 0 || len(e.shown) != 1 || e.shown[0].ID != "t7" {
		t.Fatalf("opened %v, shown %v: want the screen the other click opened", labels, e.shown)
	}
	if g, ok := e.request(901); !ok || g.Key != "7" {
		t.Fatalf("its request: %+v %v", g, ok)
	}
}

// A board run narrowed to some PRs (--repo, --needs-me, --auto-approved)
// that leaves out the wait's PR is no board goto shows it on, nor is one
// capped by --limit, which may: the next board is, a name of any owner's
// --repo included; with none left, a new board opens.
func TestGotoSkipsABoardWhoseScopeLeavesOutThePR(t *testing.T) {
	e := newGotoEnv(t)
	e.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	pane := func(id string) *screens.Pane {
		return &screens.Pane{Backend: screens.BackendHerdrCore, ID: id, Socket: "/s/default.sock"}
	}
	e.record(screens.Record{Kind: screens.KindBoard, PID: 601, Started: at, Focused: at.Add(3 * time.Hour), Pane: pane("t1"),
		Scope: &screens.Scope{Repo: "talkable/website"}})
	e.record(screens.Record{Kind: screens.KindBoard, PID: 602, Started: at, Focused: at.Add(2 * time.Hour), Pane: pane("t2"),
		Scope: &screens.Scope{NeedsMe: true}})
	e.record(screens.Record{Kind: screens.KindBoard, PID: 604, Started: at, Focused: at.Add(90 * time.Minute), Pane: pane("t4"),
		Scope: &screens.Scope{Limit: 20}})
	e.record(screens.Record{Kind: screens.KindBoard, PID: 603, Started: at, Focused: at.Add(time.Hour), Pane: pane("t3"),
		Scope: &screens.Scope{Repo: "talkable"}})

	if code := e.cmd("goto", "talkable/talkable#5"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if g, ok := e.request(603); !ok || g.PR != 5 || len(e.shown) != 1 || e.shown[0].ID != "t3" {
		t.Fatalf("the board of talkable's request %+v %v, shown %v: want that board alone", g, ok, e.shown)
	}
	for _, pid := range []int{601, 602, 604} {
		if _, ok := e.request(pid); ok {
			t.Fatalf("the board of pid %d, which leaves the PR out, got the request", pid)
		}
	}
	want := "(3 PR boards that run were not shown: pid 601: its --repo talkable/website leaves the PR out; " +
		"pid 602: its --needs-me leaves the PR out; pid 604: its --limit 20 may leave the PR out)"
	if got := e.line(); !strings.Contains(got, "the PR board shows it at ") || !strings.HasSuffix(got, want) {
		t.Fatalf("goto said %q, want it to end %q", got, want)
	}

	if err := screens.Remove(e.d.Layout.Screens(), 603); err != nil {
		t.Fatal(err)
	}
	e.errb.Reset()
	if code := e.cmd("goto", "talkable/talkable#5"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if labels, typed := e.opened(); !slices.Equal(labels, []string{"magnum-tui"}) || !slices.Equal(typed, []string{"run:" + gotoBin + " tui --goto 'talkable/talkable#5'"}) {
		t.Fatalf("opened %v, typed %q: want a new board of every PR", labels, typed)
	}
}

// A click never leaves a bare shell in a tab: a screen's command line that
// no pane takes opens no tab, and a tab whose command does not start is
// closed.
func TestGotoLeavesNoBareShellTab(t *testing.T) {
	e := newGotoEnv(t)
	gotoSelf = func() (string, error) { return "/opt/magnum/bin/mag\x07num", nil }
	if code := e.cmd("goto", "7"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if labels, _ := e.opened(); len(labels) != 0 {
		t.Fatalf("opened %v for a line no pane takes", labels)
	}
	if got := e.line(); !strings.Contains(got, "the factory screen does not run here and none opened: ") {
		t.Fatalf("goto said %q", got)
	}

	gotoSelf = func() (string, error) { return gotoBin, nil }
	e.tb.Fail("Run", errors.New("the pane is gone"))
	e.errb.Reset()
	if code := e.cmd("goto", "7"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	var closed []string
	for _, c := range e.tb.Calls() {
		if c.Method == "CloseGroup" {
			closed = append(closed, c.Target)
		}
	}
	if labels, _ := e.opened(); !slices.Equal(labels, []string{"magnum-factory"}) || !slices.Equal(closed, []string{"g1"}) {
		t.Fatalf("opened %v, closed %v: want the tab whose command did not start closed", labels, closed)
	}
	if got := e.line(); !strings.Contains(got, "the pane is gone") || !strings.Contains(got, "its tab was closed") {
		t.Fatalf("goto said %q", got)
	}
}

// A lock goto cannot take (its folder cannot be made or opened) does not
// stop a click: goto goes on without it and logs why. Only a lock another
// goto holds past the wait says that one still opens a screen.
func TestGotoGoesOnWithoutALockItCannotTake(t *testing.T) {
	e := newGotoEnv(t)
	if err := os.MkdirAll(e.d.Layout.State(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.d.Layout.Screens(), []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := e.cmd("goto", "7"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: PR-12345 questions: opened the factory screen") {
		t.Fatalf("goto said %q, want the screen opened without the lock", got)
	}
	log, err := os.ReadFile(filepath.Join(e.d.Layout.Logs(), "goto.log"))
	if err != nil || !strings.Contains(string(log), "magnum goto: went on without the lock of finding or opening a screen: ") {
		t.Fatalf("goto.log = %q (%v), want the lock's error", log, err)
	}
}

// The close of a tab whose command did not start ends within the click's
// budget: at most gotoCloseWait from now, and never past the end of the
// budget, which the work before it leaves gotoCloseWait of.
func TestGotoClosesATabWithinItsBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	cctx, ccancel := gotoCloseContext(ctx)
	defer ccancel()
	if d, ok := cctx.Deadline(); !ok || time.Until(d) > gotoCloseWait {
		t.Fatalf("a close with time left: deadline in %v, want at most %v", time.Until(d), gotoCloseWait)
	}
	done, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer dcancel()
	end, _ := done.Deadline()
	cctx, ccancel = gotoCloseContext(done)
	defer ccancel()
	if d, ok := cctx.Deadline(); !ok || !d.Equal(end.Add(gotoCloseWait)) {
		t.Fatalf("a close after the work's deadline: deadline %v, want the budget's end %v", d, end.Add(gotoCloseWait))
	}
	if gotoBudget-gotoWorkBudget != gotoCloseWait {
		t.Fatalf("the work's budget %v and the close's %v do not add up to the click's %v", gotoWorkBudget, gotoCloseWait, gotoBudget)
	}
}

// A screen on Rex's default server (no REX_SERVER in its environment) is
// addressed at that server's socket: Rex for Mac's own on macOS, and on
// Linux <runtime dir>/rex/server.sock, where Rex keeps it there (none
// without a runtime directory: execx.RuntimeDir); a block of no session is
// not.
func TestGotoFindsAScreenOnRexsDefaultServer(t *testing.T) {
	p := screens.Pane{Backend: screens.BackendRex, ID: "block:1", Session: "session:2"}
	ep, err := screenRexEndpoint(p, "/Users/alice", "darwin", "/run/user/501")
	if err != nil || ep.Socket != "/Users/alice/Library/Application Support/rex/server.sock" || ep.Scope != "session:2" || ep.BackendName() != terminal.BackendRex {
		t.Fatalf("the default server: %+v %v", ep, err)
	}
	if ep, err := screenRexEndpoint(p, "/home/alice", "linux", "/run/user/1001"); err != nil || ep.Socket != "/run/user/1001/rex/server.sock" || ep.Scope != "session:2" {
		t.Fatalf("the default server on Linux: %+v %v", ep, err)
	}
	if _, err := screenRexEndpoint(p, "/home/alice", "linux", ""); err == nil || !strings.Contains(err.Error(), "XDG_RUNTIME_DIR") {
		t.Fatalf("the default server on Linux with no XDG_RUNTIME_DIR: %v", err)
	}
	p.Socket = "/s/rex.sock"
	for _, goos := range []string{"darwin", "linux"} {
		if ep, err := screenRexEndpoint(p, "/Users/alice", goos, "/run/user/501"); err != nil || ep.Socket != "/s/rex.sock" {
			t.Fatalf("a named server on %s: %+v %v", goos, ep, err)
		}
	}
	if _, err := screenRexEndpoint(screens.Pane{Backend: screens.BackendRex, ID: "block:1", Socket: "/s/rex.sock"}, "/Users/alice", "darwin", ""); err == nil {
		t.Fatal("a block of no session was addressed")
	}
}

// A screen that ended never comes back: a focus report after its record is
// removed writes nothing.
func TestAScreenThatEndedNeverComesBackOnAFocus(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	self := openScreenSelf(t.Context(), l, screens.KindFactory, nil)
	if self == nil {
		t.Fatal("no record")
	}
	self.close()
	self.focused(true, time.Now())
	if recs, err := screens.List(l.Screens()); err != nil || len(recs) != 0 {
		t.Fatalf("records after the end: %+v %v", recs, err)
	}
}
