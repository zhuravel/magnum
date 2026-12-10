package factory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// claimRecreates says, for each fix claim of the look rig so far, whether
// it carried your ask to recreate the fix copy's databases.
func (r *lookRig) claimRecreates() []bool {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	return slices.Clone(r.copies.fix.recreates)
}

// Your ask to recreate the fix copy's databases (`magnum fix
// --recreate-dbs`, D) is taken only while failed starts of the reset class
// wait on you: after two, or after three of another class, it is refused
// (its dry run too) and nothing is queued or recorded. Once they wait, its
// dry run says what it would do and changes nothing; the ask records itself
// in the look's ledger and queues your fix, which ends the backoff and the
// wait. The claim that carries it ends it, ok or failed; a claim that waits
// for a free copy keeps it for the next one.
func TestYourAskToRecreateTheCopysDatabasesIsTakenOnlyWhileResetFailuresWaitOnYou(t *testing.T) {
	r := newStartFailsRig(t)
	ask := func(dry bool) registry.Request {
		return r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true, DryRun: dry})
	}
	refused := func(when string) {
		t.Helper()
		for _, dry := range []bool{true, false} {
			if q := ask(dry); q.State != registry.RequestFailed || !strings.Contains(q.Result, "only after 3 failed starts in a row of its fix "+
				"because "+startCauseResetDB+", and none wait on you") || !strings.Contains(q.Result, "nothing was queued") {
				t.Fatalf("%s, dry run %v: %s %q, want refused", when, dry, q.State, q.Result)
			}
		}
		if w := r.work(r.w.ID); w.Ledger.Recreate != nil || w.Phase != registry.PRWorkIdle {
			t.Fatalf("%s: the ask %+v, phase %s; want none recorded and nothing queued", when, w.Ledger.Recreate, w.Phase)
		}
	}
	r.failStarts(errResetFails, 2)
	refused("after two failed resets")

	r.failStarts(errResetFails, 1)
	if q := ask(true); q.State != registry.RequestDone || !strings.HasPrefix(q.Result, "would queue a fix of example/shop#7 whose claim "+
		"first recreates the databases of the fix copy it takes") {
		t.Fatalf("the dry run: %s %q", q.State, q.Result)
	}
	if w := r.work(r.w.ID); w.Ledger.Recreate != nil || w.Phase != registry.PRWorkIdle || !w.Ledger.StartFail.OnYou(headA) {
		t.Fatalf("after the dry run: the ask %+v, phase %s, backoff %+v; want nothing changed", w.Ledger.Recreate, w.Phase, w.Ledger.StartFail)
	}
	asked := r.clock.Now()
	if q := ask(false); q.State != registry.RequestDone || !strings.Contains(q.Result, "queued a fix of example/shop#7") ||
		!strings.Contains(q.Result, "its claim first recreates the databases of the fix copy it takes, then loads the schema") {
		t.Fatalf("the ask: %s %q", q.State, q.Result)
	}
	w := r.work(r.w.ID)
	if w.Ledger.Recreate == nil || !w.Ledger.Recreate.At.Equal(asked.UTC()) || w.Ledger.StartFail != nil || w.Phase != registry.PRWorkQueued {
		t.Fatalf("after the ask: the ask %+v, backoff %+v, phase %s; want the ask recorded, the backoff ended, the fix queued",
			w.Ledger.Recreate, w.Ledger.StartFail, w.Phase)
	}
	if n, ok := r.startFailsNeed(); ok {
		t.Fatalf("the wait after your ask: %+v, want it ended", n)
	}

	before := len(r.claimRecreates())
	r.copies.mu.Lock()
	r.copies.fix.claimErr = noCopy{what: "all 2 busy"}
	r.copies.mu.Unlock()
	r.fixTick()
	if got := r.claimRecreates(); len(got) != before+1 || !got[before] || r.ledger().Recreate == nil {
		t.Fatalf("a claim that waits for a copy: carried %v, the ask after it %+v; want it carried and kept", got[before:], r.ledger().Recreate)
	}
	r.failingClaims(errResetFails)
	r.clock.Add(claimBackoff(1))
	r.fixTick()
	if got := r.claimRecreates(); len(got) != before+2 || !got[before+1] || r.ledger().Recreate != nil {
		t.Fatalf("a claim that fails: carried %v, the ask after it %+v; want it carried and ended", got[before:], r.ledger().Recreate)
	}
}

// Failed starts of another class than the reset of the copy's databases
// take no ask to recreate them, however many wait on you: your fix retries.
func TestFailedStartsOfAnotherClassTakeNoAskToRecreateTheDatabases(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errDBRefused, 3)
	if f := r.ledger().StartFail; !f.OnYou(headA) || f.Cause == startCauseResetDB {
		t.Fatalf("the backoff %+v, want three failures of another class on you", f)
	}
	q := r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "`magnum fix example/shop#7` retries") || r.ledger().Recreate != nil {
		t.Fatalf("the ask: %s %q, recorded %+v; want refused, naming your fix", q.State, q.Result, r.ledger().Recreate)
	}
}

// A fix claim that carries your ask recreates the databases of the fix
// copy it takes, after the copy's guard: the copy's own list alone, through
// its pool's drop guard (another copy's databases stay as they are), each
// recreation said with your ask as its reason, then reset_db's load on the
// empty databases, as the claim's step recreate_dbs_asked; the claim goes
// through with the schema loaded. A claim with no ask, or with an ask made
// at another head than the claim's, of a copy whose databases read at the
// code's versions, recreates and loads nothing.
func TestAFixClaimThatCarriesYourAskRecreatesItsCopysDatabasesThenLoadsTheSchema(t *testing.T) {
	r := newFixRig(t, 2, 1)
	head := r.pushPR(r.origin, 7, "fix.txt", "v1\n")
	w := r.prWork("talkable/talkable", 7)
	if fc := r.claimFix(w); fc.Name != "factory3" {
		t.Fatalf("the fix claimed %s, want fix copy factory3", fc.Name)
	}
	r.releaseFix(w)
	r.dbs.set(baseMigration, "talkable_development__factory9", "other_development__factory3") // not the copy's
	loads := func() int { return len(r.calls("bin/rails db:schema:load", "")) }
	before := loads()
	r.claimFix(w)
	if got := r.dbs.recreates(); len(got) != 0 || loads() != before {
		t.Fatalf("a claim with no ask recreated %v and loaded %d times, want nothing", got, loads()-before)
	}
	r.releaseFix(w)

	w.Ledger.Recreate = &fixwork.RecreateAsk{At: r.clock.Now(), Head: headB} // asked at another head
	r.claimFix(w)
	if got := r.dbs.recreates(); len(got) != 0 || loads() != before {
		t.Fatalf("a claim with an ask of another head recreated %v and loaded %d times, want nothing", got, loads()-before)
	}
	r.releaseFix(w)

	w.Ledger.Recreate = &fixwork.RecreateAsk{At: r.clock.Now(), Head: head}
	r.claimFix(w)
	want := []string{"talkable_development__factory3", "talkable_test__factory3"}
	if got := r.dbs.recreates(); !slices.Equal(got, want) {
		t.Fatalf("recreated %v, want the copy's own %v", got, want)
	}
	if v := r.dbs.get("talkable_development__factory9"); v != baseMigration {
		t.Fatalf("another copy's database is at %q, want it untouched", v)
	}
	if n := loads() - before; n != 1 || r.dbs.get(want[0]) != baseMigration {
		t.Fatalf("reset_db loaded %d times, %s at %q; want one load of the schema", n, want[0], r.dbs.get(want[0]))
	}
	a, err := r.st.OpenAssignmentBySlot(r.ctx, r.slot("factory3").ID)
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("slot:factory3:fix:%d:%s", a.ID, textx.ShortSHA(head))
	if got := r.stepPhases(subject)[recreateAskedStep]; !slices.Equal(got, []string{"begin", "ok"}) {
		t.Fatalf("%s phases %v, want begin and ok", recreateAskedStep, got)
	}
	if got := r.stepPhases("slot:factory3:recreate_dbs")["recreate_dbs"]; !slices.Equal(got, []string{"begin", "ok"}) {
		t.Fatalf("recreate_dbs phases %v, want begin and ok", got)
	}
	if evs := r.resetEvents("factory3"); !slices.Contains(evs, "info: "+recreateAskedWhy+": recreate_dbs, then reset_db") {
		t.Fatalf("reset_db events %q, want the recreation naming your ask", evs)
	}
}

// Your ask to recreate the fix copy's databases lives only as long as the
// wait it answered, at the head it was asked at (the reviewer's P2-1 on
// W0.5): your stop of the fix it queued, fix off, or a push the look sees
// drops it, so a later claim, on any head, recreates nothing. An ask after
// a push (magnum's registry reads the PR at another head than the failed
// starts') is refused, and nothing is recorded or queued.
func TestYourAskToRecreateEndsWithTheWaitItAnswered(t *testing.T) {
	asked := func(t *testing.T) *lookRig {
		t.Helper()
		r := newStartFailsRig(t)
		r.failStarts(errResetFails, 3)
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true}); q.State != registry.RequestDone {
			t.Fatalf("the ask: %s %q", q.State, q.Result)
		}
		if a := r.ledger().Recreate; a == nil || a.Head != headA {
			t.Fatalf("the ask %+v, want it recorded at %s", a, textx.ShortSHA(headA))
		}
		return r
	}
	noRecreate := func(t *testing.T, r *lookRig, when string) {
		t.Helper()
		if a := r.ledger().Recreate; a != nil {
			t.Fatalf("%s: the ask %+v stays, want it dropped", when, a)
		}
		before := len(r.claimRecreates())
		r.failingClaims(errResetFails)
		r.clock.Add(24 * time.Hour)
		r.fixTick()
		if got := r.claimRecreates()[before:]; slices.Contains(got, true) {
			t.Fatalf("%s: later claims carried %v, want no recreation", when, got)
		}
	}
	t.Run("your stop", func(t *testing.T) {
		r := asked(t)
		if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("the stop: %s %q", q.State, q.Result)
		}
		noRecreate(t, r, "after your stop")
	})
	t.Run("fix off", func(t *testing.T) {
		r := asked(t)
		if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("fix off: %s %q", q.State, q.Result)
		}
		if q := r.ask(ReqFixOn, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("fix on: %s %q", q.State, q.Result)
		}
		noRecreate(t, r, "after fix off and on")
	})
	t.Run("a push", func(t *testing.T) {
		r := asked(t)
		r.edit(shopPR, func(l *FixLook) { l.PR.HeadSHA = headB })
		r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB })
		r.fixTick()
		noRecreate(t, r, "after a push")
	})
	t.Run("a start refused for good", func(t *testing.T) { // the reviewer's P3-1 on e6316b30
		r := asked(t)
		before := len(r.claimRecreates())
		r.fixes.mu.Lock()
		fp := r.fixes.prs[shopPR]
		fp.HasReview = false
		r.fixes.prs[shopPR] = fp
		r.fixes.mu.Unlock()
		r.fixTick()
		if evs := r.eventsWith("fix.refused", "magnum has posted no review of the PR"); len(evs) == 0 {
			t.Fatalf("fix.refused %+v, want your fix's start refused for good", r.events(0, "fix.refused"))
		}
		if got := r.claimRecreates()[before:]; slices.Contains(got, true) {
			t.Fatalf("claims after the refusal carried %v, want no recreation", got)
		}
		noRecreate(t, r, "after a start refused for good")
	})
	t.Run("a push between the ask's read and its fix's", func(t *testing.T) { // the reviewer's P3-2 on e6316b30
		r := newStartFailsRig(t)
		r.failStarts(errResetFails, 3)
		r.fixes.mu.Lock()
		fp := r.fixes.prs[shopPR] // magnum's registry read again by the fix: the PR at a push its review reviewed
		fp.Head, fp.Review.SHA = headB, headB
		r.fixes.prs[shopPR] = fp
		r.fixes.mu.Unlock()
		q := r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true})
		if q.State != registry.RequestDone || strings.Contains(q.Result, "its claim first recreates") ||
			!strings.Contains(q.Result, "your ask to recreate the fix copy's databases is dropped") {
			t.Fatalf("the ask: %s %q; want the fix queued, saying the ask is dropped and not that its claim recreates", q.State, q.Result)
		}
		if a := r.ledger().Recreate; a != nil {
			t.Fatalf("the ask %+v after the push, want none", a)
		}
	})
	t.Run("an ask after a push", func(t *testing.T) {
		r := newStartFailsRig(t)
		r.failStarts(errResetFails, 3)
		r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB })
		for _, dry := range []bool{true, false} {
			q := r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true, DryRun: dry})
			if q.State != registry.RequestFailed || !strings.Contains(q.Result, "moved to bbbbbbb") || !strings.Contains(q.Result, "nothing was queued") {
				t.Fatalf("dry run %v: %s %q, want refused for the push", dry, q.State, q.Result)
			}
		}
		if w := r.work(r.w.ID); w.Ledger.Recreate != nil || w.Phase != registry.PRWorkIdle {
			t.Fatalf("the ask %+v, phase %s; want none recorded and nothing queued", w.Ledger.Recreate, w.Phase)
		}
	})
}

// Your ask to recreate the fix copy's databases goes with the queued fix that
// carried it when the fix's start drops it (the reviewer's P3-1 on e6316b30):
// a head that moved under the queued fix (dropStart), and the PR taken out of
// the factory's fixes while the fix waits in line (dropQueued). No later claim
// at the same head recreates the databases unasked.
func TestYourAskToRecreateGoesWithTheQueuedFixTheStartDrops(t *testing.T) {
	asked := func(t *testing.T) *lookRig {
		t.Helper()
		r := newStartFailsRig(t)
		r.failStarts(errResetFails, 3)
		r.busyClaims(true) // the queued fix waits in line, its ask recorded
		if q := r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true}); q.State != registry.RequestDone {
			t.Fatalf("the ask: %s %q", q.State, q.Result)
		}
		if a := r.ledger().Recreate; a == nil || a.Head != headA {
			t.Fatalf("the ask %+v, want it recorded at %s", a, textx.ShortSHA(headA))
		}
		return r
	}
	noRecreate := func(t *testing.T, r *lookRig, when string) {
		t.Helper()
		if a := r.ledger().Recreate; a != nil {
			t.Fatalf("%s: the ask %+v stays, want it dropped", when, a)
		}
	}
	t.Run("a head that moved under the queued fix", func(t *testing.T) {
		r := asked(t)
		r.fixes.mu.Lock()
		fp := r.fixes.prs[shopPR] // magnum's registry reads the PR at a push, which the look has not seen yet
		fp.Head, fp.Review.SHA = headB, headB
		r.fixes.prs[shopPR] = fp
		r.fixes.mu.Unlock()
		r.busyClaims(false)
		r.fixTick()
		if evs := r.eventsWith("fix.dropped", "the head moved to bbbbbbb"); len(evs) == 0 {
			t.Fatalf("fix.dropped %+v, want the queued fix dropped for the push", r.events(0, "fix.dropped"))
		}
		noRecreate(t, r, "after the queued fix was dropped")
	})
	t.Run("the PR taken out of the factory's fixes while the fix waits", func(t *testing.T) {
		r := asked(t)
		if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.FixOff(&fixwork.FixOff{Since: r.clock.Now(), By: "magnum fix --off"})
		}); err != nil {
			t.Fatal(err)
		}
		r.busyClaims(false)
		r.fixTick()
		if evs := r.eventsWith("fix.refused", "you took the PR out of the factory's fixes"); len(evs) == 0 {
			t.Fatalf("fix.refused %+v, want the queued fix dropped for your fix off", r.events(0, "fix.refused"))
		}
		noRecreate(t, r, "after the queued fix was dropped")
	})
}

// Your ask to recreate the fix copy's databases is bound to the head magnum's
// registry reads now: a registry that cannot say it, or has the PR no longer
// open, refuses the ask (its dry run too), and nothing is recorded or queued
// (the reviewer's P2-1 on W0.5).
func TestYourAskToRecreateIsRefusedWhenMagnumsRegistryCannotSayTheHeadOrHasThePRClosed(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(c *FixCIPR)
		want string
	}{
		{"a registry that cannot say", func(c *FixCIPR) { c.NoRegistry = true }, "cannot say the PR's head now"},
		{"the PR no longer open", func(c *FixCIPR) { c.PR.GHState = store.GHClosed }, "has the PR no longer open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newStartFailsRig(t)
			r.failStarts(errResetFails, 3)
			r.fixes.setCI(c.edit)
			for _, dry := range []bool{true, false} {
				q := r.ask(ReqFix, FixPayload{PRRef: shopPR, RecreateDBs: true, DryRun: dry})
				if q.State != registry.RequestFailed || !strings.Contains(q.Result, c.want) || !strings.Contains(q.Result, "nothing was queued") {
					t.Fatalf("dry run %v: %s %q, want refused: %s", dry, q.State, q.Result, c.want)
				}
			}
			if w := r.work(r.w.ID); w.Ledger.Recreate != nil || w.Phase != registry.PRWorkIdle {
				t.Fatalf("the ask %+v, phase %s; want none recorded and nothing queued", w.Ledger.Recreate, w.Phase)
			}
		})
	}
}

// Your fix off ends your ask to recreate the fix copy's databases at once, and
// your stop of a work that runs no loop does too, not only the fix on that comes
// later (the reviewer's P2-1 on W0.5).
func TestYourFixOffAndYourStopOfAnIdleWorkEndYourAskToRecreate(t *testing.T) {
	seeded := func(t *testing.T) *lookRig {
		t.Helper()
		r := newStartFailsRig(t)
		r.failStarts(errResetFails, 3)
		l := r.ledger()
		l.Recreate = &fixwork.RecreateAsk{At: r.clock.Now().UTC(), Head: headA}
		r.seedLedger(l)
		return r
	}
	t.Run("fix off", func(t *testing.T) {
		r := seeded(t)
		if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
			t.Fatalf("fix off: %s %q", q.State, q.Result)
		}
		if a := r.ledger().Recreate; a != nil {
			t.Fatalf("the ask %+v after fix off, want none", a)
		}
	})
	t.Run("a stop of an idle work", func(t *testing.T) {
		r := seeded(t)
		if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone || !strings.Contains(q.Result, "no fix loop runs") {
			t.Fatalf("the stop: %s %q, want no loop to stop", q.State, q.Result)
		}
		if a := r.ledger().Recreate; a != nil {
			t.Fatalf("the ask %+v after the stop, want none", a)
		}
	})
}

// Your fix keeps your ask to recreate the fix copy's databases only at the head
// it was asked at, and ends the stop's hold and the backoff either way; `--on`
// (no head) keeps none (the reviewer's P2-1 on W0.5).
func TestYourFixEndsYourAskToRecreateUnlessItIsQueuedAtTheHeadItWasAskedAt(t *testing.T) {
	for _, c := range []struct {
		name, head string
		kept, only bool // only: the ask alone, with no stop and no backoff beside it
	}{
		{"the head it was asked at", headA, true, false}, {"another head", headB, false, false}, {"no head (fix on)", "", false, false},
		{"the ask alone, at another head", headB, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newStartFailsRig(t)
			r.failStarts(errResetFails, 3)
			l := r.ledger()
			l.Recreate, l.Stopped = &fixwork.RecreateAsk{At: r.clock.Now().UTC(), Head: headA}, &fixwork.StopHold{Head: headA, At: r.clock.Now().UTC()}
			if c.only {
				l.Stopped, l.StartFail = nil, nil
			}
			r.seedLedger(l)
			r.e.endAutofixHolds(r.ctx, r.work(r.w.ID), c.head)
			got := r.ledger()
			if (got.Recreate != nil) != c.kept || got.StartFail != nil || got.Stopped != nil {
				t.Fatalf("the ledger after your fix at %q: ask %+v, backoff %+v, stop %+v; want the ask kept %v and the backoff and the stop ended",
					c.head, got.Recreate, got.StartFail, got.Stopped, c.kept)
			}
		})
	}
}
