package factory

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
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

// errResetFails is the live claim's failure: reset_db's schema load in the
// fix copy, which MySQL refuses, its error naming the copy's folder and a
// variable's value.
var errResetFails = errors.New("claim factory4 for example/shop#7: step slot:factory4:fix:1:aaaaaaa reset_db: step " +
	"slot:factory4:fix:1:aaaaaaa reset_db_load: bin/rails db:schema:load in factory4: exit status 1: load of " +
	"/Volumes/Work/copies/factory4/db/schema.rb failed (RAILS_ENV=development)\nMysql2::Error: Cannot drop table 'accounts' " +
	"referenced by a foreign key constraint")

// newStartFailsRig is the look rig on the shop PR with a colleague's
// thread to fix, which magnum's registry reads open at headA: what a wait
// on you counts against (fixAlertPR).
func newStartFailsRig(t *testing.T) *lookRig {
	t.Helper()
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixes.setCI(func(c *FixCIPR) {
		c.Found, c.PR.Number, c.PR.HeadSHA, c.PR.GHState, c.PR.State = true, shopPR.Number, headA, store.GHOpen, store.PRReviewed
	})
	return r
}

// failStarts has autofix start the shop PR's loop n times, each one once
// the backoff before it passed, each claim failing with err.
func (r *lookRig) failStarts(err error, n int) {
	r.t.Helper()
	r.failingClaims(err)
	for range n {
		if f := r.ledger().StartFail; f != nil && f.Next.After(r.clock.Now()) {
			r.clock.Add(f.Next.Sub(r.clock.Now()))
		}
		r.fixTick()
	}
}

// needsNow is what waits on you now, as needs.json lists it (no alert read).
func (r *lookRig) needsNow() []NeedItem {
	r.t.Helper()
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.e.needsOf(r.ctx, tasks, nil)
}

// startFailsNeed is the shop PR's item of what waits on you (false: none).
func (r *lookRig) startFailsNeed() (NeedItem, bool) {
	r.t.Helper()
	for _, n := range r.needsNow() {
		if n.Key == prLabel(shopPR) {
			return n, true
		}
	}
	return NeedItem{}, false
}

// startFailsAlerts are the alerts that failed starts wait on you.
func (r *lookRig) startFailsAlerts() []registry.Event {
	return r.eventsWith("alert", fixwork.StartFailsLead)
}

// The live case (W0.5): a fix loop whose claim failed in reset_db about a
// hundred times over nine days was never in NEEDS YOU, and autofix's
// backoff went on alone. Three failed starts in a row of one class on one
// head now wait on you: needs.json lists the PR by its key, naming the
// class, how many tries since when, the error's first line (with no path
// and no variable's value) and when autofix tries next, with your moves and
// the factory's pick. Two do not.
func TestThreeFailedStartsOfOneClassWaitOnYouInNeeds(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 2)
	if n, ok := r.startFailsNeed(); ok {
		t.Fatalf("two failed starts wait on you: %+v", n)
	}
	first := r.ledger().StartFail.Since
	r.failStarts(errResetFails, 1)
	f := r.ledger().StartFail
	if f == nil || f.Run != 3 || f.Fails != 3 || f.Cause != startCauseResetDB || !f.Since.Equal(first) {
		t.Fatalf("the backoff %+v after three failed resets, want a run of 3 since the first", f)
	}
	n, ok := r.startFailsNeed()
	if !ok {
		t.Fatalf("needs %+v, want the PR whose start failed three times", r.needsNow())
	}
	now := r.clock.Now()
	for _, want := range []string{"example/shop#7 needs you: " + fixwork.StartFailsLead + "3 times in a row at aaaaaaa since",
		"(" + startCauseResetDB + "): claim factory4 for example/shop#7:", "bin/rails db:schema:load in factory4",
		"load of … failed (RAILS_ENV=…)", "autofix tries again at " + fixwork.WaitClock(f.Next, now), "the factory picks (2)",
		"(2) recreate the copy's databases and retry: `magnum fix --recreate-dbs example/shop#7`",
		"(1) retry now: `magnum fix example/shop#7`", "(3) stop autofix on it: `magnum fix --off example/shop#7`"} {
		if !strings.Contains(n.Words, want) {
			t.Errorf("the need's words %q lack %q", n.Words, want)
		}
	}
	for _, leak := range []string{"/Volumes", "development", "Cannot drop table"} {
		if strings.Contains(n.Words, leak) {
			t.Errorf("the need's words %q name %q: a path, a variable's value or a line past the first", n.Words, leak)
		}
	}
	if n.Kind != NeedPR || n.Line != "example/shop#7 "+startFailsShort || n.Wait != startFailsShort || n.Repo != shopPR.Repo ||
		n.PR != shopPR.Number || !n.Since.Equal(first.UTC()) {
		t.Errorf("the need %+v", n)
	}
}

// A failure of another class starts the run again: two failed resets and
// a refused MySQL wait on nobody, and two more refusals (three of that
// class in a row) do, naming that class.
func TestADifferentClassStartsTheRunOfFailedStartsAgain(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 2)
	r.failStarts(errDBRefused, 1)
	if f := r.ledger().StartFail; f == nil || f.Fails != 3 || f.Run != 1 || f.Cause != startCauseDBRefuses {
		t.Fatalf("the backoff %+v, want 3 failures in a row and a run of 1 of the new class", f)
	}
	if n, ok := r.startFailsNeed(); ok {
		t.Fatalf("a run of one waits on you: %+v", n)
	}
	r.failStarts(errDBRefused, 2)
	n, ok := r.startFailsNeed()
	if !ok || !strings.Contains(n.Words, "3 times in a row") || !strings.Contains(n.Words, "("+startCauseDBRefuses+")") ||
		!strings.Contains(n.Words, "the factory picks (1)") || strings.Contains(n.Words, "--recreate-dbs") {
		t.Fatalf("needs %+v, want the PR for three refusals in a row, retry picked, no recreate offered", r.needsNow())
	}
}

// The run's first failure alerts as news (once per head and cause), its
// third that it waits on you, and then at most one alert an hour while it
// lasts, each with the count so far: the fourth, 20 minutes after the
// third, says nothing, and the fifth, an hour after it, alerts again. The
// first's mark (once per head and cause: startTrouble) holds back none of
// them; each is an alert event of its own, which the toasts' dedupe store
// keys by the event (alertKey), so it holds back none either. The first's
// alert names the error's first line as the wait does, with no path and no
// variable's value.
func TestFailedStartsAlertAtTheFirstAndTheThirdThenHourly(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 2)
	evs := r.eventsWith("alert", endedEarlyLead)
	if len(evs) != 1 {
		t.Fatalf("alerts %+v after two failures, want the first's", r.events(0, "alert"))
	}
	if first := evs[0].Text; !strings.Contains(first, "load of … failed (RAILS_ENV=…)") || strings.Contains(first, "/Volumes") ||
		strings.Contains(first, "development") {
		t.Fatalf("the first's alert %q, want the error's line with no path and no value", first)
	}
	if evs := r.startFailsAlerts(); len(evs) != 0 {
		t.Fatalf("waits on you alerted after two failures: %+v", evs)
	}
	r.failStarts(errResetFails, 1)
	evs = r.startFailsAlerts()
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "3 times in a row") || !strings.Contains(evs[0].Text, startCauseResetDB) {
		t.Fatalf("alerts %+v after the third failure, want one that it waits on you", r.events(0, "alert"))
	}
	if a, ok := readFixAlert(evs[0].Text); !ok || a.kind != fixAlertStartFails || a.line() != "example/shop#7 "+startFailsShort ||
		!r.e.alertCounts(r.ctx, nil, evs[0]) {
		t.Fatalf("the alert reads %+v (%v), counts %v; want a wait on you that stands", a, ok, r.e.alertCounts(r.ctx, nil, evs[0]))
	}
	r.failStarts(errResetFails, 1)
	if f := r.ledger().StartFail; f.Run != 4 || r.clock.Now().Sub(f.AlertedAt) >= fixwork.StartFailsAlertEvery || len(r.startFailsAlerts()) != 1 {
		t.Fatalf("after the fourth failure within the hour: %+v, %d alerts; want still one", f, len(r.startFailsAlerts()))
	}
	r.failStarts(errResetFails, 1)
	evs = r.startFailsAlerts()
	if len(evs) != 2 || !strings.Contains(evs[1].Text, "5 times in a row") {
		t.Fatalf("alerts %+v after the fifth failure an hour after the third's, want a second with the count", evs)
	}
	if evs := r.eventsWith("alert", endedEarlyLead); len(evs) != 1 {
		t.Fatalf("news alerts %+v, want still the first's alone", evs)
	}
}

// The wait never stops the healing: while failed starts wait on you,
// autofix's verdict still says the backoff and starts the loop again once
// it passed; a turn that goes out ends the wait, in needs.json and in its
// alert, which no longer counts.
func TestAutofixBackoffGoesOnWhileFailedStartsWaitOnYouAndATurnEndsTheWait(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 3)
	if _, ok := r.startFailsNeed(); !ok {
		t.Fatal("three failed starts do not wait on you")
	}
	r.wantOpen(fixwork.OpenWaits, "the fix loop's start failed at aaaaaaa ("+startCauseResetDB+"; 3 failures in a row): autofix starts it again at")
	r.failStarts(errResetFails, 1)
	if n := r.autofixStarts(); n != 4 {
		t.Fatalf("%d starts, want autofix's fourth once the backoff passed while the PR waits on you", n)
	}
	alert := r.startFailsAlerts()[0]
	r.failingClaims(nil)
	r.clock.Add(r.ledger().StartFail.Next.Sub(r.clock.Now()))
	r.fixTick()
	r.fixTick()
	if n := r.fixersOf(shopPR); n != 1 {
		t.Fatalf("%d fixers, want the turn out once the claim took", n)
	}
	if n, ok := r.startFailsNeed(); ok {
		t.Fatalf("a loop whose turn went out still waits on you: %+v", n)
	}
	if r.e.alertCounts(r.ctx, nil, alert) {
		t.Fatalf("the alert %q still counts after the turn went out", alert.Text)
	}
}

// Fix off is your answer to failed starts that wait on you (the card's
// (3)): neither needs.json nor the alert counts the PR then.
func TestFixOffEndsTheWaitOfFailedStarts(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 3)
	alert := r.startFailsAlerts()[0]
	if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("fix off: %s %q", q.State, q.Result)
	}
	if n, ok := r.startFailsNeed(); ok {
		t.Fatalf("a PR out of the factory's fixes still waits on you for its failed starts: %+v", n)
	}
	if r.e.alertCounts(r.ctx, nil, alert) {
		t.Fatalf("the alert %q still counts after fix off", alert.Text)
	}
}

// The wait of failed starts stands only while the factory's autofix still
// works the PR at the head they failed at (the reviewer's P2-2 on W0.5): a
// PR handed back to magnum, a watch whose autofix is no longer "open", or a
// push magnum's registry reads before the look does is in neither
// needs.json nor the alert's count at once, and the look that no longer
// looks at the PR ends the backoff, so no stale wait comes back.
func TestTheWaitOfFailedStartsEndsWhenThePRLeavesTheFactorysAutofix(t *testing.T) {
	for _, c := range []struct {
		name  string
		leave func(r *lookRig)
		ends  bool // the next tick's look ends the backoff
	}{
		{"handed back to magnum", func(r *lookRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.owners, shopPR)
			r.fixes.mu.Unlock()
		}, true},
		{"on its way back to magnum", func(r *lookRig) {
			r.fixes.mu.Lock()
			r.fixes.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt, Flipped: flipAt}
			r.fixes.mu.Unlock()
		}, true},
		{"autofix no longer open", func(r *lookRig) { r.cfg.Pipeline.Autofix = config.AutofixOwn }, true},
		// the reviewer's P3-3 on 8ef4cf3f: with the key off the factory refuses every move of the card
		{"the factory's fixes key off", func(r *lookRig) { r.cfg.Factory.Fix = config.FactoryFixOff }, true},
		{"a push", func(r *lookRig) { r.fixes.setCI(func(c *FixCIPR) { c.PR.HeadSHA = headB }) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newStartFailsRig(t)
			r.failStarts(errResetFails, 3)
			alert := r.startFailsAlerts()[0]
			c.leave(r)
			if n, ok := r.startFailsNeed(); ok {
				t.Fatalf("the PR still waits on you: %+v", n)
			}
			if r.e.alertCounts(r.ctx, nil, alert) {
				t.Fatalf("the alert %q still counts", alert.Text)
			}
			if !c.ends {
				return
			}
			r.failingClaims(nil)
			r.fixTick()
			if w := r.work(r.w.ID); w.Ledger.StartFail != nil {
				t.Fatalf("the backoff %+v after the look left the PR, want it ended", w.Ledger.StartFail)
			}
		})
	}
}

// A PR that GitHub shows merged or closed is a PR the look leaves, and the look
// that no longer looks at it ends its backoff after failed starts, as it does
// for a PR handed back to magnum or a watch whose autofix is not "open" (the
// reviewer's P2-2 on W0.5).
func TestTheWaitOfFailedStartsEndsWhenThePRIsMergedOrClosed(t *testing.T) {
	for _, state := range []string{store.GHMerged, store.GHClosed} {
		t.Run(state, func(t *testing.T) {
			r := newStartFailsRig(t)
			r.failStarts(errResetFails, 3)
			r.failingClaims(nil)
			r.edit(shopPR, func(l *FixLook) { l.PR.GHState = state })
			r.fixTick()
			if w := r.work(r.w.ID); w.Ledger.StartFail != nil {
				t.Fatalf("the backoff %+v after the PR was %s, want it ended", w.Ledger.StartFail, state)
			}
		})
	}
}

// With the factory's fixes off ([factory] fix) autofix starts nothing, so the
// look's verdict says no backoff that goes on: the look that covers the PR
// anyway reads the ledger it just ended, never the backoff it held (the
// reviewer's P3-3 on 8ef4cf3f).
func TestTheVerdictOfAPRWhoseFailedStartsEndedWithFixesOffSaysNoBackoff(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 3)
	if v, ok := r.verdictOf(shopPR); !ok || !strings.Contains(v.Why, "autofix starts it again at") {
		t.Fatalf("verdict = %+v, %v; want the backoff before the key goes off", v, ok)
	}
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.clock.Add(time.Minute)
	r.e.lookOpen(r.ctx) // one look: the PR's in-memory work is the one the step reads
	if w := r.work(r.w.ID); w.Ledger.StartFail != nil {
		t.Fatalf("the backoff %+v with the factory's fixes off, want it ended", w.Ledger.StartFail)
	}
	if v, ok := r.verdictOf(shopPR); ok && strings.Contains(v.Why, "autofix starts it again at") {
		t.Fatalf("verdict %+v, want no backoff that goes on with the factory's fixes off", v)
	}
}

// Your stop (K) of autofix's retry, while its claim waits, holds autofix off
// the head: the wait stands, and what waits on you says your stop holds
// autofix, never a next try that will not come (the reviewer's P3-3 on
// 8ef4cf3f).
func TestTheWaitOfFailedStartsSaysYourStopInPlaceOfANextTry(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 3)
	r.clock.Add(r.ledger().StartFail.Next.Sub(r.clock.Now()))
	r.busyClaims(true)
	r.fixTick()
	if q := r.ask(ReqFixStop, FixStopPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("the stop: %s %q", q.State, q.Result)
	}
	r.fixTick()
	n, ok := r.startFailsNeed()
	if !ok || !strings.Contains(n.Words, "your stop holds autofix off aaaaaaa") || strings.Contains(n.Words, "autofix tries again at") {
		t.Fatalf("needs %+v, want the wait naming your stop and no next try", r.needsNow())
	}
}

// The alert that failed starts wait on you says your stop too, in place of a
// next try: your stop (K) landed while the third claim ran, and its failure
// is the one that raises the alert (the reviewer's P3-3 on 8ef4cf3f).
func TestTheAlertOfFailedStartsSaysYourStopInPlaceOfANextTry(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 2)
	l := r.ledger()
	l.Stopped = &fixwork.StopHold{Head: headA, At: r.clock.Now()}
	r.seedLedger(l)
	r.e.failedStart(r.ctx, r.work(r.w.ID), failClaimLead+errResetFails.Error())
	evs := r.startFailsAlerts()
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "your stop holds autofix off aaaaaaa") || strings.Contains(evs[0].Text, "tries again at") {
		t.Fatalf("alerts %+v, want one for the third failure naming your stop and no next try", r.events(0, "alert"))
	}
}

// The class of a failed start comes from the claim's step that failed, not
// from words an error may hold anywhere (the reviewer's P3-4 on 8ef4cf3f):
// a failure in reset_db, its load, or the recreate you asked is a reset of
// the copy's databases, whatever script reset_db runs; MySQL's refusal
// (connection refused, can't connect, a socket, access denied) is the
// machine's database, which a recreate never cures, in reset_db too; a
// failure of another step that names db:schema:load is the claim's.
func TestTheClassOfAFailedStartComesFromItsStep(t *testing.T) {
	step := func(name, rest string) string {
		return failClaimLead + "claim factory4 for example/shop#7: step slot:factory4:fix:1:aaaaaaa " + name + ": " + rest
	}
	for _, c := range []struct{ why, want string }{
		{failClaimLead + errResetFails.Error(), startCauseResetDB},
		{step("reset_db", "bin/setup-db in factory4: exit status 1"), startCauseResetDB},
		{step(recreateAskedStep, "recreate talkable_test__factory4: exit status 1"), startCauseResetDB},
		{step("guard", "MySQL refused with 3730: "+slots.Refused3730), startCauseResetDB},
		{step("reset_db", "Mysql2::Error::ConnectionError: Can't connect to MySQL server on '127.0.0.1' (61)"), startCauseDBRefuses},
		{step("reset_db", "Can't connect to local MySQL server through socket '/tmp/mysql.sock' (2)"), startCauseDBRefuses},
		{step("reset_db", "Mysql2::Error: Access denied for user 'root'@'localhost'"), startCauseDBRefuses},
		{step("readiness", "the copy is behind: run bin/rails db:schema:load"), startCauseClaim},
		{failClaimLead + "claim factory4: reset_db is not configured", startCauseClaim},
	} {
		if got := startFailCause(c.why); got != c.want {
			t.Errorf("startFailCause(%q) = %q, want %q", c.why, got, c.want)
		}
	}
}

// The events of a failed start (fix.failed, and fix.claim's failure) leave
// out the paths and the variables' values the wait leaves out (the
// reviewer's P3-6 on 8ef4cf3f): `magnum logs` and the screens' event views
// show them.
func TestTheEventsOfAFailedStartLeaveOutPathsAndValues(t *testing.T) {
	r := newStartFailsRig(t)
	r.failStarts(errResetFails, 1)
	for _, kind := range []string{"fix.failed", "fix.claim"} {
		evs := r.eventsWith(kind, "reset_db_load")
		if len(evs) == 0 {
			t.Fatalf("%s %+v, want the failed start's", kind, r.events(0, kind))
		}
		for _, ev := range evs {
			if strings.Contains(ev.Text, "/Volumes") || strings.Contains(ev.Text, "development") {
				t.Errorf("%s says %q: a path or a variable's value", kind, ev.Text)
			}
		}
	}
}

// scrub.Text reads a failed start's text before the factory's own passes
// (startFailRedact): it takes a URL's whole password up to the last "@", where
// the factory's pass stops at the first, so a password that holds an "@" is cut
// whole only when the scrub comes first (the reviewer's P2 on e6316b30).
func TestTheTextOfAFailedStartIsScrubbedBeforeTheFactorysOwnPasses(t *testing.T) {
	for _, c := range []struct{ why, secret string }{
		{"connect mysql2://root:pa@ssw0rd@db.internal/shop failed", "ssw0rd"},
		{"reset_db: Access denied for mysql2://root:s3@cretpw@localhost:3306/shop_dev", "cretpw"},
	} {
		if got := startFailLine(c.why); strings.Contains(got, c.secret) {
			t.Errorf("startFailLine(%q) = %q, which names the secret %q", c.why, got, c.secret)
		}
		if got := startFailRedact(c.why); strings.Contains(got, c.secret) {
			t.Errorf("startFailRedact(%q) = %q, which names the secret %q", c.why, got, c.secret)
		}
	}
}

// The alert of a loop that failed after its first turn (a fixer that cannot
// be brought back for cycle 2: no backoff, no wait of failed starts) names no
// credential, path or variable's value either, as its fix.failed event does
// (the reviewer's P3-6 on 8ef4cf3f).
func TestTheAlertOfAFixThatFailedAfterItsFirstTurnLeavesOutSecretsAndPaths(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	_, run := r.turnOf(w.ID)
	r.mu.Lock()
	r.head = headB
	r.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.rt.mu.Lock()
	r.rt.fixer.resumeWait = func(int) error {
		return errors.New("dial mysql2://root:hunter2@127.0.0.1/shop from /Volumes/Work/copies/factory4 failed (RAILS_ENV=development)")
	}
	r.rt.mu.Unlock()
	r.fixTick()
	evs := r.eventsWith("alert", endedEarlyLead)
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "its fixer could not be brought back") {
		t.Fatalf("alerts %+v, want the loop's failure said once", r.events(0, "alert"))
	}
	for _, leak := range []string{"hunter2", "/Volumes", "development"} {
		if strings.Contains(evs[0].Text, leak) {
			t.Errorf("the alert says %q, which names %q: a credential, a path or a variable's value", evs[0].Text, leak)
		}
	}
}

// The line a wait on you names leaves out every absolute or home path and
// every variable's value, wherever they stand in it (the reviewer's P3 on
// W0.5): after a backtick, an angle bracket, an at sign or a pipe, and a
// quoted assignment as a whole; a path relative to the copy stays.
func TestTheLineOfAFailedStartLeavesOutPathsAndValues(t *testing.T) {
	for _, c := range []struct{ why, want string }{
		{"load of `/Users/alice/copies/factory4/db/schema.rb` failed", "load of `…` failed"},
		{"read <~/work/factory4/.env> failed", "read <…> failed"},
		{"git@/srv/git/shop.git refused", "git@… refused"},
		{"exit 1|/opt/tools/bin/mysql: refused", "exit 1|…: refused"},
		{"env 'APP_DIR=a b' was refused", "env 'APP_DIR=…' was refused"},
		{`env "APP_LABEL=x y z", then it failed`, `env "APP_LABEL=…", then it failed`},
		{"RAILS_ENV=development bin/rails db:schema:load failed", "RAILS_ENV=… bin/rails db:schema:load failed"},
		{"./bin/setup and db/schema.rb in factory4", "./bin/setup and db/schema.rb in factory4"},
		// A command's failure is its cause, not its environment and what it
		// printed first (a gem that did not build waited hours behind these).
		{failClaimLead + "claim factory4 for example/shop#7: bundle install --jobs 4 in factory4: mise -C /work/shop.factory4 exec -- env PORT=4000 " +
			"REDIS_HOST=127.0.0.1 /bin/sh -c 'bundle install --jobs 4' exited 5: Your bundle downgrades the following default gems shipped with ruby 4.1.0:\n" +
			"  * json 2.21.2 (default: 3.3.2)\nGem::Ext::BuildError: ERROR: Failed to build gem native extension.\n" +
			"/work/shop.factory4/ext/example.c:3:10: fatal error: 'jemalloc/jemalloc.h' file not found\n" +
			"An error occurred while installing example (0.4.2), and Bundler cannot continue.",
			"claim factory4 for example/shop#7: bundle install --jobs 4 in factory4: exit 5: fatal error: 'jemalloc/jemalloc.h' file not found"},
		{"bin/check in factory4: mise -C /work/shop.factory4 exec -- /bin/sh -c 'bin/check' exited 3: API_TOKEN=abc123 was refused at /work/shop.factory4/bin",
			"bin/check in factory4: exit 3: API_TOKEN=… was refused at …"},
		{"reset_db in factory4: mise -C /work/shop.factory4 exec -- /bin/sh -c 'bin/rails db:reset' exited 1: bin/rails aborted!\n" +
			"ActiveRecord::NoDatabaseError: Unknown database 'shop_factory4'\n\nTasks: TOP => db:schema:load\n(See full trace by running task with --trace)",
			"reset_db in factory4: exit 1: ActiveRecord::NoDatabaseError: Unknown database 'shop_factory4'"},
		{"bin/check in factory4: mise -C /work/shop.factory4 exec -- /bin/sh -c 'bin/check' exited 3: ",
			"bin/check in factory4: mise -C … exec -- … -c 'bin/check' exited 3:"},
	} {
		if got := startFailLine(c.why); got != c.want {
			t.Errorf("startFailLine(%q) = %q, want %q", c.why, got, c.want)
		}
	}
	// A URL's password goes too (the reviewer's P2 on e6316b30): the scrub
	// reads the URL before the path pass cuts it.
	for _, c := range []struct{ why, secret string }{
		{"reset_db: Access denied for mysql2://root:s3cretpw@localhost:3306/shop_dev", "s3cretpw"},
		{"could not connect to postgres://app:pgs3cret@db.internal:5432/shop", "pgs3cret"},
		{"fetch https://user:token@host/x failed", "token"},
		{"redis://:r3dispw@cache:6379 refused the connection", "r3dispw"},
		// the reviewer's P3-1 on 8ef4cf3f: credentials the scrub does not read
		{"connect root:hunter2@localhost failed", "hunter2"},
		{"dsn root:hunter3@tcp(127.0.0.1:3306)/shop", "hunter3"},
		{"url=//root:hunter4@host/db", "hunter4"},
		{"mysql2://root:p#ss5@127.0.0.1/shop", "p#ss5"},
		{"mysql2://root:p/ss6@db/shop", "p/ss6"},
		{"bin/db --password hunter7 refused", "hunter7"},
		{"bin/db --password=hunter8 refused", "hunter8"},
		{"my_secret_value=hunter9 refused", "hunter9"},
		{"api_token_key: 'tok en10' refused", "en10"},
		{"db_password_file=hunter11 refused", "hunter11"},
	} {
		if got := startFailLine(c.why); strings.Contains(got, c.secret) {
			t.Errorf("startFailLine(%q) = %q, which names the secret %q", c.why, got, c.secret)
		}
	}
}
