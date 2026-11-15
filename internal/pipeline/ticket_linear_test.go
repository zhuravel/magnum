package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/linear"
)

const linearTitle = "Let referrers pick a payout method"

// withLinear adds a Linear tracker for ENG- keys to the env's [board] and,
// when on, turns [linear] on with a Linear client whose curl answers with
// answer (status and body; the issue when nil). It returns curl's fake and
// the keys the queries asked for, as they ran.
func (e *env) withLinear(on bool, answer func() (string, string)) (*execx.Fake, *[]string) {
	e.t.Helper()
	e.cfg.Board.Trackers = append(e.cfg.Board.Trackers, "https://linear.app/example/issue/ENG-{num}")
	if answer == nil {
		answer = func() (string, string) {
			return "200", `{"data":{"issue":{"identifier":"ENG-123","url":"https://linear.app/example/issue/ENG-123/payout-methods",` +
				`"title":"` + linearTitle + `","description":"Referrers choose PayPal or a gift card.","state":{"name":"In Progress"},` +
				`"priorityLabel":"No priority","labels":{"nodes":[{"name":"Feature"}]},"creator":{"displayName":"Rev Ann"}}}}`
		}
	}
	var asked []string
	curl := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"curl"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		for line := range strings.SplitSeq(string(c.Stdin), "\n") {
			if v, ok := strings.CutPrefix(line, "data-raw = "); ok {
				var q struct {
					Variables map[string]string `json:"variables"`
				}
				_ = json.Unmarshal([]byte(strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(strings.Trim(v, `"`))), &q)
				asked = append(asked, q.Variables["id"])
			}
		}
		status, body := answer()
		return execx.Result{Stdout: []byte(body + "\n" + status)}, nil
	}}}}
	if !on {
		return curl, &asked
	}
	key := filepath.Join(e.t.TempDir(), "linear.key")
	if err := os.WriteFile(key, []byte("lin_api_pipeline_test\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.cfg.Linear.TokenFile = key
	e.r.Linear = &linear.Client{Runner: curl, TokenFile: key}
	return curl, &asked
}

// A round of a PR whose title names a key of a Linear tracker hands the
// judge the issue as ticket.md, read from Linear, with [jira] on beside it
// or off: the same shape as a Jira ticket's, the prompt's ticket line, a
// round.ticket event of the key and the sizes. The Jira client gets no
// call. The first key of either tracker counts, the title before the head
// branch, so a Jira key first is read from Jira. A Linear refusal or silence
// is one warning in Linear's words, and the round goes on.
func TestARoundHandsTheJudgeTheLinearIssue(t *testing.T) {
	for _, jiraOn := range []bool{true, false} {
		e := newEnv(t)
		var jiraCurl *execx.Fake
		if jiraOn {
			jiraCurl = e.withJira(nil)
		}
		_, asked := e.withLinear(true, nil)
		e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(851, "COMMENTED", "COMMENT").behavior(t)}
		in := e.input(KindInitial)
		in.PR.Title = new("[ENG-123] Payout methods")
		in.PR.HeadRef = new("PS-125-payout-methods")
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil || res.Outcome != OutcomePosted {
			t.Fatalf("jira on %v: RunRound = %+v, %v", jiraOn, res, err)
		}
		if !slices.Equal(*asked, []string{"ENG-123"}) {
			t.Errorf("jira on %v: Linear was asked for %q, want ENG-123 once", jiraOn, *asked)
		}
		if jiraCurl != nil && len(jiraCurl.Calls) != 0 {
			t.Errorf("Jira was asked for %q", askedKeys(jiraCurl))
		}
		path := filepath.Join(res.ReportDir, TicketFile)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("jira on %v: %s: %v", jiraOn, TicketFile, err)
		}
		mustContain(t, TicketFile, string(b), "# ENG-123 https://linear.app/example/issue/ENG-123/payout-methods\n",
			"\n## Summary\n\n"+linearTitle+"\n", "\n## Status\n\nIn Progress\n", "\n## Labels\n\nFeature\n",
			"\n## Description\n\nReferrers choose PayPal or a gift card.\n")
		if s := string(b); strings.Contains(s, "Priority") || strings.Contains(s, "Rev Ann") || strings.Contains(s, "Issue type") {
			t.Errorf("%s:\n%s", TicketFile, s)
		}
		for _, p := range e.ag.submitsFor(agents.RoleJudge) {
			mustContain(t, "judge prompt", p.Text, "\nticket: "+path+"\n")
		}
		evs := e.eventsOf("round.ticket")
		if len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, "ENG-123 (In Progress)") ||
			strings.Contains(evs[0].Message, linearTitle) {
			t.Errorf("jira on %v: round.ticket events %+v", jiraOn, evs)
		}
	}

	// A Jira key first in the title is Jira's; the Linear key of the branch waits its turn.
	e := newEnv(t)
	jiraCurl := e.withJira(nil)
	_, asked := e.withLinear(true, nil)
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(852, "COMMENTED", "COMMENT").behavior(t)}
	in := e.input(KindInitial)
	in.PR.Title = new("[PS-123] Payout methods")
	in.PR.HeadRef = new("eng-123-payout")
	if res, err := e.r.RunRound(e.ctx, in); err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	if keys := askedKeys(jiraCurl); !slices.Equal(keys, []string{"PS-123"}) || len(*asked) != 0 {
		t.Errorf("Jira was asked %q, Linear %q; want PS-123 from Jira alone", keys, *asked)
	}

	// Linear does not answer: one warning in Linear's words, with its class, and no ticket.md.
	e = newEnv(t)
	e.withLinear(true, func() (string, string) {
		return "400", `{"errors":[{"message":"Rate limit exceeded: Payouts","extensions":{"code":"RATELIMITED"}}]}`
	})
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(853, "COMMENTED", "COMMENT").behavior(t)}
	in = e.input(KindInitial)
	in.PR.Title = new("[ENG-123] Payout methods")
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	e.noTicket(res.ReportDir)
	evs := e.eventsOf("round.ticket")
	if len(evs) != 1 || evs[0].Level != "warn" {
		t.Fatalf("round.ticket events %+v, want one warning", evs)
	}
	mustContain(t, "round.ticket", evs[0].Message, "the Linear issue ENG-123", "the judge goes without it", "RATELIMITED")
	var data map[string]any
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || data["class"] != jira.ClassStatus || data["code"] != float64(429) ||
		strings.Contains(evs[0].Message+string(evs[0].Data), "Payouts") {
		t.Errorf("round.ticket %s %s (%v)", evs[0].Message, evs[0].Data, err)
	}
}

// With [linear] off a key of a Linear tracker is no ticket, whatever reader
// is wired: the round reads nothing, and with [jira] on its info line is
// Jira's as before; with both off there is no ticket line at all.
func TestALinearKeyIsNoTicketWhenLinearIsOff(t *testing.T) {
	for _, jiraOn := range []bool{true, false} {
		e := newEnv(t)
		var jiraCurl *execx.Fake
		if jiraOn {
			jiraCurl = e.withJira(nil)
		}
		curl, asked := e.withLinear(false, nil)
		e.r.Linear = &linear.Client{Runner: curl, TokenFile: "/nonexistent/linear.key"} // wired, but [linear] is off
		e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(854, "COMMENTED", "COMMENT").behavior(t)}
		in := e.input(KindInitial)
		in.PR.Title = new("[ENG-123] Payout methods")
		in.PR.HeadRef = new("eng-123-payout")
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil || res.Outcome != OutcomePosted {
			t.Fatalf("jira on %v: RunRound = %+v, %v", jiraOn, res, err)
		}
		e.noTicket(res.ReportDir)
		if len(curl.Calls) != 0 || len(*asked) != 0 || jiraCurl != nil && len(jiraCurl.Calls) != 0 {
			t.Errorf("jira on %v: a tracker was asked (Linear %q)", jiraOn, *asked)
		}
		evs := e.eventsOf("round.ticket")
		switch {
		case jiraOn && (len(evs) != 1 || !strings.Contains(evs[0].Message, "no Jira issue key of a tracker on "+ticketSite)):
			t.Errorf("round.ticket events %+v, want Jira's info line", evs)
		case !jiraOn && len(evs) != 0:
			t.Errorf("round.ticket events %+v with [jira] and [linear] off, want none", evs)
		}
	}
}
