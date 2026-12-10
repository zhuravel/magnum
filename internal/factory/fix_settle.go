package factory

// The settle of a fixer's ended turn (DECISIONS "The factory's fix loop
// settles and cycles"; the port of the engine's fix_settle.go and
// fix_confirm.go). The fixer pushes (`magnum push`) and replies (`magnum
// fix-reply`) inside its own turn; once its run ended, the settle reads its
// report and decides the cycle, in phase fixing under the factory's lease,
// so magnum's dispatch holds its rounds on the PR (it waits on the factory
// only in phase fixing) from the push until magnum's requests table holds
// the forced re-review of it (fix_rereview.go): no path writes pushing or
// local_review in between.
//
//   - No report, one of another run or a broken one, and a push the fixer
//     says failed, end the loop as failed.
//   - A push: the checkout's HEAD must be one of the commits the report
//     lists, and GitHub must show it as the PR's head (the confirmation,
//     one read a tick). A head GitHub shows otherwise is looked at again
//     on the next ticks, fixPushLooks times; a read that fails as GitHub or
//     the network failing to answer (fixwork.TransientRead) is tried again
//     each tick for fixConfirmCap from the first failure, the turn's record
//     saying meanwhile which head it confirms (fix.push_confirming, once);
//     any other failed read, or the cap, fails the fix as unconfirmed
//     (fix.failed, the loop held for you with the attention raised), and
//     the record keeps the push for fixPushKeep: a tick that then finds
//     exactly the pushed head as the PR's head settles it late, once
//     (fix.push_confirmed_late), under the lease and a fresh read of the
//     owner row, as a start (lateSettle). A PR that moved on, closed, or
//     that magnum reviewed at the push since, is settled late no more.
//   - The needs-you filters: an entry of "## Optional calls" that the
//     review file beside the report shows to be a P3 whose Fix is the
//     author's call holds nothing (it is recorded as an optional call), any
//     other holds as a Needs you entry; what earlier cycles left and this
//     one asked again or was handed again goes from what the loop carries
//     (fixwork.CarriedLeft).
//   - A confirmed push goes on to the forced re-review of it, with the
//     calls the fixer left you kept for that round's end (fix.needs_you
//     says so at once); no push with calls, its own or carried, ends the
//     loop as needs you; no push and nothing left ends it quietly. A loop
//     with no review of magnum's, in a manual repository, asks no re-review
//     of its push: it ends there, as needs you for its calls, quietly
//     otherwise (unreviewedPushed, fix_manual.go).
//
// The turn's record moves to settled before the side effects (the events,
// the re-review's request, the end), so a restart does none of it twice:
// the effects go on from the loop's record (afterSettle). A turn that
// T4a.1's build left held, waiting for its settle (turn.json in state
// settle_pending), settles so too, from its record, after a restart.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// fixConfirmCap bounds the confirmation of a push GitHub does not
	// answer about, from the first failure: past it, the fix fails as
	// unconfirmed (the engine's fixConfirmCap).
	fixConfirmCap = 30 * time.Minute
	// fixPushKeep is how long a fix that failed for want of its push's
	// confirmation waits for a tick to find the push as the PR's head
	// (the engine's fixPushKeep).
	fixPushKeep = 24 * time.Hour
	// fixPushLooks bounds the ticks that find another head than the push
	// on GitHub before the push is not confirmed: GitHub moves a PR's head
	// a moment after the push to its branch.
	fixPushLooks = 3
)

// The outcomes of a settled turn (fixerTurn.Outcome).
const (
	settledPushed   = "pushed"
	settledNeedsYou = "needs_you"
	settledReplied  = "replied"
	settledFailed   = "failed"
)

// settleTurn settles the fixer's ended turn t on PR work w, in phase fixing
// under the lease (the file's doc): the report, the push's confirmation,
// then the cycle's decision (decideTurn).
func (e *Engine) settleTurn(ctx context.Context, w registry.PRWork, t fixerTurn) {
	// The cycle's fixer turn ended: its scratch folder is tidied (scratch.go).
	defer e.tidyFixer(ctx, w)
	if t.Local.holds() { // its push held: the cycle's local review comes first (fix_local.go)
		e.settleHeld(ctx, w, t)
		return
	}
	rep, err := e.readFixReport(t)
	switch {
	case err != nil:
		e.nameUnmarkedReplies(ctx, w, t, e.threadsOnce(ctx, w)) // fix_looks.go: a run with no report to say may have replied
		e.failTurn(ctx, w, t, "fix run failed: "+err.Error()+e.typedWords(ctx, t))
		return
	case rep.PushFailed && e.carryRejected(ctx, w, t): // fix_carry.go: GitHub rejected the push turn's push for someone else's
		return
	case rep.PushFailed:
		e.nameUnmarkedReplies(ctx, w, t, e.threadsOnce(ctx, w))
		e.failTurn(ctx, w, t, "fix run failed: the fixer's push failed: "+t.Report+e.typedWords(ctx, t))
		return
	}
	pushed := len(rep.Pushed) > 0
	if pushed && t.Confirmed == "" {
		if e.handedPush(ctx, w, &t, rep) { // fix_parent_handed.go: a merge `magnum push` handed over is the daemon's to push
			return
		}
		head, ok := e.confirmTurnPush(ctx, w, &t, rep)
		if !ok {
			return
		}
		t.Confirmed = head
		e.notePush(w, head) // fix_ci_push.go: its CI workflow starts after the grace
	}
	e.decideTurn(ctx, w, t, rep, pushed)
}

// readFixReport reads the report of the fixer's turn t. Its errors name the
// path and what is wrong, never a line of it: the fixer's text may carry
// the PR's.
func (e *Engine) readFixReport(t fixerTurn) (fixwork.FixReport, error) {
	b, err := os.ReadFile(t.Report)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fixwork.FixReport{}, fmt.Errorf("the fixer wrote no report at %s", t.Report)
	case err != nil:
		return fixwork.FixReport{}, err
	}
	rep, err := fixwork.ParseFixReport(string(b), t.Run)
	if err != nil {
		return fixwork.FixReport{}, fixwork.ReportError(t.Report, string(b), err)
	}
	return rep, nil
}

// confirmTurnPush confirms the push of the fixer's turn t (the file's doc):
// the checkout's HEAD, once it is one of the commits rep lists and GitHub
// shows it as the PR's head (ok). Not yet: t is kept as it stands, and the
// next tick reads again; a push that cannot be confirmed fails the fix as
// unconfirmed.
func (e *Engine) confirmTurnPush(ctx context.Context, w registry.PRWork, t *fixerTurn, rep fixwork.FixReport) (string, bool) {
	if e.d.Git == nil {
		e.failTurn(ctx, w, *t, "fix settle failed: no git to read the checkout's HEAD")
		return "", false
	}
	head, err := e.d.Git.RevParse(ctx, t.CheckoutPath, "HEAD")
	if err != nil {
		e.failTurn(ctx, w, *t, "fix settle failed: the checkout's HEAD: "+err.Error())
		return "", false
	}
	carried := t.Local != nil && t.Local.Carried != "" && head == t.Local.Carried // fix_carry.go: the carry's merge, which no report need list
	if !carried && !slices.ContainsFunc(rep.Pushed, func(c fixwork.FixCommit) bool { return strings.HasPrefix(head, c.SHA) }) {
		e.failTurn(ctx, w, *t, fmt.Sprintf("fix settle failed: the checkout's HEAD %s is none of the %s the report lists", textx.ShortSHA(head),
			textx.Count(len(rep.Pushed), "commit", "commits")))
		return "", false
	}
	if e.d.GitHub == nil {
		e.unconfirmed(ctx, w, *t, head, errors.New("no GitHub in this build"))
		return "", false
	}
	v, err := e.confirmRead(ctx, w, t, head) // fix_fault.go: the confirm fault fails it, on a sandbox's PR alone
	now := e.now()
	switch {
	case err == nil && v.HeadSHA == head:
		if t.Confirm != nil {
			e.event(ctx, w.TaskID, "fix.push_confirmed", registry.PhaseInfo, fmt.Sprintf("%s: GitHub shows the push of %s as the PR's head %s "+
				"after the settle began to confirm it: the settle goes on%s", workKey(w), textx.ShortSHA(head),
				textx.DurationWords(now.Sub(t.Confirm.Since).Round(time.Second)), faultSaid(*t)))
		}
		t.Confirm, t.Looks = nil, 0
		return head, true
	case err == nil:
		if t.Looks++; t.Looks >= fixPushLooks {
			e.unconfirmed(ctx, w, *t, head, fmt.Errorf("the PR's head is %s, not the pushed %s", textx.ShortSHA(v.HeadSHA), textx.ShortSHA(head)))
			return "", false
		}
		e.saveTurn(w, *t)
		e.fixNote(ctx, w, "confirm look", fmt.Sprintf("GitHub shows %s as the PR's head, not yet the fixer's push of %s: the next tick looks "+
			"again", textx.ShortSHA(v.HeadSHA), textx.ShortSHA(head)))
		return "", false
	case !fixwork.TransientRead(err):
		e.unconfirmed(ctx, w, *t, head, err)
		return "", false
	}
	if t.Confirm == nil {
		t.Confirm = &fixwork.FixConfirm{Head: head, Since: now.UTC()}
		e.saveTurn(w, *t)
		why := readFailed("", err) // GitHub's status, never its message (D7 of T4d.6's brief check)
		if errors.Is(err, errConfirmFault) {
			why = faultWords
		}
		e.event(ctx, w.TaskID, "fix.push_confirming", registry.PhaseInfo, fmt.Sprintf("%s: GitHub does not answer while the settle confirms "+
			"the push of %s (%s): the next ticks try again, for at most %s in all", workKey(w), textx.ShortSHA(head), why,
			textx.DurationWords(fixConfirmCap)))
	}
	if now.Sub(t.Confirm.Since) >= fixConfirmCap {
		why := fmt.Errorf("GitHub did not answer for %s", textx.DurationWords(fixConfirmCap))
		if t.Fault != "" {
			why = fmt.Errorf("%s: it failed every read of the PR's head for %s", faultWords, textx.DurationWords(fixConfirmCap))
		}
		e.unconfirmed(ctx, w, *t, head, why)
	}
	return "", false
}

// saveTurn writes the turn's record t, logging a write that failed (the
// next tick works from the record as it was).
func (e *Engine) saveTurn(w registry.PRWork, t fixerTurn) {
	if err := e.writeTurn(w, t); err != nil {
		e.log.Warn("fix lane: record a fixer's turn", "work", w.ID, "err", err)
	}
}

// unconfirmed fails the fix of PR work w, whose turn t pushed head that
// GitHub did not confirm (why), as unconfirmed: the turn's record keeps the
// push (Unconfirmed, Failed) for the late settle, and the loop ends as
// failed, held for you with the PR's attention raised.
func (e *Engine) unconfirmed(ctx context.Context, w registry.PRWork, t fixerTurn, head string, why error) {
	t.State, t.Outcome, t.Unconfirmed, t.Failed, t.Settled = turnUnconfirmed, settledFailed, head, e.now().UTC(), e.now().UTC()
	t.Why = "fix settle failed: " + fixwork.PushNotConfirmed{Head: head, Err: why}.Error()
	if err := e.writeTurn(w, t); err != nil {
		e.log.Warn("fix lane: record an unconfirmed push", "work", w.ID, "err", err)
		return // the next tick settles the turn again
	}
	e.unconfirmedEnd(ctx, w, t)
}

// unconfirmedEnd ends PR work w's loop as failed for turn t's push that
// GitHub did not confirm (its record written: turnUnconfirmed), its cycle's
// end recorded first (unconfirmed: the late settle may still find the push,
// and its settle the final end), its words saying that the other
// reviewers' items stay the fixer's.
func (e *Engine) unconfirmedEnd(ctx context.Context, w registry.PRWork, t fixerTurn) {
	why := t.Why + othersStay(e.endFixCycle(w, t, cycleEndUnconfirmed, nil))
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: withCarried(why, e.loopOf(w), e.prURLOf(ctx, w), workKey(w))})
}

// failTurn ends PR work w's loop, whose fixer's turn t failed for why (its
// report, its push, its run, its session), as failed: the turn's record
// settled first, then the end, with the calls the loop carries.
func (e *Engine) failTurn(ctx context.Context, w registry.PRWork, t fixerTurn, why string) {
	t.State, t.Outcome, t.Why, t.Settled = turnSettled, settledFailed, why, e.now().UTC()
	if err := e.writeTurn(w, t); err != nil {
		e.log.Warn("fix lane: record a failed turn", "work", w.ID, "err", err)
		return
	}
	e.afterSettle(ctx, w, t)
}

// withCarried is msg, an end's words, with the calls loop l carries, which
// stay yours at every end ("; 1 finding needs your call (…): <report>").
func withCarried(msg string, l fixLoop, prURL, ref string) string {
	if len(l.Carried) == 0 {
		return msg
	}
	last := l.Carried[len(l.Carried)-1].Report
	return msg + "; " + fixwork.LoopNeedsText(l.Carried, nil, nil, last, prURL, ref, true)
}

// prURLOf is PR work w's page on GitHub: magnum's registry's, else the one
// its repository and number make.
func (e *Engine) prURLOf(ctx context.Context, w registry.PRWork) string {
	if run := e.fixRuns[w.ID]; run != nil && run.pr.URL != "" {
		return run.pr.URL
	}
	if e.d.Fixes != nil {
		if fp, err := e.d.Fixes.FixPR(ctx, PRRef{Repo: w.Repo, Number: w.Number}); err == nil && fp.URL != "" {
			return fp.URL
		}
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", w.Repo, w.Number)
}

// decideTurn decides the cycle of PR work w whose fixer's turn t ended with
// report rep (pushed: its push, t.Confirmed, is confirmed): the needs-you
// filters, the turn settled, its events, then what follows (afterSettle).
// The filters' reads of GitHub share one read of the PR's threads, as its
// poll identity (threadsOnce), which waits while that identity is below
// [github] budget_floor (threadsWait: the turn kept, its push confirmed,
// for the next tick): magnum's threads as they are now ask nothing for a
// thread resolved and only the resolution for one answered as the call
// asks (freshLook), the calls of this cycle and, when the loop ends here
// (no push), the ones it carries.
func (e *Engine) decideTurn(ctx context.Context, w registry.PRWork, t fixerTurn, rep fixwork.FixReport, pushed bool) {
	if e.threadsWait(ctx, w, "its settle") {
		e.saveTurn(w, t) // the push confirmed: the next tick does not confirm it again
		return
	}
	l := e.loopOf(w)
	prURL := e.prURLOf(ctx, w)
	read := e.threadsOnce(ctx, w)
	if mayHaveReplied(rep) {
		e.nameUnmarkedReplies(ctx, w, t, read) // fix_looks.go
	}
	ciFirst, ciClass := l.CIHead != "" && w.Cycle <= 1, "" // fix_ci.go: the CI fix's cycle
	if ciFirst && !pushed {                                // the jobs it could not fix end the loop quietly, with their class
		ciClass, _, rep.NeedsYou = fixwork.CICannotOf(rep.NeedsYou)
	}
	needs, optional := e.settleOptional(ctx, w, t, rep.Optional, slices.Clone(rep.NeedsYou), prURL, read)
	// fix_defaults.go: a default holds nothing, also one on a local review's finding
	needs, defaults := e.settleDefaults(ctx, w, t, rep.Defaults, needs, l, prURL, read)
	needs, built := e.decisionsLeft(ctx, w, t, needs, read) // fix_looks.go: a decision it did not build goes back to you
	if pushed {
		needs = e.dropMergedConflicts(ctx, w, t, needs) // fix_parent.go: a merge the fixer pushed asks nothing
	}
	var answered map[string]bool
	if len(needs) > 0 {
		needs = e.dropFixerAnswered(ctx, w, t, needs, read) // fix_looks.go
		needs, answered = e.freshLook(ctx, w, needs, nil, t.Report, "", read)
	}
	var heldOpen func(fixwork.NeedsYouEntry) bool // the items of other reviewers this cycle's fixer was given open
	x, handed := fixwork.ReadExternalFile(filepath.Dir(t.Report))
	if handed {
		heldOpen = x.HeldOpen
	}
	carried := fixwork.CarriedLeft(l.Carried, needs, fixwork.LaterWork{}, heldOpen, func(report string) func(fixwork.NeedsYouEntry) (bool, bool) {
		return fixwork.ReadThreadOwners(filepath.Dir(report)).Owner
	})
	if len(carried) > 0 && !pushed { // the loop ends here: as magnum's threads show them now
		carried = e.freshCarried(ctx, w, carried, "", read)
	}
	now := e.now().UTC()
	l.Ended, l.Report, l.NeedsYou, l.Answered, l.Carried = "", t.Report, needs, fixwork.AnsweredOf(needs, answered), carried
	l.Details = fixwork.DetailsOf(rep.Details, needs) // the call card's parts of this cycle's calls, carried with them
	l.Optional = mergeOptional(l.Optional, optional)
	if handed { // fix_defaults.go: a default you decided is the fixer's to build now
		l.Defaults = builtDefaults(l.Defaults, x)
	}
	l.Defaults = fixwork.MergeDefaults(l.Defaults, defaults.threads)
	l.LocalDefaults = fixwork.MergeLocalDefaults(l.LocalDefaults, defaults.local)
	if pushed { // retake.go: a screenshot its pushed commits made stale is the factory's to retake, never yours
		l.Shots = e.settleShots(ctx, w, l.Shots, rep.Stale)
	}
	l.Judged = judgedNow(l.Judged, rep.Others, x, handed, now) // fix_summary.go: what the fixer judged of a review body
	l.takeCalls(needs, now)
	t.State, t.Settled = turnSettled, now
	l.Lift = nil
	switch {
	case pushed && l.Mode == FixModeMerge: // fix_parent_request.go: magnum's poll judges the merge, no forced re-review
		t.Outcome = settledPushed
	case pushed && l.NoReview: // fix_manual.go: magnum reviews a manual repository's PRs only when you ask: no re-review
		t.Outcome = settledPushed
	case pushed:
		t.Outcome = settledPushed
		l.ReReview = &fixReReview{Ref: fixwork.FixRef{Work: w.ID, Cycle: w.Cycle, Head: t.Confirmed}, Intent: now,
			Local: t.Local.lastRound()} // fix_local.go: the cycle's last local round, whatever its exit and head (Q1)
		l.Over = nil // magnum's re-review of the push replaces the attention the loop started over
	case len(needs) > 0 || len(carried) > 0:
		t.Outcome = settledNeedsYou
	default:
		t.Outcome = settledReplied
		l.Lift = overLift(l, built, optionalPlaces(rep.Optional, optional), handed) // fix_loop.go: liftOver
	}
	// fix_open_loops.go: the cycle's end, recorded before the loop leaves its busy phases: final, but for the skill's
	// report of a checkout not at the prompt's head, which judged nothing
	t.End = cycleEndFinal
	if notAtHead(rep) {
		t.End = cycleEndHead
	}
	e.endFixCycle(w, t, t.End, rep.Others)
	l.countSettle(t.Run, rep, pushed)
	if err := e.writeLoop(w, l); err != nil {
		e.fixNote(ctx, w, "loop record", "the loop's record cannot be written ("+err.Error()+"): the settle waits")
		return
	}
	if err := e.writeTurn(w, t); err != nil {
		e.fixNote(ctx, w, "turn record", "the turn's record cannot be written ("+err.Error()+"): the settle waits")
		return
	}
	rec, _ := e.cycleParent(w)
	switch { // fix_ci.go: what the CI fix ended with, before the re-review of its push or the loop's end
	case ciFirst && pushed:
		e.noteCIFixOutcome(ctx, w.ID, l.CIHead, fixwork.CIOutcomePushed, "", t.Confirmed)
	case ciFirst && rec.merged(): // with the class of a ci entry: the merge's head is no new chance for the same cause
		e.noteCIFixOutcome(ctx, w.ID, l.CIHead, fixwork.CIOutcomeMerged, ciClass, rec.Merge)
	case ciFirst:
		e.noteCIFixOutcome(ctx, w.ID, l.CIHead, fixwork.CIOutcomeCannot, cmp.Or(ciClass, "unfixed"), "")
	}
	e.settleEvents(ctx, w, t, rep, needs, answered, optional, prURL)
	e.defaultsSaid(ctx, w, defaults)
	e.afterSettle(ctx, w, t)
}

// countSettle counts in the loop's record (Counts) what the settle of run
// read in its report rep: its push, which GitHub confirmed (pushed), with
// the commits it lists, and the review threads it replied in; once per run,
// so a settle run again after a restart counts nothing twice.
func (l *fixLoop) countSettle(run string, rep fixwork.FixReport, pushed bool) {
	if run == "" || l.Counts.Settled == run {
		return
	}
	l.Counts.Settled = run
	if pushed {
		l.Counts.Pushes++
		l.Counts.Commits += max(len(rep.Pushed), 1)
	}
	if n, ok := fixThreads(rep.Replied); ok {
		l.Counts.Threads += n
	}
}

// freshLook is entries, a "## Needs you" of the report at report, as
// magnum's own threads on PR work w show them now (fixwork.FreshNow: the
// threads file of dir when a re-review wrote it after the report, else
// read, GitHub's): an entry whose thread is resolved asks nothing and
// goes, one whose thread is open with the answer its call asks for asks
// only to resolve it (answered, by its comment id); known, the threads
// found answered before, stays what is known when nothing was read. A
// fix.calls_settled event counts what changed, in the engine's words
// (freshNeedsYou).
func (e *Engine) freshLook(ctx context.Context, w registry.PRWork, entries []string, known map[string]bool, report, dir string,
	read func() ([]github.Thread, error)) ([]string, map[string]bool) {
	var pr FixPR
	if run, _ := e.fixRunOf(ctx, w); run != nil {
		pr = run.pr
	}
	kept, answered, resolved, from := fixwork.FreshNow(entries, known, report, dir, e.magnumThreadsNow(w, pr, read))
	if resolved == 0 && len(answered) == 0 {
		return kept, answered
	}
	var said []string
	if resolved > 0 {
		said = append(said, fmt.Sprintf("%s left to you %s resolved in magnum's %s and %s nothing", textx.Count(resolved, "finding", "findings"),
			textx.Plural(resolved, "is", "are"), textx.Plural(resolved, "thread", "threads"), textx.Plural(resolved, "asks", "ask")))
	}
	if n := len(answered); n > 0 {
		said = append(said, fmt.Sprintf("%s left to you %s answered in magnum's %s and %s only for the resolution", textx.Count(n, "finding", "findings"),
			textx.Plural(n, "is", "are"), textx.Plural(n, "thread", "threads"), textx.Plural(n, "asks", "ask")))
	}
	e.event(ctx, w.TaskID, "fix.calls_settled", registry.PhaseInfo, fmt.Sprintf("%s: %s (read from the %s)", workKey(w), strings.Join(said, "; "),
		from))
	return kept, answered
}

// freshCarried is carried as magnum's own threads show it now, each group
// by its own report's files (freshLook; dir and read are its); a group left
// with no entry goes (the engine's freshCarried).
func (e *Engine) freshCarried(ctx context.Context, w registry.PRWork, carried []fixwork.FixCarry, dir string,
	read func() ([]github.Thread, error)) []fixwork.FixCarry {
	var out []fixwork.FixCarry
	for _, c := range carried {
		needs, answered := e.freshLook(ctx, w, c.NeedsYou, c.AnsweredSet(), c.Report, dir, read)
		if len(needs) == 0 {
			continue
		}
		out = append(out, c.Kept(needs, answered))
	}
	return out
}

// settleEvents says what the fixer's turn t did: its description changes
// (fix.description), its push (fix.pushed), its replies (fix.replied), the
// optional calls it left (fix.optional) and, after a push, the calls it
// left you, which the re-review runs before (fix.needs_you). Counts, SHAs
// and links only, never the fixer's words.
func (e *Engine) settleEvents(ctx context.Context, w registry.PRWork, t fixerTurn, rep fixwork.FixReport, needs []string,
	answered map[string]bool, optional []fixwork.OptionalCall, prURL string) {
	key := workKey(w)
	if n := len(rep.Description); n > 0 {
		e.event(ctx, w.TaskID, "fix.description", registry.PhaseInfo, fmt.Sprintf("%s: the fixer updated the PR description (%s)", key,
			textx.Count(n, "change", "changes")))
	}
	if t.Outcome == settledPushed {
		e.event(ctx, w.TaskID, "fix.pushed", registry.PhaseInfo, fmt.Sprintf("%s: the fixer pushed %s: the head is %s (cycle %d of %d)", key,
			textx.Count(len(rep.Pushed), "commit", "commits"), textx.ShortSHA(t.Confirmed), w.Cycle, w.Cap))
	}
	replied := "the fixer replied"
	if n, ok := fixThreads(rep.Replied); ok {
		replied = "the fixer replied in " + textx.Count(n, "thread", "threads")
	}
	if unread := e.loopOf(w).OthersUnread; unread != "" { // fix_external.go: what the fixer did not get of the other reviewers
		replied += unreadWords(unread, key)
	}
	replied += e.typedWords(ctx, t)
	e.event(ctx, w.TaskID, "fix.replied", registry.PhaseInfo, key+": "+replied)
	if len(optional) > 0 {
		e.event(ctx, w.TaskID, "fix.optional", registry.PhaseInfo, fmt.Sprintf("%s: the fixer left you %s, which %s nothing before the merge: %s",
			key, textx.Count(len(optional), "optional call", "optional calls"), textx.Plural(len(optional), "holds", "hold"),
			strings.Join(fixwork.OptionalLinks(optional), ", ")))
	}
	if t.Outcome == settledPushed && len(needs) > 0 && !e.loopOf(w).NoReview { // fix_manual.go: no re-review: the loop's end says them
		e.event(ctx, w.TaskID, "fix.needs_you", registry.PhaseInfo, fmt.Sprintf("%s: fix: %s; the re-review of %s runs first", key,
			fixwork.NeedsYouText(needs, answered, t.Report, prURL, key, false), textx.ShortSHA(t.Confirmed)))
	}
}

// typedWords says, for the settle's words of the fixer's turn t, that
// someone typed into the fixer's pane while its run was in flight
// (Runtime.FixerTyped, a claude fixer's transcript; the port of the
// engine's operatorTyped): "" when nobody did, or it cannot be told. The
// engine's event data's operator_typed has no factory counterpart: the
// factory's events carry words alone.
func (e *Engine) typedWords(ctx context.Context, t fixerTurn) string {
	if t.Run == "" || !e.d.Runtime.FixerTyped(ctx, t.Run) {
		return ""
	}
	return "; the operator typed into the fixer's pane during the run"
}

// PushedNothingEnd is how the fix.ended of a loop whose fixer pushed
// nothing and left you nothing starts (the words after the work's key; what
// the fixer did not get of the other reviewers' items may follow): the end
// magnum's loop gives with fix.replied and the run's outcome "replied",
// which `magnum fix --wait` tells by these words alone and says as
// magnum's, "pushed nothing: " and the cycle's replies.
const PushedNothingEnd = "the fixer pushed nothing and left you nothing: the fix loop ends"

// afterSettle does what the settled turn t of PR work w decided, from the
// loop's record, so a restart in the middle goes on where it stopped: the
// re-review of a confirmed push (reReview), or the loop's end: as needs
// you for the calls left, quietly when nothing is, as failed for why. A
// turn that ended its cycle for a cause records it first (endFixCycle: the
// local review's stop, a failure, a handed merge the daemon did not push),
// and its words say the other reviewers' items stay the fixer's and name
// the fixer's held HEAD (causeWords).
func (e *Engine) afterSettle(ctx context.Context, w registry.PRWork, t fixerTurn) {
	l := e.loopOf(w)
	prURL, key := e.prURLOf(ctx, w), workKey(w)
	switch t.Outcome {
	case settledHandRefused, settledMergeHeld: // the fixer judged nothing: its merge was all it pushed
		e.endFixCycle(w, t, cycleEndMerge, nil)
	case settledLocalStop:
		t.Why += causeWords(t, e.endFixCycle(w, t, cycleEndLocal, nil))
	case settledFailed:
		t.Why += causeWords(t, e.endFixCycle(w, t, cycleEndFailed, nil))
	}
	switch t.Outcome {
	case settledPushed:
		if l.Mode == FixModeMerge { // fix_parent_request.go: the merge's push ends its loop, with no re-review
			e.parentPushed(ctx, w, l, t)
			return
		}
		if l.NoReview { // fix_manual.go: the push of a loop with no review of magnum's ends it, with no re-review
			e.unreviewedPushed(ctx, w, l, t)
			return
		}
		e.reReview(ctx, w, l)
	case settledHandRefused: // fix_parent_handed.go: the merge by hand, and the calls the loop carries
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCarried(t.Why, l, prURL, key)})
	case settledMergeHeld: // fix_held_merge.go: merge ready, and the calls the loop carries
		e.heldEnd(ctx, w, l, t)
	case settledNeedsYou:
		calls := "fix: " + fixwork.LoopNeedsText(l.Carried, l.NeedsYou, l.answeredSet(), l.Report, prURL, key, len(l.Carried) > 0)
		msg := calls
		if t.End == cycleEndHead { // fix_open_loops.go: the skill's report of a checkout not at the prompt's head hands nothing
			msg += othersStay(openOthersOf(t.Report))
		}
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: msg, calls: msg == calls})
	case settledReplied:
		if l.CIHead != "" && w.Cycle <= 1 { // fix_ci.go: the CI fix found what it could not fix
			e.endCIFix(ctx, w, l)
			return
		}
		role := "the fixer"
		if run, _ := e.fixRunOf(ctx, w); run != nil {
			role = run.role.Name
		}
		e.liftOver(ctx, w, l, role) // fix_loop.go: it built every call of the attention it started over
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: PushedNothingEnd})
	case settledLocalStop: // the cycle's local review stopped it for you (fix_local.go)
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCarried(t.Why, l, prURL, key)})
	default:
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: withCarried(t.Why, l, prURL, key)})
	}
}

// answeredSet is l.Answered as a set (nil for none).
func (l fixLoop) answeredSet() map[string]bool { return l.state().AnsweredSet() }

// mayHaveReplied reports whether the run of rep may have replied, so the
// settle names your replies without the fix marker (nameUnmarkedReplies):
// its report counts replies or leaves calls (the engine's).
func mayHaveReplied(rep fixwork.FixReport) bool {
	threads, counted := fixThreads(rep.Replied)
	return !counted || threads > 0 || len(rep.NeedsYou) > 0
}

// fixThreads reads the thread count off a report's "## Replied" line ("3
// threads (2 fixed, …)"; ok false when it does not start with one).
func fixThreads(line string) (int, bool) {
	var n int
	var word string
	if _, err := fmt.Sscanf(strings.TrimSpace(line), "%d %s", &n, &word); err != nil || !strings.HasPrefix(word, "thread") {
		return 0, false
	}
	return n, true
}

// settleOptional is needs, the fixer's "## Needs you", with the entries of
// its "## Optional calls" (entries) that are no optional call (the port of
// the engine's settleOptional): an entry that is not a P3 of a thread, or
// that magnum's own comment in the review file beside the turn's report
// does not show to be a P3 whose Fix is the author's call, holds as a Needs
// you entry does. The others hold nothing, and come back as the optional
// calls they are (their thread's link). A P3 the review file does not hold
// (an earlier review's, kept open) is read on GitHub, on the settle's one
// read of the threads (read; the engine's optionalFinding): the first
// comment of that thread, started by one of magnum's logins, decides; a
// read that fails, or a thread it does not list, shows nothing, and the
// entry holds.
func (e *Engine) settleOptional(ctx context.Context, w registry.PRWork, t fixerTurn, entries, needs []string, prURL string,
	read func() ([]github.Thread, error)) ([]string, []fixwork.OptionalCall) {
	if len(entries) == 0 {
		return needs, nil
	}
	owners := fixwork.ReadThreadOwners(filepath.Dir(t.Report))
	var found []fixwork.OptionalCall
	for _, entry := range entries {
		n, id, ok := fixwork.OptionalEntry(entry)
		if !ok || prURL == "" || !optionalInReview(owners, n, id) && !e.optionalOnGitHub(ctx, w, id, read) {
			needs = append(needs, entry)
			continue
		}
		found = append(found, fixwork.OptionalCall{Thread: id, URL: prURL + "#discussion_r" + n.ID, At: e.now().UTC()})
	}
	return needs, found
}

// optionalInReview reports whether the review file (owners.Comments) shows
// n, an optional call the fixer listed in thread id, to be a P3 whose Fix
// ends with the author's call, at its place, in a thread no other reviewer
// started and the threads file does not place elsewhere.
func optionalInReview(owners fixwork.ThreadOwners, n fixwork.NeedsYouEntry, id int64) bool {
	at, listed := owners.Place(id)
	i := strings.LastIndexByte(n.Place, ':')
	if i <= 0 || owners.Theirs(id) || (listed && at != n.Place) {
		return false
	}
	path, line := n.Place[:i], n.Place[i+1:]
	return slices.ContainsFunc(owners.Comments, func(c fixwork.OwnComment) bool {
		return c.Path == path && fmt.Sprint(c.Line) == line && fixwork.OptionalBody(c.Body)
	})
}

// optionalOnGitHub reports whether GitHub's first comment of thread id, as
// read shows it, is magnum's (one of its logins started it) and a P3 whose
// Fix ends with the author's call (the GitHub half of the engine's
// optionalFinding); false when the read fails or lists no such thread.
func (e *Engine) optionalOnGitHub(ctx context.Context, w registry.PRWork, id int64, read func() ([]github.Thread, error)) bool {
	threads, err := read()
	if err != nil {
		return false
	}
	own := e.magnumLogins(w, e.turnPR(ctx, w))
	return slices.ContainsFunc(threads, func(t github.Thread) bool {
		all := t.AllComments()
		if len(all) == 0 || all[0].ID != id {
			return false
		}
		root := github.Account(all[0].AuthorLogin, all[0].AuthorType)
		return slices.ContainsFunc(own, func(o string) bool { return github.SameAccount(o, root) }) && fixwork.OptionalBody(all[0].Body)
	})
}

// optionalPlaces are the places of found, the optional calls a settle took
// of entries (its report's "## Optional calls"), by thread, as the
// entries name them: an optional call covers only the call to decide
// magnum's P3 at that place (overLift).
func optionalPlaces(entries []string, found []fixwork.OptionalCall) map[int64]string {
	if len(found) == 0 {
		return nil
	}
	out := map[int64]string{}
	for _, entry := range entries {
		n, id, ok := fixwork.OptionalEntry(entry)
		if ok && slices.ContainsFunc(found, func(c fixwork.OptionalCall) bool { return c.Thread == id }) {
			out[id] = n.Place
		}
	}
	return out
}

// mergeOptional is calls with found added, by thread.
func mergeOptional(calls, found []fixwork.OptionalCall) []fixwork.OptionalCall {
	for _, c := range found {
		if !slices.ContainsFunc(calls, func(o fixwork.OptionalCall) bool { return o.Thread == c.Thread }) {
			calls = append(calls, c)
		}
	}
	return calls
}

// lateSettle looks at the held loop of PR work w whose fixer's push t could
// not be confirmed (turnUnconfirmed): within fixPushKeep of the failure, a
// tick that finds exactly the pushed head as the PR's head on GitHub
// settles it as pushed, once (the file's doc): the lease first, then
// magnum's owner row read afresh (the fixer side fails closed), the
// attention the failure raised lifted by request, fix.push_confirmed_late,
// and the settle of the push. GitHub showing the head the turn began at or
// an earlier push of the fixer's waits; any other head, a PR magnum has
// closed, or a review of magnum's at the push since the failure, ends the
// watch (the turn's record says so).
func (e *Engine) lateSettle(ctx context.Context, w registry.PRWork, t fixerTurn) {
	now := e.now()
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	gone := func(why string) {
		t.State, t.Why = turnSettled, t.Why+"; settled late no more: "+why
		e.saveTurn(w, t)
		e.event(ctx, w.TaskID, "fix.late_dropped", registry.PhaseInfo, fmt.Sprintf("%s: the unconfirmed push of %s is settled late no more: %s%s",
			workKey(w), textx.ShortSHA(t.Unconfirmed), why, faultSaid(t)))
		if t.Fault != "" { // fix_fault.go: the push it faked is past its late settle
			e.disarmFault(ctx, w, "the late settle of the push it kept unconfirmed is dropped")
		}
	}
	if now.Sub(t.Failed) >= fixPushKeep {
		gone("GitHub did not show it as the PR's head within " + textx.DurationWords(fixPushKeep))
		return
	}
	if e.d.GitHub == nil {
		return
	}
	v, err := e.d.GitHub.ViewPR(ctx, w.Repo, w.Number)
	switch {
	case err != nil, v.HeadSHA == t.HeadBefore:
		return // the next tick reads again
	case v.HeadSHA != t.Unconfirmed:
		gone("the PR's head moved on to " + textx.ShortSHA(v.HeadSHA))
		return
	}
	fp, err := e.d.Fixes.FixPR(ctx, ref)
	switch {
	case err != nil:
		return
	case !fp.Found || !fp.Open:
		gone("magnum's registry has the PR closed or has no row of it")
		return
	case fp.HasReview && fp.Review.SHA == t.Unconfirmed && !fp.Review.At.Before(t.Failed):
		gone("magnum posted a review of " + textx.ShortSHA(t.Unconfirmed) + " since")
		return
	}
	if err := e.reg.TakePRWorkLease(ctx, w.ID, e.fixHolder, now.Add(e.fixLeaseFor())); err != nil {
		e.log.Warn("fix lane: take the lease of a late settle", "work", w.ID, "err", err)
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkHeld}, registry.PRWorkFixing, nil); err != nil {
		e.releaseLease(ctx, w)
		return
	}
	if w, err = e.reg.PRWorkByID(ctx, w.ID); err != nil {
		return
	}
	if why, _ := e.ownerRefusal(ctx, w, ref); why != "" {
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, registry.PRWorkHeld, nil); err != nil {
			e.log.Warn("fix lane: put back a refused late settle", "work", w.ID, "err", err)
		}
		e.releaseLease(ctx, w)
		e.fixRefused(ctx, w, "the late settle of the push of "+textx.ShortSHA(t.Unconfirmed)+": "+why)
		return
	}
	l := e.loopOf(w)
	if a := l.Attention; a != nil && a.Lifted.IsZero() {
		if _, err := e.askMagnum(ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: w.Repo, Number: w.Number, Cause: a.Cause,
			Why: a.Why, At: now.UTC()}); err != nil {
			e.log.Warn("fix lane: lift the attention of a fix settled late", "work", w.ID, "err", err)
		}
		a.Lifted = now.UTC()
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record a lifted attention", "work", w.ID, "err", err)
		}
	}
	e.event(ctx, w.TaskID, "fix.push_confirmed_late", registry.PhaseInfo, fmt.Sprintf("%s: GitHub shows the push of %s as the PR's head %s "+
		"after the fix failed for want of it: the factory settles the fix as pushed%s", workKey(w), textx.ShortSHA(t.Unconfirmed),
		textx.DurationWords(now.Sub(t.Failed).Round(time.Second)), faultSaid(t)))
	if t.Fault != "" { // fix_fault.go: the late settle confirmed the push the fault kept unconfirmed
		e.disarmFault(ctx, w, "the late settle confirmed the push it kept unconfirmed")
	}
	t.State, t.Confirmed, t.Late, t.Why, t.Outcome = turnSettlePending, t.Unconfirmed, true, "", ""
	e.notePush(w, t.Confirmed) // fix_ci_push.go: its CI workflow starts after the grace
	e.saveTurn(w, t)
	e.settleTurn(ctx, w, t)
}
