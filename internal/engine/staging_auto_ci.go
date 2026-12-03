package engine

// Magnum's own staging deploy reads a head's CI as the approval's CI gate
// does (DECISIONS "Magnum's own staging deploy reads the head's CI as the
// approval's gate does"). On 2026-12-03 the factory's fixer pushed to the
// operator's PR, the factory started ci.yml at the head by
// workflow_dispatch (a run no rollup holds), and the deploy read the
// rollup alone: Pronto passed and two checks skipped, so it took the head
// as settled and pushed it to a shared staging while the run, with a test
// job already failed, still ran. Now a head's CI passed for the deploy
// only where the head's checks as every reader of its required checks
// sees them (ciView: the required checks the rollup leaves out, read at
// the head; seenPR: ignore_checks) have a check passed and none failed or
// running, both rollups say SUCCESS, the approval's CI gate (ciGateOf: the
// repository's required_checks, the checks GitHub requires on the base)
// is green, and, where the repository sets ci_dispatch, nothing of that
// workflow at the head waits (stagingDispatchWait): a push of magnum's or
// the factory's whose start of it is owed, a start of it whose run was not
// seen to end, for settle_max after the start (a record whose run was last
// read running decides nothing past it), a run of it on the PR's branch
// that is queued or runs, or a
// newest run of it that did not succeed. A head that waits on its CI is
// not left to the operator: the record says why (StagingAutoWaits), and a
// re-run or a new head decides again.

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// stagingCIWords lead the words of a head whose CI holds magnum's own
// deploy: "its CI has not passed at its head: <why>".
const stagingCIWords = "its CI has not passed at its head"

// stagingRunsRead is the automatic deploys' read of the runs at a PR's
// head (github.HeadRuns, one call) for its ci_dispatch wait: the head, when
// it was read, the newest run of ci_dispatch's workflow at the head on the
// PR's branch in its own repository (nil: none), and, for a read that
// failed, when the next may be made.
type stagingRunsRead struct {
	head   string
	at     time.Time
	run    *github.WorkflowRun
	failed bool
	retry  time.Time
}

// stagingCIWait is why pr's CI, of repository full, holds magnum's own
// deploy at its head, "" when it passed there: the head's checks as every
// reader of its required checks sees them (ciView, seenPR) must have one
// passed and none failed or running, and the rollups both say SUCCESS
// (stagingRollupWait: no checks at all is no pass, since right after a push
// GitHub may list none yet), and the approval's CI gate must be green
// (ciGateOf: a required check with no run at the head waits). A failing
// head waits whether or not its base fails alike.
func (e *Engine) stagingCIWait(ctx context.Context, full string, pr store.PR) string {
	if why := stagingRollupWait(e.seenPR(full, e.ciView(ctx, full, pr))); why != "" {
		return why
	}
	switch a := e.ciGateOf(ctx, store.RepoPR{Repo: full, PR: pr}); {
	case a.state == pipeline.CIGreen:
		return ""
	case len(a.missing) > 0:
		return missingWhat(a.missing) + ": no run at its head"
	}
	return "its required checks have not passed"
}

// stagingRollupWait is why pr's checks, as magnum sees them, are no pass
// for its own deploy: not read at the head, a check failed or running, no
// check passed (none, or all skipped), or a rollup that does not say
// SUCCESS; "" when they pass.
func stagingRollupWait(pr store.PR) string {
	ci := pr.CI
	switch {
	case ci == nil || ci.SHA != pr.HeadSHA || pr.CIState == nil:
		return "its checks at its head are not read yet"
	case ci.Failed > 0:
		return textx.Count(ci.Failed, "check", "checks") + " failed"
	case ci.Pending > 0:
		return textx.Count(ci.Pending, "check", "checks") + " " + textx.Plural(ci.Pending, "has", "have") + " not finished"
	case ci.Passed == 0 || ci.AllSkipped:
		return "no check passed"
	case !strings.EqualFold(ci.State, "SUCCESS") || !strings.EqualFold(*pr.CIState, "SUCCESS"):
		return "GitHub's rollup of its checks is not SUCCESS"
	}
	return ""
}

// stagingDispatchWait is why ci_dispatch's workflow holds magnum's own
// deploy of pr, of repository full, at its head, "" when nothing of it
// does, and always for a repository that sets no ci_dispatch: a start of
// it that is owed or whose run was not seen to end (stagingDispatchOwed),
// then, read at the head (stagingRunsAt), a run of it on the PR's branch
// that is queued or runs, or a newest one that did not succeed. A record or
// a read that cannot be read waits too.
func (e *Engine) stagingDispatchWait(ctx context.Context, full string, pr store.PR) string {
	workflow := e.cfg.CIDispatch(full)
	if workflow == "" {
		return ""
	}
	if why := e.stagingDispatchOwed(ctx, full, pr, workflow); why != "" {
		return why
	}
	r, why := e.stagingRunsAt(ctx, full, pr, workflow)
	switch {
	case why != "":
		return why
	case r.run == nil:
		return ""
	case !r.run.Done():
		return workflow + "'s run at its head has not ended"
	case r.run.Conclusion != "success":
		return workflow + "'s newest run at its head ended " + cmp.Or(strings.ReplaceAll(r.run.Conclusion, "_", " "), "with no conclusion")
	}
	return ""
}

// stagingDispatchOwed is why a start of workflow, ci_dispatch's, at pr's
// head holds magnum's own deploy, "" for none: a push of magnum's at the
// head whose start ciAfterPush has not decided yet (kvPRPushed: it starts
// the workflow ciPushGrace after the push), or the factory's (its
// pushed.json); magnum's or the factory's start of it at the head that
// GitHub took and whose run was not seen to end, for settle_max after the
// start (startWaits). A record that cannot be read waits.
func (e *Engine) stagingDispatchOwed(ctx context.Context, full string, pr store.PR, workflow string) string {
	switch p, ok, err := readKVJSON[ciPush](ctx, e, kvPRPushed(pr.ID), "magnum's push"); {
	case err != nil:
		return "magnum's record of its push cannot be read"
	case ok && p.Head == pr.HeadSHA:
		return "magnum pushed it and starts " + workflow + " at it"
	}
	settleMax, now := e.openSettle().Max, e.now()
	if startWaits(e.ciStartAt(ctx, pr), pr.HeadSHA, settleMax, now) {
		return "magnum started " + workflow + " at its head, and its run has not ended"
	}
	if e.d.FactoryCIOf == nil {
		return ""
	}
	switch recs, err := e.d.FactoryCIOf(ctx, full, pr.Number); {
	case err != nil:
		return "the factory's CI records cannot be read"
	case recs.Push.Head != "" && recs.Push.Head == pr.HeadSHA:
		return "the factory pushed it and starts " + workflow + " at it"
	case startWaits(recs.Start, pr.HeadSHA, settleMax, now):
		return "the factory started " + workflow + " at its head, and its run has not ended"
	}
	return ""
}

// startWaits reports whether s, a start of the CI workflow, holds head at
// now: GitHub took it at head, its run was not seen to end, and less than
// settleMax passed since the start (or since its run was found run again:
// Moved). Past settleMax the record decides nothing, its run's state
// included: magnum's poll and the factory stop reading a start's run once
// the head's required check shows (the poll's own wait has that guard,
// awaitCIRuns' Missing), so a run last read running can stay so in the
// record for good. The read of the runs at the head (stagingRunsAt) then
// decides, on the poll's cadence while a run of it runs.
func startWaits(s ciStart, head string, settleMax time.Duration, now time.Time) bool {
	return s.Head == head && !s.At.IsZero() && s.Failed == "" && !s.Run.Ended() &&
		now.Before(later(s.At, s.Moved).Add(settleMax))
}

// stagingRunsAt is the read of the runs at pr's head, of repository full,
// for its ci_dispatch wait (workflow's runs), made again where it is due
// (stagingRunsDue): why is set while none can tell (the PR's branch is not
// known, the watch's poll identity's GitHub budget holds the gates' reads,
// no client lists them, or the read failed: made again ciViewRecheck
// later, or after GitHub's reset for its rate limit, logged at info).
func (e *Engine) stagingRunsAt(ctx context.Context, full string, pr store.PR, workflow string) (stagingRunsRead, string) {
	now := e.now()
	e.stagingMu.Lock()
	r, have := e.stagingRuns[pr.ID]
	e.stagingMu.Unlock()
	if have && r.head == pr.HeadSHA && !e.stagingRunsDue(r, now) {
		if r.failed {
			return r, "the runs at its head cannot be read"
		}
		return r, ""
	}
	w, branch := e.cfg.WatchFor(full), deref(pr.HeadRef)
	if w == nil || branch == "" || pr.IsCrossRepo {
		return stagingRunsRead{}, "the runs at its head cannot be read"
	}
	if e.autoReadHeld(w.PollIdentity, 0) {
		return stagingRunsRead{}, "magnum's GitHub budget holds its read of the runs at its head"
	}
	l, ok := e.gh(w.PollIdentity).(headRunLister)
	if !ok {
		return stagingRunsRead{}, "the runs at its head cannot be read"
	}
	repo := repoOf(full)
	runs, err := l.HeadRuns(ctx, repo.Owner, repo.Name, pr.HeadSHA)
	if err != nil && ctx.Err() != nil {
		return stagingRunsRead{}, "the runs at its head cannot be read"
	}
	r = stagingRunsRead{head: pr.HeadSHA, at: now, run: newestRunOn(runs, workflow, branch, full)}
	if err != nil {
		r.run, r.failed, r.retry = nil, true, now.Add(ciViewRecheck)
		if errors.Is(err, github.ErrRateLimited) {
			r.retry = e.autoRetryAt(w.PollIdentity)
		}
		e.log.Info("staging: magnum's own deploy cannot read the runs at the head", "pr", pr.ID, "head", textx.ShortSHA(pr.HeadSHA),
			"identity", w.PollIdentity, "until", r.retry, "err", err)
	}
	e.stagingMu.Lock()
	if e.stagingRuns == nil {
		e.stagingRuns = map[int64]stagingRunsRead{}
	}
	e.stagingRuns[pr.ID] = r
	e.stagingMu.Unlock()
	if r.failed {
		return r, "the runs at its head cannot be read"
	}
	return r, ""
}

// stagingRunsDue reports whether read r of the runs at a head is to be made
// again at now: a read that failed at its retry, one that found no run of
// the workflow or one that has not ended on the CI poll's cadence, and one
// that found it ended ciViewRecheck later (a re-run may replace it).
func (e *Engine) stagingRunsDue(r stagingRunsRead, now time.Time) bool {
	switch {
	case r.failed:
		return !now.Before(r.retry)
	case r.run == nil || !r.run.Done():
		return now.Sub(r.at) >= cmp.Or(e.cfg.Daemon.PollInterval.Duration, ciViewPoll)
	}
	return now.Sub(r.at) >= ciViewRecheck
}

// newestRunOn is the newest run of workflow (a file of .github/workflows)
// among runs, a head's, on branch in repository full (never a fork's): the
// latest created, then the higher id; nil for none.
func newestRunOn(runs []github.WorkflowRun, workflow, branch, full string) *github.WorkflowRun {
	var best *github.WorkflowRun
	for i, r := range runs {
		if r.Workflow != workflow || r.HeadBranch != branch || !strings.EqualFold(r.HeadRepo, full) {
			continue
		}
		if best == nil || r.CreatedAt.After(best.CreatedAt) || r.CreatedAt.Equal(best.CreatedAt) && r.ID > best.ID {
			best = &runs[i]
		}
	}
	return best
}
