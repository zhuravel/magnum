package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// mergeReads are the fake GitHub's reads of a merge (github's rules.go),
// shared by every identity's client (mergeClient): the rules of a branch
// (absent: none apply) or rulesErr, whether the one who asks can merge past
// the block (can, by identity) or canErr, and every call, "rules <identity>
// <full>@<branch>" and "past <identity> #<n>", in order.
type mergeReads struct {
	mu       sync.Mutex
	rules    map[string]github.BranchRules
	rulesErr error
	can      map[string]bool
	canErr   error
	calls    []string
}

func (m *mergeReads) seen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// mergeClient is identity id's client over the harness's fake GitHub, with
// the reads of a merge.
type mergeClient struct {
	*fakeGH
	id string
	m  *mergeReads
}

func (c mergeClient) BranchRules(_ context.Context, owner, repo, branch string) (github.BranchRules, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.calls = append(c.m.calls, fmt.Sprintf("rules %s %s/%s@%s", c.id, owner, repo, branch))
	if c.m.rulesErr != nil {
		return github.BranchRules{}, c.m.rulesErr
	}
	r, ok := c.m.rules[branch]
	if !ok {
		return github.BranchRules{}, nil
	}
	return r, nil
}

func (c mergeClient) CanMergeAsAdmin(_ context.Context, _, _ string, number int) (bool, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.calls = append(c.m.calls, fmt.Sprintf("past %s #%d", c.id, number))
	if c.m.canErr != nil {
		return false, c.m.canErr
	}
	return c.m.can[c.id], nil
}

// withMergeReads gives every identity of the harness a client that reads a
// merge's facts through m, and GitHub's list of required checks the
// Completion check (the required-checks record, which the CI wait reads).
func withMergeReads(m *mergeReads) func(*harness) {
	return func(h *harness) {
		h.gh.required = map[string][]string{"talkable/talkable": {"Completion"}}
		h.d.GitHub = func(id string) GitHub {
			if id == "zhuravel" || id == "talkable-app" {
				return mergeClient{fakeGH: h.gh, id: id, m: m}
			}
			return nil
		}
	}
}

// probeRules are the branch rules of the probe of 2026-12-03: one approval
// (its Completion check is GitHub's list of required checks).
func probeRules() map[string]github.BranchRules {
	return map[string]github.BranchRules{"main": {Approvals: 1, UnattributedExtraApproval: true}}
}

// completionCheck is the required check at a PR's head, in state.
func completionCheck(state string) github.Check {
	return github.Check{Name: "Completion", State: state, Workflow: "CI", At: time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)}
}

// blockedPR is PR #n at head: approved, its required check green, and
// GitHub marking its merge blocked, as every approved PR of the probe read.
func blockedPR(n int, head string) prSpec {
	return prSpec{n: n, head: head, base: "main", gate: &github.ReviewGate{Decision: "APPROVED"}, merge: "BLOCKED", ci: "SUCCESS",
		checks: []github.Check{completionCheck(github.CheckPassed)}}
}

func (h *harness) repoRules() (RepoRules, bool) {
	h.t.Helper()
	raw, ok, err := h.st.GetKV(h.ctx, KVRepoRules("talkable/talkable"))
	if err != nil {
		h.t.Fatal(err)
	}
	r, parsed := ParseRepoRules(raw)
	if ok && !parsed {
		h.t.Fatalf("the rules record does not parse: %s", raw)
	}
	return r, ok
}

func (h *harness) mergePast(n int) (MergePast, bool) {
	h.t.Helper()
	raw, ok, err := h.st.GetKV(h.ctx, KVPRMergePast(h.pr(n).ID))
	if err != nil {
		h.t.Fatal(err)
	}
	p, parsed := ParseMergePast(raw)
	if ok && !parsed {
		h.t.Fatalf("the merge-past record does not parse: %s", raw)
	}
	return p, ok
}

// The branch rules of a repository are read through its poll identity once
// per hour and base branch, whatever the polls in between, and recorded
// with their branch and time: an hour after the read, the next poll reads
// them again.
func TestTheRulesAreReadOnceAnHourPerRepository(t *testing.T) {
	m := &mergeReads{rules: probeRules()}
	h := newHarness(t, withMergeReads(m))
	h.open(prSpec{n: 1, head: "a1"})
	h.startup()
	t0 := h.clock.Now()
	h.tick()
	want := []string{"rules zhuravel talkable/talkable@main"}
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	r, ok := h.repoRules()
	if !ok || r.Branch != "main" || !r.ReadAt.Equal(t0) || !r.TriedAt.Equal(t0) || r.Err != "" ||
		r.Rules.Approvals != 1 || !r.Rules.UnattributedExtraApproval {
		t.Fatalf("record = %+v %v, want the probe's rules of main read at %s", r, ok, t0)
	}
	for range 4 {
		h.advance(10 * time.Minute)
		h.tick()
	}
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("calls within the hour = %v, want only %v", got, want)
	}
	h.advance(21 * time.Minute)
	h.tick()
	want = append(want, "rules zhuravel talkable/talkable@main")
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("calls past the hour = %v, want %v", got, want)
	}
	if r, _ := h.repoRules(); !r.ReadAt.Equal(h.clock.Now()) {
		t.Errorf("read at %s, want %s", r.ReadAt, h.clock.Now())
	}
}

// Whether you can merge past GitHub's block is read only for a PR that
// needs it: approved, every check the branch rules require passed at its
// head, and GitHub marking its merge blocked (no conflict). It is read
// through the operator's gh identity, never the App that polls, once per
// head, again after an hour, and at once for a new head.
func TestTheMergePastReadRunsOnlyForABlockedApprovedGreenHead(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m), func(h *harness) {
		h.cfg.Watches[0].PollIdentity = "talkable-app" // the App polls; the operator is the first gh identity
	})
	pending := blockedPR(3, "c1")
	pending.checks = []github.Check{completionCheck(github.CheckPending)}
	review := blockedPR(4, "d1")
	review.gate = &github.ReviewGate{Decision: "REVIEW_REQUIRED"}
	clean := blockedPR(5, "e1")
	clean.merge = "CLEAN"
	dirty := blockedPR(6, "f1")
	dirty.merge = "DIRTY"
	missing := blockedPR(7, "g1")
	missing.checks = nil
	stacked := blockedPR(8, "h1") // into another branch than the one whose rules magnum reads
	stacked.base = "feature-x"
	h.open(blockedPR(2, "b1"), pending, review, clean, dirty, missing, stacked)
	h.startup()
	h.tick()
	want := []string{"rules talkable-app talkable/talkable@main", "past zhuravel #2"}
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	p, ok := h.mergePast(2)
	if !ok || p.Head != "b1" || !p.Can || !p.At.Equal(h.clock.Now()) || p.Err != "" {
		t.Fatalf("#2's record = %+v %v, want you can merge past it at b1", p, ok)
	}
	for _, n := range []int{3, 4, 5, 6, 7, 8} {
		if p, ok := h.mergePast(n); ok {
			t.Errorf("#%d needs no read of the merge past its block: %+v", n, p)
		}
	}
	h.advance(30 * time.Minute)
	h.tick()
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("the same head within the hour read again: %v", got)
	}
	h.advance(31 * time.Minute)
	h.tick()
	want = append(want, "rules talkable-app talkable/talkable@main", "past zhuravel #2")
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("past the hour: %v, want %v", got, want)
	}
	h.advance(time.Minute)
	moved := blockedPR(2, "b2")
	moved.updated = h.clock.Now()
	h.open(moved, pending, review, clean, dirty, missing, stacked)
	h.tick()
	want = append(want, "past zhuravel #2")
	if got := m.seen(); !slices.Equal(got, want) {
		t.Fatalf("a new head: %v, want %v", got, want)
	}
	if p, _ := h.mergePast(2); p.Head != "b2" {
		t.Errorf("record of head %s, want b2", p.Head)
	}
}

// A config with no gh identity has no one to read the operator's power
// with: no read runs, and no record says you can merge past the block.
// The rules are still read through the poll identity.
func TestNoGhIdentityMeansNoMergePastRead(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true, "talkable-app": true}}
	h := newHarness(t, withMergeReads(m), func(h *harness) {
		h.cfg.Identities = slices.DeleteFunc(h.cfg.Identities, func(id config.Identity) bool { return id.Kind == "gh" })
		for i := range h.cfg.Watches {
			h.cfg.Watches[i].Identity, h.cfg.Watches[i].PollIdentity = "talkable-app", "talkable-app"
		}
	})
	if op := h.cfg.OperatorIdentity(h.cfg.Watches[0]); op != nil {
		t.Fatalf("the config still has an operator: %+v", op)
	}
	h.open(blockedPR(2, "b1"))
	h.startup()
	h.tick()
	if got, want := m.seen(), []string{"rules talkable-app talkable/talkable@main"}; !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if p, ok := h.mergePast(2); ok {
		t.Errorf("a record with no gh identity: %+v", p)
	}
}

// A read that fails is recorded as failed, never guessed: the rules keep
// the last ones GitHub gave with their time (none before the first), and
// the merge past the block is no "can" for the head it failed at. Neither
// is read again before its hour.
func TestAFailedReadIsRecordedNotGuessed(t *testing.T) {
	m := &mergeReads{rulesErr: errors.New("github rules: HTTP 502"), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	t0 := h.clock.Now()
	h.tick()
	r, ok := h.repoRules()
	if !ok || !r.ReadAt.IsZero() || !r.TriedAt.Equal(t0) || r.Err == "" || r.Rules != (github.BranchRules{}) {
		t.Fatalf("record = %+v %v, want a failed read at %s and no rules", r, ok, t0)
	}
	if p, ok := h.mergePast(2); ok {
		t.Errorf("rules never read, yet the merge past was: %+v", p)
	}
	m.mu.Lock()
	m.rulesErr, m.rules = nil, probeRules()
	m.mu.Unlock()
	h.advance(61 * time.Minute)
	t1 := h.clock.Now()
	h.tick()
	m.mu.Lock()
	m.rulesErr, m.canErr = errors.New("github rules: HTTP 502"), errors.New("github merge as admin: HTTP 502")
	m.mu.Unlock()
	// the merge past was read at t1 (can): a new head reads it again, and fails
	h.advance(time.Minute)
	moved := blockedPR(2, "b2")
	moved.updated = h.clock.Now()
	h.open(moved)
	h.tick()
	p, ok := h.mergePast(2)
	if !ok || p.Head != "b2" || p.Can || p.Err == "" || !p.At.Equal(h.clock.Now()) {
		t.Fatalf("record = %+v %v, want a failed read at b2 that says no can", p, ok)
	}
	h.advance(61 * time.Minute)
	h.tick()
	r, _ = h.repoRules()
	if !r.ReadAt.Equal(t1) || !r.TriedAt.Equal(h.clock.Now()) || r.Err == "" || r.Rules.Approvals != 1 {
		t.Errorf("record = %+v, want the rules of %s kept beside the failure", r, t1)
	}
	calls := m.seen()
	if n := len(slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return c != "past zhuravel #2" })); n != 3 {
		t.Errorf("merge-past reads = %d (%v), want 3: once at b1, once at b2 that failed, once an hour after", n, calls)
	}
}

// The merge-past record of a PR that is no longer open goes with the PR's
// other records; one of an open PR stays.
func TestTheMergePastRecordIsSweptWithThePR(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"), blockedPR(3, "c1"))
	h.startup()
	h.tick()
	two, three := h.pr(2), h.pr(3)
	for _, id := range []int64{two.ID, three.ID} {
		if _, ok, _ := h.st.GetKV(h.ctx, KVPRMergePast(id)); !ok {
			t.Fatalf("no record of PR %d", id)
		}
	}
	h.closeOnGitHub(2, "MERGED", blockedPR(3, "c1"))
	if pr := h.pr(2); pr.GHState == store.GHOpen {
		t.Fatalf("#2 is still open: %s", pr.GHState)
	}
	h.e.sweepMergePasts(h.ctx)
	if _, ok, _ := h.st.GetKV(h.ctx, KVPRMergePast(two.ID)); ok {
		t.Error("the record of the merged PR stays")
	}
	if _, ok, _ := h.st.GetKV(h.ctx, KVPRMergePast(three.ID)); !ok {
		t.Error("the record of the open PR went")
	}
}

// The look's idle verdict says the merge is yours only where the merge
// judge does, over the facts the poll read off the tick: an approved PR
// whose merge GitHub marks BLOCKED idles with the judge's words while
// GitHub says you cannot merge past the block, and its merge is yours, past
// the block, once magnum read at the head that you can.
func TestTheLooksIdleVerdictFollowsTheMergeJudge(t *testing.T) {
	for _, c := range []struct {
		can  bool
		want string
	}{
		{false, "nothing open at a1a1a1a · " + waits.BlockedWhy},
		{true, "nothing open at a1a1a1a · approved, merge is yours: " + waits.MergePastWhy},
	} {
		m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": c.can}}
		h, _ := openHarness(t, findings(map[string]int{}, "COMMENTED"), withMergeReads(m))
		h.openOwn(blockedPR(2, fixHead))
		h.tick() // reviewed clean; the merge's facts read off the tick
		h.e.mergeWG.Wait()
		h.pastSettle()
		h.tick()
		h.wantOpen(OpenIdle, c.want)
	}
}

// The merge judge reads the required checks magnum's CI wait reads (the
// review of df217837, P3-1): GitHub's list for the base, from its rulesets
// or else its classic branch protection (the required-checks record),
// without what ignore_checks names. A required check you ignore never makes
// an approved PR wait on CI, and the onset counts from the checks that
// still count; a required check of that list that failed makes it wait on
// CI, whatever the rulesets' own rules say (here they require no check).
func TestTheJudgeReadsTheRequiredChecksMagnumsCIWaitReads(t *testing.T) {
	failed := time.Date(2026, 10, 5, 9, 30, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		ignore []string
		owed   []string
		passed time.Time
	}{
		"a required check you ignore": {[]string{"ThirdParty"}, nil, completionCheck(github.CheckPassed).At},
		"a required check that failed": {nil, []string{"ThirdParty"}, time.Time{}},
	} {
		m := &mergeReads{rules: map[string]github.BranchRules{"main": {Approvals: 1}}, can: map[string]bool{"zhuravel": true}}
		h := newHarness(t, withMergeReads(m), func(h *harness) { h.cfg.Watches[0].IgnoreChecks = c.ignore })
		h.gh.required = map[string][]string{"talkable/talkable": {"Completion", "ThirdParty"}} // GitHub's list: the classic protection's
		spec := blockedPR(2, "b1")
		spec.checks = append(spec.checks, github.Check{Name: "ThirdParty", State: github.CheckFailed, At: failed})
		h.open(spec)
		h.startup()
		h.tick()
		f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.CI.Owed, c.owed) || !f.CI.PassedAt.Equal(c.passed) {
			t.Errorf("%s: the required CI %+v, want owed %q, passed at %v", name, f.CI, c.owed, c.passed)
		}
		if v := waits.JudgeMerge(f, h.clock.Now()); (v.Class == waits.ChecksOwed) != (c.owed != nil) {
			t.Errorf("%s: the judge says %s %q", name, v.Class, v.Why)
		}
	}
}
