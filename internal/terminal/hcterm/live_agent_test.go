package hcterm_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// fakeAgent is a program in raw mode that reports its status (OSC 7501) as
// Claude Code and Codex do: bracketed paste on, idle at its start; a text it
// is sent starts a turn (working) that ends done after 3 s ("work <s>":
// after s seconds; "fail": in error after 1 s), and esc during a turn ends it at once (idle). It prints
// "got: <text>" for each text, "interrupted" at esc, and exits at "quit".
const fakeAgent = `import os, select, sys, termios, tty

def st(state):
    sys.stdout.write("\x1b]7501;state=" + state + ":app=fakeagent\x1b\\")
    sys.stdout.flush()

def say(s):
    sys.stdout.write(s + "\r\n")
    sys.stdout.flush()

def readbyte(timeout):
    r, _, _ = select.select([fd], [], [], timeout)
    return os.read(fd, 1) if r else None

def work(seconds, end_state="done"):
    import time
    st("working")
    end = time.time() + seconds
    while time.time() < end:
        if readbyte(0.1) == b"\x1b" and readbyte(0.05) is None:
            say("interrupted")
            st("idle")
            return
    say("turn ended")
    st(end_state)

fd = sys.stdin.fileno()
old = termios.tcgetattr(fd)
tty.setraw(fd)
sys.stdout.write("\x1b[?2004h")
st("idle")
say("fake> ready")
text, pasting = b"", False
try:
    while True:
        b = readbyte(None)
        if b == b"\x1b":
            seq = b
            while True:
                c = readbyte(0.05)
                if c is None:
                    break
                seq += c
                if c.isalpha() or c == b"~":
                    break
            pasting = {b"\x1b[200~": True, b"\x1b[201~": False}.get(seq, pasting)
            continue
        if b in (b"\r", b"\n") and not pasting:
            t, text = text.decode(errors="replace"), b""
            say("got: " + t.replace("\n", "|"))
            if t == "quit":
                break
            if t == "fail":
                work(1.0, "error")
                continue
            work(float(t[5:]) if t.startswith("work ") else 3.0)
            continue
        text += b
finally:
    sys.stdout.write("\x1b[?2004l")
    termios.tcsetattr(fd, termios.TCSADRAIN, old)
`

// sendToAnAgent holds Send to what herdr-core shows of an agent, a fake one
// (fakeAgent, under python3):
//   - A Send to the agent at work is refused (ErrNotReady), and after esc the
//     agent is idle and takes the next Send: Tell's stop then tell.
//   - A Send to the agent that reports done (a turn it ended) types the text:
//     hc's if takes no done, so Send asks for none after a second read. The
//     same for one that reports error (a turn that ended on one).
//   - Once the agent quits, a Send in the half second before the core samples
//     the shell back (it still names the agent, with its status) is refused
//     by the look at the agent's process, ErrNotReady with nothing typed: the
//     shell's screen never shows the text.
func sendToAnAgent(t *testing.T, c *liveCore, b *hcterm.Backend, anchor string) {
	t.Helper()
	ctx := t.Context()
	script := filepath.Join(c.work, "fakeagent.py")
	if err := os.WriteFile(script, []byte(fakeAgent), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := b.Split(ctx, anchor, terminal.PaneSpec{Cwd: c.dir(), Env: c.shellEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, b, p.ID)
	if err := b.Run(ctx, p.ID, "python3 "+script); err != nil {
		t.Fatal(err)
	}
	waitText(t, b, p.ID, terminal.ReadSpec{Source: terminal.Visible}, "fake> ready")
	waitPane(t, b, p.ID, func(q terminal.Pane) bool {
		return q.Status == terminal.StatusIdle && q.Foreground.Known && !q.Foreground.Shell
	})

	if err := b.Send(ctx, p.ID, "work 30"); err != nil {
		t.Fatal(err)
	}
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusWorking })
	if err := b.Send(ctx, p.ID, "at work"); !errors.Is(err, terminal.ErrNotReady) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send to an agent at work = %v, want ErrNotReady with nothing typed", err)
	}
	start := time.Now()
	if err := b.Keys(ctx, p.ID, terminal.KeyEsc); err != nil {
		t.Fatal(err)
	}
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusIdle })
	t.Logf("esc to the agent at work: idle %s later", time.Since(start).Round(time.Millisecond))
	if err := b.Send(ctx, p.ID, "work 1"); err != nil {
		t.Fatalf("Send to the agent at rest after esc = %v", err)
	}
	waitText(t, b, p.ID, terminal.ReadSpec{Lines: 20}, "got: work 1")
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusDone })

	start = time.Now()
	if err := b.Send(ctx, p.ID, "work 1"); err != nil {
		t.Fatalf("Send to an agent that reports done = %v, want the text typed", err)
	}
	if s := waitText(t, b, p.ID, terminal.ReadSpec{Lines: 20}, "turn ended"); strings.Count(s.Text, "got: work 1") != 2 {
		t.Fatalf("after a Send to the agent that reported done, its screen %q shows the text %d times, want 2",
			s.Text, strings.Count(s.Text, "got: work 1"))
	}
	t.Logf("Send to an agent that reports done took %s", time.Since(start).Round(time.Millisecond))
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusDone })

	if err := b.Send(ctx, p.ID, "fail"); err != nil {
		t.Fatal(err)
	}
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusError })
	if err := b.Send(ctx, p.ID, "go on"); err != nil {
		t.Fatalf("Send to an agent that reports error = %v, want the text typed", err)
	}
	waitText(t, b, p.ID, terminal.ReadSpec{Lines: 20}, "got: go on")
	waitPane(t, b, p.ID, func(q terminal.Pane) bool { return q.Status == terminal.StatusDone })

	pid := process(t, b, p.ID).ForegroundGroup
	quit := make(chan error, 1)
	go func() { quit <- b.Send(ctx, p.ID, "quit") }() // hc answers about 5 s later: the agent never works
	eventually(t, "the agent's process ends", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
	err = b.Send(ctx, p.ID, "echo should-not-run")
	t.Logf("Send right after the agent (pid %d) ended = %v", pid, err)
	if !errors.Is(err, terminal.ErrNotReady) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Send right after the agent ended = %v, want ErrNotReady with nothing typed", err)
	}
	if !strings.Contains(err.Error(), "names ") {
		t.Logf("the core had already sampled the shell back: the look was not needed this time")
	}
	if err := <-quit; err != nil {
		t.Logf("the Send of quit = %v", err)
	}
	waitIdle(t, b, p.ID)
	time.Sleep(time.Second) // a paste and its Enter would show within it
	if s := read(t, b, p.ID, terminal.ReadSpec{Source: terminal.Visible}); strings.Contains(s.Text, "should-not-run") {
		t.Fatalf("the shell's screen after a refused Send shows its text: %q", s.Text)
	}
	if err := b.ClosePane(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
}
