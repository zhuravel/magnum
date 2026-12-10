package fixwork

// What keeps autofix from starting a loop on a PR the factory fixes, beside
// the verdict's own rules (decideWork): your stop of its fix loop, which
// holds that head (StopHold), and the backoff after loops that ended as
// failed before their first turn went out (StartFail). The factory's look
// keeps both in its ledger (Ledger.Stopped, Ledger.StartFail), so a restart
// keeps them, and its verdict reads them as facts: open.json, `magnum factory
// status` and the screens say them from that one record, with their end.
// Neither holds you: your own fix starts at once and ends both. Failed
// starts of one class in a row on one head wait on you once they are
// StartFailsOnYou (StartFail.OnYou) while the backoff goes on: the factory
// lists them in what waits on you and alerts you of them.

import (
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/textx"
)

// StopHold is your stop of a fix loop on a PR (fix_stop: `magnum abort`, the
// screen's or the board's stop), at the PR's head then: autofix starts no
// loop on that head until it moves, magnum posts a review of the PR after
// the stop, or you ask for a fix.
type StopHold struct {
	Head string    `json:"head"`
	At   time.Time `json:"at"`
}

// Holds reports whether the stop holds autofix off head, the PR's head now,
// whose last review of magnum's posted at reviewed (zero: none): the same
// head, and no review since the stop. A nil hold holds nothing.
func (h *StopHold) Holds(head string, reviewed time.Time) bool {
	return h != nil && h.Head != "" && h.Head == head && !reviewed.After(h.At)
}

// Words are the hold in the verdict's words, with its end.
func (h *StopHold) Words() string {
	return "you stopped its fix loop at " + textx.ShortSHA(h.Head) + ": autofix starts none until the head moves, magnum " +
		"reviews it again, or you ask for a fix (`magnum fix`)"
}

// StartFail is the backoff after the fix loops on a PR that ended as failed
// before their first turn went out: the head they failed at, how many in a
// row, the last one's cause in fixed words (its class), when it failed and
// when autofix may start one again (StartBackoff after it). Run is how many
// of those failures in a row, the last ones, are of the last one's cause (a
// failure of another class starts it again at 1), Since when the first of
// them failed, and Line the first line of the last one's error as the
// factory keeps it (scrubbed, no path); a run of StartFailsOnYou waits on
// you (OnYou). Alerted is the run's count at the factory's last alert that
// it waits on you (0: none yet), AlertedAt when (AlertDue). A turn that goes
// out, a new head and your own fix end it.
type StartFail struct {
	Head      string    `json:"head"`
	Fails     int       `json:"fails"`
	Cause     string    `json:"cause"`
	At        time.Time `json:"at"`
	Next      time.Time `json:"next"`
	Run       int       `json:"run,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Line      string    `json:"line,omitempty"`
	Alerted   int       `json:"alerted,omitempty"`
	AlertedAt time.Time `json:"alerted_at,omitzero"`
}

// StartFailsOnYou is how many failed starts in a row of one class on one
// head wait on you (StartFail.OnYou), and StartFailsAlertEvery how often at
// most such a wait alerts again while it lasts (StartFail.AlertDue).
const (
	StartFailsOnYou      = 3
	StartFailsAlertEvery = time.Hour
)

// After is the backoff after a start of a loop at head that failed at now
// for cause (its class) with line (its error's first line, as the factory
// keeps it), f being the backoff before it (nil for none): one failure more
// in a row on the same head (from 1 on another), and one more of the run of
// cause, which a failure of another class starts again at 1, with what the
// run alerted carried. A record of a build that kept no run, whose failures
// in a row may be of several classes, counts its last one alone as the
// run's first when its cause is the same, since its time.
func (f *StartFail) After(head, cause, line string, now time.Time) StartFail {
	next := StartFail{Head: head, Fails: 1, Cause: cause, At: now, Run: 1, Since: now, Line: line}
	if f != nil && f.Head == head {
		next.Fails = f.Fails + 1
		if f.Cause == cause {
			run, since := f.Run, f.Since
			if run == 0 { // a record of a build that kept no run
				run, since = 1, f.At
			}
			next.Run, next.Since = run+1, since
			next.Alerted, next.AlertedAt = f.Alerted, f.AlertedAt
		}
	}
	next.Next = now.Add(StartBackoff(next.Fails))
	return next
}

// OnYou reports whether the failed starts wait on you at head, the PR's
// head now: StartFailsOnYou of them or more in a row of one class there.
// Autofix still starts the loop again after each backoff meanwhile: the
// wait never stops it. A nil backoff waits on nobody.
func (f *StartFail) OnYou(head string) bool {
	return f != nil && f.Head != "" && f.Head == head && f.Run >= StartFailsOnYou
}

// AlertDue reports whether the failure that made f, its run's last, alerts
// you that the run waits on you at now: the run's first failure that does
// (StartFailsOnYou), then the first StartFailsAlertEvery or more after the
// run's last such alert.
func (f *StartFail) AlertDue(now time.Time) bool {
	switch {
	case f == nil || f.Run < StartFailsOnYou:
		return false
	case f.Alerted == 0:
		return true
	}
	return now.Sub(f.AlertedAt) >= StartFailsAlertEvery
}

// RecreateAsk is your ask, at At, that the next claim of the PR's fix at
// Head recreate its fix copy's databases before it readies them (`magnum
// fix --recreate-dbs`, the screen's D), which the factory takes only while
// failed starts of the reset class wait on you at the PR's head (Head). A
// claim at that head alone carries it (For): it recreates only that copy's
// databases, through its pool's drop guard, then loads the schema; the ask
// ends when that claim ends, ok or failed, and stays for the next claim
// after a wait that costs nothing. It ends with the wait it answered too:
// your stop, fix off, a turn that goes out, your fix at another head, a new
// head (DropStaleHolds), and the look leaving the PR.
type RecreateAsk struct {
	At   time.Time `json:"at"`
	Head string    `json:"head,omitempty"`
}

// For reports whether the ask holds for a claim at head: one asked at that
// head. A nil ask, or one of a build that kept no head, holds for none.
func (a *RecreateAsk) For(head string) bool {
	return a != nil && a.Head != "" && a.Head == head
}

// StartFailsLead starts the words of failed starts that wait on you
// (StartFail.OnYouWords), by which the factory reads its alert of them.
const StartFailsLead = "its fix loop failed to start "

// OnYouWords are the failed starts that wait on you, at now, in words: how
// many in a row at which head since when, their class, the last one's
// error line, and when autofix tries again ("its fix loop failed to start
// 3 times in a row at a1b2c3d since 14:05 (its checkout could not be
// claimed): …; autofix tries again at 14:45"). While your stop holds
// autofix off the run's head (stop, the ledger's; the look drops it once
// magnum reviews the PR again), autofix tries it on no clock, so they say
// your stop and its ends in place of the next try.
func (f *StartFail) OnYouWords(now time.Time, stop *StopHold) string {
	s := fmt.Sprintf("%s%s in a row at %s since %s (%s)", StartFailsLead, textx.Count(f.Run, "time", "times"), textx.ShortSHA(f.Head),
		sinceClock(f.Since, now), f.Cause)
	if f.Line != "" {
		s += ": " + f.Line
	}
	if stop.Holds(f.Head, time.Time{}) {
		return s + "; your stop holds autofix off " + textx.ShortSHA(f.Head) + ": it tries again only when the head moves, " +
			"magnum reviews it again, or you ask for a fix"
	}
	return s + "; autofix tries again at " + WaitClock(f.Next, now)
}

// sinceClock is a past time t as the start of a wait says it at now: its
// clock on now's day, with its date on another.
func sinceClock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// The backoff of a failed start: 5 minutes after the first, doubled after
// each failure in a row, at most an hour.
const (
	StartBackoffFirst = 5 * time.Minute
	StartBackoffMax   = time.Hour
)

// StartBackoff is the wait after fails starts in a row that failed.
func StartBackoff(fails int) time.Duration {
	d := StartBackoffFirst
	for i := 1; i < fails && d < StartBackoffMax; i++ {
		d *= 2
	}
	return min(d, StartBackoffMax)
}

// Holds reports whether the backoff holds autofix off head at now.
func (f *StartFail) Holds(head string, now time.Time) bool {
	return f != nil && f.Head != "" && f.Head == head && now.Before(f.Next)
}

// DropStaleHolds drops from the ledger your stop's hold that holds autofix
// off head no more (another head, or a review of magnum's at reviewed after
// the stop), the failed starts' backoff of another head and your ask to
// recreate the fix copy's databases made at another head: the look's step
// keeps only what holds the PR's head now.
func (l *Ledger) DropStaleHolds(head string, reviewed time.Time) {
	if l.Stopped != nil && !l.Stopped.Holds(head, reviewed) {
		l.Stopped = nil
	}
	if l.StartFail != nil && l.StartFail.Head != head {
		l.StartFail = nil
	}
	if l.Recreate != nil && !l.Recreate.For(head) {
		l.Recreate = nil
	}
}

// Words are the backoff in the verdict's words, with its end.
func (f *StartFail) Words(now time.Time) string {
	return fmt.Sprintf("the fix loop's start failed at %s (%s; %s in a row): autofix starts it again at %s", textx.ShortSHA(f.Head),
		f.Cause, textx.Count(f.Fails, "failure", "failures"), WaitClock(f.Next, now))
}
