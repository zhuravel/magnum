package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The act commands' reads of a watch's routed destination (bridge S13, the
// review's P2-3): `magnum watch` and `magnum attention` read a routed pane
// where it is, never through the daemon's own binding, which knows no such
// pane.

// snapOnly is a stack's agents.Herdr whose snapshot is snap; the act
// commands' reads take nothing else of it.
type snapOnly struct {
	agents.Herdr
	snap herdr.Snapshot
}

func (s snapOnly) Snapshot(context.Context) (herdr.Snapshot, error) { return s.snap, nil }

// `magnum attention` collects the agents that need you from the App's
// router (the snapshot of every destination, a routed one's ids prefixed),
// not from herdr's client of the daemon's own binding alone: a blocked
// agent of a watch routed to Rex is listed while the own binding is herdr,
// whose client is never asked for a snapshot.
func TestAttentionCollectsABlockedAgentOnARoutedDestination(t *testing.T) {
	h := newActHarness(t)
	rex := rexPanes(h)
	r := app.NewRouter(app.Panes{Agents: snapOnly{}, Binding: h.d.Binding}, map[string]terminal.Endpoint{terminal.BackendRex: rex},
		app.RouterOptions{Open: func(b terminal.Endpoint) (app.Panes, error) {
			return app.Panes{Binding: b, Agents: snapOnly{snap: herdr.Snapshot{Agents: []herdr.AgentInfo{
				{Name: "mg-sandbox-5-judge", PaneID: "block:1", WorkspaceID: "window:1", AgentStatus: herdr.StatusBlocked}}}}}, nil
		}})
	client := &herdr.Client{Socket: filepath.Join(h.home, "no-herdr.sock")} // nothing listens: a snapshot of it fails
	h.d.Herdr = actPanesHerdr(&app.App{Herdr: client, Router: r, Panes: app.Panes{Herdr: client, Agents: r}})
	pr := h.seedPR("zhuravel/sandbox", 5, store.PRReviewing)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-sandbox-5-judge", "rex:block:1", "rex:window:1")
	if code := h.cmd("attention", "--list"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "sandbox#5", "blocked")
	if got := actPanesHerdr(&app.App{Herdr: client, Router: r, Panes: app.Panes{Herdr: client, Agents: r}}); got == actHerdr(client) {
		t.Fatal("with a router the act commands read herdr's client of the own binding alone")
	}
}

// `magnum watch` of a PR whose pane is on a watch's routed destination
// reads it through that destination's terminal, by the id its server gave
// it, never through the own binding's, which knows no such pane; a pane
// whose prefix no destination has is an error, and nothing is read.
func TestWatchReadsARoutedPaneThroughItsDestination(t *testing.T) {
	h := newActHarness(t)
	rex := rexPanes(h)
	f := terminaltest.NewFake(rex, terminal.Traits{Splits: true})
	_, root, err := f.Open(h.ctx, terminal.GroupSpec{Label: "sandbox-5"})
	if err != nil {
		t.Fatal(err)
	}
	own := terminaltest.NewFake(h.d.Binding, terminal.Traits{Splits: true})
	h.d.Terminal = own
	h.d.Routes = routesOf{"": {Binding: h.d.Binding}, terminal.BackendRex: {Backend: terminal.BackendRex, Binding: rex,
		Panes: app.Panes{Binding: rex, Terminal: f}}}
	pr := h.seedPR("zhuravel/sandbox", 5, store.PRReviewing)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-sandbox-5-judge", terminal.Routed(terminal.BackendRex, root.ID), "rex:window:1")
	f.Print(root.ID, "from the routed pane")
	sleeps := 0
	h.d.Sleep = func(context.Context, time.Duration) error {
		if sleeps++; sleeps > 1 {
			return errStopWatch
		}
		return nil
	}
	if code := h.cmd("watch", "zhuravel/sandbox#5", "--lines", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "from the routed pane")
	if reads := readsOf(own); reads != 0 {
		t.Fatalf("%d reads through the own binding's terminal, want none", reads)
	}
	if reads := readsOf(f); reads == 0 {
		t.Fatal("no read through Rex's terminal")
	}

	h.out.Reset()
	h.d.Routes = routesOf{"": {Binding: h.d.Binding}}
	if code := h.cmd("watch", "zhuravel/sandbox#5", "--lines", "5"); code == 0 || !strings.Contains(h.errb.String(), "rex:") {
		t.Fatalf("a pane of no open destination: exit %d, %q; want an error naming the pane", code, h.errb.String())
	}
	if reads := readsOf(own); reads != 0 {
		t.Fatalf("%d reads through the own binding's terminal of a pane of no open destination", reads)
	}

	for _, tc := range []struct {
		name   string
		routes actRoutes
		want   string
	}{
		{"no router", nil, "no watch routes to"},
		{"a destination that does not open", routesOf{"": {Binding: h.d.Binding}, terminal.BackendRex: {Backend: terminal.BackendRex,
			Binding: rex}}, "do not open"},
	} {
		h.errb.Reset()
		h.d.Routes = tc.routes
		if code := h.cmd("watch", "zhuravel/sandbox#5", "--lines", "5"); code == 0 || !strings.Contains(h.errb.String(), tc.want) {
			t.Fatalf("%s: exit %d, %q; want an error saying %q", tc.name, code, h.errb.String(), tc.want)
		}
		if reads := readsOf(own); reads != 0 {
			t.Fatalf("%s: %d reads through the own binding's terminal", tc.name, reads)
		}
	}
}

// readsOf counts the fake's Read calls.
func readsOf(f *terminaltest.Fake) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == "Read" {
			n++
		}
	}
	return n
}
