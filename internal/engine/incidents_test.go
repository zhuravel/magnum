package engine

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/cleanup"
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

// Only what you asked for reads as your command in the incidents table: the
// fix loop, the factory and a held review force rounds with the same event,
// and the factory takes its own re-review back as `magnum abort` does.
func TestOnlyWhatYouAskedForIsYourCommand(t *testing.T) {
	review := func(by string, p ReviewPayload) func(h *harness, repo store.Repo, pr store.PR) error {
		return func(h *harness, repo store.Repo, pr store.PR) error {
			_, err := h.e.forceReview(h.ctx, repo, pr, p, nil, by)
			return err
		}
	}
	abort := func(by string) func(h *harness, repo store.Repo, pr store.PR) error {
		return func(h *harness, repo store.Repo, pr store.PR) error {
			_, err := h.e.dropQueued(h.ctx, repo, pr, by)
			return err
		}
	}
	for name, c := range map[string]struct {
		do   func(h *harness, repo store.Repo, pr store.PR) error
		kind string
		want incidents.End
		lead string // "": failed
	}{
		"your review":                                {review("magnum review", ReviewPayload{}), "pr.forced", incidents.EndCommand, ""},
		"the factory's fix":                          {review("magnum review", ReviewPayload{FixRef: &fixwork.FixRef{}}), "pr.forced", incidents.EndCode, ""},
		"the factory's look":                         {review("magnum review", ReviewPayload{Asker: incidents.ByFactory}), "pr.forced", incidents.EndCode, ""},
		"the fix loop's review":                      {review(fixBy, ReviewPayload{}), "pr.forced", incidents.EndCode, ""},
		"a held review's review":                     {review(approvalBy, ReviewPayload{}), "pr.forced", incidents.EndCode, ""},
		"your abort":                                 {abort("magnum abort"), "pr.aborted", incidents.EndCommand, ""},
		"the factory's abort":                        {abort(factoryAbortBy), "pr.aborted", incidents.EndCode, ""},
		"your abort of a review behind a busy agent": {abort("magnum abort"), "pr.aborted", incidents.EndNotKnown, attention.KindAgentBusy},
	} {
		h := newHarness(t)
		reqPoll(h, prSpec{n: 1, head: "a1"})
		pr := h.wantState(1, store.PRQueued)
		repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.do(h, repo, pr); err != nil {
			t.Fatal(err)
		}
		evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, c.kind)
		if err != nil || len(evs) != 1 {
			t.Fatalf("%s: %d events, %v", name, len(evs), err)
		}
		e, subject := evs[0], prSubject(repo, pr.Number)
		days := incidents.Days([]incidents.Event{
			{At: e.At, Subject: subject, Kind: store.EventPRNeedsAttention, Message: attentionEventMsg(cmp.Or(c.lead, attention.KindFailed), "x")},
			{At: e.At, Level: e.Level, Subject: store.Deref(e.Subject), Kind: e.Kind, Message: e.Message, Data: e.Data},
			{At: e.At, Subject: subject, Kind: eventRoundResult, Data: []byte(`{"outcome":"` + pipeline.OutcomePosted + `"}`)},
		}, e.At, e.At)
		if got := days[0].Incidents[0].End; got != c.want {
			t.Errorf("%s: %s, want %s; event %q %s", name, got, c.want, e.Message, e.Data)
		}
	}
}

// stopAskedBy is who the last pr.aborted of subject says asked, "" without
// one.
func (h *harness) stopAskedBy(subject string) string {
	h.t.Helper()
	evs := kindOf(subjectEvents(h.t, h, subject), "pr.aborted")
	if len(evs) == 0 {
		return ""
	}
	var d struct {
		By string `json:"by"`
	}
	if err := json.Unmarshal(evs[len(evs)-1].Data, &d); err != nil {
		h.t.Fatal(err)
	}
	return d.By
}

// A release or cleanup that a request brings is marked as yours in its
// event, also when it fails.
func TestARequestedCleanupIsMarkedAsYours(t *testing.T) {
	h := newHarness(t)
	h.enqueue(ReqCleanup, CleanupPayload{Plan: &cleanup.Plan{Actions: []cleanup.Action{
		{Kind: cleanup.KindRelease, Subject: "review9", Why: "requested", SlotID: 999, Slot: "review9"}}}})
	h.tick()
	evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, "cleanup."+cleanup.KindRelease)
	if err != nil || len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"by":"`+incidents.ByPerson+`"`) {
		t.Fatalf("events %+v, %v: want one that says a person asked", evs, err)
	}
}
