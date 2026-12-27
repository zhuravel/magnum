package buttonserve

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

func (r *rig) dial() net.Conn {
	r.t.Helper()
	c, err := new(net.Dialer).DialContext(r.t.Context(), "unix", r.socket)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	return c
}

func TestAnotherUserIsClosedUnreadAndGetsNothing(t *testing.T) {
	r := newRig(t)
	r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	r.set(func() { r.peer = ErrPeer })
	if b, _ := io.ReadAll(r.dial()); len(b) != 0 {
		t.Errorf("a wrong peer got %q", b)
	}
	r.set(func() { r.peer = nil })
	r.list()
}

func TestAnotherVersionGetsNoWork(t *testing.T) {
	r := newRig(t)
	r.serve()
	c := r.dial()
	if _, err := io.WriteString(c, `{"v":2,"program":"magnum-slack","commit":""}`+"\n"+`{"type":"list"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(c)
	if s := string(b); strings.Count(s, "\n") != 1 || !strings.Contains(s, `"v":1,"program":"magnum buttons serve","commit":"abc"`) {
		t.Errorf("another version got %q, want the hello alone", s)
	}
}

// magnum-slack asks for the list while a click waits for its word, each on a connection of its own.
func TestAListDoesNotCutAClickAndHangingClientsKeepNobodyOut(t *testing.T) {
	r := newRig(t)
	id := r.asks("PR-1", ordinary("When?", "Now"))
	r.serve()
	w := r.post(r.waits(id))
	r.set(func() { r.held = true })
	out := make(chan buttonwire.Result, 1)
	go func() {
		take := takeOf(offerOf(t, w, "Now"), "e1", "")
		rep, err := r.tryAsk(buttonwire.Request{Type: buttonwire.RequestTake, Take: &take})
		if err != nil {
			t.Errorf("the click: %v", err)
			out <- buttonwire.Result{}
			return
		}
		out <- *rep.Result
	}()
	for len(r.requests()) == 0 {
		time.Sleep(time.Millisecond)
	}
	r.list()
	r.tick()
	r.wants("the click", <-out, buttonwire.StateDone)
	hung := r.dial()
	_ = hung.SetDeadline(time.Now().Add(5 * time.Second)) // before the server's own patience with it ends
	for range maxConns + 2 {
		r.dial()
	}
	r.list()
	if _, err := io.ReadAll(hung); err != nil && strings.Contains(err.Error(), "timeout") {
		t.Errorf("the oldest hanging connection stays open: %v", err)
	}
}

func TestTheSocketIsForItsGroupAndReplacesOnlyASocket(t *testing.T) {
	r := newRig(t)
	r.serve()
	if fi, err := os.Stat(r.socket); err != nil || fi.Mode().Perm() != 0o660 {
		t.Errorf("the socket is %v, %v; want 0660", fi, err)
	}
	r.stop()
	if _, err := os.Lstat(r.socket); !os.IsNotExist(err) {
		t.Errorf("the socket after the end: %v, want it gone", err)
	}
	dead, err := net.ListenUnix("unix", &net.UnixAddr{Name: r.socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	dead.SetUnlinkOnClose(false)
	_ = dead.Close()
	r.serve()
	r.list()
	r.stop()
	if err := os.WriteFile(r.socket, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(t.Context(), r.socket); err == nil || !strings.Contains(err.Error(), "is no socket") {
		t.Errorf("a file at the path: %v", err)
	}
	if b, _ := os.ReadFile(r.socket); string(b) != "mine" {
		t.Error("the file was replaced")
	}
}
