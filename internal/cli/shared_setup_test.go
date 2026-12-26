package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const absentHeader = "fatal error: 'jemalloc/jemalloc.h' file not found"

// sharedSetupKV records a shared setup failure of pool's slots, as the review
// daemon does.
func sharedSetupKV(t *testing.T, st *store.Store, r engine.SharedSetup) {
	t.Helper()
	raw, err := json.Marshal(map[string]engine.SharedSetup{r.Pool: r})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), engine.KVSharedSetup, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// `magnum status` says a setup failure that several slots share once, with
// its cause and next try, and drops the error of each of its broken slots; a
// broken slot of another cause keeps its own.
func TestStatusSaysASharedSetupFailureOnce(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	inv := &d.Inventory.(*fakeScanner).inv
	broken := func(name string) store.Slot {
		t.Helper()
		sl, err := st.CreateSlot(ctx, store.Slot{Name: name, Kind: store.SlotKindPool, Path: "/x/" + name, MainClone: "/x/main",
			RepoFullName: "talkable/talkable", State: store.SlotBroken, LastError: new("own error of " + name)})
		if err != nil {
			t.Fatal(err)
		}
		inv.Slots = append(inv.Slots, inventory.SlotView{Slot: sl, Exists: true, Worktree: true})
		return sl
	}
	in, out := broken("review2"), broken("review3")
	since := now.Add(-2 * time.Hour)
	r := engine.SharedSetup{Pool: in.RepoFullName, Faults: []engine.SetupFault{{Signature: absentHeader, Cause: absentHeader}},
		Slots: map[string]engine.SetupSlot{in.Name: {Step: "deps", At: since}, "review98": {Step: "deps", At: since}},
		PRs:   map[string]engine.SetupPR{"example/app#7": {}}, Since: since, NextTry: now.Add(30 * time.Minute)}
	render := func() string {
		t.Helper()
		rep, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, rep)
		return b.String()
	}
	sharedSetupKV(t, st, r)
	got := render()
	actContains(t, got, "needs you: one setup failure in 2 slots ("+in.Name+", review98) and 1 PR of "+in.RepoFullName+" since "+textx.Clock(since, now)+": "+absentHeader+
		"; magnum tries one of them at "+textx.Clock(r.NextTry, now), "own error of "+out.Name)
	if strings.Contains(got, "own error of "+in.Name) {
		t.Errorf("the slot's own error beside the shared line:\n%s", got)
	}
	r.Ended = now.Add(-time.Minute)
	sharedSetupKV(t, st, r)
	if got := render(); strings.Contains(got, "one setup failure") || !strings.Contains(got, "own error of "+in.Name) {
		t.Errorf("ended, and still shown:\n%s", got)
	}
}

// It is one item of the needs list, first with what only you can end, with
// the cause, the slots and PRs and where to fix it; an ended one is none, and
// what is said aloud holds no command's output.
func TestASharedSetupFailureIsOneItemThatNeedsYou(t *testing.T) {
	_, st, d, now := statusFixture(t)
	pool := d.Config.Pools[0].Repo
	since := now.Add(-time.Hour)
	r := engine.SharedSetup{Pool: pool, Faults: []engine.SetupFault{{Cause: absentHeader}}, Since: since,
		Slots: map[string]engine.SetupSlot{"review1": {}, "review2": {}, "review3": {}}, PRs: map[string]engine.SetupPR{"example/app#7": {}, "example/app#8": {}}}
	sharedSetupKV(t, st, r)
	listed := func() []needyou.Item {
		t.Helper()
		items, err := yourPauses(context.Background(), st, d.Config, now)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(items, func(it needyou.Item) bool { return it.Cause != needyou.CauseSetup })
	}
	items := listed()
	if len(items) != 1 {
		t.Fatalf("items %+v; want one", items)
	}
	it := items[0]
	actContains(t, it.Line, absentHeader, "3 slots (review1, review2, review3) and 2 PRs", "its tools, config or base branch")
	if !it.MustAct() || it.Cause != needyou.CauseSetup || needyou.AlertOf(it) != needyou.AlertSetup || !it.Since.Equal(since) || needyou.PauseName(it.Key) != "" {
		t.Errorf("item %+v", it)
	}
	if strings.Contains(it.Words, "jemalloc") {
		t.Errorf("said aloud: %q", it.Words)
	}
	r.Ended = now
	sharedSetupKV(t, st, r)
	if items := listed(); len(items) != 0 {
		t.Errorf("ended, and still %+v", items)
	}
}
