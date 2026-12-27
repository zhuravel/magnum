package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Retry policy for failed rounds of one head.
const (
	maxAttempts    = 3
	retryBase      = time.Minute
	retryMax       = 30 * time.Minute
	busyRetry      = time.Minute
	holdRetry      = 5 * time.Minute
	closedRecheck  = 5 * time.Minute
	stopRetryDelay = time.Minute
)

func backoff(attempts int) time.Duration {
	d := retryBase
	for i := 1; i < attempts && d < retryMax; i++ {
		d *= 2
	}
	return min(d, retryMax)
}

// launch starts the round goroutine for job under the PR's reservation
// (reserve, whose context rctx is), which it drops when the round ends; ctx
// is the daemon's. A round that panics is a failed round (roundPanicked);
// the daemon goes on. Once the reservation is gone, the round's end goes on
// to the PR's fix loop (fixAfterRound, on ctx: a next fix cycle reserves the
// PR itself), then to its whiteboard (whiteboardAfterRound, which reserves
// the PR too), unless an abort, an ignore or a shutdown stopped the round.
// The end of the factory's re-review is named before, under the
// reservation (reservedRound).
func (e *Engine) launch(ctx, rctx context.Context, job *roundJob) {
	subject := prSubject(job.repo, job.pr.Number)
	e.roundTails.Add(1) // while the reservation is still held: no gap for restartBusy
	e.roundWG.Go(func() {
		defer e.roundTails.Add(-1)
		res, stopped := e.reservedRound(rctx, job, subject)
		if stopped {
			return
		}
		e.safely(ctx, "fix", subject, func() { e.fixAfterRound(ctx, job, res) }, nil)
		e.safely(ctx, "whiteboard", subject, func() { e.whiteboardAfterRound(ctx, job.pr, res) }, nil)
	})
}

// reservedRound runs the round and the stops it was given (afterRound)
// under the PR's reservation, whose context ctx is, and drops the
// reservation at the end, once the round's end is recorded for the idle
// park (workEnded). It returns the round's result and whether the round's
// context was cancelled before (stopped: an abort, an ignore or a
// shutdown). A round that was not stopped names the end of the factory's
// fix it re-reviewed (fixRefAfterRound) while it still holds the PR: no
// `magnum review` or stop the tick serves can end that fix in between and
// leave the round's own end unsaid (afterRound marked the round ended, so a
// stop is told to ask again shortly, and a review is refused as a round in
// progress).
func (e *Engine) reservedRound(ctx context.Context, job *roundJob, subject string) (res pipeline.RoundResult, stopped bool) {
	defer e.unreserve(job.pr.ID)
	defer e.workEnded(ctx, job.pr.ID)
	e.safely(ctx, "round", subject, func() { res = e.runRound(ctx, job) },
		func(ctx context.Context, msg string) { e.roundPanicked(ctx, job, msg) })
	e.safely(ctx, "round", subject, func() { e.afterRound(ctx, job.pr.ID) }, // magnum abort / ignore (abort.go)
		func(ctx context.Context, msg string) { e.stopsPanicked(ctx, e.roundStops(job.pr.ID), msg) })
	if ctx.Err() != nil {
		return res, true
	}
	// The round ended: a shutdown from here on leaves its end said.
	fctx := context.WithoutCancel(ctx)
	e.safely(fctx, "fix", subject, func() { e.fixRefAfterRound(fctx, job, res) }, nil) // fix_factory.go: the factory's re-review
	return res, false
}

// roundPanicked settles the PR of a round that panicked as a failed round:
// its runs still active end (finalizeRuns), its slot goes back to held, a
// kept approval is withdrawn as after any failed round, and the PR retries
// with a charged attempt, or needs attention once maxAttempts are spent. A
// PR the round had settled before the panic (no longer claiming or
// reviewing) keeps its state, runs and slot.
func (e *Engine) roundPanicked(ctx context.Context, job *roundJob, msg string) {
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err != nil {
		e.log.Warn("round panicked and PR is gone", "pr", job.pr.ID, "err", err)
		return
	}
	from := []string{store.PRClaiming, store.PRReviewing}
	if !slices.Contains(from, pr.State) {
		return
	}
	e.finalizeRuns(ctx, pr.ID, "the round panicked")
	if job.hasSlot {
		_ = e.st.TransitionSlot(ctx, job.slot.ID, []string{store.SlotClaimed, store.SlotBusy}, store.SlotHeld, nil)
	}
	why := "panic: " + msg
	e.keptApprovalFailed(ctx, job.repo, pr, "its round panicked")
	e.retryOrAttention(ctx, job, pr, from, claimableState(pr), why, true, time.Time{})
	e.toastRequestedFailed(ctx, job, pr, "panic", msg) // operator.go
}

// setupError is a failure before the pipeline ran.
type setupError struct {
	err      error
	pause    *pipeline.Pause
	retryAt  time.Time
	noCharge bool // not the PR's fault: the retry budget is not used
	// infra names an infrastructure failure (infra.go): dispatch pauses for
	// everything and the PR retries after the probe; probeDir is the clone
	// whose origin the probe asks.
	infra    string
	probeDir string
	// shellHold is the shell hold that failed the setup (clearShells).
	shellHold *shellHoldError
	// checkout says that the slot's checkout failed: the settle asks whether
	// the pool's other slots fail the same way (sharedSetupChecked).
	checkout bool
}

func (s *setupError) Error() string { return s.err.Error() }

// runRound prepares the slot and sessions, runs the pipeline and maps the
// result onto the PR state machine; a posted review goes straight on to
// auto-approval (autoApproveRound). It returns the round's result: an error
// one when the setup failed, a stopped one when it was interrupted.
func (e *Engine) runRound(ctx context.Context, job *roundJob) pipeline.RoundResult {
	// github_cost.go: the round's reads count under its phases, the
	// pipeline's (threads, posting, verification) under the round itself.
	ctx = github.WithOp(ctx, opRound)
	fctx := github.WithOp(context.WithoutCancel(ctx), opRoundSettle)
	in, ws, serr := e.prepare(github.WithOp(ctx, opRoundSetup), job)
	if serr != nil {
		if ctx.Err() != nil {
			e.log.Info("round setup interrupted", "pr", job.pr.ID)
			return pipeline.RoundResult{Outcome: pipeline.OutcomeStopped} // recovery on the next start re-evaluates the claiming row
		}
		if errors.Is(serr.err, errNewerCommit) {
			return e.setupMoved(fctx, job) // review_click.go
		}
		if ref, ok := e.prRefusalOf(fctx, job.pr.ID, serr.err); ok { // codex_refused.go: a Codex session of the PR holds a refusal
			return e.setupRefused(fctx, job, ref)
		}
		e.setupFailed(fctx, job, serr)
		return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: serr.Error()}
	}
	e.noteRoundKinds(job.pr.ID, in.Roles) // codex_links.go: a flag of one of their kinds ends the round in flight
	res, err := e.d.Rounds(job.pr.Identity).RunRound(ctx, in)
	e.roundReturned(job.pr.ID)          // codex_links.go: past its pipeline, its review posted or not, no flag or close stops it
	if errors.Is(err, errNewerCommit) { // review_click.go: no failure
		res.Outcome, res.Error = pipeline.OutcomeStopped, store.NewerCommit
	}
	e.finish(fctx, job, in, ws, res, err, ctx.Err() != nil)
	e.tidyRound(fctx, job, cmp.Or(res.TargetSHA, in.TargetSHA), res.Outcome, ctx.Err() != nil) // scratch.go
	if (res.Outcome == pipeline.OutcomePosted || res.Outcome == pipeline.OutcomeUnheard) && ctx.Err() == nil {
		// A review auto-approval may act on (or, after a completion that
		// heard no one, the next completion): decide now, not at the next
		// tick (an abort or a shutdown cancelled ctx: the tick decides).
		e.autoApproveRound(ctx, job.pr.ID)
	}
	return res
}

// prepare checks the PR out, starts or resumes its agents and moves the PR
// to reviewing; it returns the pipeline input.
func (e *Engine) prepare(ctx context.Context, job *roundJob) (pipeline.RoundInput, agents.Workspace, *setupError) {
	var ws agents.Workspace
	fail := func(err error) (pipeline.RoundInput, agents.Workspace, *setupError) {
		return pipeline.RoundInput{}, ws, classifySetup(err, job.pr, e.cfg, e.now())
	}
	pr := job.pr
	if e.d.Rounds == nil || e.d.Rounds(pr.Identity) == nil {
		return fail(fmt.Errorf("no round runner for identity %q", pr.Identity))
	}
	rs := roundSetup{src: e.d.Identities[pr.Identity]}
	if rs.src == nil {
		return fail(fmt.Errorf("identity %q is not configured", pr.Identity))
	}
	if e.d.Agents == nil || e.d.Slots == nil {
		return fail(errors.New("engine has no agents or slots manager"))
	}
	dryRun, err := e.dryRunRound(ctx, pr)
	if err != nil { // a dry run must never post: no round until the mode is known
		return pipeline.RoundInput{}, ws, &setupError{err: err, noCharge: true, retryAt: e.now().Add(busyRetry)}
	}

	// 1. Checkout (and a post-merge round's base, which the base branch no
	// longer gives), once the sessions that would reload the project
	// config from it are out of its way.
	fetched := ""
	if !(job.kind == kindContinue && job.target != "") && job.evalHead == "" {
		if _, fetched, err = e.parkReloading(ctx, job); err != nil {
			return fail(err)
		}
		// Never switch the slot under a command that still runs in it (a
		// cut command an earlier round's restart could not stop, one in a
		// pane the role moved away from): an own leftover is stopped, and
		// anything else holds the round (clearShells, shell_hold.go: no
		// attempt). clearShells closes the runs a crashed daemon left in
		// flight first, so magnum's own leftover there is stopped, not held.
		if job.hasSlot && job.checksOutInPlace() {
			if err := e.clearShells(ctx, pr, job.slot, holdRound); err != nil {
				return fail(err)
			}
		}
	}
	if rs.target, err = e.checkout(ctx, job, fetched); err != nil {
		return pipeline.RoundInput{}, ws, e.checkoutFailed(err, job)
	}
	if job.postMerge {
		job.mergeBase = e.postMergeBase(ctx, job, rs.target)
	}

	// 2. The roles this round runs (the watch's, per their runs and this
	// round's requests, then the ones triage keeps), then a preflight of
	// their agent kinds before starting or prompting anything.
	roles, wc, rerr := e.setupRoles(ctx, &job.watch, pr.ID) // judge_fallback.go: the flag and the factory's links read now
	if rerr != nil {
		return pipeline.RoundInput{}, ws, rerr
	}
	rs.roles, rs.withoutCodex = roles, wc
	rs.requested = e.requestedRoles(ctx, pr.ID)
	if job.deltaCheck && job.kind == pipeline.KindRereview {
		rs.delta = e.confirmDeltaCheck(ctx, job, rs.target) // nil: the round runs in full
	}
	if job.sameHead && job.kind == pipeline.KindRereview {
		rs.sameHead = e.confirmSameHead(ctx, job, rs.target) // false: the round runs in full
	}
	if job.factoryRound != nil && job.kind == pipeline.KindRereview {
		e.settleFactoryRound(ctx, job, &rs) // local_check.go: the local check, or the prior round of a full re-review
	}
	job.ciRed = job.ciRed && rs.sameHead // a newer head: its round reads its CI, and counts
	switch job.kind {
	case pipeline.KindRereview:
		rs.fullPass = job.fullPass != ""
	case kindContinue:
		rs.fullPass = e.fullPassRunning(ctx, pr.ID) // a paused full pass goes on as one
	}
	e.planCompletion(ctx, job, &rs) // complete.go
	e.planAudit(ctx, job, &rs)      // audit.go
	if job.kind != kindContinue && job.evalHead == "" && !rs.judgeOnly() {
		rs.requested = append(rs.requested, e.rerunRoles(ctx, job, rs.roles, rs.target)...)
	}
	if rs.toRun, err = pipeline.RolesToRun(ctx, e.st, e.cfg, pr, rs.roles, rs.requested, job.kind); err != nil {
		return fail(err)
	}
	if len(rs.toRun) == 0 {
		return fail(fmt.Errorf("watch %s has no judge among its roles", job.watch.Owner))
	}
	switch {
	case rs.reruns():
		// A completion: the judge and the roles the review it completes went
		// without, no triage; the watch's other roles stay the round's
		// candidates, whose reports of that review stand.
		rs.toRun = pipeline.CompletionRoles(rs.roles, rs.toRun, rs.complete.rerun())
	case rs.judgeOnly():
		// A delta check, a local check, or a re-review of the same head: the
		// judge alone, no triage.
		rs.roles, rs.toRun = judgeAlone(rs.roles), judgeAlone(rs.toRun)
	case job.evalStored:
		// A judge-only replay: the judge alone as in a same-head round, no
		// triage, on the reviewers' stored reports, which the round's roles
		// still name (pipeline.RoundInput.StoredReports).
		rs.toRun = judgeAlone(rs.toRun)
	default:
		// A small diff may not need every reviewer ([triage]): what is
		// dropped here is neither preflighted nor started.
		e.triage(ctx, job, &rs)
	}
	if serr := e.preflight(ctx, agentKinds(rs.toRun)); serr != nil {
		return pipeline.RoundInput{}, ws, serr
	}

	// 3. Workspace and agents, and the round's kind.
	var serr *setupError
	if ws, serr = e.startSessions(ctx, job, &rs); serr != nil {
		return pipeline.RoundInput{}, ws, serr
	}
	// The round's end names it (fixRefAfterRound); a continue, its paused
	// round's (keepLocalCheck).
	job.localChecked = rs.localCheck || (job.kind == kindContinue && job.fixRef != nil && job.fixRef.LocalCheck)

	// 4. State: slot busy, PR reviewing (a new round counts for the throttle).
	if serr := e.enterReviewing(ctx, job, rs.kind); serr != nil {
		return pipeline.RoundInput{}, ws, serr
	}
	e.finalizeStaleRuns(ctx, pr.ID)
	e.delKV(ctx, kvPRFreshParkBusy(pr.ID), kvPRReloadQuit(pr.ID)) // the round started: its fresh park's busy tries and its wait for a quit are over
	if rs.kind != kindContinue {
		e.noteDeltaCheckRound(ctx, pr.ID, rs.delta, rs.target) // a continue keeps the paused round's
		e.noteFullPassRound(ctx, pr.ID, rs.fullPass)
		e.noteAuditRound(ctx, pr.ID, rs.auditPass)        // audit.go
		e.startCompletion(ctx, pr.ID, &rs, job.startedAt) // complete.go
	}
	switch {
	case rs.kind == kindContinue:
		rs.replies = e.continuedReplies(ctx, pr, rs.target)
	case rs.sameHead && job.replies > 0:
		rs.replies = job.replies
		e.noteReplyRound(ctx, pr.ID, rs.target, rs.replies, job.startedAt)
	case rs.sameHead && job.ciRed:
		rs.ciRed = true
		e.noteCIRound(ctx, pr.ID, rs.target, job.startedAt) // ci_red.go
	}
	e.planApprovalHold(ctx, job, &rs, dryRun)       // approval_hold.go
	e.planApprovalGates(ctx, job, &rs, dryRun)      // approval_gates.go
	e.planReviewApprovalLine(ctx, job, &rs, dryRun) // review_approval_line.go

	in := e.roundInput(ctx, job, rs, ws, dryRun)
	e.sidebar(ctx, ws.WorkspaceID, map[string]string{"magnum": "reviewing " + textx.ShortSHA(rs.target)})
	names := roleNames(rs.toRun)
	what := rs.kind + " round"
	data := map[string]any{"slot": job.slot.Name, "kind": rs.kind, "target_sha": rs.target, "roles": names, "requested": rs.requested,
		"post_merge": job.postMerge}
	if rs.delta != nil {
		what = deltaCheckLabel(rs.delta.Lines)
		data["delta_check"], data["delta_lines"], data["delta_files"] = true, rs.delta.Lines, len(rs.delta.Files)
	} else if d, ok := e.roundDelta(ctx, job, &rs); ok {
		// A re-review in full or a recovery: the size of the commits since
		// the review, kept in the registry for whoever asks later how big
		// the pushes magnum re-reviews are. delta_check stays a check's.
		data["delta_lines"], data["delta_files"] = d.Lines, d.Files
		if d.Partial {
			data["delta_partial"] = true
		}
	}
	what = noteFactoryRound(rs, what, data) // local_check.go
	what = e.noteSameHead(ctx, job, rs, what, data)
	if rs.replies > 0 && rs.kind != kindContinue {
		what, data["replies"] = replyLabel(rs.replies), rs.replies
	}
	if rs.ciRed {
		what, data["ci_red"] = what+" (CI red after the review)", true
	}
	switch {
	case rs.fullPass && rs.kind == kindContinue:
		what, data["full_pass"] = what+" (full pass)", true
	case rs.fullPass:
		what, data["full_pass"], data["full_pass_reason"] = fullReReviewLabel, true, job.fullPass
		if job.fullPassRule == fullPassApproval {
			data["before_approval"] = true
		}
	case rs.auditPass && rs.kind == kindContinue:
		what, data["audit_pass"] = what+" (audit pass)", true
	case rs.auditPass:
		what, data["audit_pass"], data["audit_areas"] = auditReReviewLabel, true, len(rs.audit)
	}
	if job.approvalHold != "" {
		data["approval_hold"] = true
	}
	if job.noApproval != "" {
		data["no_approval"] = true
	}
	if job.postMerge {
		what = "post-merge " + what
	}
	if rs.withoutCodex.changed() {
		data["without_codex"] = true
	}
	if !dryRun {
		e.noteWithoutCodex(ctx, prSubject(job.repo, pr.Number), pr.ID, rs.target, rs.roles, rs.withoutCodex) // budget_fallback.go
	}
	e.event(ctx, "info", prSubject(job.repo, pr.Number), "engine.round_start",
		fmt.Sprintf("%s in %s at %s: %s", what, job.slot.Name, textx.ShortSHA(rs.target), strings.Join(names, ", ")), data)
	return in, ws, nil
}

// roundSetup is what prepare learns on its way to the pipeline input.
type roundSetup struct {
	src       identity.Source
	target    string        // the commit the round reviews
	roles     []config.Role // the watch's roles
	requested []string      // roles requested for this round
	toRun     []config.Role // the roles that run (pipeline.RolesToRun)
	// withoutCodex is what the Codex hard cap changed in roles
	// (budget_fallback.go: cappedRoles), said once the round starts.
	withoutCodex withoutCodex
	kind         string // the round's kind once the judge's conversation is known
	round        int    // the round number a continue keeps (0 = the pipeline's next)
	// delta is the delta check the round runs (confirmDeltaCheck); nil = a
	// round of every role that runs.
	delta *pipeline.DeltaCheck
	// sameHead: the round re-reviews the reviewed head, the judge alone
	// (confirmSameHead), or with the roles a completion runs.
	sameHead bool
	// factory is the factory's local round the round writes for its judge
	// (settleFactoryRound, pipeline.RoundInput.FactoryRound; nil = none),
	// and localCheck says whether the round is the local check: the judge
	// alone builds on it (local_check.go).
	factory    *pipeline.FactoryRound
	localCheck bool
	// complete: the round completes a clean review that went without some
	// reviewers' reports (roundJob.complete; pipeline.RoundInput.Complete),
	// or continues such a round.
	complete *completion
	// freshJudge: the judge alone started in a fresh session on purpose,
	// because its prompt cache was cold (coldJudge) or its session served
	// its max_session_rounds (renewRoles); the reviewers kept theirs.
	freshJudge bool
	// renew: the other roles started in a fresh session because theirs
	// served their max_session_rounds (renewRoles), with the round's
	// prompts and effort.
	renew []string
	// replies: the round is a reply round (pipeline.RoundInput.Replies), or
	// continues one.
	replies int
	// ciRed: the round is a judge check of the head's red CI
	// (pipeline.RoundInput.CIRed; ci_red.go).
	ciRed bool
	// fullPass: the round is a scheduled full pass (fullpass.go): a
	// re-review the dispatcher made one (roundJob.fullPass), whose roles all
	// start fresh and which runs as a recovery, or a continue of a paused
	// one (pipeline.RoundInput.FullPass).
	fullPass bool
	// auditPass: the round is an audit pass (audit.go): a re-review the
	// dispatcher made one (roundJob.audit) with the areas its judge probes
	// first (audit; pipeline.RoundInput.Audit), whose sessions all start
	// fresh and which runs as a recovery with a fresh judge, or a continue
	// of a paused one (no areas: the paused turn has them).
	auditPass bool
	audit     []pipeline.AuditArea
}

// judgeOnly reports whether the round runs its judge alone: a delta check,
// a local check or a re-review of the same head.
func (rs *roundSetup) judgeOnly() bool { return rs.delta != nil || rs.localCheck || rs.sameHead }

// checksOutInPlace reports whether the round's checkout happens in the slot
// it already has (Slots.Checkout), rather than in a per-PR worktree created
// or recreated for it.
func (job *roundJob) checksOutInPlace() bool {
	return job.hasSlot && !(job.slot.Kind == store.SlotKindPerPR && slices.Contains(recreatedPerPR, job.slot.State))
}

// checkout checks the PR's head out in its slot (a per-PR worktree is
// created, or recreated, first) and returns the commit the round reviews:
// the one the fetch found, which may be newer than the radar's; fetched is
// the head parkReloading fetched for it already ("" = the checkout
// fetches). A continue keeps the paused round's target.
func (e *Engine) checkout(ctx context.Context, job *roundJob, fetched string) (string, error) {
	pr := job.pr
	if job.kind == kindContinue && job.target != "" {
		return job.target, e.offeredHead(ctx, job, job.target)
	}
	if job.evalHead != "" {
		return job.evalHead, nil // RunEval's caller checked the pinned head out
	}
	if err := e.offeredHead(ctx, job, fetched); err != nil {
		return "", err
	}
	var pool config.Pool
	if job.pool != nil {
		pool = *job.pool
	}
	if !job.checksOutInPlace() {
		sl, err := e.d.Slots.CreatePRWorktree(ctx, job.watch, job.repo.FullName(), pr, pr.HeadSHA)
		if err != nil {
			return "", fmt.Errorf("per-PR worktree: %w", err)
		}
		job.slot, job.hasSlot = sl, true
	} else if err := e.checkoutHead(ctx, job, pr, pool, pr.HeadSHA, fetched); err != nil {
		return "", fmt.Errorf("checkout in %s: %w", job.slot.Name, err)
	}
	sl, err := e.st.SlotByID(ctx, job.slot.ID)
	if err != nil {
		return "", err
	}
	job.slot = sl
	target := deref(sl.CheckedOutSHA)
	if target == "" {
		target = pr.HeadSHA
	}
	if err := e.offeredHead(ctx, job, target); err != nil {
		return "", err
	}
	e.headFetched(target) // the clone has it now: its links are read again (planApprovalGates)
	if target != pr.HeadSHA {
		e.event(ctx, "info", prSubject(job.repo, pr.Number), "round.head_moved", fmt.Sprintf("GitHub head moved to %s; reviewing that", textx.ShortSHA(target)), nil)
	}
	return target, nil
}

// checkoutHead checks target out in the round's slot: the head fetched
// already when parkReloading fetched one (Slots.CheckoutFetched, no second
// fetch), else through the checkout's own fetch.
func (e *Engine) checkoutHead(ctx context.Context, job *roundJob, pr store.PR, pool config.Pool, target, fetched string) error {
	if fetched != "" {
		return e.d.Slots.CheckoutFetched(ctx, job.slot, pr, pool, target, fetched)
	}
	return e.d.Slots.Checkout(ctx, job.slot, pr, pool, target)
}

// startSessions gives the roles that run their panes (one workspace) and
// starts or resumes their agents, the judge first, then settles the round's
// kind in rs: a judge without its conversation re-reads the history
// (recovery, or initial before any review; a delta check or a same-head
// re-review stays one, checkFresh), a full pass parks every session and
// starts every role fresh at its full effort, as a recovery (fullpass.go),
// and a continue that became a full round starts the other roles too.
func (e *Engine) startSessions(ctx context.Context, job *roundJob, rs *roundSetup) (agents.Workspace, *setupError) {
	var ws agents.Workspace
	fail := func(err error) (agents.Workspace, *setupError) {
		return ws, classifySetup(err, job.pr, e.cfg, e.now())
	}
	pr := job.pr
	fresh, why := false, "" // why: what made the sessions fresh, for the events
	if v, _ := e.getKV(ctx, store.KVPRFresh(pr.ID)); v != "" {
		fresh, why = true, "fresh sessions were requested"
	}
	// A full pass starts every role fresh and reviews the whole PR again,
	// as a recovery (fullpass.go).
	fullPass := rs.fullPass && job.kind == pipeline.KindRereview
	if fullPass {
		fresh, why = true, "a full pass"
		e.event(ctx, "info", prSubject(job.repo, pr.Number), "round.full_pass",
			"full pass: "+job.fullPass+": every role starts in a fresh session and reviews the whole PR",
			map[string]any{"reason": job.fullPass, "rule": job.fullPassRule, "full_pass_every": e.cfg.Pipeline.FullPassEvery})
	}
	// An audit pass starts every session fresh too, and runs as a recovery
	// with a fresh judge: the reviewers re-review the delta (audit.go).
	if rs.auditPass && job.kind == pipeline.KindRereview {
		fresh, why, rs.freshJudge = true, "an audit pass", true
		e.auditStarted(ctx, job, rs)
	}
	// Sessions post as the identity their panes were created for; a PR whose
	// identity changed since (watch config, magnum review --as) must not
	// continue in them, or the review is posted by the wrong login.
	if v := e.sessionsIdentity(ctx, pr.ID); v != "" && v != pr.Identity {
		fresh, why = true, fmt.Sprintf("identity %s → %s", v, pr.Identity)
		e.event(ctx, "info", prSubject(job.repo, pr.Number), "pr.identity_changed", why+": starting fresh sessions", nil)
	}
	if fresh {
		if err := e.parkFresh(ctx, pr); err != nil { // fresh_park.go: a second try after an agent did not quit parks hard
			return fail(fmt.Errorf("park for a fresh start: %w", err))
		}
	}
	env, err := e.paneEnv(ctx, job, rs.src, rs.target)
	if err != nil {
		return fail(err)
	}
	label := fmt.Sprintf("%s#%d", job.repo.Name, pr.Number)
	if job.evalHead != "" {
		label = evalWorkspaceLabel(job.repo.Name, pr.Number)
	}
	if ws, err = e.ensureWorkspace(ctx, pr, job.slot.Path, env, label, rs.toRun); err != nil {
		return fail(fmt.Errorf("workspace: %w", err))
	}
	e.setKV(ctx, store.KVPRSessionsIdentity(pr.ID), pr.Identity)
	effort := effortOf(job.kind)
	switch {
	case fullPass:
		effort = effortFull // every role reviews the whole PR, as in a first review
	case rs.judgeOnly() && e.hasOwnReview(ctx, pr, rs.src.Login()):
		effort = effortCheck // a fresh judge checks the delta, or the same head, too (checkFresh)
	}
	if !fresh {
		if why, err = e.renewRoles(ctx, job, rs, rs.toRun); err != nil {
			return fail(err) // session_rotate.go
		}
	}
	if !fresh && !rs.freshJudge {
		var cold string
		if rs.freshJudge, cold, err = e.coldJudge(ctx, job, rs); err != nil {
			return fail(err) // judge_fresh.go
		} else if rs.freshJudge {
			why = cold
		}
	}
	recovered := false
	if ws, recovered, err = e.startRoles(ctx, pr, ws, job.slot.Path, env, rs.toRun, fresh, rs.freshJudge, rs.renew, effort); err != nil {
		return fail(err)
	}

	rs.kind, rs.round = job.kind, 0
	if rs.kind == kindContinue {
		rs.round = job.round
	}
	if (recovered || fullPass) && rs.kind != pipeline.KindInitial {
		rs.round = 0
		rs.kind = pipeline.KindRecovery
		if deref(pr.ReviewedSHA) == "" {
			rs.kind = pipeline.KindInitial
		}
	}
	full := job.kind == kindContinue && rs.kind != kindContinue
	if rs.judgeOnly() && rs.kind != pipeline.KindRereview && !e.checkFresh(ctx, job, rs, effort, cmp.Or(why, "the judge's session is gone")) {
		roles, _, serr := e.setupRoles(ctx, &job.watch, pr.ID) // judge_fallback.go: the flag and the factory's links read now
		if serr != nil {
			return ws, serr
		}
		rs.delta, rs.sameHead, rs.roles, full = nil, false, roles, true
		rs.dropLocalCheck("its judge starts in a fresh session, with no review of this PR's identities on record to build on")
	}
	if full {
		// The continued round (or the judge alone, or a completion) became a
		// full one: the other roles that run need their panes and agents
		// too, and it completes nothing.
		rs.complete, job.complete = nil, nil
		all, err := pipeline.RolesToRun(ctx, e.st, e.cfg, pr, rs.roles, rs.requested, rs.kind)
		if err != nil {
			return fail(err)
		}
		extra := slices.DeleteFunc(all, func(r config.Role) bool {
			return slices.ContainsFunc(rs.toRun, func(x config.Role) bool { return x.Name == r.Name })
		})
		if serr := e.preflight(ctx, agentKinds(extra)); serr != nil {
			return ws, serr
		}
		if !fresh {
			if _, err := e.renewRoles(ctx, job, rs, extra); err != nil {
				return fail(err) // a continue renews none
			}
		}
		if ws, _, err = e.startRoles(ctx, pr, ws, job.slot.Path, env, extra, fresh, false, rs.renew, effortOf(rs.kind)); err != nil {
			return fail(err)
		}
		rs.toRun = append(rs.toRun, extra...)
	}
	return ws, nil
}

// enterReviewing moves the slot to busy and the PR from claiming to
// reviewing; a round other than a continue records its start for the
// throttle (last_round_started_at; a reply round that ends replied gives
// it back, onReplied), and an automatic one (neither forced
// nor requested nor a reply round, which reply_min_interval spaces, nor a
// judge check of red CI, one per failed check and head, nor a completion,
// at most maxCompletions per head) counts against the daily cap
// (rounds_today), unless it continues a round that counted already
// (roundJob.continued).
func (e *Engine) enterReviewing(ctx context.Context, job *roundJob, kind string) *setupError {
	pr := job.pr
	if err := e.st.TransitionSlot(ctx, job.slot.ID, []string{store.SlotClaimed, store.SlotHeld, store.SlotBusy}, store.SlotBusy, nil); err != nil {
		return classifySetup(fmt.Errorf("slot %s to busy: %w", job.slot.Name, err), pr, e.cfg, e.now())
	}
	now := e.now()
	day := store.DayKey(now)
	counted := kind != kindContinue && !job.continued && !pr.Forced && !job.requested && job.replies == 0 && !job.ciRed && job.complete == nil
	err := e.st.TransitionPR(ctx, pr.ID, []string{store.PRClaiming}, store.PRReviewing, func(u *store.PRUpdate) {
		u.Set("last_error", nil)
		if kind != kindContinue {
			u.Set("last_round_started_at", now)
		}
		switch {
		case !counted:
		case deref(pr.RoundsDay) == day:
			u.Inc("rounds_today", 1)
		default:
			u.Set("rounds_today", 1)
			u.Set("rounds_day", day)
		}
	})
	if err != nil {
		_ = e.st.TransitionSlot(ctx, job.slot.ID, []string{store.SlotBusy}, store.SlotHeld, nil)
		return &setupError{err: fmt.Errorf("PR to reviewing: %w", err), noCharge: true}
	}
	if kind != kindContinue {
		job.recordStart(day, now, pr.LastRoundStartedAt, counted)
	}
	return nil
}

// roundInput builds the pipeline input from the PR as it is now (reviewing):
// base ref and merge base, and for a re-review the previous review, its
// time and whether the head was force-pushed since.
func (e *Engine) roundInput(ctx context.Context, job *roundJob, rs roundSetup, ws agents.Workspace, dryRun bool) pipeline.RoundInput {
	cur, err := e.st.PRByID(ctx, job.pr.ID)
	if err != nil {
		cur = job.pr
	}
	base := prBase(job.repo, cur)
	in := pipeline.RoundInput{
		PR: cur, Repo: job.repo, SlotPath: job.slot.Path, Round: rs.round, Kind: rs.kind,
		TargetSHA: rs.target, BaseRef: base, Roles: rs.roles, Requested: rs.requested, MovedFrom: ws.MovedFrom,
		ContinueRunID: job.continueRunID, DryRun: dryRun, PostMerge: job.postMerge,
		NotesPath: e.roundNotes(job.repo), Readiness: e.readinessPlan(ctx, job, rs.kind), DeltaCheck: rs.delta, FactoryRound: rs.factory,
		SameHead: rs.sameHead, Replies: rs.replies,
		CIRed:   rs.ciRed,
		OwnPass: e.cfg.JudgeOwnPassFor(&job.watch) == config.OwnPassParallel, Related: e.cfg.RelatedFor(&job.watch),
		ColdJudge:    rs.freshJudge && rs.kind == pipeline.KindRecovery,
		FullPass:     rs.fullPass,
		Audit:        rs.audit,
		HoldApproval: job.approvalHold != "",
		NoApproval:   job.noApproval,
		NoRereview:   job.postMerge || e.nextPushSkipped(ctx, job.watch, cur, rs.target),
		ApprovalLine: job.reviewApprovalLine,
	}
	if job.ciGated {
		in.CIGate = e.judgeCIGate(job)
	}
	if job.click != nil {
		in.BeforeJudge = e.stillOffered(job) // review_click.go
	}
	if rs.complete != nil {
		in.Complete = e.completionInput(ctx, job, rs, base) // complete.go
	}
	if job.evalHead != "" {
		in.Blind = true
		if !job.evalNotes {
			in.NotesPath = ""
		}
		if job.evalStored {
			in.StoredReports, in.Round = true, evalReportsRound // the seeded reviewer runs' round (seedEvalReports)
		}
	}
	if rs.kind != kindContinue {
		in.ContinueRunID = ""
		in.RestartJudge = e.restartJudge(job, rs, ws)
		in.MaxRestarts, in.DispatchedHead = e.cfg.Daemon.MaxRoundRestarts, job.pr.HeadSHA
		if job.evalHead != "" || job.postMerge || rs.judgeOnly() {
			// A pinned head, or a merged one, never moves; a delta check
			// measured its commits, and a same-head judge re-decides its
			// review of the head it checked out.
			in.MaxRestarts = 0
		}
		if job.kind == kindContinue {
			in.DispatchedHead = rs.target // a continue that became a full round kept the paused round's checkout
		}
		if job.click != nil {
			in.MaxRestarts = max(1, in.MaxRestarts) // the round looks for a push, and switchHead ends it on one
		}
		in.Switch = e.switchHead(job, rs, base, ws)
	}
	in.FormerLogins = e.formerLogins(ctx, cur)
	reviewed := ""
	if rev := deref(cur.ReviewedSHA); rev != "" && rs.kind != pipeline.KindInitial {
		reviewed = rev
		in.Previous = e.previousReview(ctx, cur, rs.src.Login(), in.FormerLogins)
		if cur.ReviewedAt != nil {
			in.Since = *cur.ReviewedAt
		}
	}
	in.BaseSHA, in.ForcePushed = e.headContext(ctx, job.slot.Path, base, reviewed, rs.target)
	if l := job.local; l != nil {
		// The factory's base, whatever the checkout's base branch says:
		// post-review anchors on that local diff (--local-base).
		in.BaseSHA, in.Local = l.base, &pipeline.Local{DescriptionFile: l.description, TicketFile: l.ticket, RemergeFile: l.remerge}
	}
	if sinceReview(rs.kind) && job.evalHead == "" {
		in.BaseMerged = e.baseMerged(ctx, job, reviewed, rs.target)
	}
	if job.postMerge {
		in.BaseSHA = job.mergeBase // origin/<base> may hold the merged head: postMergeBase
	}
	return in
}

// restartJudge is a round's RoundInput.RestartJudge: the judge's session
// was gone at its own pass's or its candidates prompt (its start adopted an
// agent that was quitting, say, or herdr never registered the agent it
// launched), so its session row, when still live, is marked lost and
// the judge starts again in its pane the way startRoles started it: fresh
// unless the round re-reviews in the judge's conversation, at the same
// effort (judgeEffort). nil when the round has no agent judge.
//
// The PR's flag is read first, now (codexFlagNow: its own, or the links'):
// on a PR flagged for the judge's kind since the round started, or while
// the flag or the links cannot be read, no judge of that kind starts, and
// the round ends through the stop of stopLinkedRounds (stopRoundFlagged),
// so the PR goes back in line for the fallback judge. A judge of another
// kind starts again as before.
func (e *Engine) restartJudge(job *roundJob, rs roundSetup, ws agents.Workspace) func(context.Context) error {
	i := slices.IndexFunc(rs.toRun, func(r config.Role) bool { return r.Judge && r.IsAgent() })
	if i < 0 {
		return nil
	}
	judge, pr := rs.toRun[i], job.pr
	fresh, effort := rs.kind != pipeline.KindRereview, judgeEffort(effortOf(job.kind), rs.freshJudge)
	return func(ctx context.Context) error {
		if f, ok := e.codexFlagNow(ctx, pr.ID); ok && judge.AgentKind() == cmpKind(f.Kind) {
			e.stopRoundFlagged(pr.ID, f)
			why := "the PR is flagged (" + f.Short() + ")"
			if f.unread {
				why = f.SkipReason()
			}
			return fmt.Errorf("%s runs on %s, and %s: it does not start again, and the round ends", judge.Name, f.Who(), why)
		}
		if s, err := e.st.LiveSessionByPRRole(ctx, pr.ID, judge.Name); err == nil {
			err := e.st.TransitionSession(ctx, s.ID, []string{store.SessionStarting, store.SessionLive}, store.SessionLost, nil)
			if err != nil && !errors.Is(err, store.ErrConflict) {
				return fmt.Errorf("mark the gone %s session lost: %w", judge.Name, err)
			}
		}
		_, err := e.ensureAgent(ctx, pr, judge, ws, fresh, effort) // the pipeline records round.judge_restarted
		return err
	}
}

// sinceReview: a round of kind reviews the commits since the previous
// review (a re-review, or a recovery whose fresh judge rebuilds it), so its
// prompts are told when they merged the base branch (baseMerged).
func sinceReview(kind string) bool {
	return kind == pipeline.KindRereview || kind == pipeline.KindRecovery
}

// baseMerged reports whether the commits from reviewed to target have a
// merge commit (comparePush as the watch's poll identity, usually this
// tick's comparison triage or the rerun made): the push merged a branch
// in, usually the base, so the re-review prompts compare the PR's own diff
// before and after it (pipeline.RoundInput.BaseMerged). Unknown (no
// client, a failed call) is false.
func (e *Engine) baseMerged(ctx context.Context, job *roundJob, reviewed, target string) bool {
	if reviewed == "" || reviewed == target {
		return false
	}
	gh := e.gh(job.watch.PollIdentity)
	if gh == nil {
		return false
	}
	pc, err := e.comparePush(ctx, gh, job.repo, reviewed, target)
	if err != nil {
		e.log.Info("base merge: compare failed; the re-review reads the commits since the review", "pr", job.pr.ID, "err", err)
		return false
	}
	return pc.Merge
}

// headContext is target's merge base with the base branch ("" when unknown)
// and whether reviewed, the previous review's commit ("" = none), is no
// longer an ancestor of target (a force push).
func (e *Engine) headContext(ctx context.Context, slotPath, base, reviewed, target string) (baseSHA string, forcePushed bool) {
	if e.d.Git == nil {
		return "", false
	}
	if mb, err := e.d.Git.MergeBase(ctx, slotPath, "origin/"+strings.TrimPrefix(base, "origin/"), target); err == nil {
		baseSHA = mb
	}
	if reviewed != "" && reviewed != target {
		mb, err := e.d.Git.MergeBase(ctx, slotPath, reviewed, target)
		forcePushed = err != nil || mb != reviewed
	}
	return baseSHA, forcePushed
}

// switchHead is a round's RoundInput.Switch: a push arrived while its
// reviewers ran, so the round's slot checks the new head out through
// Slots.Checkout (whose guard knows magnum's own earlier switch). Checkout
// refuses a busy slot, so the slot is held for it and busy again after,
// whatever the outcome; the round's reservation keeps evictions and other
// rounds away meanwhile. The sessions that would reload the project config
// from the checkout are parked first (parkReloading) and those of the
// round's roles resumed after it, so the restart prompts them on the new
// head with what it allows.
func (e *Engine) switchHead(job *roundJob, rs roundSetup, base string, ws agents.Workspace) func(context.Context, string) (pipeline.Switched, error) {
	kind, workspaceID := rs.kind, ws.WorkspaceID
	return func(ctx context.Context, sha string) (pipeline.Switched, error) {
		if err := e.offeredHead(ctx, job, sha); err != nil {
			return pipeline.Switched{}, err
		}
		if err := e.st.TransitionSlot(ctx, job.slot.ID, []string{store.SlotBusy}, store.SlotHeld, nil); err != nil {
			return pipeline.Switched{}, fmt.Errorf("slot %s to held for the checkout: %w", job.slot.Name, err)
		}
		defer func() {
			if err := e.st.TransitionSlot(context.WithoutCancel(ctx), job.slot.ID, []string{store.SlotHeld}, store.SlotBusy, nil); err != nil {
				e.log.Warn("restart: slot back to busy", "slot", job.slot.Name, "err", err)
			}
		}()
		pr, err := e.st.PRByID(ctx, job.pr.ID)
		if err != nil {
			return pipeline.Switched{}, err
		}
		var pool config.Pool
		if job.pool != nil {
			pool = *job.pool
		}
		parked, fetched, err := e.parkReloading(ctx, job)
		if err != nil {
			return pipeline.Switched{}, err
		}
		if err := e.checkoutHead(ctx, job, pr, pool, sha, fetched); err != nil {
			return pipeline.Switched{}, fmt.Errorf("checkout in %s: %w", job.slot.Name, err)
		}
		// The restart prompts every role on the same session: resume the
		// ones parked for the checkout, which now decide with the new head.
		for _, role := range rs.toRun {
			if slices.Contains(parked, role.Name) {
				effort := effortOf(kind)
				if role.Judge && rs.freshJudge {
					effort = judgeEffort(effortOf(job.kind), true) // as startRoles started it
				}
				if _, err := e.ensureAgent(ctx, pr, role, ws, false, effort); err != nil {
					return pipeline.Switched{}, fmt.Errorf("resume %s after the checkout: %w", role.Name, err)
				}
			}
		}
		sl, err := e.st.SlotByID(ctx, job.slot.ID)
		if err != nil {
			return pipeline.Switched{}, err
		}
		job.slot = sl
		out := pipeline.Switched{TargetSHA: cmp.Or(deref(sl.CheckedOutSHA), sha)}
		reviewed := ""
		if kind != pipeline.KindInitial {
			reviewed = deref(pr.ReviewedSHA)
		}
		out.BaseSHA, out.ForcePushed = e.headContext(ctx, sl.Path, base, reviewed, out.TargetSHA)
		if sinceReview(kind) {
			out.BaseMerged = e.baseMerged(ctx, job, reviewed, out.TargetSHA)
		}
		e.sidebar(ctx, workspaceID, map[string]string{"magnum": "reviewing " + textx.ShortSHA(out.TargetSHA)})
		return out, nil
	}
}

// previousReview is the PR's last review as the pipeline's Previous: the
// commit and time of the latest magnum review (the re-review's diff base),
// with the review id and event only when that review was posted by login,
// the identity posting now, or by one of former, the logins the PR posted
// as before its identity migrated: their reviews are the round's own
// history, marked Former so the pipeline never dismisses them with its own
// credentials. After `magnum review --as <other>` the latest review may
// belong to another login; the newest review an own login posted stands in
// (or none).
func (e *Engine) previousReview(ctx context.Context, pr store.PR, login string, former []string) *pipeline.PreviousReview {
	prev := &pipeline.PreviousReview{ID: deref(pr.LastReviewID), Event: deref(pr.LastReviewEvent), SHA: deref(pr.ReviewedSHA),
		Login: deref(pr.LastReviewLogin)}
	if pr.ReviewedAt != nil {
		prev.SubmittedAt = *pr.ReviewedAt
	}
	prev.Former = slices.ContainsFunc(former, func(f string) bool { return github.SameAccount(prev.Login, f) })
	if v, ok := e.getKV(ctx, KVPRManualVerdict(pr.ID)); ok && prev.ID != 0 && v == strconv.FormatInt(prev.ID, 10) {
		prev.Manual = true
	}
	if prev.ID == 0 || login == "" {
		return prev
	}
	// A run records the login in its configured (REST) form, so a user "x"
	// and the App "x[bot]" are told apart: neither's review is the other's.
	isFormer := func(l string) bool {
		return !github.SameAccount(l, login) && slices.ContainsFunc(former, func(f string) bool { return github.SameAccount(l, f) })
	}
	own := func(l string) bool { return github.SameAccount(l, login) || isFormer(l) }
	runs, err := e.st.RunsByPR(ctx, pr.ID)
	if err != nil {
		return prev
	}
	var lastBy string
	var newest *store.Run
	for i := range runs {
		r := runs[i]
		if r.ReviewID == nil || *r.ReviewID == 0 {
			continue
		}
		if *r.ReviewID == prev.ID {
			lastBy = r.ReviewerLogin
		}
		if own(r.ReviewerLogin) && (newest == nil || *r.ReviewID > *newest.ReviewID) {
			newest = &r
		}
	}
	if lastBy == "" || own(lastBy) {
		if lastBy != "" {
			prev.Login, prev.Former = lastBy, isFormer(lastBy)
		}
		return prev // posted by an own login (or no record says otherwise)
	}
	prev.ID, prev.Event, prev.Login, prev.Former = 0, "", "", false
	if newest != nil {
		prev.ID, prev.Event, prev.Login, prev.Former = *newest.ReviewID, deref(newest.ReviewEvent), newest.ReviewerLogin, isFormer(newest.ReviewerLogin)
	}
	return prev
}

// preflight checks that the agent kinds are logged in; a logged-out kind is
// a setup failure that pauses it (not charged to the PR). A check that could
// not run is only logged.
func (e *Engine) preflight(ctx context.Context, kinds []string) *setupError {
	for _, kind := range kinds {
		err := e.d.Agents.Preflight(ctx, kind)
		switch {
		case err == nil:
		case isLogin(err):
			return &setupError{err: err, noCharge: true,
				pause: &pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: kind, Detail: err.Error()}}
		default:
			e.log.Warn("preflight could not run", "tool", kind, "err", err)
		}
	}
	return nil
}

// startEffort is the effort a round starts its agents at (ensureAgent).
type startEffort int

const (
	// effortFull: every role at its effort.
	effortFull startEffort = iota
	// effortRereview (a re-review round): at the roles' rereview effort
	// (config.Role.EffortFor), except a judge without a conversation to
	// resume: its round becomes a recovery, which re-reads the history at
	// the full effort.
	effortRereview
	// effortCheck: the judge at its rereview effort, in a fresh session
	// too. A delta check or a same-head re-review that may run with a
	// fresh judge (checkFresh) reviews the delta alone either way; a
	// re-review whose judge starts fresh on purpose (its prompt cache is
	// cold, coldJudge, or its session served its max_session_rounds,
	// renewRoles; startRoles) reviews the commits since the earlier
	// reviews, which it reads from GitHub.
	effortCheck
)

// effortOf is the start effort of a round of kind.
func effortOf(kind string) startEffort {
	if kind == pipeline.KindRereview {
		return effortRereview
	}
	return effortFull
}

// startRoles gives every role a pane in ws (EnsurePane for one the
// workspace lacks) and starts or resumes the agent roles' agents, the judge
// first, at effort (see startEffort; once the judge had to start fresh, the
// other roles start at their full effort: the round becomes a recovery).
// freshJudge starts the judge alone fresh (its prompt cache is cold,
// coldJudge, or its session served its max_session_rounds, renewRoles), at
// its rereview effort in a re-review (judgeEffort): the others keep their
// conversations and effort, since they re-review as before
// (pipeline.RoundInput.ColdJudge). renew names the other roles started
// fresh because their sessions served their max_session_rounds, at the
// round's effort. recovered is true when the judge started without a
// conversation to resume.
func (e *Engine) startRoles(ctx context.Context, pr store.PR, ws agents.Workspace, slotPath string, env map[string]string, roles []config.Role, fresh, freshJudge bool, renew []string, effort startEffort) (agents.Workspace, bool, error) {
	recovered := false
	for _, role := range judgeFirst(roles) {
		if ws.Panes[agents.Role(role.Name)] == "" {
			var err error
			if ws, err = e.ensurePane(ctx, pr, ws, slotPath, env, role); err != nil {
				return ws, false, fmt.Errorf("%s pane: %w", role.Name, err)
			}
		}
		if role.IsShell() {
			continue
		}
		at := effort
		if role.Judge {
			at = judgeEffort(effort, freshJudge)
		}
		renewed := role.Judge && freshJudge || slices.Contains(renew, role.Name)
		freshStart, err := e.ensureAgent(ctx, pr, role, ws, fresh || renewed, at)
		if err != nil {
			return ws, false, fmt.Errorf("start %s: %w", role.Name, err)
		}
		if role.Judge && freshStart {
			recovered = true
			if !freshJudge {
				effort = effortFull
			}
		}
	}
	return ws, recovered, nil
}

// judgeEffort is the start effort of a round's judge: a re-review's judge
// that starts fresh on purpose (freshJudge: its prompt cache is cold, or
// its session served its max_session_rounds) starts at its rereview effort
// (effortCheck), as the pipeline prompts it (pipeline.RoundInput.ColdJudge),
// since the earlier reviews cover the rest of the PR; a judge whose
// conversation is lost re-reads the history at its full effort
// (effortRereview's rule).
func judgeEffort(effort startEffort, freshJudge bool) startEffort {
	if freshJudge && effort == effortRereview {
		return effortCheck
	}
	return effort
}

// judgeFirst is roles with the judge moved to the front.
func judgeFirst(roles []config.Role) []config.Role {
	out := make([]config.Role, 0, len(roles))
	for _, r := range roles {
		if r.Judge {
			out = append(out, r)
		}
	}
	for _, r := range roles {
		if !r.Judge {
			out = append(out, r)
		}
	}
	return out
}

// ensureAgent starts (or resumes, or adopts) an agent role's agent unless
// its session is already live. freshStart is true when the agent started
// without a conversation to resume (ResumeID is "" for a kind with
// session_source "none"). The agent starts at effort (startEffort). A live
// session keeps the effort it started with; the prompt asks for the round's
// (pipeline). A Codex role reads the PR's Codex sessions first, its session
// live or not (each round's setup), and again before the fresh start after
// a failed resume (prRefusal): one that holds a refusal starts nothing and
// gets no round, and the error is an *agents.RefusedError. A conversation
// to resume that holds a refusal, from before a clear of the PR's flag, is
// never resumed: the role starts fresh (resumeHoldsRefusal).
func (e *Engine) ensureAgent(ctx context.Context, pr store.PR, role config.Role, ws agents.Workspace, fresh bool, effort startEffort) (bool, error) {
	// codex_refused.go: a Codex role starts, resumed or fresh, or is used
	// live, only once none of the PR's Codex sessions holds a refusal.
	if err := e.codexRefusal(ctx, pr.ID, role.AgentKind()); err != nil {
		return false, err
	}
	if s, err := e.st.LiveSessionByPRRole(ctx, pr.ID, role.Name); err == nil && s.State == store.SessionLive && deref(s.AgentName) != "" {
		return false, nil
	}
	pane := ws.Panes[agents.Role(role.Name)]
	if pane == "" {
		return false, fmt.Errorf("no pane for %s", role.Name)
	}
	resume := ""
	if !fresh {
		resume, _ = e.d.Agents.ResumeID(ctx, pr.ID, agents.Role(role.Name))
	}
	if refused, err := e.resumeHoldsRefusal(ctx, pr.ID, role, resume); err != nil {
		return false, err
	} else if refused {
		e.log.Info("the conversation to resume holds a Codex refusal from before the PR's flag was cleared; starting fresh",
			"pr", pr.ID, "role", role.Name)
		resume = ""
	}
	release, err := e.waitStart(ctx, role.AgentKind() == agents.KindCodex)
	if err != nil {
		return false, err
	}
	defer release()
	at := func(resume string) config.Role {
		r := role
		if effort == effortCheck || effort == effortRereview && (resume != "" || !role.Judge) {
			r.Effort = role.EffortFor(true)
		}
		return r
	}
	err = e.d.Agents.StartAgent(ctx, pr, at(resume), pane, resume)
	if err != nil && resume != "" {
		e.log.Warn("resume failed; starting fresh", "pr", pr.ID, "role", role.Name, "err", err)
		if err := e.codexRefusal(ctx, pr.ID, role.AgentKind()); err != nil {
			return false, err
		}
		return true, e.d.Agents.StartAgent(ctx, pr, at(""), pane, "")
	}
	return resume == "", err
}

// paneEnv is the non-secret environment of the PR's workspace: the
// identity's gh selection, the pool's slot env (or, for a per-PR worktree,
// WT_BRANCH=magnum-pr-<N> with the outranking name variables blanked and the
// [[repo]] env, the same environment its setup hooks ran with) and MAGNUM_*
// context.
func (e *Engine) paneEnv(ctx context.Context, job *roundJob, src identity.Source, target string) (map[string]string, error) {
	env := map[string]string{}
	idEnv, err := src.Env(ctx)
	if err != nil {
		return nil, fmt.Errorf("identity %s env: %w", src.Name(), err)
	}
	maps.Copy(env, idEnv)
	maps.Copy(env, e.slotEnv(job))
	idCfg := e.cfg.IdentityByName(src.Name())
	env["MAGNUM_PR_URL"] = job.pr.URL
	env["MAGNUM_IDENTITY"] = src.Kind()
	env["MAGNUM_REVIEWER_LOGIN"] = src.Login()
	env["MAGNUM_SELF_LOGIN"] = e.selfLogin(job.watch)
	nf, be := e.cfg.VerdictsFor(job.repo.FullName(), idCfg) // [[repo]] override, else the identity's policy
	env["MAGNUM_NO_FINDINGS_EVENT"] = nf
	env["MAGNUM_BLOCKING_EVENT"] = be
	env["MAGNUM_REPORT_DIR"] = e.d.Layout.ReviewDir(job.repo.Owner, job.repo.Name, job.pr.Number, target)
	return env, nil
}

// slotEnv is the environment of the job's checkout: its pool's env for a
// pool slot, the [[repo]] env of a per-PR worktree (WT_BRANCH included),
// for a local round the one its caller gave (LocalRound.Env: the factory's
// copy's own, so its roles use the copy's databases, or an eval replay's
// case worktree's), and for a replay the one its caller prepared the
// checkout with (EvalCase.CheckoutEnv), when it gave one.
func (e *Engine) slotEnv(job *roundJob) map[string]string {
	switch {
	case job.local != nil:
		return maps.Clone(job.local.env)
	case job.evalEnv != nil:
		return maps.Clone(job.evalEnv)
	case job.pool != nil && job.slot.Kind == store.SlotKindPool:
		return job.pool.SlotEnv(job.slot.Name)
	case job.slot.Kind == store.SlotKindPerPR:
		return slots.PerPREnv(e.cfg.RepoFor(job.repo.FullName()), job.pr.Number, job.slot.Path, job.slot.MainClone)
	}
	return nil
}

// readinessPlan is the round's readiness step: the repository's prepare
// commands and ready probes (config.Config.ReadinessFor), run with the
// checkout's environment (slotEnv), after the pool's reset_db when the pool
// slot's databases carry another schema than the checkout's
// (Slots.CheckSchema; a pool that is slots.LazySchema, so not with
// reset_db_on_schema_change off). The reset has the release's budget
// (slots.ResetDBTimeout), apart from ready_timeout; the slot's schema is
// unknown until it passed (ForgetSchema, then Loaded records the
// checkout's); a reset MySQL refused with 3730 empties the slot's databases
// (Recreate) and runs once more, and one that lost its connection does once
// the pool's services answer (ServicesDown). A continue runs no readiness step, so no
// check either.
func (e *Engine) readinessPlan(ctx context.Context, job *roundJob, kind string) pipeline.ReadinessPlan {
	r := e.cfg.ReadinessFor(job.repo.FullName())
	plan := pipeline.ReadinessPlan{Prepare: r.Prepare, Ready: r.Ready, Timeout: r.Timeout, Env: e.slotEnv(job)}
	p := job.pool
	if p == nil || job.slot.Kind != store.SlotKindPool || kind == kindContinue || !slots.LazySchema(*p) || e.d.Slots == nil {
		return plan
	}
	slot := job.slot
	subject := "slot:" + slot.Name
	check, err := e.d.Slots.CheckSchema(ctx, slot, *p)
	if err != nil {
		e.log.Warn("schema check failed; reloading", "slot", slot.Name, "err", err)
		check = slots.SchemaCheck{Need: true, Why: "the schema could not be compared"}
	}
	if !check.Need {
		plan.SchemaNote = check.Why
		e.event(ctx, "info", subject, "slot.schema_unchanged", check.Why, map[string]any{"pr": prSubject(job.repo, job.pr.Number), "sha": check.SHA})
		return plan
	}
	if err := e.d.Slots.ForgetSchema(ctx, slot); err != nil {
		e.log.Warn("forget the slot's schema", "slot", slot.Name, "err", err)
	}
	plan.ResetDB, plan.ResetDBTimeout = p.ResetDB, slots.ResetDBTimeout
	plan.SchemaNote = "reloading the schema: " + check.Why
	plan.Loaded = func(ctx context.Context) {
		if err := e.d.Slots.RecordSchema(ctx, slot, check); err != nil {
			e.log.Warn("record the slot's schema", "slot", slot.Name, "err", err)
		}
	}
	pr := job.repo.FullName() + "#" + strconv.Itoa(job.pr.Number)
	pool := *p
	plan.ResetFailed = func(ctx context.Context, cause string) { e.resetFailed(ctx, slot, pool, pr, cause) }
	plan.Recreate = func(ctx context.Context) error { return e.d.Slots.RecreateDatabases(ctx, slot, pool) }
	plan.ServicesDown = func(ctx context.Context) string { return e.d.Services.PoolDown(ctx, e.cfg, pool) }
	plan.NoServices = e.d.Services == nil || len(services.ForPool(e.cfg, pool, e.d.Services.MySQL())) == 0
	return plan
}

// resetFailed counts a round (of pr) whose schema reset failed in slot
// (Slots.ResetFailed; the release breaks the slot once
// slots.BreakAfterResetFailures rounds in a row failed it): a
// slot.schema_reset_failed event each time, a warning from the second on,
// and one urgent toast when the count reaches the break, with the cause
// (the failed command's last line) and the repair. Before it, the judges
// of every round in the slot worked around the same failed reset and
// nothing told the operator. A reset that failed while a service of the
// machine pool needs is down (a fresh probe decides: services.go) is the
// machine's, not the slot's: it counts nothing, toasts nothing (the toast's
// fix, a repair, is the wrong one), and one slot.schema_reset_waits event
// names the service; the slot keeps its unknown schema, so its next round
// reloads once the service answers.
func (e *Engine) resetFailed(ctx context.Context, slot store.Slot, pool config.Pool, pr, cause string) {
	if s, st, down := e.poolServiceDownNow(ctx, pool); down {
		e.event(ctx, "warn", "slot:"+slot.Name, "slot.schema_reset_waits",
			fmt.Sprintf("the schema reset failed while %s (%s): it counts nothing toward the slot's break; the next round reloads once it answers",
				services.Down(s, st.Cause), pr), map[string]any{"pr": pr, "service": s.String()})
		return
	}
	whole := cause // what two slots' failures are compared by
	cause = clipCause(cause)
	n, err := e.d.Slots.ResetFailed(ctx, slot, whole)
	if err != nil {
		e.log.Warn("count the slot's failed schema reset", "slot", slot.Name, "err", err)
		return
	}
	if n <= 0 { // a dry run counts nothing
		return
	}
	level := "info"
	if n >= slots.BreakAfterResetFailures {
		level = "warn"
	}
	e.event(ctx, level, "slot:"+slot.Name, "slot.schema_reset_failed",
		fmt.Sprintf("the schema reset failed in %s in a row (%s): %s", textx.Count(n, "round", "rounds"), pr, cause),
		map[string]any{"rounds": n, "pr": pr})
	if n == slots.BreakAfterResetFailures && !e.setups.holdsLine(ctx, slot, whole) { // shared_setup.go: its one alert says it
		e.urgent("schema_reset:"+slot.Name, "magnum: schema reset failing in "+slot.Name,
			fmt.Sprintf("slot %s: the schema reset failed in two rounds (%s); it breaks at its release, then `magnum slots repair %s`",
				slot.Name, cause, slot.Name), attentionWindow)
	}
}

// finalizeStaleRuns closes runs earlier rounds left behind (a crash, a
// pause): pending → abandoned, sent ones → failed. Without this they would
// count as active forever and block the close-grace release.
func (e *Engine) finalizeStaleRuns(ctx context.Context, prID int64) {
	e.finalizeRuns(ctx, prID, "superseded by a new round")
}

// finalizeRuns closes the PR's active runs: pending → abandoned, sent ones
// → failed with why.
func (e *Engine) finalizeRuns(ctx context.Context, prID int64, why string) {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		return
	}
	for _, r := range runs {
		switch r.State {
		case store.RunPending:
			_ = e.st.TransitionRun(ctx, r.ID, []string{store.RunPending}, store.RunAbandoned, nil)
		case store.RunSubmitted, store.RunWorking, store.RunEnded:
			sent := []string{store.RunSubmitted, store.RunWorking, store.RunEnded}
			_ = e.st.TransitionRun(ctx, r.ID, sent, store.RunFailed, func(u *store.RunUpdate) {
				u.Set("error", why)
			})
		}
	}
}

// classifySetup maps a setup failure onto the retry policy.
func classifySetup(err error, pr store.PR, cfg *config.Config, now time.Time) *setupError {
	se := &setupError{err: err}
	var hold *shellHoldError
	switch {
	case errors.As(err, &hold):
		// A command keeps a shell pane in the slot busy: no attempt, the
		// hold's own backoff, and needs_attention once it lasted 15 minutes.
		se.noCharge, se.retryAt, se.shellHold = true, hold.retryAt, hold
	case errors.Is(err, agents.ErrHumanActive):
		// The cooldown's end, or a whole cooldown from now without a start.
		se.noCharge, se.retryAt = true, cfg.Daemon.CooldownUntil(cmp.Or(pr.HumanActiveAt, &now))
	case errors.Is(err, agents.ErrBusy):
		se.noCharge, se.retryAt = true, now.Add(busyRetry)
	case errors.Is(err, errPlaceRebinding):
		// The bound place is gone (pane_move.go): new rounds wait for the
		// rebind, and the round goes on after the restart.
		se.noCharge, se.retryAt = true, now.Add(busyRetry)
	case errors.Is(err, store.ErrConflict):
		se.noCharge, se.retryAt = true, now.Add(busyRetry)
	default:
		if _, ok := slots.AsHold(err); ok {
			se.retryAt = now.Add(holdRetry)
		}
	}
	return se
}

// checkoutFailed classifies a failed checkout: an infrastructure failure
// (checkoutInfra) is not the PR's, everything else goes through
// classifySetup. One that several slots of its pool share is settled before
// either (sharedSetupChecked): it holds the pool, not every repository's
// rounds.
func (e *Engine) checkoutFailed(err error, job *roundJob) *setupError {
	if errors.Is(err, errNewerCommit) {
		return &setupError{err: err, noCharge: true}
	}
	if cause := e.checkoutInfra(err, job.pr.ID, job.slot.Name, job.slot.Path); cause != "" {
		dir := cmp.Or(job.slot.MainClone, deref(job.repo.ClonePath))
		if dir == "" && job.pool != nil {
			dir = job.pool.MainClone
		}
		return &setupError{err: fmt.Errorf("infrastructure (%s): %w", cause, err), noCharge: true, infra: cause, probeDir: dir, checkout: true}
	}
	se := classifySetup(err, job.pr, e.cfg, e.now())
	se.checkout = true
	return se
}

// dryRunRound reports whether the PR's next round is a `magnum review
// --dry-run` round: its marker (store.KVPRDryRun) is set and the forced request
// that set it is still pending. A marker without a pending forced request is
// stale (its round ended) and is removed, so an automatic round never
// inherits it. A read error is returned: the caller must not start a round
// that might post.
func (e *Engine) dryRunRound(ctx context.Context, pr store.PR) (bool, error) {
	_, ok, err := e.st.GetKV(ctx, store.KVPRDryRun(pr.ID))
	if err != nil {
		return false, fmt.Errorf("read the dry-run marker: %w", err)
	}
	if ok && !pr.Forced {
		e.delKV(ctx, store.KVPRDryRun(pr.ID))
		return false, nil
	}
	return ok, nil
}

// sidebar publishes display-only workspace tokens (best effort), in the
// herdr session of magnum's panes (Deps.Sidebar).
func (e *Engine) sidebar(ctx context.Context, workspaceID string, tokens map[string]string) {
	if e.d.DryRun || e.d.Sidebar == nil || workspaceID == "" || routedWorkspace(workspaceID) { // watch_move.go
		return
	}
	if err := e.d.Sidebar(ctx, workspaceID, tokens); err != nil {
		e.log.Debug("sidebar tokens", "err", err)
	}
}

// sessionsIdentity is the identity the PR's sessions were created for: the
// kv written at workspace creation, else (sessions from before that key
// existed) the identity of the PR's latest run.
func (e *Engine) sessionsIdentity(ctx context.Context, prID int64) string {
	if v, _ := e.getKV(ctx, store.KVPRSessionsIdentity(prID)); v != "" {
		return v
	}
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil || len(runs) == 0 {
		return ""
	}
	return runs[len(runs)-1].Identity // oldest first
}
