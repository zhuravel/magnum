package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// blockAfter makes the PR's live claude-simplify session wait on a dialog
// from now on, and, with command, writes first the record of a command
// typed to it a minute earlier (the park's exit keys) that nothing proved.
func (h *harness) blockAfter(prID int64, command bool) store.Session {
	h.t.Helper()
	s, err := h.st.LiveSessionByPRRole(h.ctx, prID, "claude-simplify")
	if err != nil {
		h.t.Fatal(err)
	}
	if command {
		if _, err := h.st.OpenDelivery(h.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: store.DeliverCommand,
			Backend: "herdr-core", Pane: "p-simplify", Digest: "exit-digest", Bytes: 5}, true); err != nil {
			h.t.Fatal(err)
		}
		h.advance(time.Minute)
	}
	if err := h.st.UpdateSession(h.ctx, s.ID, func(u *store.SessionUpdate) {
		u.Set("agent_status", string(herdr.StatusBlocked))
		u.Set("agent_status_at", h.clock.Now())
	}); err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *harness) stuckEvents() []store.Event {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, "pr:talkable/talkable#2", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(evs, func(ev store.Event) bool { return ev.Kind != "pr.park_stuck" })
}

// A park's exit keys reached claude-simplify while its background work
// still ran, and its agent then waited on a dialog (a talkable PR on
// 2026-12-10): the idle park refused the blocked agent, so it, the PR's
// other agents and its slot stayed held for 6 hours, the record of the
// unproven /exit held the session's next text, and the "needs you" toast
// came back every 30 minutes. An agent blocked for stuckBlockAfter after a
// command of magnum's own that nothing proved is quit hard, alone and once,
// with an event that says why; the rest of the PR then parks as usual.
func TestIdleParkQuitsHardAnAgentBlockedAfterItsOwnCommand(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	h.advance(16 * time.Minute)
	h.blockAfter(pr.ID, true)

	h.advance(stuckBlockAfter - 2*time.Minute)
	h.tick()
	if n := h.ag.count("quithard:"); n != 0 || len(h.stuckEvents()) != 0 {
		t.Fatalf("quit hard before stuckBlockAfter: %v", h.ag.all())
	}
	h.advance(3 * time.Minute)
	h.tick()
	if n := h.ag.count("quithard:2:claude-simplify"); n != 1 {
		t.Fatalf("hard quits of claude-simplify = %d, want 1: %v", n, h.ag.all())
	}
	evs := h.stuckEvents()
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "claude-simplify") || !strings.Contains(evs[0].Message, "waited on a dialog") {
		t.Fatalf("pr.park_stuck events = %+v", evs)
	}
	if slices.Contains(h.liveRoles(pr.ID), "claude-simplify") {
		t.Fatalf("claude-simplify still live: %v", h.liveRoles(pr.ID))
	}
	h.advance(2 * time.Hour)
	h.tick()
	h.tick()
	if n := h.ag.count("quithard:"); n != 1 {
		t.Fatalf("hard quits = %d after the stuck one, want 1: %v", n, h.ag.all())
	}
	if live := h.liveRoles(pr.ID); len(live) != 0 {
		t.Fatalf("live roles after the stuck quit = %v, want the rest parked: %v", live, h.ag.all())
	}
}

// A dialog that no command of magnum's preceded (an agent's own question,
// a permission prompt, a command typed after the dialog came up), or one
// that came after a person typed in the PR's panes since the command (their
// own turn's question), may be the operator's to answer: the agent stays,
// and so does the PR's park.
func TestIdleParkLeavesAnAgentBlockedWithoutItsOwnCommand(t *testing.T) {
	storetest.Parallel(t)
	for name, set := range map[string]func(h *harness, prID int64){
		"no command": func(h *harness, prID int64) { h.blockAfter(prID, false) },
		"a command after the dialog": func(h *harness, prID int64) {
			s := h.blockAfter(prID, false)
			h.advance(time.Minute)
			if _, err := h.st.OpenDelivery(h.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: store.DeliverCommand,
				Backend: "herdr-core", Pane: "p-simplify", Digest: "exit-digest", Bytes: 5}, true); err != nil {
				h.t.Fatal(err)
			}
		},
		"a person typed after the command": func(h *harness, prID int64) {
			s, err := h.st.LiveSessionByPRRole(h.ctx, prID, "claude-simplify")
			if err != nil {
				h.t.Fatal(err)
			}
			if _, err := h.st.OpenDelivery(h.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: store.DeliverCommand,
				Backend: "herdr-core", Pane: "p-simplify", Digest: "exit-digest", Bytes: 5}, true); err != nil {
				h.t.Fatal(err)
			}
			h.advance(30 * time.Second)
			if err := h.st.UpdatePR(h.ctx, prID, func(u *store.PRUpdate) { u.Set("human_active_at", h.clock.Now()) }); err != nil {
				h.t.Fatal(err)
			}
			h.advance(30 * time.Second)
			h.blockAfter(prID, false)
		},
		"an unproven prompt": func(h *harness, prID int64) {
			s, err := h.st.LiveSessionByPRRole(h.ctx, prID, "claude-simplify")
			if err != nil {
				h.t.Fatal(err)
			}
			if _, err := h.st.OpenDelivery(h.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: store.DeliverTell,
				Backend: "herdr-core", Pane: "p-simplify", Digest: "tell-digest", Bytes: 50}, true); err != nil {
				h.t.Fatal(err)
			}
			h.advance(time.Minute)
			h.blockAfter(prID, false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			pr := h.reviewedPR(2, "b1")
			h.withSessionIDs(pr.ID)
			h.advance(16 * time.Minute)
			set(h, pr.ID)
			h.advance(3 * stuckBlockAfter)
			h.tick()
			if n := h.ag.count("quithard:"); n != 0 || len(h.stuckEvents()) != 0 {
				t.Fatalf("quit hard: %v", h.ag.all())
			}
			if !slices.Contains(h.liveRoles(pr.ID), "claude-simplify") {
				t.Fatalf("claude-simplify gone: %v", h.liveRoles(pr.ID))
			}
		})
	}
}
