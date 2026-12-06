package hcterm_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// Bind binds the endpoint to the core that answers at its socket: Instance
// is the hello's core.id, whatever Instance the endpoint had, and the space,
// the socket and the backend stay as given. It is the hello alone, so it
// makes nothing and starts no core; a core whose state was wiped binds to its
// new id.
func TestBindGivesTheCoresID(t *testing.T) {
	f := newFakeCore(t)
	ctx := t.Context()
	for _, had := range []string{"", "5f0c2be1d8a9437e6b02c1f4a7d3e980"} {
		b, err := hcterm.New(terminal.Endpoint{Name: "reviews", Socket: f.path, Instance: had})
		if err != nil {
			t.Fatal(err)
		}
		f.clearRequests()
		ep, err := b.Bind(ctx)
		want := terminal.Endpoint{Backend: hcterm.BackendName, Name: "reviews", Socket: f.path, Instance: "a1d33657636bf2d43a9751c4270ab92a"}
		if err != nil || ep != want {
			t.Fatalf("Bind of an endpoint of instance %q = %+v, %v; want %+v", had, ep, err, want)
		}
		if hellos, reqs := f.helloes(), f.requests(); len(hellos) != 1 || len(reqs) > 0 {
			t.Fatalf("Bind sent %d hellos and the requests %v, want the hello alone", len(hellos), reqs)
		}
	}
	f.wipe()
	f.restart()
	if ep, err := f.backend("reviews").Bind(ctx); err != nil || ep.Instance != "5f0c2be1d8a9437e6b02c1f4a7d3e980" {
		t.Fatalf("Bind after the core's state was wiped = %+v, %v; want its new id", ep, err)
	}
}

// With no core at the socket Bind is no server, as every call is, and a
// core that names no id binds nothing: an endpoint bound to "" would match
// any core.
func TestBindWithNoCoreIsNoServer(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	f.stop()
	if _, err := b.Bind(t.Context()); !errors.Is(err, terminal.ErrNoServer) || !errors.Is(err, terminal.ErrUnavailable) {
		t.Fatalf("Bind with no core = %v, want ErrNoServer and ErrUnavailable", err)
	}
	f.restart()
	f.mu.Lock()
	f.id = ""
	f.mu.Unlock()
	if ep, err := b.Bind(t.Context()); !errors.Is(err, terminal.ErrUnsupported) {
		t.Fatalf("Bind of a core that names no id = %+v, %v; want ErrUnsupported", ep, err)
	}
}

// A bound backend's List that its own core answers with an error fails with
// that error: only another core's id makes the empty view of a new state.
func TestABoundBackendsListKeepsItsOwnCoresError(t *testing.T) {
	f := newFakeCore(t)
	ctx := t.Context()
	ep, err := f.backend("reviews").Bind(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := hcterm.New(ep)
	if err != nil {
		t.Fatal(err)
	}
	f.fail("terminal.list", fakeAnswer{line: `{"error":{"code":-32000,"data":{"kind":"unavailable"},"message":"unavailable"},"id":1,"jsonrpc":"2.0"}`})
	if v, err := bound.List(ctx); !errors.Is(err, terminal.ErrUnavailable) {
		t.Fatalf("List of the bound core that fails = %+v, %v; want the core's error, not an empty view of a new state", v, err)
	}
}

// A backend bound to a core (its endpoint's Instance) that reaches a core
// of another id at its socket (the session's state was wiped and a core
// started again: its addresses start from t1 again) makes nothing in that
// state and reads nothing of it, as a bound Rex backend whose session is
// gone: its List is an empty view whose Instance is the new core's (as
// Rex's List of a gone session is empty), so the bridge counts the new state
// and the daemon marks the sessions of the old one lost at once; every other
// call is ErrGone, named by both ids, never ErrUncertain; and only its
// hellos reached the core, until magnum binds the place again. The
// core's own restart keeps its id, and the bound backend goes on there; an
// unbound backend (eval's scratch place) works on the new core as before,
// and Bind reads the new id, which the daemon's check of the place
// compares.
func TestABoundBackendMakesNothingInACoresNewState(t *testing.T) {
	f := newFakeCore(t)
	ctx := t.Context()
	ep, err := f.backend("reviews").Bind(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := ep.Instance
	bound, err := hcterm.New(ep)
	if err != nil {
		t.Fatal(err)
	}
	hcterm.SetForegroundCheck(bound, f.look)
	_, p, err := bound.Open(ctx, terminal.GroupSpec{Label: "talkable#2"})
	if err != nil {
		t.Fatalf("Open on its own core: %v", err)
	}
	f.restart()
	if v, err := bound.List(ctx); err != nil || len(v.Panes) != 1 {
		t.Fatalf("List after the core's own restart = %+v, %v; want its pane", v, err)
	}

	f.wipe()
	f.restart()
	f.clearRequests()
	if v, err := bound.List(ctx); err != nil || len(v.Panes) != 0 || len(v.Groups) != 0 ||
		v.Instance != "5f0c2be1d8a9437e6b02c1f4a7d3e980" {
		t.Errorf("List in a core's new state = %+v, %v; want an empty view of the new core", v, err)
	}
	calls := []struct {
		name string
		call func() error
	}{
		{"Get", func() error { _, err := bound.Get(ctx, p.ID); return err }},
		{"Open", func() error { _, _, err := bound.Open(ctx, terminal.GroupSpec{Label: "talkable#2"}); return err }},
		{"Split", func() error { _, err := bound.Split(ctx, p.ID, terminal.PaneSpec{Place: terminal.Right}); return err }},
		{"Label", func() error { return bound.Label(ctx, p.ID, "judge") }},
		{"Run", func() error { return bound.Run(ctx, p.ID, "claude") }},
		{"Send", func() error { return bound.Send(ctx, p.ID, "review the PR") }},
		{"Keys", func() error { return bound.Keys(ctx, p.ID, terminal.KeyEnter) }},
		{"Read", func() error { _, err := bound.Read(ctx, p.ID, terminal.ReadSpec{}); return err }},
		{"Process", func() error { _, err := bound.Process(ctx, p.ID); return err }},
		{"ClosePane", func() error { return bound.ClosePane(ctx, p.ID) }},
		{"CloseGroup", func() error { return bound.CloseGroup(ctx, p.Group) }},
	}
	for _, c := range calls {
		err := c.call()
		if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) || !strings.Contains(fmt.Sprint(err), old) ||
			!strings.Contains(fmt.Sprint(err), "5f0c2be1d8a9437e6b02c1f4a7d3e980") {
			t.Errorf("%s in a core's new state = %v, want ErrGone naming both cores", c.name, err)
		}
	}
	if reqs := f.requests(); len(reqs) != 0 {
		t.Fatalf("the bound backend sent %v to the core's new state, want its hellos alone", reqs)
	}

	free := f.backend("reviews")
	if _, _, err := free.Open(ctx, terminal.GroupSpec{Label: "eval"}); err != nil {
		t.Fatalf("an unbound backend's Open on the new core: %v", err)
	}
	if again, err := bound.Bind(ctx); err != nil || again.Instance != "5f0c2be1d8a9437e6b02c1f4a7d3e980" {
		t.Fatalf("Bind of the bound endpoint = %+v, %v; want the new core's id", again, err)
	}
}

// The terminal bridge over a bound backend sees a core's new state as a
// restart of the pane server (the S11 fix review's P3-1): its snapshot
// answers, with nothing of the bound place in it, and the bridge counts the
// restart once, by the new state (herdrshim.WhyNewState), so the daemon
// marks the sessions of the old state lost at the next pass and asks at once
// whether the place is still there, where a failed snapshot marked nothing
// and a turn in flight waited for its timeout. The core's own restart, which
// keeps its id, counts nothing.
func TestTheBridgeCountsABoundCoresNewStateAsARestart(t *testing.T) {
	f := newFakeCore(t)
	ctx := t.Context()
	ep, err := f.backend("reviews").Bind(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := hcterm.New(ep)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := bound.Open(ctx, terminal.GroupSpec{Label: "talkable#2"}); err != nil {
		t.Fatal(err)
	}
	shim := herdrshim.New(bound, herdrshim.Options{})
	if s, err := shim.Snapshot(ctx); err != nil || len(s.Panes) != 1 {
		t.Fatalf("the bridge's snapshot = %+v, %v; want the pane", s, err)
	}
	f.restart()
	if s, err := shim.Snapshot(ctx); err != nil || len(s.Panes) != 1 || shim.Restarts().N != 0 {
		t.Fatalf("after the core's own restart: snapshot %+v, %v, restarts %+v; want the pane and none", s, err, shim.Restarts())
	}
	f.wipe()
	f.restart()
	for range 2 {
		s, err := shim.Snapshot(ctx)
		if err != nil || len(s.Panes) != 0 {
			t.Fatalf("the bridge's snapshot in the core's new state = %+v, %v; want it empty", s, err)
		}
		if r := shim.Restarts(); r.N != 1 || r.Why != herdrshim.WhyNewState {
			t.Fatalf("restarts in the core's new state = %+v, want one, by the new state", r)
		}
	}
}

// A bound backend's input checks the core itself, on the connection of the
// input: a core whose state is wiped (another id) between the terminal.get
// that found the terminal and the terminal.send or terminal.keys gets
// nothing typed and nothing pressed, and the call is ErrGone (nothing was
// sent), never ErrUncertain. The look up's own hello cannot see it: the
// state is wiped after it.
func TestABoundBackendsInputChecksTheCoreItself(t *testing.T) {
	for _, input := range []string{"terminal.send", "terminal.keys"} {
		t.Run(input, func(t *testing.T) {
			f := newFakeCore(t)
			ctx := t.Context()
			ep, err := f.backend("reviews").Bind(ctx)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := hcterm.New(ep)
			if err != nil {
				t.Fatal(err)
			}
			hcterm.SetForegroundCheck(bound, f.look)
			_, p, err := bound.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			f.setForeground(p.ID, agentProc)
			f.setStatus(p.ID, map[string]any{"app": "claude", "state": "idle"})
			f.onAnswer("terminal.get", func() { f.id = "5f0c2be1d8a9437e6b02c1f4a7d3e980" }) // the state wiped right after the look up
			f.clearRequests()
			if input == "terminal.send" {
				err = bound.Send(ctx, p.ID, "Review PR #12.")
			} else {
				err = bound.Keys(ctx, p.ID, terminal.KeyEnter)
			}
			if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
				t.Errorf("%s after the core's state was wiped = %v, want ErrGone and never ErrUncertain", input, err)
			}
			if !slices.ContainsFunc(f.requests(), func(r fakeReq) bool { return r.Method == "terminal.get" }) {
				t.Errorf("the input looked its terminal up with no terminal.get: the test proves nothing")
			}
			if slices.ContainsFunc(f.requests(), func(r fakeReq) bool { return r.Method == input }) {
				t.Errorf("the bound backend sent %s to the core's new state", input)
			}
			if typed := f.typed(p.ID); len(typed) != 0 {
				t.Errorf("typed %q into the core's new state", typed)
			}
		})
	}
}
