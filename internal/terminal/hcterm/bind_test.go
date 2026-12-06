package hcterm_test

import (
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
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
