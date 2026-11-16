package factory

import (
	"os"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// `magnum fix --done` on a merge the factory holds for your y (doneFix; the
// review of T4c.2, its ruling 1): its attention asks P's y, never --done.

// doneOnShop sends `magnum fix --done` on the shop PR with the attention
// its loop's record holds now as the one you saw.
func (r *parentRig) doneOnShop() registry.Request {
	r.t.Helper()
	l := r.loop(r.shopWork().ID)
	return r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: fixwork.AttentionMessage(l.Attention.Why)})
}

// wantDoneRefusedOnTheHeldMerge fails unless q, a --done on the shop PR,
// was refused in the engine's words for an attention that asks something
// else than your calls, and nothing changed: the loop still held for you,
// its attention not lifted (no lift asked of magnum) and the held merge as
// it was.
func (r *parentRig) wantDoneRefusedOnTheHeldMerge(q registry.Request, attention, raw string) {
	r.t.Helper()
	const words = "the factory's fix loop on example/shop#7 asks for something else than calls you can mark done ("
	const after = "): `magnum status example/shop#7` says what; nothing changed"
	if q.State != registry.RequestFailed || !strings.HasPrefix(q.Result, words+attention) || !strings.HasSuffix(q.Result, after) {
		r.t.Fatalf("magnum fix --done: %s %q, want %q…%q", q.State, q.Result, words+attention, after)
	}
	w := r.shopWork()
	if l := r.loop(w.ID); w.Phase != registry.PRWorkHeld || l.Attention == nil || !l.Attention.Lifted.IsZero() {
		r.t.Fatalf("after the refusal the loop is %s with attention %+v, want it held for you, its attention up", w.Phase, l.Attention)
	}
	for _, a := range r.reqs.attentions(r.t) {
		if !a.Raise {
			r.t.Fatalf("magnum was asked to lift the attention: %+v", a)
		}
	}
	if got := r.heldRaw(); got != raw {
		r.t.Fatalf("the held merge's record %q, want it as it was (%q)", got, raw)
	}
	if evs := r.events(0, "fix.acknowledged"); len(evs) != 0 {
		r.t.Fatalf("fix.acknowledged %+v", evs)
	}
}

// A loop held for you with "merge ready" (the fixer's merge the factory
// holds for your y) is no call you can mark done: --done is refused in the
// engine's words, naming the attention, and changes nothing. P pushes the
// merge, `magnum merge-parent --drop` drops it.
func TestDoneIsRefusedOnAMergeHeldForYourY(t *testing.T) {
	r := holdMerged(t)
	r.wantDoneRefusedOnTheHeldMerge(r.doneOnShop(), "fix: merge ready: fx-fixer merged master at c0c0c0c and resolved 5 conflicts.",
		r.heldRaw())
}

// Each half of the refusal alone: the attention's words say "merge ready"
// with no record of the merge (a crash between the loop's end and its
// record, which the sweep removed), and a record of a held merge stands
// beside an attention of calls alone (which --done takes otherwise).
func TestDoneIsRefusedOnTheMergeReadyWordsAndOnAStandingHeldMergeEachAlone(t *testing.T) {
	t.Run("the words alone", func(t *testing.T) {
		r := holdMerged(t)
		if err := os.Remove(r.e.heldPath(r.shopWork())); err != nil {
			t.Fatal(err)
		}
		r.wantDoneRefusedOnTheHeldMerge(r.doneOnShop(), "fix: merge ready: fx-fixer merged master", "")
	})
	t.Run("the record alone", func(t *testing.T) {
		r := holdMerged(t)
		w := r.shopWork()
		l := r.loop(w.ID)
		calls := "fix: 1 finding needs your call (P1 app/models/offer.rb:42): " + r.reportOf("r-fix-1")
		l.Attention.Why = calls
		if err := r.e.writeLoop(w, l); err != nil {
			t.Fatal(err)
		}
		r.wantDoneRefusedOnTheHeldMerge(r.doneOnShop(), "fix: 1 finding needs your call (P1 app/models/offer.rb:42): ", r.heldRaw())
	})
}
