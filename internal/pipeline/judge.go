package pipeline

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// judgeReadLines covers the judge's final MAGNUM_RESULT line plus its
	// closing summary.
	judgeReadLines = 200
	// verifyAttempts bounds GitHub read retries during verification.
	verifyAttempts = 3
	// verifyNetRetry is the wait before verification asks GitHub once more
	// after a network failure outlasted verifyAttempts reads.
	verifyNetRetry = 30 * time.Second
	// clockSkew widens "posted after the prompt" for marker-less reviews.
	clockSkew = 2 * time.Minute
)

// verdict is the judge's turn turned into a round outcome.
type verdict struct {
	final   bool // false: nothing posted, no result, healthy -> nudge
	outcome string
	err     error
	review  *postedReview
	result  *judgeResult
	replies []PostedReply // a reply round's replies (OutcomeReplied)
	pause   *Pause
	// modelLimit: the turn ended on its model's own limit. The verdict is
	// the usage limit it was before per-model limits existed; runJudge first
	// tries a fallback model (modelFallback).
	modelLimit *agents.Health
	// refusal: the turn was refused (OutcomeRefused, refused.go).
	refusal *Refusal
}

// postedReview is the review verification found.
type postedReview struct {
	id     int64
	url    string
	commit string
	state  string
	leak   string // the login that posted it when it is not the reviewer
	body   string // the review's body as GitHub shows it ("" = not read)
	// duplicates are the reviewer's other submitted reviews carrying the
	// run's marker (the kept one is the first), pending its unsubmitted
	// drafts carrying it (see handleDuplicates).
	duplicates, pending []int64
}

// runJudge prompts the judge, waits for its turn, verifies the result and
// nudges once when it stopped without one. A turn that ended on its model's
// own limit continues on the kind's fallback models first (modelFallback;
// a kind that cannot switch pauses as on a usage limit), and one the network
// cut off is asked to go on, which is no nudge (judgeNext).
func (rd *round) runJudge(ctx context.Context, run store.Run) (RoundResult, error) {
	in := rd.in
	marker := rd.marker(run)
	rd.mu.Lock()
	rd.res.JudgeRunID = marker
	rd.mu.Unlock()

	jd := rd.judgeData(run, marker)
	rd.evidenceFile = jd.EvidenceFile
	rd.post = agents.PostReviewArgs(jd)
	rd.clearEvidence(ctx, jd.EvidenceFile) // evidence.go
	rd.recordMissing(ctx, jd.Reports)      // auto-approval and a continue read it (missing_reports.go)
	rd.mu.Lock()
	rd.res.JudgePromptedAt = rd.r.now() // the threads and comments it re-decides are those up to now
	rd.mu.Unlock()
	rd.addEarlier(ctx, &jd) // earlier.go
	rd.addThreads(ctx, &jd)
	rd.addDeltaCheck(ctx, &jd)
	if err := rd.addFactoryRound(ctx, &jd); err != nil { // factory_round.go: a local check never judges alone without it
		rd.finishRun(ctx, run.ID, store.RunFailed, OutcomeError, err.Error())
		return rd.done(ctx, OutcomeError, err)
	}
	rd.addAudit(ctx, &jd) // audit.go
	rd.addRelated(ctx, &jd)
	rd.addRepeatPaths(ctx, &jd) // repeat_paths.go
	cur := rd.registryPR(ctx)   // one read of its checks: the failing checks' and the CI gate's
	rd.addFailingChecks(ctx, &jd, cur)
	ciGate := rd.applyCIGate(ctx, &jd, cur) // approval_gates.go
	rd.mu.Lock()
	rd.res.NoApproval = jd.NoApproval // the review this prompt posts is a comment the gates asked for
	rd.mu.Unlock()
	rd.addProjectDeclined(ctx, &jd)
	rd.ownPassPhase(&jd)
	rd.snapshotNotes()
	text, err := rd.r.Agents.RolePrompt(rd.judge, judgePrompt(in.Kind), jd)
	if err != nil {
		rd.finishRun(ctx, run.ID, store.RunFailed, OutcomeError, err.Error())
		return rd.done(ctx, OutcomeError, fmt.Errorf("pipeline: judge prompt: %w", err))
	}
	rd.noteEarlier(jd, text)
	msg := fmt.Sprintf("prompting %s (run %s, %s)", rd.judge.Name, run.ID, in.Kind)
	if jd.Phase != "" {
		msg = fmt.Sprintf("prompting %s for the candidates (run %s, %s; its own pass in %s)", rd.judge.Name, run.ID, in.Kind, agents.OwnFindingsFile)
		if jd.OwnFindingsMissing {
			msg = fmt.Sprintf("prompting %s for the candidates (run %s, %s); its own pass left no %s: it does the pass now", rd.judge.Name, run.ID, in.Kind, agents.OwnFindingsFile)
		}
	}
	full, commentOnly := rd.owner+"/"+rd.name, in.PostMerge || jd.SelfAuthored
	usual, _ := JudgeEvents(rd.r.Config, full, &rd.idCfg, rd.author(), commentOnly)
	if usual != jd.NoFindingsEvent {
		switch missing := missingReports(jd.Reports); {
		case len(missing) > 0:
			msg += fmt.Sprintf("; no %s this round, a report is missing: %s", usual, strings.Join(missing, ", "))
		case in.HoldApproval:
			msg += fmt.Sprintf("; no %s this round: a full pass of the whole PR follows before approval (approve_after_full_pass)", usual)
		default:
			msg += fmt.Sprintf("; no %s this round: %s", usual, jd.NoApproval)
		}
	}
	if policy, _ := rd.r.Config.VerdictsFor(full, &rd.idCfg); !commentOnly && policy != usual {
		msg += fmt.Sprintf("; no %s: the auto-approval author lists (auto_approve_skip_authors, auto_approve_authors) or team_authors keep this author's PRs from an approval", policy)
	}
	data := map[string]any{"run": run.ID, "marker": marker, "reports": jd.Reports, "no_findings_event": jd.NoFindingsEvent, "phase": jd.Phase}
	if jd.NoApproval != "" {
		data["no_approval"] = jd.NoApproval
	}
	if ciGate != "" {
		data["ci_gate"] = ciGate // the CI state the approval's CI gate decided by
	}
	rd.event(ctx, "info", "round.judge", msg, data)
	markers := []string{marker}
	if marker != run.ID {
		markers = append(markers, run.ID)
	}
	ids := map[string]bool{marker: true, run.ID: true}
	t := rd.submitAndWait(ctx, run, text, rd.timeout(rd.judge), jd.ResultFile, ids)
	if judgeGone(t) && rd.in.RestartJudge != nil && ctx.Err() == nil {
		// The judge's session was gone, or herdr never registered the
		// agent its start launched: start it once more and send the
		// prompt again, the reports as they are, rather than throw away
		// the reviewers' work.
		if nrun, ntext, err := rd.judgeAgain(ctx, run, t, &jd); err != nil {
			t.err = errors.Join(t.err, err)
		} else {
			run, text, marker = nrun, ntext, jd.RunID
			markers = []string{marker}
			if marker != run.ID {
				markers = append(markers, run.ID)
			}
			ids = map[string]bool{marker: true, run.ID: true}
			t = rd.submitAndWait(ctx, run, text, rd.timeout(rd.judge), jd.ResultFile, ids)
		}
	}

	runIDs := []string{run.ID}
	since := rd.start
	if cur, err := rd.r.Store.RunByID(context.WithoutCancel(ctx), run.ID); err == nil && cur.SubmittedAt != nil {
		since = *cur.SubmittedAt
	}
	asks := judgeAsks{began: since} // go_on.go
	since = since.Add(-clockSkew)

	anchor := marker // locates the last prompt in the pane text
	var tried []string
	for {
		v := rd.judgeVerdict(ctx, t, jd.ResultFile, markers, ids, since, anchor)
		for v.modelLimit != nil && t.kind == waitEnded {
			next, nanchor, nrun, ok := rd.modelFallback(ctx, rd.judge, t, *v.modelLimit, &tried, jd.ResultFile, jd.ResultFile, ids, false)
			if !ok {
				break
			}
			runIDs = append(runIDs, nrun)
			t, anchor = next, nanchor
			v = rd.judgeVerdict(ctx, t, jd.ResultFile, markers, ids, since, anchor)
		}
		if v.final && v.outcome == OutcomeTimeout {
			rd.stopJudge(ctx, t.run)
		}
		v = rd.loginVerdict(ctx, t, v) // login_wait.go
		if v.final {
			return rd.finalizeJudge(ctx, runIDs, v)
		}
		te, step := rd.judgeNext(ctx, t, &asks) // go_on.go: a judge the network cut off keeps its one nudge
		switch step {
		case judgeLook:
			continue
		case judgeStopped:
			return rd.finalizeJudge(ctx, runIDs, verdict{final: true, outcome: OutcomeStopped, result: v.result, err: ctx.Err()})
		case judgeGivesUp:
			return rd.finalizeJudge(ctx, runIDs, verdict{final: true, outcome: OutcomeNeedsAttention, result: v.result, err: asks.noResult(te)})
		}
		nrun, err := rd.newRun(ctx, rd.judge, store.RunNudge)
		if err != nil {
			return rd.finalizeJudge(ctx, runIDs, verdict{final: true, outcome: OutcomeError, err: err})
		}
		ntext, err := rd.r.Agents.RolePrompt(rd.judge, config.PromptNudge, jd)
		if err != nil {
			return rd.finalizeJudge(ctx, append(runIDs, nrun.ID), verdict{final: true, outcome: OutcomeError, err: err})
		}
		limit := rd.timeout(rd.judge)
		if step == judgeGoOn {
			ntext, limit = cutOffText+" "+ntext, asks.left(limit, rd.r.now())
			rd.wentOn(ctx, rd.judge, t.run, *nrun, te)
		} else {
			rd.mu.Lock()
			rd.res.Nudged = true
			rd.mu.Unlock()
			rd.event(ctx, "warn", "round.nudge", fmt.Sprintf("the judge stopped without a result; nudging (run %s)", nrun.ID),
				map[string]any{"run": nrun.ID, "marker": marker})
		}
		runIDs = append(runIDs, nrun.ID)
		ids[nrun.ID] = true
		t = rd.submitAndWait(ctx, *nrun, ntext, limit, jd.ResultFile, ids)
		anchor = marker
	}
}

// judgeAgain is the candidates prompt's one restart of a judge it found gone
// (judgeGone, turn t of run, prompted from jd): the judge starts again
// (restartJudge) in a new judge run, and the run that never reached it is
// replaced, abandoned unsent as a push's restart replaces it, so the
// engine's crash recovery (latestJudge) and the search for an unverified
// review (findUnverified) both take the new run's id for the review's
// marker, which jd carries from now on (a nudge quotes it too); the prompt
// is rendered once more for the new run, its reports and files as they are.
func (rd *round) judgeAgain(ctx context.Context, run store.Run, t turn, jd *agents.JudgeData) (store.Run, string, error) {
	what := "its prompt"
	if jd.Phase == agents.PhaseCandidates {
		what = "its candidates prompt"
	}
	nrun, err := rd.restartJudge(ctx, t.err, what, run.Kind)
	if err != nil {
		return store.Run{}, "", err
	}
	err = rd.r.Store.TransitionRun(context.WithoutCancel(ctx), run.ID, []string{store.RunPending, store.RunFailed}, store.RunAbandoned,
		func(u *store.RunUpdate) { u.Set("outcome", refusedStatus(t.err)) })
	if err != nil && !errors.Is(err, store.ErrConflict) { // a refused prompt's run is abandoned already
		rd.logErr(ctx, err, "pipeline: replace judge run %s: %v", run.ID, err)
	}
	marker := rd.marker(nrun)
	rd.mu.Lock()
	rd.res.JudgeRunID = marker
	rd.mu.Unlock()
	jd.RunID = marker
	text, err := rd.r.Agents.RolePrompt(rd.judge, judgePrompt(rd.in.Kind), *jd)
	if err != nil {
		rd.finishRun(ctx, nrun.ID, store.RunFailed, OutcomeError, err.Error())
		return store.Run{}, "", fmt.Errorf("pipeline: judge prompt: %w", err)
	}
	return nrun, text, nil
}

// marker is the run id the round's review carries: the paused run's for a
// continued turn, an earlier unverified run's on this head (unverified.go),
// else run's, the judge's run of the round.
func (rd *round) marker(run store.Run) string {
	switch {
	case rd.in.Kind == KindContinue && rd.in.ContinueRunID != "":
		return rd.in.ContinueRunID
	case rd.unverified != "":
		// An earlier review on this head may be on GitHub: the judge looks
		// for its marker before posting (unverified.go).
		return rd.unverified
	}
	return run.ID
}

// judgePrompt is the judge's prompt kind for a round kind.
func judgePrompt(kind string) string {
	switch kind {
	case KindRereview:
		return config.PromptRereview
	case KindContinue:
		return config.PromptContinue
	case KindRecovery:
		return config.PromptRecovery
	}
	return config.PromptInitial
}

// judgeVerdict decides what one judge turn produced: GitHub first (the
// oracle), then the result file / MAGNUM_RESULT line, then pane health
// after anchor (the turn's prompt).
func (rd *round) judgeVerdict(ctx context.Context, t turn, resultFile string, markers []string, ids map[string]bool, since time.Time, anchor string) verdict {
	switch {
	case t.kind == waitCancelled:
		return verdict{final: true, outcome: OutcomeStopped, err: t.err}
	case t.kind == waitRefused || t.unsent:
		// refused.go: a Codex session that holds a refusal took nothing, or
		// the judge's restart found one in a Codex session of the PR.
		if h, ok := sendRefusal(t.err); ok {
			ref := refusal(rd.judge, t.run.ID, h)
			return verdict{final: true, outcome: OutcomeRefused, refusal: &ref, err: &refusedError{ref}}
		}
		if t.kind == waitRefused {
			return verdict{final: true, outcome: OutcomeError, err: fmt.Errorf("pipeline: judge prompt refused: %w", t.err)}
		}
		if errors.Is(t.err, agents.ErrBlocked) {
			return verdict{final: true, outcome: OutcomeBlocked, err: t.err}
		}
		return verdict{final: true, outcome: OutcomeError, err: fmt.Errorf("pipeline: judge prompt failed: %w", t.err)}
	}
	if v, ok := rd.helperRefusedVerdict(ctx, t); ok { // refused.go
		return v
	}

	text := ""
	if s, ok := rd.judgeSession(ctx, t.run); ok {
		if out, err := rd.r.Agents.ReadRecent(context.WithoutCancel(ctx), s, judgeReadLines); err == nil {
			text = out
		} else {
			rd.logErr(ctx, err, "pipeline: read judge pane: %v", err)
		}
	}
	res, hasRes := readResultFile(resultFile)
	if hasRes && res.RunID != "" && !ids[res.RunID] {
		rd.warn(ctx, "ignoring %s written for run %s", resultFile, res.RunID)
		hasRes = false
	}
	if !hasRes {
		res, hasRes = parseResultLine(text, ids)
	}
	v := verdict{}
	if hasRes {
		v.result = &res
		rd.warnScope(ctx, res)
	}

	if !rd.in.DryRun {
		found, err := askAgainOnNetwork(ctx, rd, "the review", func() (*postedReview, error) {
			return rd.findReview(ctx, markers, res, since)
		})
		if err != nil {
			if ctx.Err() != nil {
				return verdict{final: true, outcome: OutcomeStopped, err: ctx.Err()}
			}
			return verdict{final: true, outcome: OutcomeError, result: v.result, err: fmt.Errorf("%w: %w", errUnverified, err)}
		}
		if found != nil {
			v.final, v.review = true, found
			if found.leak != "" {
				v.outcome = OutcomeIdentityLeak
				v.err = fmt.Errorf("review %d carrying the run's marker was posted as %q, not %q", found.id, found.leak, rd.login)
			} else {
				v.outcome = OutcomePosted
			}
			return v
		}
		if rd.replyRound() {
			if rv, ok := rd.repliedVerdict(ctx, markers, v.result); ok {
				return rv
			}
		}
	}

	if hasRes {
		v.final = true
		blocker := res.Blocker
		switch res.Status {
		case statusDryRun:
			if rd.in.DryRun {
				v.outcome = OutcomeDryRun
				return v
			}
			v.outcome, v.err = OutcomeNeedsAttention, errors.New("the judge wrote a dry-run result for a live round")
		case statusHeld:
			v.outcome, v.err = rd.heldVerdict(res, markers[0])
		case statusReplied:
			v.outcome = OutcomeNeedsAttention
			switch {
			case rd.in.DryRun:
				v.err = errors.New("the judge reported replies in a dry run")
			default:
				v.err = errors.New("the judge answered in its threads, but this round asked for a review")
			}
		case statusPosted:
			v.outcome = OutcomeNeedsAttention
			if rd.in.DryRun {
				v.err = errors.New("the judge reported a posted review in a dry run")
			} else {
				v.err = fmt.Errorf("the judge reported review %d as posted, but GitHub shows no review by %s with the run's marker", res.ReviewID, rd.login)
			}
		case statusBlocked:
			if rd.replyRound() && !rd.in.DryRun && foreignThreadBlock(blocker) {
				// One release: a judge on the skill before 2026-10-16 wrote
				// blocked when post-review refused its replies to threads
				// magnum did not start; such a round answered nothing.
				rd.warn(ctx, "the judge wrote blocked over replies to threads it did not start (a judge on the old skill): the reply round answered nothing")
				v.outcome = OutcomeReplied
				return v
			}
			v.outcome, v.err = OutcomeBlocked, reason("judge blocked", blocker)
		case statusIdentityError:
			v.outcome, v.err = OutcomeIdentityError, reason("judge identity check failed", blocker)
		case statusClosed:
			v.outcome, v.err = OutcomeClosed, reason("the judge found the PR closed", blocker)
		case statusStopped:
			v.outcome, v.err = OutcomeStopped, reason("the judge stopped", blocker)
		case statusError:
			v.outcome, v.err = OutcomeError, reason("the judge reported an error", blocker)
		default:
			v.outcome, v.err = OutcomeNeedsAttention, fmt.Errorf("unknown judge status %q", res.Status)
		}
		return v
	}

	h := rd.classifyAfter(rd.judge.AgentKind(), text, anchor)
	if h.Kind == agents.HealthOK && t.kind == waitEnded {
		if r, ok := rd.rolloutRefusal(ctx, rd.judge, t.run); ok { // the pane scrolled past it
			h = r
		}
	}
	if h.Kind == agents.HealthRefused {
		ref := refusal(rd.judge, t.run.ID, h)
		return verdict{final: true, outcome: OutcomeRefused, refusal: &ref, err: &refusedError{ref}}
	}
	var limit *agents.Health
	if h.Kind == agents.HealthModelLimit {
		ml := h
		limit = &ml
		h = asUsageLimit(h)
	}
	switch h.Kind {
	case agents.HealthUsageLimit, agents.HealthLoginRequired, agents.HealthOverloaded:
		p := &Pause{Kind: string(h.Kind), Tool: rd.judge.AgentKind(), Detail: h.Detail, Proven: true, ProvenAt: rd.stoppedAt(t), RunID: t.run.ID}
		if h.ResetAt != nil {
			p.Until = *h.ResetAt
		}
		outcome := map[agents.HealthKind]string{agents.HealthUsageLimit: OutcomeUsageLimit,
			agents.HealthLoginRequired: OutcomeLoginRequired, agents.HealthOverloaded: OutcomeOverloaded}[h.Kind]
		return verdict{final: true, outcome: outcome, pause: p, err: fmt.Errorf("judge pane: %s", h.Detail), modelLimit: limit}
	case agents.HealthBlocked, agents.HealthTrustDialog:
		return verdict{final: true, outcome: OutcomeBlocked, err: fmt.Errorf("judge waits on a dialog: %s", h.Detail)}
	}
	switch t.kind {
	case waitTimeout:
		return verdict{final: true, outcome: OutcomeTimeout, err: t.err}
	case waitLost:
		return verdict{final: true, outcome: OutcomeError, err: fmt.Errorf("pipeline: judge session lost: %w", t.err)}
	case waitFailed:
		return verdict{final: true, outcome: OutcomeError, err: fmt.Errorf("pipeline: judge run failed: %w", t.err)}
	}
	if rep, ok := rd.loggedOutReport(rd.judge.AgentKind()); ok {
		// A judge of a kind a reviewer's run proved logged out stalls on
		// the same revoked token: a nudge would only stall again.
		p := &Pause{Kind: string(agents.HealthLoginRequired), Tool: rd.judge.AgentKind(), Detail: rep.Role + ": " + rep.Detail,
			Proven: true, ProvenAt: rd.stoppedAt(t)}
		return verdict{final: true, outcome: OutcomeLoginRequired, pause: p,
			err: fmt.Errorf("the judge stopped without a result while %s is logged out (%s: %s)", rd.judge.AgentKind(), rep.Role, rep.Detail)}
	}
	return verdict{} // ended quietly: nudge
}

// warnScope warns once that res, the judge's result in a round that is
// not strict, gives a scope that would hold the review: the round ignores
// it, and the review it posted stands.
func (rd *round) warnScope(ctx context.Context, res judgeResult) {
	if res.holds() && !rd.strict() {
		rd.warn(ctx, "the judge's result gives the scope %s in a round that is not strict: ignored", res.Scope)
	}
}

// heldVerdict is the outcome of the judge's held result res, whose review
// carries the marker: held when the round is a strict one that posts (no
// dry run), res's scope holds the review and post_review kept a held review
// of the run beside the review file (postreview.HeldFor); needs attention
// otherwise, with why, since the judge holds a review only on a strict
// round's scope verdict and its review is neither posted nor held then. A
// judge that holds with [pipeline] strict_hold off disobeyed its prompt
// (or resumed a conversation from before the switch): nothing waits for the
// operator, so the round needs attention and a retry posts the review.
func (rd *round) heldVerdict(res judgeResult, marker string) (string, error) {
	switch {
	case rd.in.DryRun:
		return OutcomeNeedsAttention, errors.New("the judge held its review in a dry run")
	case rd.in.PostMerge:
		return OutcomeNeedsAttention, errors.New("the judge held its review of a merged PR: only an open PR's review waits for you")
	case !rd.strict():
		return OutcomeNeedsAttention, errors.New("the judge held its review in a round that is not strict: only a strict round's review waits for you")
	case !rd.r.Config.Pipeline.StrictHold:
		return OutcomeNeedsAttention, errors.New("the judge held its review while [pipeline] strict_hold is off: no review waits for the operator")
	case !res.holds():
		return OutcomeNeedsAttention, fmt.Errorf("the judge held its review with the scope %q: only split, redo or decision holds one", cmp.Or(res.Scope, ScopeGo))
	case !postreview.HeldFor(filepath.Dir(agents.PostReviewFileOf(rd.post)), marker):
		return OutcomeNeedsAttention, errors.New("the judge reported a held review, but post_review kept none for its run")
	}
	return OutcomeHeld, nil
}

// stoppedAt is when the judge's turn t stopped, the time its pause was
// proven: its run's end as the agents observed it, else now.
func (rd *round) stoppedAt(t turn) time.Time {
	if t.run.EndedAt != nil {
		return *t.run.EndedAt
	}
	return rd.r.now()
}

// loggedOutReport is a reviewer report of this round whose run proved the
// agent kind logged out (its status is login_required and it has a run whose
// prompt went out: a reviewer the preflight skipped has none), if any.
func (rd *round) loggedOutReport(kind string) (RoleReport, bool) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	for _, role := range rd.running() {
		if role.AgentKind() != kind {
			continue
		}
		if rep, ok := rd.res.Reports[agents.Role(role.Name)]; ok && rep.Status == string(agents.HealthLoginRequired) && rep.RunID != "" && !rep.Unsent {
			return rep, true
		}
	}
	return RoleReport{}, false
}

// stopJudge interrupts a judge whose turn or own pass timed out with ctrl+c
// twice, which quits it (interrupt), so it cannot post after the round
// ended, and waits up to InterruptWait for it to be seen idle (a warning
// when it is not). An own pass the round's end cut gets the same two
// presses with the other cut turns (cut).
func (rd *round) stopJudge(ctx context.Context, run store.Run) {
	rd.interrupt(ctx, rd.judge, run, false)
	if !rd.waitIdle(ctx, rd.judge, run, rd.r.now().Add(InterruptWait)) {
		rd.warn(ctx, "%s still works %s after it was interrupted", rd.judge.Name, InterruptWait)
	}
}

func reason(what, blocker string) error {
	if blocker == "" {
		return errors.New(what)
	}
	return fmt.Errorf("%s: %s", what, blocker)
}

// judgeSession is the session a judge run was sent to, else the live one.
func (rd *round) judgeSession(ctx context.Context, run store.Run) (store.Session, bool) {
	if s, ok := rd.session(ctx, run); ok {
		return s, true
	}
	s, err := rd.r.Store.LiveSessionByPRRole(context.WithoutCancel(ctx), rd.pr.ID, rd.judge.Name)
	return s, err == nil
}

// findReview looks for this round's review: by marker (any marker review by
// another login is a leak), else the review id from the result file
// (findClaimed), else a marker-less review by the reviewer on the target
// posted after the prompt. Only a submitted review counts (submitted reports
// it): a PENDING draft is never accepted, so nothing is dismissed around it
// either. Of several reviews carrying the marker the first (on the target)
// is the round's; the others are duplicates (postedReview.duplicates,
// pending).
func (rd *round) findReview(ctx context.Context, markers []string, res judgeResult, since time.Time) (*postedReview, error) {
	if p, err := rd.findClaimed(ctx, markers, res, since); p != nil || err != nil {
		return p, err
	}
	target := rd.in.TargetSHA
	all, err := rd.listReviews(ctx, "")
	if err != nil {
		return nil, err
	}
	var pick *github.Review
	for i := range all {
		rv := all[i]
		// A reply in a thread is a review of its own, with no body: never
		// the round's review; nor is one that carries another run's marker.
		if rd.isReviewer(rv.AuthorLogin, rv.AuthorType) && rv.CommitOid == target && submitted(rv.State, rv.SubmittedAt) &&
			!rv.SubmittedAt.Before(since) && strings.TrimSpace(rv.Body) != "" && otherRunMarker(rv.Body, markers) == "" {
			pick = &rv
		}
	}
	if pick == nil {
		return nil, nil
	}
	rd.warn(ctx, "review %d by %s on %s has no magnum:run marker; accepted as this round's review", pick.DatabaseID, rd.login, textx.ShortSHA(target))
	return rd.restCheck(ctx, *pick)
}

// findClaimed is findReview without its last resort: the review carrying one
// of markers, else the one the result file names (res.ReviewID) when the
// reviewer posted it on the target after since and it carries no other
// run's marker (otherRunMarker); nil when neither is there.
func (rd *round) findClaimed(ctx context.Context, markers []string, res judgeResult, since time.Time) (*postedReview, error) {
	target := rd.in.TargetSHA
	for _, id := range markers {
		reviews, err := rd.listReviews(ctx, "magnum:run="+id)
		if err != nil {
			return nil, err
		}
		re := markerRe(id)
		var ours, foreign, pending []github.Review
		for _, rv := range reviews {
			if !re.MatchString(rv.Body) {
				continue
			}
			switch {
			case isPending(rv.State):
				if rd.isReviewer(rv.AuthorLogin, rv.AuthorType) {
					pending = append(pending, rv)
				}
			case !rd.isReviewer(rv.AuthorLogin, rv.AuthorType):
				foreign = append(foreign, rv)
			case submitted(rv.State, rv.SubmittedAt):
				ours = append(ours, rv)
			}
		}
		if len(foreign) > 0 {
			rv := foreign[len(foreign)-1]
			login := rv.AuthorLogin
			if login == "" {
				login = "ghost"
			}
			return &postedReview{id: rv.DatabaseID, url: rv.URL, commit: rv.CommitOid, state: rv.State, leak: login}, nil
		}
		if len(ours) == 0 {
			continue
		}
		// Reviews come oldest first: keep the first, on the target if any.
		pick := ours[0]
		if i := slices.IndexFunc(ours, func(rv github.Review) bool { return rv.CommitOid == target }); i >= 0 {
			pick = ours[i]
		} else {
			rd.warn(ctx, "review %d is on commit %s, not the round's target %s", pick.DatabaseID, textx.ShortSHA(pick.CommitOid), textx.ShortSHA(target))
		}
		p, err := rd.restCheck(ctx, pick)
		if p == nil || err != nil || p.leak != "" {
			return p, err
		}
		for _, rv := range ours {
			if rv.DatabaseID != pick.DatabaseID {
				p.duplicates = append(p.duplicates, rv.DatabaseID)
			}
		}
		for _, rv := range pending {
			p.pending = append(p.pending, rv.DatabaseID)
		}
		return p, nil
	}

	if res.ReviewID > 0 {
		rest, err := rd.r.GitHub.ReviewREST(ctx, rd.owner, rd.name, rd.in.PR.Number, res.ReviewID)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			rd.logErr(ctx, err, "pipeline: review %d from the result file: %v", res.ReviewID, err)
		case rd.isReviewer(rest.UserLogin, rest.UserType) && rest.CommitID == target &&
			submitted(rest.State, rest.SubmittedAt) && !rest.SubmittedAt.Before(since):
			if other := otherRunMarker(rest.Body, markers); other != "" {
				// An earlier round's review, posted moments before this
				// round's prompt (within clockSkew), is not this round's.
				rd.warn(ctx, "review %d named in the judge's result carries the marker of run %s; not taken for this round's review", rest.ID, other)
				break
			}
			rd.warn(ctx, "review %d has no magnum:run marker; accepted from the judge's result", rest.ID)
			return &postedReview{id: rest.ID, url: rest.HTMLURL, commit: rest.CommitID, state: rest.State, body: rest.Body}, nil
		}
	}
	return nil, nil
}

// runMarkerRe finds the run id of a magnum:run marker in a review's body.
var runMarkerRe = regexp.MustCompile(`magnum:run=([A-Za-z0-9._-]+)`)

// otherRunMarker is the run id of the first magnum:run marker body carries
// when none of its markers is one of markers (the round's): the review is
// another run's. "" when body carries no marker, or one of markers.
func otherRunMarker(body string, markers []string) string {
	other := ""
	for _, m := range runMarkerRe.FindAllStringSubmatch(body, -1) {
		if slices.Contains(markers, m[1]) {
			return ""
		}
		if other == "" {
			other = m[1]
		}
	}
	return other
}

// restCheck confirms the posting login over REST, where an App keeps its
// "[bot]" suffix. A failed lookup keeps the GraphQL verdict with a warning.
func (rd *round) restCheck(ctx context.Context, rv github.Review) (*postedReview, error) {
	p := &postedReview{id: rv.DatabaseID, url: rv.URL, commit: rv.CommitOid, state: rv.State, body: rv.Body}
	rest, err := rd.r.GitHub.ReviewREST(ctx, rd.owner, rd.name, rd.in.PR.Number, rv.DatabaseID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		rd.warn(ctx, "REST check of review %d failed (GraphQL author matched): %v", rv.DatabaseID, err)
		return p, nil
	}
	if !rd.isReviewer(rest.UserLogin, rest.UserType) {
		p.leak = rest.UserLogin
	} else if !submitted(rest.State, rest.SubmittedAt) {
		return nil, nil // REST knows better: not (or no longer) a submitted review
	}
	if p.url == "" {
		p.url = rest.HTMLURL
	}
	if p.commit == "" {
		p.commit = rest.CommitID
	}
	if rest.Body != "" {
		p.body = rest.Body
	}
	return p, nil
}

// listReviews reads reviews with a few retries (a transient GitHub failure
// must not throw away a posted review).
func (rd *round) listReviews(ctx context.Context, marker string) ([]github.Review, error) {
	for attempt := 1; ; attempt++ {
		reviews, err := rd.r.GitHub.ReviewsWithMarker(ctx, rd.owner, rd.name, rd.in.PR.Number, marker)
		if err == nil {
			return reviews, nil
		}
		if ctx.Err() != nil || attempt >= verifyAttempts || errors.Is(err, github.ErrNotFound) ||
			errors.Is(err, github.ErrUnauthorized) || errors.Is(err, github.ErrForbidden) {
			return nil, err
		}
		rd.logErr(ctx, err, "pipeline: list reviews (attempt %d): %v", attempt, err)
		if serr := rd.r.sleep(ctx, rd.r.poll()); serr != nil {
			return nil, serr
		}
	}
}

// askAgainOnNetwork runs ask, one of the round's GitHub reads to verify what
// its judge posted, and when it still fails with a connection-class cause
// (github.ConnectionCause) after the read's own retries (listReviews), waits
// verifyNetRetry and runs it once more: a blip of the network that outlasts
// a few seconds must not end a round whose review is on GitHub already. A
// failure of any other kind (a verdict from GitHub, a cancelled round) is
// returned at once. The event names the cause, never the error text.
func askAgainOnNetwork[T any](ctx context.Context, rd *round, what string, ask func() (T, error)) (T, error) {
	v, err := ask()
	if err == nil || ctx.Err() != nil {
		return v, err
	}
	cause := github.ConnectionCause(err.Error())
	if cause == "" {
		return v, err
	}
	rd.event(ctx, "warn", "round.verify_retry", fmt.Sprintf("GitHub could not be reached to verify %s (%s); asking again in %s", what, cause, verifyNetRetry),
		map[string]any{"cause": cause, "wait_seconds": int(verifyNetRetry.Seconds())})
	if serr := rd.r.sleep(ctx, verifyNetRetry); serr != nil {
		return v, serr
	}
	return ask()
}

// isReviewer reports whether a review author is the round's reviewer login:
// same login (ignoring "[bot]") and the same kind of account.
func (rd *round) isReviewer(login, typ string) bool {
	return login != "" && github.SameLogin(login, rd.login) && github.IsBot(typ, login) == rd.expectBot
}

// submitted reports whether a review was submitted: a COMMENTED, APPROVED or
// CHANGES_REQUESTED state with a submission time.
func submitted(state string, at time.Time) bool {
	switch normalizeEvent(state) {
	case "APPROVED", "COMMENTED", "CHANGES_REQUESTED":
		return !at.IsZero()
	}
	return false
}

func isPending(state string) bool { return strings.EqualFold(strings.TrimSpace(state), "PENDING") }

// markerRe matches the run's marker exactly (r-…-1 must not match r-…-10).
func markerRe(id string) *regexp.Regexp {
	return regexp.MustCompile(`magnum:run=` + regexp.QuoteMeta(id) + `(?:[^A-Za-z0-9._-]|$)`)
}

// finalizeJudge records the verdict on the judge's runs, dismisses a stale
// CHANGES_REQUESTED after a posted review, and ends the round.
func (rd *round) finalizeJudge(ctx context.Context, runIDs []string, v verdict) (RoundResult, error) {
	if v.outcome == OutcomeStopped && ctx.Err() != nil {
		for _, id := range runIDs {
			rd.abandonIfPending(ctx, id)
		}
		return rd.stopped(ctx)
	}
	rd.readEvidence(ctx, rd.evidenceFile) // evidence.go
	rd.mu.Lock()
	read := rd.res.ThreadsRead
	rd.mu.Unlock()
	var open []string
	decided := false
	if v.result != nil && (v.outcome == OutcomePosted || v.outcome == OutcomeReplied) && (read || rd.in.Kind == KindContinue) {
		open, decided = rd.judgedStops(ctx, *v.result) // replies.go
	}
	rd.mu.Lock()
	if v.review != nil {
		rd.res.ReviewID, rd.res.ReviewURL, rd.res.ReviewCommit = v.review.id, v.review.url, v.review.commit
		rd.res.Event = normalizeEvent(v.review.state)
	}
	rd.res.Replies = v.replies
	switch {
	case !decided:
	case read:
		// The stopped threads the judge settled (it accepted the answer)
		// are no stalemate; the id of a thread that is not stopped adds
		// none.
		rd.res.Stops = slices.DeleteFunc(rd.res.Stops, func(s StopThread) bool { return !slices.Contains(open, s.ID) })
	default:
		// A continued turn reads no threads: its paused round flagged the
		// stops before the judge decided them, and the engine settles that
		// flag.
		rd.res.StopsOpen, rd.res.StopsOpenGiven = open, true
	}
	if v.result != nil && v.outcome != OutcomeReplied { // a replied round's verdict stays its last review's
		rd.res.Findings, rd.res.PreviousOpen = v.result.Findings, v.result.PreviousOpen
		rd.res.FalloutP3 = min(v.result.FalloutP3, max(v.result.Findings["P3"], 0))
		rd.res.HarnessUsed = v.result.HarnessUsed
		if rd.res.Event == "" {
			rd.res.Event = normalizeEvent(v.result.Event)
		}
		if rd.res.ReviewURL == "" && v.outcome == OutcomePosted {
			rd.res.ReviewURL = v.result.ReviewURL
		}
	}
	rd.res.Pause = v.pause
	rd.res.Refusal = v.refusal
	if v.outcome == OutcomeHeld {
		rd.res.Held = &HeldReview{Scope: v.result.Scope, RunID: rd.res.JudgeRunID, Judge: rd.judge.Name, ReviewFile: agents.PostReviewFileOf(rd.post), Post: rd.post}
	}
	res := rd.res
	rd.mu.Unlock()
	if v.refusal != nil {
		rd.refusedEvent(ctx, *v.refusal)
	}

	errMsg := ""
	if v.err != nil {
		errMsg = v.err.Error()
	}
	for _, id := range runIDs {
		if v.outcome == OutcomePosted || v.outcome == OutcomeDryRun || v.outcome == OutcomeReplied || v.outcome == OutcomeHeld {
			rd.finishRun(ctx, id, store.RunVerified, v.outcome, "", func(u *store.RunUpdate) {
				if v.review != nil {
					u.Set("review_id", v.review.id)
					u.Set("review_event", res.Event)
					u.Set("review_commit", v.review.commit)
					u.Set("review_url", res.ReviewURL)
				} else if res.Event != "" {
					u.Set("review_event", res.Event)
				}
				if v.result != nil && v.result.Raw != "" {
					u.Set("result_json", execx.Redact(v.result.Raw))
				}
			})
			continue
		}
		rd.finishRun(ctx, id, store.RunFailed, v.outcome, errMsg, func(u *store.RunUpdate) {
			if v.review != nil {
				u.Set("review_id", v.review.id)
				u.Set("review_url", v.review.url)
			}
			if v.result != nil && v.result.Raw != "" {
				u.Set("result_json", execx.Redact(v.result.Raw))
			}
		})
	}
	level := "info"
	if v.outcome != OutcomePosted && v.outcome != OutcomeDryRun && v.outcome != OutcomeReplied && v.outcome != OutcomeHeld {
		level = "warn"
	}
	rd.event(ctx, level, "round.verify", fmt.Sprintf("judge verdict: %s", v.outcome), map[string]any{
		"outcome": v.outcome, "review_id": res.ReviewID, "event": res.Event, "commit": res.ReviewCommit, "runs": runIDs})

	if v.result != nil {
		rd.environmentFailures(ctx, v.result.EnvironmentFailures)
	}
	if v.outcome == OutcomeReplied {
		msg := fmt.Sprintf("replied in %s (%s); no new review: the verdict of review %d stands",
			textx.Count(len(v.replies), "thread", "threads"), replyKinds(v.replies), previousID(rd.in.Previous))
		if len(v.replies) == 0 {
			msg = fmt.Sprintf("nothing to answer; no new review: the verdict of review %d stands", previousID(rd.in.Previous))
		}
		rd.event(ctx, "info", "round.replied", msg, map[string]any{"replies": len(v.replies), "runs": runIDs})
	}
	if v.outcome == OutcomePosted {
		// The review is verified: its follow-ups finish even when the round
		// ends now (an abort, the daemon stopping), since nothing retries
		// them and a stale CHANGES_REQUESTED left standing blocks the merge.
		// Each gh call stays bounded by execx's timeout.
		fctx := context.WithoutCancel(ctx)
		rd.keepReviewFile(fctx, runIDs[0])
		rd.recordFindings(fctx, runIDs[0], v.result)
		rd.handleDuplicates(fctx, v.review)
		rd.checkLocalPaths(fctx, v.review)
		rd.appendFooter(fctx, v.review, v.result)
		rd.dismissStale(fctx, res.Event, res.ReviewID, res.ReviewURL)
	}
	return rd.done(ctx, v.outcome, v.err)
}

func (rd *round) abandonIfPending(ctx context.Context, id string) {
	_ = rd.r.Store.TransitionRun(context.WithoutCancel(ctx), id, []string{store.RunPending}, store.RunAbandoned, func(u *store.RunUpdate) {
		u.Set("error", "round cancelled")
		u.Set("ended_at", rd.r.now())
	})
}

// dismissStale dismisses the identity's previous CHANGES_REQUESTED once a
// non-blocking review superseded it (identity.dismiss_own_stale_change_requests,
// on by default for apps). Failure, including a missing permission, is a
// warning only. A post-merge review dismisses nothing. It runs only once the
// new review is verified, so the round ending (an abort, the daemon
// stopping) does not cut the dismissal short.
func (rd *round) dismissStale(ctx context.Context, event string, newID int64, newURL string) {
	ctx = context.WithoutCancel(ctx)
	prev := rd.in.Previous
	if rd.in.DryRun || rd.in.PostMerge || prev == nil || prev.ID == 0 || prev.ID == newID || !rd.idCfg.DismissStale() ||
		!isChangesRequested(prev.Event) || isChangesRequested(event) ||
		prev.Former || // a former login's: the engine dismisses it as that identity
		prev.Manual { // the reviewer's own verdict stands until they change it
		return
	}
	msg := fmt.Sprintf("Superseded by the newer Magnum review of %s: %s", textx.ShortSHA(rd.in.TargetSHA), newURL)
	if newURL == "" {
		msg = fmt.Sprintf("Superseded by the newer Magnum review %d of %s.", newID, textx.ShortSHA(rd.in.TargetSHA))
	}
	err := rd.r.GitHub.DismissReview(ctx, rd.owner, rd.name, rd.in.PR.Number, prev.ID, msg)
	if err != nil {
		if errors.Is(err, github.ErrForbidden) {
			rd.warn(ctx, "dismiss stale review %d: missing permission: %v", prev.ID, err)
		} else {
			rd.warn(ctx, "dismiss stale review %d: %v", prev.ID, err)
		}
		return
	}
	rd.mu.Lock()
	rd.res.DismissedReviewID = prev.ID
	rd.mu.Unlock()
	rd.event(ctx, "info", "round.dismiss", fmt.Sprintf("dismissed stale CHANGES_REQUESTED review %d", prev.ID),
		map[string]any{"review_id": prev.ID, "superseded_by": newID})
}

// PostMergeEvent is the review event of a post-merge round
// (RoundInput.PostMerge), with or without findings.
const PostMergeEvent = "COMMENT"

// noApproveEvent is the no-findings event of a round that lacks a reviewer's
// report or whose author the auto-approval author lists refuse
// (JudgeEvents), that holds its approval for a full pass
// (RoundInput.HoldApproval), or that the approval's gates refuse
// (RoundInput.NoApproval, RoundInput.CIGate).
const noApproveEvent = "COMMENT"

// JudgeEvents are the review events the judge's prompt names for a round of
// repository fullName ("owner/name") posted as identity id on a PR by
// author (its login in Account form, "" when unknown): the repository's or the identity's
// (config.Config.VerdictsFor); COMMENT both ways when commentOnly: in a
// post-merge round, where a verdict blocks nothing, and on a PR the
// reviewer login or the human behind it opened (the prompt's
// self_authored), where a verdict of one's own counts for nothing; COMMENT
// for no findings when one of the round's reports is missing (an APPROVE
// once went out while claude-review had hit a usage limit: a review that
// did not hear every reviewer approves nothing); and COMMENT for no
// findings, whatever the identity, when the auto-approval author lists
// refuse author (config.Config.AutoApproveRefusesAuthor:
// auto_approve_skip_authors names it, an auto_approve_authors that applies
// does not, or it gets the strict review: outside a team_authors that
// applies): a clean review as a gh identity that approves is an approval of
// the operator's account, which the lists keep from the author as they keep
// the automatic one (the engine's authorRefusal). auto_approve_trusted_authors
// refuses nobody here: it only lifts the engine's files gate, whose refusal
// reaches the round as RoundInput.NoApproval.
func JudgeEvents(cfg *config.Config, fullName string, id *config.Identity, author string, commentOnly bool, reports ...agents.Report) (noFindings, blocking string) {
	if commentOnly {
		return PostMergeEvent, PostMergeEvent
	}
	noFindings, blocking = cfg.VerdictsFor(fullName, id)
	if len(missingReports(reports)) > 0 || cfg.AutoApproveRefusesAuthor(fullName, author) {
		noFindings = noApproveEvent
	}
	return noFindings, blocking
}

// missingReports names the reports a role left unusable, with why
// ("claude-review (usage_limit)").
func missingReports(reports []agents.Report) []string {
	var out []string
	for _, r := range reports {
		if r.Missing || r.Path == "" {
			out = append(out, fmt.Sprintf("%s (%s)", r.Role, cmp.Or(r.Status, r.Detail, "no report")))
		}
	}
	return out
}

// judgeData fills the judge templates.
func (rd *round) judgeData(run store.Run, marker string) agents.JudgeData {
	in := rd.in
	reports := rd.judgeReports()
	self := rd.selfAuthored()
	nf, be := JudgeEvents(rd.r.Config, rd.owner+"/"+rd.name, &rd.idCfg, rd.author(), in.PostMerge || self, reports...)
	if in.HoldApproval {
		nf = noApproveEvent // the approval waits for a full pass of the whole PR (RoundInput.HoldApproval)
	}
	noApproval := ""
	if in.NoApproval != "" && nf == approveEvent {
		nf, noApproval = noApproveEvent, in.NoApproval // the approval's gates refuse it (RoundInput.NoApproval)
	}
	skill := config.SkillPath(rd.judge.Skill, rd.r.Layout) // config.Defaults keeps {{repo}} unexpanded
	base := in.BaseRef
	if base == "" {
		base = in.Repo.DefaultBranch
	}
	// A judge that started fresh on purpose (its prompt cache was cold, or
	// its session served its max_session_rounds) works at its rereview
	// effort, as the engine launched it: the earlier
	// reviews cover the PR up to the previous head. A lost session's
	// recovery keeps the full effort.
	cold := in.ColdJudge && in.Kind == KindRecovery
	rereview := in.Kind == KindRereview || rd.deltaCheck() != nil || rd.localCheck() || rd.sameHead() || cold
	jd := agents.JudgeData{
		RunID: marker, Owner: rd.owner, Repo: rd.name, Number: in.PR.Number, URL: in.PR.URL,
		HeadSHA: in.TargetSHA, BaseRef: base, BaseSHA: in.BaseSHA, Checkout: in.SlotPath,
		IdentityKind: rd.r.Identity.Kind(), ReviewerLogin: rd.login, GhConfigDir: rd.ghDir,
		NoFindingsEvent: nf, BlockingEvent: be, SelfAuthored: self,
		Reports: reports, ResultFile: rd.reportPath(run, rd.judge), DryRun: in.DryRun, Blind: in.Blind, PostMerge: in.PostMerge,
		Magnum: rd.r.Layout.Binary(), SkillPath: skill, Model: rd.r.Config.RoleModel(rd.judge), Effort: rd.judge.EffortFor(rereview),
		ForcePushed: in.ForcePushed, BaseMerged: in.BaseMerged, MovedFrom: in.MovedFrom, PreviousHeadSHA: rd.previousHead(),
		NotesPath: in.NotesPath, SameHead: rd.sameHead(), Replies: rd.replies(), CIRed: rd.ciRed(), HistoryFile: rd.historyFile, DocsFile: rd.docsFile, TicketFile: rd.ticketFile,
		PrepassFile: rd.prepassFile, ColdJudge: cold, FullPass: in.FullPass && in.Kind == KindRecovery, HoldApproval: in.HoldApproval,
		NoApproval: noApproval, NoRereview: in.NoRereview,
		EvidenceMap: rd.evidenceMap(), Stakes: rd.r.Config.StakesFor(rd.owner + "/" + rd.name), Strict: rd.strict(), StrictHold: rd.r.Config.Pipeline.StrictHold,
		MaxSimplifications: rd.r.Config.MaxSimplificationsFor(rd.owner + "/" + rd.name),
	}
	if c := rd.completion(); c != nil {
		jd.LateSince = c.Since // a late simplifier's proposals keep to its round's lines (complete.go)
	}
	if l := in.Local; l != nil {
		jd.Local, jd.DescriptionFile = true, l.DescriptionFile // the files the factory wrote, in place of GitHub's PR
		jd.RemergeFile = l.RemergeFile                         // a base merge's narrow round: the remerge diff the factory wrote is the boundary
		jd.RemergeBeside = l.RemergeBeside
	}
	jd.EvidenceFile = filepath.Join(filepath.Dir(jd.ResultFile), EvidenceFile)
	jd.EffortInPrompt = rd.effortInPrompt(rd.judge, jd.Effort)
	if in.NotesPath != "" {
		jd.NotesDir, jd.NotesLock = agents.NotesFiles(in.NotesPath)
		jd.NotesHarness, jd.NotesHarnessMore = agents.NotesHarnessLogged(jd.NotesDir, rd.r.Logger)
		jd.NotesMaxLine = rd.r.Config.Notes.MaxLine
		jd.NotesParts = rd.notesParts
	}
	if p := in.Previous; p != nil {
		jd.PreviousReviewID, jd.PreviousEvent = p.ID, p.Event
	}
	jd.FormerLogins = slices.Clone(in.FormerLogins)
	if !in.Since.IsZero() {
		jd.Since = in.Since.UTC().Format(time.RFC3339)
	}
	history := in.History
	if len(history) == 0 && in.Previous != nil {
		history = []PreviousReview{*in.Previous}
	}
	for _, h := range history {
		pr := agents.PreviousReview{ID: h.ID, Event: h.Event, SHA: textx.ShortSHA(h.SHA)}
		if !h.SubmittedAt.IsZero() {
			pr.SubmittedAt = h.SubmittedAt.UTC().Format(time.RFC3339)
		}
		jd.PreviousReviews = append(jd.PreviousReviews, pr)
	}
	jd.Readiness = rd.readinessData()
	return jd
}

// author is the PR's author's login in Account form (a bot's ends in
// "[bot]"; "" when GitHub names none), which JudgeEvents matches against the
// auto-approval author lists and strict asks about.
func (rd *round) author() string {
	return github.Account(store.Deref(rd.in.PR.AuthorLogin), store.Deref(rd.in.PR.AuthorType))
}

// selfAuthored: the PR's author is the user or the reviewer login itself
// (Account form: the user's PR is self-authored for the user's App too,
// through SelfLogin, never because the App is named like the user).
func (rd *round) selfAuthored() bool {
	author := rd.author()
	if author == "" {
		return false
	}
	return github.SameAccount(author, rd.r.SelfLogin) || github.SameAccount(author, rd.login)
}

// strict reports whether the round's roles give the PR the strict review
// (JudgeData.Strict, RoleData.Strict): its author is outside the
// team_authors that applies (config.Config.StrictAuthor), and the PR is
// neither self_authored nor a local round's, whose change the factory wrote
// for the operator. An eval replay asks the config as it is now.
func (rd *round) strict() bool {
	return rd.in.Local == nil && !rd.selfAuthored() && rd.r.Config.StrictAuthor(rd.owner+"/"+rd.name, rd.author())
}
