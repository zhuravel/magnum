package fixwork

// What keeps autofix from starting a loop on a PR the factory fixes, beside
// the verdict's own rules (decideWork): your stop of its fix loop, which
// holds that head (StopHold), and the backoff after loops that ended as
// failed before their first turn went out (StartFail). The factory's look
// keeps both in its ledger (Ledger.Stopped, Ledger.StartFail), so a restart
// keeps them, and its verdict reads them as facts: open.json, `magnum factory
// status` and the screens say them from that one record, with their end.
// Neither holds you: your own fix starts at once and ends both.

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
// row, the last one's cause in fixed words, when it failed and when autofix
// may start one again (StartBackoff after it). A turn that goes out, a new
// head and your own fix end it.
type StartFail struct {
	Head  string    `json:"head"`
	Fails int       `json:"fails"`
	Cause string    `json:"cause"`
	At    time.Time `json:"at"`
	Next  time.Time `json:"next"`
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
// the stop) and the failed starts' backoff of another head: the look's step
// keeps only what holds the PR's head now.
func (l *Ledger) DropStaleHolds(head string, reviewed time.Time) {
	if l.Stopped != nil && !l.Stopped.Holds(head, reviewed) {
		l.Stopped = nil
	}
	if l.StartFail != nil && l.StartFail.Head != head {
		l.StartFail = nil
	}
}

// Words are the backoff in the verdict's words, with its end.
func (f *StartFail) Words(now time.Time) string {
	return fmt.Sprintf("the fix loop's start failed at %s (%s; %s in a row): autofix starts it again at %s", textx.ShortSHA(f.Head),
		f.Cause, textx.Count(f.Fails, "failure", "failures"), WaitClock(f.Next, now))
}
