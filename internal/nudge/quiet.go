package nudge

import (
	"fmt"
	"strings"
	"time"
)

// Quiet is when nothing is said nor shown ([nudge] quiet_hours and
// quiet_days), in the local time of the moment asked about: a span of the
// day, which may run across midnight, and whole days of the week.
type Quiet struct {
	// From and To are minutes after midnight; equal means no quiet hours.
	From, To int
	// Days are the quiet days, by time.Weekday.
	Days [7]bool
}

// dayNames are the days quiet_days takes, by time.Weekday: the first three
// letters or the whole name, in any case.
var dayNames = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

// ParseQuiet reads quiet_hours ("22:00-08:00"; "" for none) and quiet_days
// (["sat", "sun"]).
func ParseQuiet(hours string, days []string) (Quiet, error) {
	var q Quiet
	if h := strings.TrimSpace(hours); h != "" {
		from, to, ok := strings.Cut(h, "-")
		if !ok {
			return Quiet{}, fmt.Errorf("quiet hours %q: want HH:MM-HH:MM, such as 22:00-08:00", hours)
		}
		var err error
		if q.From, err = clock(from); err != nil {
			return Quiet{}, fmt.Errorf("quiet hours %q: %w", hours, err)
		}
		if q.To, err = clock(to); err != nil {
			return Quiet{}, fmt.Errorf("quiet hours %q: %w", hours, err)
		}
		if q.From == q.To {
			return Quiet{}, fmt.Errorf("quiet hours %q: the start and the end are the same; leave it empty for none", hours)
		}
	}
	for _, d := range days {
		i := dayIndex(d)
		if i < 0 {
			return Quiet{}, fmt.Errorf("quiet day %q: want mon, tue, wed, thu, fri, sat or sun", d)
		}
		q.Days[i] = true
	}
	return q, nil
}

// dayIndex is day's time.Weekday; -1 for no day.
func dayIndex(day string) int {
	d := strings.ToLower(strings.TrimSpace(day))
	for i, name := range dayNames {
		if len(d) >= 3 && strings.HasPrefix(name, d) {
			return i
		}
	}
	return -1
}

// clock reads "HH:MM" as minutes after midnight.
func clock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not a time of day (HH:MM)", strings.TrimSpace(s))
	}
	return t.Hour()*60 + t.Minute(), nil
}

// In reports whether t, in its own location, falls in the quiet hours or on
// a quiet day.
func (q Quiet) In(t time.Time) bool {
	if q.Days[t.Weekday()] {
		return true
	}
	if q.From == q.To {
		return false
	}
	m := t.Hour()*60 + t.Minute()
	if q.From < q.To {
		return m >= q.From && m < q.To
	}
	return m >= q.From || m < q.To
}
