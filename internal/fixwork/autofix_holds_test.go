package fixwork

import (
	"strings"
	"testing"
	"time"
)

// The run of failed starts counts the failures in a row of one class on one
// head: a failure of another class starts it again at 1 (the failures in a
// row, which the backoff doubles on, go on), another head starts both
// again, and the run's start (Since) and its last alert stay with it. A run
// of StartFailsOnYou waits on you at its head, and at no other; a record of
// a build that kept no run counts its last failure alone as the run's first
// (its failures in a row may be of several classes).
func TestAFailedStartsRunCountsOneClassInARowOnOneHead(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var f *StartFail
	step := func(head, cause string, at time.Duration) {
		next := f.After(head, cause, "the line", t0.Add(at))
		f = &next
	}
	step("h1", "reset", 0)
	step("h1", "reset", 5*time.Minute)
	if f.Fails != 2 || f.Run != 2 || !f.Since.Equal(t0) || f.OnYou("h1") || !f.Next.Equal(t0.Add(5*time.Minute+StartBackoff(2))) {
		t.Fatalf("two failures of one class: %+v", f)
	}
	f.Alerted, f.AlertedAt = 2, t0
	step("h1", "refused", 15*time.Minute)
	if f.Fails != 3 || f.Run != 1 || !f.Since.Equal(t0.Add(15*time.Minute)) || f.Alerted != 0 || f.OnYou("h1") {
		t.Fatalf("a failure of another class: %+v, want the run again at 1 and the failures in a row going on", f)
	}
	step("h1", "refused", 35*time.Minute)
	f.Alerted, f.AlertedAt = 9, t0
	step("h1", "refused", 75*time.Minute)
	if f.Run != 3 || f.Fails != 5 || !f.Since.Equal(t0.Add(15*time.Minute)) || f.Alerted != 9 || !f.OnYou("h1") || f.OnYou("h2") {
		t.Fatalf("three failures of one class: %+v, want a run of 3 that waits on you at h1 alone, its alert carried", f)
	}
	step("h2", "refused", 80*time.Minute)
	if f.Fails != 1 || f.Run != 1 || f.Head != "h2" || f.Alerted != 0 {
		t.Fatalf("a failure on another head: %+v, want everything again from 1", f)
	}
	old := &StartFail{Head: "h1", Fails: 4, Cause: "reset", At: t0} // its four may be of several classes
	if got := old.After("h1", "reset", "", t0.Add(time.Hour)); got.Fails != 5 || got.Run != 2 || !got.Since.Equal(t0) {
		t.Fatalf("after a record with no run: %+v, want its last failure alone as the run's first, since its time", got)
	}
	var none *StartFail
	if none.OnYou("h1") || none.AlertDue(t0) {
		t.Fatal("no backoff waits on you")
	}
}

// A run that waits on you alerts at its first failure that does, then at
// most once every StartFailsAlertEvery while it lasts.
func TestAFailedStartsRunAlertsAtItsThirdThenHourly(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	f := &StartFail{Head: "h1", Run: 2}
	if f.AlertDue(t0) {
		t.Fatal("a run of two alerts")
	}
	f.Run = 3
	if !f.AlertDue(t0) {
		t.Fatal("the run's third failure does not alert")
	}
	f.Run, f.Alerted, f.AlertedAt = 4, 3, t0
	if f.AlertDue(t0.Add(StartFailsAlertEvery - time.Second)) {
		t.Fatal("the run alerts again within the hour")
	}
	if !f.AlertDue(t0.Add(StartFailsAlertEvery)) {
		t.Fatal("the run does not alert again an hour after its last alert")
	}
}

// The words of a run that waits on you name the count, the head, since
// when, the class, the error's line and the next try, and start with the
// lead the factory's alert is read by. While your stop holds autofix off
// the run's head, they say so in place of a next try, which autofix makes
// then on no head (the reviewer's P3-3 on 8ef4cf3f); a stop of another
// head says nothing.
func TestTheWordsOfFailedStartsThatWaitOnYou(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.Local)
	f := &StartFail{Head: "a1b2c3d4e5", Run: 3, Cause: "its checkout could not be claimed", Since: now.Add(-30 * time.Minute),
		Next: now.Add(20 * time.Minute), Line: "claim factory4: exit status 1"}
	got := f.OnYouWords(now, nil)
	want := StartFailsLead + "3 times in a row at a1b2c3d since " + now.Add(-30*time.Minute).Format("15:04") +
		" (its checkout could not be claimed): claim factory4: exit status 1; autofix tries again at " + WaitClock(f.Next, now)
	if got != want {
		t.Fatalf("words %q, want %q", got, want)
	}
	if got := f.OnYouWords(now, &StopHold{Head: "f0f0f0f0f0", At: now}); got != want {
		t.Fatalf("words with a stop of another head %q, want %q", got, want)
	}
	stopped := f.OnYouWords(now, &StopHold{Head: f.Head, At: now.Add(-time.Minute)})
	if !strings.Contains(stopped, "exit status 1; your stop holds autofix off a1b2c3d: it tries again only when the head moves, "+
		"magnum reviews it again, or you ask for a fix") || strings.Contains(stopped, "tries again at") {
		t.Fatalf("words while your stop holds %q", stopped)
	}
	f.Line = ""
	if got := f.OnYouWords(now, nil); !strings.Contains(got, "(its checkout could not be claimed); autofix tries again") {
		t.Fatalf("words without a line %q", got)
	}
}

// Your ask to recreate the fix copy's databases holds only for a claim at
// the head it was asked at, and the look's step drops it once the PR's head
// is another, as it drops the backoff of that head.
func TestYourAskToRecreateHoldsAtItsHeadAlone(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	ask := &RecreateAsk{At: t0, Head: "h1"}
	var none *RecreateAsk
	if !ask.For("h1") || ask.For("h2") || ask.For("") || none.For("h1") || (&RecreateAsk{At: t0}).For("") {
		t.Fatal("the ask holds at another head than its own, or with no head")
	}
	l := Ledger{Recreate: ask, StartFail: &StartFail{Head: "h1", Run: 3}}
	l.DropStaleHolds("h1", time.Time{})
	if l.Recreate == nil {
		t.Fatal("the look dropped the ask at its own head")
	}
	l.DropStaleHolds("h2", time.Time{})
	if l.Recreate != nil || l.StartFail != nil {
		t.Fatalf("at a new head the ledger keeps the ask %+v and the backoff %+v", l.Recreate, l.StartFail)
	}
}
