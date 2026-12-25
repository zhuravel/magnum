package nudge

import (
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// The nudge job's watch of the two daemons: a process of its own, it tells
// the phone of a daemon that stopped or stands still, which that daemon
// cannot.

const (
	// stoppedAfter is how long a daemon is seen not running before it is an
	// alarm: a restart is shorter.
	stoppedAfter = 3 * time.Minute
	// unsettledAfter is how long a daemon may be up and down with no tick:
	// one that dies at each start is neither stopped nor stalled for long.
	unsettledAfter = 10 * time.Minute
	// watchGap is the longest time between two passes that still counts as
	// watching: over it (a sleep, the job down) what was seen starts anew.
	watchGap = 5 * time.Minute
)

// DaemonLook is what one pass sees of a daemon (needyou.DaemonReview,
// needyou.DaemonFactory). Unknown: it could not be told. Excused: it does
// not run and should not (you stopped it, or its restart is under way).
// Ticking: its last tick is within the stall threshold; Stalled: that tick
// and its start are both older. Chance is how long an awake daemon may take
// to its next tick: a Mac that wakes shows an old tick until then.
type DaemonLook struct {
	Daemon   string
	Unknown  bool
	Excused  bool
	Running  bool
	Ticking  bool
	Stalled  bool
	LastTick time.Time
	Chance   time.Duration
}

// Down is a daemon the passes see not at work: since the first of them, and
// the alarm it became ("" while none), which stays until the daemon ticks.
type Down struct {
	Since time.Time `json:"since"`
	Alarm string    `json:"alarm,omitempty"`
}

// Alarm is a daemon that stopped or stands still: what (needyou.AlertReviewStopped
// and the three others), the daemon, and since when.
type Alarm struct {
	Kind   string
	Daemon string
	Since  time.Time
}

// Key is the alarm's key: "daemon:review".
func (a Alarm) Key() string { return needyou.DaemonKey(a.Daemon) }

// Watch is the alarms of a pass at now that sees looks, the pass before it
// at prev, and st.Down after it.
func Watch(st *State, now, prev time.Time, looks []DaemonLook) []Alarm {
	// The wall clock: Go's monotonic one stops while macOS sleeps, so a
	// night's sleep would look like no gap at all.
	now, prev = now.Round(0), prev.Round(0)
	var out []Alarm
	for _, l := range looks {
		d, seen := st.Down[l.Daemon]
		switch {
		case l.Unknown:
			if d.Alarm == "" {
				continue
			}
		case l.Excused || l.Running && l.Ticking:
			delete(st.Down, l.Daemon)
			continue
		default:
			if !seen || d.Alarm == "" && now.Sub(prev).Abs() > watchGap {
				d = Down{Since: now}
			}
			if d.Alarm == "" {
				d.Alarm = l.alarm(now.Sub(d.Since))
			}
			if st.Down == nil {
				st.Down = map[string]Down{}
			}
			st.Down[l.Daemon] = d
		}
		if d.Alarm != "" {
			a := Alarm{Kind: d.Alarm, Daemon: l.Daemon, Since: d.Since}
			if !l.LastTick.IsZero() && l.LastTick.Before(a.Since) {
				a.Since = l.LastTick
			}
			out = append(out, a)
		}
	}
	return out
}

// alarm is what l, seen for age, is by now ("" for nothing yet).
func (l DaemonLook) alarm(age time.Duration) string {
	stopped, quiet := needyou.AlertReviewStopped, needyou.AlertReviewQuiet
	if l.Daemon == needyou.DaemonFactory {
		stopped, quiet = needyou.AlertFactoryStopped, needyou.AlertFactoryQuiet
	}
	switch {
	case !l.Running && age >= stoppedAfter:
		return stopped
	case l.Running && (l.Stalled && age >= l.Chance || age >= unsettledAfter):
		return quiet
	}
	return ""
}

// push is the alarm's message, fixed words and a time.
func (a Alarm) push(now time.Time) Push {
	name := "the review daemon"
	if a.Daemon == needyou.DaemonFactory {
		name = "the factory daemon"
	}
	since := needyou.Clock(a.Since, now)
	if a.Kind == needyou.AlertReviewStopped || a.Kind == needyou.AlertFactoryStopped {
		return Push{Title: "magnum: " + name + " stopped", Message: name + " does not run; its last sign of work was at " + since}
	}
	return Push{Title: "magnum: " + name + " stands still", Message: name + " runs but has not worked since " + since}
}
