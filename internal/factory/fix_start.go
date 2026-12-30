package factory

// The start of a fix loop (DECISIONS "The factory's fix lane up to the
// fixer's turn"): a queued fix starts while fewer than [factory]
// fix_max_active loops are at work, oldest first. The fixer side fails
// closed, in this order (P1 of the reviewer's brief): the start first takes
// the factory's lease on the PR's work (phase fixing, this daemon its
// holder, until a lease span past now, which covers the claim's fetch), and
// only then reads magnum's owner row, afresh: a read that fails, no row,
// a row that names returning or one this build cannot parse refuses the
// start, releases the lease and leaves worked_at unset. magnum gives a PR
// back in two steps, returning, then a later tick that takes the row away
// only while the factory's lease shows no work, so a start that read the
// factory under its lease is seen by that tick, and one that read returning
// starts nothing. After a read that names the factory, for the flip the
// PR's records were imported with, the start reads the PR in magnum's
// registry, still under its lease and before worked_at, as a fix is asked
// (fixStartable, the reviewer's P2-1 on T4a.1): a queued fix may wait long
// for a free loop, so a PR closed, no review of magnum's, or a last review
// that found nothing to fix refuses the start as an owner row does, and
// the held fix magnum left at the switch keeps magnum's own rule of its
// start (startHeldFix: the PR moved off the head it was held at drops it),
// and so does every queued fix of a loop's first cycle: it starts only at
// the head it was asked at (a new ask or a decide moves it there), else it
// is dropped (fix.dropped, with an alert), whatever it waited for in line
// (a drain, its fixer's pause, the GitHub budget, fix_max_active): the
// engine's held fix, which the factory's queue is. A loop's next cycle in
// line ends its loop when the PR moved off the head the re-review queued
// it at, or closed, as the engine's loopMovedOn ends it: it never fixes a
// review of another head (F2 of T4b's review).
// Only a start that passed both sets worked_at (a PR the factory worked
// stays the factory's) and goes on to the claim; the row is read once more
// right before the fixer's pane starts (startTurn). The fixer acts as its
// watch's fix identity, else as its poll identity (magnum's fallback), and a
// start whose identity is a review App is refused with why (fixerRoleOf).

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// startFixes starts the queued fixes it may, oldest first: while fewer
// than fix_max_active loops are at work (fixActive), each queued fix that
// waits for nothing else starts (startFix); the others wait, said once
// (fix.waits).
func (e *Engine) startFixes(ctx context.Context) {
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview, registry.PRWorkPushing,
		registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("fix lane: read the queue", "err", err)
		return
	}
	reserved := e.fixReserved(ctx)
	if reserved == nil {
		return // the loops at work cannot be counted: none starts
	}
	active, limit := fixActive(rows, reserved), max(e.cfg.Factory.FixMaxActive, 1)
	for _, w := range rows {
		if w.Phase != registry.PRWorkQueued {
			continue
		}
		if active >= limit {
			e.fixNote(ctx, w, "fix_max_active", fmt.Sprintf("the fix waits for a free loop: %d of [factory] fix_max_active = %d are at work",
				active, limit))
			continue
		}
		if e.startFix(ctx, w) {
			active++
		}
	}
}

// startFix starts the queued fix of PR work w, under the order the file's
// doc names; true once its loop is at work (the lease taken, the owner row
// read naming the factory, the PR read with something to fix, worked_at
// set).
func (e *Engine) startFix(ctx context.Context, w registry.PRWork) bool {
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	w.FixOff = e.offNow(ctx, w)
	if w.FixOff != nil && (w.Cycle <= 1 || w.FixOff.EndsLoop(e.loopOf(w).StartedAt)) { // a loop's next cycle: the loop's rule (fix_rereview.go)
		e.dropQueued(ctx, w, offWhy(w.FixOff))
		return false
	}
	if who, what, ok := e.launchHold(ctx, w); !ok { // fix_open_start.go: the pause holds no fix you asked
		e.fixNote(ctx, w, "launch: "+who, "the fix waits: "+who+": "+what)
		return false
	}
	if e.retakeAtWork(w) { // retake.go: the screenshots its last loop made stale go first
		e.fixNote(ctx, w, "retake", "the fix waits for the retake of the screenshots its last loop made stale")
		return false
	}
	watch := e.cfg.WatchFor(w.Repo)
	if watch == nil {
		e.dropQueued(ctx, w, "no [[watch]] covers "+w.Repo)
		return false
	}
	run := &fixRun{}
	var why string
	if run.role, why = e.fixerRoleOf(watch, w.Repo); why != "" {
		e.dropQueued(ctx, w, why)
		e.alert(ctx, w.TaskID, workKey(w)+": no fixer starts: "+why)
		return false
	}
	// codex_off.go: a fixer of a kind off the PR's work (its Codex flag, the
	// factory's mark, a marked task's) never starts on it, and no fixer of
	// another kind can take its work: the fix is dropped, naming the flag,
	// and you are told; while the flag cannot be read, the fix waits in line.
	switch why, hold := e.fixerOff(ctx, ref, run.role); {
	case why != "":
		e.dropQueued(ctx, w, why)
		e.alert(ctx, w.TaskID, workKey(w)+": no fixer starts: "+why)
		return false
	case hold != "":
		e.fixNote(ctx, w, "codex flag unread", "the fix waits: "+hold)
		return false
	}
	// The fixer's kind paused (a usage limit, a logout, an overload): the
	// start waits it out in line, taking no lease, which would hold
	// magnum's rounds for the pause's hours (the engine's held paused fix,
	// heldPause; the reviewer's P2-3 on T4a.2).
	if p := e.d.Runtime.Paused(run.role.AgentKind()); p != nil {
		e.fixNote(ctx, w, "kind paused", "the fix waits out its fixer's pause: "+p.Error())
		return false
	}
	// The poll identity below the floor: the start, which reads the other
	// reviewers' items as it, waits in line with no lease, as magnum holds
	// a fix job (fix_threads.go).
	if e.threadsWait(ctx, w, "its start") {
		return false
	}
	now := e.now()
	if err := e.reg.TakePRWorkLease(ctx, w.ID, e.fixHolder, now.Add(e.fixLeaseFor())); err != nil {
		e.log.Warn("fix lane: take a queued fix's lease", "work", w.ID, "err", err)
		return false
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkFixing, nil); err != nil {
		e.releaseLease(ctx, w)
		e.log.Warn("fix lane: start a queued fix", "work", w.ID, "err", err)
		return false
	}
	if why, retry := e.ownerRefusal(ctx, w, ref); why != "" {
		e.refuseStart(ctx, w, why, retry)
		return false
	}
	fp, by, no := e.fixStartable(ctx, w, ref)
	switch {
	case no.dropped:
		e.dropStart(ctx, w, no.why)
		return false
	case no.why != "":
		e.refuseStart(ctx, w, no.why, no.retry)
		return false
	}
	run.pr = fp
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, "", func(u *registry.PRWorkUpdate) {
		u.Worked()
		u.Set("head", fp.Head)
	}); err != nil {
		e.log.Warn("fix lane: note the start of a fix", "work", w.ID, "err", err)
		e.refuseStart(ctx, w, "its start could not be recorded ("+err.Error()+")", true)
		return false
	}
	begin := e.cycleSpan // a next cycle keeps the loop's record (fix_rereview.go), its span opened
	if w.Cycle <= 1 {    // a loop's first cycle, counted by who asked it; a CI fix's fixes the failed CI (fix_ci.go)
		var ci *fixwork.CIFixStart
		if s, ok := e.queuedCIFix(w); ok {
			ci = &s
		}
		begin = func(w registry.PRWork) error { return e.beginLoop(w, by, ci) }
	}
	if err := begin(w); err != nil {
		e.log.Warn("fix lane: record a cycle's start", "work", w.ID, "err", err)
		e.refuseStart(ctx, w, "its start could not be recorded: "+err.Error(), true)
		return false
	}
	what := "fixes magnum's review"
	if e.loopOf(w).NoReview { // fix_manual.go: no review of magnum's stands at the head, so the run's PR carries none
		run.pr, what = withoutReview(run.pr), "answers the other reviewers"
	}
	e.fixRuns[w.ID] = run
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.claim", registry.PhaseInfo, fmt.Sprintf("%s: the factory %s at %s (cycle %d of %d), as %s: "+
		"it claims a checkout", workKey(w), what, textx.ShortSHA(fp.Head), w.Cycle, w.Cap, run.role.Identity))
	w, err := e.reg.PRWorkByID(ctx, w.ID)
	if err != nil {
		return true
	}
	e.startTurn(ctx, w)
	return true
}

// ownerRefusal reads PR work w's owner row in magnum's registry now, under
// the factory's lease, and says why no fixer starts on it ("" when the
// row names the factory for the flip w's records were imported with);
// retry says the start is tried again (a read that failed, an import not
// done yet) rather than dropped (the PR is magnum's, or returning).
func (e *Engine) ownerRefusal(ctx context.Context, w registry.PRWork, ref PRRef) (why string, retry bool) {
	o, ok, err := e.d.Fixes.FixOwner(ctx, ref)
	switch {
	case err != nil:
		return "magnum's owner row of the PR cannot be read (" + err.Error() + "): no fixer starts on a PR whose owner is not known", true
	case !ok:
		return "magnum fixes the PR: its registry has no owner row that names the factory", false
	case !o.Factory():
		return "magnum's owner row of the PR names " + o.Owner + ": the PR goes back to magnum", false
	case !o.At.Equal(w.FlippedAt) || w.ImportedAt.IsZero():
		return "its records from magnum's handover at " + o.At.Local().Format("Jan 2 15:04") + " are not imported yet", true
	}
	return "", false
}

// startRefusal is why a queued fix does not start (fixStartable): its
// words, whether the start is tried again at a later tick (retry, as
// ownerRefusal's), and whether the fix is dropped because the PR moved off
// the head it was asked at (dropped: dropStart).
type startRefusal struct {
	why            string
	retry, dropped bool
}

// fixStartable is PR ref as magnum's registry has it at the start of PR
// work w's queued fix, read under the factory's lease and before worked_at
// is set, or why no fixer starts on it: a read that failed is tried again;
// a PR closed or gone, no review of magnum's and a last review that found
// nothing to fix refuse it, as fixAskable refuses the ask (the review a fix
// was asked on may no longer be magnum's last when a free loop starts it);
// the held fix magnum left at the switch (queuedHeld) is dropped once the
// PR moved off the head it was held at, as magnum's startHeldFix drops it;
// and so is a loop's first cycle queued at a head the PR moved off (J1 of
// the brief check of T4a.3b: its start took the PR's new head and fixed it
// against magnum's review of the old one), naming both heads. A loop's next
// cycle whose PR closed, or moved off the head its re-review queued it at
// (w.Head) whatever magnum's last review is of, is refused for good, which
// ends the loop (refuseStart, cycleNotStarted) in the engine's loopMovedOn
// words (F2 of T4b's review, M2 of its fix round's brief check): your push
// gets magnum's own review, and `magnum fix` asks a new loop on it. by is who
// asked the fix: the held fix's asker for the one magnum left (autofix
// counts as autofix's, P3-4 of T4a.3b's review), the CI fix's for a CI fix,
// else `magnum fix`. A CI fix (queuedCIFix, fix_ci.go) is no fix of
// magnum's findings, whose review it starts on is clean: it starts only
// while rule 11 still gives it, as its ask decided, from magnum's registry
// alone (ciStartRefusal: its check may have passed while it waited in line,
// F1 of T4b's review), else it is dropped with rule 11's words. A QA-only
// fix (queuedQAFix, fix_qa.go) needs no finding of magnum's either: it
// starts at the head staging QA walked, and is dropped once the PR moved
// off it, as any first cycle; by is staging QA. A fix on a
// head no review of magnum's stood at in a manual repository (the ask's
// NoReview) starts only while none does and the factory covers the PR there
// (unreviewedStands, fix_manual.go), with no review of magnum's at all.
func (e *Engine) fixStartable(ctx context.Context, w registry.PRWork, ref PRRef) (fp FixPR, by string, no startRefusal) {
	fp, err := e.d.Fixes.FixPR(ctx, ref)
	switch {
	case err != nil:
		return FixPR{}, "", startRefusal{why: "magnum's registry cannot read the PR (" + err.Error() + ")", retry: true}
	case w.Cycle > 1 && fp.Found && !fp.Open: // the engine's loopMovedOn, its first case
		return FixPR{}, "", startRefusal{why: fmt.Sprintf("the PR is %s on GitHub", strings.ToLower(cmp.Or(fp.State, store.GHClosed)))}
	case !fp.Found || !fp.Open:
		return FixPR{}, "", startRefusal{why: "magnum's registry has the PR closed or has no row of it"}
	case w.Cycle > 1 && w.Head != "" && fp.Head != w.Head: // loopMovedOn's second case: your push gets magnum's own review (F2 of T4b's review)
		return FixPR{}, "", startRefusal{why: headMovedWords(fp.Head, w.Head)} // fix_lane.go
	}
	if _, err := e.heldBlocksFix(ctx, w, ref); err != nil { // fix_held_merge.go: a merge held for your y is pushed first (J3)
		return FixPR{}, "", startRefusal{why: err.Error()}
	}
	if a, ok := e.queuedMerge(w); ok { // fix_parent_request.go: a merge of the parent needs no review of magnum's
		if no := e.mergeStartable(w, fp, a); no.why != "" {
			return FixPR{}, "", no
		}
		return fp, cmp.Or(a.By, fixMergeBy), startRefusal{}
	}
	held, err := e.queuedHeld(w)
	ci, isCI := e.queuedCIFix(w)
	_, isQA := e.queuedQAFix(w)  // fix_qa.go
	ask, asked := e.queuedAsk(w) // fix_open_start.go
	switch {
	case err != nil:
		return FixPR{}, "", startRefusal{why: "the held fix imported from magnum cannot be read (" + err.Error() + ")", retry: true}
	case held != nil && !e.sameHead(w, fp.Head, held.Head):
		return FixPR{}, "", startRefusal{why: fmt.Sprintf("the PR's head moved to %s since the fix magnum held was asked on %s (%s at %s): the "+
			"held fix is dropped, as magnum drops it", textx.ShortSHA(fp.Head), textx.ShortSHA(held.Head), cmp.Or(held.By, "magnum fix"),
			held.At.Local().Format("Jan 2 15:04"))}
	case w.Cycle <= 1 && w.Head != "" && !e.sameHead(w, fp.Head, w.Head): // fix_parent.go: the daemon's merge is the loop's head too
		where := "magnum's review was"
		if asked && ask.NoReview { // fix_manual.go: a head no review of magnum's stood at names none
			where = "no review of magnum's stood"
		}
		return FixPR{}, "", startRefusal{why: fmt.Sprintf("the queued fix is dropped: the head moved to %s since it was asked on %s, where "+
			"%s; `magnum fix %s` asks one at the new head", textx.ShortSHA(fp.Head), textx.ShortSHA(w.Head), where, workKey(w)), dropped: true}
	case asked && ask.NoReview: // fix_manual.go: a fix on a head magnum has not reviewed starts only while it has not
		if no := e.unreviewedStands(ctx, w, ref, !ask.Look); no.why != "" { // by hand unless the look's: a draft of yours too
			return FixPR{}, "", no
		}
		if !ask.Look {
			break
		}
		if no := e.lookStands(ctx, w); no.why != "" { // fix_open_start.go: the look's starts only while its work stands
			return FixPR{}, "", no
		}
	case asked && ask.Look: // fix_open_start.go: the look's queued fix starts only while its work stands
		if no := e.lookStands(ctx, w); no.why != "" {
			return FixPR{}, "", no
		}
	case isQA: // fix_qa.go: staging QA's bugs at the head it walked need no finding of magnum's
	case !fp.HasReview:
		return FixPR{}, "", startRefusal{why: "magnum has posted no review of the PR: nothing to fix"}
	case isCI:
		if no := e.ciStartRefusal(ctx, w, ref, ci); no.why != "" { // fix_ci.go: rule 11 again, as the ask decided it
			return FixPR{}, "", no
		}
	case w.Cycle <= 1 && fp.Review.WorkFindings() == 0 && fp.Review.OpenProblems() == 0 && !e.reviewDescribes(w.Repo, w.Number, fp.Review.SHA) &&
		!e.conflictQueued(w) && !(asked && ask.Others): // a fix asked for a conflict alone, or for the other reviewers' items (fix_others.go)
		// a loop's next cycle is never a fix of nothing (the engine's prepareFix: no job of a cycle after the first is
		// alone): its loop's end found work in the re-review, the optional work under autofix = "open" among it; a P3 in
		// the code of an earlier fix is nothing to fix (store.ReviewSummary.WorkFindings)
		return FixPR{}, "", startRefusal{why: fmt.Sprintf("magnum's last review of the PR, at %s, found nothing to fix", textx.ShortSHA(fp.Review.SHA))}
	}
	by = "magnum fix"
	switch {
	case held != nil:
		by = cmp.Or(held.By, by)
	case isCI:
		by = cmp.Or(ci.By, by)
	case isQA:
		by = qaFixBy
	case asked:
		by = cmp.Or(ask.By, by) // autofix's: the look's, or autofix = "own"'s
	}
	return fp, by, startRefusal{}
}

// dropStart drops PR work w's queued fix at its start, for why (the PR
// moved off the head it was asked at, or the look's work no longer stands:
// fixStartable): its work back to idle, or held when autofix's fix was
// queued beside what an earlier loop left to you and that still stands
// (restAfterDrop), its lease released and worked_at
// left unset, with fix.dropped and an alert, as the engine drops its held
// fix with a toast: you were told it would start. autofix's own fix (the
// look's, or autofix = "own"'s) is dropped with no alert, as the engine's
// autofix logs its refusals and never toasts them: nobody asked it, and
// the next look decides on the PR.
func (e *Engine) dropStart(ctx context.Context, w registry.PRWork, why string) {
	autofix := e.autofixQueued(w)
	to := e.restAfterDrop(w)  // read before the ask goes
	e.dropAsk(w)              // fix_open_start.go
	e.dropRecreate(ctx, w.ID) // fix_recreate.go: your ask to recreate the copy's databases goes with the fix that carried it
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, to, nil); err != nil {
		e.log.Warn("fix lane: drop a queued fix whose head moved", "work", w.ID, "err", err)
	}
	e.releaseLease(ctx, w)
	e.noteDrainWait(w, "", "")        // restart.go: a dropped start waits on no drain
	e.liftStartTrouble(ctx, w, false) // fix_start_trouble.go
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	e.dropParent(w)        // fix_parent.go: a merge of the parent a retry of the start left
	e.ciUnstarted(ctx, w)  // fix_ci.go: a CI fix whose turn never went out does not count
	e.qaFixDropped(w, why) // fix_qa.go: counted toward none of its env's
	e.event(ctx, w.TaskID, "fix.dropped", registry.PhaseInfo, workKey(w)+": "+why)
	if !autofix {
		e.alert(ctx, w.TaskID, workKey(w)+": fix dropped: "+why)
	}
}

// restAfterDrop is the phase PR work w takes when its queued fix is dropped
// before its loop began: held when autofix queued it beside what the last
// loop left to you and that still stands, else idle. Idle, the question of
// that loop would be asked no more.
func (e *Engine) restAfterDrop(w registry.PRWork) string {
	if l, ok, err := e.readLoop(w); e.autofixQueued(w) && err == nil && ok && l.leftToYou() && l.Attention.Lifted.IsZero() {
		return registry.PRWorkHeld
	}
	return registry.PRWorkIdle
}

// queuedWait is what a queued fix waits for now, before its start, in a
// held fix's words (the engine's heldDuring and HeldFixStarts): during (the
// stop's "the fix queued during a drain is dropped"), after (the ask's "it
// starts after the drain") and why; the zero value when nothing holds it.
type queuedWait struct{ during, after, why string }

// queuedWaitOf is what PR work w's queued fix waits for now (queuedWait),
// in startFix's order: a hold of the factory's (a drain first), its fixer's
// paused kind, its poll identity's GitHub budget below the floor, then a
// free loop under fix_max_active. It says nothing (no fix.waits).
func (e *Engine) queuedWaitOf(ctx context.Context, w registry.PRWork) queuedWait {
	if who, what, ok := e.mayLaunch(); !ok {
		if who == holdRestart {
			return queuedWait{during: "during a drain", after: "after the drain", why: what}
		}
		return queuedWait{during: "while the factory was held", after: "once the factory's hold ends", why: who + ": " + what}
	}
	if watch := e.cfg.WatchFor(w.Repo); watch != nil {
		if role, why := e.fixerRoleOf(watch, w.Repo); why == "" {
			if p := e.d.Runtime.Paused(role.AgentKind()); p != nil {
				kind := role.AgentKind()
				return queuedWait{during: "while " + kind + " was paused", after: "when " + kind + "'s pause ends", why: p.Error()}
			}
		}
	}
	if e.d.Threads != nil {
		if why, low := e.threadsLow(ctx, w); low {
			return queuedWait{during: "while the GitHub budget was low", after: "once the GitHub budget recovers", why: why}
		}
	}
	if active, limit := e.fixAtWork(ctx), max(e.cfg.Factory.FixMaxActive, 1); active >= limit {
		return queuedWait{during: "while it waited for a free loop", after: fmt.Sprintf("when one of %d fix loops is free", limit),
			why: fmt.Sprintf("%d of [factory] fix_max_active = %d are at work", active, limit)}
	}
	return queuedWait{}
}

// reviewDescribes reports whether magnum's review of PR number of repo at
// sha has a `Description: ✗` line in its body: the fixer's work as a
// finding is (the engine's reviewDescribed), with no finding.
func (e *Engine) reviewDescribes(repo string, number int, sha string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return sha != "" && fixwork.ReviewDescribes(e.d.Layout.ReviewDir(owner, name, number, sha))
}

// refuseStart ends PR work w's start that was refused for why: its lease
// released, worked_at left as it was (unset for a first start), and its work
// back to queued when retry (tried at a later tick) or to idle, with a
// fix.refused event once while why stays the same. It lets go of no
// checkout: a refusal at the owner row's second read (startTurn, after the
// claim) leaves the claimed checkout to the idle sweep, which lets it go
// once the work stayed idle for fixIdleEnd (payFixDebts), and a retry of
// the same cycle gets the checkout it holds (claimFix). A start refused for
// good drops your ask to recreate the fix copy's databases with it
// (fix_recreate.go): no later claim, autofix's at the same head among
// them, recreates them unasked.
func (e *Engine) refuseStart(ctx context.Context, w registry.PRWork, why string, retry bool) {
	if !retry {
		e.dropRecreate(ctx, w.ID)
	}
	if !retry && w.Cycle > 1 { // a loop's next cycle: the loop ends, its calls with it
		w.Phase = registry.PRWorkFixing
		e.releaseLease(ctx, w)
		e.cycleNotStarted(ctx, w, why)
		return
	}
	to := registry.PRWorkIdle
	if retry {
		to = registry.PRWorkQueued
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, to, nil); err != nil {
		e.log.Warn("fix lane: put back a refused start", "work", w.ID, "err", err)
	} else {
		e.dropStartSpan(w) // a start refused after its span opened (the owner row's second read) leaves none
		if !retry {
			e.ciUnstarted(ctx, w) // fix_ci.go: a CI fix whose turn never went out does not count
			e.dropParent(w)       // fix_parent.go: its merge of the parent, and a merge asked, go with it
		}
	}
	e.releaseLease(ctx, w)
	e.noteDrainWait(w, "", "")        // restart.go: a refused start waits on no drain
	e.liftStartTrouble(ctx, w, false) // fix_start_trouble.go
	delete(e.fixRuns, w.ID)
	e.fixRefused(ctx, w, why)
}

// dropQueued moves PR work w's queued fix back to idle, or to held as
// dropStart does (restAfterDrop), saying why
// (fix.refused), and drops your ask to recreate the fix copy's databases
// with it (fix_recreate.go).
func (e *Engine) dropQueued(ctx context.Context, w registry.PRWork, why string) {
	e.dropRecreate(ctx, w.ID)
	if w.Cycle > 1 { // a loop's next cycle: the loop ends, its calls with it
		e.cycleNotStarted(ctx, w, why)
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkQueued}, e.restAfterDrop(w), nil); err != nil {
		e.log.Warn("fix lane: drop a queued fix", "work", w.ID, "err", err)
	}
	e.dropParent(w)        // fix_parent.go: a merge asked goes with it
	e.qaFixDropped(w, why) // fix_qa.go: so does a QA fix, counted toward none of its env's
	e.fixRefused(ctx, w, why)
}

// cycleNotStarted ends PR work w's loop whose next cycle (w.Cycle) cannot
// start, for why (the PR went back to magnum or closed, your opt-out, no
// fixer to start): with the calls the loop carries, as needs you, since
// they stay yours at every end; without, quietly (fix.ended).
func (e *Engine) cycleNotStarted(ctx context.Context, w registry.PRWork, why string) {
	l := e.loopOf(w)
	msg := fmt.Sprintf("the fix loop ends before cycle %d: %s", w.Cycle, why)
	if l.calls() {
		e.endFixLoop(ctx, w, loopEnding{kind: "fix.needs_you", cause: causeNeedsYou, msg: withCalls(msg, l, e.prURLOf(ctx, w), workKey(w))})
		return
	}
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.ended", msg: msg})
}

// releaseLease ends this daemon's lease on PR work w.
func (e *Engine) releaseLease(ctx context.Context, w registry.PRWork) {
	if err := e.reg.ReleasePRWorkLease(ctx, w.ID, e.fixHolder); err != nil {
		e.log.Warn("fix lane: release a lease", "work", w.ID, "err", err)
	}
}
