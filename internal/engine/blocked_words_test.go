package engine

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The toast of an agent that waits on a dialog says where its pane is (the
// S13 trial on Rex, bridge T1's F4): it said "in herdr" for any backend,
// which sent you to the wrong app. A pane of the daemon's own binding is in
// that binding's backend, a routed pane ("rex:", "hc:", "herdr:") in its
// prefix's, and a pane whose id names no backend this build knows is "in
// its pane".
func TestTheDialogToastSaysWhereThePaneIs(t *testing.T) {
	storetest.Parallel(t)
	cases := []struct {
		name string
		opts []func(*harness)
		pane string
		want string
	}{
		{"herdr's own pane", nil, "p1", "waits on a dialog in herdr (magnum open"},
		{"the own binding on Rex", []func(*harness){boundOn(boundRex)}, "block:01a24df1-fee5-781e-8738-9f91214e08ce",
			"waits on a dialog in Rex (magnum open"},
		{"the own binding on herdr-core", []func(*harness){boundOn(boundCore)}, "t7", "waits on a dialog in herdr-core (magnum open"},
		{"a watch's pane routed to Rex", nil, "rex:block:01a24df1-fee5-781e-8738-9f91214e08ce", "waits on a dialog in Rex (magnum open"},
		{"a watch's pane routed to herdr-core", nil, "hc:t7", "waits on a dialog in herdr-core (magnum open"},
		{"a pane routed to herdr beside a Rex binding", []func(*harness){boundOn(boundRex)}, "herdr:w1:p2",
			"waits on a dialog in herdr (magnum open"},
		{"a pane whose id names no backend", nil, "zz:p9", "waits on a dialog in its pane (magnum open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.opts...)
			r := h.prInFlight(1, config.RoleClaudeReview, "mg-1-claude-review-abc123", "p1", t.TempDir())
			s, err := h.st.SessionByID(h.ctx, *r.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			s.HerdrPaneID = new(tc.pane)
			before := len(h.nh.all())
			h.e.onObservation(h.ctx, agents.Observation{Kind: agents.ObsBlocked, Role: agents.Role(config.RoleClaudeReview),
				PRID: r.PRID, Session: s, Run: &r})
			h.settle()
			var got []string
			for _, x := range h.nh.all()[before:] {
				if strings.Contains(x, "needs you") {
					got = append(got, x)
				}
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("toasts %q, want one that says %q", got, tc.want)
			}
		})
	}
}
