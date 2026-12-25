package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// incidentClasses are the classes the incidents table gives the newest event
// of kind in the registry: one, or none when it is no incident.
func (h *harness) incidentClasses(kind string) []incidents.Class {
	h.t.Helper()
	evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, kind)
	if err != nil || len(evs) == 0 {
		h.t.Fatalf("no %s event to class: %v", kind, err)
	}
	e := evs[len(evs)-1]
	var out []incidents.Class
	for _, i := range incidents.Days([]incidents.Event{{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind,
		Message: e.Message, Data: e.Data}}, e.At, e.At)[0].Incidents {
		out = append(out, i.Class)
	}
	return out
}

// Every kind of attention is counted by a row of the incidents table or
// named there as not counted, by the words its event leads with: a new kind
// of attention fails here until someone decides.
func TestEveryAttentionKindIsDecidedInTheIncidentsTable(t *testing.T) {
	for _, kind := range attention.Kinds() {
		e := incidents.Event{Kind: store.EventPRNeedsAttention, Message: attentionEventMsg(kind, "x")}
		counted := len(incidents.Days([]incidents.Event{e}, e.At, e.At)[0].Incidents) > 0
		skipped := false
		for _, s := range incidents.NotCounted {
			skipped = skipped || s.Kind == store.EventPRNeedsAttention && s.Lead == kind
		}
		if counted == skipped {
			t.Errorf("attention %s: counted %v, named as not counted %v; want exactly one", kind, counted, skipped)
		}
	}
}

// The end of a finished round's agent is a repair when the agent is idle,
// and none when it is no longer magnum's to stop.
func TestABusyAgentsEndIsARepairOnlyWhenItIsIdle(t *testing.T) {
	h := newHarness(t)
	reqPoll(h, prSpec{n: 1, head: "a1"})
	pr := h.wantState(1, store.PRQueued)
	end := func(why string) []incidents.Class {
		p := stalePlan{pr: pr, why: why, rec: staleRec{Role: "claude-simplify", Work: "round 1", End: "it", Ended: h.clock.Now().Add(-time.Hour)}}
		h.e.endStale(h.ctx, p, "pr:example/app#1")
		return h.incidentClasses(eventBusyStaleEnded)
	}
	if got := end("it is idle"); !slices.Equal(got, []incidents.Class{incidents.Repaired}) {
		t.Fatalf("an agent that went idle is classed %q, want repaired", got)
	}
	if got := end("a round or job of the PR took it"); len(got) != 0 {
		t.Fatalf("an agent a new round took is classed %q, want none", got)
	}
}

// Only the review you ask for reads as your command in the incidents table:
// the fix loop, the factory and a held review force rounds with the same
// event.
func TestOnlyAReviewYouAskedForIsYourCommand(t *testing.T) {
	for _, c := range []struct {
		by   string
		fix  *fixwork.FixRef
		want incidents.End
	}{
		{"magnum review", nil, incidents.EndCommand},
		{"magnum review", &fixwork.FixRef{}, incidents.EndCode},
		{fixBy, nil, incidents.EndCode},
		{approvalBy, nil, incidents.EndCode},
	} {
		h := newHarness(t)
		reqPoll(h, prSpec{n: 1, head: "a1"})
		pr := h.wantState(1, store.PRQueued)
		repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.e.forceReview(h.ctx, repo, pr, ReviewPayload{FixRef: c.fix}, nil, c.by); err != nil {
			t.Fatal(err)
		}
		evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, "pr.forced")
		if err != nil || len(evs) != 1 {
			t.Fatalf("%d events, %v", len(evs), err)
		}
		e, subject := evs[0], prSubject(repo, pr.Number)
		days := incidents.Days([]incidents.Event{
			{At: e.At, Subject: subject, Kind: store.EventPRNeedsAttention, Message: attentionEventMsg(attention.KindFailed, "x")},
			{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind, Message: e.Message, Data: e.Data},
			{At: e.At, Subject: subject, Kind: eventRoundResult, Data: []byte(`{"outcome":"` + pipeline.OutcomePosted + `"}`)},
		}, e.At, e.At)
		if got := days[0].Incidents[0].End; got != c.want {
			t.Errorf("%s (fix %v): %s, want %s; event %q", c.by, c.fix != nil, got, c.want, e.Message)
		}
	}
}
