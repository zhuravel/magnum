// Package incidents says what became of each thing that broke, from the
// audit events magnum records anyway: code repaired it, a try of the repair
// failed and more follow, or it stayed broken after its repair and needed a
// person (stdlib only, pure). The table of events is table.go; Days folds a
// period's events into one Day per local day, in which an incident (one
// subject, one cause) counts once however often its event repeats, and
// evaluates the rules on repeated events (rules.go). ends.go says how an
// incident that needed a person ended, and whose cause it was.
package incidents

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Class is what became of an incident.
type Class string

// The classes.
const (
	Repaired Class = "repaired" // code repaired it by itself
	// RepairedByAgent: a step the operator agent asked for and the daemon ran
	// ended it, with nothing of a person's between.
	RepairedByAgent Class = "repaired_by_agent"
	FailedTry       Class = "failed_try"   // one try of its repair failed, more follow
	NeedsPerson     Class = "needs_person" // it stayed broken after its repair and needed a person
)

// repairs reports a repair with nothing of a person's in it.
func (c Class) repairs() bool { return c == Repaired || c == RepairedByAgent }

// Event is the part of an audit event the table reads.
type Event struct {
	At      time.Time
	Level   string
	Subject string // "pr:owner/name#N", "slot:<name>", "pool:<repo>", "tool:<kind>", or ""
	Kind    string
	Message string
	Data    json.RawMessage
}

// Field is a string field of an event's data and the value it must have; the
// zero Field asks nothing.
type Field struct{ Name, Value string }

// Row counts the events of Kind that pass its filters as Class. Every filter
// left empty passes.
type Row struct {
	Kind  string
	Level string // the event's level
	Lead  string // the message starts with "<Lead>: ": an attention's kind
	Says  string // the message holds these fixed words of magnum's own
	Data  Field  // the event's data has this field
	Not   Field  // the event's data has another value here, or none
	Class Class
	// Cause names the incident with its subject: the rows of one cause are
	// one incident, so a repair ends what its failed tries began.
	Cause string
	// TakesBack says that the code took back the last raise of the subject
	// and cause by itself: that raise becomes this row's class.
	TakesBack bool
	Words     string // the incident in the daily line
	Why       string // why it has its class
}

// Skip is an event that is no incident, and why.
type Skip struct{ Kind, Lead, Why string }

// Kinds are the event kinds Days reads by name, sorted.
func Kinds() []string {
	var out []string
	for _, r := range Rows {
		out = append(out, r.Kind)
	}
	for _, r := range Rules {
		if out = append(out, r.Kinds...); r.Until != "" {
			out = append(out, r.Until)
		}
	}
	for _, s := range Steps {
		out = append(out, s.Kind)
	}
	out = append(out, SetupStepFailed)
	slices.Sort(out)
	return slices.Compact(out)
}

// Levels are the event levels whose every event Days reads, sorted.
func Levels() []string {
	var out []string
	for _, r := range Rules {
		out = append(out, r.Levels...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// matches reports whether r counts e.
func (r Row) matches(e Event) bool {
	return r.Kind == e.Kind && (r.Level == "" || r.Level == e.Level) &&
		(r.Lead == "" || strings.HasPrefix(e.Message, r.Lead+": ")) &&
		strings.Contains(e.Message, r.Says) &&
		(r.Data == Field{} || dataString(e.Data, r.Data.Name) == r.Data.Value) &&
		(r.Not == Field{} || dataString(e.Data, r.Not.Name) != r.Not.Value)
}

// dataString is the string field name of an event's data, "" without one.
func dataString(data json.RawMessage, name string) string {
	var m map[string]any
	if len(data) == 0 || json.Unmarshal(data, &m) != nil {
		return ""
	}
	s, _ := m[name].(string)
	return s
}

// Incident is one subject and cause on one local day.
type Incident struct {
	Subject string `json:"subject"` // "example/app#12", "slot review1", "codex"; "magnum" for the daemon itself
	Cause   string `json:"cause"`
	Class   Class  `json:"class"`
	Words   string `json:"words"`
	// Of an incident that needed a person: when it was first raised and when
	// it ended, how as far as the events tell now, the person's step that
	// ended it or may have (Step.Command, its words in
	// Ended), and whose cause it was.
	Raised  time.Time `json:"raised,omitzero"`
	EndedAt time.Time `json:"ended_at,omitzero"`
	End     End       `json:"end,omitempty"`
	Command string    `json:"command,omitempty"`
	Ended   string    `json:"ended,omitempty"`
	// Doubt says in fixed words what the events do not tell of that step.
	Doubt  string `json:"doubt,omitempty"`
	Origin Origin `json:"origin,omitempty"`
}

// Day is a local day's incidents, in the order they began. A thing that
// needed a person, worked and broke again the same day is two of them.
type Day struct {
	Date      string     `json:"date"` // 2006-01-02
	Incidents []Incident `json:"incidents"`
	Mentions  []string   `json:"mentions,omitempty"` // what the rules say besides
}

// Count is how many of the day's incidents are of class c.
func (d Day) Count(c Class) int {
	n := 0
	for _, i := range d.Incidents {
		if i.Class == c {
			n++
		}
	}
	return n
}

// key is an incident's subject and cause.
type key struct{ subject, cause string }

// hit is one result of an incident.
type hit struct {
	at     time.Time
	class  Class
	words  string
	origin Origin   // of a raise
	of     *trouble // of a raise that stands: what it is part of
}

// dayFold gathers one day's hits.
type dayFold struct {
	date string
	keys []key // in the order they began
	hits map[key][]*hit
	// mentions are the rules' words.
	mentions []string
}

func (f *dayFold) add(k key, h *hit) {
	if _, ok := f.hits[k]; !ok {
		f.keys = append(f.keys, k)
	}
	f.hits[k] = append(f.hits[k], h)
}

// day is the fold's result: what needed a person stays that, else the last
// result counts.
func (f *dayFold) day() Day {
	d := Day{Date: f.date, Incidents: []Incident{}, Mentions: f.mentions}
	for _, k := range f.keys {
		var seen []*trouble
		for _, h := range f.hits[k] {
			if h.of != nil && !slices.Contains(seen, h.of) {
				seen = append(seen, h.of)
				d.Incidents = append(d.Incidents, h.of.incident())
			}
		}
		if len(seen) == 0 {
			h := f.hits[k][len(f.hits[k])-1]
			d.Incidents = append(d.Incidents, Incident{Subject: label(k.subject), Cause: k.cause, Class: h.class, Words: h.words})
		}
	}
	return d
}

// Period is what broke in a period.
type Period struct {
	Days []Day
	// Before are the incidents that needed a person, were raised before the
	// first day alone, and ended in the period or are open and had a person's
	// step in it.
	Before []Incident
	// NeedsPerson are the period's incidents that needed a person, each once:
	// raised or ended in it, or open with a person's step in it.
	NeedsPerson []Incident
	// Shared are the setup failures several slots of a pool shared
	// (SharedSetupOpened), those that code repaired too.
	Shared []Incident

	spans []*sharedSpan
	steps setupSteps
}

// Fold folds events, oldest first, into one Day for each local day from
// from's to to's, the days without an incident too. A raise the code took
// back is taken back on the day it was raised. The rules need the events
// from Lookback before the first day on, and how an incident ended needs
// those of Kinds from its raise on (Reach).
func Fold(events []Event, from, to time.Time) Period {
	var folds []*dayFold
	byDate := map[string]*dayFold{}
	y, m, d := from.Local().Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	for i := 0; ; i++ {
		day := time.Date(y, m, d+i, 0, 0, 0, 0, time.Local)
		if day.After(to) {
			break
		}
		f := &dayFold{date: dateOf(day), hits: map[key][]*hit{}}
		folds, byDate[f.date] = append(folds, f), f
	}
	w := walk{byDate: byDate, troubles: troubles{open: map[key]*trouble{}}, raises: ruleRaises(events, to)}
	for _, e := range events {
		w.raiseBefore(e.At)
		w.event(e)
	}
	w.raiseBefore(to.Add(1))
	mention(byDate, events, to)
	p := Period{Days: make([]Day, len(folds)), Before: []Incident{}, NeedsPerson: []Incident{}, spans: sharedSpans(events), steps: setupStepsOf(events)}
	for i, f := range folds {
		p.Days[i] = f.day()
	}
	for _, t := range w.all {
		if t.cause == sharedCause && (t.end == "" || !t.ended.Before(start)) {
			p.Shared = append(p.Shared, t.sharedIncident())
		}
		raises := t.standing()
		if len(raises) == 0 {
			continue
		}
		inside := !raises[len(raises)-1].at.Before(start)
		last := t.ended
		if t.end == "" {
			last = t.didAt
		}
		if !inside && last.Before(start) { // over before, or open and nobody did anything since
			continue
		}
		p.NeedsPerson = append(p.NeedsPerson, t.incident())
		if !inside {
			p.Before = append(p.Before, t.incident())
		}
	}
	return p
}

// Days are the days of Fold.
func Days(events []Event, from, to time.Time) []Day { return Fold(events, from, to).Days }

// walk goes through the events of Days, oldest first.
type walk struct {
	troubles
	byDate map[string]*dayFold
	raises []raise // the rules', oldest first, those still to come
}

// raise is an incident of a rule.
type raise struct {
	at time.Time
	by Event
	of Rule
}

// raiseBefore adds the rules' raises from before t.
func (w *walk) raiseBefore(t time.Time) {
	for len(w.raises) > 0 && w.raises[0].at.Before(t) {
		r := w.raises[0]
		w.raises = w.raises[1:]
		w.add(r.at, key{r.by.Subject, r.of.Cause}, &hit{class: r.of.Class, words: r.of.Words}, r.by)
	}
}

// add counts h, read from e, on the day of at; one that needs a person
// starts a trouble or goes on with it, also on a day outside the period.
func (w *walk) add(at time.Time, k key, h *hit, e Event) {
	h.at = at
	if h.class == NeedsPerson {
		h.origin = originOf(k.cause, e)
		w.raise(k, h)
	}
	if f := w.byDate[dateOf(at)]; f != nil {
		f.add(k, h)
	}
}

func (w *walk) event(e Event) {
	if i := slices.IndexFunc(Rows, func(r Row) bool { return r.matches(e) }); i >= 0 {
		w.row(Rows[i], e)
	}
	w.step(e)
}

// row counts e as r says. Nothing is a repair by code once a person did
// something about a raise of the subject that still stands.
func (w *walk) row(r Row, e Event) {
	k := key{e.Subject, r.Cause}
	switch {
	case r.Class.repairs() && w.commanded(e.Subject):
	case r.TakesBack && w.takeBack(k, r):
	default:
		w.add(e.At, k, &hit{class: r.Class, words: r.Words}, e)
	}
	if r.Class.repairs() {
		w.end(k, e.At, false)
	}
}

func dateOf(t time.Time) string { return t.Local().Format(time.DateOnly) }

// label is an audit subject as the daily line names it.
func label(subject string) string {
	kind, name, ok := strings.Cut(subject, ":")
	switch {
	case subject == "":
		return "magnum"
	case ok && (kind == "slot" || kind == "pool"):
		return kind + " " + name
	case ok && (kind == "pr" || kind == "tool" || kind == "log"):
		return name
	}
	return subject
}
