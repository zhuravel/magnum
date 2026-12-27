package cli

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// reviewItemsOfNeeds is how many items `magnum needs --json` prints from
// the review daemon (daemon "review"), and whether it read magnum's
// registry.
func reviewItemsOfNeeds(t *testing.T, f *inspFixture) (int, bool) {
	t.Helper()
	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var got struct {
		Review bool           `json:"review"`
		Items  []needyou.Item `json:"items"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	n := 0
	for _, it := range got.Items {
		if it.Daemon == needyou.DaemonReview {
			n++
		}
	}
	return n, got.Review
}

// daemonCount is the count the review daemon's wiring gives its engine
// (daemonNeeds: engine.Deps.ReviewNeeds) over the registry of f's layout.
func daemonCount(t *testing.T, f *inspFixture) (int, error) {
	t.Helper()
	c := loaded(t, f.Ctx)
	st := openMagnumQuery(c.Layout)
	if st == nil {
		t.Fatal("magnum's registry does not open for a read")
	}
	defer st.Close()
	var d engine.Deps
	daemonNeeds(c, &app.App{Config: c.Config, Layout: c.Layout, Store: st})(&d)
	if d.ReviewNeeds == nil {
		t.Fatal("the daemon's wiring gives its engine no count of what waits on you")
	}
	n, err := d.ReviewNeeds(context.Background())
	return n.Count, err
}

// The review daemon's review_needs_you count is the review daemon's part of
// what `magnum needs` shows: the same read of the same registry
// (gatherNeeds), its items that come from the review daemon. On the
// fixture's registry that is #11970's attention and the approvals #11961
// and #11963 wait for; #11960, which the factory daemon lists too, is the
// factory's while it runs (needyou.Merge gives a PR both name to the
// factory), and the review daemon's once it does not.
func TestTheReviewDaemonsCountIsTheReviewPartOfMagnumNeeds(t *testing.T) {
	f, _ := needsFixture(t)
	want, read := reviewItemsOfNeeds(t, f)
	if !read || want != 3 {
		t.Fatalf("magnum needs: %d review items (registry read %v), want 3", want, read)
	}
	if n, err := daemonCount(t, f); err != nil || n != want {
		t.Fatalf("the daemon's count = %d (%v), want %d: magnum needs' review part", n, err, want)
	}

	controlSys.FactoryAlive = func(paths.Layout) int { return 0 }
	want, _ = reviewItemsOfNeeds(t, f)
	if want != 4 {
		t.Fatalf("with no factory daemon magnum needs has %d review items, want 4", want)
	}
	if n, err := daemonCount(t, f); err != nil || n != want {
		t.Fatalf("with no factory daemon the daemon's count = %d (%v), want %d", n, err, want)
	}
}

// A dry run and an engine of another app (a replay, the factory's local
// review: a tag) get no count: neither writes the spool.
func TestOnlyTheDaemonsOwnEngineGetsTheCount(t *testing.T) {
	f, _ := needsFixture(t)
	c := loaded(t, f.Ctx)
	for name, a := range map[string]*app.App{
		"dry run":   {Config: c.Config, Layout: c.Layout, DryRun: true},
		"tagged":    {Config: c.Config, Layout: c.Layout, AgentTag: "eval-1"},
		"no config": {Layout: c.Layout},
	} {
		var d engine.Deps
		daemonNeeds(c, a)(&d)
		if d.ReviewNeeds != nil {
			t.Errorf("%s: the engine got a count", name)
		}
	}
}

// Each cause of a wait on the review side raises the review daemon's count
// by one, and `magnum needs` lists the same items each time: a round that
// needs attention (its settle's needsAttention: a failed setup, a judge
// left on a dialog), then a fix loop that needs attention (fixAttention
// moves a reviewed PR to needs_attention with the fix's kind). A registry
// where nothing waits counts 0.
func TestEachAttentionOnTheReviewSideRaisesTheCount(t *testing.T) {
	storetest.Serial(t) // swaps controlSys
	f := newInspFixture(t)
	old := controlSys
	t.Cleanup(func() { controlSys = old })
	controlSys.FactoryAlive = func(paths.Layout) int { return 0 }
	st := f.store()
	defer st.Close()
	want := func(n int) {
		t.Helper()
		listed, _ := reviewItemsOfNeeds(t, f)
		got, err := daemonCount(t, f)
		if err != nil || got != n || listed != n {
			t.Fatalf("count %d (%v), magnum needs %d review items; want %d", got, err, listed, n)
		}
	}
	want(0)
	for i, c := range []struct{ kind, msg string }{
		{attention.KindBlocked, "blocked: judge waits on a dialog: Allow this command?"},
		{attention.KindFix, fixerNeeds},
	} {
		_, pr := inspSeedPR(t, st, "talkable/talkable", 100+i, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", c.msg) })
		if err := st.SetKV(context.Background(), engine.KVPRAttention(pr.ID), c.kind); err != nil {
			t.Fatal(err)
		}
		want(i + 1)
	}
}

// The count fails, and so writes no record, when magnum's registry is not
// read (none yet: a fresh machine) and when its time ran out before the
// read ended; it never stands for a 0 then.
func TestTheCountFailsWhenTheRegistryIsNotReadOrItsTimeRanOut(t *testing.T) {
	storetest.Serial(t) // swaps controlSys
	f := newInspFixture(t)
	old := controlSys
	t.Cleanup(func() { controlSys = old })
	controlSys.FactoryAlive = func(paths.Layout) int { return 0 }
	c := loaded(t, f.Ctx)
	var d engine.Deps
	daemonNeeds(c, &app.App{Config: c.Config, Layout: c.Layout})(&d)
	if n, err := d.ReviewNeeds(context.Background()); !errors.Is(err, errReviewUnread) {
		t.Fatalf("without a registry: %d, %v; want errReviewUnread", n.Count, err)
	}
	f.store().Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n, err := d.ReviewNeeds(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("after its time ran out: %d, %v; want the context's error", n.Count, err)
	}
	if n, err := d.ReviewNeeds(context.Background()); err != nil || n.Count != 0 {
		t.Fatalf("with an empty registry: %d, %v; want 0", n.Count, err)
	}
}

// The count fails, and so writes no record, when home's read of your own
// PRs fails: those PRs are the review daemon's waits, so a count without
// them could page 0 while one waits. A factory registry this build does
// not read (one of another schema, at each factory install that brings a
// migration) leaves your own PRs read, and the count stands: it is the
// review part of `magnum needs`, your own PR included.
func TestTheCountFailsWhenYourOwnPRsAreNotRead(t *testing.T) {
	f, now := needsFixture(t)
	withStatusMagnum(t, ownFailsMagnum{})
	if n, err := daemonCount(t, f); !errors.Is(err, errOwnUnread) {
		t.Fatalf("your own PRs not read: %d, %v; want errOwnUnread", n, err)
	}

	writeFactoryRegistryAt(t, loaded(t, f.Ctx).Layout.FactoryDB(), 1)
	withStatusMagnum(t, ownOnlyMagnum{own: []factory.PRState{mergeIsYours(now)}})
	want, _ := reviewItemsOfNeeds(t, f)
	if want != 4 {
		t.Fatalf("magnum needs: %d review items, want 4: the fixture's 3 and your own PR", want)
	}
	if n, err := daemonCount(t, f); err != nil || n != want {
		t.Fatalf("a factory registry of another schema: %d, %v; want %d: your own PRs were read", n, err, want)
	}
}
