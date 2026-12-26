package incidents

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The events of a setup failure that several slots of a pool share (the
// review daemon's shared_setup.go), their subject "pool:<repo>": the raise
// and the end, whose data names the slots and PRs it had, and in ended_by
// what ended it.
const (
	SetupStepFailed   = "slot.setup_step_failed" // one failed step: its data names the slot, the PR, the pool and the signature
	SharedSetupJoined = "slot.shared_failure_joined"
	SharedSetupOpened = "slot.shared_failure"
	SharedSetupEnded  = "slot.shared_failure_ended"

	SharedByCode     = "code"     // a try, a round or a release of the daemon's, with no command, build or config between
	SharedByOperator = "operator" // a step the operator agent asked for, with no command, build or config between
	SharedByCommand  = "command"  // a repair or a release somebody asked for, now or meanwhile
	SharedByBuild    = "build"    // another build or config meanwhile
	SharedByNothing  = "nothing"  // nothing of it was left to try
)

// sharedCause is the cause of such an incident.
const sharedCause = "shared_setup"

// sharedBefore is how long before it was opened a raise belongs to it (the
// failures it was opened on), and sharedNear how close two repository raises
// from before magnum recorded each failed step (SetupStepFailed) are to count
// as one.
const (
	sharedBefore = 6 * time.Hour
	sharedNear   = 24 * time.Hour
)

// SharedCause is one cause that several slots or PRs had: a shared setup
// failure, or raises whose cause is in the repository and that came together.
type SharedCause struct {
	Subject string    `json:"subject"` // "pool example/app"; "" when only the raises tell of it
	Raised  time.Time `json:"raised"`
	Ended   string    `json:"ended,omitempty"` // how the shared failure ended, "" while it is open or without one
	End     End       `json:"end,omitempty"`
	// Raises are the incidents that belong to it.
	Raises []Judged `json:"raises,omitempty"`
}

// sharedSpan is a shared failure as its events tell it.
type sharedSpan struct {
	subject  string
	from, to time.Time       // to is zero while it is open
	causes   map[string]bool // the signatures it had
}

func (s *sharedSpan) take(data json.RawMessage) {
	var d struct{ Signatures []string }
	_ = json.Unmarshal(data, &d)
	for _, n := range d.Signatures {
		s.causes[n] = true
	}
}

// has reports a raise at at, whose subject's latest failed step before it was
// f, that belongs to s: the same pool, and a cause of s.
func (s *sharedSpan) has(at time.Time, f setupStep) bool {
	return s.subject == "pool "+f.Pool && s.causes[f.Signature] &&
		!at.Before(s.from.Add(-sharedBefore)) && (s.to.IsZero() || !at.After(s.to))
}

// setupStep is a failed step of a slot's setup.
type setupStep struct {
	at                        time.Time
	Pool, Slot, PR, Signature string
}

// setupSteps are the failed steps of each slot and PR (by their labels),
// oldest first, and when the first of all was: a raise from before it is of a
// build that recorded none.
type setupSteps struct {
	of    map[string][]setupStep
	first time.Time
}

func setupStepsOf(events []Event) setupSteps {
	out := setupSteps{of: map[string][]setupStep{}}
	for _, e := range events {
		if e.Kind != SetupStepFailed {
			continue
		}
		if out.first.IsZero() {
			out.first = e.At
		}
		s := setupStep{at: e.At}
		if json.Unmarshal(e.Data, &s) != nil {
			continue
		}
		out.of["slot "+s.Slot] = append(out.of["slot "+s.Slot], s)
		if s.PR != "" {
			out.of[s.PR] = append(out.of[s.PR], s)
		}
	}
	return out
}

// before is subject's latest failed step at at.
func (s setupSteps) before(subject string, at time.Time) (setupStep, bool) {
	for _, f := range slices.Backward(s.of[subject]) {
		if !f.at.After(at) {
			return f, true
		}
	}
	return setupStep{}, false
}

// old reports a raise from before the failed steps were recorded.
func (s setupSteps) old(at time.Time) bool { return s.first.IsZero() || at.Before(s.first) }

// sharedSpans are the shared failures of events, oldest first.
func sharedSpans(events []Event) []*sharedSpan {
	var out []*sharedSpan
	open := map[string]*sharedSpan{}
	for _, e := range events {
		s := open[e.Subject]
		switch e.Kind {
		case SharedSetupOpened:
			if s == nil {
				s = &sharedSpan{subject: label(e.Subject), from: e.At, causes: map[string]bool{}}
				out, open[e.Subject] = append(out, s), s
			}
			s.take(e.Data)
		case SharedSetupJoined:
			if s != nil {
				s.take(e.Data)
			}
		case SharedSetupEnded:
			if s != nil {
				s.take(e.Data)
				s.to = e.At
				delete(open, e.Subject)
			}
		}
	}
	return out
}

// sharedIncident is the shared failure t, which the code or the operator agent may have taken back.
func (t *trouble) sharedIncident() Incident {
	if len(t.standing()) > 0 {
		return t.incident()
	}
	first, end := t.raises[0], EndCode
	if first.class == RepairedByAgent {
		end = EndOperator
	}
	return Incident{Subject: label(t.subject), Cause: t.cause, Class: first.class, Words: first.words,
		Raised: first.at, EndedAt: t.ended, End: end, Origin: first.origin}
}

// shareCauses gathers p's shared causes, and takes the raises that belong to
// one out of repo, the incidents left out for their cause in the repository.
// A raise belongs to a shared failure by the cause its slot or PR recorded
// last; only raises from before magnum recorded any are gathered by time. none
// are those no command ended: they keep their place there, and only show that
// a raise beside them was not alone.
func shareCauses(p Period, repo, none []Judged) (shared []SharedCause, left []Judged) {
	shared, left = []SharedCause{}, []Judged{}
	for _, i := range p.Shared {
		shared = append(shared, SharedCause{Subject: i.Subject, Raised: i.Raised, End: i.End, Ended: i.endWords()})
	}
	var alone, near []Judged
	for _, r := range repo {
		if n := p.spanOf(r.Incident); n >= 0 {
			shared[n].Raises = append(shared[n].Raises, r)
			continue
		}
		if alone = append(alone, r); p.steps.old(r.Raised) {
			near = append(near, r)
		}
	}
	for _, r := range none {
		if r.Origin == OriginRepository && p.steps.old(r.Raised) {
			near = append(near, r)
		}
	}
	slices.SortStableFunc(near, func(a, b Judged) int { return a.Raised.Compare(b.Raised) })
	moved := map[key]bool{}
	for len(near) > 0 {
		n := slices.IndexFunc(near, func(r Judged) bool { return r.Raised.Sub(near[0].Raised) > sharedNear })
		if n < 0 {
			n = len(near)
		}
		group := near[:n]
		if !slices.ContainsFunc(group, func(r Judged) bool { return r.Subject != group[0].Subject }) {
			near = near[1:] // a later one of the group may be near the next
			continue
		}
		near = near[n:]
		shared = append(shared, SharedCause{Raised: group[0].Raised, Raises: slices.Clone(group)})
		for _, r := range group {
			moved[raiseKey(r)] = true
		}
	}
	for _, r := range alone {
		if !moved[raiseKey(r)] {
			left = append(left, r)
		}
	}
	return shared, left
}

func raiseKey(r Judged) key { return key{r.Subject, r.Cause + r.Raised.String()} }

// spanOf is the index in p.Shared of the shared failure that i belongs to, -1
// for none.
func (p Period) spanOf(i Incident) int {
	f, ok := p.steps.before(i.Subject, i.Raised)
	if !ok {
		return -1
	}
	for _, s := range p.spans {
		if s.has(i.Raised, f) {
			return slices.IndexFunc(p.Shared, func(in Incident) bool { return in.Subject == s.subject && in.Raised.Equal(s.from) })
		}
	}
	return -1
}

// name says c for the line: what it was, when, and how it ended.
func (c SharedCause) name() string {
	at := c.Raised.Local().Format("2006-01-02 15:04")
	if c.Subject == "" {
		var ended, subjects []string
		for _, r := range c.Raises {
			if !slices.Contains(subjects, r.Subject) {
				subjects = append(subjects, r.Subject)
			}
			how := r.endWords()
			if how == "" {
				how = "still open"
			} else {
				how = "ended " + how
			}
			ended = append(ended, r.Subject+" "+how)
		}
		return strings.Join(subjects, " and ") + " " + at + " (" + strings.Join(ended, ", ") + ")"
	}
	how := "still open"
	if c.Ended != "" {
		how = "ended " + c.Ended
	}
	if n := len(c.Raises); n > 0 {
		how += fmt.Sprintf("; %s of it", count(n, "raise", "raises"))
	}
	return c.Subject + " " + at + " (" + how + ")"
}

// sharedWords is the line of the shared causes.
func (q OperatorQuestion) sharedWords() string {
	names := make([]string, len(q.Shared))
	for n, c := range q.Shared {
		names[n] = c.name()
	}
	return fmt.Sprintf("one cause in several slots or PRs: %d: %s", len(q.Shared), strings.Join(names, ", "))
}
