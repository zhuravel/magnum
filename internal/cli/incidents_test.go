package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
)

// inspNowAt sets the commands' clock for the test.
func inspNowAt(t *testing.T, now time.Time) {
	t.Helper()
	prev := inspNow
	inspNow = func() time.Time { return now }
	t.Cleanup(func() { inspNow = prev })
}

// `magnum status` says in one line what broke today, what code repaired and
// what needed you, and its --json has the day; yesterday's incidents are not
// in it, and the screens, which show no such line, read no events for it.
func TestStatusSaysTodaysIncidents(t *testing.T) {
	_, st, d, now := statusFixture(t)
	line := func(o statusOptions) (statusReport, string) {
		t.Helper()
		r, err := statusGather(context.Background(), d, o)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		statusRender(&b, r)
		for l := range strings.Lines(b.String()) {
			if strings.HasPrefix(l, "incidents") {
				return r, strings.TrimSpace(l)
			}
		}
		return r, ""
	}
	o := statusOptions{Incidents: true}
	if _, got := line(o); got != "incidents today: none" {
		t.Fatalf("line %q", got)
	}
	statsEvent(t, st, now.Add(-26*time.Hour), "slot:review2", "slot.auto_repaired", "x", "")
	statsEvent(t, st, now.Add(-time.Hour), "slot:review1", "slot.auto_repaired", "x", "")
	statsEvent(t, st, now.Add(-time.Hour), "pr:example/app#12", store.EventPRNeedsAttention, "agent_busy: x", "")
	r, got := line(o)
	if want := "incidents today: 1 repaired by code, 1 stayed broken and needed you: example/app#12 (an agent that did not stop)"; got != want {
		t.Fatalf("line %q\nwant %q", got, want)
	}
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"subject":"example/app#12","cause":"agent_busy","class":"needs_person","words":"an agent that did not stop","raised":"`; !strings.Contains(string(js), want) {
		t.Fatalf("--json lacks %s: %s", want, js)
	}
	if r, got := line(statusScreenOptions(o)); r.Incidents != nil || got != "" {
		t.Fatalf("a screen's gather reads the incidents: %+v %q", r.Incidents, got)
	}
}

// `magnum stats --incidents` prints a line per local day since a date, the
// quiet days too, and the count of the period; --json has the same days.
func TestStatsIncidentsPrintsALineADayAndTheTotal(t *testing.T) {
	f := newInspFixture(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	inspNowAt(t, now)
	st := f.store()
	at := func(d int) time.Time { return time.Date(2026, 12, d, 10, 0, 0, 0, time.Local) }
	statsEvent(t, st, at(23), "slot:review1", "slot.release_given_up", "x", "")
	statsEvent(t, st, at(24), "slot:review1", "slot.release_given_up", "x", "")
	statsEvent(t, st, at(26), "slot:review1", "slot.release_given_up", "x", "")
	statsEvent(t, st, at(26), "pr:example/app#12", store.EventPRNeedsAttention, "failed: x", `{"stage":"agents"}`)
	statsEvent(t, st, at(26).Add(time.Hour), "pr:example/app#12", "pr.forced", "magnum review: needs_attention → queued (forced)", "")
	statsEvent(t, st, at(26).Add(2*time.Hour), "pr:example/app#12", "engine.round_result", "x", `{"outcome":"posted"}`)
	statsEvent(t, st, at(26), "slot:review2", "slot.auto_repaired", "x", "")
	// Raised three weeks before the period, ended in it.
	statsEvent(t, st, at(3), "pr:example/app#13", store.EventPRNeedsAttention, "agent_busy: x", "")
	statsEvent(t, st, at(24), "pr:example/app#13", "pr.head_changed", "x", "")
	statsEvent(t, st, at(24), "pr:example/app#13", "engine.round_start", "x", "")
	if code := f.run("stats", "--incidents", "--since", "2026-12-24"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err)
	}
	want := `began before 2026-12-24, ended or had a step of yours since: 1 stayed broken and needed you: example/app#13 (an agent that did not stop; ended by a new push)
2026-12-24: 1 stayed broken and needed you: slot review1 (a slot that does not release)
2026-12-25: none
2026-12-26: 1 repaired by code, 2 stayed broken and needed you: slot review1 (a slot that does not release), example/app#12 (its rounds failed on every try; ended by your command: review started again)
2026-12-27: none
since 2026-12-24: 4 incidents stayed broken after a repair (3 different things): 1 ended by your command, 1 by a new push, 2 still open; 1 repaired by code
ended by a step an agent could take: example/app#12 2026-12-26 10:00 (review started again)
for the operator question: 1 incident in 1 moment that a person ended with a step an agent could take; 0 incidents in 0 moments to judge by hand; 0 left out; 2 that no magnum command of yours ended; 3 in all, each counted once
`
	if got := f.Out.String(); got != want {
		t.Fatalf("output\n%s\nwant\n%s", got, want)
	}
	if code := f.run("stats", "--incidents", "--since", "2026-12-24", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err)
	}
	for _, field := range []string{`"operator_question":`, `"left_out":`, `"judge_by_hand":`, `"person_only":[]`, `"no_command":`} {
		if !strings.Contains(strings.ReplaceAll(f.Out.String(), ": ", ":"), field) {
			t.Fatalf("--json lacks %s:\n%s", field, f.Out)
		}
	}
	var rep statsIncidents
	if err := json.Unmarshal(f.Out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Days) != 4 || rep.Total != (incidents.Total{NeedsPerson: 4, Things: 3, Ends: incidents.Ends{Command: 1, Push: 1, Open: 2}, Repaired: 1}) || rep.Operator.Clear.Count != 1 || len(rep.Before) != 1 {
		t.Fatalf("--json %+v", rep)
	}
}

// A period that starts before the events magnum keeps says so: its first
// days can lack incidents. A --since within a day counts that whole day, and
// --repo is refused, since a slot or an agent CLI has no repository.
func TestStatsIncidentsSaysWhereItsEventsEnd(t *testing.T) {
	f := newInspFixture(t)
	inspNowAt(t, time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local))
	statsEvent(t, f.store(), time.Date(2026, 12, 26, 1, 0, 0, 0, time.Local), "slot:review2", "slot.auto_repaired", "x", "")
	if code := f.run("stats", "--incidents", "--since", "24h"); code != 0 || !strings.HasPrefix(f.Out.String(), "2026-12-26: 1 repaired by code\n") {
		t.Fatalf("exit %d, output\n%s%s", code, f.Out, f.Err)
	}
	if strings.Contains(f.Out.String(), "keep_events") {
		t.Fatalf("a short period warns of the retention:\n%s", f.Out)
	}
	if code := f.run("stats", "--incidents", "--since", "40d"); code != 0 ||
		!strings.Contains(f.Out.String(), "events are kept 30 days ([daemon] keep_events): the days up to 2026-11-27 can lack incidents\n") {
		t.Fatalf("exit %d, output\n%s%s", code, f.Out, f.Err)
	}
	if code := f.run("stats", "--incidents", "--repo", "example/app"); code != 2 {
		t.Fatalf("--repo: exit %d, want a usage error", code)
	}
}

// The line reads what the rules count besides the table's kinds: a warning
// no row names, and the failures of the evening before.
func TestStatusSaysWhatTheIncidentRulesFind(t *testing.T) {
	_, st, d, now := statusFixture(t)
	for i := range 120 {
		subject := "slot:review1"
		if _, err := st.AppendEvent(context.Background(), store.Event{At: now.Add(-time.Duration(i) * time.Second), Level: "warn",
			Subject: &subject, Kind: "slot.evict_failed", Message: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	midnight := dayStart(now)
	for _, at := range []time.Time{midnight.Add(-12 * time.Hour), midnight.Add(-6 * time.Hour), midnight.Add(time.Minute)} {
		statsEvent(t, st, at, "slot:review2", "slot.auto_repair_failed", "x", "")
	}
	r, err := statusGather(context.Background(), d, statusOptions{Incidents: true})
	if err != nil {
		t.Fatal(err)
	}
	want := "incidents today: 1 stayed broken and needed you: slot review2 (a broken slot); the warning slot.evict_failed repeated 120 times"
	if got := r.Incidents.Line("incidents today"); got != want {
		t.Fatalf("line %q\nwant %q", got, want)
	}
}
