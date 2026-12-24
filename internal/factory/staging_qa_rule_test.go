package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/textx"
)

// twoChecks is an acceptance file of two checks, A1 and A2.
const twoChecks = `{"checks": [{"id": "A1", "point": "p", "given": "g", "then": "t", "how": "h"}, {"id": "A2", "point": "p2", "given": "a stored date", ` +
	`"then": "t2", "how": "h2"}]}`

// ruleRig is the staging QA rig with void alone walking and the checks A1 and
// A2.
func ruleRig(t *testing.T) *stagingQARig {
	t.Helper()
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	r.taskFile(r.task.ID, acceptanceFile, twoChecks)
	return r
}

// later is three more ticks, each past the env's settle: time for a walk
// again to start, if one is due.
func (r *stagingQARig) later() {
	r.t.Helper()
	for range 3 {
		r.clock.Add(20 * time.Minute)
		r.step()
	}
}

// A check that the walk's own rules forbid (another host, a console or a
// database, a sign-out, a password) had no cause of its own, so the walker
// called it `harness`, and the factory walked again into the same rows (2 of
// 2 harness runs of the week before 2026-12-24, 11 and 4 minutes each). Such
// a row's cause is `rule`: it is neither a bug nor a walk again, as a `role`
// row. The walk passes on the rest and says so; a walk whose every check is a
// rule's or a role's checked nothing and needs you, with the row's why; a
// `harness` row beside it still walks once more.
func TestAWalkBlockedByItsOwnRulesIsNotWalkedAgain(t *testing.T) {
	short := textx.ShortSHA(prHead)
	rule := func(check string) QARow {
		return QARow{Check: check, Result: QARowBlocked, Cause: QACauseRule,
			Why: "needs the app's console to read the stored date; the PR's author can show it"}
	}
	t.Run("the rest passes", func(t *testing.T) {
		r := ruleRig(t)
		run := r.toWalk("void")
		r.verdictOf(run, []QARow{passRow, rule("A2")}, "walked", voidPage)
		r.step()
		r.later()
		got := r.env("void")
		if got.State != StagingQAPassed || got.Why != "passed at "+short+" · 1/2 checks · 1 check needs a step QA never takes" {
			t.Fatalf("void: %s %q, want a pass that names the rule's check", got.State, got.Why)
		}
		if len(got.Runs) != 1 || got.Runs[0].Rule != 1 || got.Runs[0].Blocked != 0 || got.Runs[0].Role != 0 {
			t.Fatalf("runs %+v, want the one walk, its rule row counted apart from the blocked ones", got.Runs)
		}
		if q := statusQAOf(&got, prHead); q == nil || q.State != prstatus.QAPassed || q.Pass != 1 || q.Checks != 2 || q.Blocked != 1 {
			t.Fatalf("the PR status comment's QA %+v, want passed 1/2 with the rule's check among the blocked", q)
		}
	})
	t.Run("every check is a rule's", func(t *testing.T) {
		r := ruleRig(t)
		run := r.toWalk("void")
		r.verdictOf(run, []QARow{rule("A1"), rule("A2")}, "walked", voidPage)
		r.step()
		r.later()
		got := r.env("void")
		want := "2 checks at " + short + ": every check needs a step QA never takes: needs the app's console to read the stored date; the PR's author can show it"
		if got.State != StagingQAYou || !strings.HasPrefix(got.Why, want+"; ") {
			t.Fatalf("void: %s %q, want it yours with\n%s", got.State, got.Why, want)
		}
		if len(got.Runs) != 1 {
			t.Fatalf("%d runs, want the one walk: a second one cannot take the step either", len(got.Runs))
		}
	})
	t.Run("rule and role rows alone", func(t *testing.T) {
		r := ruleRig(t)
		run := r.toWalk("void")
		role := QARow{Check: "A1", Result: QARowBlocked, Cause: QACauseRole, Why: "needs the merchant admin role"}
		r.verdictOf(run, []QARow{role, rule("A2")}, "walked", voidPage)
		r.step()
		r.later()
		got := r.env("void")
		if got.State != StagingQAYou || !strings.Contains(got.Why, "every check needs a role QA does not sign in as or a step QA never takes: needs the app's console") {
			t.Fatalf("void: %s %q, want it yours with both causes", got.State, got.Why)
		}
		if len(got.Runs) != 1 {
			t.Fatalf("%d runs, want the one walk", len(got.Runs))
		}
	})
	t.Run("a harness row still walks again", func(t *testing.T) {
		r := ruleRig(t)
		run := r.toWalk("void")
		harness := QARow{Check: "A1", Result: QARowBlocked, Cause: QACauseHarn, Why: "the session expired"}
		r.verdictOf(run, []QARow{harness, rule("A2")}, "walked", voidPage)
		r.step()
		if got := r.env("void"); len(got.Runs) != 1 || got.Runs[0].Outcome != walkHarness {
			t.Fatalf("void: %+v, want the run blocked by its harness", got)
		}
		if run2 := r.toWalk("void"); run2.N != 2 || run2.Again != walkHarness {
			t.Fatalf("the walk after a harness row: %+v, want run 2 for the harness", run2)
		}
	})
}

// The walker's prompt names the cause and what it is for: a step the walk
// must never take, never `harness`.
func TestTheStagingWalkersPromptNamesTheRuleCause(t *testing.T) {
	r := ruleRig(t)
	r.toWalk("void")
	asks := r.rt.askCalls()
	if len(asks) != 1 {
		t.Fatalf("asks %d, want the walker's", len(asks))
	}
	for _, want := range []string{
		"`rule` when the check needs a step this walk must never take",
		"a second walk can avoid it",
		`"cause": "role"` + "` or `" + `"cause": "rule"`,
	} {
		if !strings.Contains(asks[0].prompt, want) {
			t.Errorf("the walker's prompt lacks %q", want)
		}
	}
}

// A `rule` row's why is the reason the needs-you line gives when every check
// is one the walk must never take: a row with no why passed, and the line had
// no reason. A `rule` row with an empty why is refused, so the walker is told
// to name the step; the other causes keep a why that may be empty.
func TestARuleRowNamesTheStepInItsWhy(t *testing.T) {
	pages, checks := map[string]string{"p1": "/account"}, []string{"A1"}
	row := QARow{Check: "A1", Result: QARowBlocked, Cause: QACauseRule}
	for _, why := range []string{"", " \t\n"} {
		row.Why = why
		got := checkQARows([]QARow{row}, pages, checks)
		if !strings.Contains(got, "row A1") || !strings.Contains(got, "why") {
			t.Fatalf("a rule row with the why %q: %q, want it refused for its why", why, got)
		}
	}
	row.Why = "needs the app's console to read the stored date; the PR's author can show it"
	if got := checkQARows([]QARow{row}, pages, checks); got != "" {
		t.Fatalf("a rule row that names its step: %q, want it taken", got)
	}
	for _, cause := range []string{QACauseHarn, QACauseApp, QACauseRole} {
		if got := checkQARows([]QARow{{Check: "A1", Result: QARowBlocked, Cause: cause}}, pages, checks); got != "" {
			t.Fatalf("a %s row with no why: %q, want it taken as before", cause, got)
		}
	}
}
