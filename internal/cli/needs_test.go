package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// needsPID is the fake factory daemon's pid in these tests.
const needsPID = 4242

// needsFixture is an inspect fixture whose registry holds seedNeedsMe's
// PRs and #11970, which has needed attention for 90 minutes and is titled
// with a tracker key, and whose factory daemon (pid needsPID, alive) lists
// task 7's questions and its fix lane's call on #11960, the oldest first.
func needsFixture(t *testing.T) (*inspFixture, time.Time) {
	t.Helper()
	storetest.Serial(t) // swaps controlSys
	f := newInspFixture(t)
	old := controlSys
	t.Cleanup(func() { controlSys = old })
	controlSys = controlSeams{
		FactoryInstalled: func(paths.Layout) bool { return true },
		FactoryPID:       func(context.Context, paths.Layout) (int, error) { return needsPID, nil },
		FactoryAlive:     func(paths.Layout) int { return needsPID },
		FactoryKick:      func(paths.Layout) (int, error) { return needsPID, nil },
		Boot:             func(context.Context) (engine.BootID, error) { return controlBoot, nil },
	}
	st := f.store()
	seedNeedsMe(t, st)
	inspSeedPR(t, st, "talkable/talkable", 11970, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", "setup failed: bundle install")
		u.Set("title", "[PR-28013] Add Tailwind tokens to the theme")
	})
	if _, err := st.AppendEvent(context.Background(), store.Event{At: time.Now().Add(-90 * time.Minute), Level: "warn",
		Subject: new("pr:talkable/talkable#11970"), Kind: store.EventPRNeedsAttention, Message: "needs attention"}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	b, err := json.Marshal(factory.NeedsRecord{PID: needsPID, At: now, Items: []factory.NeedItem{
		{Key: "7", Kind: factory.NeedTask, Line: "PR-12345 questions", Wait: "questions", Words: "PR-12345: you: 2 questions before coding",
			Repo: "talkable/talkable", Task: 7, Since: now.Add(-5 * time.Hour), Topic: "Credit expiry reminder email"},
		{Key: "talkable/talkable#11960", Kind: factory.NeedPR, Line: "talkable/talkable#11960 your call", Wait: "your call",
			Words: "talkable/talkable#11960 needs you: fix: 1 finding needs your call", Repo: "talkable/talkable", PR: 11960,
			Since: now.Add(-2 * time.Hour)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Ctx.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := fsx.WriteFileAtomic(f.Ctx.Layout.FactoryNeeds(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return f, now
}

// needKeys are the items' keys, in order.
func needKeys(items []needyou.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Key)
	}
	return out
}

// `magnum needs --json` is what waits on you from both daemons: the
// factory daemon's list and what magnum's registry says of the open PRs, a
// PR both name once (the factory's words), the PR in needs_attention first
// and then the oldest, each with its
// daemon and what it is about (the factory's topic, else its PR's title
// without the tracker key); the factory status's needs_you and the factory
// screen count the very same list. The printed list says the same. Each
// item carries goto, the command a click runs to show where it is acted
// on: this binary, goto and the item's key.
func TestNeedsListsWhatWaitsOnYouFromBothDaemons(t *testing.T) {
	f, _ := needsFixture(t)
	oldSelf := gotoSelf
	t.Cleanup(func() { gotoSelf = oldSelf })
	gotoSelf = func() (string, error) { return gotoBin, nil }
	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var got struct {
		Count   int            `json:"count"`
		Factory bool           `json:"factory"`
		Review  bool           `json:"review"`
		Items   []needyou.Item `json:"items"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	want := []string{"talkable/talkable#11970", "7", "talkable/talkable#11960", "talkable/talkable#11961", "talkable/talkable#11963"}
	if !slices.Equal(needKeys(got.Items), want) || got.Count != len(want) || !got.Factory || !got.Review {
		t.Fatalf("needs = %d %v (factory %v, review %v), want %v from both", got.Count, needKeys(got.Items), got.Factory, got.Review, want)
	}
	var gotos struct {
		Items []struct {
			Key  string   `json:"key"`
			Goto []string `json:"goto"`
		} `json:"items"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &gotos); err != nil {
		t.Fatal(err)
	}
	for _, it := range gotos.Items {
		if !slices.Equal(it.Goto, []string{gotoBin, "goto", it.Key}) {
			t.Errorf("%s: goto %q, want this binary's goto of its key", it.Key, it.Goto)
		}
	}
	byKey := map[string]needyou.Item{}
	for _, it := range got.Items {
		byKey[it.Key] = it
	}
	for key, w := range map[string][3]string{ // daemon, wait, topic
		"7":                       {"factory", "questions", "Credit expiry reminder email"},
		"talkable/talkable#11960": {"factory", "your call", "PR xxx"},
		"talkable/talkable#11970": {"review", "needs you: its judge posted no review", "Add Tailwind tokens to the theme"},
		"talkable/talkable#11961": {"review", "lift your ✗", "PR xxx"},
		"talkable/talkable#11963": {"review", "your approval", "PR xxx"},
	} {
		if it := byKey[key]; it.Daemon != w[0] || it.Wait != w[1] || it.Topic != w[2] {
			t.Errorf("%s = %+v, want %v", key, it, w)
		}
	}

	if code := f.run("needs"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	for _, w := range []string{"5 wait on you, what only you can end first, then the oldest", "5h      PR-12345 Credit expiry reminder email · questions",
		"talkable/talkable#11960 PR xxx · your call (fix)", "talkable/talkable#11970 Add Tailwind tokens to the theme · needs you: its judge posted no review (review)"} {
		if !strings.Contains(out, w) {
			t.Errorf("the printed list lacks %q:\n%s", w, out)
		}
	}

	c := loaded(t, f.Ctx)
	status := factoryNeeds(c, needsPID, nil, true)
	if status == nil || status.Count != got.Count || !slices.Equal(needKeys(status.Items), want) {
		t.Fatalf("factory status's needs_you = %+v, want the same %d items", status, got.Count)
	}
	src := &factoryScreenSource{c: c, now: inspNow}
	defer src.close()
	if l := src.needs(context.Background(), needsPID, nil, true); l.Len() != got.Count || !slices.Equal(needKeys(l.Items), want) {
		t.Fatalf("the factory screen's list = %v, want %v", needKeys(l.Items), want)
	}
	if l := src.needs(context.Background(), 0, nil, true); l.Factory || slices.Contains(needKeys(l.Items), "7") {
		t.Fatalf("with no factory daemon the list still has its items: %+v", l)
	}
}

// The board's list reads the review daemon's part from the rows of its own
// load when it shows every repository, and from a read of its own when its
// source is scoped (none kept).
func TestBoardNeedsReadTheBoardsOwnRows(t *testing.T) {
	f, _ := needsFixture(t)
	c := loaded(t, f.Ctx)
	st := openMagnumQuery(c.Layout)
	if st == nil {
		t.Fatal("magnum's registry does not open for a read")
	}
	defer st.Close()
	d := statusDeps{Store: st, Config: c.Config}
	tap := &rowsTap{}
	src := tap.wrap(prsSource(st, c.Config, store.BoardFilter{}, prsSelfLogins(c.Config), c.Layout))
	if _, err := src(context.Background()); err != nil {
		t.Fatal(err)
	}
	withTap, withoutTap := newBoardNeeds(c, d, tap), newBoardNeeds(c, d, nil)
	defer withTap.close()
	defer withoutTap.close()
	kept := withTap.list(context.Background())
	own := withoutTap.list(context.Background())
	if kept.Len() != 5 || !slices.Equal(needKeys(kept.Items), needKeys(own.Items)) {
		t.Fatalf("from the load's rows %v, from its own read %v", needKeys(kept.Items), needKeys(own.Items))
	}
}

// An attention that a fix waiting in line will take is not yours yet: the
// board's row says when that fix starts (FixHeld: magnum's held fix,
// engine.KVPRFixHeld, in engine.HeldFixStarts' words; the first cycle the
// factory holds in line on a PR it fixes, factoryread.FixLoop.Starts), and
// what waits on you leaves the PR out, as the factory screen's home does
// (heldFixWait). An attention with no fix in line is listed.
func TestAnAttentionAFixInLineTakesIsNotListed(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	f := newFixFactory(t, st, d.Layout)
	held := needsYou(t, st, trialRepo, 1)
	f.kv(engine.KVPRFixHeld(held.ID), map[string]any{"at": now, "head": held.HeadSHA, "by": "magnum fix", "why": "github_budget"})
	queued := needsYou(t, st, trialRepo, 2)
	f.own(queued)
	f.work(trialRepo, 2, registry.PRWorkQueued, 1, nil)
	needsYou(t, st, trialRepo, 3)
	rows := boardAt(t, d, now, trialRepo)
	if rows[1].FixHeld != "when the GitHub budget recovers" || rows[2].FixHeld == "" || rows[3].FixHeld != "" {
		t.Fatalf("FixHeld: #1 %q, #2 %q, #3 %q; want magnum's held fix's start, the factory's queued one's, none",
			rows[1].FixHeld, rows[2].FixHeld, rows[3].FixHeld)
	}
	items := tui.ReviewNeeds([]tui.PRBoardRow{rows[1], rows[2], rows[3]})
	if keys := needKeys(items); !slices.Equal(keys, []string{trialRepo + "#3"}) {
		t.Fatalf("listed %v, want the attention no fix takes alone", keys)
	}
}

// The board's rows say since when an attention and a stalemate wait on you
// (AttentionSince: the event that raised the attention; StalemateSince:
// the flag's own time), which a later write of the PR's row leaves where
// they were, and the list counts from there.
func TestTheBoardsRowsSayWhenTheAttentionAndTheStalemateBegan(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	raised, flagged := now.Add(-72*time.Hour), now.Add(-30*time.Hour)
	needsYou(t, st, trialRepo, 1)
	if _, err := st.AppendEvent(ctx, store.Event{At: raised, Level: "warn", Subject: new("pr:" + trialRepo + "#1"),
		Kind: store.EventPRNeedsAttention, Message: "needs attention"}); err != nil {
		t.Fatal(err)
	}
	_, argued := inspSeedPR(t, st, trialRepo, 2, store.PRReviewed, func(u *store.PRUpdate) { u.Set("reviewed_sha", "h2") })
	b, err := json.Marshal(engine.Stalemate{Since: flagged, Threads: []engine.StalemateThread{{ID: "T1", URL: "https://github.com/" + trialRepo + "/pull/2#r1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVPRStalemate(argued.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	rows := boardAt(t, d, now, trialRepo)
	if r := rows[1]; !r.AttentionSince.Equal(raised) {
		t.Errorf("#1's attention since %v (row changed %v), want %v", r.AttentionSince, r.ChangedAt, raised)
	}
	if r := rows[2]; !r.StalemateSince.Equal(flagged) || len(r.Stalemate) != 1 {
		t.Errorf("#2's stalemate %v since %v, want since %v", r.Stalemate, r.StalemateSince, flagged)
	}
}

// countingMagnum is ownOnlyMagnum counting its reads of your own PRs.
type countingMagnum struct {
	ownOnlyMagnum
	reads *atomic.Int64
}

func (m countingMagnum) OwnPRs(ctx context.Context) ([]factory.PRState, error) {
	m.reads.Add(1)
	return m.ownOnlyMagnum.OwnPRs(ctx)
}

// mergeIsYours is your own open PR example/widget#12 that magnum approved
// and whose merge is yours, as magnum's registry tells it since 3h before
// now.
func mergeIsYours(now time.Time) factory.PRState {
	head := strings.Repeat("a1", 20)
	return factory.PRState{Ref: factory.PRRef{Repo: "example/widget", Number: 12}, ID: 5, Title: "[PR-28100] Coupon rounding",
		URL: "https://github.com/example/widget/pull/12", Found: true, DaemonUp: true, Watched: true, OpenWatch: true,
		GHState: store.GHOpen, State: store.PRReviewed, AuthorLogin: "zhuravel", Head: head, UpdatedAt: now.Add(-3 * time.Hour),
		HasOpen: true, Open: engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "nothing open at a1a1a1a · approved, merge is yours",
			Head: head, At: now.Add(-3 * time.Hour)},
		Approved: true, Gate: &store.ReviewGate{Decision: "APPROVED"}}
}

// What the factory screen's home puts in NEEDS YOU is in every list of what
// waits on you: a task's questions the factory's registry holds (whether or
// not its daemon listed them) and your own PR whose merge is yours, which
// only home's builders name. `magnum needs`, the PR board's line, the
// factory screen's and `magnum factory status --json`'s needs_you list the
// same items. Before, they joined only the factory daemon's list and the
// board's rows, so a PR in NEEDS YOU could sit there while the line said
// nothing waited.
func TestEveryListHasWhatHomePutsInNeedsYou(t *testing.T) {
	f, now := needsFixture(t)
	needs, _, _ := seedStatusTasks(t, f.Ctx.Layout)
	m := ownOnlyMagnum{own: []factory.PRState{mergeIsYours(now)}}
	withStatusMagnum(t, m)
	task, pr := strconv.FormatInt(needs.ID, 10), "example/widget#12"

	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var got struct { // needsJSON's items as the list's, goto aside
		needyou.List
		Count int `json:"count"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	keys := needKeys(got.Items)
	if !slices.Contains(keys, task) || !slices.Contains(keys, pr) || got.Count != 7 {
		t.Fatalf("magnum needs lists %v, want the 5 of both daemons and home's task %s and PR %s", keys, task, pr)
	}
	for _, it := range got.Items {
		switch it.Key {
		case pr:
			if it.Wait != "approved, merge is yours" || it.Topic != "Coupon rounding" || !it.Since.Equal(now.Add(-3*time.Hour)) {
				t.Errorf("your PR's item %+v", it)
			}
		case task:
			if it.Topic != "Points vanish" || it.Kind != needyou.KindTask {
				t.Errorf("the task's item %+v", it)
			}
		}
	}

	c := loaded(t, f.Ctx)
	st := openMagnumQuery(c.Layout)
	if st == nil {
		t.Fatal("magnum's registry does not open for a read")
	}
	defer st.Close()
	board := newBoardNeeds(c, statusDeps{Store: st, Config: c.Config}, nil)
	defer board.close()
	if l := board.list(context.Background()); !slices.Equal(needKeys(l.Items), keys) {
		t.Errorf("the board's list %v, want %v", needKeys(l.Items), keys)
	}
	src := &factoryScreenSource{c: c, now: inspNow, magnum: m}
	defer src.close()
	frame, err := src.Frame(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if frame.Needs == nil || !slices.Equal(needKeys(frame.Needs.Items), keys) {
		t.Errorf("the factory screen's list %+v, want %v", frame.Needs, keys)
	}
	reg, err := registry.Open(c.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	_, home, homeOK := factoryStatusRows(c, reg, needsPID, now)
	if status := factoryNeeds(c, needsPID, home, homeOK); status == nil || !slices.Equal(needKeys(status.Items), keys) {
		t.Errorf("factory status's needs_you %+v, want %v", status, keys)
	}
}

// Your own PR that home and the board both say waits on you waits in
// home's words, which say what is yours (the fixer's first item, a QA's
// env), not the board's general ones ("needs attention"), and since the
// older of the two starts; the board still adds the PRs home does not
// list. Before, the board's item came first in the review side, so its
// words won and home's were dropped.
func TestYourOwnPRWaitsInHomesWordsNotTheBoards(t *testing.T) {
	f, now := needsFixture(t)
	c := loaded(t, f.Ctx)
	review := newReviewNeedsRows(c, nil)
	defer review.close()
	rows, ok := review.read(context.Background(), now)
	if !ok {
		t.Fatal("the board's rows did not read")
	}
	home := []needyou.Item{{Key: "talkable/talkable#11970", Kind: needyou.KindPR, Line: "talkable/talkable#11970 P1 app/a.rb:42: pick a rounding…",
		Wait: "P1 app/a.rb:42: pick a rounding…", Repo: "talkable/talkable", PR: 11970, Since: now.Add(-10 * time.Minute)}}
	for i := range rows {
		if rows[i].Number == 11970 {
			rows[i].AttentionKind = attention.KindFix
		}
	}
	l := needsOf(nil, true, home, true, reviewWaits{rows: rows, ok: true}, now)
	i := slices.IndexFunc(l.Items, func(it needyou.Item) bool { return it.Key == "talkable/talkable#11970" })
	if i < 0 {
		t.Fatalf("the list %v lacks your PR", needKeys(l.Items))
	}
	if it := l.Items[i]; it.Wait != "P1 app/a.rb:42: pick a rounding…" || it.Since.After(now.Add(-time.Hour)) {
		t.Errorf("your PR's item %+v: want home's words, since the board's older start", it)
	}
	if !slices.Contains(needKeys(l.Items), "talkable/talkable#11963") {
		t.Errorf("the list %v lacks the board's PR that home does not list", needKeys(l.Items))
	}
}

// The parts of what waits on you a screen's own frame does not read are
// read at most once per needsRefresh, with one board source on one opening
// of magnum's registry for the screen's life (the factory screen's review
// rows) and one reader of home for the board's: a PR that needs you since
// shows once five seconds passed, not on every frame.
func TestTheListsOtherPartsAreReadAtMostEveryFiveSeconds(t *testing.T) {
	f, now := needsFixture(t)
	c := loaded(t, f.Ctx)
	ctx := context.Background()
	review := newReviewNeedsRows(c, nil)
	defer review.close()
	first, ok := review.read(ctx, now)
	opened := review.st
	if !ok || opened == nil {
		t.Fatalf("the first read: ok %v, registry %v", ok, opened)
	}
	w, err := store.Open(c.Layout.DB())
	if err != nil {
		t.Fatal(err)
	}
	inspSeedPR(t, w, "talkable/talkable", 11980, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", "setup failed") })
	w.Close()
	if rows, _ := review.read(ctx, now.Add(needsRefresh-time.Second)); len(rows) != len(first) || review.st != opened {
		t.Errorf("within %v: %d rows (opened again: %v), want the %d read before", needsRefresh, len(rows), review.st != opened, len(first))
	}
	if rows, _ := review.read(ctx, now.Add(needsRefresh)); len(rows) != len(first)+1 || review.st != opened {
		t.Errorf("after %v: %d rows (opened again: %v), want the new PR too", needsRefresh, len(rows), review.st != opened)
	}

	reads := &atomic.Int64{}
	withStatusMagnum(t, countingMagnum{ownOnlyMagnum{own: []factory.PRState{mergeIsYours(now)}}, reads})
	home := newHomeNeedsRows(c)
	defer home.close()
	at := now
	home.src.now = func() time.Time { return at }
	for _, step := range []time.Duration{0, time.Second, needsRefresh - time.Second, needsRefresh} {
		at = now.Add(step)
		if items, ok, own := home.read(ctx, needsPID); len(items) != 1 || !ok || !own {
			t.Fatalf("home's items at +%v: %+v, want your PR", step, items)
		}
	}
	if n := reads.Load(); n != 2 {
		t.Errorf("home read %d times in %v, want twice", n, needsRefresh)
	}
}

// `magnum factory status --help` says what its needs_you is: the list
// `magnum needs` prints, with home's rows in NEEDS YOU and magnum's open
// PRs, one item per PR, and the parts it read (home_unread). Before, it
// said needs_you was the daemon's own list.
func TestFactoryStatusHelpSaysNeedsYouIsTheOneList(t *testing.T) {
	c, out, _ := bareContext(t)
	if code := execute(c, []string{"factory", "status", "--help"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	help := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"the list `magnum needs --json` prints", "NEEDS YOU", "one item per PR", "home_unread"} {
		if !strings.Contains(help, want) {
			t.Errorf("factory status --help lacks %q:\n%s", want, out)
		}
	}
}

// ownFailsMagnum is magnum's registry whose read of your own PRs fails.
type ownFailsMagnum struct{ ownOnlyMagnum }

func (ownFailsMagnum) OwnPRs(context.Context) ([]factory.PRState, error) {
	return nil, errors.New("database is locked")
}

// When this build cannot read the factory's registry (one of another
// schema: a factory migration landed while the factory daemon still runs
// the build before), home's tasks are not read, but your own PRs still
// are, from magnum's registry, and the list says that home was not read in
// full (needyou.List.HomeUnread), as `magnum needs` says in its note; the
// registry stays as it was. A read of your own PRs that fails says the
// same. Before, every one of home's waits went out of the list, your own
// PRs' too, and nothing said so.
func TestAnUnreadableHomeStillListsYourPRsAndSaysSo(t *testing.T) {
	f, now := needsFixture(t)
	c := loaded(t, f.Ctx)
	db := c.Layout.FactoryDB()
	writeFactoryRegistryAt(t, db, 1)
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{mergeIsYours(now)}})
	list := func() needyou.List {
		t.Helper()
		b := newBoardNeeds(c, statusDeps{}, nil)
		defer b.close()
		return b.list(context.Background())
	}
	if l := list(); !slices.Contains(needKeys(l.Items), "example/widget#12") || !l.HomeUnread {
		t.Errorf("a factory registry of an older schema: home unread %v, items %v; want your PR, and home unread", l.HomeUnread, needKeys(l.Items))
	}
	if v := factorySchema(t, db); v != 1 {
		t.Fatalf("user_version %d after the list's read, want 1 (untouched)", v)
	}
	if code := f.run("needs"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	if out := f.Out.String(); !strings.Contains(out, "example/widget#12") || !strings.Contains(out, "the factory's home not read") {
		t.Errorf("magnum needs:\n%s\nwant your PR and the note that home was not read", out)
	}
	f.Out.Reset()
	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var got needyou.List
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil || !got.HomeUnread {
		t.Errorf("magnum needs --json: home_unread %v (%v):\n%s", got.HomeUnread, err, f.Out)
	}

	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(db + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if l := list(); l.HomeUnread || !slices.Contains(needKeys(l.Items), "example/widget#12") {
		t.Errorf("no factory registry: home unread %v, items %v; want your PR, home read", l.HomeUnread, needKeys(l.Items))
	}
	withStatusMagnum(t, ownFailsMagnum{})
	if l := list(); !l.HomeUnread {
		t.Errorf("your PRs not read: home unread %v, items %v", l.HomeUnread, needKeys(l.Items))
	}
}

// `magnum factory status --json`'s needs_you says which parts of the list
// it read, as `magnum needs --json` does (factory, review, home_unread): a
// read of your own PRs that fails leaves them out and says home was not
// read, and one that reads lists them. Before, needs_you gave only at,
// count and items, and a failed read of your PRs dropped them with no word
// (ScreenData returns no error for it).
func TestFactoryStatusNeedsYouSaysWhatItDidNotRead(t *testing.T) {
	f, now := needsFixture(t)
	c := loaded(t, f.Ctx)
	status := func() needyou.List {
		t.Helper()
		rows, home, homeOK := factoryStatusRows(c, nil, needsPID, now) // no factory registry: home lists your PRs alone
		if rows == nil {
			t.Fatalf("no rows: %s", f.Err.String())
		}
		b, err := json.Marshal(factoryNeeds(c, needsPID, home, homeOK))
		if err != nil {
			t.Fatal(err)
		}
		var got needyou.List
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return got
	}
	withStatusMagnum(t, ownFailsMagnum{})
	if l := status(); !l.Factory || !l.Review || !l.HomeUnread || slices.Contains(needKeys(l.Items), "example/widget#12") {
		t.Errorf("your PRs not read: factory %v, review %v, home unread %v, items %v; want both read and home unread",
			l.Factory, l.Review, l.HomeUnread, needKeys(l.Items))
	}
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{mergeIsYours(now)}})
	if l := status(); !l.Factory || !l.Review || l.HomeUnread || !slices.Contains(needKeys(l.Items), "example/widget#12") {
		t.Errorf("your PRs read: factory %v, review %v, home unread %v, items %v; want all read and your PR",
			l.Factory, l.Review, l.HomeUnread, needKeys(l.Items))
	}
}

// `magnum needs` only reads: without magnum's registry it creates none, and
// it leaves one of an older schema as it is (no daemon runs, so the action
// commands' opening would migrate it); either way it says that magnum's
// registry was not read. Before, it opened magnum's registry as the action
// commands do, which creates a missing one and migrates an old one.
func TestNeedsCreatesNoRegistryAndMigratesNone(t *testing.T) {
	storetest.Serial(t) // swaps controlSys
	f := newInspFixture(t)
	old := controlSys
	t.Cleanup(func() { controlSys = old })
	controlSys = controlSeams{
		FactoryInstalled: func(paths.Layout) bool { return false },
		FactoryPID:       func(context.Context, paths.Layout) (int, error) { return 0, nil },
		FactoryAlive:     func(paths.Layout) int { return 0 },
		FactoryKick:      func(paths.Layout) (int, error) { return 0, nil },
		Boot:             func(context.Context) (engine.BootID, error) { return controlBoot, nil },
	}
	if code := f.run("needs"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	if fsx.Exists(f.Ctx.Layout.DB()) {
		t.Errorf("magnum needs created magnum's registry")
	}
	if out := f.Out.String(); !strings.Contains(out, "nothing waits on you") || !strings.Contains(out, "magnum's registry not read") {
		t.Errorf("no registry:\n%s", out)
	}
	olderRegistry(t, f)
	f.Out.Reset()
	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	if v := registryVersion(t, f.Ctx.Layout.DB()); v != 0 {
		t.Errorf("user_version %d after magnum needs, want 0 (untouched)", v)
	}
	var got needyou.List
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil || got.Review {
		t.Errorf("an older registry: review %v (%v), want not read:\n%s", got.Review, err, f.Out)
	}
}

// With [board] own_prs = "factory" the board leaves your own open PRs to
// the factory screen, and its waits line names the factory screen for a
// wait of one of them (tui.PRBoardOptions.OwnOnFactory): the PRs home lists
// as yours, and the board's rows of your open PRs. A colleague's PR is not
// one.
func TestTheBoardKnowsWhichWaitsAreYourOwnPRsOnTheFactoryScreen(t *testing.T) {
	f, now := needsFixture(t)
	st := f.store()
	inspSeedPR(t, st, "talkable/talkable", 11980, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("author_login", "zhuravel")
		u.Set("last_error", "setup failed: yarn install")
	})
	st.Close()
	c := loaded(t, f.Ctx)
	c.Config.Board.OwnPRs = config.OwnPRsFactory
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{mergeIsYours(now)}})
	b := newBoardNeeds(c, statusDeps{}, nil)
	defer b.close()
	l := b.list(context.Background())
	for pr, want := range map[string]bool{"example/widget#12": true, "talkable/talkable#11980": true, "talkable/talkable#11970": false} {
		if !slices.Contains(needKeys(l.Items), pr) {
			t.Errorf("%s is not in the list %v", pr, needKeys(l.Items))
		}
		if got := b.ownOnFactory(pr); got != want {
			t.Errorf("ownOnFactory(%s) = %v, want %v", pr, got, want)
		}
	}
}
