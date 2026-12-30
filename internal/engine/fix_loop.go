package engine

// The fix loop between its cycles (fix.go runs one cycle, fix_settle.go
// ends it): a review round's end, once its reservation is gone, decides what
// the PR's loop does next (fixAfterRound). A loop waiting for the re-review
// of its fixer's push (phase reviewing) goes on to its next cycle while that
// review finds something and cycles are left (fix_cycles), and ends
// otherwise: done when the review found nothing, as needs attention at the
// cap, after findings the fixer left to the author, or when the re-review
// did not post (a re-review whose judge turn a usage or login pause cut
// short is continued later, and the loop waits for that continue). Only the
// re-review the loop forced decides it: a reply round, a CI check or any
// other round that ends while the loop waits is recorded as
// fix.round_ignored and decides nothing, and a next cycle a drain held
// waits, marked held, for the restart. A PR without a loop gets one by
// itself after a review with findings when its watch says autofix = "own",
// the PR is the operator's and it was not switched out of autofix (`magnum
// fix --off`).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// AutofixBy is who starts a loop autofix starts (FixState.By, and the "by"
// of its fix.start event); any other is a start by hand (`magnum fix`, f on
// the board). The factory's stats count the two apart.
const AutofixBy = "autofix"

// autofixBy is AutofixBy, as the engine names it.
const autofixBy = AutofixBy

// fixAfterRound decides what the end of a review round (rj, as dispatch
// launched it) means for the PR's fix loop: a loop waiting for this
// re-review goes on or ends (continueFixLoop), and a PR without one may get
// one (autofix). A round that is not the re-review the loop forced
// (notLoopsReReview: a reply round, a CI check, a full pass the scheduler
// started, ...) decides nothing: it is recorded as fix.round_ignored, the
// row stays as it is, and the loop goes on as the restart's recovery would
// (recoverReviewingLoop): it keeps waiting for a re-review still to run,
// starts a next cycle held for a restart once nothing holds it, or decides
// on the posted re-review the hook never acted on. launch calls it on the
// round's goroutine once the round's reservation is gone, with the daemon's
// context (startFix reserves the PR for the next cycle and runs it on that
// context); res is the round's result, an error one for a round whose setup
// failed or that panicked. A round an abort, an ignore or a shutdown stopped
// never comes here: the stop ended the loop (stopPR, endFixLoop), or the
// next start re-reviews and the loop goes on after it. A row that cannot be
// read is logged and left alone: never a second loop over it. The loop's
// ends and its next cycle act only on the row read here (compare-and-set):
// a `magnum abort` that ended the loop meanwhile, with no reservation to
// stop, leaves the hook nothing to do.
func (e *Engine) fixAfterRound(ctx context.Context, rj *roundJob, res pipeline.RoundResult) {
	if ctx.Err() != nil || e.d.DryRun {
		return
	}
	pr := rj.pr
	cur, err := e.st.PRByID(ctx, pr.ID)
	if err != nil {
		e.log.Warn("fix: the PR after its round", "pr", pr.ID, "err", err)
		return
	}
	repo, err := e.st.RepoByID(ctx, cur.RepoID)
	if err != nil {
		e.log.Warn("fix: the PR's repository", "pr", pr.ID, "err", err)
		return
	}
	st, raw, ok, err := e.fixRow(ctx, cur.ID)
	switch {
	case err != nil:
		e.log.Warn("fix: the loop's row cannot be read; nothing starts over it", "subject", prSubject(repo, cur.Number), "err", err)
	case !ok:
		e.autofix(ctx, repo, cur, res)
	case st.Phase == FixPhaseReviewing:
		job := e.loopJob(ctx, repo, cur, st)
		job.goesOn = rj.goesOn
		if why := notLoopsReReview(st, rj); why != "" {
			e.roundIgnored(ctx, job, res, why)
			e.recoverReviewingLoop(ctx, job, raw, "by the end of "+roundName(res))
			return
		}
		e.continueFixLoop(ctx, job, raw, res)
	}
}

// notLoopsReReview says what the round rj ran is when it is not the
// re-review the loop st forced ("" = it is). That re-review is the forced
// round dispatched at or after the loop's force (FixState.ForcedAt; any
// forced round for a row written before it was recorded), whatever its
// setup made of it: a re-review, a recovery, the continued turn of a pause.
// Only the loop forces while its row exists (`magnum review` and a second
// loop are refused). Its head is not asked: the forced round reviews the
// PR's head at dispatch, which a push of the operator's may have moved past
// the fixer's, and continueFixLoop reads that move. A post-merge review, a
// reply round, a CI check, an audit pass, a full pass the scheduler
// started, a round nobody forced and any round after the loop's re-review
// ended (Held) are not the loop's.
func notLoopsReReview(st FixState, rj *roundJob) string {
	switch {
	case rj.postMerge:
		return "a post-merge review"
	case rj.replies > 0:
		return "a reply round"
	case rj.ciRed:
		return "a CI check"
	case rj.audit != "":
		return "an audit pass"
	case !rj.pr.Forced && rj.fullPass != "":
		return "a full pass (" + rj.fullPassRule + ")"
	case !rj.pr.Forced && rj.requested:
		return "a round a review request started"
	case !rj.pr.Forced:
		return "a round the loop did not force"
	case st.Held:
		return "a forced round after the loop's re-review ended"
	case rj.dispatchedAt.Before(st.ForcedAt):
		return "a forced round dispatched before the loop forced its re-review"
	}
	return ""
}

// roundName names the round of res: "round 54", or "a round" for a result
// without a round (a setup that failed).
func roundName(res pipeline.RoundResult) string {
	if res.Round > 0 {
		return fmt.Sprintf("round %d", res.Round)
	}
	return "a round"
}

// roundIgnored records, at info, that a round that ended (res) while the
// job's loop waits in phase reviewing is not the loop's re-review (why:
// what it is), as fix.round_ignored with the loop's data and the round, its
// outcome and head.
func (e *Engine) roundIgnored(ctx context.Context, job *fixJob, res pipeline.RoundResult, why string) {
	outcome := cmp.Or(res.Outcome, pipeline.OutcomeError)
	data := job.loopData()
	data["round"], data["outcome"], data["why"] = res.Round, outcome, why
	if res.TargetSHA != "" {
		data["target_sha"] = res.TargetSHA
	}
	e.event(ctx, "info", job.subject(), "fix.round_ignored", fmt.Sprintf("%s ended %s: %s, not the re-review the fix loop forced on %s",
		roundName(res), outcome, why, textx.ShortSHA(job.state.Head)), data)
}

// continueFixLoop takes a loop whose re-review ended (res) to its next
// step: a re-review that did not post, or findings the fixer left to the
// author when it pushed, or that an earlier cycle left and the loop carries
// (FixState.Carried, fix_carry.go), that still ask something of the author
// (magnum's threads read again, from the re-review's threads file when it
// read them after the fixer's report: freshNeedsYou), end it as needs
// attention, unless the re-review posted new findings or a description
// line and cycles are left: the next cycle then runs and carries those
// calls to the loop's end, each named once (loopCalls); a
// review that found nothing ends it as done (under autofix = "open", one
// that left no optional work either: optionalLeft); findings, and a
// `Description: ✗` line of the review's body (reviewDescribes), start the next cycle (startFix) while
// cycles are left, and end it as needs attention at the cap, which says what
// is left (capMessage); new P3s in the code of the loop's own fixes
// (RoundResult.FalloutP3) are polish, no cycle's work under any autofix
// value (roundWork), and a review whose work they alone were ends the loop
// as done in those words (fixLoopDone); a review that would start the next
// cycle of a loop whose PR you took out of autofix after it started
// (`magnum fix --off`, offEnds) ends it there instead, in the cap's form
// (endLoopForOff); a next cycle that cannot start ends it as needs attention with why, unless the PR moved
// on since the re-review (closed, or a newer head the operator pushed:
// loopMovedOn), which ends it quietly with fix.ended. A re-review whose
// judge turn a usage or login pause cut short after its judge was prompted
// did not end: dispatch continues that turn once the pause lifts
// (pauseContinues), so the loop stays in phase reviewing with a fix.waiting
// event and the continued round's end decides it; a continued turn that
// never comes back ends the loop as any waiting loop ends (an abort or an
// ignore, stopPR; the next start's recovery, recoverReviewingLoop, once the
// PR moved on). A re-review Codex refused, which the PR's fallback judge
// does again at once as the same forced round (roundJob.goesOn), keeps the loop
// waiting the same way. A review that requests changes with no new findings found
// something: the earlier findings it keeps open (fixRemains), as did one
// whose result keeps an earlier P0 to P2 open. raw is the
// loop's row as read: every end acts only while the row is still that
// (endFixRowIf), and the next cycle replaces only that row (claimFixRow), so
// a stop that ended the loop meanwhile wins quietly (errFixLoopGone). A
// daemon that drains for a restart holds the next cycle: the row stays in
// phase reviewing, marked held (holdNextCycle), and the restart's recovery
// goes on with it (recoverReviewingLoop).
func (e *Engine) continueFixLoop(ctx context.Context, job *fixJob, raw string, res pipeline.RoundResult) {
	st := job.state
	found, work := roundFindings(res), roundWork(res) // the cap's words count every finding, the cycles only the work
	described := res.Outcome == pipeline.OutcomePosted && e.reviewDescribed(job.repo, job.pr.Number, cmp.Or(res.TargetSHA, st.Head))
	remains, optional := fixRemains(res) || described, 0
	fctx := github.WithOp(ctx, opFix)
	read := e.threadsReader(fctx, job) // one GitHub read, made only when a look below needs it
	if !remains {
		optional = e.optionalLeft(ctx, job, res, read)
	}
	left := textx.Count(found, "finding", "findings") + " left"
	switch open := roundOpenProblems(res); {
	case found > 0:
	case open > 0:
		left = textx.Count(open, "earlier finding", "earlier findings") + " still open"
	case optional > 0:
		left = textx.Count(optional, "optional finding", "optional findings") + " left"
	case described && res.Event != "CHANGES_REQUESTED":
		left = "the description finding left"
	default:
		left = "earlier findings still open"
	}
	paused := e.pauseContinues(ctx, job.pr, res.Outcome)
	needs, answered, carried := st.NeedsYou, st.AnsweredSet(), st.Carried
	if !paused && (len(needs) > 0 || len(carried) > 0) { // what magnum's threads show now, the re-review's read of them first
		if len(needs) > 0 {
			needs, answered = e.freshNeedsYou(fctx, job, needs, answered, res.ReportDir, read)
		}
		carried = e.freshCarried(fctx, job, carried, res.ReportDir, read) // fix_carry.go
	}
	calls := len(needs) > 0 || len(carried) > 0
	callsText := func() string {
		return loopNeedsText(carried, needs, answered, st.Report, job.pr.URL, job.label(), true)
	}
	// New findings, or the description line, are the next cycle's work while
	// cycles are left, whatever calls the loop carries (fix_carry.go).
	next := (work > 0 || described) && st.Cycle < st.Cap
	off := e.offEnds(ctx, job)
	switch {
	case paused:
		e.log.Info(fmt.Sprintf("fix: the re-review's turn continues after a %s pause; the loop waits for it", res.Outcome),
			"subject", job.subject(), "cycle", st.Cycle)
		e.event(ctx, "info", job.subject(), "fix.waiting",
			fmt.Sprintf("the fix loop waits: the re-review's judge turn paused (%s) and continues after the pause", res.Outcome), job.loopData())
	case job.goesOn: // judge_fallback.go
		e.event(ctx, "info", job.subject(), "fix.waiting", "the fix loop waits: another judge does the refused re-review again at once", job.loopData())
	case res.Outcome != pipeline.OutcomePosted:
		msg := fmt.Sprintf("fix loop ended: the re-review did not post (%s)", cmp.Or(res.Outcome, pipeline.OutcomeError))
		if calls {
			msg += "; " + callsText()
		}
		e.endLoopForAttention(ctx, job, raw, "fix.failed", msg)
	case calls && (remains || optional > 0) && st.Cycle >= st.Cap: // the cap's words before the calls: the cap holds the look's start (fix_beside.go)
		e.endLoopForAttention(ctx, job, raw, "fix.capped", e.capMessage(ctx, job, res, found, left)+"; "+callsText())
	case calls && !next:
		e.endLoopForAttention(ctx, job, raw, "fix.needs_you", "fix: "+callsText())
	case !remains && optional == 0:
		e.fixLoopDone(ctx, job, raw, cmp.Or(res.TargetSHA, st.Head), found-work)
	case st.Cycle >= st.Cap:
		e.endLoopForAttention(ctx, job, raw, "fix.capped", e.capMessage(ctx, job, res, found, left))
	case off != nil: // the PR was taken out of autofix after the loop started: no next cycle
		cycles, left := e.loopTally(ctx, job, res, found, left)
		e.endLoopForOff(ctx, job, raw, calls, callsText, offEnd(off, cycles, "autofix", left, st.Report))
	default:
		// The next cycle carries the calls left so far to the loop's end, with
		// no details: the factory screen reads no carried record of magnum's
		// own loop (factory's fillFixer), so a carried call draws from its words.
		cont := st
		cont.Carried = carryOn(carried, st.Report, needs, answered, nil)
		_, err := e.startFix(ctx, job.pr, st.By, cont, nil)
		switch {
		case err == nil:
		case errors.Is(err, errFixLoopGone):
			e.log.Info("fix: the loop ended before its next cycle started", "subject", job.subject(), "why", err.Error())
		case errors.Is(err, errFixHandingOver): // fix_handover.go: the loop ends at its cycle boundary
			e.endLoopForHandover(ctx, job, raw, calls, callsText, left)
		case errors.Is(err, errFixDraining):
			e.log.Info("fix: the daemon is draining; the next cycle waits for the restart", "subject", job.subject(), "cycle", st.Cycle+1)
			e.holdNextCycle(ctx, job, raw, false)
		case errors.Is(err, errGitHubBudget): // github_floor.go
			e.event(ctx, "info", job.subject(), "fix.waiting",
				fmt.Sprintf("the fix loop waits: %s; cycle %d starts once it recovers", err.Error(), st.Cycle+1), job.loopData())
			e.holdNextCycle(ctx, job, raw, true)
		default:
			if why, moved := e.loopMovedOn(ctx, job.pr.ID, cmp.Or(res.TargetSHA, st.Head)); moved {
				if calls { // the calls are still the author's, as at an end with no next cycle
					e.endLoopForAttention(ctx, job, raw, "fix.needs_you", "fix: "+callsText())
				} else if e.endFixRowIf(ctx, job, raw) {
					e.event(ctx, "info", job.subject(), "fix.ended", fmt.Sprintf("the fix loop ends before cycle %d: %s", st.Cycle+1, why), job.loopData())
				}
				return
			}
			msg := fmt.Sprintf("fix loop ended: cycle %d did not start: %v", st.Cycle+1, err)
			if calls {
				msg += "; " + callsText()
			}
			e.endLoopForAttention(ctx, job, raw, "fix.failed", msg)
		}
	}
}

// capMessage is what a loop that reached its cap tells the operator: the
// loop's fix cycles and, once earlier loops of the PR ran some too, all the
// PR's ("5 fix cycles (14 on this PR)": a loop started by hand counts from
// cycle 1 again), and the findings the last re-review left, split by where
// they come from (store.FindingOrigin, the judge's title suffixes) so that
// a loop converging reads differently from one chasing its own fixes: "3
// findings left: 1 new, 0 missed earlier, 2 fallout of the fixes", then the
// fixer's last report. found is the review's finding count and left its
// words (findingsSplit adds the split).
func (e *Engine) capMessage(ctx context.Context, job *fixJob, res pipeline.RoundResult, found int, left string) string {
	cycles, left := e.loopTally(ctx, job, res, found, left)
	return fmt.Sprintf("%s, %s: %s", cycles, left, job.state.Report)
}

// loopTally is the two parts of the cap's words (capMessage), which the end
// of a loop you took out of autofix uses too (offEnd): the loop's fix
// cycles, with the PR's once earlier loops ran some, and left with the
// split of the review's found findings.
func (e *Engine) loopTally(ctx context.Context, job *fixJob, res pipeline.RoundResult, found int, left string) (string, string) {
	cycles := textx.Count(job.state.Cycle, "fix cycle", "fix cycles")
	if total := e.fixRunsOf(ctx, job.pr.ID); total > job.state.Cycle {
		cycles += fmt.Sprintf(" (%d on this PR)", total)
	}
	if split := e.findingsSplit(ctx, job.pr.ID, res.Round, found); split != "" {
		left += ": " + split
	}
	return cycles, left
}

// fixRunsOf is how many fix runs the PR has had, across all its loops: 0
// when they cannot be read.
func (e *Engine) fixRunsOf(ctx context.Context, prID int64) int {
	runs, err := e.st.RunsByPR(ctx, prID)
	if err != nil {
		e.log.Warn("fix: the PR's runs, for the cap's count of its fix cycles", "pr", prID, "err", err)
		return 0
	}
	return len(slices.DeleteFunc(runs, func(r store.Run) bool { return r.Kind != store.RunFix }))
}

// findingsSplit says how the findings the review of the PR's round posted
// divide, read from the titles the registry holds for that round
// (store.Finding, the result's provenance): "1 new, 0 missed earlier, 2
// fallout of the fixes". It is "" when the registry holds no posted titles
// for the round or not as many as the review counted (a result written
// without a ledger, or with an incomplete one): no split is better than a
// guessed one.
func (e *Engine) findingsSplit(ctx context.Context, prID int64, round, found int) string {
	if round <= 0 || found <= 0 {
		return ""
	}
	all, err := e.st.FindingsByPR(ctx, prID)
	if err != nil {
		e.log.Warn("fix: the PR's findings, for the cap's account of what is left", "pr", prID, "err", err)
		return ""
	}
	var titles []string
	var runID string
	for _, f := range all { // oldest first: a round recorded again counts once, by its last run
		if f.Round != round {
			continue
		}
		if f.RunID != runID {
			runID, titles = f.RunID, nil
		}
		if f.Verdict == store.FindingPosted {
			titles = append(titles, f.Title)
		}
	}
	if len(titles) != found {
		return ""
	}
	fresh, missed, fallout := store.SplitFindingTitles(titles)
	return fmt.Sprintf("%d new, %d missed earlier, %d fallout of the fixes", fresh, missed, fallout)
}

// loopMovedOn says why a loop's PR moved on after the re-review of head,
// which a next cycle that could not start may be because of: GitHub closed
// it, or its head is no longer head (the operator pushed meanwhile, and the
// push gets a review of its own). ok is false when it did not move on.
func (e *Engine) loopMovedOn(ctx context.Context, prID int64, head string) (string, bool) {
	pr, err := e.st.PRByID(ctx, prID)
	switch {
	case err != nil:
		return "", false
	case pr.GHState != store.GHOpen:
		return fmt.Sprintf("the PR is %s on GitHub", strings.ToLower(pr.GHState)), true
	case head != "" && pr.HeadSHA != head:
		return fmt.Sprintf("the head moved to %s after the re-review of %s", textx.ShortSHA(pr.HeadSHA), textx.ShortSHA(head)), true
	}
	return "", false
}

// fixLoopDone ends a loop whose re-review of head found nothing: its row
// goes (while it is still raw, endFixRowIf), fix.done is recorded and an
// info toast says how many cycles it took. One whose re-review left as work
// only fallout P3s, P3s in the code of its own fixes, says so
// (falloutEnd) where it says clean. A loop whose last fixer did not
// get all the other reviewers' items is clean for magnum's findings only,
// and its event and toast say so (othersUnread). A loop whose first cycle's
// merge of the parent was refused needs the operator for it instead of
// the toast (parentRefusedNote).
func (e *Engine) fixLoopDone(ctx context.Context, job *fixJob, raw, head string, fallout int) {
	st, pr := job.state, job.pr
	if !e.endFixRowIf(ctx, job, raw) {
		return
	}
	cycles := textx.Count(st.Cycle, "fix cycle", "fix cycles")
	msg := fmt.Sprintf("the fix loop ends clean after %s: the re-review of %s found nothing", cycles, textx.ShortSHA(head))
	what := fmt.Sprintf("PR #%d: clean after %s", pr.Number, cycles)
	body, line := pr.URL+"\nthe re-review of "+textx.ShortSHA(head)+" found nothing", ""
	if fallout > 0 {
		left := textx.Count(fallout, "optional P3", "optional P3s")
		msg = falloutEnd(st.Cycle, head, fallout)
		what = fmt.Sprintf("PR #%d: done after %s, %s left in its fixes", pr.Number, cycles, left)
		body = pr.URL + "\nthe re-review of " + textx.ShortSHA(head) + " left only " + left + " in the loop's own fixes"
	}
	if unread := job.othersUnread(); unread != "" { // fix_external.go
		msg += "; " + unread
		what = fmt.Sprintf("PR #%d: clean for Magnum's findings after %s", pr.Number, cycles)
		body, line = body+"\n"+unread, "; "+unread
	}
	e.event(ctx, "info", job.subject(), "fix.done", msg, job.loopData())
	if note := job.parentRefusedNote(); note != "" { // fix_parent.go: the parent the first cycle did not merge is yours
		e.event(ctx, "warn", job.subject(), "fix.needs_you", "fix: "+note, job.loopData())
		e.fixAttention(ctx, job, "fix: "+note)
		return
	}
	e.info(notify.Item{Key: fmt.Sprintf("fix-done:%d:%s", pr.ID, store.FormatTime(st.StartedAt)), Title: "Magnum: " + what,
		Body: body, Line: what + line + " " + pr.URL, Kind: kindFixEnded})
}

// endLoopForAttention ends a loop after its re-review as needs attention
// with msg: its row goes (while it is still raw, endFixRowIf; a loop a stop
// ended meanwhile is left to the stop), an event of kind names msg and the
// last report, and the operator is told as the fix job's attention
// (fixAttention), unless the round itself left the PR needing attention,
// whose account of why stays.
func (e *Engine) endLoopForAttention(ctx context.Context, job *fixJob, raw, kind, msg string) {
	if !e.endFixRowIf(ctx, job, raw) {
		return
	}
	e.event(ctx, "warn", job.subject(), kind, msg, job.loopData())
	if pr, err := e.st.PRByID(ctx, job.pr.ID); err == nil && pr.State == store.PRNeedsAttention {
		return
	}
	e.fixAttention(ctx, job, withParentRefused(withUnread(msg, job.othersUnread()), job)) // fix_settle.go, fix_parent.go
}

// endLoopForHandover ends, at its cycle boundary, a loop whose PR hands
// over to the factory (errFixHandingOver, fix_handover.go), where its next
// cycle would start: its row goes (while it is still raw, endFixRowIf) and
// fix.ended says that the factory takes what is left (left: the
// re-review's words). Calls the loop carried, which its next cycle would
// have carried on (calls, callsText), are the author's now, as at an end
// with no next cycle (fix.needs_you).
func (e *Engine) endLoopForHandover(ctx context.Context, job *fixJob, raw string, calls bool, callsText func() string, left string) {
	if calls {
		e.endLoopForAttention(ctx, job, raw, "fix.needs_you", "fix: "+callsText())
		return
	}
	if e.endFixRowIf(ctx, job, raw) {
		e.event(ctx, "info", job.subject(), "fix.ended", fmt.Sprintf("the fix loop ends at its cycle boundary: the PR hands over to the factory, "+
			"which takes what is left (%s)", left), job.loopData())
	}
}

// offEnds is the opt-out that took the job's PR out of autofix (`magnum fix
// --off`) after its loop started (FixOff.EndsLoop; nil: none), read at the
// cycle boundary: an --on since clears it, a session's that is over is gone
// (fixOff), and an opt-out from before the start
// (a `magnum fix` you asked for on a PR that was off) leaves the loop its
// cycles. A read that fails leaves them too, logged.
func (e *Engine) offEnds(ctx context.Context, job *fixJob) *FixOff {
	off, ok, err := e.fixOff(ctx, job.pr.ID)
	if err != nil {
		e.log.Warn("fix: read the PR's opt-out at the cycle boundary", "subject", job.subject(), "err", err)
	}
	if !ok || !off.EndsLoop(job.state.StartedAt) {
		return nil
	}
	return &off
}

// offLoopWords is what the answer to `magnum fix --off` says of the loop at
// work (st; label is the PR as `magnum abort` takes it): the loop runs on to
// its cycle boundary (offEnds), what still finishes by its phase, and the
// command that stops it now. magnum's own fixer pushes within its turn, and
// a stop puts its slot back at the reviewed head without keeping a commit
// under a ref (Slots.Resync), so for a fixer at work the words say where the
// commits it did not push stay, and never "before the push" or that the
// commits are kept, as the factory's answer does (its stop keeps them under
// a ref, internal/factory's offLoopWords).
func offLoopWords(st FixState, label string) string {
	still, left := "its fixer's turn, push and re-review still finish", " and leaves what the fixer committed and did not push in its slot's reflog only"
	if st.Phase == FixPhaseReviewing {
		still, left = "magnum's re-review of its push still finishes", ""
	}
	return fmt.Sprintf("the fix loop at work runs on (%s, cycle %d of %d): %s, then it ends; `magnum abort %s` stops it now%s",
		st.Phase, st.Cycle, st.Cap, still, label, left)
}

// endLoopForOff ends, at its cycle boundary, a loop whose PR you took out of
// autofix after it started (offEnds), where its next cycle would start, as
// endLoopForHandover does: its row goes (while it is still raw) and
// fix.ended says msg, why and what the re-review left (offEnd). Calls the
// loop carried, which its next cycle would have carried on (calls,
// callsText), are yours, after msg, as at the cap (fix.needs_you).
func (e *Engine) endLoopForOff(ctx context.Context, job *fixJob, raw string, calls bool, callsText func() string, msg string) {
	if calls {
		e.endLoopForAttention(ctx, job, raw, "fix.needs_you", msg+"; "+callsText())
		return
	}
	if e.endFixRowIf(ctx, job, raw) {
		e.event(ctx, "info", job.subject(), "fix.ended", msg, job.loopData())
	}
}

// endFixRowIf ends the job's loop by removing its row while the row is still
// raw, as read (Store.DeleteKVIf), and reports whether it did: false when a
// stop ended the loop or a cycle took it on meanwhile, which then owns it.
func (e *Engine) endFixRowIf(ctx context.Context, job *fixJob, raw string) bool {
	gone, err := e.st.DeleteKVIf(ctx, KVPRFix(job.pr.ID), raw)
	if err != nil {
		e.log.Warn("fix: end the loop's row", "subject", job.subject(), "err", err)
	} else if !gone {
		e.log.Info("fix: the loop's row changed before its end; nothing to end", "subject", job.subject())
	}
	return gone
}

// holdNextCycle keeps the job's loop, whose re-review called for a next
// cycle that a drain for a restart refused (errFixDraining), in phase
// reviewing with its row marked held (FixState.Held, compare-and-set
// against raw, as read; a stop that ended the loop meanwhile wins), so that
// no round that ends afterwards is taken for its re-review
// (notLoopsReReview) and the restart's recovery starts the held cycle
// (recoverReviewingLoop). The PR joins drainHeld: a drain lifted without a
// restart goes on with it (continueDrainHeldLoops). budget: the GitHub
// floor refused the cycle (githubBudgetError) instead: the PR joins
// budgetHeld, and the tick that finds the budget recovered goes on with it
// (continueBudgetHeld).
func (e *Engine) holdNextCycle(ctx context.Context, job *fixJob, raw string, budget bool) {
	e.mu.Lock()
	if budget {
		e.budgetHeld[job.pr.ID] = true
	} else {
		e.drainHeld[job.pr.ID] = true
	}
	e.mu.Unlock()
	if job.state.Held {
		return
	}
	st := job.state
	st.Held = true
	b, err := json.Marshal(st)
	if err != nil {
		e.log.Warn("fix: hold the next cycle", "subject", job.subject(), "err", err)
		return
	}
	switch held, err := e.st.SetKVIf(ctx, KVPRFix(job.pr.ID), raw, string(b)); {
	case err != nil:
		e.log.Warn("fix: hold the next cycle", "subject", job.subject(), "err", err)
	case !held:
		e.log.Info("fix: the loop's row changed before its hold; nothing to hold", "subject", job.subject())
	}
}

// continueDrainHeldLoops goes on with the loops a drain held before their
// next cycle (drainHeld), once that drain ended without a restart
// (continueAfterDrain): each gets the decision the restart's recovery would have made
// (recoverReviewingLoop), so none is stranded in phase reviewing until the
// next start. Only the loops the drain held are looked at: a loop whose
// re-review is still running gets its decision from that round's hook, and
// so does a held loop whose PR has another round in flight, at that round's
// end (fixAfterRound). A `magnum fix` the drain held (holdFix) starts as the
// restart would have started it (startHeldFix).
func (e *Engine) continueDrainHeldLoops(ctx context.Context) {
	e.mu.Lock()
	held := slices.Sorted(maps.Keys(e.drainHeld))
	clear(e.drainHeld)
	e.mu.Unlock()
	for _, id := range held {
		e.continueHeldLoop(ctx, id, "after the drain", "while a drain held it")
	}
}

// continueHeldLoop goes on with what a hold kept on the PR id once the hold
// ended (after: "after the drain", "after the GitHub budget recovered"): a
// held fix starts (startHeldFix), else a loop held before its next cycle
// gets the decision the restart's recovery would have made
// (recoverReviewingLoop; while: "while a drain held it", for its event).
func (e *Engine) continueHeldLoop(ctx context.Context, id int64, after, while string) {
	if e.startHeldFix(ctx, id, after) { // fix_held.go
		return
	}
	st, raw, ok, err := e.fixRow(ctx, id)
	if err != nil || !ok || st.Phase != FixPhaseReviewing {
		return
	}
	pr, err := e.st.PRByID(ctx, id)
	if err != nil {
		return
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return
	}
	e.recoverReviewingLoop(ctx, e.loopJob(ctx, repo, pr, st), raw, while)
}

// recoverReviewingLoop goes on with a loop left in phase reviewing (raw: its
// row as read) by a stopped daemon (at startup), by a drain lifted without
// a restart (continueDrainHeldLoops) or by a round that was not its
// re-review (fixAfterRound); while says when ("while the daemon was
// stopped"). A PR with a round in flight or paused keeps the loop: that
// round's end comes back through the hook. A PR waiting in line keeps a
// loop whose re-review still has to run: the round's recovery re-reviews
// and the hook decides after it. A loop held for the restart (Held) waits
// for no queued round: its re-review ended, the reply round or other round
// in line is not it, and the held cycle starts now. A PR reviewed at the
// loop's head (or waiting in line there, for a held loop) had its re-review
// post while a stop or a drain kept the hook from deciding, or held what it
// decided: the hook's decision is made now, on the last review posted at
// that head. Any other PR has moved on (a newer head, closed, needing
// attention): the loop ends quietly with fix.ended.
func (e *Engine) recoverReviewingLoop(ctx context.Context, job *fixJob, raw, while string) {
	pr, st := job.pr, job.state
	waiting := slices.Contains(waitingStates, pr.State)
	switch {
	case slices.Contains(store.InFlightStates, pr.State), pr.State == store.PRPaused, waiting && !st.Held:
		return
	case (pr.State == store.PRReviewed || waiting) && pr.HeadSHA == st.Head && deref(pr.ReviewedSHA) == st.Head:
		if res, ok := e.postedReReview(ctx, pr, st.Head); ok {
			e.continueFixLoop(ctx, job, raw, res)
			return
		}
	}
	if !e.endFixRowIf(ctx, job, raw) {
		return
	}
	e.event(ctx, "info", job.subject(), "fix.ended", fmt.Sprintf("the fix loop ends: its PR moved on %s (%s at %s, the loop waited at %s)",
		while, pr.State, textx.ShortSHA(pr.HeadSHA), textx.ShortSHA(st.Head)), job.loopData())
}

// postedReReview is the result of the review magnum posted on the PR at head,
// as the round that posted it reported it: its findings, the earlier ones it
// keeps open by priority and its event, read back from its stored result
// (ok false when there is none at head).
func (e *Engine) postedReReview(ctx context.Context, pr store.PR, head string) (pipeline.RoundResult, bool) {
	sums, err := e.st.LastReviewSummaries(ctx, []int64{pr.ID})
	sum, ok := sums[pr.ID]
	if err != nil || !ok || sum.SHA != head {
		return pipeline.RoundResult{}, false
	}
	event := strings.ToUpper(sum.Event)
	switch event {
	case "REQUEST_CHANGES":
		event = "CHANGES_REQUESTED"
	case "APPROVE":
		event = "APPROVED"
	case "COMMENT":
		event = "COMMENTED"
	}
	res := pipeline.RoundResult{Outcome: pipeline.OutcomePosted, TargetSHA: head, ReviewURL: sum.URL, ReviewID: sum.ReviewID, Event: event,
		Findings: map[string]int{"P0": sum.Counts[0], "P1": sum.Counts[1], "P2": sum.Counts[2], "P3": sum.Counts[3]}, FalloutP3: sum.FalloutP3}
	if o := sum.OpenCounts; o != nil {
		res.PreviousOpen = map[string]int{"P0": o[0], "P1": o[1], "P2": o[2], "P3": o[3]}
	}
	if run, err := e.st.RunByID(ctx, sum.RunID); err == nil {
		res.Round = run.Round // the cap finds the round's finding titles by it
	}
	return res, true
}

// autofix starts a fix loop by itself after a round that posted a review
// with findings (beyond P3s in the code of earlier fixes: roundWork), not
// an approval, on a PR whose watch says autofix = "own",
// whose author is the operator and which was not switched out of autofix
// (KVPRFixOff). startFix's refusals (a head that moved since the review, a
// fork, a slot that is not free to use, ...) are logged, never toasted: the
// operator asked for nothing. A watch without a fix role is logged once per
// PR.
func (e *Engine) autofix(ctx context.Context, repo store.Repo, pr store.PR, res pipeline.RoundResult) {
	w := e.cfg.WatchFor(repo.FullName())
	if w == nil || e.cfg.AutofixFor(w) != config.AutofixOwn || res.Outcome != pipeline.OutcomePosted ||
		roundWork(res) == 0 || res.Event == "APPROVED" || !e.ownPR(pr) {
		return
	}
	subject := prSubject(repo, pr.Number)
	switch _, off, err := e.fixOff(ctx, pr.ID); {
	case err != nil:
		e.log.Warn("autofix: the PR's opt-out cannot be read; no fix loop starts", "subject", subject, "err", err)
		return
	case off:
		e.log.Info("autofix: fix is off for the PR (magnum fix --on lifts it)", "subject", subject)
		return
	}
	if _, ok := e.cfg.FixRoleFor(w); !ok {
		if e.firstAutofixWithoutRole(pr.ID) {
			e.log.Info("autofix: no fix role for "+repo.FullName(), "subject", subject)
		}
		return
	}
	job, err := e.startFix(ctx, pr, autofixBy, FixState{}, nil)
	var budget *githubBudgetError
	switch {
	case errors.As(err, &budget): // github_floor.go: held until the budget recovers
		res, herr := e.holdFix(ctx, pr, false, autofixBy, fixHold{low: &budget.low, job: budget.job})
		e.log.Info("autofix: the fix loop waits for the GitHub budget", "subject", subject, "why", err.Error(), "held", res, "err", herr)
		return
	case err != nil:
		e.log.Info("autofix: no fix loop started", "subject", subject, "why", err.Error())
		return
	}
	e.log.Info("autofix: fix loop started", "subject", subject, "role", job.role.Name, "cycles", job.state.Cap)
}

// autofixGone is why an autofix the GitHub floor held starts no more ("" =
// it starts): autofix's own checks of the PR again, now that it would
// start (a watch that no longer asks for it, a PR that is not yours, fix
// switched off with `magnum fix --off`, no fix role).
func (e *Engine) autofixGone(ctx context.Context, repo store.Repo, pr store.PR) string {
	w := e.cfg.WatchFor(repo.FullName())
	switch {
	case w == nil:
		return repo.FullName() + " is no longer watched"
	case e.cfg.AutofixFor(w) != config.AutofixOwn:
		return "autofix is no longer on for its watch"
	case !e.ownPR(pr):
		return "the PR is not yours"
	}
	switch handing, err := e.handingOver(ctx, pr); { // fix_handover.go
	case err != nil:
		return "whether it hands over to the factory cannot be read: " + err.Error()
	case handing:
		return "the PR hands over to the factory"
	}
	switch _, off, err := e.fixOff(ctx, pr.ID); {
	case err != nil:
		return "its opt-out cannot be read: " + err.Error()
	case off:
		return "fix is off for the PR (magnum fix --off)"
	}
	if _, ok := e.cfg.FixRoleFor(w); !ok {
		return "its watch has no fix role"
	}
	return ""
}

// firstAutofixWithoutRole reports whether autofix found no fix role for the
// PR for the first time since the daemon started.
func (e *Engine) firstAutofixWithoutRole(prID int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.autofixNoRole[prID] {
		return false
	}
	e.autofixNoRole[prID] = true
	return true
}

// loopJob is the PR's loop in st as a fix job without a run (the hook's and
// the recovery's, which no cycle runs): its repository, watch, pool, fix
// role and slot, for failFix, fixAttention and the events.
func (e *Engine) loopJob(ctx context.Context, repo store.Repo, pr store.PR, st FixState) *fixJob {
	job := &fixJob{repo: repo, pr: pr, state: st}
	if w := e.cfg.WatchFor(repo.FullName()); w != nil {
		job.watch, job.pool = *w, e.cfg.PoolFor(repo.FullName())
		if role, ok := e.cfg.FixRoleFor(w); ok {
			job.role = role
		}
	}
	if slot, has, err := e.slotOf(ctx, pr.ID); err == nil && has {
		job.slot = slot
	}
	return job
}

// loopData is the data of an event about the job's loop between its cycles:
// the role, the cycle, the cap, who started the loop and its last report.
func (j *fixJob) loopData() map[string]any {
	data := j.eventData()
	if j.run.ID == "" {
		delete(data, "run")
	}
	data["report"], data["by"] = j.state.Report, j.state.By
	if data["role"] == "" {
		data["role"] = j.state.Role
	}
	return data
}

// fixRemains reports whether a posted re-review leaves something to fix:
// new findings that are work (roundWork), a changes request with none,
// which keeps earlier findings open, or earlier P0 to P2 findings it keeps
// open (roundOpenProblems: a comment that says "Fix 1 problem before
// merging" with nothing new).
func fixRemains(res pipeline.RoundResult) bool {
	return roundWork(res) > 0 || res.Event == "CHANGES_REQUESTED" || roundOpenProblems(res) > 0
}

// optionalLeft is how many optional items the posted re-review res left
// on the job's PR (its simplifications and the earlier P3s it keeps open,
// from its summary) when the PR's watch says autofix = "open": there they
// are work as findings are (rule A1, reviewWork), and the loop goes on
// with them within its cycles, where an end as done would have the look
// start a new loop on the loop's own re-review. The P3s the operator holds
// as optional calls (openOptionalAt) are no fixer's work: a next cycle
// would only list them again. 0 under any other value,
// whose loops end on them as before, and when the summary cannot be read
// or is not that re-review's.
func (e *Engine) optionalLeft(ctx context.Context, job *fixJob, res pipeline.RoundResult, read func() ([]github.Thread, error)) int {
	if w := e.cfg.WatchFor(job.repo.FullName()); w == nil || e.cfg.AutofixFor(w) != config.AutofixOpen || res.Outcome != pipeline.OutcomePosted {
		return 0
	}
	sums, err := e.st.LastReviewSummaries(ctx, []int64{job.pr.ID})
	sum, ok := sums[job.pr.ID]
	if err != nil || !ok || sum.SHA != cmp.Or(res.TargetSHA, job.state.Head) || res.ReviewID != 0 && sum.ReviewID != res.ReviewID {
		return 0
	}
	return sum.Simplifications + max(openP3(sum)-e.openOptionalAt(ctx, job, read), 0)
}

// roundOpenProblems is how many earlier P0 to P2 findings a round's review
// keeps open (an open P3 stays optional); 0 when its result gave no
// priorities.
func roundOpenProblems(res pipeline.RoundResult) int {
	return res.PreviousOpen["P0"] + res.PreviousOpen["P1"] + res.PreviousOpen["P2"]
}

// roundFindings is how many findings (P0 to P3) a round's review posted.
func roundFindings(res pipeline.RoundResult) int {
	return res.Findings["P0"] + res.Findings["P1"] + res.Findings["P2"] + res.Findings["P3"]
}

// roundWork is how many of the findings a round's review posted are fix
// work: all but its P3s in the code of a fix of an earlier finding
// (RoundResult.FalloutP3, at most its P3s), which are polish
// (store.ReviewSummary.WorkCounts).
func roundWork(res pipeline.RoundResult) int {
	return roundFindings(res) - min(max(res.FalloutP3, 0), max(res.Findings["P3"], 0))
}
