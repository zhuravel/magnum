package app

import (
	"testing"

	"github.com/zhuravel/magnum/internal/linear"
)

// Every round runner reads Linear issues with one Linear client when
// [linear] is on, with [jira] off too, and reads none when it is off; the
// Jira client is made only for [jira], as before.
func TestEveryRoundRunnerReadsLinearIssuesWhenLinearIsOn(t *testing.T) {
	a, _ := testApp(t, Options{})
	for name, r := range a.Pipeline {
		if r.Linear != nil || r.Tickets != nil {
			t.Errorf("runner %s with [jira] and [linear] off: Linear %v, Tickets %v", name, r.Linear, r.Tickets)
		}
	}
	a, _ = testAppWith(t, testConfig+"\n[linear]\ntoken_file = \"/run/linear.key\"\n", Options{})
	if len(a.Pipeline) == 0 {
		t.Fatal("no round runner")
	}
	var seen *linear.Client
	for name, r := range a.Pipeline {
		c, ok := r.Linear.(*linear.Client)
		if !ok || c.TokenFile != "/run/linear.key" || r.Tickets != nil || seen != nil && c != seen {
			t.Errorf("runner %s with [linear] on: Linear %+v, Tickets %v; want one Linear client, no Jira's", name, r.Linear, r.Tickets)
		}
		seen = c
	}
}
