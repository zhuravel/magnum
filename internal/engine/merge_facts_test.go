package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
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
	hang     bool // the rules read waits for its context to end
	pastHang bool // the merge-past read waits for its context to end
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

func (c mergeClient) BranchRules(ctx context.Context, owner, repo, branch string) (github.BranchRules, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.calls = append(c.m.calls, fmt.Sprintf("rules %s %s/%s@%s", c.id, owner, repo, branch))
	if c.m.hang {
		<-ctx.Done()
		return github.BranchRules{}, fmt.Errorf("github rules: %w", ctx.Err())
	}
	if c.m.rulesErr != nil {
		return github.BranchRules{}, c.m.rulesErr
	}
	r, ok := c.m.rules[branch]
	if !ok {
		return github.BranchRules{}, nil
	}
	return r, nil
}

func (c mergeClient) CanMergeAsAdmin(ctx context.Context, _, _ string, number int) (bool, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.calls = append(c.m.calls, fmt.Sprintf("past %s #%d", c.id, number))
	if c.m.pastHang {
		<-ctx.Done()
		return false, fmt.Errorf("github merge as admin: %w", ctx.Err())
	}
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

// blockedPR is the operator's PR #n at head: approved, its required check
// green, and GitHub marking its merge blocked, as every approved PR of the
// probe read.
func blockedPR(n int, head string) prSpec {
	return prSpec{n: n, head: head, base: "main", author: "zhuravel", gate: &github.ReviewGate{Decision: "APPROVED"}, merge: "BLOCKED", ci: "SUCCESS",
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
// needs it: your own (the merge judge judges only yours and the factory's,
// which are yours too; a colleague's PR is theirs to merge), approved,
// every check the branch rules require passed at its head, and GitHub
// marking its merge blocked (no conflict). It is read through the
// operator's gh identity, never the App that polls, once per head, again
// after an hour, and at once for a new head.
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
	colleagues := blockedPR(9, "i1")
	colleagues.author = "alice"
	h.open(blockedPR(2, "b1"), pending, review, clean, dirty, missing, stacked, colleagues)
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
	for _, n := range []int{3, 4, 5, 6, 7, 8, 9} {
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
	h.open(moved, pending, review, clean, dirty, missing, stacked, colleagues)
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

// count is how many of the reads m saw start with prefix ("rules ",
// "past ").
func (m *mergeReads) count(prefix string) int {
	return len(slices.DeleteFunc(m.seen(), func(c string) bool { return !strings.HasPrefix(c, prefix) }))
}

// fail makes the next reads of the rules and of the merge past fail with
// rules and past (nil: they work again).
func (m *mergeReads) fail(rules, past error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rulesErr, m.canErr = rules, past
}

// The first rules read that fails leaves none, and the merge past is not
// read before rules were read.
func TestAFailedFirstRulesReadLeavesNoRules(t *testing.T) {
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
}

// A read that fails is recorded as failed, never guessed (the review of
// df217837, P3-2). A failed merge-past read never replaces a good answer
// for the same head: the answer and its time stand beside the failure, so
// the merge stays yours past the block within the answer's bound. Only a
// head with no good answer reads as failed, with no can. The rules keep the
// last ones GitHub gave with their time. A failed read is tried again 5
// minutes later, not an hour, so one failure never lets the rules run out.
func TestAFailedReadKeepsTheGoodAnswerAndIsTriedAgainSoon(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	t0 := h.clock.Now()
	h.tick()
	h.advance(61 * time.Minute)
	m.fail(errors.New("github rules: HTTP 502"), errors.New("github merge as admin: HTTP 502"))
	t1 := h.clock.Now()
	h.tick()
	p, ok := h.mergePast(2)
	if !ok || p.Head != "b1" || !p.Can || !p.At.Equal(t0) || !p.TriedAt.Equal(t1) || p.Err == "" {
		t.Fatalf("merge past = %+v %v, want the good answer of %s kept beside the failure at %s", p, ok, t0, t1)
	}
	r, _ := h.repoRules()
	if !r.ReadAt.Equal(t0) || !r.TriedAt.Equal(t1) || r.Err == "" || r.Rules.Approvals != 1 {
		t.Fatalf("rules = %+v, want the rules of %s kept beside the failure", r, t0)
	}
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
	if err != nil {
		t.Fatal(err)
	}
	if v := waits.JudgeMerge(f, h.clock.Now()); v.Class != waits.MergePast {
		t.Errorf("after one failed read the judge says %s %q, want the merge past the block", v.Class, v.Why)
	}
	rules, past := m.count("rules "), m.count("past ")
	h.advance(time.Minute)
	h.tick()
	if m.count("rules ") != rules || m.count("past ") != past {
		t.Errorf("a failed read tried again within 5 minutes: %v", m.seen())
	}
	h.advance(5 * time.Minute)
	h.tick()
	if m.count("rules ") != rules+1 || m.count("past ") != past+1 {
		t.Errorf("a failed read not tried again after 5 minutes: %v", m.seen())
	}
	h.advance(time.Minute)
	moved := blockedPR(2, "b2")
	moved.updated = h.clock.Now()
	h.open(moved)
	h.tick()
	if p, _ := h.mergePast(2); p.Head != "b2" || p.Can || !p.At.IsZero() || p.Err == "" || !p.TriedAt.Equal(h.clock.Now()) {
		t.Errorf("merge past = %+v, want a failed read of b2, which has no good answer", p)
	}
}

// A pass whose own time limit cuts a read short is a failed read, not the
// daemon stopping (P3-2): it is recorded and tried again 5 minutes later,
// never at every poll.
func TestAReadThatTimesOutBacksOffLikeAFailedRead(t *testing.T) {
	storetest.Serial(t) // swaps mergeReadTimeout
	defer func(d time.Duration) { mergeReadTimeout = d }(mergeReadTimeout)
	mergeReadTimeout = 50 * time.Millisecond
	m := &mergeReads{hang: true}
	h := newHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	t0 := h.clock.Now()
	h.tick()
	if r, ok := h.repoRules(); !ok || !r.TriedAt.Equal(t0) || r.Err == "" {
		t.Fatalf("record = %+v %v, want the timeout recorded as a failed read at %s", r, ok, t0)
	}
	h.advance(30 * time.Second)
	h.tick()
	if n := m.count("rules "); n != 1 {
		t.Errorf("rules read %d times within 5 minutes of a timeout: %v", n, m.seen())
	}
	h.advance(5 * time.Minute)
	h.tick()
	if n := m.count("rules "); n != 2 {
		t.Errorf("rules read %d times 5 minutes after a timeout, want 2: %v", n, m.seen())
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
		"a required check you ignore":  {[]string{"ThirdParty"}, nil, completionCheck(github.CheckPassed).At},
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

// A later comment never hides an approval (the review of df217837, P3-5):
// the judge takes each reviewer's latest approval or changes request among
// those with write access, which GitHub's review decision counts
// (latestOpinionatedReviews, writersOnly), with when it was submitted;
// latestReviews, where a later COMMENTED review replaces an approval, no
// longer gives the approvals. Under a last-push rule, alice approved an
// older commit and rev-ann approved the head, then replied in a thread: the
// merge needs no new approval, and asks no one again.
func TestALaterCommentNeverHidesAnApproval(t *testing.T) {
	m := &mergeReads{rules: map[string]github.BranchRules{"main": {Approvals: 1, LastPushApproval: true}}, can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	now := h.clock.Now()
	older, approved, commented := now.Add(-5*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour)
	spec := blockedPR(2, "b1")
	spec.gate = &github.ReviewGate{Decision: "APPROVED", Complete: true, Opinions: []github.LatestReview{
		{State: "APPROVED", AuthorLogin: "alice", AuthorType: "User", CommitOid: "b0", SubmittedAt: older},
		{State: "APPROVED", AuthorLogin: "rev-ann", AuthorType: "User", CommitOid: "b1", SubmittedAt: approved}}}
	spec.reviews = []github.LatestReview{
		{State: "APPROVED", AuthorLogin: "alice", AuthorType: "User", CommitOid: "b0", SubmittedAt: older},
		{State: "COMMENTED", AuthorLogin: "rev-ann", AuthorType: "User", CommitOid: "b1", SubmittedAt: commented}}
	h.open(spec)
	h.startup()
	h.tick()
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(f.Approvals, func(a waits.Approval) bool { return a.Login == "rev-ann" && a.Commit == "b1" && a.At.Equal(approved) }) {
		t.Errorf("approvals %+v, want rev-ann's of b1 at %s", f.Approvals, approved)
	}
	if v := waits.JudgeMerge(f, now); v.Class == waits.NewApproval || v.Login != "" {
		t.Errorf("the judge says %s %q, asking %q again", v.Class, v.Why, v.Login)
	}
}

// A stacked PR, into another base than the default branch whose rules
// magnum reads, is never judged by the default branch's rules (the review
// of df217837, P3-9: the mutant without the base check of the rules
// survived every test): its facts hold no rules, name its base as one
// magnum reads no rules of (P3-7), and the judge says nothing of a merge
// past the block, which those rules would decide.
func TestAStackedPRIsNotJudgedByTheDefaultBranchsRules(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	stacked := blockedPR(2, "b1")
	stacked.base = "feature-x"
	h.open(stacked)
	h.startup()
	h.tick()
	if r, ok := h.repoRules(); !ok || r.Branch != "main" || r.ReadAt.IsZero() {
		t.Fatalf("rules record %+v %v, want main's read", r, ok)
	}
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
	if err != nil {
		t.Fatal(err)
	}
	if f.Rules != nil || !f.RulesReadAt.IsZero() || f.OtherBase != "feature-x" {
		t.Errorf("facts: rules %+v read at %v, other base %q; want no rules and the other base feature-x", f.Rules, f.RulesReadAt, f.OtherBase)
	}
	v := waits.JudgeMerge(f, h.clock.Now())
	if want := []string{"magnum reads no branch rules of the base feature-x"}; v.Class != waits.BlockedUnknown || !slices.Equal(v.Facts, want) {
		t.Errorf("the judge says %s %q, want %s %q", v.Class, v.Facts, waits.BlockedUnknown, want)
	}
}

// The merge facts name the head GitHub's merge state was read at (the
// last read of the PR's checks), and the judge takes another head's state
// as unknown (the review of df217837, P3-6): a CLEAN read before the last
// push never says the merge is yours at the new head.
func TestTheMergeStateOfAnOlderHeadIsUnknown(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	spec := blockedPR(2, "b1")
	spec.merge = "CLEAN"
	h.open(spec)
	h.startup()
	h.tick()
	pr := h.pr(2)
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", pr)
	if err != nil {
		t.Fatal(err)
	}
	if f.MergeState != "CLEAN" || f.MergeStateHead != "b1" || waits.JudgeMerge(f, h.clock.Now()).Class != waits.MergeYours {
		t.Fatalf("at the head: state %q at %q, want CLEAN at b1, a merge GitHub allows", f.MergeState, f.MergeStateHead)
	}
	ci := *pr.CI
	ci.SHA = "b0" // the checks, and the merge state with them, were last read before the push to b1
	pr.CI = &ci
	if f, err = ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", pr); err != nil {
		t.Fatal(err)
	}
	if v := waits.JudgeMerge(f, h.clock.Now()); f.MergeStateHead != "b0" || v.Class != waits.BlockedUnknown {
		t.Errorf("an older head's state: read at %q, the judge says %s %q", f.MergeStateHead, v.Class, v.Why)
	}
}

// A merge state GitHub was still computing is read again (the review of
// e920f9bc, P3-A). The poll reads a PR's Details again only when something
// on it moves, so your approved PR whose last read found UNKNOWN said
// "GitHub is still computing whether it can merge" for hours and never got
// its merge-past read, though GitHub computed BLOCKED a minute later. Now
// the poll reads such a PR's Details again 5 minutes after the read that
// found UNKNOWN, with nothing else moved, and the merge-past read follows:
// at most once per 5 minutes while GitHub still says UNKNOWN, and never
// for a colleague's PR, one GitHub's review decision does not approve or a
// draft, whose merge the judge does not leave to you either way (the
// review of 378e6cf0, P3-4: no test held the draft out).
func TestAMergeStateGitHubWasStillComputingIsReadAgainMinutesLater(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	t0 := h.clock.Now()
	unknown := func(n int, head string) prSpec {
		p := blockedPR(n, head)
		p.merge, p.updated = "UNKNOWN", t0
		return p
	}
	computed, still, colleagues, review, drafted := unknown(2, "b1"), unknown(5, "e1"), unknown(3, "c1"), unknown(4, "d1"), unknown(6, "f1")
	colleagues.author = "alice"
	review.gate = &github.ReviewGate{Decision: "REVIEW_REQUIRED"}
	drafted.draft = true
	h.open(computed, still, colleagues, review, drafted)
	h.startup()
	h.tick()
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
	if err != nil {
		t.Fatal(err)
	}
	if v := waits.JudgeMerge(f, h.clock.Now()); v.Why != waits.UnknownWhy {
		t.Fatalf("after the read that found UNKNOWN the judge says %s %q, want %q", v.Class, v.Why, waits.UnknownWhy)
	}
	if pr := h.pr(6); !pr.IsDraft || pr.CI == nil || pr.CI.Merge != "UNKNOWN" || pr.CI.SHA != "f1" {
		t.Fatalf("#6: draft %v, CI %+v; want a draft whose merge state was read UNKNOWN at f1", pr.IsDraft, pr.CI)
	}
	before := map[int]int{2: h.detailsReads(2), 3: h.detailsReads(3), 4: h.detailsReads(4), 5: h.detailsReads(5), 6: h.detailsReads(6)}
	computed.merge, colleagues.merge, review.merge, drafted.merge = "BLOCKED", "BLOCKED", "BLOCKED", "BLOCKED" // GitHub computed it; nothing else moved
	h.open(computed, still, colleagues, review, drafted)
	h.advance(time.Minute)
	h.tick()
	for n, b := range before {
		if got := h.detailsReads(n); got != b {
			t.Errorf("#%d: %d Details reads a minute after UNKNOWN, want none yet", n, got-b)
		}
	}
	h.advance(4 * time.Minute)
	h.tick()
	for n, want := range map[int]int{2: 1, 5: 1, 3: 0, 4: 0, 6: 0} {
		if got := h.detailsReads(n) - before[n]; got != want {
			t.Errorf("#%d: %d Details reads 5 minutes after UNKNOWN, want %d", n, got, want)
		}
	}
	if pr := h.pr(2); pr.CI == nil || pr.CI.Merge != "BLOCKED" {
		t.Fatalf("#2's merge state %+v, want BLOCKED read again", pr.CI)
	}
	if p, ok := h.mergePast(2); !ok || p.Head != "b1" || !p.Can {
		t.Fatalf("#2's merge past %+v %v, want read once GitHub computed BLOCKED", p, ok)
	}
	if f, err = ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2)); err != nil {
		t.Fatal(err)
	}
	if v := waits.JudgeMerge(f, h.clock.Now()); v.Class != waits.MergePast {
		t.Errorf("once read again the judge says %s %q, want the merge past the block", v.Class, v.Why)
	}
	h.advance(time.Minute)
	h.tick()
	if got := h.detailsReads(5) - before[5]; got != 1 {
		t.Errorf("#5, still UNKNOWN: %d Details reads 6 minutes after, want 1 (one per 5 minutes)", got)
	}
	h.advance(4 * time.Minute)
	h.tick()
	if got := h.detailsReads(5) - before[5]; got != 2 {
		t.Errorf("#5, still UNKNOWN: %d Details reads 10 minutes after, want 2", got)
	}
	if got := h.detailsReads(2) - before[2]; got != 1 {
		t.Errorf("#2, BLOCKED: %d Details reads, want only the one that found it computed", got)
	}
}

// A review gate an earlier build read has approvals with no time (the review
// of e920f9bc, P3-B: the gate's submittedAt is read from 2026-12-04 on), and
// nothing reads a PR's Details again until it moves: WAITED counted from
// the CI pass or magnum's review, and the newest approval was the first in
// GitHub's order, so a last-push rule asked the older approver again. Such
// an approval takes its time from GitHub's latest reviews, where the same
// login approved the same commit. Where a later comment replaced it there,
// it stays without a time, never the comment's.
func TestAnApprovalOfAnOlderGateTakesItsTimeFromTheLatestReviews(t *testing.T) {
	m := &mergeReads{rules: map[string]github.BranchRules{"main": {Approvals: 1, LastPushApproval: true}}, can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	now := h.clock.Now()
	older, newer, commented := now.Add(-5*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour)
	spec := blockedPR(2, "b2")
	spec.gate = &github.ReviewGate{Decision: "APPROVED", Complete: true, Opinions: []github.LatestReview{ // no submittedAt: an earlier build's read
		{State: "APPROVED", AuthorLogin: "alice", AuthorType: "User", CommitOid: "b0"},
		{State: "APPROVED", AuthorLogin: "rev-ann", AuthorType: "User", CommitOid: "b1"},
		{State: "APPROVED", AuthorLogin: "bob", AuthorType: "User", CommitOid: "b1"}}}
	spec.reviews = []github.LatestReview{
		{State: "APPROVED", AuthorLogin: "alice", AuthorType: "User", CommitOid: "b0", SubmittedAt: older},
		{State: "APPROVED", AuthorLogin: "rev-ann", AuthorType: "User", CommitOid: "b1", SubmittedAt: newer},
		{State: "COMMENTED", AuthorLogin: "bob", AuthorType: "User", CommitOid: "b1", SubmittedAt: commented}}
	h.open(spec)
	h.startup()
	h.tick()
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
	if err != nil {
		t.Fatal(err)
	}
	want := []waits.Approval{{Login: "alice", Commit: "b0", At: older}, {Login: "rev-ann", Commit: "b1", At: newer}, {Login: "bob", Commit: "b1"}}
	if !slices.EqualFunc(f.Approvals, want, func(a, b waits.Approval) bool { return a.Login == b.Login && a.Commit == b.Commit && a.At.Equal(b.At) }) {
		t.Errorf("approvals %+v, want %+v", f.Approvals, want)
	}
	if v := waits.JudgeMerge(f, now); v.Class != waits.NewApproval || v.Login != "rev-ann" {
		t.Errorf("the judge says %s %q, asking %q; want a new approval from rev-ann, the newest approver", v.Class, v.Why, v.Login)
	}
}

// A merge-past read that the pass's 2-minute limit cuts short is a failed
// read, as the rules read is (the review of e920f9bc, P3-C: only the rules
// read hung in TestAReadThatTimesOutBacksOffLikeAFailedRead, so testing the
// stop on the pass's context survived for this read): it is recorded with
// its try and why, and tried again 5 minutes later, never at every poll.
func TestAMergePastReadThatTimesOutBacksOffLikeAFailedRead(t *testing.T) {
	storetest.Serial(t) // swaps mergeReadTimeout
	defer func(d time.Duration) { mergeReadTimeout = d }(mergeReadTimeout)
	mergeReadTimeout = 50 * time.Millisecond
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}, pastHang: true}
	h := newHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	t0 := h.clock.Now()
	h.tick()
	if p, ok := h.mergePast(2); !ok || !p.TriedAt.Equal(t0) || p.Err == "" || p.Can || !p.At.IsZero() {
		t.Fatalf("record = %+v %v, want the timeout recorded as a failed read at %s", p, ok, t0)
	}
	h.advance(30 * time.Second)
	h.tick()
	if n := m.count("past "); n != 1 {
		t.Errorf("the merge past read %d times within 5 minutes of a timeout: %v", n, m.seen())
	}
	h.advance(5 * time.Minute)
	h.tick()
	if n := m.count("past "); n != 2 {
		t.Errorf("the merge past read %d times 5 minutes after a timeout, want 2: %v", n, m.seen())
	}
}

// A rules read that never worked says so with its time (the review of
// e920f9bc, P3-D): "magnum has not read the branch rules yet" was the
// facts' word for a read magnum keeps trying and that keeps failing.
func TestARulesReadThatNeverWorkedSaysItFailed(t *testing.T) {
	m := &mergeReads{rulesErr: errors.New("github rules: HTTP 502"), can: map[string]bool{"zhuravel": true}}
	h := newHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	t0 := h.clock.Now()
	h.tick()
	f, err := ReadMergeFacts(h.ctx, h.st, h.cfg, "talkable/talkable", h.pr(2))
	if err != nil {
		t.Fatal(err)
	}
	if f.Rules != nil || !f.RulesFailedAt.Equal(t0) {
		t.Fatalf("facts: rules %+v, failed at %v; want no rules and the failed read at %s", f.Rules, f.RulesFailedAt, t0)
	}
	v := waits.JudgeMerge(f, h.clock.Now())
	if slices.Contains(v.Facts, "magnum has not read the branch rules yet") ||
		!slices.ContainsFunc(v.Facts, func(s string) bool { return strings.HasPrefix(s, "magnum's read of the branch rules failed at ") }) {
		t.Errorf("the judge's facts %q, want the failed read of the rules", v.Facts)
	}
}

// A merge-past read that keeps failing is logged once while its cause
// stays (the review of e920f9bc, P3-D: it was logged at Info at every try,
// every 5 minutes per PR), and again once it worked and failed anew, as
// the rules read is.
func TestAFailingMergePastReadIsLoggedOncePerFailure(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}, canErr: errors.New("github merge as admin: HTTP 502")}
	h, buf := quietHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	logged := func() int {
		return strings.Count(buf.String(), "whether you can merge past GitHub's block cannot be read")
	}
	h.tick()
	for range 3 {
		h.advance(5 * time.Minute)
		h.tick()
	}
	if n := m.count("past "); n != 4 {
		t.Fatalf("%d merge-past reads, want 4 (one per 5 minutes)", n)
	}
	if n := logged(); n != 1 {
		t.Errorf("%d log lines for 4 failed reads with one cause, want 1", n)
	}
	m.fail(nil, nil)
	h.advance(61 * time.Minute)
	h.tick()
	m.fail(nil, errors.New("github merge as admin: HTTP 502"))
	h.advance(61 * time.Minute)
	h.tick()
	if n := logged(); n != 2 {
		t.Errorf("%d log lines after a read that worked and a new failure, want 2", n)
	}
}

// The cause of a failing merge-past read last logged goes with the PR's
// record when the sweep drops it (the review of 378e6cf0, P3-4: no test
// held it), so a PR reopened later logs the same failure again, once.
func TestTheLoggedCauseOfAMergePastReadGoesWithItsRecord(t *testing.T) {
	m := &mergeReads{rules: probeRules(), can: map[string]bool{"zhuravel": true}, canErr: errors.New("github merge as admin: HTTP 502")}
	h, buf := quietHarness(t, withMergeReads(m))
	h.open(blockedPR(2, "b1"))
	h.startup()
	logged := func() int {
		return strings.Count(buf.String(), "whether you can merge past GitHub's block cannot be read")
	}
	h.tick()
	if n := logged(); n != 1 {
		t.Fatalf("%d log lines for the first failed read, want 1", n)
	}
	id := h.pr(2).ID
	h.closeOnGitHub(2, "CLOSED")
	h.e.sweepMergePasts(h.ctx)
	if _, ok, _ := h.st.GetKV(h.ctx, KVPRMergePast(id)); ok {
		t.Fatal("the record of the closed PR stays")
	}
	delete(h.gh.closed, 2)
	h.open(blockedPR(2, "b1"))
	h.advance(time.Minute)
	h.tick()
	if n := m.count("past "); n != 2 {
		t.Fatalf("%d merge-past reads, want 2: before the close and after the reopen", n)
	}
	if n := logged(); n != 2 {
		t.Errorf("%d log lines after the reopened PR's read failed with the same cause, want 2", n)
	}
}
