package cli

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// needsPID is the fake factory daemon's pid in these tests.
const needsPID = 4242

// needsFixture is an inspect fixture whose registry holds seedNeedsMe's
// PRs and #11970, which needs attention, titled with a tracker key, and
// whose factory daemon (pid needsPID, alive) lists task 7's questions and
// its fix lane's call on #11960, the oldest first.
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
// PR both name once (the factory's words), the oldest first, each with its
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
	want := []string{"7", "talkable/talkable#11960", "talkable/talkable#11970", "talkable/talkable#11961", "talkable/talkable#11963"}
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
		"talkable/talkable#11970": {"review", "needs attention", "Add Tailwind tokens to the theme"},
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
	for _, w := range []string{"5 wait on you, oldest first", "5h      PR-12345 Credit expiry reminder email · questions",
		"talkable/talkable#11960 PR xxx · your call (fix)", "talkable/talkable#11970 Add Tailwind tokens to the theme · needs attention (review)"} {
		if !strings.Contains(out, w) {
			t.Errorf("the printed list lacks %q:\n%s", w, out)
		}
	}

	c := loaded(t, f.Ctx)
	status := factoryNeeds(c, needsPID)
	if status == nil || status.Count != got.Count || !slices.Equal(needKeys(status.Items), want) {
		t.Fatalf("factory status's needs_you = %+v, want the same %d items", status, got.Count)
	}
	st := openMagnumQuery(c.Layout)
	if st == nil {
		t.Fatal("magnum's registry does not open for a read")
	}
	defer st.Close()
	src := &factoryScreenSource{c: c, now: inspNow}
	if l := src.needs(context.Background(), st, needsPID); l.Len() != got.Count || !slices.Equal(needKeys(l.Items), want) {
		t.Fatalf("the factory screen's list = %v, want %v", needKeys(l.Items), want)
	}
	if l := src.needs(context.Background(), st, 0); l.Factory || slices.Contains(needKeys(l.Items), "7") {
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
	kept := boardNeeds(c, d, tap)(context.Background())
	own := boardNeeds(c, d, nil)(context.Background())
	if kept.Len() != 5 || !slices.Equal(needKeys(kept.Items), needKeys(own.Items)) {
		t.Fatalf("from the load's rows %v, from its own read %v", needKeys(kept.Items), needKeys(own.Items))
	}
}
