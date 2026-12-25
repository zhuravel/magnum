package runtime

import (
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// A cut while the pane server does not answer sends no key, since nobody can
// say whether you are in the walker's pane, and it said "you are in its pane"
// (agents.ErrHumanActive) of a pane nobody had read. It says what it knows
// (ErrPanesUnread); so does a server whose listing lacks the walker's own
// destination, which gave no word at all. The walker's runs are abandoned all
// the same.
func TestACutWhileThePaneServerDoesNotAnswerSaysSo(t *testing.T) {
	for name, silent := range map[string]func(g *rig, s store.Session){
		"the snapshot fails": func(g *rig, _ store.Session) { g.h.snapErr = errors.New("herdr: no answer") },
		"the pane's own server is not listed": func(g *rig, s store.Session) {
			g.h.unlisted = []string{store.Deref(s.HerdrPaneID)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			_, live := g.walkerAtWork()
			g.h.mu.Lock()
			silent(g, live)
			g.h.mu.Unlock()
			keys := len(g.h.keyCalls())
			err := g.r.StopAsk(g.ctx, g.task, askFixRole, true)
			if !errors.Is(err, ErrPanesUnread) || errors.Is(err, agents.ErrHumanActive) {
				t.Errorf("StopAsk = %v, want ErrPanesUnread and no word of you in the pane", err)
			}
			if n := len(g.h.keyCalls()) - keys; n != 0 {
				t.Errorf("%d key calls to a pane nobody could read, want none", n)
			}
			if runs := g.roleRuns(g.liaisonRowOf(), askFixRole); len(runs) != 1 || runs[0].State != store.RunAbandoned {
				t.Errorf("the walker's runs %+v, want its one run abandoned", runs)
			}
			// A cut that sends no key anyway (a crash's) reads no pane, and has nothing to say.
			if err := g.r.StopAsk(g.ctx, g.task, askFixRole, false); err != nil {
				t.Errorf("StopAsk with no key to send = %v, want no error", err)
			}
		})
	}
}
