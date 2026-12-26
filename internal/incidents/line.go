package incidents

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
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
	if n := d.Count(RepairedByAgent); n > 0 {
		parts = append(parts, fmt.Sprintf("%d ended by the operator agent", n))
	}
	seen := map[key]bool{}
	for _, i := range d.Incidents {
		if k := (key{i.Subject, i.Cause}); i.Class == NeedsPerson && !seen[k] {
			seen[k] = true
			names = append(names, i.Subject+" ("+i.Words+d.ends(k)+")")
		}
	}
	if n := d.Count(NeedsPerson); n > 0 {
		more := ""
		if len(names) > lineNames {
			names, more = names[:lineNames], fmt.Sprintf(" and %d more", len(names)-lineNames)
		}
		parts = append(parts, fmt.Sprintf("%d stayed broken and needed you: %s%s", n, strings.Join(names, ", "), more))
	}
	if len(parts) == 0 {
		parts = []string{"none"}
	}
	return label + ": " + strings.Join(append([]string{strings.Join(parts, ", ")}, d.Mentions...), "; ")
}

// ends is how the day's incidents of k ended, for the line, and how many
// they are when more than one.
func (d Day) ends(k key) string {
	n, ended := 0, []string{}
	for _, i := range d.Incidents {
		if i.Class != NeedsPerson || (key{i.Subject, i.Cause}) != k {
			continue
		}
		n++
		if w := i.endWords(); w != "" && !slices.Contains(ended, w) {
			ended = append(ended, w)
		}
	}
	out := ""
	if n > 1 {
		out = fmt.Sprintf(", %d times", n)
	}
	if len(ended) > 0 {
		out += "; ended " + strings.Join(ended, " and ")
	}
	return out
}

// endWords is how i ended, after "ended "; "" while it is open.
func (i Incident) endWords() string {
	switch i.End {
	case EndCommand:
		return "by your command: " + i.Ended
	case EndPush:
		return "by a new push"
	case EndCode:
		return "by code"
	case EndOperator:
		return "by the operator agent"
	case EndBuild:
		return "by a new build or config"
	case EndGitHub:
		return "by a review request on GitHub"
	case EndClosed:
		return "with the PR closed"
	case EndNotKnown:
		if i.Ended == "" {
			return "in a way not known"
		}
		return "in a way not known, after a step of yours: " + i.Ended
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
	ByOperator  int  `json:"by_operator"` // ended by the operator agent, in none of the others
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

// Sum is the total of p, the incidents that began before it with it.
func Sum(p Period) Total {
	var t Total
	things := map[key]bool{}
	for _, d := range append(slices.Clone(p.Days), Day{Incidents: p.Before}) {
		t.Repaired += d.Count(Repaired)
		t.ByOperator += d.Count(RepairedByAgent)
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
			{t.Ends.NotKnown, "ended, how is not known"},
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
	out += fmt.Sprintf("; %d repaired by code", t.Repaired)
	if t.ByOperator > 0 {
		out += fmt.Sprintf("; %d ended by the operator agent", t.ByOperator)
	}
	return out
}

// OperatorQuestion answers whether an operator agent would have helped:
// every incident of a period that needed a person is in exactly one list.
type OperatorQuestion struct {
	// Clear: a person's command that such an agent may take alone acted on the
	// thing that was broken, and it ended after it.
	Clear Answer `json:"clear"`
	// Judge: a person has to look; Why says what the events do not tell. An
	// agent that went away with no command is here: you may have closed it.
	Judge   Answer  `json:"judge_by_hand"`
	LeftOut LeftOut `json:"left_out"`
	// NoCommand: no magnum command of yours ended it. A push or a request on
	// GitHub, which can be a person's step, is here; so is what is still open
	// with no command.
	NoCommand []Judged `json:"no_command"`
	// Shared are the causes that several slots or PRs had, apart from the
	// lists above: the raises of LeftOut.Repository that belong to one are
	// there and not in that list. One of NoCommand stays there too.
	Shared []SharedCause `json:"one_cause"`
}

// Answer is a list of incidents. Those of one cause raised within
// momentWindow are one moment: a shared outage breaks several PRs at once.
type Answer struct {
	Count     int      `json:"count"`
	Moments   int      `json:"moments"`
	Incidents []Judged `json:"incidents"`
}

// LeftOut are the incidents that say nothing for or against such an agent.
type LeftOut struct {
	Repository []Judged `json:"repository"`  // the cause is in the repository
	PersonOnly []Judged `json:"person_only"` // the command is a person's alone
}

// Judged is an incident and, for a person to judge, what is not known.
type Judged struct {
	Incident
	Why string `json:"why,omitempty"`
}

const momentWindow = 10 * time.Minute

// Operator reads the answer from p.
func Operator(p Period) OperatorQuestion {
	sure, judge, repo, alone, none := []Judged{}, []Judged{}, []Judged{}, []Judged{}, []Judged{}
	for _, i := range p.NeedsPerson {
		switch why := i.doubts(); {
		case i.Cause == sharedCause: // apart, in Shared
		case i.Command == "" && i.End != EndNotKnown:
			none = append(none, Judged{i, ""})
		case i.Origin == OriginRepository:
			repo = append(repo, Judged{i, ""})
		case i.End == EndCommand && !agentMay(i.Command):
			alone = append(alone, Judged{i, ""})
		case why != "":
			judge = append(judge, Judged{i, why})
		default:
			sure = append(sure, Judged{i, ""})
		}
	}
	shared, repo := shareCauses(p, repo, none)
	return OperatorQuestion{Clear: answer(sure), Judge: answer(judge), LeftOut: LeftOut{Repository: repo, PersonOnly: alone}, NoCommand: none, Shared: shared}
}

// moved is how many raises the shared causes took from the ones left out.
func (q OperatorQuestion) moved() int {
	n := 0
	for _, c := range q.Shared {
		for _, r := range c.Raises {
			if r.Command != "" || r.End == EndNotKnown { // else it is in NoCommand (Operator)
				n++
			}
		}
	}
	return n
}

// doubts are what a person has to find out about i, "" when it is clear.
func (i Incident) doubts() string {
	var out []string
	if i.Doubt != "" {
		out = append(out, i.Doubt)
	}
	switch i.Origin {
	case OriginPermission:
		out = append(out, "whether a macOS permission you gave ended it")
	case OriginNotKnown:
		out = append(out, "whose cause it was")
	}
	return strings.Join(out, ", and ")
}

func agentMay(command string) bool {
	return slices.ContainsFunc(Steps, func(s Step) bool { return s.Command == command && s.Agent })
}

func answer(is []Judged) Answer {
	slices.SortStableFunc(is, func(a, b Judged) int { return a.Raised.Compare(b.Raised) })
	a := Answer{Count: len(is), Incidents: is}
	began := map[string]time.Time{}
	for _, i := range is {
		if at, ok := began[i.Cause]; !ok || i.Raised.Sub(at) > momentWindow {
			began[i.Cause] = i.Raised
			a.Moments++
		}
	}
	return a
}

// Lines are the answer: each list of what a person ended, or may have ended,
// by name, then the size of every list.
func (q OperatorQuestion) Lines() []string {
	var out []string
	for _, l := range []struct {
		head string
		is   []Judged
	}{
		{"ended by a step an agent could take", q.Clear.Incidents},
		{"to judge by hand", q.Judge.Incidents},
		{"left out, the cause is in the repository", q.LeftOut.Repository},
		{"left out, a step only a person may take", q.LeftOut.PersonOnly},
	} {
		if len(l.is) > 0 {
			out = append(out, l.head+": "+named(l.is))
		}
	}
	if len(q.Shared) > 0 {
		out = append(out, q.sharedWords())
	}
	last := "for the operator question: " + q.Clear.words() + " that a person ended with a step an agent could take; " +
		q.Judge.words() + " to judge by hand"
	if q.Judge.Count > 0 {
		last += " (look at each before you count)"
	}
	left := len(q.LeftOut.Repository) + len(q.LeftOut.PersonOnly)
	apart, moved := "", q.moved()
	if moved > 0 {
		apart = fmt.Sprintf(" (%d more moved to the line of one cause)", moved)
	}
	last += fmt.Sprintf("; %d left out%s; %d that no magnum command of yours ended; %d in all, each counted once",
		left, apart, len(q.NoCommand), q.Clear.Count+q.Judge.Count+left+moved+len(q.NoCommand))
	if len(q.Shared) > 0 {
		last += "; the line of one cause stands apart from these"
	}
	return append(out, last)
}

func (a Answer) words() string {
	return count(a.Count, "incident", "incidents") + " in " + count(a.Moments, "moment", "moments")
}

func named(is []Judged) string {
	out := make([]string, len(is))
	for n, i := range is {
		what := cmp.Or(i.Ended, "no magnum command")
		if i.Why != "" {
			what += "; not known: " + i.Why
		}
		out[n] = i.Subject + " " + i.Raised.Local().Format("2006-01-02 15:04") + " (" + what + ")"
	}
	return strings.Join(out, ", ")
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
