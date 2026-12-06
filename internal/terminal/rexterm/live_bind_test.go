package rexterm_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// out runs `rex -S <socket> args...` in the server's environment and returns
// what it printed.
func (s *liveServer) out(args ...string) ([]byte, error) {
	cmd := exec.Command(s.bin, append([]string{"-S", s.socket()}, args...)...)
	cmd.Env = s.env()
	return cmd.Output()
}

// liveSession is a session as `rex ls --json` lists it.
type liveSession struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

// sessions are the server's sessions, as its own CLI lists them.
func (s *liveServer) sessions(t *testing.T) []liveSession {
	t.Helper()
	raw, err := s.out("ls", "--json")
	if err != nil {
		t.Fatalf("rex ls: %v", err)
	}
	var ls struct {
		Sessions []liveSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &ls); err != nil {
		t.Fatalf("rex ls: %v: %q", err, raw)
	}
	return ls.Sessions
}

// call runs one API call in session (none when ""), its Lua payload table
// payload, and returns its answer as JSON.
func (s *liveServer) call(t *testing.T, session, method, payload string) json.RawMessage {
	t.Helper()
	args := []string{"do", "--json", "-e", "return rex.call(\"" + method + "\", " + payload + ")"}
	if session != "" {
		args = append([]string{"do", "-s", session}, args[1:]...)
	}
	raw, err := s.out(args...)
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			t.Fatalf("rex %s: %v: %s", method, err, ee.Stderr)
		}
		t.Fatalf("rex %s: %v", method, err)
	}
	return raw
}

// windows are the windows session.view shows in the session of id.
func (s *liveServer) windows(t *testing.T, id string) int {
	t.Helper()
	var v struct {
		Windows json.RawMessage `json:"windows"`
	}
	raw := s.call(t, id, "session.view", "{session_id = rex.session_id}")
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("session.view: %v: %q", err, raw)
	}
	var ws []json.RawMessage
	if len(v.Windows) > 0 && string(v.Windows) != "{}" {
		if err := json.Unmarshal(v.Windows, &ws); err != nil {
			t.Fatalf("session.view's windows: %v: %q", err, v.Windows)
		}
	}
	return len(ws)
}

// TestLiveRexBind binds endpoints on a Rex server of the test's own: a bind
// with no session makes it (with no window) and a second finds it; Rex
// answers a repeated idempotency key with the earlier answer; two sessions
// of a label are refused; a bound backend reaches its session after a
// rename, beside a session that took its label; and Open in a bound session
// that was destroyed makes nothing. It runs only with MAGNUM_LIVE_REX=1 and
// the rex binary in MAGNUM_LIVE_REX_BIN, and touches no other server.
func TestLiveRexBind(t *testing.T) {
	if os.Getenv("MAGNUM_LIVE_REX") != "1" {
		t.Skip("set MAGNUM_LIVE_REX=1 and MAGNUM_LIVE_REX_BIN to the rex binary to run against a Rex server of the test's own")
	}
	bin := os.Getenv("MAGNUM_LIVE_REX_BIN")
	if bin == "" {
		t.Fatal("MAGNUM_LIVE_REX_BIN names no rex binary")
	}
	srv := startLiveServer(t, bin)
	ctx := t.Context()
	newOn := func(ep terminal.Endpoint) *rexterm.Backend {
		t.Helper()
		b, err := rexterm.New(bin, ep)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ep := terminal.Endpoint{Name: "magnum-live-bind", Socket: srv.socket()}

	// A bind on a fresh server makes the session, with no window; a second
	// finds it.
	bound, err := newOn(ep).Bind(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ls := srv.sessions(t)
	if len(ls) != 1 || ls[0].ID != bound.Scope || ls[0].Label != "magnum-live-bind" || bound.Name != ep.Name || bound.Socket != ep.Socket {
		t.Fatalf("Bind on a fresh server = %+v; sessions %+v", bound, ls)
	}
	if n := srv.windows(t, bound.Scope); n != 0 {
		t.Fatalf("the session Bind made has %d windows, want none", n)
	}
	t.Logf("Bind made %s with no window; session.list: %+v", bound.Scope, ls)
	if again, err := newOn(ep).Bind(ctx); err != nil || again != bound || len(srv.sessions(t)) != 1 {
		t.Fatalf("a second Bind = %+v, %v; want %+v found, nothing made", again, err, bound)
	}

	// Rex answers a session.create that repeats an earlier key with the
	// earlier answer, whatever its label, and makes nothing: what Bind's
	// retry of an uncertain create rests on.
	key := `{label = "magnum-live-keyed", idempotency_key = "magnum-bind-live-probe"}`
	first, second := srv.call(t, "", "session.create", key), srv.call(t, "", "session.create", strings.Replace(key, "keyed", "other", 1))
	if string(first) != string(second) || len(srv.sessions(t)) != 2 {
		t.Fatalf("two creates of one key = %s and %s, sessions %+v; want one session and the same answer", first, second, srv.sessions(t))
	}
	t.Logf("a repeated key's answer: %s", strings.Join(strings.Fields(string(second)), " "))

	// Two sessions of a label are refused, never guessed between.
	dup := terminal.Endpoint{Name: "magnum-live-dup", Socket: srv.socket()}
	if _, err := newOn(dup).Bind(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.ctl("do", "-e", `return rex.call("session.create", {label = "magnum-live-dup"})`); err != nil {
		t.Fatal(err)
	}
	n := len(srv.sessions(t))
	_, err = newOn(dup).Bind(ctx)
	if !errors.Is(err, terminal.ErrUnavailable) || errors.Is(err, terminal.ErrNoServer) || !strings.Contains(err.Error(), "rename all but one") ||
		len(srv.sessions(t)) != n {
		t.Fatalf("Bind with two sessions of the label = %v; want ErrUnavailable alone, nothing made", err)
	}
	t.Logf("two sessions of a label: %v", err)

	// A bound backend reaches its session by its id after a rename, beside a
	// session that took its label.
	b := newOn(bound)
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g1", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv.call(t, bound.Scope, "session.set_label", `{session_id = rex.session_id, label = "magnum-live-renamed"}`)
	decoy := srv.call(t, "", "session.create", `{label = "magnum-live-bind"}`)
	if again, err := b.Bind(ctx); err != nil || again != bound {
		t.Fatalf("Bind of the bound endpoint after a rename = %+v, %v; want %+v", again, err, bound)
	}
	v, err := b.List(ctx)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].ID != g.ID {
		t.Fatalf("List of the renamed session = %+v, %v; want %s alone", v, err, g.ID)
	}
	l := &live{t: t, b: b, srv: srv}
	l.waitFor("the root's prompt", func() bool { return l.read(root.ID, terminal.ReadSpec{}).Text != "" })
	l.must("Run", b.Run(ctx, root.ID, "echo bound-$((6*7))"))
	l.shows(root.ID, "bound-42")
	if _, _, err := b.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g2", Cwd: t.TempDir()}); err != nil || srv.windows(t, bound.Scope) != 2 {
		t.Fatalf("Open in the renamed session = %v, its windows %d; want 2", err, srv.windows(t, bound.Scope))
	}
	t.Logf("the renamed session's id reaches it; the session that took its label: %s", strings.Join(strings.Fields(string(decoy)), " "))

	// Open in a bound session that was destroyed makes nothing, and List
	// shows no groups.
	srv.call(t, bound.Scope, "session.destroy", "{session_id = rex.session_id}")
	n = len(srv.sessions(t))
	_, _, err = b.Open(ctx, terminal.GroupSpec{Label: "magnum-live-g3", Cwd: t.TempDir()})
	if !errors.Is(err, terminal.ErrGone) || !strings.Contains(err.Error(), "is gone") || len(srv.sessions(t)) != n {
		t.Fatalf("Open in a destroyed bound session = %v, sessions %+v; want ErrGone, nothing made", err, srv.sessions(t))
	}
	for _, s := range srv.sessions(t) {
		if s.Label == "magnum-live-bind" && srv.windows(t, s.ID) != 0 {
			t.Fatalf("Open in a destroyed bound session opened a window in %s, which took its label", s.ID)
		}
	}
	t.Logf("Open in a destroyed bound session: %v", err)
	if v, err := b.List(ctx); err != nil || len(v.Groups)+len(v.Panes) > 0 {
		t.Fatalf("List of a destroyed bound session = %+v, %v; want no groups", v, err)
	}
	if _, err := b.Bind(ctx); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Bind of a destroyed bound session = %v, want ErrGone", err)
	}
	if err := b.Run(ctx, root.ID, "echo never"); !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
		t.Fatalf("Run in a destroyed bound session = %v, want ErrGone and certain", err)
	}
}
