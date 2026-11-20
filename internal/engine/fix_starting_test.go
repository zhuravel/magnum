package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/prstatus"
)

// The factory's loop that has sent no turn yet (factoryread.Lease.Starting)
// still holds magnum's round on the PR (FS7): its lease and its phase
// fixing hold it, since its claim can go through at any tick. The round's
// wait says the loop waits to start, never that a fixer works.
func TestAnUnstartedLoopWhoseClaimWaitsStillHoldsMagnumsRound(t *testing.T) {
	lease := &fakeLease{}
	lease.set(FixLease{Fixing: true, Phase: FixPhaseFixing, Head: "b2", Cycle: 1, Cap: 3, Starting: true, StartWait: fixwork.StartWaitCheckout}, nil)
	h := leaseHarness(t, lease)
	rounds := len(h.rd.all())
	h.tick()
	if got := len(h.rd.all()); got != rounds {
		t.Fatalf("rounds = %d, want %d: a round started while the factory's loop waits to start", got, rounds)
	}
	if w := waitOf(t, h, 2); w.Reason != WaitFixing || w.Subject != waitFactory ||
		w.Detail != "the factory's fix loop (starting, cycle 1 of 3: its checkout is not free yet)" {
		t.Errorf("wait = %+v, want the factory's loop that waits to start", w)
	}
}

// The factory part's Fix loop row says a loop that waits to start, with why
// from the status file's fixed words (prstatus.FixStarting, its Waits).
func TestTheFactoryPartSaysALoopThatWaitsToStart(t *testing.T) {
	got := factoryFix(prstatus.FixLoop{State: prstatus.FixStarting, Cycle: 1, Waits: prstatus.FixWaitCheckout})
	if got != "starting: its checkout is not free yet, cycle 1" {
		t.Fatalf("the Fix loop row = %q", got)
	}
}

// The status comment of a PR whose factory loop has sent no turn yet says
// that the automatic fixes wait to start, with why in fixed words, never
// that they are applied; once the loop's first turn went out it says they
// are.
func TestTheStatusCommentDoesNotSayFixingBeforeTheFactorysFirstTurn(t *testing.T) {
	lease := &fakeLease{}
	h := newHarness(t, statusOn, func(h *harness) { h.d.FixLeaseOf = lease.reader(h.clock.Now) })
	pr := h.statusReviewed()
	postedLine := "Review of `a1b2c3d` posted " + utcClock(*pr.ReviewedAt) + ": " + reviewURL(7, *pr.LastReviewID)
	owner, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: h.clock.Now(), By: "magnum fix --handover"}.Value()
	if err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, fixwork.KVPRFixOwner(pr.ID), owner)
	starting := FixLease{Fixing: true, Phase: FixPhaseFixing, Head: statusHead, Cycle: 1, Cap: 3, Starting: true,
		StartWait: fixwork.StartWaitEarlierFixer}
	lease.set(starting, nil)
	h.advance(2 * time.Minute)
	h.tick()
	c := h.statusComment(7)
	want := postedLine + "\n- [ ] Automatic fixes wait to start, cycle 1 of 3: the fixer an earlier loop left still works in its checkout\n"
	if !strings.Contains(c.body, want) || strings.Contains(c.body, "Applying automatic fixes") {
		t.Fatalf("the comment\n%s\nwant the posted line, then %q", c.body, want)
	}
	started := starting
	started.Starting, started.StartWait = false, ""
	lease.set(started, nil)
	h.advance(2 * time.Minute)
	h.tick()
	if c := h.statusComment(7); !strings.Contains(c.body, postedLine+"\n- [ ] Applying automatic fixes, cycle 1 of 3\n") {
		t.Fatalf("the comment once the turn went out\n%s\nwant the fixes applied", c.body)
	}
}
