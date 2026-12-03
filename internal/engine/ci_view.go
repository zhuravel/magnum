package engine

// The required checks of a head that GitHub's rollup leaves out (DECISIONS
// "A required check that passed on the head counts where the rollup leaves
// it out"). A run of the CI workflow started by hand (workflow_dispatch)
// on a PR's branch is a check suite GitHub does not associate with the
// PR: its checks are in no statusCheckRollup, so a required check it
// passed read as one that never ran, and the approval waited for good.
// Where a required check that holds the head when it has no run there
// (rollupMissing: the [[repo]] list of a repository that sets ci_dispatch,
// GitHub's list for the PR's base) names no check in the head's stored
// checks, ciView reads the head's runs and the check runs of that name
// (github.HeadCheckRuns) and keeps the newest run that counts: a check
// run of that name whose check suite is a workflow run at the head on
// the PR's branch in the PR's own repository (never a fork's, and never
// for a PR whose head lives in another repository), of the app GitHub's
// rule binds the check to where it binds one; for a `workflow:<glob>`
// entry, the newest run at the head on the PR's branch of each workflow
// file the glob matches by file or declared name, as one check of that
// workflow. A name glob of the [[repo]] list (no check run's name) stays
// with the rollup alone. A check run of the name that decides nothing
// itself, skipped or neutral, counts by its run (DECISIONS "A required
// check skipped in a run that failed is failed"): failed in a run that
// ended failed, pending in one that has not ended (a required Completion
// job that needs the test jobs is skipped when one of them fails, and read
// as done it let a red head read green), with the run's page. A read
// stands only while the rollup holds no check of its entry: one the rollup
// gained since (a passing re-run's Completion posted through the API into
// another workflow's suite) is stale, and store.WithHeadChecks leaves it
// out, so the rollup's check decides. Only GitHub
// Actions runs count, the newest 20 at
// the head (HeadCheckRuns' one page of runs, never paged past: the runs
// list is what gives a suite's branch and head repository). What it read
// is kept in the registry (store.KVPRHeadChecks) and read by every reader
// of the head's required checks through store.PR.WithHeadChecks, before
// ignore_checks: the approval's CI gate (ciGateOf: the automatic
// approval, its standing re-gate and the judge's approval gate), the
// look's CI (openCI: autofix = "open"'s green head, the ci_dispatch wait,
// magnum's CI fix), magnum's own staging deploy (stagingCIWait), the CI
// follow-up (ciRedView, from the record alone), and the judge's
// failing-checks.json (the pipeline's addFailingChecks), the board and the
// factory's screen and CI fix from the registry. Reads are bounded:
// once per head and entry, as the watch's poll identity (as the gates read
// a base tip's checks) within the gates' GitHub budget (autoReadHeld); a
// run that has not finished is read again on the poll's cadence, one that
// finished (a re-run replaces it: the newest run wins) and none found
// ciViewRecheck later, or as soon as magnum's start of the CI workflow at
// the head moved (its run seen, ended).

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ciViewRecheck is how long a read outside the rollup that found no run
// of a required check, or a run that finished, stands: someone may start
// the workflow by hand or re-run it at the head, and the newest run wins.
// A read that failed for another cause than GitHub's rate limit waits as
// long.
const ciViewRecheck = 10 * time.Minute

// ciViewPoll is the cadence of a read of a run that has not finished where
// [daemon] poll_interval is not set.
const ciViewPoll = 30 * time.Second

// headCheckLister is the engine's GitHub client's read of a head's runs
// and check runs of some names (*github.Client's HeadCheckRuns).
type headCheckLister interface {
	HeadCheckRuns(ctx context.Context, owner, repo, sha string, names []string) (github.HeadCheckRuns, error)
}

var _ headCheckLister = (*github.Client)(nil)

// ciViewState is a PR's reads outside the rollup as the engine keeps them:
// the record (store.HeadChecks, kept in the registry too) and when a read
// that failed may be made again (retry).
type ciViewState struct {
	h     store.HeadChecks
	retry time.Time
}

// ciView is pr, of repository full, with the required checks of its head
// that GitHub's rollup leaves out added to its stored checks
// (store.PR.WithHeadChecks), read first where a read is due
// (readHeadChecks): the head as every reader of its required checks sees
// it.
func (e *Engine) ciView(ctx context.Context, full string, pr store.PR) store.PR {
	h := e.headChecksAt(ctx, pr)
	if missing, exact := e.rollupMissing(ctx, full, pr); len(missing) > 0 {
		h = e.readHeadChecks(ctx, full, pr, h, missing, exact)
	}
	return pr.WithHeadChecks(h)
}

// rollupMissing are the required entries of pr's head, of repository full,
// that its stored checks have no run of where that holds the head: the
// [[repo]] list's in a repository that sets ci_dispatch (requiredCIOf's
// Missing) and GitHub's list for the PR's base (enforcedMissing); exact are
// the latter, contexts GitHub matches by name, never globs.
func (e *Engine) rollupMissing(ctx context.Context, full string, pr store.PR) (missing, exact []string) {
	exact = e.enforcedMissingOf(ctx, full, pr)
	required := seenRequired(pr, e.cfg.RequiredChecks(full), e.cfg.IgnoreChecks(full))
	if r, ok := requiredCIOf(e.seenPR(full, pr), required, e.cfg.CIDispatch(full) != ""); ok {
		missing = append(missing, r.Missing...)
	}
	return withMissing(missing, exact), exact
}

// headChecksAt is the engine's record of pr's reads outside the rollup at
// its head: the one it keeps, else the registry's (read once, after a
// restart), else none.
func (e *Engine) headChecksAt(ctx context.Context, pr store.PR) store.HeadChecks {
	e.viewMu.Lock()
	s, ok := e.views[pr.ID]
	e.viewMu.Unlock()
	if !ok {
		h, err := e.st.HeadChecksOf(ctx, pr.ID)
		if err != nil {
			e.warnUnlessStopped(ctx, err, "the head's checks outside the rollup", "pr", pr.ID)
			return store.HeadChecks{Head: pr.HeadSHA}
		}
		e.viewMu.Lock()
		if s, ok = e.views[pr.ID]; !ok { // a read of another goroutine's meanwhile wins
			s = ciViewState{h: h}
			e.setView(pr.ID, s)
		}
		e.viewMu.Unlock()
	}
	if s.h.Head != pr.HeadSHA {
		return store.HeadChecks{Head: pr.HeadSHA}
	}
	return s.h
}

// readHeadChecks reads, at pr's head, the entries of missing whose read is
// due (ciViewDue) and that a read can find (not a [[repo]] name glob;
// exact are GitHub's contexts), as its watch's poll identity, and
// returns h with them; h as it was when nothing is due, the PR's head
// lives in another repository or its branch is not known, the identity's
// GitHub budget holds the gates' reads, a read that failed waits, or the
// read fails (logged, a reason never carrying its text: the next read
// after GitHub's reset, or ciViewRecheck later).
func (e *Engine) readHeadChecks(ctx context.Context, full string, pr store.PR, h store.HeadChecks, missing, exact []string) store.HeadChecks {
	now := e.now()
	start := ciStartPrint(e.ciStartAt(ctx, pr))
	var due, names []string
	for _, entry := range missing {
		glob, workflow := strings.CutPrefix(entry, store.RequiredWorkflowPrefix)
		switch {
		case workflow && glob == "":
		case !workflow && !slices.Contains(exact, entry) && strings.ContainsAny(entry, `*?[\`): // a name glob: no check run's name
		case !e.ciViewDue(h, entry, start, now):
		default:
			due = append(due, entry)
			if !workflow {
				names = append(names, entry)
			}
		}
	}
	w, branch := e.cfg.WatchFor(full), deref(pr.HeadRef)
	if len(due) == 0 || w == nil || pr.IsCrossRepo || branch == "" {
		return h
	}
	e.viewMu.Lock()
	held := now.Before(e.views[pr.ID].retry)
	e.viewMu.Unlock()
	identity := w.PollIdentity
	if held || e.autoReadHeld(identity, 0) {
		return h
	}
	l, ok := e.gh(identity).(headCheckLister)
	if !ok {
		return h
	}
	repo := repoOf(full)
	hr, err := l.HeadCheckRuns(ctx, repo.Owner, repo.Name, pr.HeadSHA, names)
	if err != nil {
		e.ciViewFailed(ctx, identity, pr, h, err)
		return h
	}
	apps := map[string]int64{}
	if g, _, err := e.st.GitHubRequiredChecks(ctx, full); err == nil {
		apps = g.Apps
	}
	for _, entry := range due {
		h = h.With(store.HeadCheckRead{Entry: entry, At: now, Runs: countingRuns(hr, entry, branch, full, apps[entry])})
	}
	h.Start = start
	e.keepHeadChecks(ctx, pr, h)
	return h
}

// ciViewDue reports whether entry's read in h is due at now: never read
// at the head, a run that has not finished read a poll ago (the CI poll's
// cadence), magnum's start of the CI workflow at the head moved since the
// read (start, ciStartPrint), or ciViewRecheck since a read that found no
// run or one that finished.
func (e *Engine) ciViewDue(h store.HeadChecks, entry, start string, now time.Time) bool {
	r, ok := h.Read(entry)
	switch {
	case !ok:
		return true
	case r.Pending():
		return now.Sub(r.At) >= cmp.Or(e.cfg.Daemon.PollInterval.Duration, ciViewPoll)
	case start != h.Start:
		return true
	}
	return now.Sub(r.At) >= ciViewRecheck
}

// ciStartPrint is what moves in magnum's start s of the CI workflow at a
// head as its run comes and ends: "" for none.
func ciStartPrint(s ciStart) string {
	if s.At.IsZero() {
		return ""
	}
	p := store.FormatTime(s.At) + "|" + store.FormatTime(s.Moved)
	if s.Run != nil {
		p += "|" + s.Run.Status + "|" + s.Run.Conclusion
	}
	return p
}

// ciViewFailed notes a read outside the rollup of pr's head as identity
// that failed with err, h's reads standing: one GitHub refused for its
// rate limit is made again after identity's reset (autoRetryAt), any other
// ciViewRecheck later, logged at info (its text never reaches a reason).
func (e *Engine) ciViewFailed(ctx context.Context, identity string, pr store.PR, h store.HeadChecks, err error) {
	if ctx.Err() != nil {
		return
	}
	retry := e.now().Add(ciViewRecheck)
	if errors.Is(err, github.ErrRateLimited) {
		retry = e.autoRetryAt(identity)
	}
	e.viewMu.Lock()
	e.setView(pr.ID, ciViewState{h: h, retry: retry})
	e.viewMu.Unlock()
	e.log.Info("the head's required checks outside the rollup: the read failed", "pr", pr.ID, "head", textx.ShortSHA(pr.HeadSHA),
		"identity", identity, "until", retry, "err", err)
}

// keepHeadChecks keeps h, pr's reads outside the rollup at its head, in
// the engine and the registry (store.KVPRHeadChecks), which the screens
// and the factory read.
func (e *Engine) keepHeadChecks(ctx context.Context, pr store.PR, h store.HeadChecks) {
	e.viewMu.Lock()
	e.setView(pr.ID, ciViewState{h: h})
	e.viewMu.Unlock()
	if err := e.st.SetKV(ctx, store.KVPRHeadChecks(pr.ID), h.Value()); err != nil {
		e.warnUnlessStopped(ctx, err, "record the head's checks outside the rollup", "pr", pr.ID)
	}
}

// setView sets PR id's state (under viewMu).
func (e *Engine) setView(id int64, s ciViewState) {
	if e.views == nil {
		e.views = map[int64]ciViewState{}
	}
	e.views[id] = s
}

// countingRuns are the runs of entry, a required check, that count at the
// head hr read, a head of branch in repository full: for a check's name
// the newest check run of that name (newerCheckRun) whose check suite is a
// workflow run at the head on branch whose head lives in full (never a
// fork's) and, where GitHub's rule binds the check to app (0: any), that
// app's, in the state its run gives it where it decides nothing itself
// (runDecides: skipped in a run that failed is failed, with the run's page
// and ByRun); for "workflow:<glob>" the newest such workflow run of each
// workflow file whose file or declared name the glob matches, as one check
// of that workflow. None when nothing counts.
func countingRuns(hr github.HeadCheckRuns, entry, branch, full string, app int64) []store.CheckResult {
	ours := func(r github.WorkflowRun) bool { return r.HeadBranch == branch && strings.EqualFold(r.HeadRepo, full) }
	if glob, ok := strings.CutPrefix(entry, store.RequiredWorkflowPrefix); ok {
		newest := map[string]github.WorkflowRun{}
		var files []string
		for _, r := range hr.Runs {
			byName, _ := path.Match(glob, r.Name)
			byFile, _ := path.Match(glob, r.Workflow)
			if !ours(r) || r.Workflow == "" || !byName && !byFile {
				continue
			}
			b, seen := newest[r.Workflow]
			if !seen {
				files = append(files, r.Workflow)
			}
			if !seen || r.CreatedAt.After(b.CreatedAt) || r.CreatedAt.Equal(b.CreatedAt) && r.ID > b.ID {
				newest[r.Workflow] = r
			}
		}
		var out []store.CheckResult
		for _, f := range files {
			r := newest[f]
			out = append(out, store.CheckResult{Name: r.Name, State: checkRunState(r.Status, r.Conclusion), Workflow: r.Name, WorkflowFile: r.Workflow,
				At: r.CreatedAt, URL: r.URL})
		}
		return out
	}
	suites := map[int64]github.WorkflowRun{}
	for _, r := range hr.Runs {
		if ours(r) && r.SuiteID != 0 {
			suites[r.SuiteID] = r
		}
	}
	var best *github.CheckRun
	var of github.WorkflowRun
	runs := hr.Checks[entry]
	for i, c := range runs {
		r, ok := suites[c.SuiteID]
		if !ok || app != 0 && c.AppID != app {
			continue
		}
		if best == nil || newerCheckRun(c, *best) {
			best, of = &runs[i], r
		}
	}
	if best == nil {
		return nil
	}
	out := store.CheckResult{Name: best.Name, State: checkRunState(best.Status, best.Conclusion), Workflow: of.Name, WorkflowFile: of.Workflow,
		At: cmp.Or(best.CompletedAt, best.StartedAt), URL: best.URL}
	if state, ok := runDecides(*best, of); ok {
		out.State, out.URL, out.ByRun = state, of.URL, cmp.Or(of.Conclusion, of.Status)
	}
	return []store.CheckResult{out}
}

// runDecides is the state check run c takes from run, its workflow run,
// where c itself decides nothing: c ended skipped or neutral (or with any
// other conclusion that is neither a pass nor a failure of its own: a job
// that needs a job that failed is skipped, and a required check that is
// such a job read as done) in a run that ended failed (failure, cancelled,
// timed_out, startup_failure, action_required: checkRunState's failed),
// which fails it, or in a run that has not ended, which leaves it pending.
// ok is false where c's own state stands: c has not ended, passed or
// failed by itself, or its run succeeded or was skipped as a whole (a
// draft's).
func runDecides(c github.CheckRun, run github.WorkflowRun) (string, bool) {
	if c.Status != "completed" || c.Conclusion == "success" || checkRunState(c.Status, c.Conclusion) == store.CheckFailed {
		return "", false
	}
	switch checkRunState(run.Status, run.Conclusion) {
	case store.CheckPending:
		return store.CheckPending, true
	case store.CheckFailed:
		return store.CheckFailed, true
	}
	return "", false
}

// newerCheckRun reports whether check run a is newer than b, two runs of
// one name: one not started yet is the newest, then the later start, and
// of two started together the later id (GitHub's ids grow).
func newerCheckRun(a, b github.CheckRun) bool {
	switch {
	case a.StartedAt.IsZero() != b.StartedAt.IsZero():
		return a.StartedAt.IsZero()
	case !a.StartedAt.Equal(b.StartedAt):
		return a.StartedAt.After(b.StartedAt)
	}
	return a.ID > b.ID
}

// checkRunState is a check run's or a workflow run's state, as the REST
// API words its status and conclusion, in the stored checks' words (as
// the rollup's are normalized): not completed runs, success and neutral
// pass, skipped skips, and every other conclusion fails.
func checkRunState(status, conclusion string) string {
	if status != "completed" {
		return store.CheckPending
	}
	switch conclusion {
	case "success", "neutral":
		return store.CheckPassed
	case "skipped":
		return store.CheckSkipped
	}
	return store.CheckFailed
}
