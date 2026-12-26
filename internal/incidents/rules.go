package incidents

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Lookback is how long before a period's first day Days needs its events:
// the longest window of a rule.
const Lookback = 24 * time.Hour

// Reach is how long before a period's first day the events of Kinds are read,
// so that an incident raised before it and ended in it is seen whole: as long
// as [daemon] keep_events keeps them by default.
const Reach = 30 * 24 * time.Hour

// Rule turns events that repeat, or a hold that lasts, into an incident of
// Class or a mention in the daily line. Days evaluates the rules when the
// line is read; nothing runs in the daemon.
type Rule struct {
	Name string
	// Kinds counts the events of these kinds per subject, Levels every kind
	// of event of these levels per kind, whatever its subjects.
	Kinds, Levels []string
	Not           Field // but no event with this field
	// Limit events within Window trip the rule. With Until instead, one of
	// Kinds trips it when no event of that kind follows for the subject
	// within Window.
	Window time.Duration
	Limit  int
	Until  string
	// What follows: an incident (Class, Cause and Words as in a Row), or
	// Mention, with {subject}, {kind}, {n}, the day's largest count, and
	// {count}, the number the event's data gives.
	Class        Class
	Cause, Words string
	Mention      string
	Why          string
}

// Rules is the rule table.
var Rules = []Rule{
	{Name: "slot repair keeps failing", Kinds: []string{"slot.auto_repair_failed"}, Not: Field{"try_of", sharedCause}, Window: 24 * time.Hour, Limit: 3,
		Class: NeedsPerson, Cause: "slot", Words: "a broken slot",
		Why: "the daemon tries every 6 hours by default: three failures are most of a day without the slot"},
	{Name: "agent CLI held for long", Kinds: []string{"kind.held"}, Until: "kind.hold_lifted", Window: 6 * time.Hour,
		Class: NeedsPerson, Cause: "launches", Words: "an agent CLI that did not launch",
		Why: "a round probes the CLI every 15 minutes at the soonest: after 6 hours the cause is not a passing one"},
	{Name: "slot repair does not hold", Kinds: []string{"slot.auto_repaired"}, Window: 24 * time.Hour, Limit: 3,
		Mention: "{subject} broke again after its repair: {n} repairs in 24 h",
		Why:     "each repair alone reads as good news"},
	{Name: "agents do not park", Kinds: []string{"pr.park_failed"}, Window: 24 * time.Hour, Limit: 3,
		Mention: "the agents of {subject} could not be parked: {n} causes in 24 h",
		Why:     "the event is written once per change of cause, and the park goes on by itself: worth a look, not a person's work yet"},
	{Name: "outages repeat", Kinds: []string{"infra.paused"}, Window: 24 * time.Hour, Limit: 5,
		Mention: "the network or git host failed {n} times in 24 h",
		Why:     "each pause ends by itself, a line that drops all day does not"},
	{Name: "a warning repeats", Levels: []string{"warn", "error"}, Window: 24 * time.Hour, Limit: 100,
		Mention: "the warning {kind} repeated {n} times",
		Why:     "a warning written a hundred times a day has a cause nobody looked at"},
	{Name: "a log line repeats", Kinds: []string{"log.repeated"}, Window: 24 * time.Hour, Limit: 1,
		Mention: `the log warning "{subject}" came {count} times in an hour`,
		Why:     "it is in the daemon's log alone, which nobody reads; the daemon writes the event once a day per line"},
}

// counts reports whether r counts e, and under which group.
func (r Rule) counts(e Event) (group string, ok bool) {
	if len(r.Levels) > 0 {
		return e.Kind, slices.Contains(r.Levels, e.Level)
	}
	return e.Subject, slices.Contains(r.Kinds, e.Kind) && (r.Not == Field{} || dataString(e.Data, r.Not.Name) != r.Not.Value)
}

// trip is one time a rule tripped: when, by which event, and the events in
// its window.
type trip struct {
	at time.Time
	by Event
	n  int
}

// trips are r's trips over events, oldest first, up to to.
func (r Rule) trips(events []Event, to time.Time) []trip {
	var out []trip
	seen := map[string][]time.Time{}
	for i, e := range events {
		group, ok := r.counts(e)
		if !ok {
			continue
		}
		if r.Until != "" {
			at := e.At.Add(r.Window)
			ended := slices.ContainsFunc(events[i+1:], func(l Event) bool {
				return l.Kind == r.Until && l.Subject == e.Subject && !l.At.After(at)
			})
			if !ended && !at.After(to) {
				out = append(out, trip{at, e, 1})
			}
			continue
		}
		in := append(slices.DeleteFunc(seen[group], func(t time.Time) bool { return !t.After(e.At.Add(-r.Window)) }), e.At)
		if seen[group] = in; len(in) >= r.Limit {
			out = append(out, trip{e.At, e, len(in)})
		}
	}
	return out
}

// ruleRaises are the incidents the rules make of events, oldest first.
func ruleRaises(events []Event, to time.Time) []raise {
	var out []raise
	for _, r := range Rules {
		if r.Class == "" {
			continue
		}
		for _, t := range r.trips(events, to) {
			out = append(out, raise{t.at, t.by, r})
		}
	}
	slices.SortStableFunc(out, func(a, b raise) int { return a.at.Compare(b.at) })
	return out
}

// mention adds what the other rules say of events to their days.
func mention(byDate map[string]*dayFold, events []Event, to time.Time) {
	for _, r := range Rules {
		if r.Class != "" {
			continue
		}
		most := map[key]trip{} // by date and group: the day's largest count
		for _, t := range r.trips(events, to) {
			group, _ := r.counts(t.by)
			if k := (key{dateOf(t.at), group}); byDate[k.subject] != nil && t.n > most[k].n {
				most[k] = t
			}
		}
		for _, t := range slices.SortedFunc(maps.Values(most), func(a, b trip) int {
			return cmp.Or(cmp.Compare(b.n, a.n), cmp.Compare(a.by.Kind, b.by.Kind), cmp.Compare(a.by.Subject, b.by.Subject))
		}) {
			f := byDate[dateOf(t.at)]
			f.mentions = append(f.mentions, strings.NewReplacer("{subject}", label(t.by.Subject), "{kind}", t.by.Kind,
				"{n}", strconv.Itoa(t.n), "{count}", dataCount(t.by.Data)).Replace(r.Mention))
		}
	}
}

// dataCount is the number "count" of an event's data, "?" without one.
func dataCount(data json.RawMessage) string {
	var d struct {
		Count *int `json:"count"`
	}
	if json.Unmarshal(data, &d) != nil || d.Count == nil {
		return "?"
	}
	return strconv.Itoa(*d.Count)
}
