package incidents

import (
	"fmt"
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
			names = append(names, i.Subject+" ("+i.Words+")")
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

// Total adds up the days of a period: an incident counts once a day, so one
// that lasts counts each day it is seen again, and Things counts each
// subject and cause that needed a person once.
type Total struct {
	NeedsPerson int `json:"needs_person"`
	Things      int `json:"things"`
	Repaired    int `json:"repaired"`
	FailedTries int `json:"failed_tries"`
}

// Sum is the total of days.
func Sum(days []Day) Total {
	var t Total
	things := map[key]bool{}
	for _, d := range days {
		t.NeedsPerson += d.Count(NeedsPerson)
		t.Repaired += d.Count(Repaired)
		t.FailedTries += d.Count(FailedTry)
		for _, i := range d.Incidents {
			if i.Class == NeedsPerson {
				things[key{i.Subject, i.Cause}] = true
			}
		}
	}
	t.Things = len(things)
	return t
}
