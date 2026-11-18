package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
)

// cleanupMerge and cleanupCommit are a cleanup's resolved merge and its own
// commit.
const (
	cleanupMerge  = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	cleanupCommit = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
)

// testCleanup is the cleanup of PR #2's stale resolution on void as Step
// left it at seq.
func testCleanup(seq int, step, state string) staging.Effect {
	return staging.Effect{ID: "void-2-20261118t100000-c1c1", Kind: staging.KindCleanup, Repo: "talkable/talkable", Env: envVoid,
		PR: staging.PR{Repo: "talkable/talkable", Number: 2, Head: fixHead}, By: staging.ByMagnum, Step: step, State: state, Try: 1, Seq: seq,
		Cleans: cleanupMerge, PRs: []int{2, 3}, Paths: []string{"app/models/credit.rb"}}
}

// The step loop tends the stale resolutions after each Step, on the
// repositories with staging envs; not while the daemon drains, since a
// Tend may start a cleanup.
func TestTheStepLoopTendsTheStaleResolutionsAfterEachStep(t *testing.T) {
	f := &fakeStaging{}
	h := newHarness(t, withStagings(f))
	ctx, cancel := context.WithCancel(h.ctx)
	done := h.e.goStagingSteps(ctx, time.Millisecond)
	for deadline := time.Now().Add(10 * time.Second); f.tendCount() < 2; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d Tends, want 2", f.tendCount())
		}
	}
	cancel()
	<-done
	f.mu.Lock()
	repos := f.tends[0]
	f.mu.Unlock()
	if !slices.Equal(repos, []string{"talkable/talkable"}) {
		t.Errorf("Tend's repositories %q, want the staging ones", repos)
	}
	n := f.tendCount()
	h.e.setKV(h.ctx, KVDaemonDraining, "4242")
	h.e.tendStagings(h.ctx, f)
	if got := f.tendCount(); got != n {
		t.Errorf("Tends while draining: %d, want %d", got, n)
	}
}

// A cleanup's events go into the registry once each, on the repository's
// subject, as staging.cleanup; its record is no deploy of PR #2's (the
// cards' deploy lines) but a cleanup the repository's list shows. Its end
// after the push is news that needs no action ("magnum removed a stale
// staging resolution on staging-void: <paths> (<sha7>); CI passed"); a CI
// that failed on it, a cleanup that waits for your word and a report that
// needs you are urgent.
func TestACleanupsNewsGoesIntoTheRegistryWithItsToast(t *testing.T) {
	f := &fakeStaging{}
	h := deployHarness(t, f)
	h.e.stagingEvent(testCleanup(1, staging.StepClaim, staging.EffectQueued), staging.StepClaim, staging.PhaseBegin,
		"magnum removes the stale resolution of 5e5e5e5 on staging-void (#2 and #3): app/models/credit.rb")
	end := testCleanup(9, staging.StepConfirm, staging.EffectDone)
	end.Merge, end.CI, end.Why = cleanupCommit, "passed", "live: the deployment of c1c1c1c1c1c1 holds the merge"
	h.e.stagingEvent(end, staging.StepConfirm, staging.PhaseOK, end.Why)
	h.e.stagingEvent(end, staging.StepConfirm, staging.PhaseOK, end.Why) // a repeat
	evs := h.events("staging.cleanup")
	if len(evs) != 2 ||
		!strings.Contains(evs[0].Message, "staging cleanup void-2-20261118t100000-c1c1 on staging-void of the stale resolution 5e5e5e5 (app/models/credit.rb)") {
		t.Fatalf("events %+v", evs)
	}
	onRepo, err := h.st.EventsBySubject(h.ctx, "repo:talkable/talkable", 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(slices.DeleteFunc(onRepo, func(ev store.Event) bool { return ev.Kind != "staging.cleanup" })); n != 2 {
		t.Errorf("the repository's cleanup events: %d, want 2", n)
	}
	if got := h.stagingDeployRecords(2); len(got) != 0 {
		t.Errorf("PR #2's deploys hold the cleanup: %+v", got)
	}
	values, err := h.st.KVValues(h.ctx, KVStagingDeploys)
	if err != nil {
		t.Fatal(err)
	}
	recs := StagingCleanupsOf(values, "talkable/talkable")
	if len(recs) != 1 || recs[0].Kind != staging.KindCleanup || recs[0].State != staging.EffectDone || recs[0].CI != "passed" ||
		!slices.Equal(recs[0].Paths, []string{"app/models/credit.rb"}) || recs[0].Cleans != cleanupMerge {
		t.Fatalf("the cleanup's record %+v", recs)
	}
	h.flush()
	want := "magnum removed a stale staging resolution on staging-void: app/models/credit.rb (c1c1c1c); CI passed"
	if got := toastsWith(h, want); len(got) != 1 {
		t.Errorf("toasts %q, want one %q", h.nh.shown(), want)
	}

	failed := testCleanup(12, staging.StepWatch, staging.EffectFailed)
	failed.ID, failed.Merge, failed.CI, failed.Why = "void-2-20261118t110000-c2c2", cleanupCommit, "failed", "ci.yml failed on the merge (failure)"
	h.e.stagingEvent(failed, staging.StepWatch, staging.PhaseFail, failed.Why)
	ask := testCleanup(1, staging.StepPlan, staging.EffectNeedsYou)
	ask.ID, ask.Await = "void-2-20261118t120000-c3c3", true
	h.e.stagingEvent(ask, staging.StepPlan, staging.PhaseFail, "waits for your word")
	report := testCleanup(1, staging.StepPlan, staging.EffectNeedsYou)
	report.ID, report.Paths = "void-2-20261118t130000-c4c4", nil
	reported := "app/models/credit.rb (the removal does not apply): 1 line of the resolution's own, line 3 of the merge " +
		"(`magnum staging --show void-2-20261118t130000-c4c4` shows the lines)"
	h.e.stagingEvent(report, staging.StepPlan, staging.PhaseFail, reported)
	h.e.toastWG.Wait()
	for _, tc := range []struct{ title, body string }{
		{"magnum: CI failed after a staging cleanup on staging-void",
			"magnum removed a stale staging resolution on staging-void: app/models/credit.rb (c1c1c1c); CI failed"},
		{"magnum: a staging cleanup on staging-void waits for your word",
			"magnum would remove a stale staging resolution on staging-void: app/models/credit.rb; `magnum staging --show void-2-20261118t120000-c3c3` " +
				"shows the lines, `magnum staging --clean void-2-20261118t120000-c3c3` pushes it"},
		{"magnum: a stale staging resolution on staging-void needs you", "the stale resolution of 5e5e5e5: " + reported},
	} {
		if got := toastsWith(h, tc.title+" | "+tc.body); len(got) != 1 {
			t.Errorf("urgent toasts %q, want one %q with %q", h.nh.shown(), tc.title, tc.body)
		}
	}
}

// The PRs' states a record is judged on come from the registry (the
// poll's GitHub state and head); a merged PR's merge commit is read from
// GitHub once, as the poll identity, and kept; a PR the registry lacks is
// read from GitHub whole.
func TestStagingPRStatesReadTheRegistryAndAMergeCommitOnce(t *testing.T) {
	f := &fakeStaging{}
	h := deployHarness(t, f)
	h.gh.mu.Lock()
	h.gh.mergeCommits = map[int]string{3: cleanupCommit}
	h.gh.mu.Unlock()
	h.closeOnGitHub(3, "MERGED", prSpec{n: 2, head: fixHead, author: "zhuravel"})
	r, err := h.st.RepoByFullName(h.ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := h.st.PRByRepoNumber(h.ctx, r.ID, 3); err != nil || pr.GHState != store.GHMerged {
		t.Fatalf("PR #3 in the registry: %+v, %v; want merged", pr.GHState, err)
	}
	before := h.gh.count("confirm:")
	for range 2 {
		states, err := h.e.stagingPRStates(h.ctx, "talkable/talkable", []int{2, 3, 9})
		if err != nil {
			t.Fatal(err)
		}
		if s := states[2]; s.State != staging.PROpen || s.Head != fixHead {
			t.Errorf("#2: %+v, want open at its head", s)
		}
		if s := states[3]; s.State != staging.PRMerged || s.MergeCommit != cleanupCommit {
			t.Errorf("#3: %+v, want merged with its merge commit", s)
		}
		if s := states[9]; s.State != staging.PROpen {
			t.Errorf("#9 (not in the registry): %+v, want GitHub's open", s)
		}
	}
	if got := h.gh.count("confirm:") - before; got != 2 {
		t.Errorf("ConfirmStates calls: %d, want 2 (#3 and #9 the first time, #9 alone the second)", got)
	}
}

// `magnum staging --clean <effect>` (staging_cleanup) gives the operator's
// word to a cleanup that waits for it: the staging client's ConfirmCleanup.
func TestTheCleanupRequestConfirmsTheCleanup(t *testing.T) {
	f := &fakeStaging{}
	h := deployHarness(t, f)
	req := h.stagingRequest(ReqStagingCleanup, StagingCleanupPayload{Effect: "void-2-20261118t120000-c3c3"})
	if req.State != store.RequestDone || !strings.Contains(deref(req.Result), "queued the cleanup void-2-20261118t120000-c3c3 on your word") {
		t.Fatalf("the request: %s %q", req.State, deref(req.Result))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.confirms, []staging.EffectID{"void-2-20261118t120000-c3c3"}) {
		t.Errorf("ConfirmCleanup asked %v", f.confirms)
	}
}

// The review daemon's staging client gets the cleanup's parts: [staging]
// stale_cleanup, the PRs' states, the full clone (the review pool's main
// clone) and the PR of a branch, the engine's once bound and refused
// before.
func TestTheStagingClientGetsTheCleanupsParts(t *testing.T) {
	h := newHarness(t, withStagings(nil), withFixerApp, withMirrors)
	h.cfg.Staging.StaleCleanup = staging.CleanupAsk
	h.open(prSpec{n: 2, head: fixHead, author: "zhuravel"})
	h.tick()
	a := &app.App{Config: h.cfg, Runner: &execx.Fake{}, Logger: h.d.Logger}
	bound := &stagingBound{}
	d := stagingDepsOf(a, bound)
	if d.StaleCleanup != staging.CleanupAsk || d.PRStates == nil || d.FullClone == nil || d.FindPR == nil {
		t.Fatalf("the cleanup's parts: mode %q, states %v, clone %v, find %v", d.StaleCleanup, d.PRStates != nil, d.FullClone != nil, d.FindPR != nil)
	}
	if _, err := d.PRStates(h.ctx, "talkable/talkable", []int{2}); err == nil {
		t.Error("PRStates answered before the engine was bound")
	}
	bound.bind(h.e)
	if states, err := d.PRStates(h.ctx, "talkable/talkable", []int{2}); err != nil || states[2].State != staging.PROpen {
		t.Errorf("PRStates once bound: %+v, %v", states, err)
	}
	pool := h.cfg.PoolFor("talkable/talkable")
	if dir, ok := d.FullClone("talkable/talkable"); pool == nil || !ok || dir != pool.MainClone {
		t.Errorf("FullClone = %q, %v; want the pool's main clone", dir, ok)
	}
	if n, err := d.FindPR(h.ctx, "talkable/talkable", "feature", "0000000000000000000000000000000000000000"); err != nil || n != 2 {
		t.Errorf("FindPR of PR #2's branch = %d, %v", n, err)
	}
}

// P3-2: the backfill's fetch into the review pool's main clone takes the
// App's git's fetch lock of that clone, the one the slots' fetches of it
// take: the staging client's FetchLock waits while the App's git holds it,
// and takes it once free.
func TestTheStagingBackfillTakesTheSlotsFetchLock(t *testing.T) {
	h := newHarness(t, withStagings(nil), withFixerApp, withMirrors)
	git := gitx.New(&execx.Fake{})
	a := &app.App{Config: h.cfg, Runner: &execx.Fake{}, Logger: h.d.Logger, Git: git}
	d := stagingDepsOf(a, &stagingBound{})
	if d.FetchLock == nil {
		t.Fatal("the staging client gets no fetch lock")
	}
	clone, ok := stagingFullClone(h.e, "talkable/talkable")
	if !ok {
		t.Fatal("no full clone of talkable/talkable")
	}
	unlock, err := git.LockFetch(h.ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Millisecond)
	defer cancel()
	if taken, err := d.FetchLock(ctx, clone); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("FetchLock while the slots' git fetches into %s: %v, want it to wait", clone, err)
		if err == nil {
			taken()
		}
	}
	unlock()
	again, err := d.FetchLock(h.ctx, clone)
	if err != nil {
		t.Fatalf("FetchLock once the clone is free: %v", err)
	}
	again()
}

// A plan's words name the env's stale resolution after what the merge
// would be.
func TestThePlanSaysTheEnvsStaleResolution(t *testing.T) {
	ep := StagingPlanEnv{Env: "void", Branch: "staging-void", Clean: true,
		Stale: "staging-void holds a stale resolution of 5e5e5e5 (app/models/credit.rb): magnum's cleanup void-2-x runs first"}
	if got := StagingPlanSays(ep); got != "clean; "+ep.Stale {
		t.Errorf("StagingPlanSays = %q", got)
	}
}
