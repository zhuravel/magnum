package factory

// The CI workflow's start after the factory's own push (DECISIONS "The
// factory starts the CI workflow after its push", the port of the engine's
// ci_dispatch.go: R47, extended on 2026-11-08 to every push magnum makes).
// A repository whose CI workflow runs only when a PR opens gives every later
// push no run of the checks GitHub requires. Every push the factory
// confirmed on GitHub (notePush: the fixer's push its settle or its late
// settle confirmed; T4c's merges of the parent and T5a's pushes call it
// too) is recorded in its PR work's folder, and the fix lane's tick starts
// [[repo]] ci_dispatch's workflow ciPushGrace later (ciAfterPushes), once
// for the head, never while a run of the workflow on the PR's branch is in
// progress (a start cancels it: the workflow's concurrency group is the
// workflow and the branch), and not at all for a head a run of the workflow
// ran at already (a repository whose CI does run on pushes). It starts it
// as the engine's startCI does: R47's refusals (a PR that changes its own
// workflows or actions, a file list GitHub cut short, an unknown branch),
// its record before the call (PRWork.CIDispatch, the record T4a.1 imported:
// a head is started at most once, a crash between the two included) and its
// identity ([[repo]] ci_dispatch_as, else the watch's poll identity, in an
// Actions batch of the daemon's own: PRCI, never the fixer's pane). The
// tick then reads the run the start made at the head (ciAwaitRuns, the
// engine's awaitCIRuns and dispatchedRun) while it may come or runs, so the
// CI fix reads its failure (fixwork.CIShape3).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// CIActionsClient is what a batch of Actions calls reads and starts through
// (*github.Client has it): the CI reader's calls, a workflow's newest runs
// of every branch (RecentRuns), the runs a dispatch started at a head
// (DispatchedRuns), the start of a workflow on a branch (DispatchWorkflow)
// and the re-run of a run (RerunRun, the look's: fix_open_runs.go).
type CIActionsClient interface {
	fixwork.CIReadClient
	RecentRuns(ctx context.Context, owner, repo, workflow string) ([]github.WorkflowRun, error)
	DispatchedRuns(ctx context.Context, owner, repo, workflow, sha string) ([]github.WorkflowRun, error)
	DispatchWorkflow(ctx context.Context, owner, repo, workflow, ref string) error
	RerunRun(ctx context.Context, owner, repo string, runID int64) error
}

var _ CIActionsClient = (*github.Client)(nil)

// ciPushGrace is how long after a push of its own the factory waits before
// it starts the PR's CI workflow: a run the push started on a repository
// whose CI runs on pushes shows by then (the engine's).
const ciPushGrace = 2 * time.Minute

// ciPushUnseen bounds the wait for magnum's poll to record a push that
// moved the PR from CIPush.From (the merge of the parent): fifteen graces,
// half an hour of magnum's 30-second polls. Past it the factory says so
// once (fix.push_ci_unseen) and starts no CI workflow for the push (P3-3
// of T4c.1's review).
const ciPushUnseen = 15 * ciPushGrace

// ciRunSkew is how long before the start GitHub may have created its run,
// GitHub's clock against the daemon's: a run created earlier is an older
// one of the head (someone's start by hand), not the factory's.
const ciRunSkew = time.Minute

// ciPushedFile holds, in a PR work's folder, the last head the factory
// pushed to the PR (fixwork.CIPush) until ciAfterPushes decided on its CI;
// magnum's own staging deploy reads it (factoryread.CIIn) and waits for the
// start it owes.
const ciPushedFile = factoryread.CIPushedFile

// notePush records head as a push the factory confirmed on PR work w's PR
// just now; ciAfterPushes starts its CI. A record that cannot be written is
// logged: the push stands, and its CI is left to the look.
func (e *Engine) notePush(w registry.PRWork, head string) { e.notePushFrom(w, head, "") }

// notePushFrom is notePush of head, a push that moved the PR from from
// (the daemon's merge of its parent: magnum's registry shows from until
// its next poll, which ciAfterPush waits for; "" for none).
func (e *Engine) notePushFrom(w registry.PRWork, head, from string) {
	b, err := json.Marshal(fixwork.CIPush{Head: head, At: e.now().UTC(), From: from})
	if err == nil {
		dir := e.d.Layout.FactoryPRWork(w.Repo, w.Number)
		if err = os.MkdirAll(dir, 0o700); err == nil {
			err = fsx.WriteFileAtomic(filepath.Join(dir, ciPushedFile), b, 0o600)
		}
	}
	if err != nil {
		e.log.Warn("fix lane: record the factory's push for its CI", "work", w.ID, "err", err)
	}
}

// ciAfterPushes is the tick's start of the CI workflow of each head the
// factory pushed (notePush) ciPushGrace ago (ciAfterPush), its read of the
// runs its starts made (ciAwaitRun), the push's and the look's, and of the
// new attempt of the look's re-run (ciAwaitRerun, fix_open_runs.go).
func (e *Engine) ciAfterPushes(ctx context.Context) {
	if e.d.CI == nil || e.d.Fixes == nil {
		return
	}
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("fix lane: read the PR works for their CI", "err", err)
		return
	}
	now := e.now()
	for _, w := range rows {
		path := filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), ciPushedFile)
		if b, err := os.ReadFile(path); err == nil {
			e.ciAfterPush(ctx, w, path, b, now)
		} else if !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: read the factory's push", "work", w.ID, "err", err)
		}
		e.ciAwaitRun(ctx, w, now)
		e.ciAwaitRerun(ctx, w, now) // fix_open_runs.go
	}
}

// ciAfterPush decides on the CI of the head the factory pushed to PR work
// w's PR (raw, at path): past the grace, a PR that is open and still at that
// head, of a repository with ci_dispatch, whose head has no start yet, gets
// one (startCI), unless a run of the workflow ran at the head already;
// while a run of the workflow on its branch is in progress, while the
// identity's GitHub budget is low, or while the runs cannot be read, it
// waits. Anything else drops the record: a head that moved on is no longer
// the factory's push.
func (e *Engine) ciAfterPush(ctx context.Context, w registry.PRWork, path string, raw []byte, now time.Time) {
	done := func() {
		if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, raw) { // a newer push rewrote it: that one waits
			if err := os.Remove(path); err != nil {
				e.log.Warn("fix lane: drop the factory's push", "work", w.ID, "err", err)
			}
		}
	}
	var p fixwork.CIPush
	if json.Unmarshal(raw, &p) != nil || p.Head == "" {
		done()
		return
	}
	if now.Before(p.At.Add(ciPushGrace)) {
		return
	}
	full := w.Repo
	workflow, watch := e.cfg.CIDispatch(full), e.cfg.WatchFor(full)
	if workflow == "" || watch == nil {
		done()
		return
	}
	ci, err := e.d.Fixes.FixCI(ctx, PRRef{Repo: w.Repo, Number: w.Number}, e.cfg.RequiredChecks(full))
	if err == nil && ci.NoRegistry { // magnum's registry file does not exist: no answer about the PR, never a PR that is gone (FU1)
		err = errNoMagnumRegistry
	}
	switch {
	case err != nil:
		e.log.Info("fix lane: read magnum's PR before starting its CI", "work", w.ID, "err", err)
		return
	case ci.Found && ci.PR.GHState == store.GHOpen && p.From != "" && ci.PR.HeadSHA == p.From && now.Before(p.At.Add(ciPushUnseen)):
		return // magnum's poll has not seen the push yet (the merge of the parent): the next tick looks again
	case ci.Found && ci.PR.GHState == store.GHOpen && p.From != "" && ci.PR.HeadSHA == p.From:
		e.event(ctx, w.TaskID, "fix.push_ci_unseen", registry.PhaseFail, fmt.Sprintf("%s: the factory pushed %s %s ago, and magnum's registry "+
			"still shows the PR at %s, the head the push moved it from: magnum's poll did not record the push, so the factory starts no %s for it",
			workKey(w), textx.ShortSHA(p.Head), textx.DurationWords(now.Sub(p.At).Truncate(time.Minute)), textx.ShortSHA(p.From), workflow))
		done()
		return
	case !ci.Found || ci.PR.GHState != store.GHOpen || ci.PR.HeadSHA != p.Head:
		done()
		return
	}
	if s := w.CIDispatch; s.Head == p.Head && (!s.At.IsZero() || s.Refused != "") { // the head was started (or refused) already
		done()
		return
	}
	as := cmp.Or(e.cfg.CIDispatchAs(full), e.pollIdentity(w))
	if _, low := e.identityLow(ctx, as); low {
		return
	}
	gh, release, ghErr := e.d.CI.Actions(ctx, as) // the read and the start share one batch
	defer release()
	refused := errors.Is(ghErr, identity.ErrActionsNotGranted) // no read can come: startCI records why the start cannot either, once
	if ghErr != nil && !refused {
		if e.ciNote(w, "ci_recent_runs", ghErr.Error()) {
			e.event(ctx, w.TaskID, "fix.ci_runs_error", registry.PhaseFail, fmt.Sprintf("%s: the newest runs of %s, before starting it after "+
				"the factory's push, as %s: %s", workKey(w), workflow, as, readFailed(as, ghErr)))
		}
		return
	}
	var runs []github.WorkflowRun
	if !refused {
		owner, name := ci.Repo.Owner, ci.Repo.Name
		if runs, err = gh.RecentRuns(ctx, owner, name, workflow); err != nil {
			if e.ciNote(w, "ci_recent_runs", err.Error()) {
				e.event(ctx, w.TaskID, "fix.ci_runs_error", registry.PhaseFail, fmt.Sprintf("%s: the newest runs of %s, before starting it "+
					"after the factory's push, as %s: %s", workKey(w), workflow, as, readFailed(as, err)))
			}
			return
		}
		e.ciNote(w, "ci_recent_runs", "")
	}
	short := textx.ShortSHA(p.Head)
	if slices.ContainsFunc(runs, func(r github.WorkflowRun) bool { return r.HeadSHA == p.Head }) {
		e.event(ctx, w.TaskID, "fix.push_ci_ran", registry.PhaseInfo, fmt.Sprintf("%s: the factory pushed %s, and %s ran at it already: it "+
			"starts nothing", workKey(w), short, workflow))
		done()
		return
	}
	branch := store.Deref(ci.PR.HeadRef)
	if branch != "" && slices.ContainsFunc(runs, func(r github.WorkflowRun) bool { return r.HeadBranch == branch && !r.Done() }) {
		return // a start would cancel it: the next tick looks again
	}
	lead := workKey(w) + ": the factory pushed " + short
	batch := func(context.Context) (CIActionsClient, error) { return gh, ghErr }
	if e.startCI(ctx, &w, ci, batch, as, workflow, ciWords{
		kind:    "fix.push_ci_dispatch",
		refused: func(why string) string { return fmt.Sprintf("%s; it does not start %s: %s", lead, workflow, why) },
		failed: func(why string) string {
			return fmt.Sprintf("%s; its start of %s as %s failed: %s", lead, workflow, as, why)
		},
		started: func() string { return fmt.Sprintf("%s; started %s on the PR's branch as %s", lead, workflow, as) },
	}) {
		done()
	}
}

// identityLow says why the fix lane's GitHub calls as identity id wait
// (low), as threadsLow says it of the poll identity: magnum's record of its
// run of low budget, within its reset.
func (e *Engine) identityLow(ctx context.Context, id string) (string, bool) {
	if e.cfg.GitHub.BudgetFloor <= 0 || id == "" || e.d.Fixes == nil {
		return "", false
	}
	low, ok, err := e.d.Fixes.GitHubLow(ctx, id)
	if err != nil || !ok || !e.now().Before(low.Until) {
		return "", false
	}
	return fmt.Sprintf("github budget: %s at %d points until %s", id, low.Remaining, low.Until.Local().Format("15:04")), true
}

// ciWords are what startCI's events say: their kind (kind, kind+"_failed",
// kind+"_refused") and their words, a refusal's (startCI's reason), a
// failed start's (GitHub's status) and a start's.
type ciWords struct {
	kind    string
	refused func(why string) string
	failed  func(why string) string
	started func() string
}

// startCI starts workflow, [[repo]] ci_dispatch, on the branch of magnum's
// PR ci, PR work w's, through the client of its batch of Actions calls as
// identity as (client: had after the start's record, so a mint is no start,
// and an error there fails the start as GitHub's refusal does), and reports
// whether it decided (false: it did nothing, and its caller asks again: the
// head's file list is not read yet, or the record could not be written). It
// refuses, once per head, a PR that changes its own workflows or actions or
// whose files GitHub did not list whole, and one whose branch it does not
// know. Else it records the start (PRWork.CIDispatch) before it asks
// GitHub, and records how it ended, with an event of words: words.kind, its
// _failed (the status only: the message of GitHub's refusal can name the
// branch, the PR's text) or its _refused. The start after the factory's
// push (ciAfterPush) and the look's (lookDispatch) share it.
func (e *Engine) startCI(ctx context.Context, w *registry.PRWork, ci FixCIPR, client func(context.Context) (CIActionsClient, error), as,
	workflow string, words ciWords) bool {
	pr := ci.PR
	s := fixwork.CIStart{Head: pr.HeadSHA, Workflow: workflow}
	switch files := ci.Files; {
	case !ci.Listed || files.HeadSHA != pr.HeadSHA:
		return false // the poll lists them with its next Details read
	case slices.ContainsFunc(files.Paths, fixwork.ChangesWorkflow):
		s.Refused = "the PR changes its own workflows or actions"
	case files.Truncated:
		s.Refused = "GitHub did not list every file of the PR"
	case store.Deref(pr.HeadRef) == "":
		s.Refused = "the PR's branch is not known"
	}
	if s.Refused != "" {
		if !e.writeCIStart(ctx, w, s) {
			return false
		}
		e.event(ctx, w.TaskID, words.kind+"_refused", registry.PhaseInfo, words.refused(s.Refused))
		return true
	}
	s.At = e.now()
	if !e.writeCIStart(ctx, w, s) {
		return false
	}
	gh, err := client(ctx) // after the record: a mint is no start
	if err == nil {
		err = gh.DispatchWorkflow(ctx, ci.Repo.Owner, ci.Repo.Name, workflow, store.Deref(pr.HeadRef))
	}
	if err != nil {
		s.Failed = e.actionsFailed(as, err)
	}
	e.writeCIStart(ctx, w, s)
	if s.Failed != "" {
		e.event(ctx, w.TaskID, words.kind+"_failed", registry.PhaseFail, words.failed(s.Failed))
		return true
	}
	e.event(ctx, w.TaskID, words.kind, registry.PhaseInfo, words.started())
	return true
}

// writeCIStart records s as PR work w's start of its CI workflow
// (PRWork.CIDispatch), and reports whether it did.
func (e *Engine) writeCIStart(ctx context.Context, w *registry.PRWork, s fixwork.CIStart) bool {
	if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.CIDispatch(s) }); err != nil {
		e.log.Warn("fix lane: record the start of the PR's CI", "work", w.ID, "err", err)
		return false
	}
	w.CIDispatch = s
	return true
}

// actionsFailed is how a start as who that failed with err says it in its
// record (CIStart.Failed), never in GitHub's message: a token GitHub would
// not mint with Actions write in actionsNotGranted's words, else GitHub's
// status, a 403 with the words of an identity that cannot start workflows.
func (e *Engine) actionsFailed(who string, err error) string {
	if errors.Is(err, identity.ErrActionsNotGranted) {
		return actionsNotGranted(who)
	}
	failed := "the call failed"
	var api *github.APIError
	if errors.As(err, &api) && api.Status != 0 {
		failed = fmt.Sprintf("GitHub answered HTTP %d", api.Status)
	}
	if errors.Is(err, github.ErrForbidden) {
		need := "an App needs Actions: write, a gh login push access and the repo scope"
		if id := e.cfg.IdentityByName(who); id != nil {
			need = "a gh login needs push access and the repo scope"
			if id.Kind == "app" {
				need = "an App needs Actions: write"
			}
		}
		failed += ": " + who + " cannot start workflows, " + need + "; set [[repo]] ci_dispatch_as to an identity that can"
	}
	return failed
}

// actionsNotGranted says that GitHub would not mint App who a token with
// Actions write, and what you do about it.
func actionsNotGranted(who string) string {
	return who + " may not use Actions: grant Actions: write on the App and accept it on the installation"
}

// ciAwaitRun reads the run PR work w's start of its CI workflow made at the
// head (the engine's awaitCIRuns and dispatchedRun): while the start is
// less than settle_max old (or its run was found to run again less than
// settle_max ago: Moved) or its run was queued or running at the last read,
// and the head's stored checks miss a required check, the newest run of the
// workflow at the head that GitHub created since the start (less
// ciRunSkew) goes in the start's record (CIStart.Run). GitHub's rollup
// leaves that run out, so the CI fix reads its failure from the record
// (fixwork.CIShape3). One read a tick at most; none below the identity's
// budget floor, and a read that fails leaves the last read standing (said
// once, fix.ci_runs_error).
func (e *Engine) ciAwaitRun(ctx context.Context, w registry.PRWork, now time.Time) {
	s := w.CIDispatch
	settleMax := e.cfg.Pipeline.SettleMax.Duration
	if s.At.IsZero() || s.Failed != "" || e.cfg.CIDispatch(w.Repo) == "" ||
		!now.Before(later(s.At, s.Moved).Add(settleMax)) && !s.Run.Running() {
		return
	}
	ci, err := e.d.Fixes.FixCI(ctx, PRRef{Repo: w.Repo, Number: w.Number}, e.cfg.RequiredChecks(w.Repo))
	if err != nil || !ci.Found || ci.PR.HeadSHA != s.Head {
		return // a moved head's start was the old head's
	}
	if len(fixwork.HeadCI(ci.PR, ci.Required, ci.GitHub, e.cfg.IgnoreChecks(w.Repo), true).Missing) == 0 {
		return
	}
	as := cmp.Or(e.cfg.CIDispatchAs(w.Repo), e.pollIdentity(w))
	if _, low := e.identityLow(ctx, as); low {
		return
	}
	gh, release, err := e.d.CI.Actions(ctx, as)
	defer release()
	var runs []github.WorkflowRun
	if err == nil {
		runs, err = gh.DispatchedRuns(ctx, ci.Repo.Owner, ci.Repo.Name, s.Workflow, s.Head)
	}
	if err != nil {
		if e.ciNote(w, "ci_runs", err.Error()) {
			e.event(ctx, w.TaskID, "fix.ci_runs_error", registry.PhaseFail, fmt.Sprintf("%s: the runs of %s that the factory started at %s, read "+
				"as %s: %s", workKey(w), s.Workflow, textx.ShortSHA(s.Head), as, readFailed(as, err)))
		}
		return
	}
	e.ciNote(w, "ci_runs", "")
	for _, r := range runs { // newest first
		if r.CreatedAt.Before(s.At.Add(-ciRunSkew)) {
			continue
		}
		run := fixwork.CIRun{ID: r.ID, Status: r.Status, Conclusion: r.Conclusion}
		if s.Run == nil || *s.Run != run {
			s.Run = &run
			e.writeCIStart(ctx, &w, s)
		}
		return
	}
}
