package eligibility

import (
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// QuietHours reports whether now falls inside the quiet-hours window spec, a
// local "HH:MM-HH:MM" such as "01:00-07:00" (config.ParseQuietHours). The
// window includes its start and excludes its end, and wraps past midnight
// when the end is not after the start ("22:00-06:00" covers 22:00 through
// 05:59:59).
//
// The wall-clock time is read from now itself, in now's location; pass
// time.Now() to get local quiet hours. An empty spec means no quiet hours, and
// so does an invalid one (QuietHours cannot report errors; Config.Validate
// rejects one when the config loads).
func QuietHours(spec string, now time.Time) bool {
	w, ok, err := config.ParseQuietHours(spec)
	if err != nil || !ok {
		return false
	}
	m := now.Hour()*60 + now.Minute()
	if w.Start < w.End {
		return w.Start <= m && m < w.End
	}
	return m >= w.Start || m < w.End
}

// QuietHoursHold reports whether the quiet hours spec hold, at now, a round
// nobody forced. Inside them only a re-review of the judge alone starts
// (judgeAlone: a delta check of a small delta, a re-review of the head magnum
// reviewed, a reply round), one turn of a few minutes; a first review, a
// full re-review (a requested one too) and the continue of a paused turn
// wait for their end. A forced round (`magnum review`) is never held, which
// the caller checks.
func QuietHoursHold(spec string, now time.Time, judgeAlone bool) bool {
	return !judgeAlone && QuietHours(spec, now)
}

// OutsideQuietHours is how much of the time from from to to the quiet-hours
// window spec (QuietHours) does not cover: to-from less every quiet window's
// part between them, each window laid out on the wall clock of from's
// location. It is 0 when to is not after from, and to-from for an empty or
// invalid spec. The round alarm counts a round's stall with it, since no
// round of the timing rules starts inside quiet hours.
func OutsideQuietHours(spec string, from, to time.Time) time.Duration {
	if !to.After(from) {
		return 0
	}
	total := to.Sub(from)
	w, ok, err := config.ParseQuietHours(spec)
	if err != nil || !ok {
		return total
	}
	loc := from.Location()
	for d := time.Date(from.Year(), from.Month(), from.Day()-1, 0, 0, 0, 0, loc); d.Before(to); d = d.AddDate(0, 0, 1) {
		start := time.Date(d.Year(), d.Month(), d.Day(), w.Start/60, w.Start%60, 0, 0, loc)
		end := time.Date(d.Year(), d.Month(), d.Day(), w.End/60, w.End%60, 0, 0, loc)
		if !end.After(start) { // it crosses midnight
			end = end.AddDate(0, 0, 1)
		}
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if end.After(start) {
			total -= end.Sub(start)
		}
	}
	return total
}
