// Package incidents says what became of each thing that broke, from the
// audit events magnum records anyway: code repaired it, a try of the repair
// failed and more follow, or it stayed broken after its repair and needed a
// person (stdlib only, pure). The table of events is table.go; Days folds a
// period's events into one Day per local day, in which an incident (one
// subject, one cause) counts once however often its event repeats, and
// evaluates the rules on repeated events (rules.go).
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
	Repaired    Class = "repaired"     // code repaired it by itself
	FailedTry   Class = "failed_try"   // one try of its repair failed, more follow
	NeedsPerson Class = "needs_person" // it stayed broken after its repair and needed a person
)

// Event is the part of an audit event the table reads.
type Event struct {
	At      time.Time
	Level   string
	Subject string // "pr:owner/name#N", "slot:<name>", "tool:<kind>", or ""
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
		(r.Data == Field{} || dataString(e.Data, r.Data.Name) == r.Data.Value)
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
}

// Day is a local day's incidents, in the order they began, those of a rule
// last.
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
	class Class
	words string
}

// dayFold gathers one day's hits.
type dayFold struct {
	date string
	keys []key // in the order they began
	hits map[key][]hit
	// mentions are the rules' words.
	mentions []string
}

func (f *dayFold) add(k key, h hit) {
	if _, ok := f.hits[k]; !ok {
		f.keys = append(f.keys, k)
	}
	f.hits[k] = append(f.hits[k], h)
}

// takeBack gives the last raise of k the result h; false when k has none.
func (f *dayFold) takeBack(k key, h hit) bool {
	for i, was := range slices.Backward(f.hits[k]) {
		if was.class == NeedsPerson {
			f.hits[k][i] = h
			return true
		}
	}
	return false
}

// day is the fold's result: an incident that needed a person stays one, else
// its last result counts.
func (f *dayFold) day() Day {
	d := Day{Date: f.date, Incidents: []Incident{}, Mentions: f.mentions}
	for _, k := range f.keys {
		hits := f.hits[k]
		h := hits[len(hits)-1]
		if i := slices.IndexFunc(hits, func(h hit) bool { return h.class == NeedsPerson }); i >= 0 {
			h = hits[i]
		}
		d.Incidents = append(d.Incidents, Incident{Subject: label(k.subject), Cause: k.cause, Class: h.class, Words: h.words})
	}
	return d
}

// Days folds events, oldest first, into one Day for each local day from
// from's to to's, the days without an incident too. A raise the code took
// back is taken back on the day it was raised. The rules need the events
// from Lookback before the first day on.
func Days(events []Event, from, to time.Time) []Day {
	var folds []*dayFold
	byDate := map[string]*dayFold{}
	y, m, d := from.Local().Date()
	for i := 0; ; i++ {
		day := time.Date(y, m, d+i, 0, 0, 0, 0, time.Local)
		if day.After(to) {
			break
		}
		f := &dayFold{date: dateOf(day), hits: map[key][]hit{}}
		folds, byDate[f.date] = append(folds, f), f
	}
	for _, e := range events {
		i := slices.IndexFunc(Rows, func(r Row) bool { return r.matches(e) })
		if i < 0 {
			continue
		}
		r := Rows[i]
		k, h := key{e.Subject, r.Cause}, hit{r.Class, r.Words}
		if r.TakesBack && takeBack(folds, k, h, dateOf(e.At)) {
			continue
		}
		if f := byDate[dateOf(e.At)]; f != nil {
			f.add(k, h)
		}
	}
	applyRules(byDate, events, to)
	out := make([]Day, len(folds))
	for i, f := range folds {
		out[i] = f.day()
	}
	return out
}

// takeBack takes back the newest raise of k on a day up to until.
func takeBack(folds []*dayFold, k key, h hit, until string) bool {
	for _, f := range slices.Backward(folds) {
		if f.date <= until && f.takeBack(k, h) {
			return true
		}
	}
	return false
}

func dateOf(t time.Time) string { return t.Local().Format(time.DateOnly) }

// label is an audit subject as the daily line names it.
func label(subject string) string {
	kind, name, ok := strings.Cut(subject, ":")
	switch {
	case subject == "":
		return "magnum"
	case ok && kind == "slot":
		return "slot " + name
	case ok && (kind == "pr" || kind == "tool" || kind == "log"):
		return name
	}
	return subject
}
