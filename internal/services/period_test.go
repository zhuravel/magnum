package services

import (
	"testing"
	"time"
)

// tracker steps a Period through probes a minute apart, as a daemon's ticks
// read them, and records what it said.
type tracker struct {
	p     Period
	st    State
	now   time.Time
	downs int
	ups   int
}

// probe is the state of a probe at the tracker's time: down or not,
// keeping the streak's first failure.
func (tr *tracker) probe(down bool) {
	st := State{Known: true, At: tr.now, Down: down}
	if down {
		st.Cause, st.Since = CauseRefuses, tr.now
		if tr.st.Down {
			st.Since = tr.st.Since
		}
	}
	tr.st = st
	switch tr.p.Track(st, tr.now) {
	case SayDown:
		tr.downs++
	case SayUp:
		tr.ups++
	}
}

// minutes probes n minutes in a row, down or not.
func (tr *tracker) minutes(n int, down bool) {
	for range n {
		tr.probe(down)
		tr.now = tr.now.Add(time.Minute)
	}
}

// A service down past the grace is said once per down period, however long
// it stays down; one that answers within the grace says nothing at all.
func TestADownPastTheGraceIsSaidOncePerPeriod(t *testing.T) {
	tr := &tracker{now: t0}
	tr.minutes(2, true)
	if tr.downs != 0 || tr.p.Stands() {
		t.Fatalf("said %d downs within the grace", tr.downs)
	}
	tr.minutes(120, true)
	if tr.downs != 1 || !tr.p.Stands() || !tr.p.Since.Equal(t0) || !tr.p.Said.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("said %d downs in two hours (%+v), want one at the grace", tr.downs, tr.p)
	}

	blip := &tracker{now: t0}
	blip.minutes(2, true)
	blip.minutes(5, false)
	if blip.downs != 0 || blip.ups != 0 || !blip.p.Zero() {
		t.Fatalf("a restart within the grace said %d downs and %d ups (%+v), want nothing", blip.downs, blip.ups, blip.p)
	}
}

// The first answer lifts the line and says once how long the service was
// down; a down within 10 minutes of it belongs to the same period and says
// nothing new, its next answer neither; a down after the window is a new
// period, said again past its grace.
func TestAnAnswerLiftsTheLineOnceAndAFlapSaysNothingNew(t *testing.T) {
	tr := &tracker{now: t0}
	tr.minutes(10, true)
	tr.minutes(1, false)
	if tr.ups != 1 || tr.p.Stands() || !tr.p.Answered.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("said %d ups (%+v), want one lift at the answer", tr.ups, tr.p)
	}
	if got, want := LiftLine(mysql, tr.p.Since, tr.p.Answered, tr.now), "MySQL on 127.0.0.1:3306 answers again after 10 minutes (down since 15:35)"; got != want {
		t.Fatalf("the lift says %q, want %q", got, want)
	}
	for range 3 { // it flaps for a while within the window
		tr.minutes(3, true)
		tr.minutes(2, false)
	}
	if tr.downs != 1 || tr.ups != 1 {
		t.Fatalf("a flapping service said %d downs and %d ups, want one each", tr.downs, tr.ups)
	}
	tr.minutes(11, false)
	if !tr.p.Zero() {
		t.Fatalf("the period %+v 10 minutes after its last answer, want it over", tr.p)
	}
	tr.minutes(3, true)
	if tr.downs != 2 || !tr.p.Stands() {
		t.Fatalf("a down after the window said %d downs (%+v), want a new period said", tr.downs, tr.p)
	}
}

// The needs-you line names the service, its address, since when, the fix
// and what waits.
func TestTheLineNamesTheServiceTheFixAndWhatWaits(t *testing.T) {
	got := Line(Down(mysql, CauseRefuses), t0, t0.Add(time.Hour), Waits("reviews", []string{"example/shop"}))
	if want := "MySQL on 127.0.0.1:3306 refuses since 15:35: start it in your database app; reviews of example/shop wait for it"; got != want {
		t.Fatalf("the line %q, want %q", got, want)
	}
	if got := Waits("fixes", []string{"example/shop", "example/web", "example/docs"}); got != "fixes of example/shop, example/web and example/docs" {
		t.Fatalf("waits %q", got)
	}
}

// The needs-you line read 6 minutes after local midnight of a period that
// began 25 minutes before says yesterday's date, as every since of a down
// period does (textx.Clock): `magnum factory status` showed "Tue 23:41"
// there while its task rows said "Nov 23 23:41", and its test failed for
// those 25 minutes of each day.
func TestTheLineJustAfterMidnightSaysYesterdaysDate(t *testing.T) {
	now := time.Date(2026, time.November, 24, 0, 6, 0, 0, time.Local)
	got := Line(Down(mysql, CauseRefuses), now.Add(-25*time.Minute), now, Waits("every task and the fixes", []string{"example/shop"}))
	if want := "MySQL on 127.0.0.1:3306 refuses since Nov 23 23:41: start it in your database app; every task and the fixes of example/shop wait for it"; got != want {
		t.Fatalf("the line %q, want %q", got, want)
	}
}

// A period that began on another day says its date (textx.Clock, the one
// form of a down period's since): one 8 days old never reads as this week's
// weekday.
func TestALineOfAPeriodEightDaysOldShowsItsDate(t *testing.T) {
	now := t0.AddDate(0, 0, 8)
	if got, want := Line(Down(mysql, CauseRefuses), t0, now, ""), "MySQL on 127.0.0.1:3306 refuses since Nov 24 15:35: start it in your database app"; got != want {
		t.Fatalf("the line %q, want %q", got, want)
	}
	if got, want := LiftLine(mysql, t0, now, now), "MySQL on 127.0.0.1:3306 answers again after 8 days (down since Nov 24 15:35)"; got != want {
		t.Fatalf("the lift %q, want %q", got, want)
	}
}
