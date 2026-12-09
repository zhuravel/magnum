package rexterm_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// liveServer is a Rex server the live test started for itself: its own
// state in a temporary directory, its socket behind a short link in /tmp
// (a socket path has a length limit), program resume off, and shells that
// read no zsh startup file of the user's (ZDOTDIR is an empty directory).
type liveServer struct {
	bin, dir, link string
	wait           time.Duration // how long start waits for the server to answer
	cmd            *exec.Cmd
}

func (s *liveServer) socket() string { return filepath.Join(s.link, "server.sock") }

// env is the server's environment: nothing of the test's but what a shell
// needs, no REX_* but its own, and no history file, so nothing the test types
// reaches a shell history.
func (s *liveServer) env() []string {
	return []string{"HOME=" + filepath.Join(s.dir, "home"), "USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("USER"),
		"SHELL=/bin/zsh", "ZDOTDIR=" + filepath.Join(s.dir, "zdot"), "HISTFILE=/dev/null", "TMPDIR=" + filepath.Join(s.dir, "tmp"),
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8", "TERM=xterm-256color", "REX_AUTOSTART=0",
		"REX_RUNTIME_DIR=" + s.link}
}

// start starts the server and waits until it answers, for s.wait at most.
func (s *liveServer) start() error {
	log, err := os.OpenFile(filepath.Join(s.dir, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(s.bin, "server", "run", "--listen", "unix://"+s.socket(), "--state-dir", filepath.Join(s.dir, "state"),
		"--config", filepath.Join(s.dir, "init.lua"))
	cmd.Env, cmd.Stdout, cmd.Stderr = s.env(), log, log
	if err := cmd.Start(); err != nil {
		return err
	}
	s.cmd = cmd
	for deadline := time.Now().Add(s.wait); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(s.socket()); err == nil && s.ctl("ls", "--json") == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the Rex server did not answer in %s; its log is %s", s.wait, filepath.Join(s.dir, "server.log"))
		}
	}
}

// launch starts the server for t, its stop registered with t's cleanup
// first: a server that does not answer in time is stopped all the same.
func (s *liveServer) launch(t *testing.T) error {
	t.Helper()
	t.Cleanup(func() { s.stop(t) })
	return s.start()
}

// ctl runs `rex -S <socket> args...` in the server's environment.
func (s *liveServer) ctl(args ...string) error {
	cmd := exec.Command(s.bin, append([]string{"-S", s.socket()}, args...)...)
	cmd.Env = s.env()
	return cmd.Run()
}

// stop stops the server and waits for it to exit (killing it after 10s).
func (s *liveServer) stop(t *testing.T) {
	t.Helper()
	if s.cmd == nil {
		return
	}
	if err := s.ctl("server", "stop"); err != nil {
		t.Logf("rex server stop: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		<-done
		t.Errorf("the Rex server did not stop in 10s; killed it")
	}
	s.cmd = nil
}

// startLiveServer starts the test's own Rex server, which t's cleanup stops
// and whose link it removes.
func startLiveServer(t *testing.T, bin string) *liveServer {
	t.Helper()
	s := &liveServer{bin: bin, dir: t.TempDir(), link: fmt.Sprintf("/tmp/magnum-live-rex-%d", os.Getpid()), wait: 15 * time.Second}
	for _, d := range []string{"run", "state", "home", "zdot", "tmp"} {
		if err := os.MkdirAll(filepath.Join(s.dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.dir, "init.lua"), []byte("rex.set(\"resume.defaults\", false)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.dir, "run"), s.link); err != nil {
		t.Fatalf("the socket's link: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(s.link); err != nil {
			t.Errorf("removing the socket's link: %v", err)
		}
	})
	if err := s.launch(t); err != nil {
		t.Fatal(err)
	}
	return s
}

// The live test's server is stopped when the test ends even when it never
// answered (a start that timed out): nothing of the test keeps running. A
// rex whose server never listens stands in for one that starts too slowly.
// Its stop waits up to 5 s for the server's pid file: on a loaded machine
// the start's 300 ms can end before `server run` wrote it, and a stop that
// killed nothing then failed the test 10 s later.
func TestALiveServerThatNeverAnswersIsStopped(t *testing.T) {
	dir := t.TempDir()
	pidFile, bin := filepath.Join(dir, "pid"), filepath.Join(dir, "rex")
	script := "#!/bin/sh\ncase \"$*\" in\n*'server run'*) echo $$ > '" + pidFile + "'; exec sleep 60 ;;\n" +
		"*'server stop'*) i=0; while [ ! -s '" + pidFile + "' ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done\n" +
		"kill \"$(cat '" + pidFile + "')\"; exit 0 ;;\nesac\nexit 4\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &liveServer{bin: bin, dir: t.TempDir(), link: t.TempDir(), wait: 300 * time.Millisecond}
	t.Run("a start that times out", func(t *testing.T) {
		if err := s.launch(t); err == nil {
			t.Error("a server that never answers started")
		}
	})
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the server never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("the server (pid %d) still ran after its test ended", pid)
	}
}

// TestLiveRexAdapter drives every method of the adapter against a Rex
// server it starts for itself, with plain shell programs. It runs only with
// MAGNUM_LIVE_REX=1 and the rex binary in MAGNUM_LIVE_REX_BIN, and touches
// no other server: its own has a magnum-live- socket link and session.
func TestLiveRexAdapter(t *testing.T) {
	if os.Getenv("MAGNUM_LIVE_REX") != "1" {
		t.Skip("set MAGNUM_LIVE_REX=1 and MAGNUM_LIVE_REX_BIN to the rex binary to run against a Rex server of the test's own")
	}
	bin := os.Getenv("MAGNUM_LIVE_REX_BIN")
	if bin == "" {
		t.Fatal("MAGNUM_LIVE_REX_BIN names no rex binary")
	}
	srv := startLiveServer(t, bin)
	ep := terminal.Endpoint{Name: "magnum-live-rexterm", Socket: srv.socket()}
	b, err := rexterm.New(bin, ep)
	if err != nil {
		t.Fatal(err)
	}
	l := &live{t: t, b: b, srv: srv}
	l.openAndList()
	l.labels()
	l.focus()
	l.scripts()
	l.reads()
	l.bounded()
	l.screens()
	l.process()
	l.childForeground()
	l.keys()
	l.keyBytes()
	l.sendToShell()
	l.send()
	l.status()
	l.sendBlocked()
	l.ended()
	l.refusals()
	l.closed()
	l.restart()
}

// live is the live test's state: the backend, its server, and what the
// steps made.
type live struct {
	t                *testing.T
	b                *rexterm.Backend
	srv              *liveServer
	g1, g2           terminal.Group
	root, below, rgt terminal.Pane
	dir1             string
}

func (l *live) ctx() context.Context { return l.t.Context() }

func (l *live) must(what string, err error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatalf("%s: %v", what, err)
	}
}

// waitFor polls cond every 100ms for up to 10s.
func (l *live) waitFor(what string, cond func() bool) {
	l.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			l.t.Fatalf("waited 10s for %s", what)
		}
	}
}

func (l *live) read(pane string, r terminal.ReadSpec) terminal.Screen {
	l.t.Helper()
	s, err := l.b.Read(l.ctx(), pane, r)
	l.must(fmt.Sprintf("Read(%+v)", r), err)
	return s
}

// shows waits until pane's recent text has want.
func (l *live) shows(pane, want string) {
	l.t.Helper()
	l.waitFor(fmt.Sprintf("%q in %s", want, pane), func() bool {
		return strings.Contains(l.read(pane, terminal.ReadSpec{Source: terminal.RecentUnwrapped}).Text, want)
	})
}

func (l *live) timed(what string, f func()) {
	start := time.Now()
	f()
	l.t.Logf("%s took %s", what, time.Since(start).Round(time.Millisecond))
}

func (l *live) openAndList() {
	t, ctx := l.t, l.ctx()
	l.timed("List of a session that does not exist yet", func() {
		v, err := l.b.List(ctx)
		l.must("List", err)
		if len(v.Groups)+len(v.Panes) > 0 {
			t.Fatalf("List before any Open = %+v", v)
		}
	})
	l.dir1 = t.TempDir()
	env := map[string]string{"MAGNUM_LIVE_X": "alice and bob"}
	var err error
	l.timed("Open that makes the session", func() {
		l.g1, l.root, err = l.b.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g1", Cwd: l.dir1, Env: env})
	})
	l.must("Open", err)
	l.timed("Open in the session", func() {
		l.g2, _, err = l.b.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g1", Cwd: t.TempDir()})
	})
	l.must("Open of a second group of the label", err)
	if l.g1.ID == l.g2.ID || l.root.Group != l.g1.ID || l.g1.Label != "magnum-live-g1" {
		t.Fatalf("Open gave %+v and %+v, root %+v", l.g1, l.g2, l.root)
	}
	t.Logf("Open: group %s, root %s labeled %q", l.g1.ID, l.root.ID, l.root.Label)
	l.below, err = l.b.Split(ctx, l.root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: t.TempDir()})
	l.must("Split below", err)
	l.timed("Split right", func() { l.rgt, err = l.b.Split(ctx, l.root.ID, terminal.PaneSpec{}) })
	l.must("Split right", err)
	if l.below.Group != l.g1.ID || l.rgt.Group != l.g1.ID {
		t.Fatalf("splits %+v %+v not in %s", l.below, l.rgt, l.g1.ID)
	}
	var v terminal.View
	l.timed("List of 2 groups and 4 panes", func() { v, err = l.b.List(ctx) })
	l.must("List", err)
	in := 0
	for _, p := range v.Panes {
		if p.Group == l.g1.ID {
			in++
		}
	}
	if len(v.Groups) != 2 || in != 3 || len(v.Panes) != 4 {
		t.Fatalf("List = %+v, want 2 groups and 3 panes in %s", v, l.g1.ID)
	}
	t.Logf("List: %d groups, %d panes; group labels %q and %q", len(v.Groups), len(v.Panes), v.Groups[0].Label, v.Groups[1].Label)
	fresh, err := rexterm.New(l.srv.bin, terminal.Endpoint{Name: "MAGNUM-LIVE-REXTERM", Socket: l.srv.socket()})
	l.must("New", err)
	if v2, err := fresh.List(ctx); err != nil || len(v2.Panes) != 4 {
		t.Fatalf("a second backend, the label in capitals: List = %+v, %v", v2, err)
	}
}

func (l *live) labels() {
	t, ctx := l.t, l.ctx()
	for _, label := range []string{"judge", ""} {
		l.must("Label", l.b.Label(ctx, l.below.ID, label))
		p, err := l.b.Get(ctx, l.below.ID)
		l.must("Get", err)
		if p.Label != label {
			t.Fatalf("Get after Label(%q) = %q", label, p.Label)
		}
	}
	if err := l.b.Label(ctx, l.below.ID, "bad\alabel"); err == nil || errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Label with a control character = %v, want Rex's refusal", err)
	} else {
		t.Logf("Label with a control character: %v", err)
	}
	if err := l.b.Label(ctx, l.below.ID, "  padded  "); err != nil {
		t.Fatal(err)
	}
	p, _ := l.b.Get(ctx, l.below.ID)
	t.Logf("Label(%q) reads back %q", "  padded  ", p.Label)
}

// focus makes a block's window the session's active window and the block
// its focused one, as session.view shows them, in either window.
func (l *live) focus() {
	t, ctx := l.t, l.ctx()
	v, err := l.b.List(ctx)
	l.must("List", err)
	var other string
	for _, p := range v.Panes {
		if p.Group == l.g2.ID {
			other = p.ID
		}
	}
	for _, c := range []struct{ group, pane string }{{l.g1.ID, l.below.ID}, {l.g2.ID, other}, {l.g1.ID, l.rgt.ID}} {
		l.timed("Focus", func() { l.must("Focus", l.b.Focus(ctx, c.pane)) })
		if w, b := l.focused(); w != c.group || b != c.pane {
			t.Fatalf("after Focus(%s): active window %s, focused block %s; want %s, %s", c.pane, w, b, c.group, c.pane)
		}
	}
	t.Logf("Focus: the active window and its focused block follow the focus")
}

// focused is the session's active window and that window's focused block,
// as session.view shows them, read by a rex of the test's own.
func (l *live) focused() (window, block string) {
	cmd := exec.Command(l.srv.bin, "-S", l.srv.socket(), "do", "-s", "magnum-live-rexterm", "--json", "-e",
		`return rex.call("session.view", {session_id = rex.session_id})`)
	cmd.Env = l.srv.env()
	out, err := cmd.Output()
	l.must("session.view", err)
	var v struct {
		Active  string `json:"active_window_id"`
		Windows []struct {
			ID      string `json:"window_id"`
			Focused string `json:"focused_block_id"`
		} `json:"windows"`
	}
	l.must("reading session.view", json.Unmarshal(out, &v))
	for _, w := range v.Windows {
		if w.ID == v.Active {
			return w.ID, w.Focused
		}
	}
	return v.Active, ""
}

// scripts runs the adapter's two Lua scripts as Rex runs them: the batch
// stops at its first error (the window after a failed call is never made),
// and the list goes on past a block's call that Rex answered with an error
// (one with an API status).
func (l *live) scripts() {
	t, ctx := l.t, l.ctx()
	run := rexterm.ExecRun(l.srv.bin)
	do := func(script string, in any) map[string]any {
		t.Helper()
		stdin, err := json.Marshal(in)
		l.must("the script's arguments", err)
		out, stderr, exit, err := run(ctx, stdin, []string{"-S", l.srv.socket(), "do", "-s", l.b.Endpoint().Name, "-e", script, "--args", "-", "--json"})
		var res map[string]any
		if err != nil || exit != 0 || json.Unmarshal(out, &res) != nil {
			t.Fatalf("rex do = exit %d, %v, %q, %q", exit, err, out, stderr)
		}
		return res
	}
	shell := map[string]any{"block": map[string]any{"flavor": "com.superlogical.terminal.shell"}}
	res := do(rexterm.BatchScript, map[string]any{"calls": []any{
		map[string]any{"method": "block.close", "session": true, "payload": map[string]any{"block_id": "block:01a23f00-0000-7000-8000-000000000001"}},
		map[string]any{"method": "session.new_window", "session": true, "payload": map[string]any{"window_label": "magnum-live-never", "focus": false, "layout": shell}},
	}})
	results, _ := res["results"].([]any)
	if len(results) != 1 || !strings.Contains(fmt.Sprint(results[0]), "not found") {
		t.Fatalf("the batch after a failed call = %v, want that call's error alone", res)
	}
	v, err := l.b.List(ctx)
	l.must("List", err)
	if slices.ContainsFunc(v.Groups, func(g terminal.Group) bool { return g.Label == "magnum-live-never" }) {
		t.Fatalf("the batch made the window after its failed call: %+v", v.Groups)
	}
	res = do(rexterm.ListScript, map[string]any{"methods": []string{"com.superlogical.terminal.title", "com.superlogical.terminal.nope"}})
	blocks, _ := res["blocks"].([]any)
	if len(blocks) != len(v.Panes) || res["error"] != nil || !strings.Contains(fmt.Sprint(blocks[len(blocks)-1]), "status=") {
		t.Fatalf("the list with a method Rex has not = %v, want every block with that method's error", res)
	}
	t.Logf("the batch stopped at %v; the list went on past %d errors with a status", results[0], len(blocks))
}

func (l *live) reads() {
	t, ctx := l.t, l.ctx()
	l.waitFor("the root's prompt", func() bool { return l.read(l.root.ID, terminal.ReadSpec{}).Text != "" })
	l.must("Run", l.b.Run(ctx, l.root.ID, `seq -f 'row-%04g' 1 40; echo "x=$MAGNUM_LIVE_X"; echo "wd=$(pwd -P)"`))
	l.shows(l.root.ID, "wd=")
	all := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped})
	dir, _ := filepath.EvalSymlinks(l.dir1)
	for _, want := range []string{"row-0001", "row-0040", "x=alice and bob", "wd=" + dir} {
		if !strings.Contains(all.Text, want) {
			t.Fatalf("the recent read lacks %q: %q", want, all.Text)
		}
	}
	var vis terminal.Screen
	l.timed("Read visible", func() { vis = l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Visible}) })
	rows := strings.Split(vis.Text, "\n")
	if len(rows) > 24 || !strings.Contains(vis.Text, "row-0040") || strings.Contains(vis.Text, "row-0010") {
		t.Fatalf("the visible read (%d rows) = %q", len(rows), vis.Text)
	}
	t.Logf("Read visible: %d rows, first %q, last %q", len(rows), rows[0], rows[len(rows)-1])
	ansi := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Visible, ANSI: true})
	if !strings.Contains(ansi.Text, "row-0040") || strings.Contains(ansi.Text, "row-0010") {
		t.Fatalf("the visible ANSI read = %q", ansi.Text)
	}
	var three terminal.Screen
	l.timed("Read recent, 3 lines", func() { three = l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 3}) })
	if got := strings.Split(three.Text, "\n"); len(got) != 3 || !strings.Contains(three.Text, "wd=") {
		t.Fatalf("Read(recent, 3) = %q", three.Text)
	}
	before := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 5})
	l.must("Run", l.b.Run(ctx, l.root.ID, "echo bye-from-alice"))
	l.shows(l.root.ID, "bye-from-alice")
	after := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 5})
	if after.Revision == before.Revision {
		t.Fatalf("the revision stayed %d while the text changed", after.Revision)
	}
	l.must("Run", l.b.Run(ctx, l.root.ID, "printf '%0200d\\n' 7"))
	l.shows(l.root.ID, strings.Repeat("0", 199)+"7")
	wrapped := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 8})
	unwrapped := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 8})
	if strings.Contains(wrapped.Text, strings.Repeat("0", 199)+"7") || !strings.Contains(unwrapped.Text, strings.Repeat("0", 199)+"7") {
		t.Fatalf("a 200-column line: recent %q, unwrapped %q", wrapped.Text, unwrapped.Text)
	}
	t.Logf("a 200-column line: wrapped in the recent read, whole in the unwrapped one")
}

// bounded reads a long history through a backend whose runner counts the
// bytes rex wrote: a read of 3 lines, and one of the screen, move a few KiB;
// a read of all of it moves the whole history.
func (l *live) bounded() {
	t, ctx := l.t, l.ctx()
	run := rexterm.ExecRun(l.srv.bin)
	moved := 0
	counting := rexterm.NewWithRunner(func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		out, stderr, exit, err := run(ctx, stdin, args)
		moved += len(out)
		return out, stderr, exit, err
	}, l.b.Endpoint())
	read := func(spec terminal.ReadSpec) (string, int) {
		t.Helper()
		moved = 0
		s, err := counting.Read(ctx, l.root.ID, spec)
		l.must(fmt.Sprintf("Read(%+v)", spec), err)
		return s.Text, moved
	}
	l.must("Run", l.b.Run(ctx, l.root.ID, "seq -f 'history-row-%06g' 1 20000"))
	l.waitFor("the history's last row", func() bool {
		return strings.Contains(l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: 3}).Text, "history-row-020000")
	})
	three, n3 := read(terminal.ReadSpec{Source: terminal.Recent, Lines: 3})
	vis, nVis := read(terminal.ReadSpec{Source: terminal.Visible})
	all, nAll := read(terminal.ReadSpec{Source: terminal.RecentUnwrapped})
	if rows := strings.Split(three, "\n"); len(rows) != 3 || !strings.Contains(three, "history-row-020000") {
		t.Fatalf("Read(recent, 3) of the long history = %q", three)
	}
	if !strings.Contains(vis, "history-row-020000") || strings.Contains(vis, "history-row-019900") {
		t.Fatalf("the visible read of the long history = %q", vis)
	}
	if n3 > 16<<10 || nVis > 64<<10 || n3*20 > nAll {
		t.Fatalf("over a %d-byte history, a read of 3 lines moved %d bytes and one of the screen %d, the whole history %d",
			len(all), n3, nVis, nAll)
	}
	t.Logf("over a %d-byte history: a read of 3 lines moved %d bytes, one of the screen %d, one of all of it %d", len(all), n3, nVis, nAll)
}

// screens checks the visible read against Rex's own text capture: on a
// screen of colors, tabs, wide characters and a wrapped line, its text is
// the text capture's rows of the screen; on the alternate screen, the
// alternate screen alone, never the history behind it.
func (l *live) screens() {
	t, ctx := l.t, l.ctx()
	l.must("Run", l.b.Run(ctx, l.root.ID, `clear; printf '\033[31mred\033[0m  mid  \tTAB|\n'; printf '漢字 wide 🙂 end\n'; printf '%0200d\n' 7; printf 'trail   \n'; printf '\033[44m      \033[0m bg\n'; printf 'a\tb\tc\n'; echo styled-$((40+2))`))
	l.shows(l.root.ID, "styled-42")
	var vis, text string
	l.waitFor("the visible read to be the text capture's rows", func() bool {
		vis = l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Visible}).Text
		text = l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Recent, Lines: strings.Count(vis, "\n") + 1}).Text
		return vis == text
	})
	for _, want := range []string{"red  mid        TAB|", "漢字 wide 🙂 end", "trail   ", "       bg", "a       b       c", strings.Repeat("0", 80)} {
		if !strings.Contains(vis, want) {
			t.Fatalf("the visible read lacks %q: %q", want, vis)
		}
	}
	t.Logf("a styled screen: the visible read (%d rows) is the text capture's rows", strings.Count(vis, "\n")+1)
	l.must("Run", l.b.Run(ctx, l.root.ID, `printf '\033[?1049h\033[HALT-LINE\n'; sleep 3; printf '\033[?1049l'`))
	l.waitFor("the alternate screen", func() bool {
		return l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Visible}).Text == "ALT-LINE"
	})
	if ansi := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Visible, ANSI: true}).Text; strings.Contains(ansi, "styled-42") ||
		!strings.Contains(ansi, "ALT-LINE") {
		t.Fatalf("the visible ANSI read of the alternate screen = %q", ansi)
	}
	l.waitFor("the shell's screen again", func() bool {
		return strings.Contains(l.read(l.root.ID, terminal.ReadSpec{Source: terminal.Visible}).Text, "styled-42")
	})
	t.Logf("the alternate screen: the visible read is %q alone", "ALT-LINE")
}

func (l *live) process() {
	t, ctx := l.t, l.ctx()
	p, err := l.b.Process(ctx, l.root.ID)
	l.must("Process", err)
	if !terminal.IdleShell(p) {
		t.Fatalf("the root at its prompt: %+v", p)
	}
	t.Logf("Process idle: %+v", p)
	idle := l.foreground(l.root.ID)
	if !idle.Known || !idle.Shell || idle.Name == "" {
		t.Fatalf("the foreground of the root at its prompt = %+v, want the shell, known", idle)
	}
	l.must("Run", l.b.Run(ctx, l.root.ID, "sleep 30"))
	l.waitFor("sleep in the foreground", func() bool {
		p, err = l.b.Process(ctx, l.root.ID)
		return err == nil && len(p.Foreground) == 1 && p.Foreground[0].Name == "sleep"
	})
	if terminal.IdleShell(p) || p.ShellPID <= 0 {
		t.Fatalf("a pane running sleep: %+v", p)
	}
	t.Logf("Process busy: %+v", p)
	g, err := l.b.Get(ctx, l.root.ID)
	l.must("Get", err)
	dir, _ := filepath.EvalSymlinks(l.dir1)
	if g.Cwd != dir || g.ForegroundCwd != dir {
		t.Fatalf("Get's cwds = %q and %q, want %q", g.Cwd, g.ForegroundCwd, dir)
	}
	if busy := l.foreground(l.root.ID); busy != (terminal.Foreground{Known: true, Name: "sleep", Argv0: "sleep", ShellPID: p.ShellPID}) {
		t.Fatalf("the foreground of a pane running sleep = %+v, want sleep, no shell, known", busy)
	}
	t.Logf("Get and List's foreground: %+v at the prompt, sleep's while it runs", idle)
	l.must("Keys", l.b.Keys(ctx, l.root.ID, terminal.KeyCtrlC))
	l.waitFor("an idle shell after ctrl+c", func() bool {
		p, err = l.b.Process(ctx, l.root.ID)
		return err == nil && terminal.IdleShell(p)
	})
}

// childForeground runs a program whose child runs briefly in its group
// (sh -c 'sleep 4; read -r x': sleep is sh's child, and sh leads the job's
// group, as a hook's child runs under Claude Code). While sleep runs (ps
// shows it as sh's child), every Process gives the job's leader, sh, as the
// foreground group, as ps shows the shell's terminal's foreground group
// (tpgid), whatever process Rex names as the foreground (the log says which,
// with Rex's answer). Once sleep ends and sh reads, the group is still sh.
// The T5 review's P3-3: a record of the group read during a hook must name
// the agent, not the hook's child.
func (l *live) childForeground() {
	t, ctx := l.t, l.ctx()
	pane := l.root.ID
	l.must("Run", l.b.Run(ctx, pane, `sh -c 'sleep 4; read -r x'`))
	var p terminal.Process
	var err error
	l.waitFor("sh's job in the foreground", func() bool {
		p, err = l.b.Process(ctx, pane)
		return err == nil && p.ShellPID > 0 && len(p.Foreground) == 1 && !terminal.IdleShell(p) && p.Foreground[0].Name != "zsh"
	})
	group := l.terminalGroup(p.ShellPID)
	var child int
	l.waitFor("sleep as the job leader's child", func() bool {
		child = l.childOf(group, "sleep")
		return child > 0
	})
	named := map[string]bool{}
	for range 10 {
		p, err = l.b.Process(ctx, pane)
		l.must("Process", err)
		if len(p.Foreground) != 1 {
			t.Fatalf("Process while sleep runs = %+v, want one foreground process", p)
		}
		named[fmt.Sprintf("%s (pid %d)", p.Foreground[0].Name, p.Foreground[0].PID)] = true
		if p.ForegroundGroup != group {
			raw, _ := rexterm.RawProcess(ctx, l.b, pane)
			t.Fatalf("Process while sh's child sleep (pid %d) runs = %+v, want the job's leader %d (ps) as its group; Rex's answer: %s",
				child, p, group, raw)
		}
		time.Sleep(100 * time.Millisecond)
	}
	raw, err := rexterm.RawProcess(ctx, l.b, pane)
	l.must("the process answer", err)
	t.Logf("while sh's child sleep (pid %d) runs, Rex names %v as the foreground; the group is %d (ps), as Process says; Rex's answer: %s",
		child, slices.Sorted(maps.Keys(named)), group, raw)
	l.waitFor("sh, reading, in the foreground", func() bool {
		p, err = l.b.Process(ctx, pane)
		return err == nil && len(p.Foreground) == 1 && p.Foreground[0].PID == group
	})
	if p.ForegroundGroup != group {
		t.Fatalf("Process while sh reads = %+v, want sh (pid %d) as the group", p, group)
	}
	l.must("Keys", l.b.Keys(ctx, pane, terminal.KeyCtrlC))
	l.waitFor("an idle shell after ctrl+c", func() bool {
		p, err = l.b.Process(ctx, pane)
		return err == nil && terminal.IdleShell(p)
	})
}

// childOf is the pid of the child of parent named name, as pgrep sees it
// (by its exact name); 0 when there is none.
func (l *live) childOf(parent int, name string) int {
	l.t.Helper()
	out, err := exec.CommandContext(l.ctx(), "pgrep", "-x", "-P", strconv.Itoa(parent), name).Output()
	if _, none := errors.AsType[*exec.ExitError](err); none {
		return 0
	}
	l.must("pgrep", err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0
	}
	return pid
}

// terminalGroup is the foreground process group of shell's terminal, as ps
// shows it (tpgid).
func (l *live) terminalGroup(shell int) int {
	l.t.Helper()
	out, err := exec.CommandContext(l.ctx(), "ps", "-o", "tpgid=", "-p", strconv.Itoa(shell)).Output()
	l.must("ps of the shell", err)
	g, err := strconv.Atoi(strings.TrimSpace(string(out)))
	l.must("ps's tpgid", err)
	return g
}

// foreground is pane's foreground as Get reads it, checked to be List's too.
func (l *live) foreground(pane string) terminal.Foreground {
	l.t.Helper()
	g, err := l.b.Get(l.ctx(), pane)
	l.must("Get", err)
	v, err := l.b.List(l.ctx())
	l.must("List", err)
	i := slices.IndexFunc(v.Panes, func(p terminal.Pane) bool { return p.ID == pane })
	if i < 0 || v.Panes[i].Foreground != g.Foreground {
		l.t.Fatalf("List's foreground of %s differs from Get's %+v: %+v", pane, g.Foreground, v.Panes)
	}
	return g.Foreground
}

// runs waits until name is pane's foreground process.
func (l *live) runs(pane, name string) {
	l.t.Helper()
	l.waitFor(name+" in the foreground", func() bool {
		p, err := l.b.Process(l.ctx(), pane)
		return err == nil && len(p.Foreground) == 1 && p.Foreground[0].Name == name
	})
}

func (l *live) keys() {
	ctx := l.t.Context()
	// read is a builtin, so the shell stays in the foreground; keys typed
	// before it runs wait in the tty for it.
	l.must("Run", l.b.Run(ctx, l.root.ID, `read -r ans; echo "ans=[$ans]"`))
	l.must("Keys", l.b.Keys(ctx, l.root.ID, "Y", "?", "é", "/", terminal.KeyEnter))
	l.shows(l.root.ID, "ans=[Y?é/]")
	l.t.Logf("Keys(Y ? é / enter) typed %q", "ans=[Y?é/]")
	l.must("Keys", l.b.Keys(ctx, l.root.ID, terminal.KeyEsc, terminal.KeyCtrlU))
}

// keyBytes presses every key of magnum's vocabulary into a program that
// writes the bytes it reads (od, the terminal raw) and checks each: the named
// keys as a terminal sends them, ctrl+<a-z> as its control byte, characters
// as themselves.
func (l *live) keyBytes() {
	t, ctx := l.t, l.ctx()
	l.must("Run", l.b.Run(ctx, l.root.ID, `stty raw -echo min 0 time 20; od -An -tx1 -v > keys.hex; stty sane; echo keys-$((40+2))-read`))
	l.waitFor("od reading the keys", func() bool {
		p, err := l.b.Process(ctx, l.root.ID)
		return err == nil && len(p.Foreground) == 1 && p.Foreground[0].Name == "od"
	})
	named := []terminal.Key{terminal.KeyUp, terminal.KeyDown, "right", "left", "tab", "backspace", terminal.KeyEnter, terminal.KeyEsc}
	want := "1b5b41" + "1b5b42" + "1b5b43" + "1b5b44" + "09" + "7f" + "0d" + "1b"
	var ctrl, chars []terminal.Key
	for c := 'a'; c <= 'z'; c++ {
		ctrl = append(ctrl, terminal.Key("ctrl+"+string(c)))
		want += fmt.Sprintf("%02x", c-'a'+1)
	}
	for _, c := range "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/?" {
		chars = append(chars, terminal.Key(string(c)))
		want += fmt.Sprintf("%02x", c)
	}
	l.must("Keys", l.b.Keys(ctx, l.root.ID, named...))
	l.must("Keys", l.b.Keys(ctx, l.root.ID, ctrl...))
	l.must("Keys", l.b.Keys(ctx, l.root.ID, chars...))
	l.shows(l.root.ID, "keys-42-read")
	raw, err := os.ReadFile(filepath.Join(l.dir1, "keys.hex"))
	l.must("the bytes od read", err)
	if got := strings.Join(strings.Fields(string(raw)), ""); got != want {
		t.Fatalf("the keys sent\n%s\nwant\n%s", got, want)
	}
	t.Logf("%d keys sent the bytes a terminal sends: up %s, down %s, right %s, left %s, tab %s, backspace %s, enter %s, escape %s, ctrl+a %s ... ctrl+z %s",
		len(named)+len(ctrl)+len(chars), want[0:6], want[6:12], want[12:18], want[18:24], want[24:26], want[26:28], want[28:30], want[30:32],
		want[32:34], want[82:84])
}

// sendText is the text the live Send steps type: two lines, a tab and quotes.
const sendText = "Review PR #12 of alice.\n\tThen \"post\" it, bob."

// send sends a text of many lines into a program that writes the bytes it
// reads (od, the terminal raw), once where the program asked for bracketed
// paste and once where it did not: each time the text arrives whole, its
// line breaks as Rex sends them, and one Enter (0d) after it, no more.
func (l *live) send() {
	t, ctx := l.t, l.ctx()
	for i, bracketed := range []bool{true, false} {
		file := filepath.Join(t.TempDir(), "send.hex")
		on := ""
		if bracketed {
			on = `printf '\033[?2004h'; `
		}
		// The mark od's end prints is the step's own (sent-1-read, then
		// sent-2-read), and the line typed does not hold it.
		l.must("Run", l.b.Run(ctx, l.root.ID, on+`stty raw -echo min 0 time 20; od -An -tx1 -v > '`+file+
			`'; stty sane; printf '\033[?2004l'; echo sent-$((`+strconv.Itoa(i)+`+1))-read`))
		l.runs(l.root.ID, "od")
		var err error
		l.timed(fmt.Sprintf("Send (bracketed paste %v)", bracketed), func() { err = l.b.Send(ctx, l.root.ID, sendText) })
		l.must("Send", err)
		l.shows(l.root.ID, fmt.Sprintf("sent-%d-read", i+1))
		raw, err := os.ReadFile(file)
		l.must("the bytes od read", err)
		got := strings.Join(strings.Fields(string(raw)), "")
		want := func(lineBreak string) string {
			s := strings.ReplaceAll(sendText, "\n", lineBreak)
			if bracketed {
				s = "\x1b[200~" + s + "\x1b[201~"
			}
			return hex.EncodeToString([]byte(s + "\r"))
		}
		switch got {
		case want("\n"):
			t.Logf("Send with bracketed paste %v: the text whole, its line break as LF, then one Enter: %s", bracketed, got)
		case want("\r"):
			t.Logf("Send with bracketed paste %v: the text whole, its line break as CR, then one Enter: %s", bracketed, got)
		default:
			t.Fatalf("Send with bracketed paste %v typed\n%s\nwant\n%s (or its line break as 0d)", bracketed, got, want("\n"))
		}
	}
}

// sendToShell sends into a pane whose shell alone runs, after the shell
// itself printed an idle report (a record a program that ended leaves
// behind): Send fails with ErrNotReady, certain, and the screen never shows
// the text, which a shell at its prompt would echo and run.
func (l *live) sendToShell() {
	t, ctx := l.t, l.ctx()
	l.waitFor("an idle shell in "+l.root.ID, func() bool {
		p, err := l.b.Process(ctx, l.root.ID)
		return err == nil && terminal.IdleShell(p)
	})
	l.must("Run", l.b.Run(ctx, l.root.ID, osc("state=idle:app=fakeagent")+`; echo reported-$((40+2))-idle`))
	l.shows(l.root.ID, "reported-42-idle")
	l.waitFor("an idle shell in "+l.root.ID, func() bool {
		p, err := l.b.Process(ctx, l.root.ID)
		return err == nil && terminal.IdleShell(p)
	})
	if p, err := l.b.Get(ctx, l.root.ID); err != nil || p.Status != terminal.StatusIdle {
		t.Fatalf("the pane before Send = %+v, %v; want the idle record the shell printed", p, err)
	}
	err := l.b.Send(ctx, l.root.ID, "echo should-not-run\necho second-line")
	if !errors.Is(err, terminal.ErrNotReady) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to a pane whose shell alone runs = %v, want ErrNotReady, certain", err)
	}
	time.Sleep(time.Second) // a paste and its Enter would show within it
	if s := l.read(l.root.ID, terminal.ReadSpec{Source: terminal.RecentUnwrapped}); strings.Contains(s.Text, "should-not-run") {
		t.Fatalf("the shell's screen after a refused Send shows its text: %q", s.Text)
	}
	t.Logf("Send to a pane whose shell alone runs, an idle record on it: %v; its screen never shows the text", err)
}

// osc is a printf of an OSC 7501 report of fields.
func osc(fields string) string { return `printf '\033]7501;` + fields + `\033\\'` }

// sendBlocked sends into a program that reports itself blocked: Send fails
// with ErrBlocked, certain, and the program reads nothing. Then into one that
// reports itself blocked once it read the paste's first byte (a dialog the
// paste opened): Send fails with ErrBlocked and ErrUncertain, the paste
// typed and its Enter held back.
func (l *live) sendBlocked() {
	t, ctx := l.t, l.ctx()
	dir := t.TempDir()
	before := filepath.Join(dir, "before.hex")
	l.must("Run", l.b.Run(ctx, l.rgt.ID, osc("state=blocked:app=fakeagent:kind=permission")+
		`; stty raw -echo min 0 time 20; od -An -tx1 -v > '`+before+`'; stty sane; echo held-$((40+2))-read`))
	l.runs(l.rgt.ID, "od")
	if p, err := l.b.Get(ctx, l.rgt.ID); err != nil || p.Status != terminal.StatusBlocked {
		t.Fatalf("the pane before Send = %+v, %v; want blocked", p, err)
	}
	err := l.b.Send(ctx, l.rgt.ID, "yes, approve it")
	if !errors.Is(err, terminal.ErrBlocked) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to a blocked program = %v, want ErrBlocked, certain", err)
	}
	l.shows(l.rgt.ID, "held-42-read")
	if raw, err := os.ReadFile(before); err != nil || strings.TrimSpace(string(raw)) != "" {
		t.Fatalf("a blocked program read %q (%v), want nothing", raw, err)
	}
	t.Logf("Send to a blocked program: %v; it read nothing", err)

	first, after := filepath.Join(dir, "first.bin"), filepath.Join(dir, "after.hex")
	l.must("Run", l.b.Run(ctx, l.rgt.ID, osc("state=working:app=fakeagent")+`; stty raw -echo; dd bs=1 count=1 of='`+first+
		`' 2>/dev/null; `+osc("state=blocked:app=fakeagent:kind=permission")+`; stty min 0 time 20; od -An -tx1 -v > '`+after+
		`'; stty sane; echo kept-$((40+2))-read`))
	l.runs(l.rgt.ID, "dd")
	err = l.b.Send(ctx, l.rgt.ID, "yes, approve it")
	if !errors.Is(err, terminal.ErrBlocked) || !errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to a program the paste blocked = %v, want ErrBlocked and ErrUncertain", err)
	}
	l.shows(l.rgt.ID, "kept-42-read")
	head, _ := os.ReadFile(first)
	raw, _ := os.ReadFile(after)
	if got := strings.Join(strings.Fields(string(raw)), ""); string(head) != "y" || got != hex.EncodeToString([]byte("es, approve it")) {
		t.Fatalf("a program the paste blocked read %q, then %s; want y, then the rest of the paste and no Enter", head, got)
	}
	t.Logf("Send to a program the paste blocked: %v; it read the paste and no Enter", err)
	l.must("Run", l.b.Run(ctx, l.rgt.ID, osc("state=idle:app=fakeagent")))
}

// ended ends a pane's shell: Rex closes its block, so the pane is gone to
// Get and Read and List leaves it out. Rex keeps a block whose process exited
// in its first moments (probed: within about 0.25s of its start, exit 0 too),
// with no process in it; endedAtOnce shows what the adapter makes of one.
func (l *live) ended() {
	t, ctx := l.t, l.ctx()
	p, err := l.b.Split(ctx, l.root.ID, terminal.PaneSpec{})
	l.must("Split", err)
	split := time.Now()
	l.waitFor("the new pane's shell", func() bool {
		pr, err := l.b.Process(ctx, p.ID)
		return err == nil && terminal.IdleShell(pr)
	})
	time.Sleep(time.Until(split.Add(time.Second)))
	l.must("Run", l.b.Run(ctx, p.ID, "exit"))
	l.waitFor("the ended pane to be gone", func() bool {
		_, err := l.b.Get(ctx, p.ID)
		return errors.Is(err, terminal.ErrGone)
	})
	v, err := l.b.List(ctx)
	l.must("List", err)
	_, errRead := l.b.Read(ctx, p.ID, terminal.ReadSpec{Source: terminal.Visible})
	if slices.ContainsFunc(v.Panes, func(q terminal.Pane) bool { return q.ID == p.ID }) || !errors.Is(errRead, terminal.ErrGone) {
		t.Fatalf("a pane whose shell exited: List %+v, Read %v", v.Panes, errRead)
	}
	t.Logf("a pane whose shell exited 1s after its start: List leaves it out, Read is %v", errRead)
	l.endedAtOnce()
}

// endedAtOnce ends a new pane's shell as soon as it runs. Rex keeps such a
// block (when the shell started fast enough), with no process in it: the
// pane is gone to List, Get, Process and Send (certain), and Run answers as
// Rex does. The test closes the pane after; the adapter never does.
func (l *live) endedAtOnce() {
	t, ctx := l.t, l.ctx()
	p, err := l.b.Split(ctx, l.root.ID, terminal.PaneSpec{})
	l.must("Split", err)
	l.must("Run", l.b.Run(ctx, p.ID, "exit"))
	time.Sleep(time.Second)
	if !l.kept(p.ID) {
		t.Logf("a pane whose shell exited at once: Rex closed it this time")
		return
	}
	v, err := l.b.List(ctx)
	l.must("List", err)
	_, errGet := l.b.Get(ctx, p.ID)
	_, errProcess := l.b.Process(ctx, p.ID)
	errSend := l.b.Send(ctx, p.ID, "hello")
	if slices.ContainsFunc(v.Panes, func(q terminal.Pane) bool { return q.ID == p.ID }) {
		t.Fatalf("List of a pane whose shell exited at once: %+v, want it left out", v.Panes)
	}
	for m, err := range map[string]error{"Get": errGet, "Process": errProcess, "Send": errSend} {
		if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
			t.Fatalf("%s of a pane whose shell exited at once = %v, want ErrGone, certain", m, err)
		}
	}
	t.Logf("a pane whose shell exited at once: Rex kept it; List leaves it out; Get %v; Process and Send ErrGone, certain; Run %v (Rex's answer)",
		errGet, l.b.Run(ctx, p.ID, "echo hello"))
	l.must("ClosePane", l.b.ClosePane(ctx, p.ID))
}

// kept reports whether Rex still has block id, asked of Rex itself (the
// adapter calls a block with no process gone).
func (l *live) kept(id string) bool {
	l.t.Helper()
	cmd := exec.Command(l.srv.bin, "-S", l.srv.socket(), "capture", "-s", l.b.Endpoint().Name, "-b", id)
	cmd.Env = l.srv.env()
	return cmd.Run() == nil
}

func (l *live) status() {
	t, ctx := l.t, l.ctx()
	var last time.Time
	for _, c := range []struct {
		fields string
		status terminal.Status
		kind   string
	}{
		{"state=working:app=fakeagent", terminal.StatusWorking, ""},
		{"state=blocked:app=fakeagent:kind=permission", terminal.StatusBlocked, "permission"},
		{"state=blocked:app=fakeagent", terminal.StatusBlocked, ""},
		{"state=done:app=fakeagent", terminal.StatusDone, ""},
	} {
		l.must("Run", l.b.Run(ctx, l.rgt.ID, osc(c.fields)))
		var p terminal.Pane
		l.waitFor("status "+string(c.status), func() bool {
			var err error
			p, err = l.b.Get(ctx, l.rgt.ID)
			return err == nil && p.Status == c.status && p.Kind == c.kind
		})
		v, err := l.b.List(ctx)
		l.must("List", err)
		i := slices.IndexFunc(v.Panes, func(q terminal.Pane) bool { return q.ID == l.rgt.ID })
		if i < 0 || v.Panes[i].Status != c.status || v.Panes[i].Kind != c.kind || v.Panes[i].Program != "fakeagent" ||
			!v.Panes[i].StatusAt.Equal(p.StatusAt) {
			t.Fatalf("List's pane after OSC 7501 %s = %+v", c.fields, v.Panes[i])
		}
		if !p.StatusAt.After(last) || time.Since(p.StatusAt).Abs() > time.Minute || p.Turn != 0 {
			t.Fatalf("after OSC 7501 %s: StatusAt %v (the one before %v), Turn %d; want a later time of now, Turn 0", c.fields, p.StatusAt, last, p.Turn)
		}
		last = p.StatusAt
		t.Logf("OSC 7501 %s: Get and List read program %q, status %q, kind %q at %s", c.fields, p.Program, p.Status, p.Kind,
			p.StatusAt.Format(time.RFC3339Nano))
	}
}

func (l *live) refusals() {
	t, ctx := l.t, l.ctx()
	errs := map[string]error{
		"Run":   l.b.Run(ctx, l.root.ID, "echo a\necho b"),
		"Keys":  l.b.Keys(ctx, l.root.ID, "Enter"),
		"Split": func() error { _, err := l.b.Split(ctx, l.root.ID, terminal.PaneSpec{Place: "diagonal"}); return err }(),
	}
	for m, err := range errs {
		if !errors.Is(err, terminal.ErrInvalidInput) {
			t.Fatalf("%s of a bad input = %v, want ErrInvalidInput", m, err)
		}
	}
	// Rex would type into the root by its label ("shell") or the end of its
	// id: the adapter takes a full id alone.
	byLabel, bySuffix := l.b.Run(ctx, "shell", "echo typed-by-$((40+2))"), l.b.Keys(ctx, l.root.ID[len(l.root.ID)-8:], "y")
	if !errors.Is(byLabel, terminal.ErrGone) || !errors.Is(bySuffix, terminal.ErrGone) {
		t.Fatalf("Run by a label = %v, Keys by an id's end = %v; want ErrGone", byLabel, bySuffix)
	}
	if strings.Contains(l.read(l.root.ID, terminal.ReadSpec{}).Text, "typed-by-") {
		t.Fatal("a name that is no full id typed into the root")
	}
	t.Logf("Run by a label: %v", byLabel)
}

func (l *live) closed() {
	t, ctx := l.t, l.ctx()
	l.must("ClosePane", l.b.ClosePane(ctx, l.below.ID))
	_, errGet := l.b.Get(ctx, l.below.ID)
	_, errRead := l.b.Read(ctx, l.below.ID, terminal.ReadSpec{Source: terminal.Visible})
	_, errProcess := l.b.Process(ctx, l.below.ID)
	_, errSplit := l.b.Split(ctx, l.below.ID, terminal.PaneSpec{})
	errs := map[string]error{"Get": errGet, "Read": errRead, "Process": errProcess, "Split": errSplit,
		"Label": l.b.Label(ctx, l.below.ID, "x"), "ClosePane": l.b.ClosePane(ctx, l.below.ID),
		"Run": l.b.Run(ctx, l.below.ID, "echo hello"), "Keys": l.b.Keys(ctx, l.below.ID, terminal.KeyEnter, "y"),
		"Focus": l.b.Focus(ctx, l.below.ID)}
	for _, m := range slices.Sorted(func(yield func(string) bool) {
		for m := range errs {
			if !yield(m) {
				return
			}
		}
	}) {
		err := errs[m]
		if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
			t.Fatalf("%s on a closed pane = %v, want ErrGone and certain", m, err)
		}
		t.Logf("%s on a closed pane: %v", m, err)
	}
	l.must("CloseGroup", l.b.CloseGroup(ctx, l.g2.ID))
	err := l.b.CloseGroup(ctx, l.g2.ID)
	if !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("CloseGroup of a closed group = %v", err)
	}
	t.Logf("CloseGroup of a closed group: %v", err)
}

func (l *live) restart() {
	t, ctx := l.t, l.ctx()
	l.must("Label", l.b.Label(ctx, l.root.ID, "shell"))
	l.must("Label", l.b.Label(ctx, l.rgt.ID, "judge"))
	l.srv.stop(t)
	errs := map[string]error{"List": func() error { _, err := l.b.List(ctx); return err }(),
		"Run": l.b.Run(ctx, l.root.ID, "echo hello"), "Keys": l.b.Keys(ctx, l.root.ID, "y"),
		"Read": func() error { _, err := l.b.Read(ctx, l.root.ID, terminal.ReadSpec{}); return err }()}
	for m, err := range errs {
		if !errors.Is(err, terminal.ErrNoServer) || !errors.Is(err, terminal.ErrUnavailable) || errors.Is(err, terminal.ErrUncertain) {
			t.Fatalf("%s with the server stopped = %v", m, err)
		}
	}
	t.Logf("with the server stopped: %v", errs["Run"])
	l.must("starting the server again", l.srv.start())
	v, err := l.b.List(ctx)
	l.must("List after the restart", err)
	labels := map[string]string{}
	for _, p := range v.Panes {
		labels[p.ID] = p.Group + " " + p.Label
	}
	if len(v.Groups) != 1 || v.Groups[0].ID != l.g1.ID || v.Groups[0].Label != "magnum-live-g1" ||
		labels[l.root.ID] != l.g1.ID+" shell" || labels[l.rgt.ID] != l.g1.ID+" judge" {
		t.Fatalf("after a restart: %+v", v)
	}
	t.Logf("after a restart: group %s %q, panes %v", v.Groups[0].ID, v.Groups[0].Label, labels)
	l.waitFor("a shell after the restart", func() bool {
		p, err := l.b.Process(ctx, l.root.ID)
		return err == nil && terminal.IdleShell(p)
	})
}
