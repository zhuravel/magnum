package tui

import (
	"strings"
	"testing"
)

// A key of a Linear tracker that the daemon read from Linear has its row
// under the tracker's name, LINEAR, for the issue it read, for the wait it
// says and while it reads; any other key's row reads JIRA, as before.
func TestTheNewTaskRowReadsLinearForALinearKey(t *testing.T) {
	read := NewTaskForm{Text: "EX-12 only the referrals tab", Tracker: "Linear", Guidance: "only the referrals tab",
		Jira: &JiraPreview{Key: "EX-12", Status: "Todo", Priority: "High", Summary: "Add a CSV export of referrals",
			Excerpt: "Merchants download their referrals as CSV."},
		Kind: "bug", KindWhy: "from the label Bug", Branch: "zhuravel-EX-12-add-csv-export-referrals"}
	waits := NewTaskForm{Text: "EX-12 only the referrals tab", Tracker: "Linear", Err: "Linear does not answer: the task waits for it, then starts"}
	reading := NewTaskForm{Text: "EX-12 only the referrals tab", Tracker: "Linear", Reading: true}
	jiraKey := NewTaskForm{Text: "PR-12345 the advocates", Jira: &JiraPreview{Key: "PR-12345", Type: "Story", Summary: "Credit expiry"}}
	for _, c := range []struct {
		name     string
		f        NewTaskForm
		want     string
		notWants []string
	}{
		{"read", read, "LINEAR EX-12 · Todo · High", []string{"JIRA"}},
		{"waits", waits, "LINEAR Linear does not answer: the task waits for it, then starts", []string{"JIRA"}},
		{"reading", reading, "the daemon reads Linear", []string{"JIRA", "reads Jira"}},
		{"a Jira key", jiraKey, "JIRA PR-12345 · Story", []string{"LINEAR"}},
	} {
		frame := cardSquash(plainCard(drawNewTask(c.f), 100))
		if !strings.Contains(frame, c.want) {
			t.Errorf("%s: the form lacks %q:\n%s", c.name, c.want, frame)
		}
		for _, no := range c.notWants {
			if strings.Contains(frame, no) {
				t.Errorf("%s: the form has %q:\n%s", c.name, no, frame)
			}
		}
	}
}
