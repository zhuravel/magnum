package app

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// A tagged App given a destination of its own (Options.Panes: `magnum eval
// run --panes`'s scratch space or session) opens its panes there, through
// the bridge, and never in the configured review panes; without one it
// opens them in the review panes as before, herdr's here.
func TestATaggedAppOpensItsPanesInTheDestinationItIsGiven(t *testing.T) {
	yours, reviews := newHerdrServer(t, herdr.Snapshot{}), newHerdrServer(t, herdr.Snapshot{})
	for _, dest := range []terminal.Endpoint{
		{Backend: terminal.BackendHerdrCore, Name: "eval", Socket: "/tmp/magnum-test-hc.sock"},
		{Backend: terminal.BackendRex, Name: "eval", Socket: "/tmp/magnum-test-rex.sock"},
	} {
		var asked []terminal.Endpoint
		open := func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
			asked = append(asked, b)
			return terminaltest.NewFake(b, terminal.Traits{}), nil
		}
		a, _ := testAppSeeded(t, herdrConfig(yours.socket, reviews.socket), Options{AgentTag: "eval-abcdef", Panes: dest, Backends: open}, nil)
		if len(asked) != 1 || asked[0] != dest || a.Panes.Binding != dest || a.Herdr != nil || a.PaneSession != (herdr.Session{}) {
			t.Fatalf("%s: opened %+v (binding %+v, herdr %v); want %+v alone and no herdr client", dest.Backend, asked, a.Panes.Binding, a.Herdr, dest)
		}
	}
	a, _ := testAppSeeded(t, herdrConfig(yours.socket, reviews.socket), Options{AgentTag: "eval-abcdef",
		Backends: func(*config.Config, terminal.Endpoint) (terminal.Backend, error) {
			t.Fatal("a tagged App without a destination opened a backend off herdr")
			return nil, nil
		}}, nil)
	if want := (herdr.Session{Name: "reviews", Socket: reviews.socket}); a.PaneSession != want {
		t.Fatalf("without a destination: panes in %+v, want the review session %+v", a.PaneSession, want)
	}
}

// A destination is a tagged App's alone: the daemon and the CLI, untagged,
// open their panes where the registry's ids came from, so an untagged App
// given one is refused before it opens anything.
func TestAnUntaggedAppRefusesADestination(t *testing.T) {
	yours := newHerdrServer(t, herdr.Snapshot{})
	a, layout := testAppSeeded(t, herdrConfig(yours.socket, ""), Options{}, nil)
	a.Close()
	b, err := newTestApp(t, layout, Options{Panes: terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "eval", Socket: "/tmp/magnum-test-hc.sock"}})
	if err == nil {
		b.Close()
		t.Fatal("an untagged App took a destination of its own")
	}
	if !strings.Contains(err.Error(), "tagged") {
		t.Fatalf("the error does not say why: %v", err)
	}
}
