package engine

// The review body says why a clean review brings no approval (DECISIONS "A
// clean review says in its body why it brings no approval", which amends
// "The status comment says why a clean review brought no approval"). On a
// colleague's PR that changed its own workflows, magnum's clean re-review
// read "No new problems since <sha>. LGTM :shipit:" and no approval came:
// the status comment said why, far up the PR's timeline, until the login
// approved the head by hand and the line went (approvalLine's rule), and
// the review, where the author and the operator read, never said it.
//
// Now a round whose clean review could lead to an approval (approvalPath:
// the judge approves a clean review, or the watch approves the
// repository's PRs as auto_approve_as's login) on a head whose files hold
// it back for good (refusesForGood: its own workflows or actions, the
// review agents' configuration, more files than GitHub lists) hands the
// pipeline, at dispatch, the line in the status comment's words
// (reviewApprovalText: heldText as the login, which names the head's files
// of each class they hit, approval_files.go; with no login, the judge's
// own approval refused, the same clause with "a person" in place of the
// login), which the pipeline writes under the posted review's verdict line
// in the edit that appends the footer, when the review posted as a comment
// and left nothing to fix (pipeline.RoundInput.ApprovalLine). Those classes
// are fixed for the head, so a body that never changes stays true; the
// checks, a reviewer who did not finish, a stop and a failed post change
// after the post and stay on the status comment alone. Silent, as the
// status comment's line is: both author lists, every watch filter (a
// forced round's included), a draft, a muted PR, the operator's or the
// login's own PR, a head the login approved (on GitHub, or by an approval
// of magnum's as the login that stands on it), a post-merge review, an eval
// replay and a dry run.

import (
	"context"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// reviewApprovalText is the line a review that leaves nothing to fix says
// under its verdict line when a refusal of class p, fixed for the head
// (refusesForGood), holds its approval back, naming the head's files of
// each class it hit (classes): as login (auto_approve_as), the status
// comment's own line (heldText); with no login (only the judge's own
// approval is refused), "Not approved: " and the same clause with "a
// person" in place of the login, no @ anywhere. "" for any other class,
// which can change after the review posts.
func reviewApprovalText(p publicRefusal, classes []RefusedClass, login string) string {
	return heldText(p, classes, login)
}

// planReviewApprovalLine settles the line the review of the round rs sets
// up for job says under its verdict line (job.reviewApprovalLine,
// pipeline.RoundInput.ApprovalLine), for every kind of round, a continue
// too: the registry's facts decide it again (reviewApprovalLineDue).
func (e *Engine) planReviewApprovalLine(ctx context.Context, job *roundJob, rs *roundSetup, dryRun bool) {
	job.reviewApprovalLine = nil
	if text, asLogin := e.reviewApprovalLineDue(ctx, job, rs, dryRun); text != "" {
		job.reviewApprovalLine = reviewApprovalLineFor(job.pr.HeadSHA, text, asLogin)
	}
}

// reviewApprovalLineDue is the line the review of the round rs sets up for
// job says under its verdict line, decided at its dispatch on the PR as
// dispatch read it (reviewApprovalText; "" = none), and asLogin, that it
// speaks as the watch's auto_approve_as login: the round's clean review
// could lead to an approval (approvalPath), and the head's file list holds
// it back for good (changedFilesRefusal's class, never the judge prompt's
// words: a list GitHub cut short is filesUnknownShort there, and
// too_many_files here). None for a post-merge review, an eval replay, a dry
// run or the operator's own PR, nor where the status comment's line is
// silent for the PR: the author lists (authorRefusal), a draft or a muted
// PR (prStateRefusal), the watch's filters (watchRefusal, a forced round's
// included), the login's own PR, a head the login approved on GitHub, and
// one an approval of magnum's as the login stands on (approvalStandsOn).
func (e *Engine) reviewApprovalLineDue(ctx context.Context, job *roundJob, rs *roundSetup, dryRun bool) (text string, asLogin bool) {
	pr := job.pr
	if job.postMerge || job.evalHead != "" || dryRun || e.ownPR(pr) || !e.approvalPath(job, rs) {
		return "", false
	}
	f, _ := e.changedFilesRefusal(ctx, pr)
	if !refusesForGood(f.public) {
		return "", false
	}
	c := store.RepoPR{PR: pr, Repo: job.repo.FullName()}
	if why, _ := prStateRefusal(pr); why != "" || e.authorRefusal(c).why != "" {
		return "", false
	}
	if why, _ := e.watchRefusal(ctx, c); why != "" {
		return "", false
	}
	login := ""
	if id := e.cfg.AutoApproveFor(c.Repo); id != nil {
		login = id.Login
	}
	if login != "" && (github.SameAccount(github.Account(deref(pr.AuthorLogin), deref(pr.AuthorType)), login) || loginApproved(pr, login) ||
		e.approvalStandsOn(ctx, pr, login)) {
		return "", false
	}
	return reviewApprovalText(f.public, f.classes, login), login != ""
}

// approvalStandsOn reports whether an approval of magnum's as login may
// stand on pr's head as the registry has it (approvalStands of the PR's
// latest automatic approval, which the operator's A records too), as the
// status comment's line weighs it: GitHub's latest reviews may not list it
// yet. A read that fails counts as one, so the review says nothing it
// cannot tell, as for a file list magnum cannot read.
func (e *Engine) approvalStandsOn(ctx context.Context, pr store.PR, login string) bool {
	latest, err := e.st.LatestAutoApprovals(ctx, []int64{pr.ID})
	if err != nil {
		e.log.Warn("read a PR's automatic approvals for its review's line; the review says nothing of its approval", "pr", pr.ID, "err", err)
		return true
	}
	a, ok := latest[pr.ID]
	return ok && approvalStands(&a, pr.HeadSHA, login)
}

// reviewApprovalLineFor is the pipeline's ApprovalLine of text, decided at
// dispatch for head: text for a review of head whose judge's result leaves
// nothing to fix by the rule of the approval it holds back, else "". As a
// login, as the status comment counts it: no P0 to P2, new or still open,
// and a result that can tell (roundBlocks on the result alone), so a review
// with only P3s or only simplifications, which auto-approval approves,
// says it too; the judge's own, the verdict clean, the only one whose
// event is the no-findings one. A review of another commit (a round that
// restarted on a newer head) gets none.
func reviewApprovalLineFor(head, text string, asLogin bool) func(string, store.ReviewSummary) string {
	return func(reviewed string, sum store.ReviewSummary) string {
		if reviewed != head {
			return ""
		}
		if asLogin {
			if blocks, known := roundBlocks(sum, ""); blocks || !known {
				return ""
			}
		} else if sum.Verdict != store.VerdictClean {
			return ""
		}
		return text
	}
}
