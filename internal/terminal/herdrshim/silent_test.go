package herdrshim_test

import (
	"testing"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// PaneGet says that a pane's agent reports no status only where the backend
// types into an agent at rest alone; an agent that reports the word unknown
// reports, and a shell is no agent.
func TestPaneGetTellsAnAgentWithNoStatusFromAnUnknownOne(t *testing.T) {
	eachTraits(t, func(r *rig) {
		_, ids := r.open("talkable-5", 1)
		if p, err := r.shim.PaneGet(r.ctx, ids[0]); err != nil || p.NoStatus {
			r.t.Fatalf("a shell: no status %t, %v; want no agent", p.NoStatus, err)
		}
		r.fake.SetForeground(ids[0], terminal.Proc{PID: 70, Name: "claude"})
		p, err := r.shim.PaneGet(r.ctx, ids[0])
		if err != nil || p.NoStatus != r.fake.Traits().SendsOnlyAtRest {
			r.t.Fatalf("a claude that never reported: no status %t, %v", p.NoStatus, err)
		}
		r.fake.SetStatus(ids[0], "claude", terminal.StatusUnknown)
		p, err = r.shim.PaneGet(r.ctx, ids[0])
		if err != nil || p.NoStatus || p.AgentStatus != herdr.StatusUnknown {
			r.t.Fatalf("a claude that reports unknown: %+v, %v; want a status, unknown", p, err)
		}
	})
}
