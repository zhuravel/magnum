package herdrshim_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// shape is what herdr's predicates, the ones magnum's callers ask, say of
// an error.
type shape struct {
	NoServer, Unavailable, Timeout, ClientTimeout, Canceled bool
	Code                                                    string // the *herdr.Error's code, "" for none
}

func shapeOf(err error) shape {
	s := shape{NoServer: herdr.NoServer(err), Unavailable: errors.Is(err, herdr.ErrUnavailable), Timeout: herdr.IsTimeout(err),
		ClientTimeout: errors.Is(err, herdr.ErrTimeout), Canceled: errors.Is(err, context.Canceled)}
	if he, ok := errors.AsType[*herdr.Error](err); ok {
		s.Code = he.Code
	}
	return s
}

// herdrSays are errors herdr's own client gives, of each meaning a
// terminal error class has: the reach and context ones from the real
// client (a socket no server holds, a path no socket can have, a deadline
// and a cancel before the dial), the answers as its server's codes. The
// sockets are relative to an empty directory of the test's: a temporary
// directory's full path is too long for a socket on macOS (104 bytes).
func herdrSays(t *testing.T) map[string]error {
	t.Helper()
	t.Chdir(t.TempDir())
	missing := &herdr.Client{Socket: "h.sock", Timeout: time.Second}
	tooLong := &herdr.Client{Socket: strings.Repeat("s", 120) + ".sock", Timeout: time.Second}
	_, noServer := missing.PaneGet(t.Context(), "w1:p1")
	_, mayBeUp := tooLong.PaneGet(t.Context(), "w1:p1")
	expired, stop := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer stop()
	_, deadline := missing.PaneGet(expired, "w1:p1")
	cut, cancel := context.WithCancel(t.Context())
	cancel()
	_, canceled := missing.PaneGet(cut, "w1:p1")
	code := func(c string) error { return &herdr.Error{Method: "pane.get", Code: c, Message: "x"} }
	return map[string]error{
		"no server": noServer, "unavailable": mayBeUp, "timeout": deadline, "canceled": canceled,
		"uncertain": code(herdr.CodeTimeout), "blocked": code(herdr.CodeAgentBlocked),
		"pane gone": code(herdr.CodePaneNotFound), "workspace gone": code(herdr.CodeWorkspaceNotFound),
		"unsupported": code(herdr.CodeUnknownMethod), "invalid key": code(herdr.CodeInvalidKey),
		"invalid request": code(herdr.CodeInvalidRequest), "other": errors.New("herdr pane.get: connection closed without a response"),
	}
}

// shimCall is one pane method of the shim, the backend method it calls
// (first), and the not-found and invalid-input meanings of its errors.
type shimCall struct {
	name, backend, gone, invalid string
	do                           func(r *rig, pane, group string) error
}

// isWait reports whether c is one of the shim's two waits, which read their
// pane again after a read that failed.
func (c shimCall) isWait() bool { return c.name == "PaneWaitOutput" || c.name == "WaitIdleShell" }

func shimCalls() []shimCall {
	return []shimCall{
		{"Snapshot", "List", "", "invalid request", func(r *rig, _, _ string) error { _, err := r.shim.Snapshot(r.ctx); return err }},
		{"WorkspaceCreate", "Open", "", "invalid request", func(r *rig, _, _ string) error {
			_, err := r.shim.WorkspaceCreate(r.ctx, herdr.WorkspaceCreateOptions{Label: "x", Cwd: "/w"})
			return err
		}},
		{"WorkspaceClose", "CloseGroup", "workspace gone", "invalid request", func(r *rig, _, g string) error { return r.shim.WorkspaceClose(r.ctx, g) }},
		{"PaneSplit", "Split", "pane gone", "invalid request", func(r *rig, p, _ string) error {
			_, err := r.shim.PaneSplit(r.ctx, p, herdr.SplitOptions{Direction: herdr.SplitDown})
			return err
		}},
		{"PaneRename", "Label", "pane gone", "invalid request", func(r *rig, p, _ string) error { return r.shim.PaneRename(r.ctx, p, "PR #1 judge") }},
		{"PaneRun", "Run", "pane gone", "invalid request", func(r *rig, p, _ string) error { return r.shim.PaneRun(r.ctx, p, "echo hi") }},
		{"PaneRead", "Read", "pane gone", "invalid request", func(r *rig, p, _ string) error {
			_, err := r.shim.PaneRead(r.ctx, p, herdr.ReadOptions{})
			return err
		}},
		{"PaneWaitOutput", "Read", "pane gone", "invalid request", func(r *rig, p, _ string) error {
			_, err := r.shim.PaneWaitOutput(r.ctx, p, herdr.WaitOutputOptions{Match: "never", Timeout: time.Minute})
			return err
		}},
		{"PaneGet", "Get", "pane gone", "invalid request", func(r *rig, p, _ string) error { _, err := r.shim.PaneGet(r.ctx, p); return err }},
		{"PaneSendKeys", "Keys", "pane gone", "invalid key", func(r *rig, p, _ string) error { return r.shim.PaneSendKeys(r.ctx, p, "ctrl+u") }},
		{"PaneClose", "ClosePane", "pane gone", "invalid request", func(r *rig, p, _ string) error { return r.shim.PaneClose(r.ctx, p) }},
		{"PaneProcessInfo", "Process", "pane gone", "invalid request", func(r *rig, p, _ string) error {
			_, err := r.shim.PaneProcessInfo(r.ctx, p)
			return err
		}},
		{"WaitIdleShell", "Process", "pane gone", "invalid request", func(r *rig, p, _ string) error {
			_, err := r.shim.WaitIdleShell(r.ctx, p, time.Minute)
			return err
		}},
	}
}

// Every terminal error class comes back from every pane method in the shape
// herdr's client gives an error of that meaning: herdr.NoServer,
// herdr.IsTimeout, errors.Is of herdr.ErrUnavailable and herdr.ErrTimeout,
// a cancel, and herdr.IsCode answer for it exactly as for herdr's own, and
// the backend's words stay in the message. ErrGone is the not-found of what
// was asked (a workspace for WorkspaceClose, a pane otherwise), invalid
// input herdr's refusal of the request (invalid_key for keys), and input
// that may have arrived a timeout, never a reach error: the client's timeout
// where the backend's own or the caller's deadline ran out (herdr's client
// gives that, and herdr.ErrTimeout is what a caller asks to hold), a cancel
// where the caller cancelled (herdr's client keeps it), and herdr's own
// timeout code otherwise (an answer lost). The two waits are the exception
// for the timeouts: a wait all of whose reads fail as one ends as an
// unreachable pane server (herdr.ErrUnavailable), never as a timeout, which
// its callers read as a busy pane.
func TestTerminalErrorsComeBackInHerdrsShape(t *testing.T) {
	says := herdrSays(t)
	for name, want := range map[string]shape{
		"no server": {NoServer: true, Unavailable: true}, "unavailable": {Unavailable: true},
		"timeout": {Timeout: true, ClientTimeout: true}, "canceled": {Canceled: true}, "uncertain": {Timeout: true, Code: herdr.CodeTimeout},
	} {
		if got := shapeOf(says[name]); got != want {
			t.Fatalf("herdr's own %s error %v has the shape %+v, want %+v: the reference is wrong", name, says[name], got, want)
		}
	}
	classes := []struct {
		name  string
		err   error
		herdr func(c shimCall) string // the meaning herdr would have given
	}{
		{"no server", fmt.Errorf("rex: %w: %w: dial unix: no such file", terminal.ErrUnavailable, terminal.ErrNoServer), fixed("no server")},
		{"unavailable", fmt.Errorf("rex: %w: permission denied", terminal.ErrUnavailable), fixed("unavailable")},
		{"timeout", fmt.Errorf("rex: %w: no answer in 15s", terminal.ErrTimeout), fixed("timeout")},
		{"deadline", fmt.Errorf("rex: %w", context.DeadlineExceeded), fixed("timeout")},
		{"canceled", fmt.Errorf("rex: %w", context.Canceled), fixed("canceled")},
		{"uncertain after the backend's timeout", fmt.Errorf("rex: %w: %w: enter after the paste", terminal.ErrTimeout, terminal.ErrUncertain),
			fixed("timeout")},
		{"uncertain after a deadline", fmt.Errorf("rex: %w: %w: killed after the paste", terminal.ErrUncertain, context.DeadlineExceeded),
			fixed("timeout")},
		{"uncertain after a cancel", fmt.Errorf("rex: %w: %w: killed after the paste", terminal.ErrUncertain, context.Canceled), fixed("canceled")},
		{"uncertain after a lost answer", fmt.Errorf("rex: %w: the answer was lost: %w", terminal.ErrUncertain, io.EOF), fixed("uncertain")},
		{"blocked", fmt.Errorf("hc: %w: a permission dialog", terminal.ErrBlocked), fixed("blocked")},
		{"gone", fmt.Errorf("rex: %w: no block b9", terminal.ErrGone), func(c shimCall) string { return c.gone }},
		{"unsupported", fmt.Errorf("hc: %w: no such method", terminal.ErrUnsupported), fixed("unsupported")},
		{"invalid", fmt.Errorf("%w: key %q", terminal.ErrInvalidInput, "Enter"), func(c shimCall) string { return c.invalid }},
		{"other", errors.New("rex: decode the answer: unexpected end of JSON input"), fixed("other")},
	}
	for _, c := range shimCalls() {
		for _, cl := range classes {
			meaning := cl.herdr(c)
			if meaning == "" {
				continue // herdr has no not-found answer for a call that names nothing
			}
			if c.isWait() && (meaning == "timeout" || meaning == "uncertain") {
				meaning = "unavailable" // no read said what the pane ran
			}
			t.Run(c.name+"/"+cl.name, func(t *testing.T) {
				r := newRig(t)
				g, panes := r.open("talkable-1", 1)
				r.fake.Fail(c.backend, cl.err)
				err := c.do(r, panes[0], g)
				if got, want := shapeOf(err), shapeOf(says[meaning]); got != want {
					t.Fatalf("%s's error %v has the shape %+v; herdr's %s (%v) has %+v", c.name, err, got, meaning, says[meaning], want)
				}
				if words := strings.TrimPrefix(cl.err.Error(), "rex: "); !strings.Contains(err.Error(), words) {
					t.Errorf("%s's error %q lost the backend's words %q", c.name, err, words)
				}
			})
		}
	}
}

func fixed(meaning string) func(shimCall) string { return func(shimCall) string { return meaning } }

// A server that may be up is never no server, even when the backend's error
// carries the dial's ECONNREFUSED (herdr-core while a holder may still run):
// a guard that took it for no server would skip a live session's panes. A
// stopped backend is no server to every pane method. Input that may have
// arrived stays herdr's timeout even when the server is gone with it, so
// nothing is sent again.
func TestOnlyNoServerReadsAsNoServer(t *testing.T) {
	r := newRig(t)
	_, panes := r.open("talkable-1", 1)
	r.fake.Fail("Get", fmt.Errorf("hc: %w: dial: %w", terminal.ErrUnavailable, syscall.ECONNREFUSED))
	_, err := r.shim.PaneGet(r.ctx, panes[0])
	if herdr.NoServer(err) || !errors.Is(err, herdr.ErrUnavailable) {
		t.Fatalf("an unreachable server that may be up: %v, NoServer %v; want unavailable and not no server", err, herdr.NoServer(err))
	}
	r.fake.Fail("Run", fmt.Errorf("rex: %w: %w: %w", terminal.ErrUnavailable, terminal.ErrNoServer, terminal.ErrUncertain))
	if err := r.shim.PaneRun(r.ctx, panes[0], "echo hi"); herdr.NoServer(err) || !herdr.IsCode(err, herdr.CodeTimeout) {
		t.Fatalf("input that may have arrived before the server went: %v; want herdr's timeout, not no server", err)
	}

	r = newRig(t)
	g, panes := r.open("talkable-1", 1)
	r.fake.Stop()
	for _, c := range shimCalls() {
		if err := c.do(r, panes[0], g); !herdr.NoServer(err) {
			t.Errorf("%s on a stopped server: %v, want no server", c.name, err)
		}
	}
}

// What the contract refuses before any input comes back as herdr's refusal
// of the request, which no caller retries: a line with a line break
// (invalid_request), a key outside the vocabulary (invalid_key); nothing is
// typed.
func TestRefusedInputIsHerdrsRefusalOfTheRequest(t *testing.T) {
	r := newRig(t)
	_, panes := r.open("talkable-1", 1)
	if err := r.shim.PaneRun(r.ctx, panes[0], "echo a\necho b"); !herdr.IsCode(err, herdr.CodeInvalidRequest) || herdr.IsTimeout(err) {
		t.Fatalf("a line with a line break: %v, want invalid_request", err)
	}
	if err := r.shim.PaneSendKeys(r.ctx, panes[0], "y", "Enter"); !herdr.IsCode(err, herdr.CodeInvalidKey) {
		t.Fatalf("a key outside the vocabulary: %v, want invalid_key", err)
	}
	if typed := r.fake.Typed(panes[0]); len(typed) != 0 {
		t.Fatalf("typed %q, want nothing", typed)
	}
}
