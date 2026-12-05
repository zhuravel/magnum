package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The act commands with magnum's panes off herdr (S5: a binding only a
// registry's record or a test gives): they read the panes through the
// bridge the App bound to its names, and focus, reveal and popups, which
// are herdr's, skip.

// rexPanes is a Rex binding of the act harness's.
func rexPanes(h *actHarness) terminal.Endpoint {
	return terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: filepath.Join(h.home, "rex.sock")}
}

// The act commands read and focus through the App's herdr client on herdr,
// through the App's bound bridge off it, and never hold a nil client in
// the interface; the bridge refuses herdr's focus and popups.
func TestTheActCommandsReadThePanesWhereTheAppOpenedThem(t *testing.T) {
	client := &herdr.Client{Socket: "/run/herdr/reviews.sock"}
	if got := actPanesHerdr(&app.App{Herdr: client, Panes: app.Panes{Herdr: client, Agents: client}}); got != actHerdr(client) {
		t.Fatalf("on herdr the act commands read %v, want the App's client", got)
	}
	shim := herdrshim.New(terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/run/rex.sock"},
		terminal.Traits{Splits: true}), herdrshim.Options{})
	got := actPanesHerdr(&app.App{Panes: app.Panes{Agents: shim}})
	if b, ok := got.(actBridge); !ok || b.Herdr != shim {
		t.Fatalf("off herdr the act commands read %T, want the App's bridge", got)
	}
	if err := got.AgentFocus(context.Background(), "mg-talkable-5-judge"); !errors.Is(err, errHerdrOnly) {
		t.Fatalf("the bridge's focus: %v, want a refusal", err)
	}
	if _, err := got.PluginPaneOpen(context.Background(), herdr.PluginPaneOptions{}); !errors.Is(err, errHerdrOnly) {
		t.Fatalf("the bridge's popup: %v, want a refusal", err)
	}
	if got := actPanesHerdr(&app.App{}); got != nil {
		t.Fatalf("an App with no panes gives %#v, want nil", got)
	}
}

// `magnum open` off herdr names the pane it found and why it did not focus
// it, reveals nothing, and exits 0; on herdr it focuses as before.
func TestOpenOffHerdrFindsThePaneAndFocusesNothing(t *testing.T) {
	h := newActHarness(t)
	h.d.Binding = rexPanes(h)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	if code := h.cmd("open", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if len(h.hd.focused) != 0 || len(h.reveals) != 0 {
		t.Fatalf("off herdr: focused %v, revealed %+v", h.hd.focused, h.reveals)
	}
	actContains(t, h.out.String(), "found mg-talkable-5-judge", "Rex session reviews", "herdr's alone")
	if strings.Contains(h.out.String(), "focused") {
		t.Fatalf("says it focused off herdr: %s", h.out.String())
	}

	h.out.Reset()
	h.d.Binding = terminal.Endpoint{}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 || len(h.hd.focused) != 1 {
		t.Fatalf("on herdr: exit %d, focused %v: %s", code, h.hd.focused, h.errb.String())
	}
	actContains(t, h.out.String(), "focused mg-talkable-5-judge")
}

// Off herdr a server that does not answer is named where the panes are,
// not as a herdr session, and a plugin's workspace id from a herdr session
// is never one of magnum's panes.
func TestOffHerdrTheActCommandsNameWhereThePanesAre(t *testing.T) {
	h := newActHarness(t)
	h.d.Binding = rexPanes(h)
	err := h.d.herdrErr(fmt.Errorf("rex: %w: %w", herdr.ErrUnavailable, syscall.ECONNREFUSED))
	if err == nil || !strings.Contains(err.Error(), "Rex session reviews is not running (socket "+h.d.Binding.Socket+")") ||
		strings.Contains(err.Error(), "herdr --session") {
		t.Fatalf("herdrErr off herdr: %v", err)
	}
	h.env["HERDR_SOCKET_PATH"] = h.d.Cfg.Herdr.Socket
	if h.d.paneWorkspace() {
		t.Fatal("a herdr plugin's workspace is taken as one of magnum's panes on Rex")
	}
	yours := h.d.Cfg.Herdr.Socket
	h.d.Binding = terminal.Endpoint{Name: "default", Socket: filepath.Dir(yours) + "/./" + filepath.Base(yours)} // not cleaned: Join would
	if !h.d.paneWorkspace() {
		t.Fatal("a plugin of the panes' own herdr session, its socket spelled otherwise, is taken as another's")
	}
}

// Status reads the panes where the App opened them (its bound bridge off
// herdr) and never a nil client; doctor's herdr checks skip off herdr with a
// warning that names where the panes are, and the plugin check skips with
// no herdr session at all.
func TestStatusAndDoctorOffHerdr(t *testing.T) {
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/run/rex.sock"}
	shim := herdrshim.New(terminaltest.NewFake(rex, terminal.Traits{Splits: true}), herdrshim.Options{})
	if d := newStatusDeps(&app.App{Panes: app.Panes{Agents: shim, Binding: rex}}, "test"); d.Herdr != statusHerdr(shim) || d.Binding != rex {
		t.Fatalf("status reads %v on %+v, want the bridge on %+v", d.Herdr, d.Binding, rex)
	}
	if d := newStatusDeps(&app.App{}, "test"); d.Herdr != nil {
		t.Fatalf("status of an App with no panes reads %#v, want nil", d.Herdr)
	}

	_, d, _, _ := doctorFixture(t)
	d.Herdr, d.Yours, d.Binding = nil, nil, rex
	m := doctorByName(doctorHerdrChecks(context.Background(), d))
	if c, ok := m["panes"]; !ok || c.Status != doctorWarn || !strings.Contains(c.Detail, "Rex session reviews") || len(m) != 2 {
		t.Fatalf("doctor's herdr checks off herdr: %+v", m)
	}
	// The config puts the review panes in herdr: the move's check stays.
	if c := m["herdr move"]; !strings.Contains(c.Detail, "Rex session reviews and the config puts them in herdr session default") {
		t.Fatalf("doctor's move check off herdr: %+v", c)
	}
	if got := doctorPluginCheck(context.Background(), d); got != nil {
		t.Fatalf("the plugin check with no herdr session: %+v", got)
	}
}

// Status names where magnum's panes are off herdr: in the agents line, and
// as the place that does not answer; on herdr its words stay.
func TestStatusNamesThePanesPlaceOffHerdr(t *testing.T) {
	_, _, d, _ := statusFixture(t)
	d.Binding = terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/run/rex.sock"}
	render := func() string {
		t.Helper()
		r, err := statusGather(context.Background(), d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		return b.String()
	}
	d.Herdr = fakeSnap{}
	actContains(t, render(), "; panes in Rex session reviews")
	d.Herdr = fakeSnap{err: fmt.Errorf("rex: %w: %w", herdr.ErrUnavailable, syscall.ECONNREFUSED)}
	out := render()
	actContains(t, out, "Rex session reviews unreachable")
	if strings.Contains(out, "herdr session reviews") {
		t.Fatalf("status names Rex's session as herdr's:\n%s", out)
	}
}

// `magnum config` says where the config puts the review panes and the
// factory's ([panes] backend and factory): each where they differ, one
// place while both are one.
func TestConfigSaysWhereThePanesAre(t *testing.T) {
	cfg := config.Defaults()
	cfg.Herdr.Socket = "/run/herdr/herdr.sock"
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "factory", "/run/herdr/factory.sock"
	if got, want := configPanesLine(cfg), "the review panes in herdr session default (/run/herdr/herdr.sock), "+
		"the factory's in herdr session factory (/run/herdr/factory.sock)"; got != want {
		t.Fatalf("panes: %s, want %s", got, want)
	}
	cfg.Factory.HerdrSession, cfg.Factory.HerdrSocket = "default", cfg.Herdr.Socket
	if got, want := configPanesLine(cfg), "the review and the factory panes in herdr session default (/run/herdr/herdr.sock)"; got != want {
		t.Fatalf("panes: %s, want %s", got, want)
	}
	cfg.Panes.Factory, cfg.Rex.Socket = terminal.BackendRex, "/run/rex/server.sock"
	if got, want := configPanesLine(cfg), "the review panes in herdr session default (/run/herdr/herdr.sock), "+
		"the factory's in Rex session factory (/run/rex/server.sock)"; got != want {
		t.Fatalf("panes: %s, want %s", got, want)
	}
}

// The CLI says a move is due between bindings, not sockets: one herdr
// socket spelled otherwise is no move, two Rex sessions of one server are
// one, and the recorded Rex session, its id lent, is none.
func TestTheCLISaysAMoveIsDueBetweenBindings(t *testing.T) {
	const rex = "/run/rex/server.sock"
	session := func(name string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendRex, Name: name, Socket: rex}
	}
	for _, tc := range []struct {
		name          string
		panes, config terminal.Endpoint
		want          string
	}{
		{"herdr, one socket spelled otherwise", terminal.Endpoint{Name: "reviews", Socket: "/run/herdr/./reviews.sock"},
			config.HerdrPanes(herdr.Session{Name: "reviews", Socket: "/run/herdr/reviews.sock"}), ""},
		{"rex, two sessions of one server", session("factory"), session("reviews"),
			"magnum's panes are in Rex session factory and the config puts them in Rex session reviews"},
		{"rex, the recorded session", terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: rex, Scope: "session:7"},
			session("reviews"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := panesMoveDue(tc.panes, tc.config); got != tc.want {
				t.Fatalf("panesMoveDue = %q, want %q", got, tc.want)
			}
		})
	}
}
