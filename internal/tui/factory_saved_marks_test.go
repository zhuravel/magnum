package tui

import (
	"strings"
	"testing"
	"time"
)

// What the daemons hold of a row, as their registries keep it, marks the
// row as the screen's own actions do: a request queued at either daemon, a
// late refusal, a plan answered with no y after it, a staging deploy that
// runs; so a screen opened after a restart (a fresh model, its own marks
// and log empty) shows them, ! says why, and the chips count what is
// queued. Before, every mark lived in the screen's memory and went with it.

// asksOn gives the row keyed key the requests asks and its PR the staging
// deploys ds, and redraws.
func (h *factoryHarness) asksOn(key string, asks []FactoryAsk, ds []StagingDeploy) {
	h.t.Helper()
	h.src.change(func(d *FactoryData) {
		for i, r := range d.Rows {
			if r.Key != key {
				continue
			}
			d.Rows[i].Asks = asks
			if ds != nil {
				pr := *r.PR
				pr.StagingDeploys = ds
				d.Rows[i].PR = &pr
			}
		}
	})
	h.press("ctrl+r")
}

// A deploy magnum's daemon refused after the screen stopped waiting (it
// was asked over 10 minutes before it was handled) shows on its row in a
// screen opened since, red, with ! saying why; a fix queued at the factory
// on another row says so with its request; the chips count what is
// queued. Ten minutes after the refusal its mark goes; a queued one stays.
func TestADeployRefusedAfterTheWaitShowsOnItsRowAfterARestart(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	why := "the deploy was asked 12m ago, longer than 10m0s: plan it again"
	h.src.change(func(d *FactoryData) { d.Queued = 2 })
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 812, Noun: "deploy", State: RequestFailed, At: now.Add(-13 * time.Minute),
		Ended: now.Add(-time.Minute), Words: why}}, nil)
	h.asksOn("PR-12324", []FactoryAsk{{Daemon: AskFactory, ID: 31, Noun: "fix", State: RequestPending, At: now.Add(-2 * time.Minute)}}, nil)
	h.press("G")
	refused := "deploy refused " + now.Add(-time.Minute).Format("15:04") + " (! says why)"
	styled := lineWith(t, h.m.View().Content, " PR-12320 ")
	if !strings.Contains(styled, h.m.st.Err.Render(refused)) {
		t.Errorf("PR-12320's row has no red %q:\n%q", refused, styled)
	}
	mustContain(t, h.rowLineOf("PR-12324"), "fix queued at the factory "+now.Add(-2*time.Minute).Format("15:04")+" (request 31)")
	mustContain(t, strings.Split(h.view(), "\n")[1], "2 queued at the daemons")
	h.press("!")
	mustContain(t, h.view(), "At the daemons", "PR-12320 deploy refused at magnum (request 812): "+why,
		"PR-12324 fix queued at the factory (request 31)")
	h.press("!")

	h.clock.add(9 * time.Minute)
	h.feed(factoryTickMsg{})
	mustNotContain(t, h.rowLineOf("PR-12320"), "refused")
	mustContain(t, h.rowLineOf("PR-12324"), "fix queued at the factory")
}

// A plan's dry run answered with no y after it (the screen that held it
// closed) says so on its row, dim, and that nothing deployed; one still
// unanswered says that nothing follows it and which key plans again; a
// request a daemon answered says so, green.
func TestAPlanAnsweredWithNoYMarksItsRow(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	at := now.Add(-3 * time.Minute)
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 7, Noun: "deploy", Plan: "E", State: RequestDone, At: at, Ended: at}}, nil)
	h.asksOn("PR-12324", []FactoryAsk{{Daemon: AskFactory, ID: 9, Noun: "parent merge", Plan: "P", State: RequestPending, At: at}}, nil)
	h.asksOn("PR-12321", []FactoryAsk{{Daemon: AskMagnum, ID: 8, Noun: "review", State: RequestDone, At: at, Ended: at}}, nil)
	h.press("G")
	answered := "deploy plan answered " + at.Format("15:04") + ", no y: nothing deployed"
	if styled := lineWith(t, h.m.View().Content, " PR-12320 "); !strings.Contains(styled, h.m.st.Dim.Render(answered)) {
		t.Errorf("PR-12320's row has no dim %q:\n%q", answered, styled)
	}
	mustContain(t, h.rowLineOf("PR-12324"), "parent merge plan unanswered (factory request 9), nothing merged · P plans again")
	if styled := lineWith(t, h.m.View().Content, " PR-12321 "); !strings.Contains(styled, h.m.st.OK.Render("review answered by magnum "+at.Format("15:04"))) {
		t.Errorf("PR-12321's row has no green answer:\n%q", styled)
	}
}

// A staging deploy magnum's daemon runs marks its PR's row on home,
// wherever the cursor is: its envs, the newest one's step and how long it
// has been at it; short at 100 columns. One that stopped for you says E
// resumes it; one that failed is red for 10 minutes, ! saying why.
func TestALiveDeployMarksItsHomeRow(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	h.asksOn("PR-12320", nil, []StagingDeploy{
		{Effect: "e1", Env: "void", State: "running", Step: "watch", Phase: "begin", At: now.Add(-3 * time.Minute), Live: true},
		{Effect: "e2", Env: "bart", State: "queued", At: now.Add(-4 * time.Minute), Live: true},
	})
	h.press("g", "j", "j")
	mustContain(t, h.rowLineOf("PR-12320"), "deploying void, bart: CI 3m · you:")
	h.open("PR-12320")
	mustContain(t, lineOf(t, h.view(), "WAITING FOR"), "WAITING FOR  deploying void, bart: CI 3m")

	n := testStaged(t, 100, 40)
	n.asksOn("PR-12320", nil, []StagingDeploy{{Effect: "e1", Env: "void", State: "running", Step: "push", At: now, Live: true}})
	mustContain(t, n.rowLineOf("PR-12320"), "deploying · you:")

	f := testStaged(t, 200, 40)
	f.asksOn("PR-12320", nil, []StagingDeploy{
		{Effect: "e1", Env: "bart", State: "failed", Step: "watch", Phase: "fail", Why: "ci.yml failed on the merge (failure)", At: now.Add(-2 * time.Minute)},
		{Effect: "e3", Env: "bastion", State: "needs you", Step: "merge", Phase: "fail", Why: "conflict: the resolver gave up", At: now.Add(-time.Hour)},
	})
	f.press("G")
	failed := "deploy to bart failed " + now.Add(-2*time.Minute).Format("15:04") + " (! says why)"
	if styled := lineWith(t, f.m.View().Content, " PR-12320 "); !strings.Contains(styled, f.m.st.Err.Render(failed)) {
		t.Errorf("PR-12320's row has no red %q:\n%q", failed, styled)
	}
	f.press("!")
	mustContain(t, f.view(), "PR-12320 deploy to bart: failed", "ci.yml failed on the merge (failure)", "PR-12320 deploy to bastion: needs you")
	f.press("!")
	f.clock.add(10 * time.Minute)
	f.feed(factoryTickMsg{})
	mustContain(t, f.rowLineOf("PR-12320"), "deploy to bastion needs you · E resumes it")
}

// A row has one mark, the most pressing of all it has, in this order:
// failed, a deploy that needs you, a plan held for your y, the action in
// flight, queued, deploying, done, dropped; on a row, the daemons' refusal
// wins over the screen's held plan, and the screen's note of a request
// gives way to the daemons' newer word of the same request: a deploy left
// queued at magnum that magnum answered since shows that answer, never
// "queued".
func TestTheRowMarkPicksTheMostPressing(t *testing.T) {
	order := []markKind{markFailed, markNeedsYou, markNeedsY, markInFlight, markQueued, markDeploying, markDone, markDropped}
	for i, more := range order {
		for _, less := range order[i+1:] {
			for _, ms := range [][]rowMark{{{kind: less, long: "less"}, {kind: more, long: "more"}}, {{kind: more, long: "more"}, {kind: less, long: "less"}}} {
				if got, _ := pickMark(ms); got.long != "more" {
					t.Errorf("pickMark of %v and %v = %v, want %v", ms[0].kind, ms[1].kind, got.kind, more)
				}
			}
		}
	}

	h := testStaged(t, 200, 40)
	h.planHeldOn("PR-12320")
	now := h.clock.at
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 5, Noun: "fix", State: RequestFailed, At: now, Ended: now, Words: "a fix loop runs"}},
		[]StagingDeploy{{Effect: "e1", Env: "void", State: "running", Step: "push", At: now, Live: true}})
	line := h.rowLineOf("PR-12320")
	mustContain(t, line, "fix refused "+now.Format("15:04"))
	mustNotContain(t, line, "plan ready", "deploying")

	q := testStaged(t, 200, 40)
	q.act.stagingPending = true
	q.press("g")
	q.selectRow("PR-12320")
	q.press("E", "1", "enter", "y", "j")
	mustContain(t, q.rowLineOf("PR-12320"), "deploy queued at magnum (request 7)")
	at := q.clock.at
	q.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 7, Noun: "deploy", State: RequestDone, At: at, Ended: at}}, nil)
	line = q.rowLineOf("PR-12320")
	mustContain(t, line, "deploy answered by magnum "+at.Format("15:04"))
	mustNotContain(t, line, "queued")
}

// The requests and staging deploys the daemons hold carry words the daemons
// wrote from a PR's files, a branch and a command's output: the row's mark
// and ! say them cleaned, so a link, a screen erase or a bell in one does
// nothing to the terminal.
func TestWhatTheDaemonsHoldCannotActOnTheTerminal(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 812, Noun: "deploy " + termPayload, State: RequestFailed,
		At: now.Add(-13 * time.Minute), Ended: now.Add(-time.Minute), Words: "refused " + termPayload}}, nil)
	h.asksOn("PR-12324", []FactoryAsk{{Daemon: AskFactory, ID: 31, Noun: "fix", State: RequestPending, At: now.Add(-2 * time.Minute)}},
		[]StagingDeploy{{Env: "void" + termPayload, Step: "merge", Phase: "wait " + termPayload, State: "running", Live: true,
			Text: "merging " + termPayload, Why: "conflict " + termPayload, Resolver: "try 1 " + termPayload, By: "cli" + termPayload,
			At: now.Add(-time.Minute)}})
	mustDrawSafely(t, "home", h.view())
	h.press("!")
	mustDrawSafely(t, "the log", h.view())
	mustContain(t, h.view(), "At the daemons", "deploy", "refused", "deploy to void")
}

// The task card says the row's mark first under WAITING FOR, and the mark
// carries words the daemons wrote (their answer to a request): the card
// draws it through markText, which cleans it, as home's row does, so a link,
// a screen erase or a bell in one does nothing to the terminal.
func TestTheTaskCardsMarkOfWhatTheDaemonsHoldCannotActOnTheTerminal(t *testing.T) {
	h := testStaged(t, 200, 40)
	now := h.clock.at
	ended := now.Add(-time.Minute)
	h.asksOn("PR-12320", []FactoryAsk{{Daemon: AskMagnum, ID: 812, Noun: "deploy " + termPayload, State: RequestFailed,
		At: now.Add(-13 * time.Minute), Ended: ended, Words: "refused " + termPayload}}, nil)
	h.open("PR-12320")
	mustDrawSafely(t, "the task card", h.view())
	mustContain(t, h.view(), "WAITING FOR", "deploy link refused "+ended.Format("15:04"), "(! says why)") // the mark is on the card, cleaned as the row says it
}
