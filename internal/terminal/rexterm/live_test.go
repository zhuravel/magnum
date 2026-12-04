package rexterm_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
	cmd            *exec.Cmd
}

func (s *liveServer) socket() string { return filepath.Join(s.link, "server.sock") }

// env is the server's environment: nothing of the test's but what a shell
// needs, and no REX_* but its own.
func (s *liveServer) env() []string {
	return []string{"HOME=" + filepath.Join(s.dir, "home"), "USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("USER"),
		"SHELL=/bin/zsh", "ZDOTDIR=" + filepath.Join(s.dir, "zdot"), "TMPDIR=" + filepath.Join(s.dir, "tmp"),
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8", "TERM=xterm-256color", "REX_AUTOSTART=0",
		"REX_RUNTIME_DIR=" + s.link}
}

func (s *liveServer) start(t *testing.T) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(s.dir, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	s.cmd = exec.Command(s.bin, "server", "run", "--listen", "unix://"+s.socket(), "--state-dir", filepath.Join(s.dir, "state"),
		"--config", filepath.Join(s.dir, "init.lua"))
	s.cmd.Env, s.cmd.Stdout, s.cmd.Stderr = s.env(), log, log
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(s.socket()); err == nil && s.ctl("ls", "--json") == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Rex server did not start; its log is %s", filepath.Join(s.dir, "server.log"))
		}
		time.Sleep(100 * time.Millisecond)
	}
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
	s := &liveServer{bin: bin, dir: t.TempDir(), link: fmt.Sprintf("/tmp/magnum-live-rex-%d", os.Getpid())}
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
	s.start(t)
	t.Cleanup(func() { s.stop(t) })
	return s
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
	l.reads()
	l.process()
	l.keys()
	l.status()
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

func (l *live) process() {
	t, ctx := l.t, l.ctx()
	p, err := l.b.Process(ctx, l.root.ID)
	l.must("Process", err)
	if !terminal.IdleShell(p) {
		t.Fatalf("the root at its prompt: %+v", p)
	}
	t.Logf("Process idle: %+v", p)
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
	l.must("Keys", l.b.Keys(ctx, l.root.ID, terminal.KeyCtrlC))
	l.waitFor("an idle shell after ctrl+c", func() bool {
		p, err = l.b.Process(ctx, l.root.ID)
		return err == nil && terminal.IdleShell(p)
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

func (l *live) status() {
	t, ctx := l.t, l.ctx()
	osc := func(fields string) string { return `printf '\033]7501;` + fields + `\033\\'` }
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
		if i < 0 || v.Panes[i].Status != c.status || v.Panes[i].Kind != c.kind || v.Panes[i].Program != "fakeagent" {
			t.Fatalf("List's pane after OSC 7501 %s = %+v", c.fields, v.Panes[i])
		}
		t.Logf("OSC 7501 %s: Get and List read program %q, status %q, kind %q", c.fields, p.Program, p.Status, p.Kind)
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
		"Run": l.b.Run(ctx, l.below.ID, "echo hello"), "Keys": l.b.Keys(ctx, l.below.ID, terminal.KeyEnter, "y")}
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
	l.srv.start(t)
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
