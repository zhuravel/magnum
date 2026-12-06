package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// restartRuntime is the fake runtime with the restarts of the pane server
// its view counted (runtime.Runtime.PaneRestart).
type restartRuntime struct {
	*fakeRuntime
	r agents.PaneRestart
}

func (f *restartRuntime) PaneRestart() (agents.PaneRestart, bool) { return f.r, f.r.N > 0 }

// A restart of the pane server the factory's view counted is said once in
// the factory's own events, at the observe pass that first sees it, naming
// it and what follows: each stage's role resumes its conversation.
func TestTheFactorySaysARestartOfThePaneServerOnce(t *testing.T) {
	var rr *restartRuntime
	h := newHarness(t, func(d *Deps) {
		rr = &restartRuntime{fakeRuntime: d.Runtime.(*fakeRuntime)}
		d.Runtime = rr
	})
	h.e.observe(h.ctx)
	if evs := h.events(0, evPanesRestarted); len(evs) != 0 {
		t.Fatalf("before any restart: %+v", evs)
	}
	rr.r = agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: h.clock.Now(), Why: herdrshim.WhyNewShells}
	h.e.observe(h.ctx)
	h.e.observe(h.ctx)
	evs := h.eventTexts(0, evPanesRestarted)
	if len(evs) != 1 || !strings.Contains(evs[0], "the rex server restarted ("+herdrshim.WhyNewShells+")") ||
		!strings.Contains(evs[0], "resumes its conversation") {
		t.Fatalf("%s events = %q, want one naming the restart and the resume", evPanesRestarted, evs)
	}
	rr.r.N = 2
	h.e.observe(h.ctx)
	if n := len(h.events(0, evPanesRestarted)); n != 2 {
		t.Fatalf("%d %s events after a second restart, want 2", n, evPanesRestarted)
	}
}

// The review daemon toasts a restart of the server its panes are on. When
// the factory's panes are on a server of their own (another backend or
// socket than the review panes'), nothing else would show it on the
// screen, so the factory raises an alert (a toast) with its event; on the
// review panes' server it writes the event alone.
func TestARestartOfAServerOnlyTheFactoryUsesIsAnAlert(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(*config.Config)
		alert bool
	}{
		{"the review panes on herdr", func(c *config.Config) { c.Panes.Factory, c.Rex.Socket = terminal.BackendRex, "/run/rex/magnum.sock" }, true},
		{"both on one Rex server", func(c *config.Config) {
			c.Panes.Backend, c.Rex.Socket = terminal.BackendRex, "/run/rex/magnum.sock"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rr *restartRuntime
			h := newHarness(t, func(d *Deps) {
				rr = &restartRuntime{fakeRuntime: d.Runtime.(*fakeRuntime)}
				d.Runtime = rr
				tc.set(d.Config)
			})
			rr.r = agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: h.clock.Now(), Why: herdrshim.WhyNewShells}
			h.e.observe(h.ctx)
			h.e.observe(h.ctx)
			var alerts []string
			for _, text := range h.eventTexts(0, "alert") {
				if strings.Contains(text, "the rex server restarted") {
					alerts = append(alerts, text)
				}
			}
			if tc.alert && (len(alerts) != 1 || !strings.Contains(alerts[0], "the factory's panes")) {
				t.Fatalf("alerts %q, want one naming the restart of the factory's panes", alerts)
			}
			if !tc.alert && len(alerts) != 0 {
				t.Fatalf("alerts %q, want none: the review daemon's toast says it", alerts)
			}
		})
	}
}
