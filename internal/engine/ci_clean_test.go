package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// cleanStartWords are the words of the start of ci.yml on alice's clean PR
// #2 at b1.
const cleanStartWords = "magnum started ci.yml on #2 at b1: its review is clean and the required check Completion has not run"

// colleagueWaiting has alice's PR #2 at b1 reviewed clean (spec's other
// keys), in a repository whose required_checks name Completion and whose
// ci_dispatch is ci.yml, with no run of CI at the head: the automatic
// approval waits for Completion alone.
func colleagueWaiting(t *testing.T, spec prSpec, mods ...func(*harness)) (*harness, *autoPlan) {
	t.Helper()
	h, plan := newAutoHarness(t, append([]func(*harness){withRequiredDispatch("Completion")}, mods...)...)
	spec.n, spec.head = 2, "b1"
	if spec.ci == "" && spec.checks == nil {
		spec.ci, spec.checks = "SUCCESS", othersChecks()
	}
	reviewedSpec(h, spec)
	return h, plan
}

// The live case of 2026-11-19, PR one: a colleague's PR that magnum
// reviewed clean, in a repository whose CI runs only when a PR opens, had
// no run of CI at its head, and magnum started ci.yml only on the
// operator's own PRs and after its own pushes: the approval waited for
// Completion with no end. The operator's decision ("Yes, clean ones
// only"): past the settle, magnum starts the workflow once on the PR's
// branch (as ci_dispatch_as, else the poll identity), says who and why in
// the event and the record, and never starts it again at that head.
func TestMagnumStartsCIOnceOnAColleaguesCleanPRWhoseApprovalWaitsOnlyForIt(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	if got := h.autoRefused(2); got != ciMissingWords {
		t.Fatalf("held back for %q, want %q", got, ciMissingWords)
	}
	if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q before the settle", calls)
	}
	h.pastSettle()
	h.tick()
	want := []string{"dispatch:talkable/talkable:ci.yml@feature"}
	if calls := h.ghCalls("dispatch:"); !slices.Equal(calls, want) {
		t.Fatalf("dispatches = %q, want %q", calls, want)
	}
	evs := h.events("review.auto_approve_ci_dispatch")
	if len(evs) != 1 || evs[0].Message != cleanStartWords {
		t.Fatalf("review.auto_approve_ci_dispatch = %+v, want one saying %q", evs, cleanStartWords)
	}
	s := h.e.ciStartAt(h.ctx, h.pr(2))
	if s.At.IsZero() || s.Workflow != "ci.yml" || s.As != "zhuravel" || s.Why != "its review is clean and the required check Completion has not run" { // the watch's poll identity
		t.Fatalf("the start's record = %+v", s)
	}
	for range 3 {
		h.advance(10 * time.Minute)
		h.tick()
	}
	if calls := h.ghCalls("dispatch:"); !slices.Equal(calls, want) {
		t.Fatalf("dispatches = %q, want one for the head", calls)
	}
	if got := h.autoRefused(2); got != ciMissingWords {
		t.Fatalf("held back for %q while the run is to come, want %q", got, ciMissingWords)
	}
}

// The started run fills the check in outside the rollup (its
// workflow_dispatch suite), and the approval goes ahead on it, as it does
// on the operator's.
func TestTheApprovalGoesAheadOnTheRunMagnumStartedOnAColleaguesPR(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	h.pastSettle()
	h.tick()
	if n := len(h.ghCalls("dispatch:")); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
	created := h.clock.Now().Add(time.Second)
	run := dispatchRun("b1", "completed", "success")
	run.CreatedAt = created
	h.outsideRollup("b1", []github.WorkflowRun{run}, completionRun(501, dispatchSuite, time.Hour, "completed", "success"))
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "completed", Conclusion: "success", CreatedAt: created})
	h.advance(5 * time.Minute)
	h.tick()
	h.tick()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 once the run passed (held back for %q)", got, h.autoRefused(2))
	}
}

// No start where the guards or the rest of the decision hold: a review
// the summary cannot call clean, or that leaves something to fix, a draft,
// an author auto_approve_authors leaves out (the whole decision, not the
// gates alone), a PR that changes its own workflows, one whose branch has
// a run of the workflow in progress, a head the workflow ran at already
// (said once), the switch off, a fork's PR (said once) and a head inside
// the settle.
func TestMagnumStartsNoCIOnAColleaguesPRWhereTheDecisionOrAGuardHolds(t *testing.T) {
	storetest.Parallel(t)
	unknown := autoRound{findings: map[string]int{}, open: 1}
	for _, tc := range []struct {
		name    string
		spec    prSpec
		mods    []func(*harness)
		round   *autoRound
		after   func(h *harness)
		refused string // the review.auto_approve_ci_dispatch_refused event's words, "" for none
	}{
		{name: "a review the summary cannot call clean", round: &unknown},
		{name: "a review that leaves something to fix", round: &fixRound},
		{name: "a draft", after: func(h *harness) {
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", draft: true, ci: "SUCCESS", checks: othersChecks()})
			h.tick()
		}},
		{name: "an author auto_approve_authors leaves out", mods: []func(*harness){func(h *harness) {
			h.cfg.Watches[0].AutoApproveAuthors = []string{"rev-ann"}
		}}},
		{name: "a PR that changes its own workflows", spec: prSpec{files: []string{"app/models/order.rb", ".github/workflows/ci.yml"}}},
		{name: "a run of the workflow in progress on the branch", mods: []func(*harness){func(h *harness) {
			h.gh.recent = []github.WorkflowRun{{ID: 60, HeadSHA: "b0", HeadBranch: "feature", Status: "in_progress"}}
		}}},
		{name: "a head the workflow ran at", mods: []func(*harness){func(h *harness) {
			h.gh.recent = []github.WorkflowRun{{ID: 61, HeadSHA: "b1", HeadBranch: "feature", Status: "completed", Conclusion: "cancelled"}}
		}}, refused: "magnum does not start ci.yml on #2 at b1: a run of ci.yml ran at the head already"},
		{name: "the switch off", mods: []func(*harness){func(h *harness) { h.cfg.Repos[len(h.cfg.Repos)-1].CIDispatchColleagues = new(false) }}},
		{name: "a fork's PR", spec: prSpec{fork: true}, mods: []func(*harness){func(h *harness) { h.cfg.Watches[0].SkipCrossRepository = new(false) }},
			refused: "magnum does not start ci.yml on #2 at b1: the PR's head lives in another repository"},
		{name: "inside the settle", mods: []func(*harness){func(h *harness) { h.cfg.Pipeline.SettleMax = config.Duration{Duration: 2 * time.Hour} }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, plan := newAutoHarness(t, append([]func(*harness){withRequiredDispatch("Completion")}, tc.mods...)...)
			if tc.round != nil {
				plan.set(2, *tc.round)
			}
			spec := tc.spec
			spec.n, spec.head, spec.ci, spec.checks = 2, "b1", "SUCCESS", othersChecks()
			reviewedSpec(h, spec)
			if tc.after != nil {
				tc.after(h)
			}
			h.pastSettle()
			h.tick()
			h.advance(time.Minute)
			h.tick()
			if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
				t.Fatalf("dispatched %q (held back for %q)", calls, h.autoRefused(2))
			}
			if evs := h.events("review.auto_approve_ci_dispatch"); len(evs) != 0 {
				t.Fatalf("review.auto_approve_ci_dispatch = %+v", evs)
			}
			evs := h.events("review.auto_approve_ci_dispatch_refused")
			switch {
			case tc.refused == "" && len(evs) != 0:
				t.Fatalf("review.auto_approve_ci_dispatch_refused = %+v, want none", evs)
			case tc.refused != "" && (len(evs) != 1 || evs[0].Message != tc.refused):
				t.Fatalf("review.auto_approve_ci_dispatch_refused = %+v, want one saying %q", evs, tc.refused)
			}
			if tc.refused != "" {
				reads := len(h.ghCalls("recent_runs:"))
				h.advance(10 * time.Minute)
				h.tick()
				if n := len(h.ghCalls("recent_runs:")); n != reads {
					t.Errorf("read the workflow's runs %d more times after the refusal", n-reads)
				}
				if s := h.e.ciStartAt(h.ctx, h.pr(2)); s.Refused == "" || !s.At.IsZero() {
					t.Errorf("the head's record = %+v, want the refusal", s)
				}
			}
		})
	}
}
