package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/store"
)

// eventLogRepeated is a warning the daemon's log took again and again within
// an hour (warn; data: line, count, window_minutes), which the daily incident
// line mentions (internal/incidents).
const eventLogRepeated = "log.repeated"

// noteLogRepeats writes one event for each repeated log warning the App's
// counter reports (app.LogRepeats), at most one a day.
func (e *Engine) noteLogRepeats(ctx context.Context) {
	if e.d.LogRepeats == nil || e.d.DryRun {
		return
	}
	reports := e.d.LogRepeats()
	if len(reports) == 0 {
		return
	}
	said, err := e.st.EventsOfKindsSince(ctx, e.now().Add(-24*time.Hour), eventLogRepeated) // the counter forgets a restart
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read the repeated log warnings said")
	}
	for _, r := range reports {
		subject := "log:" + r.Line
		if slices.ContainsFunc(said, func(ev store.Event) bool { return deref(ev.Subject) == subject }) {
			continue
		}
		e.event(ctx, "warn", subject, eventLogRepeated, fmt.Sprintf("the log warning %q came %d times in an hour", r.Line, r.Count),
			map[string]any{"line": r.Line, "count": r.Count, "window_minutes": int(app.LogRepeatWindow / time.Minute)})
	}
}
