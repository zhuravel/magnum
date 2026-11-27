package engine

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The review's line for each class fixed for the head, as alice (the
// status comment's words: heldText), and with no login: personWorkflows of
// a list that changes .github/workflows/ci.yml, personAgentConfig of one
// that changes app/AGENTS.md, and the class's words alone
// (person*Class: heldText with no files).
const (
	aliceTooManyFiles = "Not approved as alice: the PR changes more files than Magnum can check, so alice must review and approve it in person."
	aliceSettings     = "Not approved as alice: the PR changes `.claude/settings.json` (instructions or configuration for AI review agents), " +
		"so alice must review and approve it in person."
	personWorkflows    = "Not approved: the PR changes `.github/workflows/ci.yml` (its own CI workflows), so a person must review and approve it."
	personAgentConfig  = "Not approved: the PR changes `app/AGENTS.md` (instructions for AI review agents), so a person must review and approve it."
	personTooManyFiles = "Not approved: the PR changes more files than Magnum can check, so a person must review and approve it."

	personWorkflowsClass   = "Not approved: the PR changes its own CI workflows or actions, so a person must review and approve it."
	personAgentConfigClass = "Not approved: the PR changes the instructions or configuration of the AI review agents, so a person must " +
		"review and approve it."
)

// annsPR is PR #2 as spec, authored by rev-ann.
func annsPR(spec prSpec) prSpec {
	spec.n, spec.author = 2, "rev-ann"
	return spec
}

// reviewedAnn opens rev-ann's PR #2 (annsPR) after a first sync, ticks
// until magnum's review of its head posted, and twice more, so the status
// comment shows what auto-approval decided at the round's end.
func (h *harness) reviewedAnn(spec prSpec) {
	h.t.Helper()
	h.reviewedPR2(annsPR(spec))
}

// reviewedPR2 is reviewedAnn of PR #2 as spec, whoever authored it.
func (h *harness) reviewedPR2(spec prSpec) {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, spec)
	h.tick()
	h.reviewTo(2, spec.head)
	h.flush()
	h.flush()
}

// forcedAnn is reviewedAnn with the round forced (magnum review), as on a
// PR its watch would not review on its own (forcedReviewFor's steps).
func (h *harness) forcedAnn(spec prSpec) {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, annsPR(spec))
	h.tick()
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.holdRounds()
	before := len(h.rd.all())
	if err := h.e.Tick(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	h.awaitRound(before)
	h.advance(2 * time.Minute)
	if err := h.e.Tick(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	h.releaseRound()
	h.reviewTo(2, spec.head)
	h.flush()
	h.flush()
}

// lastRound is the input of the latest round magnum ran.
func (h *harness) lastRound() pipeline.RoundInput {
	h.t.Helper()
	ins := h.rd.all()
	if len(ins) == 0 {
		h.t.Fatal("no round ran")
	}
	return ins[len(ins)-1]
}

// lastSummary is PR #2's last posted review as the status comment reads
// it (store.LastReviewSummaries).
func (h *harness) lastSummary() store.ReviewSummary {
	h.t.Helper()
	sums, err := h.st.LastReviewSummaries(h.ctx, []int64{h.pr(2).ID})
	if err != nil {
		h.t.Fatal(err)
	}
	sum, ok := sums[h.pr(2).ID]
	if !ok {
		h.t.Fatal("#2 has no posted review")
	}
	return sum
}

// bodyLine is the line the pipeline writes under the verdict of PR #2's
// last review, posted as a comment: its round's ApprovalLine of the
// review's head and its judge's result; "" for a round without one.
func (h *harness) bodyLine() string {
	h.t.Helper()
	in, sum := h.lastRound(), h.lastSummary()
	if sum.Event != "COMMENTED" {
		h.t.Fatalf("#2's last review is a %s, want a comment", sum.Event)
	}
	if in.ApprovalLine == nil {
		return ""
	}
	return in.ApprovalLine(sum.SHA, sum)
}

// approvalLineNow is the line under the posted line of PR #2's status
// comment ("" for none).
func (h *harness) approvalLineNow() string {
	h.t.Helper()
	lines := h.statusLines()
	if len(lines) < 2 {
		return ""
	}
	return lines[1]
}

// resultSummary is the summary of a judge's result (store.ParseReviewResult),
// for head.
func resultSummary(t *testing.T, head string, result map[string]any) store.ReviewSummary {
	t.Helper()
	b, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	sum := store.ReviewSummary{SHA: head}
	if !store.ParseReviewResult(b, &sum) {
		t.Fatalf("result %s does not parse", b)
	}
	return sum
}

// Every class of refusal says its own words on the status comment, as it
// did (publicText), and the review's body carries a line for the three
// classes fixed for the head alone, in the status comment's very words:
// one function gives both. The checks, a reviewer who did not finish, a
// stop and a failed post change after the post and stay on the status
// comment; a file list magnum cannot read says nothing on either.
func TestEveryRefusalClassOnBothSurfaces(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name         string
		spec         prSpec
		before       func(*harness, *autoPlan)
		after        func(*harness)
		status, body string
	}{
		{name: "workflows", spec: prSpec{head: "b1", files: aliceWorkflowFiles}, status: aliceWorkflows, body: aliceWorkflows},
		{name: "agent_config", spec: prSpec{head: "b1", files: []string{"app/models/order.rb", ".claude/settings.json"}},
			status: aliceSettings, body: aliceSettings},
		{name: "too_many_files", spec: prSpec{head: "b1", files: []string{"app/models/order.rb"}, filesTruncated: true},
			status: aliceTooManyFiles, body: aliceTooManyFiles},
		{name: "unheard", spec: prSpec{head: "b1"}, before: func(_ *harness, plan *autoPlan) {
			plan.set(2, autoRound{findings: map[string]int{}, verdict: store.VerdictClean, line: "No problems found. LGTM :shipit:",
				missing: []pipeline.MissingReport{{Role: "codex-review", Status: pipeline.ReportBusy}}})
		}, status: aliceUnheard},
		{name: "ci_runs", spec: prSpec{head: "b1", ci: "PENDING"}, status: aliceCIRuns},
		{name: "ci_fails", spec: prSpec{head: "b1", ci: "FAILURE"}, status: aliceCIFails},
		{name: "stopped", spec: prSpec{head: "b1"}, before: func(h *harness, _ *autoPlan) {
			h.gh.addReview(2, github.Review{DatabaseID: 40, State: "CHANGES_REQUESTED", AuthorLogin: "alice", AuthorType: "User",
				Body: "Not this way.", CommitOid: "b1", SubmittedAt: h.clock.Now(), URL: prURL2 + "#pullrequestreview-40"})
		}, after: func(h *harness) { h.flush() }, status: aliceStopped},
		{name: "post_failed", spec: prSpec{head: "b1"}, before: func(h *harness, _ *autoPlan) {
			h.gh.createErr = fmt.Errorf("post: %w", github.ErrForbidden)
		}, status: alicePostFailed},
		{name: "a file list magnum cannot read", spec: prSpec{head: "b1"}, before: func(h *harness, _ *autoPlan) { h.gh.defaultFiles = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, plan := newAutoHarness(t, approvesAsAlice)
			if tc.before != nil {
				tc.before(h, plan)
			}
			h.reviewedAnn(tc.spec)
			if tc.after != nil {
				tc.after(h)
			}
			if got := h.approvalLineNow(); got != tc.status {
				t.Fatalf("status comment's line = %q, want %q", got, tc.status)
			}
			if got := h.bodyLine(); got != tc.body {
				t.Fatalf("review's line = %q, want %q", got, tc.body)
			}
			if tc.body != "" && h.bodyLine() != h.approvalLineNow() {
				t.Fatalf("review's line %q, status comment's %q: want one function's words", h.bodyLine(), h.approvalLineNow())
			}
		})
	}
}

// The words of the review's line: the status comment's own as a login,
// "a person" with none, never an @; nothing for a class that can change
// after the review posts, nor for a refusal without a class.
func TestTheReviewsLineHasWordsOnlyForTheClassesFixedForTheHead(t *testing.T) {
	person := map[publicRefusal]string{publicWorkflows: personWorkflowsClass, publicAgentConfig: personAgentConfigClass,
		publicTooManyFiles: personTooManyFiles}
	for _, p := range []publicRefusal{publicWorkflows, publicAgentConfig, publicTooManyFiles, publicUnheard, publicCIRuns, publicCIFails,
		publicStopped, publicPostFailed, ""} {
		want := ""
		if refusesForGood(p) {
			want = publicText(p, "alice")
		}
		if got := reviewApprovalText(p, nil, "alice"); got != want {
			t.Errorf("%q as alice: %q, want %q", p, got, want)
		}
		if got := reviewApprovalText(p, nil, ""); got != person[p] || strings.Contains(got, "@") {
			t.Errorf("%q with no login: %q, want %q", p, got, person[p])
		}
	}
	for _, p := range []publicRefusal{publicWorkflows, publicAgentConfig, publicTooManyFiles} {
		if reviewApprovalText(p, nil, "alice") == "" {
			t.Errorf("%q has no words", p)
		}
	}
}

// A posting identity that approves a clean review, on a watch that
// approves the repository's PRs as alice: the gates turn the judge's
// APPROVE into a comment, and its review says who must approve, as alice,
// in the status comment's words.
func TestACleanReviewByAnApprovingIdentitySaysWhoMustApprove(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice, func(h *harness) { h.cfg.IdentityByName("talkable-app").NoFindingsEvent = "APPROVE" })
	h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
	if in := h.lastRound(); in.NoApproval != workflowsShort {
		t.Fatalf("no approval %q, want the gate's", in.NoApproval)
	}
	if got := h.bodyLine(); got != aliceWorkflows {
		t.Fatalf("review's line = %q, want %q", got, aliceWorkflows)
	}
}

// An identity that comments on a clean review, on a watch that approves
// the repository's PRs as alice: no gate turned an APPROVE into a comment
// (no NoApproval), yet alice's approval is held back, and the review says
// so, as the status comment does.
func TestACommentingIdentityOnAWatchThatApprovesSaysWhoMustApprove(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
	if in := h.lastRound(); in.NoApproval != "" {
		t.Fatalf("no approval %q, want none: the identity comments anyway", in.NoApproval)
	}
	if got := h.bodyLine(); got != aliceWorkflows {
		t.Fatalf("review's line = %q, want %q", got, aliceWorkflows)
	}
}

// With no login to approve as, a judge whose APPROVE the gates refused
// says that a person must approve, in the same clause; only a clean
// verdict, the one its APPROVE would have posted, says it.
func TestWithoutALoginTheReviewSaysAPersonMustApprove(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		spec  prSpec
		words string
		want  string
	}{
		{"workflows", prSpec{files: []string{".github/workflows/ci.yml"}}, workflowsShort, personWorkflows},
		{"agent_config", prSpec{files: []string{"app/AGENTS.md"}}, agentConfigShort, personAgentConfig},
		{"too_many_files", prSpec{files: []string{"app/models/order.rb"}, filesTruncated: true}, filesUnknownShort, personTooManyFiles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := judgeApprovesHarness(t)
			spec := tc.spec
			spec.n, spec.head = 2, "b1"
			in := roundOf(t, h, spec, false)
			if in.NoApproval != tc.words || in.ApprovalLine == nil {
				t.Fatalf("no approval %q, line %v: want the gate's words and a line", in.NoApproval, in.ApprovalLine != nil)
			}
			clean := resultSummary(t, "b1", map[string]any{"verdict": store.VerdictClean, "findings": map[string]int{}})
			if got := in.ApprovalLine("b1", clean); got != tc.want {
				t.Fatalf("review's line = %q, want %q", got, tc.want)
			}
			p3 := resultSummary(t, "b1", map[string]any{"verdict": store.VerdictNonBlocking, "findings": map[string]int{"P3": 1}})
			if got := in.ApprovalLine("b1", p3); got != "" {
				t.Fatalf("a review with a P3 says %q: its event was never the APPROVE", got)
			}
		})
	}
}

// As a login, the review says it when it leaves nothing to fix, as the
// status comment counts it: a review with only P3s, or only
// simplifications, which auto-approval approves, says it; a P2 found, an
// earlier P2 still open, a blocking review and a result that cannot tell
// do not; nor does a review of another head (a round that restarted on a
// newer one).
func TestAsALoginTheReviewSaysItWhenItLeavesNothingToFix(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
	line := h.lastRound().ApprovalLine
	if line == nil {
		t.Fatal("no line for the round")
	}
	for _, tc := range []struct {
		name   string
		result map[string]any
		want   string
	}{
		{"clean", map[string]any{"verdict": store.VerdictClean, "findings": map[string]int{}}, aliceWorkflows},
		{"only P3s", map[string]any{"verdict": store.VerdictNonBlocking, "findings": map[string]int{"P3": 2}}, aliceWorkflows},
		{"only simplifications", map[string]any{"verdict": store.VerdictClean, "findings": map[string]int{},
			"candidates": map[string]any{"claude-simplify": map[string]int{"suggested": 2}}}, aliceWorkflows},
		{"an earlier P3 open", map[string]any{"verdict": store.VerdictNonBlocking, "findings": map[string]int{},
			"previous_findings": map[string]any{"open": map[string]int{"P3": 1}}}, aliceWorkflows},
		{"a P2 found", map[string]any{"verdict": store.VerdictNonBlocking, "findings": map[string]int{"P2": 1}}, ""},
		{"an earlier P2 still open", map[string]any{"verdict": store.VerdictNonBlocking, "findings": map[string]int{},
			"previous_findings": map[string]any{"open": map[string]int{"P2": 1}}}, ""},
		{"blocking", map[string]any{"verdict": store.VerdictBlocking, "findings": map[string]int{"P1": 1}}, ""},
		{"a result that cannot tell", map[string]any{"verdict": store.VerdictNonBlocking, "findings": map[string]int{},
			"previous_findings": map[string]any{"open": 1}}, ""},
	} {
		if got := line("b1", resultSummary(t, "b1", tc.result)); got != tc.want {
			t.Errorf("%s: review's line = %q, want %q", tc.name, got, tc.want)
		}
	}
	clean := resultSummary(t, "b2", map[string]any{"verdict": store.VerdictClean, "findings": map[string]int{}})
	if got := line("b2", clean); got != "" {
		t.Errorf("a review of b2 says %q: the line was decided for b1", got)
	}
}

// The author lists keep a PR from auto-approval silently, on both
// surfaces (the rule of 2026-10-16): a skip-listed author, and one outside
// auto_approve_authors.
func TestTheAuthorListsKeepTheReviewSilentToo(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		mod  func(*harness)
	}{
		{"auto_approve_skip_authors", func(h *harness) { h.cfg.Watches[0].AutoApproveSkipAuthors = []string{"rev-ann"} }},
		{"auto_approve_authors", func(h *harness) { h.cfg.Watches[0].AutoApproveAuthors = []string{"zhuravel"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, approvesAsAlice, tc.mod)
			h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
			h.wantNoApprovalLine()
			if got := h.bodyLine(); got != "" {
				t.Fatalf("review's line = %q, want none", got)
			}
		})
	}
}

// The watch's filters, a draft and a muted PR keep the review silent, as
// they keep the status comment: a forced round of a manual repository's
// PR, and the dispatch of a draft (on a watch that reviews drafts, so its
// filters let it through) or of a muted PR.
func TestTheFiltersADraftAndAMutedPRKeepTheReviewSilent(t *testing.T) {
	storetest.Parallel(t)
	t.Run("a manual repository's forced round", func(t *testing.T) {
		h, _ := newAutoHarness(t, approvesAsAlice, manualTalkable)
		h.forcedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
		h.wantNoApprovalLine()
		if got := h.bodyLine(); got != "" {
			t.Fatalf("review's line = %q, want none", got)
		}
	})
	t.Run("a draft or a muted PR", func(t *testing.T) {
		h, _ := newAutoHarness(t, approvesAsAlice, func(h *harness) { h.cfg.Watches[0].IncludeDrafts = new(true) })
		h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
		pr := h.pr(2)
		line := func(pr store.PR) string {
			job := &roundJob{pr: pr, repo: store.Repo{Owner: "talkable", Name: "talkable"}, kind: pipeline.KindRereview}
			text, _ := h.e.reviewApprovalLineDue(h.ctx, job, &roundSetup{kind: pipeline.KindRereview, target: "b1"}, false)
			return text
		}
		if got := line(pr); got != aliceWorkflows {
			t.Fatalf("the PR as it is: %q, want %q", got, aliceWorkflows)
		}
		draft := pr
		draft.IsDraft = true
		if got := line(draft); got != "" {
			t.Fatalf("a draft: %q, want none", got)
		}
		muted := pr
		muted.Muted = true
		if got := line(muted); got != "" {
			t.Fatalf("a muted PR: %q, want none", got)
		}
	})
}

// A list GitHub cut short is the judge prompt's "magnum cannot tell which
// files the PR changes", and too_many_files on the review: the line comes
// from the gate's class, never from the prompt's words.
func TestTooManyFilesReachesTheReviewThoughThePromptCannotTell(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice, func(h *harness) { h.cfg.IdentityByName("talkable-app").NoFindingsEvent = "APPROVE" })
	h.reviewedAnn(prSpec{head: "b1", files: []string{"app/models/order.rb"}, filesTruncated: true})
	if in := h.lastRound(); in.NoApproval != filesUnknownShort {
		t.Fatalf("no approval %q, want %q", in.NoApproval, filesUnknownShort)
	}
	if got := h.bodyLine(); got != aliceTooManyFiles {
		t.Fatalf("review's line = %q, want %q", got, aliceTooManyFiles)
	}
}

// A head the login approved on GitHub before the round keeps the review
// silent: "Not approved as alice" under a review of the head alice
// approved reads wrong. The status comment says why in the past tense
// (approvalLine's rule for a class the head's files fix), which a body
// posted once could not follow.
func TestAHeadTheLoginApprovedBeforeTheRoundKeepsTheReviewSilent(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles, reviews: []github.LatestReview{
		{State: "APPROVED", AuthorLogin: "alice", AuthorType: "User", CommitOid: "b1", SubmittedAt: h.clock.Now()}}})
	if !loginApproved(h.pr(2), "alice") {
		t.Fatal("GitHub's latest reviews of #2 hold no approval of b1 by alice")
	}
	h.wantApprovalLine("alice approved it in person: Magnum does not approve a PR that changes `.github/workflows/ci.yml` (its own CI " +
		"workflows).")
	if got := h.bodyLine(); got != "" {
		t.Fatalf("review's line = %q, want none: alice approved the head", got)
	}
}

// The login's own PR keeps the review silent, as it keeps the status
// comment (approvalLine's rule): alice, whom the watch approves the
// repository's PRs as, opened it. A valid configuration makes
// auto_approve_as an identity of kind gh, whose login SelfLogins counts as
// the operator's, so ownPR keeps such a PR silent first; here alice's
// identity is of another kind (the harness validates nothing), so that the
// login's own check alone decides.
func TestTheLoginsOwnPRKeepsTheReviewSilent(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice, func(h *harness) { h.cfg.IdentityByName("alice").Kind = "app" })
	h.reviewedPR2(prSpec{n: 2, head: "b1", author: "alice", files: aliceWorkflowFiles})
	if h.e.ownPR(h.pr(2)) {
		t.Fatal("alice's PR is the operator's own")
	}
	h.wantNoApprovalLine()
	if got := h.bodyLine(); got != "" {
		t.Fatalf("review's line = %q, want none: the PR is alice's own", got)
	}
}

// An approval of magnum's as the login that stands on the head as the
// registry has it (the operator's A, recorded as an automatic approval),
// which GitHub's latest reviews do not list yet, keeps the review silent,
// as it keeps the status comment (approvalStands): the line a round of the
// head decides at its dispatch is none while one is posted or stands, and
// back once it is withdrawn.
func TestAnApprovalThatStandsOnTheHeadKeepsTheReviewSilent(t *testing.T) {
	h, _ := newAutoHarness(t, approvesAsAlice)
	h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
	pr := h.pr(2)
	line := func() string {
		job := &roundJob{pr: pr, repo: store.Repo{Owner: "talkable", Name: "talkable"}, kind: pipeline.KindRereview}
		text, _ := h.e.reviewApprovalLineDue(h.ctx, job, &roundSetup{kind: pipeline.KindRereview, target: "b1"}, false)
		return text
	}
	if got := line(); got != aliceWorkflows {
		t.Fatalf("with no approval of magnum's: %q, want %q", got, aliceWorkflows)
	}
	if loginApproved(pr, "alice") {
		t.Fatal("GitHub's latest reviews list alice's approval of b1")
	}
	a, err := h.st.InsertAutoApproval(h.ctx, store.AutoApproval{PRID: pr.ID, RunID: "r-operator", HeadSHA: "b1", Identity: "alice",
		Login: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if got := line(); got != "" {
		t.Fatalf("an approval of b1 being posted: %q, want none", got)
	}
	if err := h.st.TransitionAutoApproval(h.ctx, a.ID, []string{store.AutoPosting}, store.AutoStanding, func(u *store.AutoApprovalUpdate) {
		u.Set("review_id", int64(7002))
	}); err != nil {
		t.Fatal(err)
	}
	if got := line(); got != "" {
		t.Fatalf("an approval of b1 that stands: %q, want none", got)
	}
	if err := h.st.TransitionAutoApproval(h.ctx, a.ID, []string{store.AutoStanding}, store.AutoDismissed, func(u *store.AutoApprovalUpdate) {
		u.Set("ended_by", store.AutoEndedOperator)
	}); err != nil {
		t.Fatal(err)
	}
	if got := line(); got != aliceWorkflows {
		t.Fatalf("once the approval is withdrawn: %q, want %q", got, aliceWorkflows)
	}
}

// A read of magnum's own approvals that fails keeps the review's line out,
// as a file list magnum cannot read does, with a warning: the review says
// nothing it cannot tell (approvalStandsOn). The line comes back once the
// read works.
func TestAFailedReadOfMagnumsApprovalsKeepsTheReviewSilent(t *testing.T) {
	var buf syncBuffer
	h, _ := newAutoHarness(t, approvesAsAlice, func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	h.reviewedAnn(prSpec{head: "b1", files: aliceWorkflowFiles})
	pr := h.pr(2)
	line := func() string {
		job := &roundJob{pr: pr, repo: store.Repo{Owner: "talkable", Name: "talkable"}, kind: pipeline.KindRereview}
		text, _ := h.e.reviewApprovalLineDue(h.ctx, job, &roundSetup{kind: pipeline.KindRereview, target: "b1"}, false)
		return text
	}
	if got := line(); got != aliceWorkflows {
		t.Fatalf("with the read working: %q, want %q", got, aliceWorkflows)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := h.st.DB().ExecContext(h.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	const warning = "read a PR's automatic approvals for its review's line"
	exec(`ALTER TABLE auto_approvals RENAME TO auto_approvals_away`) // the read fails
	if got := line(); got != "" {
		t.Fatalf("with the read failing: %q, want none", got)
	}
	if !strings.Contains(strings.Join(warnLines(&buf), "\n"), warning) {
		t.Fatalf("no warning of the failed read in:\n%s", strings.Join(warnLines(&buf), "\n"))
	}
	exec(`ALTER TABLE auto_approvals_away RENAME TO auto_approvals`)
	if got := line(); got != aliceWorkflows {
		t.Fatalf("once the read works again: %q, want %q", got, aliceWorkflows)
	}
}
