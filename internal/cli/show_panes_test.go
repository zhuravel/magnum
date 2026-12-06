package cli

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The factory's panes off herdr: the four paths that focused and revealed
// herdr's alone (open of a factory fixer, factory talk, the factory
// screen's o and T) show the pane through its backend, never through a
// herdr client, never fail for a backend that cannot focus, and say where
// the pane is.

// factoryOffHerdr puts cfg's factory panes on herdr-core, in core session
// magnum's space factory.
func factoryOffHerdr(cfg *config.Config) terminal.Endpoint {
	cfg.Panes.Factory = terminal.BackendHerdrCore
	cfg.HerdrCore.Socket = "/run/user/501/herdr-core/magnum.sock"
	return cfg.FactoryPanes()
}

// factoryFake is a fake backend on b with a tab labeled tab and its pane
// labeled pane.
func factoryFake(t *testing.T, b terminal.Endpoint, tab, pane string) (*terminaltest.Fake, terminal.Pane) {
	t.Helper()
	f := terminaltest.NewFake(b, terminal.Traits{})
	_, p, err := f.Open(context.Background(), terminal.GroupSpec{Label: tab, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Label(context.Background(), p.ID, pane); err != nil {
		t.Fatal(err)
	}
	return f, p
}

// daemonShows has daemonSys show panes through backend tb with run's raise,
// checking they are on b.
func daemonShows(t *testing.T, tb terminal.Backend, b terminal.Endpoint, run *execx.Fake) {
	t.Helper()
	run.Rules = append([]execx.Rule{{Prefix: []string{"/usr/bin/open", "-a"}}}, run.Rules...)
	daemonSys.ShowPane = func(ctx context.Context, cfg *config.Config, on terminal.Endpoint, pane string) (app.Shown, error) {
		if on != b {
			t.Errorf("shown on %+v, want the factory's panes %+v", on, b)
		}
		return showOn(ctx, cfg, on, tb, run, pane, true)
	}
}

func raisedBy(run *execx.Fake) []string {
	var out []string
	for _, c := range run.CallsWithPrefix("/usr/bin/open", "-a") {
		out = append(out, c.Args[1])
	}
	return out
}

// `magnum open` of a PR the factory fixes, off herdr: the fixer's pane is
// shown through the factory's backend and where it is printed; the client
// of the factory's herdr session is never made. A pane the backend does not
// list says how the fixer comes back.
func TestOpenOfAFactoryPROffHerdrShowsTheFixerThroughItsBackend(t *testing.T) {
	fo := newFactoryOpen(t, true)
	fb := factoryOffHerdr(fo.d.Cfg)
	f, p := factoryFake(t, fb, "trial#5", "fx-fixer")
	as := fixerStore(t, fo.c.Layout)
	s := fixerPane(t, as, fo.w, config.FactoryFixerRole, store.SessionLive, herdr.StatusIdle)
	setPane := func(pane string) {
		t.Helper()
		if err := as.UpdateSession(context.Background(), s.ID, func(u *store.SessionUpdate) {
			u.Set("agent_name", "fx-fix-trial-5")
			u.Set("herdr_pane_id", pane)
		}); err != nil {
			t.Fatal(err)
		}
	}
	setPane(p.ID)
	fo.run.Rules = append(fo.run.Rules, execx.Rule{Prefix: []string{"/usr/bin/open", "-a"}})
	fo.d.Show = func(ctx context.Context, on terminal.Endpoint, pane string, raise bool) (app.Shown, error) {
		if on != fb {
			t.Errorf("shown on %+v, want the factory's panes %+v", on, fb)
		}
		return showOn(ctx, fo.d.Cfg, on, f, fo.run, pane, raise)
	}
	if code := fo.cmd("open", shopRef); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fo.out.String(), fo.errb.String())
	}
	actContains(t, fo.out.String(), "zhuravel/trial#5 fx-fixer: focused fx-fix-trial-5 at herdr-core session magnum, space factory, tab trial#5, "+
		"pane fx-fixer; Herdr raised")
	if len(fo.sessions) != 0 || len(fo.fake.focused) != 0 || len(fo.hd.focused) != 0 || len(fo.reveals) != 0 {
		t.Fatalf("herdr reached off herdr: sessions %+v, focused %v and %v, reveals %+v", fo.sessions, fo.fake.focused, fo.hd.focused, fo.reveals)
	}
	if !slices.Equal(raisedBy(fo.run), []string{"Herdr"}) {
		t.Fatalf("raised %q", raisedBy(fo.run))
	}

	fo.out.Reset()
	setPane("p99")
	if code := fo.cmd("open", shopRef); code != 1 {
		t.Fatalf("a gone pane: exit %d: %s", code, fo.out.String())
	}
	actContains(t, fo.out.String()+fo.errb.String(), "the factory's fixer pane is gone (herdr-core space factory lists no pane p99)")
}

// `magnum factory talk` off herdr steps into the liaison's pane through the
// factory's backend and prints where it is: no herdr focus, no terminal
// brought forward. A backend that cannot focus the pane still prints where
// it is, brings no app to the front and says how to open magnum's Herdr
// window (here, on a core at a socket no `open` of the app reaches: the
// core and the home), and the command exits 0.
func TestFactoryTalkOffHerdrStepsIntoTheLiaisonThroughItsBackend(t *testing.T) {
	storetest.Serial(t)
	var got factory.TalkPayload
	tt := newFactoryTalkTest(t, talked(t, &got, "p1"))
	cfg := *tt.ctx.preset
	fb := factoryOffHerdr(&cfg)
	tt.ctx.preset = &cfg
	task := tt.task(t, "PR-12345", registry.TaskNeedsYou)
	f, p := factoryFake(t, fb, "PR-12345", "fx-liaison")
	tt.liaison(t, task, "factory-liaison/liaison-1-fx-liaison", p.ID)
	daemonShows(t, f, fb, tt.fake)

	if code := tt.run("factory", "talk", "PR-12345"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, tt.stderr)
	}
	if want := "you're in the pane of the liaison: herdr-core session magnum, space factory, tab PR-12345, pane fx-liaison; Herdr raised"; !strings.Contains(tt.stdout.String(), want) {
		t.Fatalf("stdout %q, want %q", tt.stdout.String(), want)
	}
	if len(tt.focused) != 0 || len(tt.fake.CallsWithPrefix("/bin/sh")) != 0 || !slices.Equal(raisedBy(tt.fake), []string{"Herdr"}) {
		t.Fatalf("herdr's focus %q, terminal %v, raised %q", tt.focused, tt.fake.CallsWithPrefix("/bin/sh"), raisedBy(tt.fake))
	}

	tt.stdout.Reset()
	daemonShows(t, struct{ terminal.Backend }{f}, fb, tt.fake)
	if code := tt.run("factory", "talk", "PR-12345"); code != 0 {
		t.Fatalf("no Focuser: exit %d, stderr %s", code, tt.stderr)
	}
	if want := "the liaison's pane is at herdr-core session magnum, space factory, tab PR-12345, pane fx-liaison " +
		"(not focused: herdr-core focuses no pane in this build; Herdr not raised: the pane is not focused; " +
		"open a Herdr app window on the core at /run/user/501/herdr-core/magnum.sock with HERDR_APP_HOME=/"; !strings.Contains(tt.stdout.String(), want) {
		t.Fatalf("no Focuser: stdout %q, want %q", tt.stdout.String(), want)
	}
	if !slices.Equal(raisedBy(tt.fake), []string{"Herdr"}) {
		t.Fatalf("no Focuser: raised %q, want the first talk's raise alone", raisedBy(tt.fake))
	}

	tt.stdout.Reset()
	cfg.Panes.Factory, cfg.Rex.Socket = terminal.BackendRex, "/tmp/magnum-rex.sock"
	rb := cfg.FactoryPanes()
	rf, rp := factoryFake(t, rb, "PR-12345", "fx-liaison")
	if rp.ID != p.ID {
		t.Fatalf("the Rex fake's pane %s, want the liaison's %s", rp.ID, p.ID)
	}
	daemonShows(t, rf, rb, tt.fake)
	if code := tt.run("factory", "talk", "PR-12345"); code != 0 {
		t.Fatalf("Rex: exit %d, stderr %s", code, tt.stderr)
	}
	if want := "Rex for Mac shows magnum's Rex server once you add it as a host by its socket /tmp/magnum-rex.sock\n" +
		"you're in the pane of the liaison: Rex session factory, window PR-12345, block fx-liaison; Rex raised\n"; !strings.HasSuffix(tt.stdout.String(), want) {
		t.Fatalf("Rex: stdout %q, want it to end %q", tt.stdout.String(), want)
	}
}

// The factory screen off herdr says how magnum's server gets into Rex for
// Mac once, on a line of its own above the first pane it shows (the screen
// draws the last line of an action's text, lastLine, which says where the
// pane is), never again while the screen runs; the factory talk command
// says it once.
func TestTheFactorysRexHintIsSaidOnce(t *testing.T) {
	storetest.Serial(t)
	at := newScreenActionsTest(t, 250, func(registry.Request) (string, string) {
		return registry.RequestDone, "the liaison of PR-12345 talks"
	})
	at.ctx.Config.Panes.Factory = terminal.BackendRex
	at.ctx.Config.Rex.Socket = "/tmp/magnum-rex.sock"
	fb := at.ctx.Config.FactoryPanes()
	ctx := t.Context()
	task, err := at.registry(t).CreateTask(ctx, registry.Task{JiraKey: "PR-12345", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskNeedsYou, Stage: "report"})
	if err != nil {
		t.Fatal(err)
	}
	f, p := factoryFake(t, fb, "PR-12345", "fx-liaison")
	seedLiaison(t, at.ctx.Layout, task, "factory-liaison/liaison-1-fx-liaison", p.ID)
	taskAgent(t, at.ctx.Layout.FactoryAgentsDB(), task, "fx-liaison", "factory-liaison", p.ID)
	at.act = newFactoryActions(at.ctx, at.src, nil)
	daemonShows(t, f, fb, at.fake)
	hint := "\nRex for Mac shows magnum's Rex server once you add it as a host by its socket /tmp/magnum-rex.sock\n"
	stepped := "you're in the pane of the liaison: Rex session factory, window PR-12345, block fx-liaison; Rex raised"

	res, err := at.act.Talk(ctx, task.ID)
	if err != nil || lastLine(res.Text) != stepped || !strings.HasSuffix(res.Text, hint+stepped) {
		t.Fatalf("talk: %+v, %v; want the hint, then the step on the last line %q", res, err, stepped)
	}
	for range 2 {
		res, err = at.act.Open(ctx, task.ID)
		if err != nil || !strings.HasSuffix(res.Text, "; Rex raised") || strings.Contains(res.Text, "as a host") {
			t.Fatalf("open after the hint: %+v, %v", res, err)
		}
	}
	at.act.hinted = false // a screen of its own, whose first action is o
	res, err = at.act.Open(ctx, task.ID)
	if line := lastLine(res.Text); err != nil || !strings.HasPrefix(line, "you're in the pane of the agent ") || !strings.HasSuffix(line, "; Rex raised") ||
		!strings.HasPrefix(res.Text, strings.TrimPrefix(hint, "\n")) {
		t.Fatalf("the first o: %+v, %v; want the hint, then the step on the last line", res, err)
	}
}

// The factory screen's o and T off herdr show the task's pane and the
// liaison's through the factory's backend and say where they are; herdr's
// focus and the terminal's reveal never run.
func TestTheScreensOpenAndTalkOffHerdrShowThePaneThroughItsBackend(t *testing.T) {
	storetest.Serial(t)
	at := newScreenActionsTest(t, 250, func(registry.Request) (string, string) {
		return registry.RequestDone, "the liaison of PR-12345 talks"
	})
	fb := factoryOffHerdr(at.ctx.Config)
	ctx := t.Context()
	task, err := at.registry(t).CreateTask(ctx, registry.Task{JiraKey: "PR-12345", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskNeedsYou, Stage: "report"})
	if err != nil {
		t.Fatal(err)
	}
	f, p := factoryFake(t, fb, "PR-12345", "fx-liaison")
	seedLiaison(t, at.ctx.Layout, task, "factory-liaison/liaison-1-fx-liaison", p.ID)
	_, cause, err := f.Open(ctx, terminal.GroupSpec{Label: "PR-12345 work", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Label(ctx, cause.ID, "fx-cause"); err != nil {
		t.Fatal(err)
	}
	taskAgent(t, at.ctx.Layout.FactoryAgentsDB(), task, "fx-cause", "factory-cause", cause.ID)
	at.act = newFactoryActions(at.ctx, at.src, nil)
	daemonShows(t, f, fb, at.fake)
	at.act.focusPane = func(context.Context, string) error { t.Error("herdr's focus off herdr"); return nil }
	at.act.revealSession = func(context.Context) (string, error) { t.Error("herdr's reveal off herdr"); return "", nil }

	res, err := at.act.Talk(ctx, task.ID)
	want := "\nyou're in the pane of the liaison: herdr-core session magnum, space factory, tab PR-12345, pane fx-liaison; Herdr raised"
	if err != nil || !strings.HasSuffix(res.Text, want) {
		t.Fatalf("talk: %+v, %v; want the text to end %q", res, err, want)
	}
	res, err = at.act.Open(ctx, task.ID)
	if err != nil || !strings.HasPrefix(res.Text, "you're in the pane of the agent finding the cause: ") ||
		!strings.Contains(res.Text, ": herdr-core session magnum, space factory, tab PR-12345 work, pane fx-cause; Herdr raised") {
		t.Fatalf("open: %+v, %v", res, err)
	}
	focused := slices.DeleteFunc(f.Calls(), func(c terminaltest.Call) bool { return c.Method != "Focus" })
	if len(focused) != 2 || focused[0].Target != p.ID || focused[1].Target != cause.ID {
		t.Fatalf("the backend focused %+v, want the liaison's pane, then the cause's", focused)
	}
	if !slices.Equal(raisedBy(at.fake), []string{"Herdr", "Herdr"}) {
		t.Fatalf("raised %q", raisedBy(at.fake))
	}
}

// taskAgent puts a live agent of task, role named name in pane, on the
// task's owner row in the factory's agents store at db (seeded already).
func taskAgent(t *testing.T, db string, task registry.Task, role, name, pane string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "factory:talkable", Owner: "factory", Name: "talkable", WatchOwner: "factory",
		Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	title := task.JiraKey
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "factory:task:" + strconv.FormatInt(task.ID, 10),
		Number: int(task.ID), URL: "file:///x", HeadSHA: "t1", Title: &title, GHState: store.GHOpen, InitialState: store.PRClaiming, Identity: "factory"})
	if err != nil {
		t.Fatal(err)
	}
	status := "blocked"
	if _, err := st.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: role, State: store.SessionLive, AgentStatus: &status,
		AgentName: &name, HerdrPaneID: &pane}); err != nil {
		t.Fatal(err)
	}
}

// The factory screen's o whose herdr focus fails says so, naming the herdr
// session its agents store records (a move's source, until the move is
// done), not the config's, and brings no terminal to the front.
func TestTheScreensOpenWhoseFocusFailsNamesTheRecordedHerdrSession(t *testing.T) {
	storetest.Serial(t)
	at := newScreenActionsTest(t, 250, nil)
	at.ctx.Config.Factory.HerdrSession = "factory"
	ctx := t.Context()
	task, err := at.registry(t).CreateTask(ctx, registry.Task{JiraKey: "PR-12371", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskActive, Stage: "investigate"})
	if err != nil {
		t.Fatal(err)
	}
	db := at.ctx.Layout.FactoryAgentsDB()
	storetest.Seed(t, db)
	taskAgent(t, db, task, "fx-cause", "factory-cause", "w1:p1")
	recordFactoryPanesIn(t, db, config.HerdrPanes(herdr.Session{Name: "factory-old", Socket: herdr.SessionSocket("factory-old")}))
	at.act = newFactoryActions(at.ctx, at.src, nil)
	at.act.focusPane = func(context.Context, string) error { return errors.New("pane factory-cause is not in the session") }
	at.act.revealSession = func(context.Context) (string, error) {
		t.Error("the terminal brought to the front after the focus failed")
		return "", nil
	}

	res, err := at.act.Open(ctx, task.ID)
	want := "focus the pane of the agent finding the cause in the factory-old herdr session: pane factory-cause is not in the session"
	if err == nil || err.Error() != want || res.Text != "" {
		t.Fatalf("open: %+v, %v; want the error %q", res, err, want)
	}
}

// recordFactoryPanesIn records b in the factory's agents store at db
// (seeded already) as where its panes are, as the factory daemon does.
func recordFactoryPanesIn(t *testing.T, db string, b terminal.Endpoint) {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := recordFactoryPanes(context.Background(), st, b); err != nil {
		t.Fatal(err)
	}
}

// While a move of the factory's panes waits, its agents run where its
// agents store records them, not where the config moves them to (S14's move
// parks them there first): `magnum factory talk` steps into the liaison in
// the recorded place, off herdr through its backend, and on herdr in the
// recorded herdr session.
func TestFactoryTalkDuringAMoveStepsIntoTheRecordedPlace(t *testing.T) {
	storetest.Serial(t)
	var got factory.TalkPayload
	tt := newFactoryTalkTest(t, talked(t, &got, "p1"))
	cfg := *tt.ctx.preset
	hc := factoryOffHerdr(&cfg)
	cfg.Panes.Factory = terminal.BackendHerdr // the config moves them back to herdr
	tt.ctx.preset = &cfg
	task := tt.task(t, "PR-12345", registry.TaskNeedsYou)
	f, p := factoryFake(t, hc, "PR-12345", "fx-liaison")
	tt.liaison(t, task, "factory-liaison/liaison-1-fx-liaison", p.ID)
	recordFactoryPanesIn(t, tt.ctx.Layout.FactoryAgentsDB(), hc)
	daemonShows(t, f, hc, tt.fake)

	if code := tt.run("factory", "talk", "PR-12345"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, tt.stderr)
	}
	if want := "you're in the pane of the liaison: herdr-core session magnum, space factory, tab PR-12345, pane fx-liaison"; !strings.Contains(tt.stdout.String(), want) {
		t.Fatalf("stdout %q, want the recorded place %q", tt.stdout.String(), want)
	}
	if len(tt.focused) != 0 {
		t.Fatalf("herdr focused %q while the agents run on herdr-core", tt.focused)
	}

	// The other way: recorded in herdr session old, moving to herdr-core.
	tt.stdout.Reset()
	cfg.Panes.Factory = terminal.BackendHerdrCore
	old := config.HerdrPanes(herdr.Session{Name: "old", Socket: "/run/herdr/old.sock"})
	recordFactoryPanesIn(t, tt.ctx.Layout.FactoryAgentsDB(), old)
	daemonSys.ShowPane = func(context.Context, *config.Config, terminal.Endpoint, string) (app.Shown, error) {
		t.Error("shown through herdr-core while the agents run in herdr session old")
		return app.Shown{}, nil
	}
	if code := tt.run("factory", "talk", "PR-12345"); code != 0 {
		t.Fatalf("herdr: exit %d, stderr %s", code, tt.stderr)
	}
	if !slices.Equal(tt.sockets, []string{"/run/herdr/old.sock"}) || !slices.Equal(tt.focused, []string{"factory-liaison/liaison-1-fx-liaison"}) {
		t.Fatalf("herdr focused %q on %q, want the liaison on the recorded session's socket", tt.focused, tt.sockets)
	}
	if calls := tt.fake.CallsWithPrefix("/bin/sh"); len(calls) != 1 || !strings.Contains(strings.Join(calls[0].Args, " "), "--session old") {
		t.Fatalf("the terminal %+v, want it on the recorded herdr session old", calls)
	}
}

// The factory screen's o and T, while a move waits, show the panes where
// the agents store records them: here herdr-core, while the config moves
// them to herdr; herdr's focus and the terminal's reveal never run.
func TestTheScreensOpenAndTalkDuringAMoveLookInTheRecordedPlace(t *testing.T) {
	storetest.Serial(t)
	at := newScreenActionsTest(t, 250, func(registry.Request) (string, string) {
		return registry.RequestDone, "the liaison of PR-12345 talks"
	})
	hc := factoryOffHerdr(at.ctx.Config)
	at.ctx.Config.Panes.Factory = terminal.BackendHerdr
	ctx := t.Context()
	task, err := at.registry(t).CreateTask(ctx, registry.Task{JiraKey: "PR-12345", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskNeedsYou, Stage: "report"})
	if err != nil {
		t.Fatal(err)
	}
	f, p := factoryFake(t, hc, "PR-12345", "fx-liaison")
	seedLiaison(t, at.ctx.Layout, task, "factory-liaison/liaison-1-fx-liaison", p.ID)
	recordFactoryPanesIn(t, at.ctx.Layout.FactoryAgentsDB(), hc)
	at.act = newFactoryActions(at.ctx, at.src, nil)
	daemonShows(t, f, hc, at.fake)
	at.act.focusPane = func(context.Context, string) error {
		t.Error("herdr's focus while the agents run on herdr-core")
		return nil
	}
	at.act.revealSession = func(context.Context) (string, error) {
		t.Error("herdr's reveal while the agents run on herdr-core")
		return "", nil
	}

	res, err := at.act.Talk(ctx, task.ID)
	want := "\nyou're in the pane of the liaison: herdr-core session magnum, space factory, tab PR-12345, pane fx-liaison; Herdr raised"
	if err != nil || !strings.HasSuffix(res.Text, want) {
		t.Fatalf("talk: %+v, %v; want the text to end %q", res, err, want)
	}
}

// `magnum open` of a PR the factory fixes, while a move waits, shows the
// fixer where the agents store records the factory's panes.
func TestOpenOfAFactoryPRDuringAMoveLooksInTheRecordedPlace(t *testing.T) {
	fo := newFactoryOpen(t, true)
	hc := factoryOffHerdr(fo.d.Cfg)
	fo.d.Cfg.Panes.Factory = terminal.BackendHerdr // the config moves them to herdr
	f, p := factoryFake(t, hc, "trial#5", "fx-fixer")
	as := fixerStore(t, fo.c.Layout)
	s := fixerPane(t, as, fo.w, config.FactoryFixerRole, store.SessionLive, herdr.StatusIdle)
	if err := as.UpdateSession(context.Background(), s.ID, func(u *store.SessionUpdate) {
		u.Set("agent_name", "fx-fix-trial-5")
		u.Set("herdr_pane_id", p.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := recordFactoryPanes(context.Background(), as, hc); err != nil {
		t.Fatal(err)
	}
	fo.run.Rules = append(fo.run.Rules, execx.Rule{Prefix: []string{"/usr/bin/open", "-a"}})
	fo.d.Show = func(ctx context.Context, on terminal.Endpoint, pane string, raise bool) (app.Shown, error) {
		if on != hc {
			t.Errorf("shown on %+v, want the recorded %+v", on, hc)
		}
		return showOn(ctx, fo.d.Cfg, on, f, fo.run, pane, raise)
	}
	if code := fo.cmd("open", shopRef); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fo.out.String(), fo.errb.String())
	}
	actContains(t, fo.out.String(), "zhuravel/trial#5 fx-fixer: focused fx-fix-trial-5 at herdr-core session magnum, space factory, tab trial#5, "+
		"pane fx-fixer")
	if len(fo.fake.focused) != 0 || len(fo.hd.focused) != 0 || len(fo.reveals) != 0 {
		t.Fatalf("herdr reached while the agents run on herdr-core: focused %v and %v, reveals %+v", fo.fake.focused, fo.hd.focused, fo.reveals)
	}
}

// While a move of the factory's panes from one herdr session to another
// waits, the factory screen's T steps into the liaison in the session the
// agents store records (old), not the config's: herdr's focus on that
// session's socket and the terminal revealed on it; a focus that fails
// names that session.
func TestTheScreensTalkDuringAHerdrMoveStepsIntoTheRecordedSession(t *testing.T) {
	storetest.Serial(t)
	at := newScreenActionsTest(t, 250, func(registry.Request) (string, string) {
		return registry.RequestDone, "the liaison of PR-12345 talks"
	})
	at.ctx.Config.Panes.Factory = terminal.BackendHerdr
	at.ctx.Config.Terminal.App, at.ctx.Config.Terminal.Launcher, at.ctx.Config.Terminal.Session = "custom", "myterm -e {herdr} {args}", "default"
	at.fake.Rules = append([]execx.Rule{{Prefix: []string{"/bin/sh"}}}, at.fake.Rules...)
	old := config.HerdrPanes(herdr.Session{Name: "old", Socket: "/run/herdr/old.sock"})
	if fs := at.ctx.Config.FactoryHerdr(); fs.Name == old.Name || fs.Socket == old.Socket {
		t.Fatalf("the config's factory session %+v is the recorded one", fs)
	}
	ctx := t.Context()
	task, err := at.registry(t).CreateTask(ctx, registry.Task{JiraKey: "PR-12345", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskNeedsYou, Stage: "report"})
	if err != nil {
		t.Fatal(err)
	}
	seedLiaison(t, at.ctx.Layout, task, "factory-liaison/liaison-1-fx-liaison", "p1")
	recordFactoryPanesIn(t, at.ctx.Layout.FactoryAgentsDB(), old)
	var sockets, focused []string
	var focusErr error
	daemonSys.FocusAgent = func(_ context.Context, socket, target string) error {
		sockets, focused = append(sockets, socket), append(focused, target)
		return focusErr
	}
	at.act = newFactoryActions(at.ctx, at.src, nil)

	if _, err := at.act.Talk(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sockets, []string{old.Socket}) || !slices.Equal(focused, []string{"factory-liaison/liaison-1-fx-liaison"}) {
		t.Fatalf("herdr focused %q on %q, want the liaison on the recorded session's socket", focused, sockets)
	}
	if calls := at.fake.CallsWithPrefix("/bin/sh"); len(calls) != 1 || !strings.Contains(strings.Join(calls[0].Args, " "), "--session old") {
		t.Fatalf("the terminal %+v, want it on the recorded herdr session old", calls)
	}

	focusErr = errors.New("no agent")
	res, err := at.act.Talk(ctx, task.ID)
	if err != nil || !strings.Contains(res.Text, "could not focus the liaison's pane in the old herdr session") {
		t.Fatalf("talk with a focus that fails: %+v, %v; want the recorded session named", res, err)
	}
}

// `magnum open` of a PR the factory fixes, while a move of the factory's
// panes from one herdr session to another waits, focuses the fixer in the
// session the agents store records and reveals that session, not the
// config's.
func TestOpenOfAFactoryPRDuringAHerdrMoveFocusesTheRecordedSession(t *testing.T) {
	fo := newFactoryOpen(t, true)
	old := herdr.Session{Name: "fx-old", Socket: filepath.Join(fo.home, "fx-old.sock")}
	as := fixerStore(t, fo.c.Layout)
	namedPane(t, as, fixerPane(t, as, fo.w, config.FactoryFixerRole, store.SessionLive, herdr.StatusIdle), "fx-fix-trial-5")
	if err := recordFactoryPanes(context.Background(), as, config.HerdrPanes(old)); err != nil {
		t.Fatal(err)
	}
	if code := fo.cmd("open", shopRef); code != 0 {
		t.Fatalf("exit %d: %s%s", code, fo.out.String(), fo.errb.String())
	}
	if len(fo.sessions) != 1 || fo.sessions[0] != old {
		t.Fatalf("the focus went through %+v, want the recorded session %+v", fo.sessions, old)
	}
	if !slices.Equal(fo.fake.focused, []string{"fx-fix-trial-5"}) || len(fo.hd.focused) != 0 || len(fo.reveals) != 1 ||
		fo.reveals[0].Session != old.Name {
		t.Fatalf("focused %v and %v, reveals %+v; want the fixer focused and the recorded session revealed", fo.fake.focused,
			fo.hd.focused, fo.reveals)
	}
	actContains(t, fo.out.String(), "in the factory's herdr session fx-old")
}
