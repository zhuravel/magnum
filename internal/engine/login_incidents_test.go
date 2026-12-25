package engine

import (
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// prIncidents are the incidents the table reads from all events of PR #2.
func (h *harness) prIncidents() []incidents.Incident {
	h.t.Helper()
	var in []incidents.Event
	evs := subjectEvents(h.t, h, "pr:talkable/talkable#2")
	if len(evs) == 0 {
		h.t.Fatal("the PR has no event")
	}
	for _, e := range evs {
		in = append(in, incidents.Event{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind, Message: e.Message, Data: e.Data})
	}
	var out []incidents.Incident
	for _, d := range incidents.Days(in, in[0].At, h.clock.Now()) {
		out = append(out, d.Incidents...)
	}
	return out
}

// The daily line counts the events the login repair really writes: one
// repair by code for a replaced agent, one incident that needed you for one
// that stays, though both login.needs_person and the attention say so, and
// none for a login that only came back.
func TestAStuckLoginCountsOnceInTheDailyLine(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		replace error
		want    incidents.Class
	}{"replaced": {nil, incidents.Repaired}, "the try failed": {errors.New("the pane did not close"), incidents.NeedsPerson}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.stuckRig()
			h.ag.mu.Lock()
			h.ag.replaceErr = c.replace
			h.ag.mu.Unlock()
			h.loginBack()
			h.ticks(10)
			if got := h.prIncidents(); len(got) != 1 || got[0].Class != c.want || got[0].Cause != "agent_busy" {
				t.Fatalf("incidents %+v, want one, %s", got, c.want)
			}
			if raised := len(h.events(eventLoginNeedsPerson)) + len(h.events(store.EventPRNeedsAttention)); c.replace != nil && raised != 2 {
				t.Fatalf("%d raises, want the login's and the PR's", raised)
			}
		})
	}
	t.Run("only came back", func(t *testing.T) {
		h := newHarness(t)
		h.withSessionIDs(h.reviewedPR(2, "b1").ID)
		h.pushB2()
		h.loginGone(agents.KindCodex)
		h.parkedOn(pipeline.OutcomeBlocked, blockedOnLogin)
		h.loginBack()
		h.ticks(10)
		if len(h.events(eventLoginBack)) != 1 {
			t.Fatalf("%s events %+v", eventLoginBack, h.events(eventLoginBack))
		}
		if got := h.prIncidents(); len(got) != 0 {
			t.Fatalf("incidents %+v, want none", got)
		}
	})
}
