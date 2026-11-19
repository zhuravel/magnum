package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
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
// the settle. None of them reads GitHub's reviews: the start reads them
// last, after every guard that needs no read and the workflow's runs.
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
			if calls := h.ghCalls("all_reviews:"); len(calls) != 0 { // CF2: a PR that is not started reads no more than before
				t.Fatalf("read the reviews %q on a PR that is not started", calls)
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

// The reviewer's probe of 8048500d: the operator's own changes request by
// hand at the head is part of the automatic approval's decision
// (handHolds), so a colleague's PR he blocked is not one whose approval
// waits only for the missing required check. The start reads every review
// and the operator's word as the approval does, before it starts anything:
// no CI, and the hold recorded as the approval records it (once: the next
// pass refuses for the hold and reads no review again).
func TestAColleaguesPRTheOperatorBlockedByHandGetsNoCIStart(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{}, func(h *harness) {
		h.gh.addReview(2, github.Review{DatabaseID: 40, State: "CHANGES_REQUESTED", AuthorLogin: "zhuravel", AuthorType: "User",
			Body: "Not this way.", CommitOid: "b1", SubmittedAt: h.clock.Now(), URL: prURL2 + "#pullrequestreview-40"})
	})
	h.pastSettle()
	h.tick()
	if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q on a PR the operator requested changes on by hand (held back for %q)", calls, h.autoRefused(2))
	}
	if hd := h.hold(2); !hd.Held || !strings.Contains(hd.Reason, "you requested changes by hand") {
		t.Fatalf("hold = %+v, want the operator's changes request", hd)
	}
	if evs := h.events("review.auto_approve_stopped"); len(evs) != 1 {
		t.Fatalf("review.auto_approve_stopped = %+v, want one", evs)
	}
	reads := len(h.ghCalls("all_reviews:"))
	h.advance(10 * time.Minute)
	h.tick()
	if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q after the hold", calls)
	}
	if n := len(h.ghCalls("all_reviews:")); n != reads {
		t.Fatalf("read the reviews %d more times after the hold", n-reads)
	}
}

// The rest of the approval's read of GitHub's reviews holds the start too,
// through its own code: a review of the operator's by hand that a person
// dismissed (handHolds: GitHub's list cannot tell a dismissed changes
// request from a dismissed approval) stops it as a changes request does,
// one GitHub dismissed on a push does not; a review of his in progress and
// his approval of the head by hand leave it to him; and a list of reviews
// GitHub cut short may hide his word, said once (review.auto_approve_refused)
// and not read again until the PR moves, when the whole list starts it.
func TestTheColleaguesCIStartWaitsForTheOperatorsWordAsTheApprovalDoes(t *testing.T) {
	storetest.Parallel(t)
	hand := func(id int64, state string) github.Review {
		return github.Review{DatabaseID: id, State: state, AuthorLogin: "zhuravel", AuthorType: "User", Body: "By hand.", CommitOid: "b1",
			URL: fmt.Sprintf("%s#pullrequestreview-%d", prURL2, id)}
	}
	for _, tc := range []struct {
		name    string
		review  *github.Review
		ds      []github.ReviewDismissal
		cut     bool
		started bool
		held    string // the hold's reason, "" for none
	}{
		{name: "his review dismissed by a person", review: new(hand(40, "DISMISSED")), ds: []github.ReviewDismissal{{ReviewID: 40, Actor: "rev-ann"}},
			held: "you reviewed it by hand"},
		{name: "his review dismissed on a push", review: new(hand(40, "DISMISSED")),
			ds: []github.ReviewDismissal{{ReviewID: 40, Actor: "alice", ByPush: true, Commit: "b1"}}, started: true},
		{name: "a review of his in progress", review: new(hand(41, "PENDING"))},
		{name: "his approval of the head by hand", review: new(hand(42, "APPROVED"))},
		{name: "a list of reviews GitHub cut short", cut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := colleagueWaiting(t, prSpec{}, func(h *harness) {
				if tc.review != nil {
					r := *tc.review
					if r.State != "PENDING" {
						r.SubmittedAt = h.clock.Now()
					}
					h.gh.addReview(2, r)
				}
				h.gh.dismissals = map[int][]github.ReviewDismissal{2: tc.ds}
				h.gh.reviewsCut = map[int]bool{2: tc.cut}
			})
			h.pastSettle()
			h.tick()
			if n := len(h.ghCalls("dispatch:")); (n == 1) != tc.started || n > 1 {
				t.Fatalf("dispatches = %d, want started %v (held back for %q)", n, tc.started, h.autoRefused(2))
			}
			if hd := h.hold(2); hd.Held != (tc.held != "") || !strings.Contains(hd.Reason, tc.held) {
				t.Fatalf("hold = %+v, want %q", hd, tc.held)
			}
			if tc.started || tc.held != "" {
				return
			}
			reads := len(h.ghCalls("all_reviews:"))
			if reads != 1 {
				t.Fatalf("reads of the reviews = %d, want one", reads)
			}
			h.advance(10 * time.Minute)
			h.tick()
			if n := len(h.ghCalls("all_reviews:")); n != reads || len(h.ghCalls("dispatch:")) != 0 {
				t.Fatalf("read the reviews %d more times, dispatched %q, before the PR moved", n-reads, h.ghCalls("dispatch:"))
			}
			if !tc.cut {
				return
			}
			evs := h.events("review.auto_approve_refused")
			if !slices.ContainsFunc(evs, func(ev store.Event) bool { return strings.Contains(ev.Message, "cannot read all of its reviews") }) {
				t.Fatalf("review.auto_approve_refused = %+v, want the cut list said", evs)
			}
			h.gh.mu.Lock()
			h.gh.reviewsCut = nil
			h.gh.mu.Unlock()
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: othersChecks()}) // the PR moves: its updatedAt
			h.tick()
			if calls := h.ghCalls("dispatch:"); len(calls) != 1 {
				t.Fatalf("dispatches = %q once the whole list was read, want one", calls)
			}
		})
	}
}

// The path past the CI refusal never approves (CF1): a colleague's clean
// PR whose check is missing gets the start, and no approval goes out at
// any tick, before the start, while its run is queued or runs, until the
// run passed the check; then the approval goes, once.
func TestNoApprovalGoesOutOnAColleaguesPRBeforeTheStartedRunPassedTheCheck(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	noApproval := func(when string) {
		t.Helper()
		if got := h.created(); len(got) != 0 {
			t.Fatalf("posted %q %s", got, when)
		}
	}
	noApproval("inside the settle")
	h.pastSettle()
	h.tick()
	if n := len(h.ghCalls("dispatch:")); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
	noApproval("at the start")
	created := h.clock.Now().Add(time.Second)
	queued := github.WorkflowRun{ID: 71, Status: "queued", CreatedAt: created}
	h.setRuns("b1", queued)
	h.tick()
	noApproval("while the run is queued")
	run := dispatchRun("b1", "in_progress", "")
	run.CreatedAt = created
	h.outsideRollup("b1", []github.WorkflowRun{run}, completionRun(501, dispatchSuite, time.Hour, "in_progress", ""))
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "in_progress", CreatedAt: created})
	for range 3 {
		h.advance(time.Minute)
		h.tick()
		noApproval("while the run runs")
	}
	run.Status, run.Conclusion = "completed", "success"
	h.outsideRollup("b1", []github.WorkflowRun{run}, completionRun(501, dispatchSuite, time.Hour, "completed", "success"))
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "completed", Conclusion: "success", CreatedAt: created})
	h.advance(time.Minute)
	h.tick()
	h.tick()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 once the run passed (held back for %q)", got, h.autoRefused(2))
	}
}

// The guards of the start that wait (P3-1 of its review): while a check of
// the head still runs (the settle), while `magnum pause` holds and while
// the GitHub budget is below the floor, magnum starts nothing on a
// colleague's clean PR whose approval waits for Completion, and reads
// nothing of GitHub for it (neither the workflow's runs nor the reviews);
// once the guard lets go, it starts the workflow once.
func TestTheColleaguesCIStartWaitsWhileAGuardHolds(t *testing.T) {
	storetest.Parallel(t)
	running := []github.Check{ciCheck("Pronto", "pronto", github.CheckPassed), ciCheck("", "Devin Review", github.CheckPending)}
	rate := func(h *harness, remaining int) {
		h.gh.mu.Lock()
		h.gh.rate = github.RateLimit{Limit: 5000, Remaining: remaining, ResetAt: h.clock.Now().Add(time.Hour)}
		h.gh.mu.Unlock()
	}
	for _, tc := range []struct {
		name          string
		spec          prSpec
		hold, release func(h *harness)
	}{
		{name: "a check of the head still runs", spec: prSpec{ci: "PENDING", checks: running},
			release: func(h *harness) {
				h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", ci: "SUCCESS", checks: othersChecks()})
			}},
		{name: "magnum pause", hold: func(h *harness) { h.e.setKV(h.ctx, store.KVDaemonPaused, "1") },
			release: func(h *harness) { h.e.delKV(h.ctx, store.KVDaemonPaused) }},
		{name: "the GitHub budget is low", hold: func(h *harness) { rate(h, 100) }, release: func(h *harness) {
			h.advance(time.Hour) // past the reset: the poll reads GitHub again, and its rate is back
			rate(h, 5000)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := colleagueWaiting(t, tc.spec)
			if tc.hold != nil {
				tc.hold(h)
			}
			runs, reviews := len(h.ghCalls("recent_runs:")), len(h.ghCalls("all_reviews:"))
			h.pastSettle()
			h.tick()
			h.advance(time.Minute)
			h.tick()
			if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
				t.Fatalf("dispatched %q while the guard holds (held back for %q)", calls, h.autoRefused(2))
			}
			if r, v := len(h.ghCalls("recent_runs:")), len(h.ghCalls("all_reviews:")); r != runs || v != reviews {
				t.Fatalf("read the workflow's runs %d and the reviews %d more times while the guard holds", r-runs, v-reviews)
			}
			if got := h.autoRefused(2); got != ciMissingWords {
				t.Fatalf("held back for %q, want %q", got, ciMissingWords)
			}
			tc.release(h)
			h.advance(time.Minute)
			h.tick()
			h.tick()
			if calls := h.ghCalls("dispatch:"); len(calls) != 1 {
				t.Fatalf("dispatches = %q once the guard let go, want one", calls)
			}
		})
	}
}

// A push the delta check settled as trivial keeps magnum's review for the
// head it moved to (settleTrivial: the registry's reviewed head is the new
// one, with the earlier head's verdict), and the approval acts on that
// review for the new head. The start took a head as reviewed only where the
// round's own head was it, so such a PR waited for the required check with
// no end: a colleague's "Update branch" in a repository whose CI runs only
// when a PR opens (R2-1 of the start's second review). Now the start takes
// the head as the approval takes it: after b1's start, the trivial push to
// b2 gets b2 its own start, once, and the approval of b2 goes ahead once
// its run passed the check.
func TestAHeadATrivialPushKeptAColleaguesCleanReviewForGetsItsOwnCIStart(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	h.pastSettle()
	h.tick()
	if evs := h.events("review.auto_approve_ci_dispatch"); len(evs) != 1 || evs[0].Message != cleanStartWords {
		t.Fatalf("review.auto_approve_ci_dispatch = %+v, want one saying %q", evs, cleanStartWords)
	}
	h.gh.mu.Lock()
	h.gh.files = map[string][]github.FileDelta{"b1...b2": docsOnly}
	h.gh.mu.Unlock()
	h.gh.compare["b1...b2"] = github.CompareStats{Commits: 1}
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", ci: "SUCCESS", checks: othersChecks()})
	h.tick()
	if pr := h.pr(2); pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != "b2" {
		t.Fatalf("after the trivial push: %s, reviewed at %q, want reviewed at b2", pr.State, deref(pr.ReviewedSHA))
	}
	if n := len(h.ghCalls("dispatch:")); n != 1 {
		t.Fatalf("dispatches = %d inside b2's settle, want b1's alone", n)
	}
	h.pastSettle()
	h.tick()
	for range 3 { // the run is to come
		h.advance(time.Minute)
		h.tick()
	}
	want := []string{"dispatch:talkable/talkable:ci.yml@feature", "dispatch:talkable/talkable:ci.yml@feature"}
	if calls := h.ghCalls("dispatch:"); !slices.Equal(calls, want) {
		t.Fatalf("dispatches = %q, want one at b1 and one at b2 (held back for %q)", calls, h.autoRefused(2))
	}
	const b2Words = "magnum started ci.yml on #2 at b2: its review is clean and the required check Completion has not run"
	if evs := h.events("review.auto_approve_ci_dispatch"); len(evs) != 2 || evs[1].Message != b2Words {
		t.Fatalf("review.auto_approve_ci_dispatch = %+v, want b1's and then one saying %q", evs, b2Words)
	}
	if s := h.e.ciStartAt(h.ctx, h.pr(2)); s.Head != "b2" || s.At.IsZero() {
		t.Fatalf("the start's record = %+v, want b2's", s)
	}
	if got := h.created(); len(got) != 0 {
		t.Fatalf("posted %q before the run passed the check", got)
	}
	created := h.clock.Now().Add(time.Second)
	run := dispatchRun("b2", "completed", "success")
	run.CreatedAt = created
	h.outsideRollup("b2", []github.WorkflowRun{run}, completionRun(501, dispatchSuite, time.Hour, "completed", "success"))
	h.setRuns("b2", github.WorkflowRun{ID: 71, Status: "completed", Conclusion: "success", CreatedAt: created})
	h.advance(5 * time.Minute)
	h.tick()
	h.tick()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b2:") {
		t.Fatalf("posted = %q, want the approval of b2 once its run passed (held back for %q)", got, h.autoRefused(2))
	}
}

// The control of the row above: a push that is not trivial leaves the head
// unreviewed until magnum's round of it posts (the registry's reviewed head
// stays behind it, so the approval refuses it before its gates), and no
// start goes at that head while the round runs, past the settle; the
// round's clean review of the head then gets the head its start, once.
func TestNoCIStartOnAColleaguesPushMagnumHasNotReviewedYet(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	h.gh.mu.Lock()
	h.gh.files = map[string][]github.FileDelta{"b1...b2": rubyMixed}
	h.gh.mu.Unlock()
	h.gh.compare["b1...b2"] = github.CompareStats{Commits: 1}
	h.advance(time.Minute)
	h.rd.gate = make(chan struct{})
	before := len(h.rd.all())
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", ci: "SUCCESS", checks: othersChecks()})
	tick := func() {
		t.Helper()
		if err := h.e.Tick(h.ctx); err != nil { // the round waits at the gate: no settle
			t.Fatal(err)
		}
	}
	tick()
	for i := 0; i < 10 && len(h.rd.all()) == before; i++ {
		h.advance(5 * time.Minute)
		tick()
	}
	h.awaitRound(before)
	h.pastSettle()
	tick()
	h.advance(time.Minute)
	tick()
	if pr := h.pr(2); pr.HeadSHA != "b2" || deref(pr.ReviewedSHA) != "b1" {
		t.Fatalf("while b2's round runs: head %s, reviewed at %q, want b2 reviewed at b1", pr.HeadSHA, deref(pr.ReviewedSHA))
	}
	if calls := h.ghCalls("dispatch:"); len(calls) != 0 {
		t.Fatalf("dispatched %q at a head magnum has not reviewed", calls)
	}
	h.releaseRound()
	h.reviewTo(2, "b2")
	h.tick()
	h.advance(time.Minute)
	h.tick()
	const b2Words = "magnum started ci.yml on #2 at b2: its review is clean and the required check Completion has not run"
	if evs := h.events("review.auto_approve_ci_dispatch"); len(evs) != 1 || evs[0].Message != b2Words {
		t.Fatalf("review.auto_approve_ci_dispatch = %+v, want one saying %q once b2's round posted (held back for %q)", evs, b2Words, h.autoRefused(2))
	}
}

// endedWords are what magnum says once its run of ci.yml on alice's #2 at
// b1 (run 71) ended without Completion.
const endedWords = "magnum's run of ci.yml on #2 at b1 ended (success) without the required check Completion: " +
	"https://github.com/talkable/talkable/actions/runs/71"

// P3-2 of its review: magnum's start on a colleague's PR whose run ended
// without the required check left nothing that said so; the approval
// waited with no end, the card saying that the check has not run, and the
// start is once per head. Now one info event says it, once the head's
// checks were read after the run's end: the workflow, the PR, the head and
// the run's page, never the branch (the PR's text). Once per head: no
// second one on later passes, nor after a restart (the start's record
// keeps it). It needs nothing of the operator: no toast, and the approval
// still waits for the check.
func TestAColleaguesStartedRunThatEndedWithoutTheCheckIsSaidOnce(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	h.pastSettle()
	h.tick()
	if n := len(h.ghCalls("dispatch:")); n != 1 {
		t.Fatalf("dispatches = %d, want 1", n)
	}
	created := h.clock.Now().Add(time.Second)
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "in_progress", CreatedAt: created})
	h.advance(time.Minute)
	h.tick()
	if evs := h.events("review.auto_approve_ci_dispatch_ended"); len(evs) != 0 {
		t.Fatalf("said %+v while the run runs", evs)
	}
	toasts := len(h.nh.all())
	run := dispatchRun("b1", "completed", "success")
	run.CreatedAt = created
	h.outsideRollup("b1", []github.WorkflowRun{run}) // the run's suite has no Completion
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "completed", Conclusion: "success", CreatedAt: created})
	h.advance(time.Minute)
	h.tick()
	h.tick()
	evs := h.events("review.auto_approve_ci_dispatch_ended")
	if len(evs) != 1 || evs[0].Message != endedWords || evs[0].Level != "info" {
		t.Fatalf("review.auto_approve_ci_dispatch_ended = %+v, want one at info saying %q", evs, endedWords)
	}
	data := h.dispatchData("review.auto_approve_ci_dispatch_ended")
	if b, _ := json.Marshal(data); strings.Contains(evs[0].Message+string(b), "feature") || data["run_url"] != "https://github.com/talkable/talkable/actions/runs/71" {
		t.Fatalf("the event = %q, %s; want the run's page and never the PR's branch", evs[0].Message, b)
	}
	if n := len(h.nh.all()); n != toasts {
		t.Fatalf("toasts %q, want none for the run's end", h.nh.all()[toasts:])
	}
	if s := h.e.ciStartAt(h.ctx, h.pr(2)); s.EndedWithout.IsZero() {
		t.Fatalf("the start's record = %+v, want it to keep that it was said", s)
	}
	for range 3 {
		h.advance(10 * time.Minute)
		h.tick()
	}
	h.e = New(h.d) // a restart: the record says it was said
	h.startup()
	h.tick()
	h.advance(10 * time.Minute)
	h.tick()
	if evs := h.events("review.auto_approve_ci_dispatch_ended"); len(evs) != 1 {
		t.Fatalf("review.auto_approve_ci_dispatch_ended = %+v, want it once for the head", evs)
	}
	if got := h.autoRefused(2); got != ciMissingWords {
		t.Fatalf("held back for %q, want %q", got, ciMissingWords)
	}
	if n := len(h.ghCalls("dispatch:")); n != 1 {
		t.Fatalf("dispatches = %d, want one for the head", n)
	}
}

// The run's end alone says nothing: the check may be on the head outside
// the rollup, read only after that end. While that read fails, magnum
// waits; once it reads the passed Completion, the approval goes, and no
// event said that the run ended without it.
func TestAColleaguesRunIsSaidToEndWithoutTheCheckOnlyAfterTheHeadsChecksWereRead(t *testing.T) {
	h, _ := colleagueWaiting(t, prSpec{})
	h.pastSettle()
	h.tick()
	created := h.clock.Now().Add(time.Second)
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "in_progress", CreatedAt: created})
	h.advance(time.Minute)
	h.tick()
	run := dispatchRun("b1", "completed", "success")
	run.CreatedAt = created
	h.outsideRollup("b1", []github.WorkflowRun{run}, completionRun(501, dispatchSuite, time.Hour, "completed", "success"))
	h.setRuns("b1", github.WorkflowRun{ID: 71, Status: "completed", Conclusion: "success", CreatedAt: created})
	h.gh.mu.Lock()
	h.gh.headChecksErr = errors.New("connection reset")
	h.gh.mu.Unlock()
	h.advance(time.Minute)
	h.tick()
	h.tick()
	if evs := h.events("review.auto_approve_ci_dispatch_ended"); len(evs) != 0 {
		t.Fatalf("said %+v before the head's checks were read", evs)
	}
	h.gh.mu.Lock()
	h.gh.headChecksErr = nil
	h.gh.mu.Unlock()
	h.advance(ciViewRecheck)
	h.tick()
	h.tick()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 (held back for %q)", got, h.autoRefused(2))
	}
	if evs := h.events("review.auto_approve_ci_dispatch_ended"); len(evs) != 0 {
		t.Fatalf("said %+v of a run that passed the check", evs)
	}
}
