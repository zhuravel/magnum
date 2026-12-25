package incidents

import (
	"fmt"
	"slices"
	"strings"
)

// lineNames is how many incidents that needed a person the line names.
const lineNames = 3

// Line is the day in one line after label: what code repaired and what
// stayed broken and needed you, by name. A failed try is left out: more
// tries follow, and nobody has to act yet. The rules' mentions follow.
func (d Day) Line(label string) string {
	var parts, names []string
	if n := d.Count(Repaired); n > 0 {
		parts = append(parts, fmt.Sprintf("%d repaired by code", n))
	}
	for _, i := range d.Incidents {
		if i.Class == NeedsPerson {
			names = append(names, i.Subject+" ("+i.Words+endWords(i)+")")
		}
	}
	if n := len(names); n > 0 {
		more := ""
		if n > lineNames {
			names, more = names[:lineNames], fmt.Sprintf(" and %d more", n-lineNames)
		}
		parts = append(parts, fmt.Sprintf("%d stayed broken and needed you: %s%s", n, strings.Join(names, ", "), more))
	}
	if len(parts) == 0 {
		parts = []string{"none"}
	}
	return label + ": " + strings.Join(append([]string{strings.Join(parts, ", ")}, d.Mentions...), "; ")
}

// endWords is how i ended, for the line; "" while it is open.
func endWords(i Incident) string {
	switch i.End {
	case EndCommand:
		return "; ended by your command: " + i.Ended
	case EndPush:
		return "; ended by a new push"
	case EndCode:
		return "; ended by code"
	case EndBuild:
		return "; ended by a new build or config"
	case EndGitHub:
		return "; ended by a review request on GitHub"
	case EndClosed:
		return "; ended with the PR closed"
	case EndNotKnown:
		return "; ended, not known how"
	}
	return ""
}

// Total adds up the days of a period: an incident counts once a day, so one
// that lasts counts each day it is seen again, and Things counts each
// subject and cause that needed a person once.
type Total struct {
	NeedsPerson int  `json:"needs_person"`
	Things      int  `json:"things"`
	Ends        Ends `json:"ends"` // how those of NeedsPerson ended
	Repaired    int  `json:"repaired"`
	FailedTries int  `json:"failed_tries"`
}

// Ends counts the incidents that needed a person by their End.
type Ends struct {
	Command  int `json:"command"`
	Push     int `json:"push"`
	Code     int `json:"code"`
	Build    int `json:"build"`
	GitHub   int `json:"github"`
	Closed   int `json:"closed"`
	NotKnown int `json:"not_known"`
	Open     int `json:"open"`
}

func (n *Ends) add(e End) {
	switch e {
	case EndCommand:
		n.Command++
	case EndPush:
		n.Push++
	case EndCode:
		n.Code++
	case EndBuild:
		n.Build++
	case EndGitHub:
		n.GitHub++
	case EndClosed:
		n.Closed++
	case EndNotKnown:
		n.NotKnown++
	case EndOpen:
		n.Open++
	}
}

// Sum is the total of days.
func Sum(days []Day) Total {
	var t Total
	things := map[key]bool{}
	for _, d := range days {
		t.Repaired += d.Count(Repaired)
		t.FailedTries += d.Count(FailedTry)
		for _, i := range d.Incidents {
			if i.Class == NeedsPerson {
				t.NeedsPerson++
				t.Ends.add(i.End)
				things[key{i.Subject, i.Cause}] = true
			}
		}
	}
	t.Things = len(things)
	return t
}

// Line is the total in one line.
func (t Total) Line() string {
	out := count(t.NeedsPerson, "incident", "incidents") + " stayed broken after a repair"
	if t.NeedsPerson > 0 {
		var ends []string
		for _, e := range []struct {
			n     int
			words string
		}{
			{t.Ends.Command, "ended by your command"},
			{t.Ends.Push, "by a new push"},
			{t.Ends.Build, "by a new build or config"},
			{t.Ends.GitHub, "by a review request on GitHub"},
			{t.Ends.Closed, "with the PR closed"},
			{t.Ends.Code, "by code"},
			{t.Ends.NotKnown, "ended, not known how"},
			{t.Ends.Open, "still open"},
		} {
			if e.n == 0 {
				continue
			}
			words := e.words
			if len(ends) == 0 && (strings.HasPrefix(words, "by ") || strings.HasPrefix(words, "with ")) {
				words = "ended " + words
			}
			ends = append(ends, fmt.Sprintf("%d %s", e.n, words))
		}
		out += fmt.Sprintf(" (%s): %s", count(t.Things, "thing", "different things"), strings.Join(ends, ", "))
	}
	return out + fmt.Sprintf("; %d repaired by code", t.Repaired)
}

// OperatorQuestion answers whether an operator agent would have helped: the
// different incidents (a subject and cause once) that a person ended with a
// step such an agent may take alone (Step.Agent), without those whose cause
// is in the repository.
type OperatorQuestion struct {
	Count     int             `json:"count"`
	Incidents []DatedIncident `json:"incidents"`
	LeftOut   LeftOut         `json:"left_out"`
}

// LeftOut are the other incidents a person's command ended.
type LeftOut struct {
	Repository []DatedIncident `json:"repository"` // the cause is in the repository
	NotKnown   []DatedIncident `json:"not_known"`  // the cause is not known: a person can judge them
	OtherStep  []DatedIncident `json:"other_step"` // the command is a person's alone
}

// DatedIncident is an incident and its day.
type DatedIncident struct {
	Date string `json:"date"`
	Incident
}

// Operator reads the answer from days. A thing that ended more than once
// counts at its best: one end an agent could have made is enough.
func Operator(days []Day) OperatorQuestion {
	const kinds = 4 // counted, not known, repository, other step
	var lists [kinds][]DatedIncident
	best := map[key]int{}
	each := func(f func(k key, rank int, i DatedIncident)) {
		for _, d := range days {
			for _, i := range d.Incidents {
				if i.End == EndCommand {
					f(key{i.Subject, i.Cause}, operatorRank(i), DatedIncident{d.Date, i})
				}
			}
		}
	}
	each(func(k key, rank int, _ DatedIncident) {
		if was, ok := best[k]; !ok || rank < was {
			best[k] = rank
		}
	})
	for i := range lists {
		lists[i] = []DatedIncident{}
	}
	each(func(k key, rank int, i DatedIncident) {
		if was, ok := best[k]; ok && was == rank {
			lists[rank] = append(lists[rank], i)
			delete(best, k)
		}
	})
	return OperatorQuestion{Count: len(lists[0]), Incidents: lists[0], LeftOut: LeftOut{NotKnown: lists[1], Repository: lists[2], OtherStep: lists[3]}}
}

// operatorRank is i's list in Operator.
func operatorRank(i Incident) int {
	agent := slices.ContainsFunc(Steps, func(s Step) bool { return s.Command == i.Command && s.Agent })
	switch {
	case !agent:
		return 3
	case i.Origin == OriginRepository:
		return 2
	case i.Origin == OriginMagnum:
		return 0
	}
	return 1
}

// Line is the answer in one line. The incidents whose cause is not known are
// named, so that a person can judge them.
func (q OperatorQuestion) Line() string {
	out := "for the operator question: " + count(q.Count, "different incident", "different incidents") + " a person ended with a step an agent could take"
	if q.Count > 0 {
		out += ": " + named(q.Incidents)
	}
	var left []string
	if n := len(q.LeftOut.Repository); n > 0 {
		left = append(left, fmt.Sprintf("%d with the cause in the repository", n))
	}
	if n := len(q.LeftOut.NotKnown); n > 0 {
		left = append(left, fmt.Sprintf("%d with the cause not known: %s", n, named(q.LeftOut.NotKnown)))
	}
	if n := len(q.LeftOut.OtherStep); n > 0 {
		left = append(left, fmt.Sprintf("%d ended with a step that is a person's alone", n))
	}
	if len(left) > 0 {
		out += "; left out: " + strings.Join(left, ", ")
	}
	return out
}

func named(is []DatedIncident) string {
	out := make([]string, len(is))
	for n, i := range is {
		out[n] = i.Subject + " (" + i.Ended + ")"
	}
	return strings.Join(out, ", ")
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
