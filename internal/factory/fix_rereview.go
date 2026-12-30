package factory

// The re-review of a fixer's push and the loop's next step (DECISIONS "The
// factory's fix loop settles and cycles"; the port of the engine's
// fixReReview, fixAfterRound and continueFixLoop), by the contract the
// reviewer's P1 on T4a.2 names:
//
//   - The hand-off. Magnum's dispatch waits on the factory only in phase
//     fixing, so the loop stays in fixing, its lease renewed, from the
//     fixer's push through the confirmation and the replies until magnum's
//     requests table holds the forced re-review (a review request with the
//     fix's FixRef: the work, the cycle and the pushed head), and then until
//     magnum's daemon answered it, for fixAnswerWait at most (a daemon that
//     does not run answers it when it starts): its answer forces the PR's
//     round with the FixRef, which no plain round of the push can take the
//     place of. Only then does the loop move to reviewing, which holds
//     nothing, its fixer parked (its conversation kept) and its checkout
//     kept for the next cycle.
//   - The request is an effect keyed by its FixRef: the loop's record names
//     it before the request is written (Intent), so a restart that cut the
//     request's id from the record finds the request in magnum's table and
//     asks no second one.
//   - The end is read only from magnum's fix.factory_round that names the
//     FixRef, read only and after a restart too (MagnumFixes.FixReReview):
//     posted goes on by the engine's rules (continueLoop: the next cycle,
//     done, the cap or needs you); stopped (another forced round took its
//     place, your abort, the PR's close) ends the loop and says why; error
//     and any other outcome end it as failed; a request magnum answers as
//     failed (an older build that does not know the factory's re-review, a
//     refusal) ends the cycle with why and starts nothing.
//   - No end within [pipeline] magnum_late_after of the request (0: never)
//     needs you, with the factory's alert.
//
// The next cycle goes back in line (queued, its cycle counted, at the head
// the re-review reviewed), so it starts as any fix does: within
// fix_max_active, under a fresh lease and owner row, on magnum's last
// review, claiming its checkout again at the PR's remote head, the push;
// a PR that moved off that head or closed while it waited ends the loop
// (fixStartable, the engine's loopMovedOn).
// The cycle cap is fix_cycles (the PR's [[watch]]'s, else [pipeline]'s:
// pr_work.cap, set when the loop was queued); the cap's words come before
// any calls the loop carries.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixAskFor bounds the ticks that try to ask magnum's re-review of a push
// whose request cannot be written: past it, the loop ends as failed.
const fixAskFor = 30 * time.Minute

// fixAnswerWait is how long the loop stays in phase fixing after its
// request for magnum's daemon to answer it: a lease's span.
func (e *Engine) fixAnswerWait() time.Duration { return e.fixLeaseFor() }

// reReview asks magnum's forced re-review of the push of PR work w's loop
// l (its ReReview, the effect: the file's doc) and moves the loop to
// reviewing once magnum answered the request. The work is in phase fixing
// under the lease throughout.
func (e *Engine) reReview(ctx context.Context, w registry.PRWork, l fixLoop) {
	rr := l.ReReview
	if rr == nil {
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: "fix settle failed: the loop's record names no re-review to ask"})
		return
	}
	ref, now := PRRef{Repo: w.Repo, Number: w.Number}, e.now()
	if rr.Request == 0 {
		got, err := e.d.Fixes.FixReReview(ctx, ref, rr.Ref, 0, rr.Intent)
		if err != nil {
			e.fixNote(ctx, w, "rereview read", "magnum's registry cannot be read for the re-review's request ("+err.Error()+"): the next tick tries again")
			return
		}
		if got.Request == 0 {
			id, err := e.askMagnum(ctx, engine.ReqReview, engine.ReviewPayload{PRTarget: engine.PRTarget{Repo: w.Repo, Number: w.Number},
				FixRef: &rr.Ref, LocalRound: rr.Local}) // the cycle's last local round (fix_local.go); magnum decides
			if err != nil {
				if now.Sub(rr.Intent) >= fixAskFor {
					e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: withCalls(fmt.Sprintf("fix settle failed: magnum's re-review "+
						"of %s could not be asked for %s: %v", textx.ShortSHA(rr.Ref.Head), textx.DurationWords(fixAskFor), err), l, e.prURLOf(ctx, w), workKey(w))})
					return
				}
				e.fixNote(ctx, w, "rereview ask", "magnum's re-review of the push cannot be asked yet ("+err.Error()+"): the next tick tries again")
				return
			}
			got.Request = id
		}
		rr.Request, rr.Asked = got.Request, now.UTC()
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record the re-review's request", "work", w.ID, "err", err)
		}
		e.event(ctx, w.TaskID, "fix.rereview", registry.PhaseInfo, fmt.Sprintf("%s: asked magnum's re-review of the push of %s (cycle %d of %d; "+
			"magnum request %d)", workKey(w), textx.ShortSHA(rr.Ref.Head), w.Cycle, w.Cap, rr.Request))
	}
	if rr.Answered.IsZero() {
		got, err := e.d.Fixes.FixReReview(ctx, ref, rr.Ref, rr.Request, rr.Intent)
		answered := false
		switch {
		case err != nil:
		case got.End != nil:
			answered = true // its round ended already: the reviewing pass reads it
		case got.State == store.RequestFailed:
			e.reReviewRefused(ctx, w, l, got.Answer)
			return
		case got.Gone, got.State == store.RequestDone:
			answered = true
		}
		if !answered && now.Sub(rr.Asked) < e.fixAnswerWait() {
			e.fixNote(ctx, w, "rereview answer", fmt.Sprintf("magnum's daemon has not answered the re-review of %s yet (request %d): the loop "+
				"holds magnum's rounds until it does, at most %s", textx.ShortSHA(rr.Ref.Head), rr.Request, textx.DurationWords(e.fixAnswerWait())))
			return
		}
		rr.Answered = now.UTC()
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record the re-review's answer", "work", w.ID, "err", err)
		}
	}
	e.toReviewing(ctx, w, rr)
}

// toReviewing moves PR work w's loop, whose re-review rr magnum holds, to
// reviewing: the pushed head as the work's, with the pushed heads, the
// cycle's span closed (fixLoop.busy), its lease released and its fixer
// parked, its conversation kept for the next cycle; the checkout stays the
// loop's.
func (e *Engine) toReviewing(ctx context.Context, w registry.PRWork, rr *fixReReview) {
	pushed := append(slices.Clone(w.Pushed), fixwork.CIPush{Head: rr.Ref.Head, At: e.now().UTC()})
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, registry.PRWorkReviewing, func(u *registry.PRWorkUpdate) {
		u.Set("head", rr.Ref.Head)
		u.Pushed(pushed)
		u.Worked()
	}); err != nil {
		e.log.Warn("fix lane: move a loop to its re-review", "work", w.ID, "err", err)
		return
	}
	e.endSpan(w, "") // the cycle's span ends: no fixer of the loop works while magnum re-reviews
	e.releaseLease(ctx, w)
	if err := e.d.Runtime.ParkFixer(ctx, w.ID); err != nil {
		e.log.Warn("fix lane: park the fixer while its push is re-reviewed", "work", w.ID, "err", err)
	}
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.reviewing", registry.PhaseInfo, fmt.Sprintf("%s: the loop waits for magnum's re-review of %s (request %d)",
		workKey(w), textx.ShortSHA(rr.Ref.Head), rr.Request))
}

// reReviewRefused ends the cycle of PR work w's loop l whose re-review
// request magnum answered as failed (answer: magnum's words, never PR
// text), naming why, and starts nothing: an older build of magnum's that
// does not know the factory's re-review (an unknown kind, or a field it
// predates), or a refusal (fixRefRefusal: the factory does not fix the PR,
// a round in progress, a closed PR).
func (e *Engine) reReviewRefused(ctx context.Context, w registry.PRWork, l fixLoop, answer string) {
	head := textx.ShortSHA(l.ReReview.Ref.Head)
	why := fmt.Sprintf("fix loop ended: magnum refused the re-review of %s: %s", head, textx.Clip(textx.FirstLine(answer), 300))
	if strings.Contains(answer, "unknown request kind") || strings.Contains(answer, "this daemon predates") ||
		strings.Contains(answer, "unknown field") {
		why = fmt.Sprintf("fix loop ended: magnum's daemon runs a build older than the factory's and does not know its re-review of %s (%s): "+
			"restart it on this build (`magnum daemon-restart --drain`)", head, textx.Clip(textx.FirstLine(answer), 200))
	}
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: withCalls(why, l, e.prURLOf(ctx, w), workKey(w))})
}

// withCalls is msg with every call loop l has for you at its end, its last
// cycle's and the ones it carries ("; …"); msg alone when it has none.
func withCalls(msg string, l fixLoop, prURL, ref string) string {
	if !l.calls() {
		return msg
	}
	return msg + "; " + fixwork.LoopNeedsText(l.Carried, l.NeedsYou, l.answeredSet(), l.Report, prURL, ref, true)
}

// tendReviewing is the lane's pass over PR work w, whose loop waits in
// reviewing for magnum's re-review of its push: the round's end by the
// loop's FixRef (continueLoop), a request magnum answered as failed, or
// none within magnum_late_after of the request, which needs you.
func (e *Engine) tendReviewing(ctx context.Context, w registry.PRWork) {
	l, ok, err := e.readLoop(w)
	switch {
	case err != nil:
		e.fixNote(ctx, w, "loop record", "the loop's record cannot be read ("+err.Error()+"): the loop waits")
		return
	case !ok || l.ReReview == nil || l.ReReview.Request == 0:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: "fix loop ended: its record names no re-review it waits for"})
		return
	}
	rr := l.ReReview
	got, err := e.d.Fixes.FixReReview(ctx, PRRef{Repo: w.Repo, Number: w.Number}, rr.Ref, rr.Request, rr.Intent)
	switch {
	case err != nil:
		e.fixNote(ctx, w, "rereview read", "magnum's registry cannot be read for the re-review's end ("+err.Error()+"): the loop waits")
		return
	case got.End != nil:
		e.continueLoop(ctx, w, l, *got.End)
		return
	case got.State == store.RequestFailed:
		e.reReviewRefused(ctx, w, l, got.Answer)
		return
	}
	if late := e.cfg.Pipeline.MagnumLateAfter.Duration; late > 0 && e.now().Sub(rr.Asked) >= late {
		e.abortReReview(ctx, w, l, fmt.Sprintf("it did not come within %s of its request", textx.DurationWords(late)))
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: withCalls(fmt.Sprintf(rereviewLateLead+"%s "+
			"did not come within %s of its request ([pipeline] magnum_late_after)", textx.ShortSHA(rr.Ref.Head), textx.DurationWords(late)),
			l, e.prURLOf(ctx, w), workKey(w))})
		return
	}
	e.fixNote(ctx, w, "reviewing", fmt.Sprintf("the loop waits for magnum's re-review of %s (request %d)", textx.ShortSHA(rr.Ref.Head),
		rr.Request))
}

// The words that start the attention of a loop that ended because magnum's
// re-review did not post, or did not come in time, which the heartbeat's
// rereview_posted rule reads (heartbeat.go).
const (
	rereviewUnpostedLead = "fix loop ended: the re-review did not post "
	rereviewLateLead     = "fix loop ended: magnum's re-review of "
)

// continueLoop takes PR work w's loop l, whose re-review ended (end, as
// magnum's fix.factory_round says it), to its next step (the port of the
// engine's continueFixLoop): a re-review that posted with findings, or a
// `Description: ✗` line in its body, runs the next cycle while cycles are
// left (the calls the loop has so far carried on to its end); one that
// found nothing and keeps nothing open ends it as done, and so does one
// whose only new findings are P3s in the code of the loop's own fixes
// (store.ReviewSummary.WorkFindings: polish, which starts no cycle under
// any autofix value; fixwork.FalloutEnd says so); at the cap it
// ends as capped, the cap's words before any calls; with calls and no next
// cycle it ends as needs you; a review that would start the next cycle of a
// loop whose PR you took out of the factory's fixes after it started
// (`magnum fix --off`, fixwork.FixOff.EndsLoop, w read at this boundary)
// ends it there, quietly in the cap's form (offWords), with calls as needs
// you; a stop ends it quietly (with calls: needs
// you), a close quietly, and any other outcome as failed. A posted review
// magnum's registry no longer has as its last at the head the round
// reviewed (the PR moved on since) ends the loop quietly. A reversal of
// the cycle's local fix (fix_escapes.go) holds its own thread alone: the
// loop goes on beside it, or ends (fix_reversal.go). The defaults the
// review keeps open are no work; findings it keeps open at a default's
// priority that it cannot be tied to end the loop needing you, at the cap
// as capped (fix_defaults.go).
func (e *Engine) continueLoop(ctx context.Context, w registry.PRWork, l fixLoop, end FixRoundEnd) {
	key, prURL := workKey(w), e.prURLOf(ctx, w)
	head := cmp.Or(end.TargetSHA, l.ReReview.Ref.Head)
	if (l.calls() || len(l.Optional) > 0) && e.threadsWait(ctx, w, "its loop's end") {
		return // the next pass reads its re-review's end again
	}
	read := e.threadsOnce(ctx, w) // one read of the PR's threads, for every look of the end
	l = e.freshCalls(ctx, w, l, head, read)
	callsText := func() string {
		return fixwork.LoopNeedsText(l.Carried, l.NeedsYou, l.answeredSet(), l.Report, prURL, key, true)
	}
	calls := l.calls()
	switch end.Outcome {
	case pipeline.OutcomePosted:
	case pipeline.OutcomeClosed:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: fmt.Sprintf("the fix loop ends: the PR closed during the re-review of %s",
			textx.ShortSHA(head))})
		return
	case pipeline.OutcomeStopped:
		if calls {
			e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: " + callsText(), calls: true})
			return
		}
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: fmt.Sprintf("the fix loop ends: magnum's re-review of %s was stopped (%s)",
			textx.ShortSHA(head), cmp.Or(end.By, "stopped"))})
		return
	default:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: withCalls(fmt.Sprintf(rereviewUnpostedLead+"(%s)",
			cmp.Or(end.Outcome, pipeline.OutcomeError)), l, prURL, key)})
		return
	}
	fp, err := e.d.Fixes.FixPR(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	switch {
	case err != nil:
		e.fixNote(ctx, w, "rereview summary", "magnum's registry cannot be read for the re-review's findings ("+err.Error()+"): the loop waits")
		return
	case !fp.HasReview || fp.Review.SHA != head:
		if calls {
			e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: " + callsText(), calls: true})
			return
		}
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: fmt.Sprintf("the fix loop ends: magnum's last review is no longer the re-review of %s",
			textx.ShortSHA(head))})
		return
	}
	sum := fp.Review
	described := e.reviewDescribes(w.Repo, w.Number, head)
	var check fixEscapeCheck
	if t, ok, err := e.readTurn(w); err == nil && ok && t.Cycle == w.Cycle { // fix_escapes.go: what the cycle's local rounds missed
		check = e.localEscapes(ctx, w, l.ReReview, t)
	}
	// fix_defaults.go: the reversals and the defaults the review keeps open, counted out in one place
	work := reviewLeftOf(sum, end, check, l.Defaults, e.defaultTiesOf(ctx, w, fp, end, l.Defaults, read))
	if len(check.Reversals) > 0 {
		e.continueBeside(ctx, w, l, check, work, fp, head, described, read) // fix_reversal.go: the loop goes on beside it, or ends
		return
	}
	found, open := work.found, work.open
	fallout := sum.Findings() - sum.WorkFindings() // P3s in the loop's own fixes: no cycle's work, but the cap's words count them
	remains := found > 0 || work.requests || open > 0 || described
	optional := 0
	if !remains {
		optional = e.optionalLeft(w, l, fp, read)
	}
	left := textx.Count(found+fallout, "finding", "findings") + " left"
	switch {
	case found+fallout > 0:
	case open > 0:
		left = textx.Count(open, "earlier finding", "earlier findings") + " still open"
	case optional > 0:
		left = textx.Count(optional, "optional finding", "optional findings") + " left"
	case described && sum.Event != "REQUEST_CHANGES":
		left = "the description finding left"
	default:
		left = "earlier findings still open"
	}
	next := (found > 0 || described) && w.Cycle < w.Cap
	// fix_defaults.go: open findings at a default's priority that the review cannot be tied to are neither counted out nor a cycle's (FR1)
	unmatched := ""
	if len(work.unmatched) > 0 {
		unmatched = unmatchedWords(head, work.atDefaults, work.unmatched, work.unread)
	}
	w.FixOff = e.offNow(ctx, w)
	switch {
	case unmatched != "" && w.Cycle >= w.Cap: // the cap's words first, as beside a reversal
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.capped", cause: causeCapped, msg: withCalls(e.capWords(w, l, left)+"; "+unmatched, l, prURL, key)})
	case unmatched != "":
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCalls("fix: "+unmatched, l, prURL, key)})
	case calls && (remains || optional > 0) && w.Cycle >= w.Cap: // the cap's words before the calls: the cap holds the look's start (fix_beside.go)
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.capped", cause: causeCapped, msg: e.capWords(w, l, left) + "; " + callsText()})
	case calls && !next:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: "fix: " + callsText(), calls: true})
	case !remains && optional == 0 && work.defaulted > 0: // fix_defaults.go: what it keeps open is the defaults, yours to overturn
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.done", msg: fmt.Sprintf("the fix loop ends after %s: the re-review of %s keeps open only %s "+
			"whose safer option the fixer took by default", textx.Count(w.Cycle, "fix cycle", "fix cycles"), textx.ShortSHA(head),
			textx.Count(work.defaulted, "finding", "findings"))})
	case !remains && optional == 0 && fallout > 0:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.done", msg: fixwork.FalloutEnd(w.Cycle, head, fallout)})
	case !remains && optional == 0:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.done", msg: fmt.Sprintf("the fix loop ends clean after %s: the re-review of %s found nothing",
			textx.Count(w.Cycle, "fix cycle", "fix cycles"), textx.ShortSHA(head))})
	case w.Cycle >= w.Cap:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.capped", cause: causeCapped, msg: e.capWords(w, l, left)})
	case w.FixOff.EndsLoop(l.StartedAt) && calls: // you took the PR out after the loop started: no next cycle, the calls yours
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: offWords(w, l, left) + "; " + callsText(), calls: true})
	case w.FixOff.EndsLoop(l.StartedAt):
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: offWords(w, l, left)})
	default:
		e.nextCycle(ctx, w, l, head)
	}
}

// freshCalls is loop l's calls (its last cycle's and the ones it carries)
// as magnum's own threads show them now: in the threads file of the
// re-review of head, when the round wrote it after each call's report,
// else as GitHub lists them, one read of the PR's threads as its poll
// identity for every call (the engine's freshNeedsYou and freshCarried;
// threadsOnce): a thread resolved asks nothing, one with the answer its
// call asks for asks only to resolve it. A read that fails keeps the calls
// as they are. A group left with no entry goes, and a fix.calls_settled
// event counts what changed.
func (e *Engine) freshCalls(ctx context.Context, w registry.PRWork, l fixLoop, head string, threads func() ([]github.Thread, error)) fixLoop {
	if !l.calls() {
		return l
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	dir := e.d.Layout.ReviewDir(owner, name, w.Number, head)
	var pr FixPR
	if fp, err := e.d.Fixes.FixPR(ctx, PRRef{Repo: w.Repo, Number: w.Number}); err == nil {
		pr = fp
	}
	read := e.magnumThreadsNow(w, pr, threads)
	resolved, answered := 0, 0
	fresh := func(entries []string, known map[string]bool, report string) ([]string, []string) {
		needs, ans, n, _ := fixwork.FreshNow(entries, known, report, dir, read)
		if resolved += n; !maps.Equal(ans, known) {
			answered += len(ans)
		}
		return needs, fixwork.AnsweredOf(needs, ans)
	}
	l.NeedsYou, l.Answered = fresh(l.NeedsYou, l.answeredSet(), l.Report)
	l.Details = fixwork.DetailsOf(l.Details, l.NeedsYou) // a resolved call's parts go with it
	var carried []fixwork.FixCarry
	for _, c := range l.Carried {
		if c.NeedsYou, c.Answered = fresh(c.NeedsYou, c.AnsweredSet(), c.Report); len(c.NeedsYou) > 0 {
			carried = append(carried, c.Kept(c.NeedsYou, c.AnsweredSet()))
		}
	}
	l.Carried = carried
	if resolved > 0 || answered > 0 {
		e.event(ctx, w.TaskID, "fix.calls_settled", registry.PhaseInfo, fmt.Sprintf("%s: magnum's re-review of %s shows %s of the calls "+
			"left to you resolved and %s answered, asking only for the resolution", workKey(w), textx.ShortSHA(head),
			textx.Count(resolved, "thread", "threads"), textx.Count(answered, "thread", "threads")))
	}
	return l
}

// optionalLeft is how many optional items the posted re-review of PR work
// w's loop l left, as magnum's last review (fp.Review, the re-review's: its
// simplifications and the earlier P3s it keeps open) counts them, when the
// PR's watch says autofix = "open" (the engine's optionalLeft): there they
// are work as findings are (rule A1), and the loop goes on with them within
// its cycles, its cap counting them, where an end as done would leave them
// for a new loop. The P3s you hold as optional calls are no fixer's work
// (openOptionalAt). 0 under any other value, whose loops end on them as
// before.
func (e *Engine) optionalLeft(w registry.PRWork, l fixLoop, fp FixPR, read func() ([]github.Thread, error)) int {
	if watch := e.cfg.WatchFor(w.Repo); watch == nil || e.cfg.AutofixFor(watch) != config.AutofixOpen {
		return 0
	}
	sum := fp.Review
	return sum.Simplifications + max(fixwork.OpenP3(sum)-e.openOptionalAt(w, l, fp, read), 0)
}

// openOptionalAt is how many of loop l's optional calls the re-review
// leaves open: those that magnum's unresolved threads, as read shows them
// now (the loop end's one read), show waiting by the look's rule
// (fixwork.OpenOptionalIn), or all of them when the read fails (a call
// counted that is answered already only ends the loop as done).
func (e *Engine) openOptionalAt(w registry.PRWork, l fixLoop, fp FixPR, read func() ([]github.Thread, error)) int {
	if len(l.Optional) == 0 {
		return 0
	}
	threads, err := read()
	if err != nil {
		return len(l.Optional)
	}
	return fixwork.OpenOptionalIn(l.Optional, fixwork.MagnumThreadsOf(threads, e.magnumLogins(w, fp), github.Account(fp.Author, fp.AuthorType)))
}

// capWords is what a loop that reached its cap tells you: its fix cycles
// and, once earlier loops of the PR ran some too, all the PR's fixer turns
// ("5 fix cycles (14 on this PR)"), what the last re-review left, then the
// fixer's last report ("…: <report>"). The split of the findings by where
// they come from (the engine's findingsSplit) needs magnum's findings'
// titles, which this build does not read: no split is better than a
// guessed one.
func (e *Engine) capWords(w registry.PRWork, l fixLoop, left string) string {
	return fmt.Sprintf("%s, %s: %s", fixCycleWords(w, l), left, l.Report)
}

// fixCycleWords is PR work w's loop l's fix cycles as the cap's words say them
// (capWords), and the end of a loop you took out of the factory's fixes
// (offWords): "5 fix cycles (14 on this PR)".
func fixCycleWords(w registry.PRWork, l fixLoop) string {
	cycles := textx.Count(w.Cycle, "fix cycle", "fix cycles")
	if l.Runs > w.Cycle {
		cycles += fmt.Sprintf(" (%d on this PR)", l.Runs)
	}
	return cycles
}

// offWords is the words of the end of PR work w's loop l at its cycle
// boundary because the PR was taken out of the factory's fixes after the
// loop started (fixwork.FixOff.EndsLoop): why, and what the re-review
// left (left) with the fixer's last report, in the cap's form
// (fixwork.OffEnd).
func offWords(w registry.PRWork, l fixLoop, left string) string {
	return fixwork.OffEnd(w.FixOff, fixCycleWords(w, l), "the factory's fixes", left, l.Report)
}

// nextCycle puts PR work w's loop l back in line for its next cycle, at
// head, the re-review's: the calls its last cycle left you carried on to
// the loop's end with their details (fixwork.CarryOn), its cycle counted,
// and its re-review's record gone (the next push asks its own).
func (e *Engine) nextCycle(ctx context.Context, w registry.PRWork, l fixLoop, head string) {
	l.Carried = fixwork.CarryOn(l.Carried, l.Report, l.NeedsYou, l.answeredSet(), l.Details)
	l.NeedsYou, l.Answered, l.Details, l.ReReview = nil, nil, nil, nil
	if err := e.writeLoop(w, l); err != nil {
		e.fixNote(ctx, w, "loop record", "the loop's record cannot be written ("+err.Error()+"): its next cycle waits")
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkReviewing}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", w.Cycle+1)
		u.Set("head", head)
	}); err != nil {
		e.log.Warn("fix lane: queue a loop's next cycle", "work", w.ID, "err", err)
		return
	}
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.queued", registry.PhaseInfo, fmt.Sprintf("%s: the re-review of %s found more: cycle %d of %d is queued",
		workKey(w), textx.ShortSHA(head), w.Cycle+1, w.Cap))
	e.Kick()
}

// reReviewAsked reports whether PR work w's loop l may have its forced
// re-review in magnum's requests table: in reviewing, or still in fixing
// once its settle decided on the re-review of a push (its request written,
// being written, or its id cut by a restart: the answer wait included).
func reReviewAsked(w registry.PRWork, l fixLoop) bool {
	return l.ReReview != nil && (w.Phase == registry.PRWorkReviewing || w.Phase == registry.PRWorkFixing)
}

// abortReReview asks magnum to take back the forced re-review of PR work
// w's loop l (an abort with its FixRef, which stops only a round of that
// fix, or takes back its re-review still in line: the reviewer's P3-3 on
// T4a.2, and the review of T4a.2, its P3-3), when the loop ends while it
// may be in magnum's table (reReviewAsked), for why: you stopped the loop,
// in reviewing or in the wait for magnum's answer, or the re-review did not
// come within magnum_late_after. The round's end that may follow is no end
// of the loop's: the loop ended. An abort of a re-review magnum's table
// never took is refused by magnum, harmlessly; a request that cannot be
// written is logged.
func (e *Engine) abortReReview(ctx context.Context, w registry.PRWork, l fixLoop, why string) {
	if l.ReReview == nil {
		return
	}
	ref := l.ReReview.Ref
	if _, err := e.askMagnum(ctx, engine.ReqAbort, engine.TargetPayload{PRTarget: engine.PRTarget{Repo: w.Repo, Number: w.Number},
		FixRef: &ref}); err != nil {
		e.log.Warn("fix lane: take back the re-review of a loop that ended", "work", w.ID, "err", err)
		return
	}
	e.event(ctx, w.TaskID, "fix.rereview", registry.PhaseInfo, fmt.Sprintf("%s: asked magnum to take back its re-review of %s: %s",
		workKey(w), textx.ShortSHA(ref.Head), why))
}
