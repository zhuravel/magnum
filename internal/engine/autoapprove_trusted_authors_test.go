package engine

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// trustAlice has the talkable watch trust alice (the fake GitHub's default
// author) fully: auto_approve_trusted_authors lifts the files gate of
// auto-approval for her PRs. The list says "Alice": it matches any case.
func trustAlice(h *harness) { h.cfg.Watches[0].AutoApproveTrustedAuthors = []string{"Alice"} }

// openPRs opens next to the baseline #1, after the first sync, the PRs
// specs.
func (h *harness) openPRs(specs ...prSpec) {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(append([]prSpec{{n: 1, head: "base1"}}, specs...)...)
	h.tick()
}

// The operator trusts some authors fully: a clean review of a PR by an
// author auto_approve_trusted_authors lists is approved as the operator
// although it changes the review agents' instructions or hooks (an
// instruction file at any depth, a skill, a hook, what a link of the head
// leads to) or its own workflows or actions, and although magnum cannot
// tell whether it does (a list GitHub cut short, no list), which the files
// gate asks only to find those two. The same PR by bob-rev, whom nobody
// trusts, is refused as before.
func TestATrustedAuthorsPRIsAutoApprovedThoughItChangesTheAgentsInstructionsOrItsWorkflows(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name      string
		files     []string // nil: GitHub lists no files
		truncated bool
		tree      map[string]string // the links of both heads' trees
		refused   string            // the card's words of bob-rev's PR
	}{
		{name: "a nested CLAUDE.md", files: []string{"app/x.rb", "devops/k8s/CLAUDE.md"},
			refused: "it changes the review agents' instructions or hooks (devops/k8s/CLAUDE.md)"},
		{name: "a skill", files: []string{".claude/skills/review/SKILL.md"}, refused: "(.claude/skills/review/SKILL.md)"},
		{name: "a hook", files: []string{".claude/settings.json", ".claude/hooks/check.sh"}, refused: "(.claude/settings.json)"},
		{name: "the CI workflow", files: []string{".github/workflows/ci.yml"}, refused: workflowsRefusal},
		{name: "a local action", files: []string{".github/actions/setup/action.yml"}, refused: workflowsRefusal},
		{name: "instructions and the CI workflow", files: []string{"AGENTS.md", ".github/workflows/ci.yml"}, refused: "(AGENTS.md)"},
		{name: "a link's target", files: []string{"docs/guide.md"}, tree: map[string]string{"CLAUDE.md": "docs/guide.md"},
			refused: "(CLAUDE.md)"},
		{name: "a cut file list", files: []string{"app/x.rb"}, truncated: true, refused: "it changes more than the 1 files GitHub listed"},
		{name: "no file list", refused: "it has no list of the head's files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, trustAlice, func(h *harness) {
				h.d.Git = fakeGit{links: map[string]map[string]string{"b1": tc.tree, "c1": tc.tree}}
				if tc.files == nil {
					h.gh.defaultFiles = nil
				}
			})
			h.openPRs(prSpec{n: 2, head: "b1", files: tc.files, filesTruncated: tc.truncated},
				prSpec{n: 3, head: "c1", author: "bob-rev", files: tc.files, filesTruncated: tc.truncated})
			h.reviewTo(2, "b1")
			h.reviewTo(3, "c1")
			h.flush()
			h.flush()
			if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
				t.Fatalf("posted = %q, want alice's PR approved as the operator and bob-rev's not", got)
			}
			if got := h.autoRefused(2); got != "" {
				t.Fatalf("alice's PR held back for %q", got)
			}
			if got := h.autoRefused(3); !strings.Contains(got, tc.refused) {
				t.Fatalf("bob-rev's PR held back for %q, want %q", got, tc.refused)
			}
		})
	}
}

// A [[repo]] block's auto_approve_trusted_authors adds to the watch's list
// for that repository alone: bob-rev, trusted in talkable/talkable's block,
// gets the approval of a PR that changes .claude/settings.json there.
func TestARepositorysTrustedAuthorsAddToTheWatchsList(t *testing.T) {
	h, _ := newAutoHarness(t, trustAlice, func(h *harness) {
		h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", AutoApproveTrustedAuthors: []string{"bob-rev"}})
	})
	h.openPRs(prSpec{n: 2, head: "b1", author: "bob-rev", files: []string{".claude/settings.json"}})
	h.reviewTo(2, "b1")
	h.flush()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want bob-rev's PR approved as the operator", got)
	}
}

// The trust lifts the files gate alone: an author the other lists refuse
// is refused for them as before, though the list trusts them too: on
// auto_approve_skip_authors (which wins), outside an auto_approve_authors
// that applies, and outside a team_authors that applies (the strict
// review, which a person approves).
func TestTheAuthorListsStillRefuseATrustedAuthor(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		mod  func(*harness)
		want string
	}{
		{"auto_approve_skip_authors", func(h *harness) { h.cfg.Watches[0].AutoApproveSkipAuthors = []string{"alice"} }, skipAuthorRefusal},
		{"auto_approve_authors", func(h *harness) { h.cfg.Watches[0].AutoApproveAuthors = []string{"bob-rev"} }, notAllowedAuthorRefusal},
		{"team_authors", func(h *harness) { h.cfg.Watches[0].TeamAuthors = []string{"bob-rev"} }, strictAuthorRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, trustAlice, tc.mod)
			h.openPRs(prSpec{n: 2, head: "b1", files: []string{".claude/settings.json"}})
			h.reviewTo(2, "b1")
			h.flush()
			h.wantRefused(2, tc.want)
		})
	}
}

// A login on both auto_approve_skip_authors and auto_approve_trusted_authors
// is not trusted at all: the operator's own approval (A) of its PR stands
// on the head A approved, and a push that changes the review agents' config
// withdraws it at once, as for any author.
func TestTheSkipListWinsOverTheTrustedListForAStandingApprovalToo(t *testing.T) {
	h, _ := newAutoHarness(t, trustAlice, skipAlice)
	h.openPRs(prSpec{n: 2, head: "b1", files: []string{"app/x.rb"}})
	h.reviewTo(2, "b1")
	h.flush()
	h.wantRefused(2, skipAuthorRefusal)
	if r := h.verdictAs(ReqApprove, 2, "zhuravel"); r.State != store.RequestDone {
		t.Fatalf("A as the operator: %s %q", r.State, deref(r.Result))
	}
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", files: []string{"app/x.rb", ".claude/settings.json"}})
	h.tick()
	h.flush()
	if a := h.autoApproval(2); a.State != store.AutoDismissed || a.EndedBy != store.AutoEndedMagnum {
		t.Fatalf("approval = %+v, want magnum's withdrawal at the push", a)
	}
}

// The judge's own approval passes the files gate of a trusted author's PR
// too (approvalGatesDue): an App or gh identity that approves a clean
// review gets no "the PR changes ..." refusal in its prompt, writes no
// round.approval_refused event and no line under its verdict, on a PR that
// changes the workflows, .claude/, an AGENTS.md, or whose list GitHub cut
// short. The other dispatch gates stay (a draft), and bob-rev's PR is
// refused as before, with the review's line on who must approve it.
func TestTheJudgesApprovalOfATrustedAuthorsPRIsNotHeldToTheFilesGate(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		spec  prSpec
		gh    bool
		force bool
		want  string
	}{
		{name: "the CI workflow", spec: prSpec{files: []string{"app/models/order.rb", ".github/workflows/ci.yml"}}},
		{name: ".claude/", spec: prSpec{files: []string{".claude/settings.json"}}},
		{name: "an AGENTS.md as a gh identity", spec: prSpec{files: []string{"app/AGENTS.md"}}, gh: true},
		{name: "a cut file list", spec: prSpec{filesTruncated: true}},
		{name: "a draft", spec: prSpec{draft: true, files: []string{".claude/settings.json"}}, force: true, want: "the PR is a draft"},
		{name: "bob-rev's CI workflow", spec: prSpec{author: "bob-rev", files: []string{".github/workflows/ci.yml"}}, want: workflowsShort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mods := []func(*harness){trustAlice}
			if tc.gh {
				mods = append(mods, asGhIdentity)
			}
			h := judgeApprovesHarness(t, mods...)
			spec := tc.spec
			spec.n, spec.head = 2, "b1"
			in := roundOf(t, h, spec, tc.force)
			if in.NoApproval != tc.want || in.CIGate == nil {
				t.Fatalf("round input: no approval %q (CI gate %v), want %q and the CI gate", in.NoApproval, in.CIGate != nil, tc.want)
			}
			refused := approvalEvents(t, h, 2, "round.approval_refused")
			if tc.want == "" && len(refused) != 0 {
				t.Fatalf("round.approval_refused events %+v for a trusted author's PR", refused)
			}
			if tc.want == workflowsShort {
				if in.ApprovalLine == nil {
					t.Fatal("bob-rev's review has no line on who must approve it")
				}
			} else if in.ApprovalLine != nil {
				clean := resultSummary(t, "b1", map[string]any{"verdict": store.VerdictClean, "findings": map[string]int{}})
				t.Fatalf("the review's line = %q, want none", in.ApprovalLine("b1", clean))
			}
		})
	}
}

// On a trusted author's PR the status comment and the review say nothing of
// the files it changes: a clean review whose judge would approve is no
// comment the gates asked for, the operator's approval (as alice) posts
// and the status comment has no line under the posted one; while the
// head's checks run, the line says that alone.
func TestATrustedAuthorsCleanReviewSaysNothingOfTheFilesItChanges(t *testing.T) {
	storetest.Parallel(t)
	files := []string{".github/workflows/ci.yml", ".claude/settings.json", "app/CLAUDE.md"}
	for _, tc := range []struct {
		name, ci, line string
		approved       bool
	}{
		{name: "checks that pass", approved: true},
		{name: "checks that run", ci: "PENDING", line: aliceCIRuns},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newAutoHarness(t, approvesAsAlice, func(h *harness) {
				h.cfg.IdentityByName("talkable-app").NoFindingsEvent = "APPROVE"
				h.cfg.Watches[0].AutoApproveTrustedAuthors = []string{"rev-ann"}
			})
			h.reviewedAnn(prSpec{head: "b1", files: files, ci: tc.ci})
			if in := h.lastRound(); in.NoApproval != "" {
				t.Fatalf("no approval %q, want none", in.NoApproval)
			}
			if got := h.bodyLine(); got != "" {
				t.Fatalf("review's line = %q, want none", got)
			}
			if got := h.approvalLineNow(); got != tc.line {
				t.Fatalf("status comment's line = %q, want %q", got, tc.line)
			}
			posted := h.created()
			if tc.approved != (len(posted) == 1 && strings.HasPrefix(posted[0], "APPROVE@b1:")) || (!tc.approved && len(posted) != 0) {
				t.Fatalf("posted = %q, approved %v", posted, tc.approved)
			}
		})
	}
}

// A needs-you reason of the files gate ("approve by hand: the PR changes
// the review agents' instructions or hooks") goes once the operator trusts
// the author: the gate no longer gives it for the head, so its words become
// the ones of a gate that let go, and the PR stays in the list (its review
// is still a comment).
func TestANeedsYouReasonOfTheFilesGateGoesOnceTheAuthorIsTrusted(t *testing.T) {
	const why = "the PR changes the review agents' instructions or hooks"
	h := judgeApprovesHarness(t, noEveryReview)
	cleanAsThePipeline(h)
	h.openPRs(prSpec{n: 2, head: "b1", gate: gateRequired, files: []string{".claude/settings.json", "app/x.rb"}})
	for i := 0; i < 20 && h.pr(2).State != store.PRReviewed; i++ {
		h.advance(5 * time.Minute)
		h.tick()
	}
	reason := func(when string) string {
		t.Helper()
		list, err := h.st.NeedsMePRs(h.ctx, h.cfg.CommentsWhenClean, h.cfg.SelfMatch())
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range list {
			if n.PR.Number == 2 && n.NeedsMe == store.NeedsMeApprove {
				return n.Refused
			}
		}
		t.Fatalf("%s: #2 left the needs-you list: %+v", when, list)
		return ""
	}
	if got := reason("reviewed"); got != why {
		t.Fatalf("reviewed: needs you because %q, want %q", got, why)
	}
	trustAlice(h)
	h.advance(time.Minute)
	h.tick()
	if got := reason("trusted"); got != noApprovalLifted {
		t.Fatalf("trusted: needs you because %q, want %q", got, noApprovalLifted)
	}
}

// A push of a trusted author's PR that changes the review agents' config or
// its workflows withdraws no standing approval at once: the files gate does
// not refuse it, so the round on the new head decides, and its clean review
// lets the approval stand.
func TestAPushThatChangesTheAgentsInstructionsLeavesATrustedAuthorsApprovalStanding(t *testing.T) {
	h, _ := newAutoHarness(t, trustAlice)
	h.openPRs(prSpec{n: 2, head: "b1", files: []string{"app/x.rb"}})
	h.reviewTo(2, "b1")
	h.flush()
	if a := h.autoApproval(2); a.State != store.AutoStanding {
		t.Fatalf("approval = %+v, want it standing", a)
	}
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", files: []string{".claude/settings.json", ".github/workflows/ci.yml"}})
	h.tick()
	h.flush()
	if a := h.autoApproval(2); a.State != store.AutoStanding || a.HeadSHA != "b1" {
		t.Fatalf("approval after the push = %+v, want b1's standing until the round on b2", a)
	}
	h.reviewTo(2, "b2")
	h.flush()
	h.flush()
	if d := h.ghCalls("dismiss:"); len(d) != 0 {
		t.Fatalf("dismissals = %q, want none", d)
	}
	if a := h.autoApproval(2); a.State != store.AutoStanding || a.HeadSHA != "b1" {
		t.Fatalf("approval after the clean review of b2 = %+v, want b1's standing", a)
	}
	if got := h.autoRefused(2); got != "" {
		t.Fatalf("b2 held back for %q", got)
	}
}

// A retarget of a trusted author's PR holds its standing approval to no
// files gate: neither the list of the old base, which says nothing of the
// new one, nor a list of the new base that changes .claude/ withdraws it.
func TestARetargetOfATrustedAuthorsPRLeavesItsApprovalStanding(t *testing.T) {
	h, _ := newAutoHarness(t, trustAlice)
	h.openPRs(prSpec{n: 2, head: "b1", files: []string{"app/x.rb"}})
	h.reviewTo(2, "b1")
	h.flush()
	h.advance(time.Minute)
	h.gh.fail(errors.New("GitHub is down"), nil)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", base: "release", files: []string{"app/x.rb", ".claude/settings.json"}})
	h.tick()
	h.flush()
	h.gh.fail(nil, nil)
	h.advance(time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1", base: "release", files: []string{"app/x.rb", ".claude/settings.json"}})
	h.tick()
	h.flush()
	if a := h.autoApproval(2); a.State != store.AutoStanding {
		t.Fatalf("approval after the retarget = %+v, want it standing", a)
	}
	if d := h.ghCalls("dismiss:"); len(d) != 0 {
		t.Fatalf("dismissals = %q, want none", d)
	}
}

// A clean review of a trusted author's PR that changes its workflows and
// went without a reviewer's report is completed as any other's: no gate
// refuses its head for good, so the late reviewer runs again, and the
// completed review is approved as alice.
func TestATrustedAuthorsReviewThatMissedAReviewerIsCompletedThoughItChangesItsWorkflows(t *testing.T) {
	h, plan := newAutoHarness(t, approvesAsAlice, func(h *harness) { h.cfg.Watches[0].AutoApproveTrustedAuthors = []string{"bob-rev"} })
	plan.set(2, missedBusy, cleanRound)
	h.openPRs(bobRevs(prSpec{head: "b1", files: aliceWorkflowFiles}))
	h.advance(5 * time.Minute)
	h.tick()
	h.wantRefused(2, "codex-review (busy)")
	if q := completeQueued(t, h); len(q) != 1 {
		t.Fatalf("pr.complete_queued events = %+v, want the completion", q)
	}
	h.tick()
	h.flush()
	if got := h.created(); len(got) != 1 || !strings.HasPrefix(got[0], "APPROVE@b1:") {
		t.Fatalf("posted = %q, want the approval of b1 after the completion", got)
	}
}

// A re-review of a trusted author's PR that approve_after_full_pass holds
// holds its approval for a full pass though the head changes its own
// workflows: the files gate does not refuse that head, so the full pass can
// approve it.
func TestATrustedAuthorsReReviewHoldsItsApprovalForAFullPassThoughItChangesItsWorkflows(t *testing.T) {
	h := holdHarness(t, []string{store.VerdictBlocking, store.VerdictBlocking, store.VerdictBlocking, store.VerdictClean}, trustAlice,
		func(h *harness) { h.gh.defaultFiles = []string{"app/models/order.rb", ".github/workflows/ci.yml"} })
	h.reviewedPR(2, "b1")
	pushAndRereview(t, h, "b2")
	pushAndRereview(t, h, "b3")
	held := pushHeld(t, h, 2, "b4")
	wantHeld(t, "re-review 3", held)
	if held.NoApproval != "" || held.ApprovalLine != nil {
		t.Fatalf("no approval %q, a line %v: want neither", held.NoApproval, held.ApprovalLine != nil)
	}
}

// The trust is about the approval alone: a trusted author's push that
// changes the review agents' instructions is re-reviewed as anyone's
// (delta.go), never settled as docs.
func TestATrustedAuthorsPushOfTheAgentsInstructionsIsStillReReviewed(t *testing.T) {
	var logs syncBuffer
	h := newHarness(t, trustAlice, func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	files := []github.FileDelta{{Path: "services/api/CLAUDE.md", Status: "modified",
		Patch: "@@ -1,2 +1,2 @@\n # Notes\n-Review the specs.\n+Review the specs and the migrations."}}
	pr := reviewedThenPushed(t, h, "", files)
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != "b1" || len(trivialEvents(t, h)) != 0 {
		t.Fatalf("state %s reviewed_sha %q, want a re-review of b2", pr.State, deref(pr.ReviewedSHA))
	}
	if !strings.Contains(logs.String(), "the push changes the review agents' instructions") {
		t.Fatalf("log does not say why:\n%s", logs.String())
	}
}
