package factory

// A restart of the pane server the factory's panes run on (Rex,
// herdr-core; bridge S10), which the runtime's view counts
// (agents.Manager.LastRestart): the factory says it once in its own events,
// and each stage's role whose agent it ended resumes its conversation
// through its recovery (runtime's lostPane, which names the restart; under
// a hold of prompts, once it is lifted). The review daemon's toast
// says it on the screen when its panes are on the same server; on a server
// of the factory's alone the factory's own alert (a toast) does.

import (
	"context"
	"strings"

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
	text := r.String() + restartEnded + "; each stage's role resumes its conversation " +
		"in its pane, or in a new one where its pane is gone, once no drain holds it"
	e.log.Warn(text)
	e.event(ctx, 0, evPanesRestarted, registry.PhaseInfo, text)
	if !e.factoryPanes().SameServer(e.cfg.ReviewPanes()) { // the review daemon's toast is of its own server: this one only the factory says
		e.alert(ctx, 0, "factory: "+text)
	}
}

// restartEnded is what the factory's words of a restart of its pane server
// say after the restart's own (agents.PaneRestart.String).
const restartEnded = ": the agents in the factory's panes ended with it"

// panesRestartAlert reports whether an alert's text is the news of a
// restart of a pane server the factory's panes alone are on
// (notePanesRestart, the factory's own alert), which waits on nobody and
// stands until it is shown, as serviceLiftAlert's news does.
func panesRestartAlert(text string) bool {
	return strings.Contains(text, restartEnded)
}
