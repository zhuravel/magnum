package cli

import (
	"context"
	"testing"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// The review daemon's needs-review.json holds the review part of `magnum
// needs`, under the same keys, each with its PR's whole title, its page and
// the command of the screen that opens it.
func TestTheReviewDaemonsNeedsNameThePRAndItsCommand(t *testing.T) {
	f, _ := needsFixture(t)
	c := loaded(t, f.Ctx)
	st := openMagnumQuery(c.Layout)
	defer st.Close()
	var d engine.Deps
	daemonNeeds(c, &app.App{Config: c.Config, Layout: c.Layout, Store: st})(&d)
	n, err := d.ReviewNeeds(context.Background())
	if err != nil || n.Count != 3 || len(n.Items) != 3 {
		t.Fatalf("%+v, %v", n, err)
	}
	it := n.Items[0]
	if it.KeyID != "talkable/talkable#11970" || it.Key != it.KeyID || it.Title != "Add Tailwind tokens to the theme" || it.Wait == "" || it.Since.IsZero() ||
		it.URL != "https://github.com/talkable/talkable/pull/11970" || it.Command != "magnum tui --goto 'talkable/talkable#11970'" {
		t.Fatalf("the item %+v", it)
	}
	pause := reviewNeed(c.Config, needyou.Item{Key: "factory:codex", Kind: needyou.KindFactory, Line: "codex paused", Daemon: needyou.DaemonReview}, nil)
	if pause.Command != "magnum needs" || pause.URL != "" || pause.Key == "" {
		t.Fatalf("a pause %+v", pause)
	}
}

// The command of a page opens its item in the terminal it is typed in, as a
// plain SSH login is: it runs the screen itself, whose first card or row is
// that wait's (tui's gotoWait opens it), and asks no pane server for one,
// which `magnum goto` does.
func TestTheCommandOfAWaitRunsTheScreenOnThatWait(t *testing.T) {
	storetest.Serial(t)
	f := newInspFixture(t)
	onScreen(t)
	for _, v := range []string{"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HERDR_ENV", "HERDR_PANE_ID", "REX_SOCKET"} {
		t.Setenv(v, "") // no pane of any server
	}
	oldBoard, oldFactory, oldDash := tuiPRBoard, tuiFactory, tuiDashboard
	t.Cleanup(func() { tuiPRBoard, tuiFactory, tuiDashboard = oldBoard, oldFactory, oldDash })
	var board, fact *needyou.Item
	tuiDashboard = func(context.Context, tui.DashboardSource, tui.DashboardActions, tui.DashboardOptions) error {
		return tui.ErrSwitchToBoard
	}
	tuiPRBoard = func(_ context.Context, _ tui.PRBoardSource, _ tui.DashboardActions, o tui.PRBoardOptions) error {
		board = o.GotoFirst
		return nil
	}
	tuiFactory = func(_ context.Context, _ tui.FactorySource, _ tui.FactoryActions, o tui.FactoryOptions) error {
		fact = o.GotoFirst
		return nil
	}
	run := func(line string) (string, *needyou.Item, *needyou.Item) {
		t.Helper()
		board, fact = nil, nil
		w := shellWords(t, line)
		if code := f.run(w[1], w[2:]...); code != 0 {
			t.Fatalf("%s: exit %d: %s", line, code, f.Err.String())
		}
		return w[0], board, fact
	}
	if bin, b, fa := run(alertspool.OpenCommand(alertspool.ScreenFactory, "13")); bin != "magnum" || b != nil || fa == nil || fa.Task != 13 {
		t.Errorf("a task's command opened %+v, %+v", b, fa)
	}
	if _, b, fa := run(alertspool.OpenCommand(alertspool.ScreenFactory, "example/shop#7 QA on bart")); b != nil || fa == nil || fa.PR != 7 || fa.Key != "example/shop#7 QA on bart" {
		t.Errorf("a staging QA's command opened %+v, %+v", b, fa)
	}
	if _, b, fa := run(alertspool.OpenCommand(alertspool.ScreenBoard, "example/shop#7")); fa != nil || b == nil || b.Repo != "example/shop" || b.PR != 7 {
		t.Errorf("a PR's command opened %+v, %+v", b, fa)
	}
	for _, s := range []string{alertspool.ScreenFactory, alertspool.ScreenBoard} { // no key: the screen alone
		run(alertspool.OpenCommand(s, "$(id)"))
	}
	run("magnum needs")
}
