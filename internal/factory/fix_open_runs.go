package factory

// The look's CI workflow and re-run (DECISIONS "The factory's look starts
// the CI workflow and re-runs a run that started no job"; the port of the
// engine's fix_open_ci.go and ci_rerun.go, whose verdicts are fixwork's
// openMissingCI and openRerunVerdict). Where rule 11 finds that a required
// check did not run at the head of a PR the factory fixes, past settle_max
// with nothing running there, the look starts [[repo]] ci_dispatch's
// workflow on the PR's branch once for the head (lookDispatch, through the
// start after the factory's push shares: startCI, with R47's refusals, its
// record before the call and its identity, never the fixer's pane), and
// waits for its run, which the fix lane's tick reads (ciAwaitRun). Before
// it needs you or starts the workflow, in every repository, ci_dispatch or
// not, it reads the head's runs once for the head (lookReadRuns, recorded
// in PRWork.CIRerun; a run that has not ended, or a failed read, is read
// again settle_max later) and re-runs once for the head the newest run of
// a workflow for a pull_request or a push that ended with no job started
// (lookRerun, recorded before the call), unless the PR changes its own
// workflows or actions; the fix lane's tick reads the re-run's new attempt
// while it waits (ciAwaitRerun), as the engine's poll did. The look's
// Actions calls for one PR in a tick go over one batch (ciBatch) as [[repo]]
// ci_dispatch_as, else the watch's poll identity, had at its first call
// (where a dedicated fixer App mints the batch's token) and released before
// the look's start of a fixer, and at its step's end at the latest. With
// [factory] fix off the look reads the runs but starts and re-runs
// nothing; without a CI client it calls no Actions API.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/textx"
)

// ciBatch is one batch of Actions calls as identity as, over ci (the
// engine's ciActions): its client is had at its first call (PRCI.Actions,
// where a dedicated fixer App mints a token for the batch), at most once,
// and end releases it (the minted token revoked). It runs on one goroutine.
type ciBatch struct {
	ci      PRCI
	as      string
	asked   bool
	gh      CIActionsClient
	err     error
	release func()
}

// client is the batch's client, had at its first call; later calls return
// the first's, so a batch mints once. A batch over no CI client (Deps.CI
// nil: a build that reads no CI on GitHub) has none.
func (b *ciBatch) client(ctx context.Context) (CIActionsClient, error) {
	if b.asked {
		return b.gh, b.err
	}
	b.asked = true
	if b.ci == nil {
		b.err = errNoCIClient
		return nil, b.err
	}
	b.gh, b.release, b.err = b.ci.Actions(ctx, b.as)
	return b.gh, b.err
}

// errNoCIClient is a batch's client in a build that reads no CI on GitHub.
var errNoCIClient = errors.New("this factory build reads no CI on GitHub")

// end releases the batch's client (revokes the token minted for it), if it
// had one.
func (b *ciBatch) end() {
	if b.release != nil {
		b.release()
		b.release = nil
	}
}

// lookActs is the step's batch of Actions calls (ciBatch), as [[repo]]
// ci_dispatch_as, else the PR's watch's poll identity, begun at its first
// ask; nil without a CI client (Deps.CI), where the look calls no Actions
// API.
func (e *Engine) lookActs(s *lookStep) *ciBatch {
	if e.d.CI == nil {
		return nil
	}
	if s.acts == nil {
		w := s.c.in.w
		s.acts = &ciBatch{ci: e.d.CI, as: cmp.Or(e.cfg.CIDispatchAs(w.Repo), e.pollIdentity(w))}
	}
	return s.acts
}

// endActs ends the step's batch of Actions calls, if it began one: before
// the look starts a fixer (lookStart), and at the step's end.
func (s *lookStep) endActs() {
	if s.acts != nil {
		s.acts.end()
	}
}

// lookRuns is the look's side of the verdict's ReadRuns and Rerun (the
// engine's openCIRerun): the read of the head's runs (lookReadRuns), then
// the re-run of the one that started no job (lookRerun), each followed by
// the decision again, and reports whether it acted. The read runs with
// [factory] fix off too (it starts nothing); the re-run does not.
func (e *Engine) lookRuns(ctx context.Context, s *lookStep) bool {
	acts := e.lookActs(s)
	if acts == nil {
		return false
	}
	acted := false
	if s.v.ReadRuns {
		if r, ok := e.lookReadRuns(ctx, s, acts); ok {
			s.f.CIRerun, acted = r, true
			s.decide()
		}
	}
	if s.v.Rerun && e.cfg.Factory.Fixes() {
		if r, ok := e.lookRerun(ctx, s, acts, s.f.CIRerun); ok {
			s.f.CIRerun, acted = r, true
			s.decide()
		}
	}
	return acted
}

// storedRerun is PR work w's record of the runs at head as the look's read
// and re-run read it again before they act (the engine's storedRerun): the
// registry's now (zero: none, or an older head's), which w takes; ok is
// false when it cannot be read (logged), so they do nothing. A head the
// record says was re-run or refused is never read or re-run again, whatever
// the look's own copy of the record said.
func (e *Engine) storedRerun(ctx context.Context, w *registry.PRWork, head string) (fixwork.CIRerun, bool) {
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		e.log.Warn("fix lane: the look: the record of the head's runs", "work", w.ID, "err", err)
		return fixwork.CIRerun{}, false
	}
	w.CIRerun = cur.CIRerun
	if cur.CIRerun.Head != head {
		return fixwork.CIRerun{}, true
	}
	return cur.CIRerun, true
}

// writeRerun records r as PR work w's read and re-run of its head's runs
// (PRWork.CIRerun), and reports whether it did.
func (e *Engine) writeRerun(ctx context.Context, w *registry.PRWork, r fixwork.CIRerun) bool {
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIRerun(r) }); err != nil {
		e.log.Warn("fix lane: record the read and the re-run of the head's runs", "work", w.ID, "err", err)
		return false
	}
	w.CIRerun = r
	return true
}

// lookReadRuns is the look's one read of the runs at the step's head
// (rule 11 asked: ReadRuns; the engine's openReadRuns), in its batch, and
// its record (PRWork.CIRerun): the run that started no job (noJobRunAt), a
// run that has not ended, or a read that failed (Unread; UnreadWhy when
// GitHub would not mint the batch's token: what to grant), said once while
// its cause stays the same (fix.open_ci_runs_error, GitHub's status, never
// its message). A head re-run or refused already is not read again. ok is
// false when it did nothing (the record could not be read or written).
func (e *Engine) lookReadRuns(ctx context.Context, s *lookStep, acts *ciBatch) (fixwork.CIRerun, bool) {
	w, pr, repo := &s.c.in.w, s.f.PR, s.c.look.Repo
	if stored, ok := e.storedRerun(ctx, w, pr.HeadSHA); !ok || stored.Decided() {
		return stored, ok && stored.Decided()
	}
	r := fixwork.CIRerun{Head: pr.HeadSHA, ReadAt: e.now()}
	gh, err := acts.client(ctx)
	if err == nil {
		r.Run, r.Queued, r.QueuedStatus, err = noJobRunAt(ctx, gh, repo.Owner, repo.Name, pr.HeadSHA)
	}
	if err != nil {
		r = fixwork.CIRerun{Head: pr.HeadSHA, ReadAt: r.ReadAt, Unread: true}
		if errors.Is(err, identity.ErrActionsNotGranted) { // the verdict says what to grant
			r.UnreadWhy = actionsNotGranted(acts.as)
		}
		if why := readFailed(acts.as, err); e.ciNote(*w, "open_ci_runs", why) {
			e.event(ctx, w.TaskID, "fix.open_ci_runs_error", registry.PhaseFail, fmt.Sprintf("%s: the runs at %s, read as %s: %s", workKey(*w),
				textx.ShortSHA(pr.HeadSHA), acts.as, why))
		}
	} else {
		e.ciNote(*w, "open_ci_runs", "")
	}
	if !e.writeRerun(ctx, w, r) {
		return fixwork.CIRerun{}, false
	}
	return r, true
}

// lookRerun re-runs r.Run, the run of the step's head that started no job
// (rule 11 asked: Rerun; the engine's openRerunCI), in the step's batch,
// once for the head: the record is written before the call (PRWork.CIRerun's
// At), and a head the record says was re-run or refused is not asked again.
// It refuses, once per head, a PR that changes its own workflows or actions
// (fixwork.ChangesActions: the run would run the PR's code with the
// repository's secrets) or whose files GitHub did not list whole. ok is
// false when it did nothing and a later look asks again (the head's files
// are not listed yet, or the record could not be read or written). Events
// (their words name the head, the run, its workflow, its end and the
// identity): fix.open_ci_rerun, _failed (GitHub's status, never its
// message; a 403 names what the identity needs, a refused mint what to
// grant) and _refused.
func (e *Engine) lookRerun(ctx context.Context, s *lookStep, acts *ciBatch, r fixwork.CIRerun) (fixwork.CIRerun, bool) {
	w, pr, ci := &s.c.in.w, s.f.PR, s.c.look.FixCIPR
	if stored, ok := e.storedRerun(ctx, w, pr.HeadSHA); !ok || stored.Decided() {
		return stored, ok && stored.Decided()
	}
	if r.Run == nil || r.Head != pr.HeadSHA {
		return fixwork.CIRerun{}, false
	}
	switch files := ci.Files; {
	case !ci.Listed || files.HeadSHA != pr.HeadSHA:
		return fixwork.CIRerun{}, false // magnum's poll lists them with its next Details read
	case slices.ContainsFunc(files.Paths, fixwork.ChangesActions):
		r.Refused = "the PR changes its own workflows or actions"
	case files.Truncated:
		r.Refused = "GitHub did not list every file of the PR"
	}
	run := r.Run.Named()
	lead := fmt.Sprintf("%s: %s did not run at %s, as %s started no job%s", workKey(*w), fixwork.MissingWhat(s.f.CI.Missing),
		textx.ShortSHA(pr.HeadSHA), run, fixwork.RunEnd(r.Run.Conclusion))
	if r.Refused != "" {
		if !e.writeRerun(ctx, w, r) {
			return fixwork.CIRerun{}, false
		}
		e.event(ctx, w.TaskID, "fix.open_ci_rerun_refused", registry.PhaseInfo, fmt.Sprintf("%s; the factory does not re-run it as %s: %s", lead,
			acts.as, r.Refused))
		return r, true
	}
	r.At = e.now()
	if !e.writeRerun(ctx, w, r) {
		return fixwork.CIRerun{}, false
	}
	gh, err := acts.client(ctx) // after the record: a mint is no re-run
	if err == nil {
		err = gh.RerunRun(ctx, ci.Repo.Owner, ci.Repo.Name, r.Run.ID)
	}
	if err != nil {
		r.Failed = e.actionsFailed(acts.as, err)
	}
	e.writeRerun(ctx, w, r)
	if r.Failed != "" {
		e.event(ctx, w.TaskID, "fix.open_ci_rerun_failed", registry.PhaseFail, fmt.Sprintf("%s; the factory's re-run of it as %s failed: %s", lead,
			acts.as, r.Failed))
		return r, true
	}
	e.event(ctx, w.TaskID, "fix.open_ci_rerun", registry.PhaseInfo, fmt.Sprintf("%s; the factory re-ran it as %s", lead, acts.as))
	return r, true
}

// ciAwaitRerun is the fix lane's read of the new attempt of PR work w's
// re-run (the engine's seeRerun, which its poll made): while the re-run
// waits (CIRerun.RerunWaits: GitHub took it, and it is less than
// settle_max old or its attempt had not ended at the last read), the PR is
// at the re-run's head and that head misses a required check, it reads the
// head's runs once a tick as [[repo]] ci_dispatch_as, else the poll
// identity, in a batch of its own, takes the run of the re-run's id whose
// attempt is newer than the one that started no job and, once it ended in
// a failure or a cancel, its jobs, and records what it saw (CIRerun.Seen),
// saying a second start that failed once (fix.open_ci_rerun_twice).
// Nothing is read below the identity's GitHub budget floor or once the
// attempt ended; a read that fails leaves the last read standing, said once
// while its cause stays the same (fix.ci_runs_error, GitHub's status).
// Magnum's poll reads none of the factory's runs (P3-7: it reads the PR's
// checks while the re-run waits).
func (e *Engine) ciAwaitRerun(ctx context.Context, w registry.PRWork, now time.Time) {
	r := w.CIRerun
	if !r.RerunWaits(now, e.cfg.Pipeline.SettleMax.Duration) || r.Seen.Ended() {
		return
	}
	ci, err := e.d.Fixes.FixCI(ctx, PRRef{Repo: w.Repo, Number: w.Number}, e.cfg.RequiredChecks(w.Repo))
	if err != nil || !ci.Found || ci.PR.HeadSHA != r.Head {
		return // a moved head's re-run was the old head's
	}
	if len(fixwork.HeadCI(ci.PR, ci.Required, ci.GitHub, e.cfg.IgnoreChecks(w.Repo), e.cfg.CIDispatch(w.Repo) != "").Missing) == 0 {
		return
	}
	as := cmp.Or(e.cfg.CIDispatchAs(w.Repo), e.pollIdentity(w))
	if _, low := e.identityLow(ctx, as); low {
		return
	}
	short := textx.ShortSHA(r.Head)
	fail := func(err error) {
		if why := readFailed(as, err); e.ciNote(w, "ci_head_runs", why) {
			e.event(ctx, w.TaskID, "fix.ci_runs_error", registry.PhaseFail, fmt.Sprintf("%s: the runs at %s, after the factory re-ran %s, read as %s: %s",
				workKey(w), short, r.Run.Named(), as, why))
		}
	}
	gh, release, err := e.d.CI.Actions(ctx, as)
	defer release()
	var runs []github.WorkflowRun
	if err == nil {
		runs, err = gh.HeadRuns(ctx, ci.Repo.Owner, ci.Repo.Name, r.Head)
	}
	if err != nil {
		fail(err)
		return
	}
	i := slices.IndexFunc(runs, func(run github.WorkflowRun) bool { return run.ID == r.Run.ID && run.Attempt > r.Run.Attempt })
	if i < 0 {
		e.ciNote(w, "ci_head_runs", "")
		return
	}
	run := runs[i]
	seen := &fixwork.CIAttempt{Attempt: run.Attempt, Status: run.Status, Conclusion: run.Conclusion}
	if run.Done() {
		if seen.NoJob, err = noJobStarted(ctx, gh, ci.Repo.Owner, ci.Repo.Name, run); err != nil {
			fail(err)
			return
		}
	}
	e.ciNote(w, "ci_head_runs", "")
	if r.Seen != nil && *r.Seen == *seen {
		return
	}
	r.Seen = seen
	if !e.writeRerun(ctx, &w, r) {
		return
	}
	if seen.NoJob {
		e.event(ctx, w.TaskID, "fix.open_ci_rerun_twice", registry.PhaseFail, fmt.Sprintf("%s: %s failed to start twice at %s%s: the PR needs you",
			workKey(w), r.Run.Named(), short, fixwork.RunEnd(seen.Conclusion)))
	}
}

// noJobStarted reports whether run, which ended, started no job (the
// engine's): GitHub's startup_failure, or a failure or a cancel whose latest
// attempt has no job (read through gh as owner/name, only for those). Any
// other conclusion (success, action_required, skipped, ...) is no start
// that failed.
func noJobStarted(ctx context.Context, gh fixwork.CIReadClient, owner, name string, run github.WorkflowRun) (bool, error) {
	switch run.Conclusion {
	case "startup_failure":
		return true, nil
	case "failure", "cancelled":
		jobs, err := gh.RunJobs(ctx, owner, name, run.ID)
		return err == nil && len(jobs) == 0, err
	}
	return false, nil
}

// noJobRunAt reads the runs at commit sha of owner/name through gh, newest
// first (the engine's), and returns the newest one that started no job
// (noJobStarted) among the newest run of each .github/workflows file for
// each of a pull_request and a push (an older run that a newer one of its
// workflow and event followed is no longer the head's), and the id and the
// status of the newest run of a .github/workflows file, of any event, that
// has not ended (queued: none is then returned, as a re-run beside it could
// cancel it or be cancelled by it, the workflow's concurrency group being
// its workflow and ref).
func noJobRunAt(ctx context.Context, gh fixwork.CIReadClient, owner, name, sha string) (found *fixwork.CINoJob, queued int64, status string, err error) {
	runs, err := gh.HeadRuns(ctx, owner, name, sha)
	if err != nil {
		return nil, 0, "", err
	}
	seen := map[[2]string]bool{}
	for _, run := range runs { // newest first
		if run.Workflow == "" {
			continue // GitHub's own dynamic runs
		}
		if !run.Done() && queued == 0 {
			queued, status = run.ID, run.Status
		}
		key := [2]string{run.Workflow, run.Event}
		if run.Event != "pull_request" && run.Event != "push" || seen[key] {
			continue
		}
		seen[key] = true
		if found != nil || queued != 0 || !run.Done() { // nothing is re-run beside a queued run: no jobs to read
			continue
		}
		noJob, jobsErr := noJobStarted(ctx, gh, owner, name, run)
		if jobsErr != nil {
			return nil, 0, "", jobsErr
		}
		if noJob {
			found = &fixwork.CINoJob{ID: run.ID, Workflow: run.Workflow, Attempt: run.Attempt, Conclusion: run.Conclusion}
		}
	}
	if queued != 0 {
		found = nil
	}
	return found, queued, status, nil
}

// readFailed is how a read of Actions as who that failed with err says it
// in an event: what to grant where GitHub would not mint the batch's token
// (actionsNotGranted), GitHub's status ("GitHub answered HTTP 502"), never
// its message, else the network's cause, else "the call failed".
func readFailed(who string, err error) string {
	if errors.Is(err, identity.ErrActionsNotGranted) {
		return actionsNotGranted(who)
	}
	var api *github.APIError
	if errors.As(err, &api) && api.Status != 0 {
		return fmt.Sprintf("GitHub answered HTTP %d", api.Status)
	}
	if cause := github.NetworkCause(err.Error()); cause != "" {
		return "the call failed (" + cause + ")"
	}
	return "the call failed"
}

// lookDispatch starts [[repo]] ci_dispatch's workflow on the branch of the
// step's PR, a required check of whose head did not run (the verdict's
// Dispatch, in the acts; the engine's openStartCI), in the step's batch,
// and reports whether it decided, for the decision again: startCI's start,
// its refusals (a PR that changes its own workflows or actions, a file list
// GitHub cut short, an unknown branch) and its record before the call, with
// the look's events (fix.open_ci_dispatch, _failed: GitHub's status alone,
// a 403 naming what the identity needs; _refused). Nothing starts with
// [factory] fix off, or without a CI client; a head whose file list magnum
// has not read yet is asked again at a later look.
func (e *Engine) lookDispatch(ctx context.Context, s *lookStep) bool {
	acts := e.lookActs(s)
	if acts == nil || !e.cfg.Factory.Fixes() {
		return false
	}
	w, wf := &s.c.in.w, s.f.CIWorkflow
	lead := fmt.Sprintf("%s: %s did not run at %s", workKey(*w), fixwork.MissingWhat(s.f.CI.Missing), textx.ShortSHA(s.f.PR.HeadSHA))
	if !e.startCI(ctx, w, s.c.look.FixCIPR, acts.client, acts.as, wf, ciWords{
		kind: "fix.open_ci_dispatch",
		refused: func(why string) string {
			return fmt.Sprintf("%s; the factory does not start %s as %s: %s", lead, wf, acts.as, why)
		},
		failed: func(why string) string {
			return fmt.Sprintf("%s; the factory's start of %s as %s failed: %s", lead, wf, acts.as, why)
		},
		started: func() string {
			return fmt.Sprintf("%s; the factory started %s on the PR's branch as %s", lead, wf, acts.as)
		},
	}) {
		return false
	}
	s.f.CIStart = w.CIDispatch
	return true
}
