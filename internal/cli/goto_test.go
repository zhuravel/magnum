package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/screens"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
	"github.com/zhuravel/magnum/internal/tui"
)

// gotoBin is the binary goto runs a new screen with, and `magnum needs
// --json` names in its items' goto, in these tests.
const gotoBin = "/opt/magnum/bin/magnum"

// gotoEnv is the act harness for `magnum goto`: the factory daemon of pid
// needsPID lists task 7's questions and its fix lane's call on
// talkable/talkable#11960; a running screen's pane is shown through a fake
// that says where it is (a herdr pane through the real refusal), and a new
// screen opens in magnum's panes, a fake backend (tb).
type gotoEnv struct {
	*actHarness
	tb      *terminaltest.Fake
	shown   []screens.Pane
	showErr error
	// envs is the environment of each tab goto opened; with starts, a
	// screen goto types in a tab records itself there, as the real one does
	// once it runs (pid 901 on).
	envs    []map[string]string
	starts  bool
	started []int
}

// gotoTB is magnum's panes as goto drives them: the fake, which keeps the
// environment of each tab goto opens and, with starts, has the screen goto
// types record itself.
type gotoTB struct {
	*terminaltest.Fake
	e *gotoEnv
}

func (b gotoTB) Open(ctx context.Context, g terminal.GroupSpec) (terminal.Group, terminal.Pane, error) {
	b.e.envs = append(b.e.envs, g.Env)
	return b.Fake.Open(ctx, g)
}

func (b gotoTB) Run(ctx context.Context, pane, line string) error {
	if err := b.Fake.Run(ctx, pane, line); err != nil || !b.e.starts {
		return err
	}
	kind := screens.KindBoard
	if strings.Contains(line, " factory --goto ") {
		kind = screens.KindFactory
	}
	ep := b.Endpoint()
	pid := 901 + len(b.e.started)
	b.e.started = append(b.e.started, pid)
	env := b.e.envs[len(b.e.envs)-1]
	b.e.record(screens.Record{Kind: kind, PID: pid, Started: time.Now().UTC(), ByGoto: env[screens.EnvOpenedBy] == screens.OpenedByGoto,
		Pane: &screens.Pane{Backend: ep.BackendName(), ID: pane, Socket: ep.Socket}})
	return nil
}

func newGotoEnv(t *testing.T, factoryItems ...factory.NeedItem) *gotoEnv {
	t.Helper()
	h := newActHarness(t)
	e := &gotoEnv{actHarness: h, tb: terminaltest.NewFake(terminal.Endpoint{}, terminal.Traits{})}
	oldSelf, oldShow, oldTerm, oldWait := gotoSelf, gotoShowScreen, gotoTerminal, gotoOpenWait
	t.Cleanup(func() { gotoSelf, gotoShowScreen, gotoTerminal, gotoOpenWait = oldSelf, oldShow, oldTerm, oldWait })
	gotoSelf = func() (string, error) { return gotoBin, nil }
	gotoShowScreen = func(ctx context.Context, d *actDeps, p screens.Pane) (app.Shown, error) {
		e.shown = append(e.shown, p)
		if p.Backend == screens.BackendHerdr {
			return showScreenPane(ctx, d, p)
		}
		if e.showErr != nil {
			return app.Shown{}, e.showErr
		}
		return app.Shown{Where: terminal.Location{Backend: p.Backend, Server: "default", Place: "main", Group: "t3", Pane: p.ID},
			Focused: true, Raised: "Herdr"}, nil
	}
	gotoTerminal = func(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		if b != h.d.Binding {
			t.Errorf("a new screen opens on %+v, want magnum's panes %+v", b, h.d.Binding)
		}
		return gotoTB{Fake: e.tb, e: e}, nil
	}
	// A screen goto types records itself at once here, or never.
	gotoOpenWait = 0
	controlSys.FactoryAlive = func(paths.Layout) int { return needsPID } // newActHarness restores controlSys
	// Home reads in full: no own PR of yours waits.
	withStatusMagnum(t, ownOnlyMagnum{})
	now := time.Now().UTC().Truncate(time.Second)
	if factoryItems == nil {
		factoryItems = []factory.NeedItem{
			{Key: "7", Kind: factory.NeedTask, Line: "PR-12345 questions", Wait: "questions", Words: "PR-12345: you: 2 questions before coding",
				Repo: "talkable/talkable", Task: 7, Since: now.Add(-5 * time.Hour)},
			{Key: "talkable/talkable#11960", Kind: factory.NeedPR, Line: "talkable/talkable#11960 your call", Wait: "your call",
				Words: "talkable/talkable#11960 needs you: fix: 1 finding needs your call", Repo: "talkable/talkable", PR: 11960,
				Since: now.Add(-2 * time.Hour)},
		}
	}
	b, err := json.Marshal(factory.NeedsRecord{PID: needsPID, At: now, Items: factoryItems})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(h.d.Layout.FactoryNeeds(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

// running records a screen of kind that runs as pid, started at started
// (and focused at focused, when not zero) in pane p (nil: none).
func (e *gotoEnv) running(kind string, pid int, started, focused time.Time, p *screens.Pane) {
	e.t.Helper()
	e.record(screens.Record{Kind: kind, PID: pid, Started: started, Focused: focused, Pane: p})
}

// record records the screen r that runs, its start the process table's.
func (e *gotoEnv) record(r screens.Record) {
	e.t.Helper()
	r.Start = "start of " + r.Kind + " " + r.Started.Format(time.RFC3339Nano)
	testScreenStarts.Store(r.PID, r.Start)
	e.t.Cleanup(func() { testScreenStarts.Delete(r.PID) })
	if err := screens.Save(e.d.Layout.Screens(), r); err != nil {
		e.t.Error(err)
	}
}

// line is what goto said: its one line on stderr, which goto.log keeps too.
func (e *gotoEnv) line() string {
	e.t.Helper()
	got := strings.TrimSpace(e.errb.String())
	if strings.Count(got, "\n") != 0 || !strings.HasPrefix(got, "magnum goto: ") {
		e.t.Fatalf("goto said %q, want one line", got)
	}
	log, err := os.ReadFile(filepath.Join(e.d.Layout.Logs(), "goto.log"))
	if err != nil || !strings.Contains(string(log), got) {
		e.t.Fatalf("goto.log = %q (%v), want the line %q", log, err, got)
	}
	return got
}

// gotoRequest is the request of the screen of pid; ok is false for none.
func (e *gotoEnv) request(pid int) (screens.Goto, bool) {
	e.t.Helper()
	g, ok, err := screens.TakeGoto(e.d.Layout.Screens(), pid)
	if err != nil {
		e.t.Fatal(err)
	}
	return g, ok
}

// opened is what goto typed in magnum's panes: the label of each tab it
// opened and what it typed there.
func (e *gotoEnv) opened() (labels, typed []string) {
	for _, c := range e.tb.Calls() {
		if c.Method == "Open" {
			labels = append(labels, c.Args[0])
		}
	}
	for _, p := range []string{"p1", "p2"} {
		if _, err := e.tb.Get(context.Background(), p); err == nil {
			typed = append(typed, e.tb.Typed(p)...)
		}
	}
	return labels, typed
}

// A task's questions are acted on in the factory screen: the one that runs
// and you focused last is shown where it runs (here a herdr-core pane of
// yours) and left a request it takes within a second; a record whose
// process ended, or whose pid another process took since, is removed.
func TestGotoShowsAFactoryWaitOnTheFactoryScreenThatRuns(t *testing.T) {
	e := newGotoEnv(t)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	pane := &screens.Pane{Backend: screens.BackendHerdrCore, ID: "t12", Socket: "/s/default.sock"}
	e.running(screens.KindFactory, 501, at, at.Add(time.Hour), pane)
	e.running(screens.KindFactory, 502, at.Add(time.Minute), time.Time{}, &screens.Pane{Backend: screens.BackendHerdrCore, ID: "t14", Socket: "/s/default.sock"})
	e.running(screens.KindBoard, 503, at.Add(2*time.Minute), at.Add(2*time.Hour), &screens.Pane{Backend: screens.BackendHerdrCore, ID: "t2", Socket: "/s/default.sock"})
	dir := e.d.Layout.Screens()
	if err := screens.Save(dir, screens.Record{Kind: screens.KindFactory, PID: 504, Start: "ended", Started: at.Add(3 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	e.running(screens.KindFactory, 505, at.Add(4*time.Minute), at.Add(3*time.Hour), pane)
	testScreenStarts.Store(505, "another process's") // the pid was taken since

	if code := e.cmd("goto", "7"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if len(e.shown) != 1 || e.shown[0] != *pane {
		t.Fatalf("shown %+v, want the pane of the factory screen you focused last", e.shown)
	}
	if g, ok := e.request(501); !ok || g.Key != "7" || g.Task != 7 || g.Repo != "talkable/talkable" || g.At.IsZero() {
		t.Fatalf("the screen's request %+v %v, want task 7's wait", g, ok)
	}
	want := "magnum goto: PR-12345 questions: the factory screen shows it at herdr-core session default, space main, tab t3, pane t12; Herdr raised"
	if got := e.line(); got != want {
		t.Fatalf("goto said %q, want %q", got, want)
	}
	recs, err := screens.List(dir)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, r := range recs {
		pids = append(pids, r.PID)
	}
	if !slices.Equal(pids, []int{501, 502, 503}) {
		t.Fatalf("records of %v, want the ended and the taken pid's removed", pids)
	}
	if labels, _ := e.opened(); len(labels) != 0 || len(e.hd.focused) != 0 || len(e.reveals) != 0 {
		t.Fatalf("opened %v, focused %v, revealed %v: want the running screen alone", labels, e.hd.focused, e.reveals)
	}
}

// With no factory screen of yours running, goto opens one on the wait in a
// tab of its own in magnum's panes (herdr-core here) and shows it there as
// `magnum open` shows a pane; a fixer's call is the factory screen's.
func TestGotoOpensAScreenInMagnumsPanesWhenNoneRuns(t *testing.T) {
	e := newGotoEnv(t)
	b := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: filepath.Join(e.home, "herdr-core", "magnum", "magnum.sock")}
	e.d.Binding = b
	e.tb = terminaltest.NewFake(b, terminal.Traits{})
	e.run.Rules = append(e.run.Rules, execx.Rule{Prefix: []string{"/usr/bin/open", "-a"}})
	e.d.Show = func(ctx context.Context, on terminal.Endpoint, pane string, raise bool) (app.Shown, error) {
		return showOn(ctx, e.d.Cfg, on, e.tb, e.run, pane, raise)
	}

	if code := e.cmd("goto", "talkable/talkable#11960"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	labels, typed := e.opened()
	if !slices.Equal(labels, []string{"magnum-factory"}) || !slices.Equal(typed, []string{"run:" + gotoBin + " factory --goto 'talkable/talkable#11960'"}) {
		t.Fatalf("opened %v and typed %q, want the factory screen on the call in a tab of its own", labels, typed)
	}
	if got := fakeFocused(e.tb); !slices.Equal(got, []string{"p1"}) || !slices.Equal(raisedApps(e.actHarness), []string{"Herdr"}) {
		t.Fatalf("focused %v, raised %v: want the new screen shown", got, raisedApps(e.actHarness))
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#11960 your call: opened the factory screen at herdr-core session magnum, space reviews") {
		t.Fatalf("goto said %q", got)
	}
}

// herdr focuses agents only, so a screen that runs in a herdr pane cannot
// be shown: goto opens a new one in magnum's herdr session, reveals it, and
// says why.
func TestGotoOnHerdrOpensANewScreenAndSaysWhy(t *testing.T) {
	e := newGotoEnv(t)
	e.running(screens.KindFactory, 501, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), time.Time{},
		&screens.Pane{Backend: screens.BackendHerdr, ID: "w1:p2", Socket: "/s/herdr.sock"})

	if code := e.cmd("goto", "7"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if _, ok := e.request(501); ok {
		t.Fatal("a screen that was not shown got the request")
	}
	if labels, typed := e.opened(); !slices.Equal(labels, []string{"magnum-factory"}) || len(typed) != 1 || len(e.reveals) != 1 {
		t.Fatalf("opened %v, typed %q, revealed %v: want a new factory screen revealed", labels, typed, e.reveals)
	}
	if got := e.line(); !strings.Contains(got, "opened the factory screen in a tab of herdr") ||
		!strings.HasSuffix(got, "(the factory screen that runs as pid 501 was not shown: herdr focuses agents only, not the pane of a screen)") {
		t.Fatalf("goto said %q", got)
	}
}

// A PR that needs attention with no live agent pane (its sessions parked)
// is acted on in the PR board: the board that runs selects it, and nothing
// is restored (a click never claims a slot).
func TestGotoSelectsThePROnTheBoardAndNeverRestoresAParkedOne(t *testing.T) {
	e := newGotoEnv(t)
	pr := e.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	e.session(pr.ID, "codex-judge", store.SessionParked, "mg-talkable-5-judge", "w1:p1", "w1")
	pane := &screens.Pane{Backend: screens.BackendRex, ID: "block:1", Socket: "/s/rex.sock", Session: "session:1"}
	e.running(screens.KindBoard, 601, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), time.Time{}, pane)

	if code := e.cmd("goto", "talkable/talkable#5"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if g, ok := e.request(601); !ok || g.Key != "talkable/talkable#5" || g.Repo != "talkable/talkable" || g.PR != 5 {
		t.Fatalf("the board's request %+v %v, want the PR", g, ok)
	}
	if reqs, err := e.st.PendingRequests(e.ctx, 10); err != nil || len(reqs) != 0 || len(e.hd.focused) != 0 {
		t.Fatalf("requests %+v (%v), focused %v: want nothing restored", reqs, err, e.hd.focused)
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#5 needs you: its judge posted no review: the PR board shows it at ") {
		t.Fatalf("goto said %q", got)
	}
}

// An agent of the wait's PR blocked on a dialog is where you act: its pane
// is focused as `magnum attention` focuses it, and no screen is touched.
func TestGotoFocusesTheAgentBlockedOnADialog(t *testing.T) {
	e := newGotoEnv(t)
	pr := e.seedPR("talkable/talkable", 6, store.PRNeedsAttention)
	e.session(pr.ID, "codex-judge", store.SessionLive, "mg-talkable-6-judge", "w1:p1", "w1")
	e.hd.snap = herdr.Snapshot{Agents: []herdr.AgentInfo{{Name: "mg-talkable-6-judge", PaneID: "w1:p1", AgentStatus: herdr.StatusBlocked}}}
	e.running(screens.KindBoard, 601, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), time.Time{},
		&screens.Pane{Backend: screens.BackendHerdrCore, ID: "t2", Socket: "/s/default.sock"})

	if code := e.cmd("goto", "talkable/talkable#6"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if !slices.Equal(e.hd.focused, []string{"mg-talkable-6-judge"}) || len(e.reveals) != 1 {
		t.Fatalf("focused %v, revealed %v: want the blocked agent", e.hd.focused, e.reveals)
	}
	if _, ok := e.request(601); ok || len(e.shown) != 0 {
		t.Fatalf("the board was shown (%v) or asked: want the agent's pane alone", e.shown)
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#6 needs you: its judge posted no review: talkable#6 codex-judge (blocked): focused mg-talkable-6-judge") {
		t.Fatalf("goto said %q", got)
	}
}

// Your own PR that needs attention is the review daemon's attention
// whatever words the list gives it: home's general words of the PR ("needs
// attention: fix") give way to the kind's, and goto focuses its judge's
// live pane, as for any PR that needs attention, by the item's cause.
func TestGotoFocusesTheJudgeOfYourOwnPRThatNeedsAttentionInHomesWords(t *testing.T) {
	e := newGotoEnv(t)
	pr := e.seedPR("talkable/talkable", 8, store.PRNeedsAttention)
	e.session(pr.ID, "codex-judge", store.SessionLive, "mg-talkable-8-judge", "w1:p1", "w1")
	if err := e.st.SetKV(e.ctx, engine.KVPRAttention(pr.ID), "fix"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdatePR(e.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("last_error", "fix: 2 findings need you") }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{{Ref: factory.PRRef{Repo: "talkable/talkable", Number: 8}, ID: pr.ID,
		Title: "Coupon rounding", Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, State: store.PRNeedsAttention,
		Attention: "fix", AttentionMsg: "fix: 2 findings need you", AttentionSince: now.Add(-2 * time.Hour), AuthorLogin: "zhuravel",
		Head: strings.Repeat("a1", 20), UpdatedAt: now.Add(-time.Hour)}}})

	if code := e.cmd("goto", "talkable/talkable#8"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if !slices.Equal(e.hd.focused, []string{"mg-talkable-8-judge"}) {
		t.Fatalf("focused %v, want the judge's pane of your PR that needs attention", e.hd.focused)
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#8 needs you: its fixer waits for you: ") ||
		!strings.Contains(got, "focused mg-talkable-8-judge") {
		t.Fatalf("goto said %q, want the attention's words and the judge's pane", got)
	}
}

// A wait that is gone (answered since the alert) says so and still opens
// the screen where it lived: a task's the factory screen, a PR's the board.
// While the factory daemon does not run, its list is not read, and a
// task's wait may still be there.
func TestGotoOfAWaitThatIsGoneSaysSoAndOpensItsScreen(t *testing.T) {
	e := newGotoEnv(t)
	if code := e.cmd("goto", "99"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: 99 no longer waits on you; opened the factory screen") {
		t.Fatalf("goto said %q", got)
	}
	e.errb.Reset()
	if code := e.cmd("goto", "talkable/talkable#77"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#77 no longer waits on you; opened the PR board") {
		t.Fatalf("goto said %q", got)
	}
	labels, typed := e.opened()
	if !slices.Equal(labels, []string{"magnum-factory", "magnum-tui"}) ||
		!slices.Equal(typed, []string{"run:" + gotoBin + " factory --goto 99", "run:" + gotoBin + " tui --goto 'talkable/talkable#77'"}) {
		t.Fatalf("opened %v, typed %q", labels, typed)
	}
	controlSys.FactoryAlive = func(paths.Layout) int { return 0 }
	e.errb.Reset()
	if code := e.cmd("goto", "7"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.errb.String())
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: 7 may still wait on you (the factory daemon does not run, so its list was not read); opened") {
		t.Fatalf("goto said %q", got)
	}
}

// A key that names nothing and a task's number that names two waits (its
// two PRs') each say so in their line, exit 0 and open nothing; with no
// key at all (no click runs it so) the command prints its usage.
func TestGotoOfAKeyThatNamesNothingSaysSo(t *testing.T) {
	now := time.Now().UTC()
	e := newGotoEnv(t,
		factory.NeedItem{Key: "talkable/talkable#11960 your call", Kind: factory.NeedPR, Line: "talkable/talkable#11960 your call", Wait: "your call",
			Repo: "talkable/talkable", PR: 11960, Task: 9, Since: now.Add(-time.Hour)},
		factory.NeedItem{Key: "talkable/talkable#11961 your call", Kind: factory.NeedPR, Line: "talkable/talkable#11961 your call", Wait: "your call",
			Repo: "talkable/talkable", PR: 11961, Task: 9, Since: now.Add(-2 * time.Hour)})
	if code := e.cmd("goto"); code != 2 || !strings.Contains(e.errb.String(), "usage: magnum goto <key>") {
		t.Fatalf("no key: exit %d, %q", code, e.errb.String())
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"hello"}, "magnum goto: hello names nothing that waits on you (`magnum needs` lists what does)"},
		{[]string{"9"}, "magnum goto: 9 names 2 waits on you (talkable/talkable#11961 your call, " +
			"talkable/talkable#11960 your call): `magnum goto` one of them by its key"},
	} {
		e.errb.Reset()
		if code := e.cmd("goto", tc.args...); code != 0 {
			t.Fatalf("%v: exit %d", tc.args, code)
		}
		if got := e.line(); got != tc.want {
			t.Errorf("%v: goto said %q, want %q", tc.args, got, tc.want)
		}
	}
	if labels, _ := e.opened(); len(labels) != 0 {
		t.Fatalf("opened %v, want nothing", labels)
	}
}

// The factory screen writes its record while it runs, its pane as its
// environment names it and whether goto opened it (the environment of the
// tab goto opens), keeps the time its terminal gained the focus,
// takes goto's request once (a stale one never), opens on --goto's wait,
// and removes its record when it ends.
func TestTheFactoryScreenTakesTheRequestsOfGoto(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	t.Setenv("HC_TERMINAL_ID", "t12")
	t.Setenv("HC_TERMINAL_SOCKET", "/s/default.sock")
	t.Setenv("MAGNUM_SCREEN_OPENED_BY", "goto")
	dir := dt.ctx.Layout.Screens()
	onScreen(t)
	var opts tui.FactoryOptions
	old := tuiFactory
	t.Cleanup(func() { tuiFactory = old })
	tuiFactory = func(_ context.Context, _ tui.FactorySource, _ tui.FactoryActions, o tui.FactoryOptions) error {
		opts = o
		recs, err := screens.List(dir)
		if err != nil || len(recs) != 1 || recs[0].Kind != screens.KindFactory || recs[0].PID != os.Getpid() || recs[0].Start != testOwnStart ||
			recs[0].Pane == nil || *recs[0].Pane != (screens.Pane{Backend: "herdr-core", ID: "t12", Socket: "/s/default.sock"}) ||
			!recs[0].ByGoto || recs[0].Scope != nil {
			t.Errorf("records while the screen runs: %+v (%v)", recs, err)
		}
		if o.Goto == nil || o.Focused == nil {
			t.Fatal("the screen takes no request")
		}
		if _, ok := o.Goto(); ok {
			t.Error("a request with none written")
		}
		asked := time.Now().UTC().Truncate(time.Second)
		if err := screens.SaveGoto(dir, os.Getpid(), screens.Goto{Key: "7", Task: 7, At: asked}); err != nil {
			t.Fatal(err)
		}
		if r, ok := o.Goto(); !ok || r.Item.Key != "7" || r.Item.Task != 7 || !r.At.Equal(asked) {
			t.Errorf("the request taken: %+v %v, want task 7's of %v", r, ok, asked)
		}
		if _, ok := o.Goto(); ok {
			t.Error("a request taken twice")
		}
		if err := screens.SaveGoto(dir, os.Getpid(), screens.Goto{Key: "7", At: time.Now().Add(-2 * gotoKeep)}); err != nil {
			t.Fatal(err)
		}
		if _, ok := o.Goto(); ok {
			t.Error("a stale request taken")
		}
		at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		o.Focused(true, at)
		if recs, _ := screens.List(dir); len(recs) != 1 || !recs[0].Focused.Equal(at) {
			t.Errorf("the record after the focus: %+v", recs)
		}
		return nil
	}
	if code := dt.run("factory", "--goto", "talkable/talkable#11960 QA on void"); code != 0 {
		t.Fatalf("exit %d: %s", code, dt.stderr)
	}
	if f := opts.GotoFirst; f == nil || f.Key != "talkable/talkable#11960 QA on void" || f.Repo != "talkable/talkable" || f.PR != 11960 {
		t.Fatalf("--goto's wait %+v", f)
	}
	if recs, _ := screens.List(dir); len(recs) != 0 {
		t.Fatalf("records after the screen ended: %+v", recs)
	}
}

// The PR board writes its record while it runs (the dashboard behind tab
// takes no request), with the scope its flags narrow it to, and opens on
// --goto's PR the first time alone.
func TestTheBoardTakesTheRequestsOfGoto(t *testing.T) {
	f := newInspFixture(t)
	onScreen(t)
	dir := f.Ctx.Layout.Screens()
	oldDash, oldBoard := tuiDashboard, tuiPRBoard
	t.Cleanup(func() { tuiDashboard, tuiPRBoard = oldDash, oldBoard })
	var firsts []*needyou.Item
	tuiDashboard = func(context.Context, tui.DashboardSource, tui.DashboardActions, tui.DashboardOptions) error {
		if recs, _ := screens.List(dir); len(recs) != 0 {
			t.Errorf("records behind tab: %+v", recs)
		}
		return tui.ErrSwitchToBoard
	}
	tuiPRBoard = func(_ context.Context, _ tui.PRBoardSource, _ tui.DashboardActions, o tui.PRBoardOptions) error {
		firsts = append(firsts, o.GotoFirst)
		recs, _ := screens.List(dir)
		if len(recs) != 1 || recs[0].Kind != screens.KindBoard || o.Goto == nil || o.Focused == nil || recs[0].ByGoto ||
			recs[0].Scope == nil || *recs[0].Scope != (screens.Scope{Repo: "talkable/talkable", NeedsMe: true, Limit: 30}) {
			t.Errorf("records while the board runs: %+v", recs)
		}
		if len(firsts) == 1 {
			return tui.ErrSwitchToDashboard
		}
		return nil
	}
	if code := f.run("tui", "--repo", "talkable/talkable", "--needs-me", "--limit", "30", "--goto", "talkable/talkable#5"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	if len(firsts) != 2 || firsts[0] == nil || firsts[0].Repo != "talkable/talkable" || firsts[0].PR != 5 || firsts[1] != nil {
		t.Fatalf("--goto's waits per board %+v, want the first board's alone", firsts)
	}
	if recs, _ := screens.List(dir); len(recs) != 0 {
		t.Fatalf("records after the board ended: %+v", recs)
	}
}

// A PR's waits are one item of what waits on you, under the key of one of
// them: its PR's key and the key of each of its waits show that item, its
// card on the factory screen. Before the waits of one PR were one item,
// the key of the one not leading it said that it no longer waited.
func TestGotoShowsThePRsOneItemByTheKeyOfAnyOfItsWaits(t *testing.T) {
	now := time.Now().UTC()
	e := newGotoEnv(t,
		factory.NeedItem{Key: "talkable/talkable#11960 QA on void", Kind: factory.NeedPR, Line: "talkable/talkable#11960 QA on void", Wait: "QA",
			Repo: "talkable/talkable", PR: 11960, Since: now.Add(-time.Hour)},
		factory.NeedItem{Key: "talkable/talkable#11960 QA on bart", Kind: factory.NeedPR, Line: "talkable/talkable#11960 QA on bart", Wait: "QA",
			Repo: "talkable/talkable", PR: 11960, Since: now.Add(-2 * time.Hour)})
	for _, key := range []string{"talkable/talkable#11960", "talkable/talkable#11960 QA on bart", "talkable/talkable#11960 QA on void"} {
		e.errb.Reset()
		if code := e.cmd("goto", key); code != 0 {
			t.Fatalf("%s: exit %d", key, code)
		}
		if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#11960 QA on void QA (qa), QA (qa): ") ||
			strings.Contains(got, "no longer waits") || strings.Contains(got, "names 2 waits") {
			t.Errorf("%s: goto said %q, want the PR's one item shown", key, got)
		}
	}
}

// The key of a wait that is gone says so even while its PR still waits on
// you for something else: the PR's item names its waits' keys, and a
// whole key matches only those. The PR's key alone still names the item.
// Before, a click on the toast of a staging QA you had accepted showed the
// PR's approval and never said that the QA no longer waited.
func TestGotoOfAGoneWaitOfAPRThatStillWaitsSaysItIsGone(t *testing.T) {
	now := time.Now().UTC()
	e := newGotoEnv(t, factory.NeedItem{Key: "talkable/talkable#11960 your call", Kind: factory.NeedPR, Line: "talkable/talkable#11960 your call",
		Wait: "your call", Repo: "talkable/talkable", PR: 11960, Since: now.Add(-time.Hour)})
	if code := e.cmd("goto", "talkable/talkable#11960 QA on void"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#11960 QA on void no longer waits on you; ") {
		t.Errorf("goto said %q, want that the QA no longer waits", got)
	}
	e.errb.Reset()
	if code := e.cmd("goto", "talkable/talkable#11960"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: talkable/talkable#11960 your call: ") {
		t.Errorf("goto of the PR's key said %q, want its item", got)
	}
}

// When the factory's home was not read in full, a wait goto does not find
// may still be there, and its line says so, as every surface says what it
// did not read. Before, it said that the wait no longer waited.
func TestGotoSaysAWaitMayStillWaitWhenHomeWasNotRead(t *testing.T) {
	e := newGotoEnv(t)
	withStatusMagnum(t, ownFailsMagnum{})
	if code := e.cmd("goto", "talkable/talkable#11960 QA on void"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := "magnum goto: talkable/talkable#11960 QA on void may still wait on you (the factory's home was not read in full: its tasks or your own PRs); "
	if got := e.line(); !strings.HasPrefix(got, want) {
		t.Errorf("goto said %q, want %q…", got, want)
	}
}

// A wait only the factory's home lists (your own PR whose merge is yours,
// which magnum's registry tells and no daemon's list names) is one goto
// finds and shows.
func TestGotoShowsAWaitOnlyHomeLists(t *testing.T) {
	e := newGotoEnv(t)
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{mergeIsYours(time.Now())}})
	if code := e.cmd("goto", "example/widget#12"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := e.line(); !strings.HasPrefix(got, "magnum goto: example/widget#12 approved, merge is yours: ") {
		t.Errorf("goto said %q, want your PR's wait shown", got)
	}
}

// Home's wait of your own PR that is the factory's (its staging QA, what
// its fix lane left you: needyou.Item.From) is acted on in the factory
// screen, as the factory daemon's own item of it is, while magnum's
// registry's waits of a PR are the PR board's. Before, an item of the
// review side went to the board whatever its lane.
func TestGotoSendsHomesFactoryWaitOfYourPRToTheFactoryScreen(t *testing.T) {
	cfg := config.Defaults()
	pr := needyou.Item{Key: "example/shop#7", Kind: needyou.KindPR, Repo: "example/shop", PR: 7, Daemon: needyou.DaemonReview}
	for lane, want := range map[string]string{"qa": screens.KindFactory, "fix": screens.KindFactory, "": screens.KindBoard} {
		it := pr
		it.From = lane
		if got := gotoKind(cfg, it, true, nil); got != want {
			t.Errorf("lane %q: %s, want %s", lane, got, want)
		}
	}
}

// A screen's --goto takes a task's number, a PR's key with or without what
// of it waits, and any other key alone.
func TestGotoItemReadsTheKeysShape(t *testing.T) {
	for key, want := range map[string]needyou.Item{
		"13":                        {Key: "13", Task: 13},
		"example/shop#7":            {Key: "example/shop#7", Repo: "example/shop", PR: 7},
		"example/shop#7 QA on void": {Key: "example/shop#7 QA on void", Repo: "example/shop", PR: 7},
		"factory:disk":              {Key: "factory:disk"},
		"shop#7":                    {Key: "shop#7"},
		"example/shop#x":            {Key: "example/shop#x"},
	} {
		if got := gotoItem(key); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, want %+v", key, got, want)
		}
	}
	if gotoFirst(" ") != nil {
		t.Error("no --goto names a wait")
	}
}

// The window goto shows a herdr-core screen in is magnum's for magnum's
// core, your own for your own core session, and none for another.
func TestGotoKnowsTheHerdrWindowOfACoreSession(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	cfg := config.Defaults()
	cfg.HerdrCore.Socket, cfg.HerdrCore.AppHome = "/s/magnum/magnum.sock", "/h/herdr-app-magnum"
	for sock, want := range map[string]string{
		"/s/magnum/magnum.sock":   "/h/herdr-app-magnum",
		"/s/default/default.sock": paths.Expand(config.HerdrAppYours),
		"/s/other/other.sock":     "",
	} {
		if got := gotoWindowHome(cfg, sock); got != want {
			t.Errorf("%s: %q, want %q", sock, got, want)
		}
	}
	d := &actDeps{Cfg: cfg}
	if _, err := showScreenPane(context.Background(), d, screens.Pane{Backend: screens.BackendHerdrCore, ID: "t1", Socket: "/s/other/other.sock"}); err == nil ||
		!strings.Contains(err.Error(), `no Herdr window of core session "other"`) {
		t.Fatalf("a core session with no known window: %v", err)
	}
	if _, err := showScreenPane(context.Background(), d, screens.Pane{Backend: screens.BackendRex, ID: "block:1"}); err == nil {
		t.Fatal("a Rex block of no named session was shown")
	}
	if _, err := showScreenPane(context.Background(), d, screens.Pane{Backend: screens.BackendHerdr, ID: "w1:p1"}); err == nil ||
		!strings.Contains(err.Error(), "herdr focuses agents only") {
		t.Fatalf("a herdr pane: %v", err)
	}
}
