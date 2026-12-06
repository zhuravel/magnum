package agents

// A restart of the pane server under a hint backend (Rex, herdr-core),
// which the terminal bridge notices from one List to the next
// (herdrshim.Restarts): every agent it ended is gone for good, so an
// observe pass marks the session of each lost at once, without LostGrace's
// wait, and names the restart in its observation (Observation.Restart):
// the review daemon then resumes each in its own pane where the pane is
// still there, and the factory recovers its roles. The pass settles the
// open delivery records at its end, as every pass does, so a text the
// transcript shows is settled yes before anything resumes. On herdr no
// restart is ever named: herdr restores its agents, and magnum adopts them.

import (
	"time"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal/herdrshim"
)

// RestartWindow is how long after a restart was noticed a pass still names
// it for a session it finds lost (the next full pass after an observe
// clock's comes within a tick).
const RestartWindow = 5 * time.Minute

// PaneRestart is the restart of the pane server that ended a session's
// agent: its backend, the restart's count since the Manager's view was made
// (herdrshim.Restart.N), when it was noticed and what showed it.
type PaneRestart struct {
	Backend string
	N       int
	At      time.Time
	Why     string
}

// String says the restart in words: "the rex server restarted (every pane
// came back as a new shell)".
func (r PaneRestart) String() string {
	return "the " + r.Backend + " server restarted (" + r.Why + ")"
}

// restartWatch is a Herdr that counts the restarts of its server
// (herdrshim.Shim).
type restartWatch interface {
	Restarts() herdrshim.Restart
}

var _ restartWatch = (*herdrshim.Shim)(nil)

// LastRestart is the last restart the Manager's view noticed, ok false for
// none (or a view that counts none: herdr).
func (m *Manager) LastRestart() (PaneRestart, bool) {
	w, ok := m.d.Herdr.(restartWatch)
	if !ok {
		return PaneRestart{}, false
	}
	r := w.Restarts()
	if r.N == 0 {
		return PaneRestart{}, false
	}
	return PaneRestart{Backend: m.hintBackend(), N: r.N, At: r.At, Why: r.Why}, true
}

// lostToRestart is the restart that ended session s's agent, judged from a
// snapshot taken at capturedAt; nil when none did: s went live when the
// last restart was noticed or after, or the snapshot was taken more than
// RestartWindow after it.
func (m *Manager) lostToRestart(s store.Session, capturedAt time.Time) *PaneRestart {
	r, ok := m.restartsAt(store.Deref(s.HerdrPaneID)) // routes.go: the restart of its own pane's server
	if !ok || r.N == 0 || !m.liveSince(s).Before(r.At) || capturedAt.Sub(r.At) > RestartWindow {
		return nil
	}
	return &PaneRestart{Backend: m.hintOf(s), N: r.N, At: r.At, Why: r.Why}
}
