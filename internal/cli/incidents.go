package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The daily incident line (internal/incidents): today's in `magnum status`,
// one line a day over a period in `magnum stats --incidents`. Both read the
// events the review daemon records anyway, when you ask.

// incidentDays are the days from from's to now's with their incidents, read
// with the day before them, which the rules look back on.
func incidentDays(ctx context.Context, st *store.Store, from, now time.Time) ([]incidents.Day, error) {
	evs, err := st.EventsOfKindsOrLevelsSince(ctx, dayStart(from).Add(-incidents.Lookback), incidents.Kinds(), incidents.Levels())
	if err != nil {
		return nil, err
	}
	in := make([]incidents.Event, len(evs))
	for i, e := range evs {
		in[i] = incidents.Event{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind, Message: e.Message, Data: e.Data}
	}
	return incidents.Days(in, from, now), nil
}

// dayStart is the local midnight that began t's day.
func dayStart(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// statusGatherIncidents folds today's events, for `magnum status` and its
// --json alone.
func statusGatherIncidents(ctx context.Context, d statusDeps, r *statusReport) {
	days, err := incidentDays(ctx, d.Store, r.GeneratedAt, r.GeneratedAt)
	if err != nil {
		r.Warnings = append(r.Warnings, "incidents: "+err.Error())
		return
	}
	r.Incidents = &days[len(days)-1]
}

// statusRenderIncidents prints the daily line.
func statusRenderIncidents(w io.Writer, d *incidents.Day) {
	if d != nil {
		fmt.Fprintln(w, statusSafe(d.Line("incidents today"), 0))
	}
}

// statsIncidents is `magnum stats --incidents --json`.
type statsIncidents struct {
	Since time.Time       `json:"since"` // the local midnight that began the first day
	Until time.Time       `json:"until"`
	Days  []incidents.Day `json:"days"`
	Total incidents.Total `json:"total"`
	// Partial is the last day whose events may be pruned already
	// ([daemon] keep_events), "" when the period has none.
	Partial string `json:"partial,omitempty"`
}

// statsGatherIncidents reads the whole days from since's on; keep is how
// long the daemon keeps events (0: forever).
func statsGatherIncidents(ctx context.Context, st *store.Store, since, now time.Time, keep time.Duration) (statsIncidents, error) {
	days, err := incidentDays(ctx, st, since, now)
	if err != nil {
		return statsIncidents{}, err
	}
	r := statsIncidents{Since: dayStart(since), Until: now, Days: days, Total: incidents.Sum(days)}
	if oldest := now.Add(-keep); keep > 0 && r.Since.Before(oldest) {
		r.Partial = store.DayKey(oldest)
	}
	return r, nil
}

// statsRenderIncidents prints one line per day, then the period's count of
// the incidents that needed you.
func statsRenderIncidents(w io.Writer, r statsIncidents, keep time.Duration) {
	for _, d := range r.Days {
		fmt.Fprintln(w, statusSafe(d.Line(d.Date), 0))
	}
	t := r.Total
	fmt.Fprintf(w, "since %s: %s stayed broken after a repair and needed you", store.DayKey(r.Since), textx.Count(t.NeedsPerson, "incident", "incidents"))
	if t.NeedsPerson > 0 {
		fmt.Fprintf(w, " (%s)", textx.Count(t.Things, "thing", "different things"))
	}
	fmt.Fprintf(w, ", %d repaired by code\n", t.Repaired)
	if r.Partial != "" {
		fmt.Fprintf(w, "events are kept %d days ([daemon] keep_events): the days up to %s can lack incidents\n", int(keep/(24*time.Hour)), r.Partial)
	}
}

// runStatsIncidents is `magnum stats --incidents`.
func runStatsIncidents(ctx context.Context, c *Context, st *store.Store, since, now time.Time, asJSON bool) int {
	keep := c.Config.Daemon.KeepEvents.Duration
	r, err := statsGatherIncidents(ctx, st, since, now, keep)
	if err != nil {
		return cmdFail(c, "stats", err)
	}
	if asJSON {
		if err := writeJSON(c.Stdout, r); err != nil {
			return cmdFail(c, "stats", err)
		}
		return 0
	}
	statsRenderIncidents(c.Stdout, r, keep)
	return 0
}
