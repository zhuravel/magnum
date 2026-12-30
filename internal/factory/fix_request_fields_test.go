package factory

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The request fields `magnum merge-parent --drop`, `magnum fix --off` and
// `--on`, and `magnum fix --done` send a PR the factory fixes (T7c routes
// them; ruling R2 of T7's brief): the drop of the merge the factory holds
// for your y (MergeParentPayload.Drop), and the dry runs of the switch and
// of --done (FixSwitchPayload.DryRun, FixDonePayload.DryRun), in magnum's
// words where the act is the same.

// dropShop sends `magnum merge-parent --drop` on the shop PR (dry: its dry
// run).
func (h *harness) dropShop(dry bool) registry.Request {
	h.t.Helper()
	return h.ask(ReqMergeParent, MergeParentPayload{PRRef: shopPR, Drop: true, DryRun: dry})
}

// The drop of a merge held for your y: its dry run says what it would drop
// and drops nothing; the drop removes the record, the ref and
// held-merge.diff, says so in fix.held_dropped, and puts "merge dropped" in
// the place of "merge ready" in the PR's attention, by request to magnum,
// as magnum's own drop does (the reviewer's H4 on T7b's brief). Nothing is
// pushed.
func TestTheDropOfAMergeHeldForYourYEndsMergeReady(t *testing.T) {
	r := holdMerged(t)
	raw := r.heldRaw()
	const what = "the held merge d3d3d3d of master at c0c0c0c on example/shop#7"
	if q := r.dropShop(true); q.State != registry.RequestDone || q.Result != "dry run: would drop "+what {
		t.Fatalf("the drop's dry run: %s %q", q.State, q.Result)
	}
	if got := r.heldRaw(); got != raw || len(r.events(0, "fix.held_dropped")) != 0 {
		t.Fatalf("the dry run dropped the held merge: record %q, events %+v", got, r.events(0, "fix.held_dropped"))
	}
	if a := r.lastAttention(); !strings.HasPrefix(a.Why, "fix: merge ready: ") {
		t.Fatalf("after the dry run the PR's attention %+v, want merge ready", a)
	}

	q := r.dropShop(false)
	if q.State != registry.RequestDone || q.Result != "dropped "+what+": nothing was pushed" {
		t.Fatalf("the drop: %s %q", q.State, q.Result)
	}
	r.wantDropped("dropped by magnum merge-parent --drop")
	r.wantNoPush()
	const dropped = "fix: merge dropped: magnum dropped fx-fixer's held merge d3d3d3d of master at c0c0c0c: dropped by magnum merge-parent " +
		"--drop; P merges the parent again"
	l := r.loop(r.shopWork().ID)
	if l.Attention == nil || !strings.HasPrefix(l.Attention.Why, dropped) || attention.MergeReady(l.Attention.Why) {
		t.Fatalf("the loop's attention after the drop %+v, want %q in the place of merge ready", l.Attention, dropped)
	}
	if a := r.lastAttention(); !a.Raise || !strings.HasPrefix(a.Why, dropped) {
		t.Fatalf("the last attention asked of magnum %+v, want the raise of %q", a, dropped)
	}
	if got := r.shopWork().Phase; got != registry.PRWorkHeld {
		t.Fatalf("the work after the drop is %s, want held for you (P merges the parent again)", got)
	}
}

// The drop is refused as magnum's is: with a binding (it goes alone), on
// a PR the factory holds no merge for, while the PR's fix loop is at work
// (magnum refuses while a round holds the PR), and while the held merge's
// push runs; each refusal drops nothing.
func TestTheDropOfAHeldMergeIsRefusedAsMagnumsIs(t *testing.T) {
	t.Run("with a binding", func(t *testing.T) {
		r := holdMerged(t)
		raw := r.heldRaw()
		q := r.ask(ReqMergeParent, MergeParentPayload{PRRef: shopPR, Drop: true, Asked: &FixAsked{Ref: "example/shop#7", Kind: ReqMergeParent,
			Head: headA, Base: "master", Tip: parentTipSHA, Merge: fixerMerge, At: r.clock.Now()}})
		if q.State != registry.RequestFailed || q.Result != "magnum merge-parent --drop goes alone" {
			t.Fatalf("the drop with a binding: %s %q", q.State, q.Result)
		}
		if r.heldRaw() != raw {
			t.Fatal("the refused drop changed the held merge")
		}
	})
	t.Run("no held merge", func(t *testing.T) {
		r := merging(t)
		if q := r.dropShop(false); q.State != registry.RequestFailed || q.Result != "example/shop#7: the factory holds no merge of its parent" {
			t.Fatalf("the drop: %s %q", q.State, q.Result)
		}
		if q := r.dropShop(true); q.State != registry.RequestFailed || q.Result != "example/shop#7: the factory holds no merge of its parent" {
			t.Fatalf("the drop's dry run: %s %q", q.State, q.Result)
		}
		none := PRRef{Repo: "example/shop", Number: 9}
		if q := r.ask(ReqMergeParent, MergeParentPayload{PRRef: none, Drop: true}); q.State != registry.RequestFailed ||
			q.Result != "example/shop#9: the factory holds no merge of its parent" {
			t.Fatalf("the drop on a PR with no work: %s %q", q.State, q.Result)
		}
	})
	for _, tc := range []struct{ phase, want string }{
		{registry.PRWorkFixing, "a fix loop is at work on example/shop#7 (fixing, cycle 1): ask again after it ends"},
		{registry.PRWorkPushing, "example/shop#7: the factory pushes fx-fixer's merge d3d3d3d of master at c0c0c0c already: nothing dropped"},
	} {
		t.Run("in "+tc.phase, func(t *testing.T) {
			r := holdMerged(t)
			raw := r.heldRaw()
			w := r.shopWork()
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, tc.phase, func(u *registry.PRWorkUpdate) { u.Set("cycle", 1) }); err != nil {
				t.Fatal(err)
			}
			for _, dry := range []bool{true, false} {
				if q := r.dropShop(dry); q.State != registry.RequestFailed || q.Result != tc.want {
					t.Fatalf("the drop (dry run %v): %s %q, want %q", dry, q.State, q.Result, tc.want)
				}
			}
			if r.heldRaw() != raw || len(r.events(0, "fix.held_dropped")) != 0 {
				t.Fatal("the refused drop changed the held merge")
			}
		})
	}
}

// A drop whose record cannot be removed (the PR work's folder refuses it)
// drops nothing and says that the record could not be removed and that the
// factory's log says why, as the stop's failed clear does, never that the
// merge changed meanwhile, since asking again fails the same way (the
// review of T7b, its P3-2): the record, the ref and held-merge.diff stay,
// no fix.held_dropped is said, and the attention still says merge ready.
func TestADropThatCannotRemoveTheRecordDropsNothing(t *testing.T) {
	r := holdMerged(t)
	raw := r.heldRaw()
	dir := r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	q := r.dropShop(false)
	if q.State != registry.RequestFailed || q.Result != "example/shop#7: the record of its held merge could not be removed: nothing "+
		"dropped, the merge stays held (the factory's log says why)" {
		t.Fatalf("the drop: %s %q", q.State, q.Result)
	}
	if r.heldRaw() != raw || len(r.events(0, "fix.held_dropped")) != 0 || len(r.git.heldRefs()) != 1 {
		t.Fatalf("the refused drop: record %q, fix.held_dropped %+v, refs %v; want the merge held as it was", r.heldRaw(),
			r.events(0, "fix.held_dropped"), r.git.heldRefs())
	}
	if l := r.loop(r.shopWork().ID); l.Attention == nil || !attention.MergeReady(l.Attention.Why) {
		t.Fatalf("the attention after the refused drop %+v, want merge ready", l.Attention)
	}
}

// The dry runs of the switch (`magnum fix --off`, `--on`) answer in the
// words of magnum's and change nothing, and make no PR work row where the
// factory has none; the switches themselves do as before.
func TestTheSwitchsDryRunsChangeNothing(t *testing.T) {
	r := newSettleRig(t)
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, DryRun: true}); q.State != registry.RequestFailed ||
		!strings.HasPrefix(q.Result, "magnum fixes example/shop#7, not the factory") {
		t.Fatalf("the dry run of off on a PR magnum fixes: %s %q", q.State, q.Result)
	}
	if _, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number); err == nil {
		t.Fatal("the dry run of off made a PR work row")
	}
	r.fixes.handOver(shopPR)
	r.tick()
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, DryRun: true}); q.State != registry.RequestDone ||
		q.Result != "dry run: would switch fix off for example/shop#7" {
		t.Fatalf("the dry run of off: %s %q", q.State, q.Result)
	}
	if w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number); err != nil || w.FixOff != nil {
		t.Fatalf("after the dry run of off: %+v, %v; want no opt-out", w, err)
	}
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone ||
		q.Result != "the factory no longer fixes example/shop#7" {
		t.Fatalf("off: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil || w.FixOff == nil {
		t.Fatalf("after off: %+v, %v; want your opt-out", w, err)
	}
	if q := r.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR, DryRun: true}); q.State != registry.RequestDone ||
		q.Result != "dry run: would switch fix on again for example/shop#7" {
		t.Fatalf("the dry run of on: %s %q", q.State, q.Result)
	}
	if got := r.work(w.ID); got.FixOff == nil || len(r.events(0, "fix.on")) != 0 {
		t.Fatalf("after the dry run of on: opt-out %+v, fix.on %+v; want it still off", got.FixOff, r.events(0, "fix.on"))
	}
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR, DryRun: true}); q.State != registry.RequestDone ||
		!strings.HasPrefix(q.Result, "the factory's fixes of example/shop#7 were off: somebody (the record does not say who) switched them off, since ") {
		t.Fatalf("the dry run of off when off: %s %q", q.State, q.Result)
	}
	if len(r.events(0, "fix.off")) != 1 {
		t.Fatalf("fix.off %+v, want the one switch's", r.events(0, "fix.off"))
	}
	if q := r.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone || r.work(w.ID).FixOff != nil {
		t.Fatalf("on: %s %q, opt-out %+v", q.State, q.Result, r.work(w.ID).FixOff)
	}
}

// The dry run of --done answers after the same refusals as --done (an
// attention you did not see is refused) and lifts nothing: the loop stays
// held for you and magnum is asked nothing; --done itself then lifts it.
func TestTheDonesDryRunLiftsNothing(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	l := r.loop(w.ID)
	if r.work(w.ID).Phase != registry.PRWorkHeld || l.Attention == nil {
		t.Fatalf("the loop is %s with attention %+v, want it held for your calls", r.work(w.ID).Phase, l.Attention)
	}
	seen := fixwork.AttentionMessage(l.Attention.Why)
	raises := len(r.reqs.attentions(t))
	if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: "an older attention", DryRun: true}); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, "needs you for something else since you looked") {
		t.Fatalf("the dry run on an attention you did not see: %s %q", q.State, q.Result)
	}
	q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: seen, DryRun: true})
	if q.State != registry.RequestDone ||
		q.Result != "dry run: would have magnum lift the attention of example/shop#7: you did what the fixer left, with no new round" {
		t.Fatalf("the dry run of --done: %s %q", q.State, q.Result)
	}
	if got, l := r.work(w.ID), r.loop(w.ID); got.Phase != registry.PRWorkHeld || !l.Attention.Lifted.IsZero() ||
		len(r.reqs.attentions(t)) != raises || len(r.events(0, "fix.acknowledged")) != 0 {
		t.Fatalf("after the dry run: %s, lifted %v, %d attention requests (want %d); want nothing changed", got.Phase, l.Attention.Lifted,
			len(r.reqs.attentions(t)), raises)
	}
	if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: seen}); q.State != registry.RequestDone || r.work(w.ID).Phase != registry.PRWorkIdle {
		t.Fatalf("--done: %s %q, the loop %s", q.State, q.Result, r.work(w.ID).Phase)
	}
}

// The new fields are optional JSON (omitempty), so a request without them
// is the bytes a CLI before them sends and any factory build reads; one
// that sets them is refused by a factory build that predates them, whose
// decode refuses a field it does not know, so it never does a dry run's or
// a drop's work as a switch, a --done or a merge (the reviewer's H5 on
// T7b's brief).
func TestTheNewRequestFieldsAreOptionalAndAnOlderDaemonRefusesThem(t *testing.T) {
	// The payloads as the factory before them decoded them.
	type oldSwitch struct {
		PRRef
		Surface string `json:",omitempty"`
	}
	type oldDone struct {
		PRRef
		Seen    string
		Surface string `json:",omitempty"`
	}
	type oldMerge struct {
		PRRef
		DryRun  bool      `json:",omitempty"`
		Asked   *FixAsked `json:",omitempty"`
		Surface string    `json:",omitempty"`
	}
	for _, tc := range []struct {
		kind       string
		without    any
		with       any
		old        func() any
		field, key string
	}{
		{ReqFixOff, FixSwitchPayload{PRRef: shopPR}, FixSwitchPayload{PRRef: shopPR, DryRun: true}, func() any { return &oldSwitch{} }, `"DryRun"`,
			"DryRun"},
		{ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: "a1b2c3"}, FixDonePayload{PRRef: shopPR, Seen: "a1b2c3", DryRun: true},
			func() any { return &oldDone{} }, `"DryRun"`, "DryRun"},
		{ReqMergeParent, MergeParentPayload{PRRef: shopPR}, MergeParentPayload{PRRef: shopPR, Drop: true}, func() any { return &oldMerge{} },
			`"Drop"`, "Drop"},
	} {
		without, err := json.Marshal(tc.without)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(without), tc.key) {
			t.Errorf("%s without %s: %s, want no such key", tc.kind, tc.key, without)
		}
		if err := decode(registry.Request{ID: 4, Kind: tc.kind, Payload: without}, tc.old()); err != nil {
			t.Errorf("%s without %s, decoded by the build before it: %v", tc.kind, tc.key, err)
		}
		with, err := json.Marshal(tc.with)
		if err != nil {
			t.Fatal(err)
		}
		want := "request 4 (" + tc.kind + "): this factory daemon predates " + tc.field
		if err := decode(registry.Request{ID: 4, Kind: tc.kind, Payload: with}, tc.old()); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s with %s, decoded by the build before it: %v, want %q", tc.kind, tc.key, err, want)
		}
	}
}
