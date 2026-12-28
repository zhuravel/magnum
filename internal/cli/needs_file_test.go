package cli

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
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
		it.URL != "https://github.com/talkable/talkable/pull/11970" || it.Command != "magnum tui --goto 'talkable/talkable#11970'" || it.Author != "dev" {
		t.Fatalf("the item %+v", it)
	}
}

// A pause is fixed words by its cause: a setup failure's own line holds a
// command's output, a path or an account. No screen opens on it, so its
// command is `magnum needs`.
func TestAPauseInTheReviewDaemonsNeedsIsFixedWords(t *testing.T) {
	c := loaded(t, newInspFixture(t).Ctx)
	now := time.Now()
	for _, tc := range []struct {
		it         needyou.Item
		key, title string
	}{
		{needyou.Pause("claude", needyou.CauseLogin, now, now), "claude", needPauseWords[needyou.CauseLogin]},
		{needyou.Pause("codex", needyou.CauseHooks, now, now), "codex", needPauseWords[needyou.CauseHooks]},
		{needyou.PauseWatch("alice", now, now), "alice", needPauseWords[needyou.CauseLeak]},
		{needyou.SharedSetup("example/shop", "a1b2", "3 slots", "/Users/alice/x: no ghp_secret", now, now), "example/shop", needPauseWords[needyou.CauseSetup]},
		{needyou.PhonePause("refused", now, now), "phone", needPauseWords[needyou.CausePhone]},
	} {
		n := reviewNeed(c.Config, tc.it, nil, nil)
		if n.KeyID != tc.it.Key || n.Kind != needyou.KindPause || n.Key != tc.key || n.Title != tc.title || n.Title == "" || n.Wait != "" ||
			n.Command != "magnum needs" || n.URL != "" {
			t.Errorf("%+v", n)
		}
	}
}

// Your own PR whose fixer left you a call asks it in the file: the call
// card's question, options and thread, and the revision an answer binds to,
// though home draws no screen here.
func TestYourPRsCallIsInTheReviewDaemonsNeeds(t *testing.T) {
	f, now := needsFixture(t)
	pr := mergeIsYours(now)
	pr.HasOpen, pr.Approved, pr.Gate = false, false, nil
	pr.State, pr.Attention, pr.AttentionMsg, pr.FixReport = store.PRNeedsAttention, "fix", "fix: decide 1 finding", "/state/fx-fixer.md"
	pr.Calls = []factory.FixerCall{{Thread: 4322458360, Title: "magnum's P2 at app/a.rb:1", Words: "keep the old API?", Options: []string{"keep", "drop"}},
		{Thread: 4322458400, Title: "magnum's P2 at app/a.rb:9"}}
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{pr}})
	c := loaded(t, f.Ctx)
	st := openMagnumQuery(c.Layout)
	defer st.Close()
	read := func() alertspool.Need {
		t.Helper()
		n, err := reviewNeeds(context.Background(), c, st)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(n.Items, func(it alertspool.Need) bool { return it.KeyID == "example/widget#12" })
		if i < 0 {
			t.Fatalf("no item of your PR in %+v", n.Items)
		}
		return n.Items[i]
	}
	it := read()
	if it.Question != "magnum's P2 at app/a.rb:1: keep the old API?" || it.Questions != 2 || it.QuestionID != 4322458360 || it.QuestionRevision == 0 ||
		!slices.Equal(it.Options, []string{"keep", "drop"}) {
		t.Fatalf("%+v", it)
	}
	pr.Head = strings.Repeat("b2", 20)
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{pr}})
	if again := read(); again.QuestionRevision == it.QuestionRevision {
		t.Fatal("a new head keeps the revision")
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
