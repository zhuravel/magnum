package factory

// A restart of the pane server the factory's panes run on (Rex,
// herdr-core; bridge S10), which the runtime's view counts
// (agents.Manager.LastRestart): the factory says it once in its own events,
// and each stage's role whose agent it ended resumes its conversation
// through its recovery (runtime's lostPane, which names the restart; under
// a drain at the first watchdog pass after it). The review daemon's toast
// says it on the screen when its panes are on the same server.

import (
	"context"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// evPanesRestarted is the factory's event of a restart of its pane server.
const evPanesRestarted = "panes.restarted"

// restartReader is a Runtime that reads the restarts of its pane server
// (runtime.Runtime).
type restartReader interface {
	PaneRestart() (agents.PaneRestart, bool)
}

var _ restartReader = (*runtime.Runtime)(nil)

// notePanesRestart writes the factory's event of the last restart of its
// pane server, once per restart (the loop's goroutine alone).
func (e *Engine) notePanesRestart(ctx context.Context) {
	rr, ok := e.d.Runtime.(restartReader)
	if !ok {
		return
	}
	r, ok := rr.PaneRestart()
	if !ok || r.N <= e.restartsSaid {
		return
	}
	e.restartsSaid = r.N
	text := r.String() + ": the agents in the factory's panes ended with it; each stage's role resumes its conversation " +
		"in its pane, or in a new one where its pane is gone, once no drain holds it"
	e.log.Warn(text)
	e.event(ctx, 0, evPanesRestarted, registry.PhaseInfo, text)
}
