package engine

// Starting the CI workflow on a colleague's clean PR (DECISIONS "A required
// check that passed on the head counts where the rollup leaves it out, and
// magnum starts CI on a colleague's clean PR whose approval waits only for
// it", the operator's decision of 2026-11-19: "Yes, clean ones only"). A
// repository whose CI runs only when a PR opens gives a
// colleague's later push no run of the check GitHub requires, and magnum
// started the [[repo]] ci_dispatch workflow only on the operator's own PRs
// and after its own pushes, so a colleague's PR that magnum reviewed clean
// waited for the check with no end: "its head's required checks have not
// run (magnum approves it once they pass)". Now, under ci_dispatch and
// ci_dispatch_colleagues (true by default), the automatic approval starts
// the workflow on such a PR when its whole decision for the head as it
// stands (considerAutoApproval: the registry's facts and the hold,
// autoApproveRefusal; an approval already made for the round; the author
// lists, authorRefusal; every gate of autoGateRefusal, the CI gate last;
// then GitHub's reviews, operatorAllows) refuses with ciMissingRefusal and
// nothing else, its review of the head is clean as the approval takes it
// (the registry's reviewed head at the head, which a push the delta check
// settled as trivial moves to the new head with the earlier head's verdict;
// the new head gets its own start), the auto-approval's GitHub budget
// holds none of its reads, and the guards of the operator's own PRs hold:
// never a draft (the decision refuses one) or a fork's PR
// (startCI), once per head (kvPRCIStart, written before the call), after
// the settle (settle_max since the head moved, nothing of the head still
// running), not while `magnum pause` holds the look's starts or the start
// identity's budget is low, never while a run of the workflow on the PR's
// branch is in progress (a start cancels it), not at all for a head a run
// of the workflow ran at already (recorded once), and never on a PR that
// changes its own workflows or actions (the decision refuses it first,
// startCI too). GitHub's reviews are read last, after every guard that
// needs no read and the workflow's runs, so a PR that is not started reads
// no more than before: the approval's own read of them (operatorAllows),
// which records the operator's hold by hand as the approval does
// (stopAutoApproval) and a "no" once per round and PR move (autoSeen), and
// never approves here. The start goes as startCI's (ci_dispatch_as, else
// the watch's poll identity), with review.auto_approve_ci_dispatch and its
// _failed and _refused events; its record keeps who started it and why
// (ciStart.As, ciStart.Why), and the poll follows its run as it follows
// the look's (awaitCIRuns), so the approval waits on it as on the
// operator's. A run that ended without the check, read at the head after
// its end, is said once per head (noteCleanRunEnded), an info event that
// raises nothing: the approval waits on, and nothing starts again there.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// startCleanCI starts [[repo]] ci_dispatch's workflow on c, a colleague's
// PR whose automatic approval as id after magnum's round sum (hold: the
// PR's hold; prior: the round's failed approval tried again, nil for none)
// the decision's first half refuses with refusal, when refusal is
// ciMissingRefusal, the guards hold and the second half, GitHub's reviews,
// lets it (operatorAllows; see the file's comment); else it does nothing,
// and a later pass decides again. It never approves.
func (e *Engine) startCleanCI(ctx context.Context, c store.RepoPR, sum store.ReviewSummary, id *config.Identity, hold *store.AutoApproveHold,
	prior *store.AutoApproval, refusal autoRefusal) {
	pr, full := c.PR, c.Repo
	workflow, w := e.cfg.CIDispatch(full), e.cfg.WatchFor(full)
	// The head counts as reviewed where the approval takes it so, by the
	// approval's own checks before its gates (AutoApproveCandidates and
	// autoApproveRefusal: reviewed, the registry's reviewed head at the
	// head), never by sum's own head: a push the delta check settled as
	// trivial (settleTrivial) moves the reviewed head to it with the earlier
	// head's verdict, which the approval acts on, and so does the start.
	if refusal.why != ciMissingRefusal || workflow == "" || w == nil || !e.cfg.CIDispatchColleagues(full) || e.ownPR(pr) || e.d.DryRun {
		return
	}
	if blocks, known := roundBlocks(sum, ""); blocks || !known {
		return // its review is not clean
	}
	what := cmp.Or(refusal.missing, "a required check")
	if s := e.ciStartAt(ctx, pr); !s.At.IsZero() || s.Refused != "" {
		e.noteCleanRunEnded(ctx, full, pr, s, what)
		return // once per head
	}
	now := e.now()
	if now.Before(pr.HeadChangedAt.Add(e.openSettle().Max)) || headChecksRun(pr) || e.userPause(ctx) != "" {
		return // the settle, and `magnum pause`
	}
	identity := e.ciDispatchIdentity(full, *w)
	if _, low := e.githubLow(identity); low || e.autoReadHeld(id.Name, pr.ID) {
		return
	}
	if e.autoWordSaidNo(pr, sum, hold, prior) {
		return // GitHub's reviews said no since the PR last moved: the approval's "no" stands for the start too
	}
	repo, short := repoOf(full), textx.ShortSHA(pr.HeadSHA)
	acts := e.ciActions(identity) // ci_actions.go: the read and the start share one token
	defer acts.end()
	words := ciWords{
		kind: "review.auto_approve_ci_dispatch",
		why:  "its review is clean and the " + what + " has not run",
		refused: func(why string) string {
			return fmt.Sprintf("magnum does not start %s on #%d at %s: %s", workflow, pr.Number, short, why)
		},
		failed: func(identity, why string) string {
			return fmt.Sprintf("magnum's start of %s on #%d at %s as %s failed: %s", workflow, pr.Number, short, identity, why)
		},
	}
	words.started = func(string) string {
		return fmt.Sprintf("magnum started %s on #%d at %s: %s", workflow, pr.Number, short, words.why)
	}
	if pr.IsCrossRepo { // startCI refuses it, once for the head: no run of the repository's is read for it
		e.startCI(ctx, acts, repo, pr, workflow, words)
		return
	}
	runs, ok := e.cleanCIRuns(ctx, acts, repo, workflow)
	if !ok {
		return
	}
	if slices.ContainsFunc(runs, func(r github.WorkflowRun) bool { return r.HeadSHA == pr.HeadSHA }) {
		s := ciStart{Head: pr.HeadSHA, Workflow: workflow, Refused: "a run of " + workflow + " ran at the head already", As: identity, Why: words.why}
		if e.writeCIStart(ctx, pr, s) {
			e.event(ctx, "info", prSubject(repo, pr.Number), words.kind+"_refused", words.refused(s.Refused),
				map[string]any{"head": pr.HeadSHA, "workflow": workflow, "identity": identity})
		}
		return
	}
	if branch := deref(pr.HeadRef); branch != "" && slices.ContainsFunc(runs, func(r github.WorkflowRun) bool { return r.HeadBranch == branch && !r.Done() }) {
		return // a start would cancel it: the next pass looks again
	}
	if _, ok := e.operatorAllows(ctx, c, sum, id, hold, prior); !ok {
		return // the rest of the approval's decision: GitHub's reviews and the operator's word by hand (never an approval here)
	}
	e.startCI(ctx, acts, repo, pr, workflow, words)
}

// noteCleanRunEnded says that the run of s, magnum's start of the CI
// workflow at the head of pr, a colleague's PR of repository full whose
// automatic approval still waits for the required check what (missingWhat's
// words), ended without it: once its run ended and the head's checks were
// read after that end (the view's record of the start, ciStartPrint), and
// once per head, kept in the start's record across a restart
// (ciStart.EndedWithout, written before the event). An info event,
// review.auto_approve_ci_dispatch_ended, naming the workflow, the PR, the
// head, the check and the run's page, never the branch (the PR's text); it
// raises nothing for the operator: the approval waits on, the card saying
// why, and the start is not made again at the head.
func (e *Engine) noteCleanRunEnded(ctx context.Context, full string, pr store.PR, s ciStart, what string) {
	if s.At.IsZero() || s.Failed != "" || !s.Run.Ended() || !s.EndedWithout.IsZero() || e.headChecksAt(ctx, pr).Start != ciStartPrint(s) {
		return
	}
	s.EndedWithout = e.now()
	if !e.writeCIStart(ctx, pr, s) {
		return
	}
	page := ""
	data := map[string]any{"head": pr.HeadSHA, "workflow": s.Workflow, "conclusion": s.Run.Conclusion}
	if s.Run.ID != 0 {
		page = fmt.Sprintf("https://github.com/%s/actions/runs/%d", full, s.Run.ID)
		data["run_id"], data["run_url"] = s.Run.ID, page
		page = ": " + page
	}
	e.event(ctx, "info", prSubject(repoOf(full), pr.Number), "review.auto_approve_ci_dispatch_ended",
		fmt.Sprintf("magnum's run of %s on #%d at %s ended%s without the %s%s", s.Workflow, pr.Number, textx.ShortSHA(pr.HeadSHA),
			fixwork.RunEnd(s.Run.Conclusion), what, page), data)
}

// headChecksRun reports whether a check of pr's head has not finished, by
// its stored checks: the settle waits for them.
func headChecksRun(pr store.PR) bool {
	return pr.CI != nil && pr.CI.SHA == pr.HeadSHA && slices.ContainsFunc(pr.CI.Checks, func(c store.CheckResult) bool {
		return c.State == store.CheckPending
	})
}

// cleanCIRuns reads the newest runs of workflow of repo, of every branch
// (RecentRuns), in the batch acts; ok is false when they were not read (no
// client that lists them; a failed read, logged at info).
func (e *Engine) cleanCIRuns(ctx context.Context, acts *ciActions, repo store.Repo, workflow string) ([]github.WorkflowRun, bool) {
	gh, err := acts.client(ctx)
	switch {
	case errors.Is(err, errNoGitHub):
		return nil, false
	case actionsRefused(err):
		return nil, true // no read can come: startCI records why the start cannot either, once for the head
	case err != nil:
		e.log.Info("auto approval: the newest runs of the CI workflow", "repo", repo.FullName(), "workflow", workflow, "err", err)
		return nil, false
	}
	l, ok := gh.(recentRunLister)
	if !ok {
		return nil, false
	}
	runs, err := l.RecentRuns(ctx, repo.Owner, repo.Name, workflow)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Info("auto approval: the newest runs of the CI workflow", "repo", repo.FullName(), "workflow", workflow, "err", err)
		}
		return nil, false
	}
	return runs, true
}
