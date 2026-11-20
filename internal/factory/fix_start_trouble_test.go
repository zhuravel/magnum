package factory

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
)

// busyClaims has every fix claim of rig h find no checkout free, or, with
// free, take the checkout again.
func (h *harness) busyClaims(busy bool) {
	h.copies.mu.Lock()
	defer h.copies.mu.Unlock()
	h.copies.fix.claimErr = nil
	if busy {
		h.copies.fix.claimErr = noCopy{what: "all 2 busy"}
	}
}

// startAttentions are the requests of magnum's attention a loop that cannot
// start made (fixwork.AttentionPayload of cause unstarted), raises and lifts.
func startAttentions(t *testing.T, r *settleRig) []fixwork.AttentionPayload {
	t.Helper()
	var out []fixwork.AttentionPayload
	for _, a := range r.reqs.attentions(t) {
		if a.Cause == causeUnstarted {
			out = append(out, a)
		}
	}
	return out
}

// A loop whose first turn has waited longer than the fixer's own time limit
// (an hour) raises one attention on the PR by request, naming why it waits
// and what to do, with one alert, never once per tick; it lifts once the
// turn goes out. The control, a loop whose turn goes out within the hour,
// raises none.
func TestALoopThatCannotStartForAnHourRaisesOneAttention(t *testing.T) {
	t.Run("control: it starts within the hour", func(t *testing.T) {
		r := newSettleRig(t)
		r.fixes.handOver(shopPR)
		r.busyClaims(true)
		r.queueFix(shopPR, headA)
		r.fixTick()
		r.clock.Add(50 * time.Minute)
		r.fixTick()
		r.busyClaims(false)
		r.clock.Add(claimRetryMax)
		r.fixTick()
		if n := len(r.rt.fixerStarts()); n != 1 {
			t.Fatalf("%d fixer starts, want the loop's turn within the hour", n)
		}
		r.clock.Add(time.Hour)
		r.fixTick()
		if a := startAttentions(t, r); len(a) != 0 {
			t.Fatalf("attention requests %+v for a loop that started in time, want none", a)
		}
	})
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.busyClaims(true)
	r.queueFix(shopPR, headA)
	r.fixTick()
	r.clock.Add(time.Hour - time.Minute)
	r.fixTick()
	if a := startAttentions(t, r); len(a) != 0 {
		t.Fatalf("attention requests %+v before the hour, want none", a)
	}
	r.clock.Add(time.Minute)
	r.fixTick()
	r.fixTick()
	r.clock.Add(10 * time.Minute)
	r.fixTick()
	a := startAttentions(t, r)
	if len(a) != 1 || !a[0].Raise || !strings.Contains(a[0].Why, "the fix loop has waited 1 hour to start (its checkout is not free yet)") ||
		!strings.Contains(a[0].Why, "`magnum abort example/shop#7` stops the loop") {
		t.Fatalf("attention requests %+v, want one raise naming why and what to do", a)
	}
	if evs := r.eventsWith("alert", "has waited 1 hour to start"); len(evs) != 1 {
		t.Fatalf("alerts %+v, want one", r.events(0, "alert"))
	}
	r.busyClaims(false)
	r.clock.Add(claimRetryMax)
	r.fixTick()
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once a checkout is free, want the loop's turn", n)
	}
	if a := startAttentions(t, r); len(a) != 2 || a[1].Raise || a[1].Why != a[0].Why {
		t.Fatalf("attention requests %+v, want the raise lifted once the turn went out", a)
	}
}

// The mark of a loop's raised attention is in its record (FS10): a factory
// restart after the hour raises no second attention and no second alert.
func TestARestartAfterTheHourRaisesNoSecondAttention(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.busyClaims(true)
	r.queueFix(shopPR, headA)
	r.fixTick()
	r.clock.Add(time.Hour)
	r.fixTick()
	if a := startAttentions(t, r); len(a) != 1 {
		t.Fatalf("attention requests %+v at the hour, want one", a)
	}
	r.restart()
	r.clock.Add(claimRetryMax)
	r.fixTick()
	r.fixTick()
	if a := startAttentions(t, r); len(a) != 1 {
		t.Fatalf("attention requests %+v after the restart, want still one", a)
	}
	if evs := r.eventsWith("alert", "has waited 1 hour to start"); len(evs) != 1 {
		t.Fatalf("alerts %+v after the restart, want still one", r.events(0, "alert"))
	}
}

// errDBRefused is the claim's failure of the live case: the machine's MySQL
// refuses the schema read of the fix copy's release.
var errDBRefused = errors.New("end the release of factory4: the schema read: dial tcp 127.0.0.1:3306: connect: connection refused")

// failingClaims has every fix claim of the look rig fail with err (nil:
// take the checkout).
func (r *lookRig) failingClaims(err error) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	r.copies.fix.claimErr = err
}

// autofixStarts counts the loops the look started on the shop PR.
func (r *lookRig) autofixStarts() int {
	return len(r.eventsWith("autofix.open", "autofix starts a fix loop"))
}

// A loop that ends as failed before its first turn went out (the live case:
// the machine's MySQL refused, and autofix started it again 7 seconds
// later, an alert each time) is not started again by autofix before its
// backoff: 5 minutes after the first failure, then doubled. The verdict says
// the backoff, its cause and its end.
func TestAFailedStartIsNotRetriedBeforeItsBackoff(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.failingClaims(errDBRefused)
	r.fixTick()
	if n := r.autofixStarts(); n != 1 {
		t.Fatalf("%d starts, want the first", n)
	}
	r.fixTick()
	r.clock.Add(fixwork.StartBackoffFirst - time.Second)
	r.fixTick()
	if n := r.autofixStarts(); n != 1 {
		t.Fatalf("%d starts within the backoff, want still the first", n)
	}
	r.wantOpen(fixwork.OpenWaits, "the fix loop's start failed at aaaaaaa (the machine's database refuses; 1 failure in a row): autofix starts it again at")
	r.clock.Add(time.Second)
	r.fixTick()
	if n := r.autofixStarts(); n != 2 {
		t.Fatalf("%d starts once the backoff passed, want a second", n)
	}
	if f := r.ledger().StartFail; f == nil || f.Fails != 2 || !f.Next.Equal(r.clock.Now().UTC().Add(2*fixwork.StartBackoffFirst)) {
		t.Fatalf("the backoff %+v after the second failure, want 10 minutes", f)
	}
}

// The backoff ends when a turn goes out: a start after it fails counts from
// one again.
func TestTheBackoffResetsWhenATurnGoesOut(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.failingClaims(errDBRefused)
	r.fixTick()
	if f := r.ledger().StartFail; f == nil || f.Fails != 1 {
		t.Fatalf("the backoff %+v after a failed start", f)
	}
	r.failingClaims(nil)
	r.clock.Add(fixwork.StartBackoffFirst)
	r.fixTick()
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 1 {
		t.Fatalf("%d fixers, want the turn out once the backoff passed", n)
	}
	if f := r.ledger().StartFail; f != nil {
		t.Fatalf("the backoff %+v after a turn went out, want none", f)
	}
}

// Failed starts of one head and cause raise one attention and one alert
// (FS16): three failed starts, each after its backoff, send one alert that
// names the cause, beside a fix.failed event each; magnum's PR row gets no
// attention, so autofix's backoff goes on by itself.
func TestRepeatedFailedStartsRaiseOneAttention(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.failingClaims(errDBRefused)
	r.fixTick()
	for _, wait := range []time.Duration{fixwork.StartBackoff(1), fixwork.StartBackoff(2)} {
		r.clock.Add(wait)
		r.fixTick()
	}
	if n := r.autofixStarts(); n != 3 {
		t.Fatalf("%d starts, want three", n)
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 3 {
		t.Fatalf("fix.failed %+v, want one per failed start", evs)
	}
	if evs := r.eventsWith("alert", endedEarlyLead); len(evs) != 1 || !strings.Contains(evs[0].Text, "the machine's database refuses") {
		t.Fatalf("alerts %+v, want one for the head and its cause, naming the cause", r.events(0, "alert"))
	}
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Fatalf("attention requests %+v, want none on magnum's row", a)
	}
}

// Your own fix is never held by the backoff (FS15): `magnum fix` during it
// starts the loop at once, and ends the backoff.
func TestAnOperatorsFixDuringTheBackoffStartsAtOnce(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.failingClaims(errDBRefused)
	r.fixTick()
	r.failingClaims(nil)
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); !strings.Contains(q.Result, "queued a fix") {
		t.Fatalf("your fix during the backoff: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 1 {
		t.Fatalf("%d fixers, want your fix's turn at once", n)
	}
	if f := r.ledger().StartFail; f != nil {
		t.Fatalf("the backoff %+v after your fix, want none", f)
	}
}
