package tui

import (
	"strings"
	"testing"
	"time"
)

// A request the daemons send each other (the factory's fix_attention to
// magnum, its re-review of a fix) takes no row mark: refused, it never
// hides what the row's own actions left there (a held plan's question
// stays marked), and ! lists it, dim. Before, a benign refusal of one read
// red on the row and hid the held plan.
func TestARequestTheDaemonsSendEachOtherTakesNoRowMark(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.planHeldOn("PR-12320")
	now := h.clock.at
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 3, Noun: "fix attention", State: RequestFailed, At: now, Ended: now,
		Words: "example/talkable#4530 is reviewing: the factory raises the attention once it ends", Quiet: true}}, nil)
	h.press("G")
	line := h.rowLineOf("PR-12320")
	mustContain(t, line, readyE)
	mustNotContain(t, line, "refused", "fix attention")
	h.press("!")
	l := lineWith(t, h.m.View().Content, "fix attention refused at magnum (request 3)")
	if !strings.Contains(l, h.m.st.Dim.Render("PR-12320 fix attention refused at magnum (request 3): example/talkable#4530 is reviewing: "+
		"the factory raises the attention once it ends")) {
		t.Errorf("! lists the daemons' own request undimmed: %q", l)
	}
}

// A request a daemon let expire reads expired on its row, dim, never
// refused and never red (nothing ran it, and nobody refused it); ! says it
// expired.
func TestAnExpiredRequestReadsExpiredNeverRefused(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	ended := now.Add(-time.Minute)
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 4, Noun: "review", State: RequestFailed, At: now.Add(-2 * time.Hour),
		Ended: ended, Words: "expired: queued while no daemon ran", Expired: true}}, nil)
	h.asksOn("PR-12324", []FactoryAsk{{Daemon: AskFactory, ID: 5, Noun: "fix", State: RequestFailed, At: now.Add(-time.Hour),
		Ended: ended, Words: "expired after 31m", Expired: true}}, nil)
	h.press("G")
	for key, noun := range map[string]string{"PR-12320": "review", "PR-12324": "fix"} {
		styled := lineWith(t, h.m.View().Content, " "+key+" ")
		mustNotContain(t, styled, "refused")
		if !strings.Contains(styled, h.m.st.Dim.Render(noun+" expired "+ended.Format("15:04")+", nothing ran")) {
			t.Errorf("%s's row has no dim expiry: %q", key, styled)
		}
	}
	h.press("!")
	mustContain(t, h.view(), "PR-12320 review expired at magnum (request 4): expired: queued while no daemon ran",
		"PR-12324 fix expired at the factory (request 5): expired after 31m")
}

// A request the CLI withdrew itself, no daemon answering its wake-up, reads
// failed on its row, never refused: nobody refused it.
func TestAWithdrawnAskReadsFailed(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskFactory, ID: 6, Noun: "fix off", State: RequestFailed, At: now, Ended: now,
		Words: "no factory daemon answered, so nothing runs it", Withdrawn: true}}, nil)
	h.press("G")
	line := h.rowLineOf("PR-12320")
	mustContain(t, line, "fix off failed "+now.Format("15:04")+" (! says why)")
	mustNotContain(t, line, "refused")
}

// A deploy that ended done marks its row for 10 minutes, green: deployed
// where a deployment holds it, "pushed, unconfirmed" in yellow where none
// does (its confirm step gave up).
func TestADeployThatEndedMarksItsRow(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	at := now.Add(-2 * time.Minute)
	h.asksOn("PR-12320", nil, []StagingDeploy{{Effect: "e1", Env: "void", State: "done", Step: "confirm", Phase: "ok", At: at}})
	h.asksOn("PR-12324", nil, []StagingDeploy{{Effect: "e2", Env: "bart", State: "done", Step: "confirm", Phase: "ok", At: at,
		Unconfirmed: true, Why: "pushed, not confirmed: no deployment of bart holds the merge 50 minutes after ci.yml"}})
	h.press("G")
	if styled := lineWith(t, h.m.View().Content, " PR-12320 "); !strings.Contains(styled, h.m.st.OK.Render("deployed to void "+at.Format("15:04"))) {
		t.Errorf("PR-12320's row has no green deployed mark: %q", styled)
	}
	unsure := "deploy to bart pushed " + at.Format("15:04") + ", unconfirmed"
	if styled := lineWith(t, h.m.View().Content, " PR-12324 "); !strings.Contains(styled, h.m.st.Warn.Render(unsure)) {
		t.Errorf("PR-12324's row has no yellow %q: %q", unsure, styled)
	}
}
