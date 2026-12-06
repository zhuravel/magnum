package herdrshim

import (
	"maps"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// Restart is what the shim noticed of its backend's server starting again
// under it: N counts the restarts since the shim was made (0: none), At is
// when the last one was noticed (the time of the Snapshot that showed it,
// by the shim's clock), and Why is what showed it (WhyNewState,
// WhyNewShells, WhyPanesGone).
type Restart struct {
	N   int
	At  time.Time
	Why string
}

// What shows a restart, from one List to the next that answered:
//   - WhyNewState: the View's Instance changed (herdr-core's core id, which
//     a wiped state gets anew, its ids then numbered again);
//   - WhyNewShells: every pane listed both times whose shell is known both
//     times has a new one, and there is one at least (Rex: every program
//     ends with its server, and its panes come back as new shells under
//     their ids; an agent's own exit leaves its pane the same shell);
//   - WhyPanesGone: every pane of the last List the shim did not close is
//     gone, and one of them ran an agent the Names source names
//     (herdr-core's holder lost, which finishes every terminal of its
//     session; the core's own restart keeps them all, and is none).
const (
	WhyNewState  = "its state is a new one"
	WhyNewShells = "every pane came back as a new shell"
	WhyPanesGone = "every pane is gone"
)

// watch is a shim's memory of the List before: what tells a restart from
// the next one. It is shared by the copies ForNames makes, so a restart one
// copy's Snapshot shows counts once for them all.
type watch struct {
	mu       sync.Mutex
	seen     bool              // a List answered
	instance string            // its Instance
	shells   map[string]int    // pane id -> its shell's pid, where the List read one
	panes    map[string]string // pane id -> its group's id
	agents   map[string]bool   // the panes that ran an agent the Names source names
	closed   map[string]bool   // the panes and groups the shim closed since that List
	last     Restart
}

func newWatch() *watch {
	return &watch{closed: map[string]bool{}}
}

// Restarts is every restart of the backend's server the shim and its
// copies noticed so far (see Restart). Over herdr it is always the zero
// Restart: herdr renumbers its ids at a restart and restores its agents,
// which magnum adopts.
func (s *Shim) Restarts() Restart {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return s.w.last
}

// watches reports whether the shim keeps the watch: off herdr.
func (s *Shim) watches() bool {
	return s.b.Endpoint().BackendName() != terminal.BackendHerdr
}

// closing notes that the shim closes pane or group id: its panes going
// from the next List is no restart.
func (s *Shim) closing(id string) {
	if !s.watches() {
		return
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.w.closed[id] = true
}

// see takes the List v of a Snapshot taken at at, with the panes of it
// that run an agent the Names source names, as the List before the next
// one: a restart it shows against the last counts (Restart).
func (s *Shim) see(v terminal.View, named map[string]bool, at time.Time) {
	if !s.watches() {
		return
	}
	w := s.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if why := w.restarted(v); why != "" {
		w.last = Restart{N: w.last.N + 1, At: at, Why: why}
	}
	w.seen, w.instance = true, v.Instance
	shells := make(map[string]int, len(v.Panes))
	panes := make(map[string]string, len(v.Panes))
	for _, p := range v.Panes {
		panes[p.ID] = p.Group
		if p.Foreground.ShellPID > 0 {
			shells[p.ID] = p.Foreground.ShellPID
		} else if pid, ok := w.shells[p.ID]; ok {
			shells[p.ID] = pid // not read this time: the last one stands
		}
	}
	w.shells, w.panes, w.agents = shells, panes, maps.Clone(named)
	clear(w.closed)
}

// restarted is why List v shows a restart against the List before it, ""
// for none. w.mu is held.
func (w *watch) restarted(v terminal.View) string {
	if !w.seen {
		return "" // nothing to compare with: the shim's first List, a daemon's start
	}
	if v.Instance != w.instance { // a backend has one in every View, or none in any (terminal.View)
		return WhyNewState
	}
	now := make(map[string]int, len(v.Panes))
	for _, p := range v.Panes {
		now[p.ID] = p.Foreground.ShellPID
	}
	same, changed := 0, 0
	for id, pid := range w.shells {
		switch cur, ok := now[id]; {
		case !ok || cur <= 0:
		case cur == pid:
			same++
		default:
			changed++
		}
	}
	if changed > 0 && same == 0 {
		return WhyNewShells
	}
	if w.goneUnclosed(now) {
		return WhyPanesGone
	}
	return ""
}

// goneUnclosed reports whether every pane of the last List that the shim
// did not close since (by its id or its group's) is gone from the panes
// listed now (ids), one of them an agent's the Names source named. w.mu is
// held.
func (w *watch) goneUnclosed(ids map[string]int) bool {
	agent := false
	for id, group := range w.panes {
		if w.closed[id] || w.closed[group] {
			continue
		}
		if _, ok := ids[id]; ok {
			return false
		}
		agent = agent || w.agents[id]
	}
	return agent
}

// namedPanes are the panes of agents whose agent the Names source named.
func namedPanes(agents []herdr.AgentInfo) map[string]bool {
	out := map[string]bool{}
	for _, a := range agents {
		if a.Name != "" {
			out[a.PaneID] = true
		}
	}
	return out
}
