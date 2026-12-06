package factory

import (
	"strings"
	"testing"
	"time"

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

// The alert of a restart only the factory's panes saw is news until it is
// shown: it waits on nobody, so the alerts' delivery neither drops it as
// one that no longer waits on you nor writes a drop, and once its 2
// minutes are up it is a toast that names the restart.
func TestTheAlertOfARestartOnlyTheFactorySawIsToasted(t *testing.T) {
	r := newAlertRig(t)
	rr := &restartRuntime{fakeRuntime: r.rt}
	r.e.d.Runtime = rr
	r.cfg.Panes.Factory, r.cfg.Rex.Socket = terminal.BackendRex, "/run/rex/magnum.sock"
	rr.r = agents.PaneRestart{Backend: terminal.BackendRex, N: 1, At: r.clock.Now(), Why: herdrshim.WhyNewShells}
	r.e.observe(r.ctx) // the observe pass that sees it, then a tick's delivery
	r.tick()
	r.wantToasts("before the 2 minutes")
	r.after(alertMerge)
	got := r.toasts.shown()
	if len(got) != 1 || !strings.Contains(got[0].Title+" "+got[0].Body, "the rex server restarted") {
		t.Fatalf("toasts %q, want one naming the restart of the factory's pane server", got)
	}
	if drops := r.texts(0, alertDropped); len(drops) != 0 {
		t.Fatalf("drop events %q, want none: the alert is news", drops)
	}
	if alerts := r.texts(0, "alert"); len(alerts) != 1 || !newsAlert(alerts[0]) {
		t.Fatalf("alerts %q, want one, news", alerts)
	}
	r.after(10 * time.Minute)
	if again := r.toasts.shown(); len(again) != 1 {
		t.Fatalf("toasts %q 10 minutes later, want the one", again)
	}
}
