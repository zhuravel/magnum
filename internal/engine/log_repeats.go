package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/app"
)

// eventLogRepeated is a warning the daemon's log took again and again within
// an hour (warn; data: line, count, window_minutes), which the daily incident
// line mentions (internal/incidents).
const eventLogRepeated = "log.repeated"

// noteLogRepeats writes one event for each repeated log warning the App's
// counter reports (app.LogRepeats).
func (e *Engine) noteLogRepeats(ctx context.Context) {
	if e.d.LogRepeats == nil || e.d.DryRun {
		return
	}
	for _, r := range e.d.LogRepeats() {
		e.event(ctx, "warn", "log:"+r.Line, eventLogRepeated, fmt.Sprintf("the log warning %q came %d times in an hour", r.Line, r.Count),
			map[string]any{"line": r.Line, "count": r.Count, "window_minutes": int(app.LogRepeatWindow / time.Minute)})
	}
}
