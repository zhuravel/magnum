package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The act commands with magnum's panes off herdr (S5: a binding only a
// registry's record or a test gives): they read the panes through the
// bridge the App bound to its names, focus and reveal show a pane through
// its backend (S12), and popups, which are herdr's, refuse.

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

// showFake is a fake backend on binding b with the tab of talkable#5 and
// its judge's pane, and the act harness showing panes through it (the
// App's Panes.Show over it, with the harness's runner): the default Show
// of actNewDeps over a fake. focuser false hides the fake's Focus.
func showFake(t *testing.T, h *actHarness, b terminal.Endpoint, focuser bool) (*terminaltest.Fake, terminal.Group, terminal.Pane) {
	t.Helper()
	f := terminaltest.NewFake(b, terminal.Traits{Splits: true})
	g, p, err := f.Open(context.Background(), terminal.GroupSpec{Label: "talkable#5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Label(context.Background(), p.ID, "judge"); err != nil {
		t.Fatal(err)
	}
	var tb terminal.Backend = f
	if !focuser {
		tb = struct{ terminal.Backend }{f}
	}
	h.run.Rules = append(h.run.Rules, execx.Rule{Prefix: []string{"/usr/bin/open", "-a"}})
	h.d.Show = func(ctx context.Context, on terminal.Endpoint, pane string, raise bool) (app.Shown, error) {
		if on != b {
			t.Errorf("shown on %+v, want %+v", on, b)
		}
		return showOn(ctx, h.d.Cfg, on, tb, h.run, pane, raise)
	}
	return f, g, p
}

// showOn is showPaneOn over backend tb: the Panes OpenPanesWith opens on b
// from cfg (Window included), shown with run's raise.
func showOn(ctx context.Context, cfg *config.Config, b terminal.Endpoint, tb terminal.Backend, run execx.Runner, pane string, raise bool) (app.Shown, error) {
	p, err := app.OpenPanesWith(cfg, b, nil, func(*config.Config, terminal.Endpoint) (terminal.Backend, error) { return tb, nil })
	if err != nil {
		return app.Shown{}, err
	}
	return p.Show(ctx, run, pane, raise)
}

// fakeFocused are the panes the fake backend focused.
func fakeFocused(f *terminaltest.Fake) []string {
	var out []string
	for _, c := range f.Calls() {
		if c.Method == "Focus" {
			out = append(out, c.Target)
		}
	}
	return out
}

// raisedApps are the apps the harness's runner brought to the front.
func raisedApps(h *actHarness) []string {
	var out []string
	for _, c := range h.run.CallsWithPrefix("/usr/bin/open", "-a") {
		out = append(out, c.Args[1])
	}
	return out
}

// The board draws the last line of an action's text in its footer
// (lastLine): its first o on Rex ends with where the pane is, the hint on a
// line above it, and the next o says where alone.
func TestTheBoardsFirstOpenOnRexEndsWithWhereThePaneIs(t *testing.T) {
	h := newActHarness(t)
	h.d.Binding = rexPanes(h)
	_, g, p := showFake(t, h, h.d.Binding, true)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", p.ID, g.ID)
	acts := newScreenActions(h.c)
	defer acts.Close()
	where := "talkable#5 codex-judge: focused mg-talkable-5-judge at Rex session reviews, window talkable#5, block judge; Rex raised"
	hint := "Rex for Mac shows magnum's Rex server once you add it as a host by its socket " + h.d.Binding.Socket

	res, err := acts.Open(h.ctx, "talkable#5")
	if err != nil || lastLine(res.Text) != where || !strings.Contains(res.Text, hint+"\n") {
		t.Fatalf("the first o: %q, %v; want the hint, then where the pane is on the last line %q", res.Text, err, where)
	}
	res, err = acts.Open(h.ctx, "talkable#5")
	if err != nil || res.Text != where {
		t.Fatalf("the next o: %q, %v; want %q alone", res.Text, err, where)
	}
}

// `magnum open` off herdr focuses the pane through its backend, brings the
// backend's app to the front (not with --no-reveal; you asked for it, so
// it is raised whether it runs or not, unlike the daemon's
// reveal_on_attention) and always prints where the pane is; herdr's focus
// and reveal are never called. On Rex how
// magnum's server gets into Rex for Mac is said once, on a line of its own:
// not again on the same deps (the board keeps them for every o). A backend
// with no Focuser still prints where the pane is and exits 0, and brings no
// app to the front. On herdr it focuses as before.
func TestOpenOffHerdrFocusesThePaneThroughItsBackend(t *testing.T) {
	h := newActHarness(t)
	h.d.Binding = rexPanes(h)
	f, g, p := showFake(t, h, h.d.Binding, true)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", p.ID, g.ID)
	if code := h.cmd("open", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if len(h.hd.focused) != 0 || len(h.reveals) != 0 {
		t.Fatalf("off herdr herdr's focus or reveal ran: focused %v, revealed %+v", h.hd.focused, h.reveals)
	}
	if !slices.Equal(fakeFocused(f), []string{p.ID}) || !slices.Equal(raisedApps(h), []string{"Rex"}) {
		t.Fatalf("focused %q, raised %q; want the judge's pane and Rex for Mac", fakeFocused(f), raisedApps(h))
	}
	if reads := h.run.CallsWithPrefix("/usr/bin/lsappinfo"); len(reads) != 0 {
		t.Fatalf("open asked whether Rex for Mac runs (%+v): you asked for it, so it raises it, launched or not", reads)
	}
	if want := "Rex for Mac shows magnum's Rex server once you add it as a host by its socket " + h.d.Binding.Socket + "\n" +
		"talkable#5 codex-judge: focused mg-talkable-5-judge at Rex session reviews, window talkable#5, block judge; Rex raised\n"; h.out.String() != want {
		t.Fatalf("stdout %q, want %q", h.out.String(), want)
	}

	h.out.Reset()
	if code := h.cmd("open", "5", "--no-reveal", "--json"); code != 0 || len(raisedApps(h)) != 1 || len(fakeFocused(f)) != 2 {
		t.Fatalf("--no-reveal: exit %d, raised %q, focused %q: %s", code, raisedApps(h), fakeFocused(f), h.errb.String())
	}
	actContains(t, h.out.String(), `"where": "Rex session reviews, window talkable#5, block judge"`)
	if strings.Contains(h.out.String(), `"raised"`) || strings.Contains(h.out.String(), `"unfocused"`) || strings.Contains(h.out.String(), "as a host") {
		t.Fatalf("--no-reveal --json, the hint said already: %s", h.out.String())
	}

	h.out.Reset()
	showFake(t, h, h.d.Binding, false)
	if code := h.cmd("open", "5"); code != 0 || len(raisedApps(h)) != 1 {
		t.Fatalf("no Focuser: exit %d, raised %q: %s", code, raisedApps(h), h.errb.String())
	}
	if want := "talkable#5 codex-judge: found mg-talkable-5-judge at Rex session reviews, window talkable#5, block judge " +
		"(not focused: rex focuses no pane in this build; Rex not raised: the pane is not focused)\n"; h.out.String() != want {
		t.Fatalf("no Focuser: stdout %q, want %q", h.out.String(), want)
	}

	h.out.Reset()
	h.d.hinted = false // a command of its own: new deps
	if code := h.cmd("open", "5", "--json"); code != 0 {
		t.Fatalf("--json: exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), `"hint": "Rex for Mac shows magnum's Rex server once you add it as a host by its socket `+h.d.Binding.Socket+`"`)

	h.out.Reset()
	h.d.Binding = terminal.Endpoint{}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 || len(h.hd.focused) != 1 {
		t.Fatalf("on herdr: exit %d, focused %v: %s", code, h.hd.focused, h.errb.String())
	}
	actContains(t, h.out.String(), "focused mg-talkable-5-judge")
	if strings.Contains(h.out.String(), " at ") {
		t.Fatalf("on herdr the line changed: %s", h.out.String())
	}
}

// Off herdr a judge whose pane is gone from the backend is herdr's agent
// not found to open, which focuses another live pane of the PR as on herdr;
// panes nothing can show (no Show) are named where they are, never an
// error, and herdr's client is never called.
// routesOf is the App's router as the act commands ask it (actDeps.Routes):
// a routed destination per prefix.
type routesOf map[string]app.Dest

func (r routesOf) PanesOf(id string) (app.Dest, string, error) {
	b, rest, err := terminal.Route(id)
	if err != nil {
		return app.Dest{}, "", err
	}
	d, ok := r[b]
	if !ok {
		return app.Dest{}, "", fmt.Errorf("%w: no %q destination", terminal.ErrRoute, b)
	}
	return d, rest, nil
}

// `magnum open` (and the board's o) of a PR whose watch's panes are routed
// to Rex while the daemon's own binding is herdr (bridge S13) finds the pane
// through its prefix: shown through Rex's backend at the routed place, by
// the id Rex gave it, its app raised, and where it is printed; herdr's
// focus and reveal are never called. An id whose prefix no destination has
// is an error, never herdr's.
func TestOpenOfARoutedPaneShowsItOnItsDestination(t *testing.T) {
	h := newActHarness(t)
	rex := rexPanes(h)
	rex.Scope = "session:01a2488a-22db-7e57-b58d-58eabe301c6d"
	f, g, p := showFake(t, h, rex, true)
	h.d.Routes = routesOf{"": {Binding: h.d.Binding}, terminal.BackendRex: {Backend: terminal.BackendRex, Binding: rex}}
	pr := h.seedPR("zhuravel/sandbox", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-sandbox-5-judge", terminal.Routed(terminal.BackendRex, p.ID),
		terminal.Routed(terminal.BackendRex, g.ID))
	if code := h.cmd("open", "zhuravel/sandbox#5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if len(h.hd.focused) != 0 || len(h.reveals) != 0 {
		t.Fatalf("herdr's focus or reveal ran for a pane on Rex: focused %v, revealed %+v", h.hd.focused, h.reveals)
	}
	if !slices.Equal(fakeFocused(f), []string{p.ID}) || !slices.Equal(raisedApps(h), []string{"Rex"}) {
		t.Fatalf("focused %q, raised %q; want the judge's pane by Rex's id and Rex for Mac", fakeFocused(f), raisedApps(h))
	}
	actContains(t, h.out.String(), "sandbox#5 codex-judge: focused mg-sandbox-5-judge at Rex session reviews")

	h.out.Reset()
	h.d.Routes = routesOf{"": {Binding: h.d.Binding}}
	if code := h.cmd("open", "zhuravel/sandbox#5", "--no-reveal"); code == 0 || len(h.hd.focused) != 0 {
		t.Fatalf("a pane of no open destination: exit %d, herdr focused %v; want an error and no focus", code, h.hd.focused)
	}
}

func TestOpenOffHerdrFallsBackFromAGonePane(t *testing.T) {
	h := newActHarness(t)
	h.d.Binding = terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/501/herdr-core/magnum.sock"}
	f, g, p := showFake(t, h, h.d.Binding, true)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p99", g.ID)
	h.session(pr.ID, "claude-review", store.SessionLive, "mg-talkable-5-claude", p.ID, g.ID)
	if code := h.cmd("open", "5"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if !slices.Equal(fakeFocused(f), []string{p.ID}) || len(h.hd.focused) != 0 {
		t.Fatalf("focused %q in the backend, %q in herdr; want the live pane", fakeFocused(f), h.hd.focused)
	}
	actContains(t, h.out.String(), "the codex-judge pane is gone; focused", "at herdr-core session magnum, space reviews, tab talkable#5, pane judge; Herdr raised")

	h.out.Reset()
	h.d.Show = nil
	if code := h.cmd("open", "5", "--role", "claude"); code != 0 {
		t.Fatalf("no Show: exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "found mg-talkable-5-claude", "magnum's panes are in herdr-core space reviews")
}

// Off herdr a session that names its agent but records no pane shows
// nothing through the backend, which finds a pane by its id alone: the line
// names the agent and where the panes are, nothing is focused or raised, and
// the command exits 0.
func TestOpenOffHerdrOfASessionWithNoPaneShowsNothing(t *testing.T) {
	h := newActHarness(t)
	h.d.Binding = terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/run/user/501/herdr-core/magnum.sock"}
	f, g, _ := showFake(t, h, h.d.Binding, true)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "", g.ID)
	if code := h.cmd("open", "5"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	if len(fakeFocused(f)) != 0 || len(raisedApps(h)) != 0 || len(h.hd.focused) != 0 {
		t.Fatalf("focused %q in the backend, %q in herdr, raised %q", fakeFocused(f), h.hd.focused, raisedApps(h))
	}
	actContains(t, h.out.String(), "talkable#5 codex-judge: found mg-talkable-5-judge (",
		"magnum's panes are in herdr-core space reviews; the session records no pane there")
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
