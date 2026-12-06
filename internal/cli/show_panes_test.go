package cli

import (
	"context"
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
// it is, brings no app to the front and gives the command that opens
// magnum's Herdr window, and the command exits 0.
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
		"open magnum's Herdr window with: open -n -a /Applications/Herdr.app --env HC_SESSION=magnum --env HERDR_APP_HOME=/"; !strings.Contains(tt.stdout.String(), want) {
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
	if want := "you're in the pane of the liaison: Rex session factory, window PR-12345, block fx-liaison; Rex raised\n" +
		"Rex for Mac shows magnum's Rex server once you add it as a host by its socket /tmp/magnum-rex.sock\n"; !strings.HasSuffix(tt.stdout.String(), want) {
		t.Fatalf("Rex: stdout %q, want it to end %q", tt.stdout.String(), want)
	}
}

// The factory screen off herdr says how magnum's server gets into Rex for
// Mac once, on a line of its own under the first pane it shows, never
// again while the screen runs; the factory talk command says it once.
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
	hint := "\nRex for Mac shows magnum's Rex server once you add it as a host by its socket /tmp/magnum-rex.sock"

	res, err := at.act.Talk(ctx, task.ID)
	if err != nil || !strings.HasSuffix(res.Text, "; Rex raised"+hint) {
		t.Fatalf("talk: %+v, %v; want the line, then the hint", res, err)
	}
	for range 2 {
		res, err = at.act.Open(ctx, task.ID)
		if err != nil || !strings.HasSuffix(res.Text, "; Rex raised") || strings.Contains(res.Text, "as a host") {
			t.Fatalf("open after the hint: %+v, %v", res, err)
		}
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
