package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
)

// The daily incident line (internal/incidents): today's in `magnum status`,
// one line a day over a period in `magnum stats --incidents`. Both read the
// events the review daemon records anyway, when you ask.

// incidentPeriod are the days from from's to now's with their incidents. The
// table's events are read from incidents.Reach before them, for the raises
// and steps of what ended in them; the levels, which the rules count, from
// the day before.
func incidentPeriod(ctx context.Context, st *store.Store, from, now time.Time) (incidents.Period, error) {
	first := dayStart(from)
	near := first.Add(-incidents.Lookback)
	evs, err := st.EventsOfKindsSince(ctx, first.Add(-incidents.Reach), incidents.Kinds()...)
	if err != nil {
		return incidents.Period{}, err
	}
	evs = slices.DeleteFunc(evs, func(e store.Event) bool { return !e.At.Before(near) })
	late, err := st.EventsOfKindsOrLevelsSince(ctx, near, incidents.Kinds(), incidents.Levels())
	if err != nil {
		return incidents.Period{}, err
	}
	evs = append(evs, late...)
	in := make([]incidents.Event, len(evs))
	for i, e := range evs {
		in[i] = incidents.Event{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind, Message: e.Message, Data: e.Data}
	}
	return incidents.Fold(in, from, now), nil
}

// dayStart is the local midnight that began t's day.
func dayStart(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// statusGatherIncidents folds today's events, for `magnum status` and its
// --json alone.
func statusGatherIncidents(ctx context.Context, d statusDeps, r *statusReport) {
	p, err := incidentPeriod(ctx, d.Store, r.GeneratedAt, r.GeneratedAt)
	if err != nil {
		r.Warnings = append(r.Warnings, "incidents: "+err.Error())
		return
	}
	r.Incidents = &p.Days[len(p.Days)-1]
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
	// Before needed you, began before the first day, and ended or had a step of
	// yours in the period.
	Before []incidents.Incident `json:"before"`
	Total  incidents.Total      `json:"total"`
	// Operator is what an operator agent is decided by.
	Operator incidents.OperatorQuestion `json:"operator_question"`
	// Partial is the last day whose events may be pruned already
	// ([daemon] keep_events), "" when the period has none.
	Partial string `json:"partial,omitempty"`
}

// statsGatherIncidents reads the whole days from since's on; keep is how
// long the daemon keeps events (0: forever).
func statsGatherIncidents(ctx context.Context, st *store.Store, since, now time.Time, keep time.Duration) (statsIncidents, error) {
	p, err := incidentPeriod(ctx, st, since, now)
	if err != nil {
		return statsIncidents{}, err
	}
	r := statsIncidents{Since: dayStart(since), Until: now, Days: p.Days, Before: p.Before, Total: incidents.Sum(p), Operator: incidents.Operator(p)}
	if oldest := now.Add(-keep); keep > 0 && r.Since.Before(oldest) {
		r.Partial = store.DayKey(oldest)
	}
	return r, nil
}

// statsRenderIncidents prints one line per day, then the period's count of
// the incidents that needed you, how they ended, and the answer to the
// operator question.
func statsRenderIncidents(w io.Writer, r statsIncidents, keep time.Duration) {
	if len(r.Before) > 0 {
		fmt.Fprintln(w, statusSafe(incidents.Day{Incidents: r.Before}.Line("began before "+store.DayKey(r.Since)+", ended or had a step of yours since"), 0))
	}
	for _, d := range r.Days {
		fmt.Fprintln(w, statusSafe(d.Line(d.Date), 0))
	}
	fmt.Fprintln(w, statusSafe("since "+store.DayKey(r.Since)+": "+r.Total.Line(), 0))
	for _, l := range r.Operator.Lines() {
		fmt.Fprintln(w, statusSafe(l, 0))
	}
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
