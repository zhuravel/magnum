package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's start on a person's review beside what a loop held for you
// left (fixwork's left.go; DECISIONS "A person's new change request starts
// a fix loop beside what an earlier loop left you").

// leftLocal is the held loop's "## Needs you" entry of a local review's
// finding, which no thread carries.
const leftLocal = "F1 P2 docs/adr.md:29: took the safer option; the review leaves the choice to you"

// heldOnLeft makes the shop PR's work a loop held for you at cycle 2 of 5
// whose end asked entries (its report heldLoopReport), the attention
// magnum's row holds, with magnum's clean review of the head handed to that
// loop; it returns the attention's words.
func (r *lookRig) heldOnLeft(entries ...string) string {
	r.t.Helper()
	asked := r.clock.Now().Add(-10 * time.Minute).UTC()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 2)
		u.Set("cap", 5)
	}); err != nil {
		r.t.Fatal(err)
	}
	r.w = r.work(r.w.ID)
	why := "fix: " + fixwork.LoopNeedsText(nil, entries, nil, heldLoopReport, shopPage, "example/shop#7", true)
	if err := r.e.writeLoop(r.w, fixLoop{Work: r.w.ID, StartedAt: asked.Add(-time.Hour), By: "autofix", Report: heldLoopReport, NeedsYou: entries,
		Ended: causeNeedsYou, Attention: &loopAttention{Why: why, Cause: causeNeedsYou, Calls: true, Request: 1, At: asked, Answered: asked}}); err != nil {
		r.t.Fatal(err)
	}
	msg := fixwork.AttentionMessage(why)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, &msg, attention.KindFix
	})
	r.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")}})
	return msg
}

// On 2026-12-10 an own PR's loop ended needing you for a local review's
// finding (F1) alone, and a colleague's change request that came after
// waited 33 minutes behind it, until `magnum fix --done`. The look now
// starts a loop on the change request at once: its words name the finding
// that waits, the loop carries the finding to its end, the PR's row says
// it waits while the loop runs, and the loop's end asks it again.
func TestAPersonsChangeRequestStartsAtOnceBesideWhatAHeldLoopLeft(t *testing.T) {
	r, look := newLookSettle(t)
	look.heldOnLeft(leftLocal)
	look.reviewsAre(lookChangeRequest(9001, r.clock.Now().Add(-20*time.Minute)))
	r.fixTick()
	look.wantAutofixLoop()
	if evs := r.eventsWith("autofix.open", "1 finding a loop left waits for you (local finding F1 P2 docs/adr.md:29)"); len(evs) != 1 {
		t.Errorf("autofix.open %+v, want the start to name what the held loop left", r.events(0, "autofix.open"))
	}
	l := r.loop(look.w.ID)
	if !slices.ContainsFunc(l.Carried, func(c fixwork.FixCarry) bool { return slices.Contains(c.NeedsYou, leftLocal) }) {
		t.Errorf("the loop carries %+v, want the held loop's finding", l.Carried)
	}
	r.endTurnWith("") // its fixer answered the change request and pushed nothing
	as := r.reqs.attentions(r.t)
	if len(as) == 0 || !strings.Contains(as[len(as)-1].Why, "local finding F1 P2 docs/adr.md:29") {
		t.Errorf("attentions %+v, want the loop's end to ask the finding again", as)
	}
}

// A held loop whose attention is the re-review's unmatched defaults, with a
// local finding of its last cycle after them, holds the start beside a
// person's change request: the loop that started would be handed magnum's
// review and the unmatched findings that the held end waits on you for.
// Only a hold on the calls alone (heldOnCalls) lets a loop start beside it.
// Mutant: loopLeft reading the cause alone (a fixer starts).
func TestAHoldOnTheUnmatchedDefaultsStillHoldsAPersonsChangeRequest(t *testing.T) {
	r, look := newLookSettle(t)
	look.heldOnLeft(leftLocal)
	l := r.loop(look.w.ID)
	unmatchedEnd(t, &l)
	if err := r.e.writeLoop(look.w, l); err != nil {
		t.Fatal(err)
	}
	msg := fixwork.AttentionMessage(l.Attention.Why)
	look.edit(shopPR, func(fl *FixLook) {
		fl.PR.State, fl.PR.LastError, fl.Attention = store.PRNeedsAttention, &msg, attention.KindFix
	})
	look.reviewsAre(lookChangeRequest(9001, r.clock.Now().Add(-20*time.Minute)))
	r.fixTick()
	if n := look.fixersOf(shopPR); n != 0 {
		t.Errorf("%d fixers started beside a hold on the unmatched defaults", n)
	}
	look.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
}

// A held loop's call in magnum's own thread still holds the start beside a
// person's change request, as before: magnum's review keeps that finding
// open, and a new loop's fixer would be handed it again.
func TestACallInMagnumsThreadStillHoldsAPersonsChangeRequest(t *testing.T) {
	r, look := newLookSettle(t)
	look.heldOnLeft("4400000911 P2 app/models/offer.rb:43: not fixed. The author's call.")
	look.reviewsAre(lookChangeRequest(9001, r.clock.Now().Add(-20*time.Minute)))
	r.fixTick()
	look.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
	if n := look.fixersOf(shopPR); n != 0 {
		t.Errorf("%d fixers started beside a call in magnum's thread", n)
	}
}
