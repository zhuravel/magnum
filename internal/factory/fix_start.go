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
// start (startHeldFix: the PR moved off the head it was held at drops it).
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
	if w.FixOff != nil {
		e.dropQueued(ctx, w, "you took the PR out of the factory's fixes")
		return false
	}
	if who, what, ok := e.mayLaunch(); !ok {
		e.fixNote(ctx, w, "launch: "+who, "the fix waits: "+who+": "+what)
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
	fp, why, retry := e.fixStartable(ctx, w, ref)
	if why != "" {
		e.refuseStart(ctx, w, why, retry)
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
	if w.Cycle <= 1 {    // a loop's first cycle
		begin = func(w registry.PRWork) error { return e.beginLoop(w, "magnum fix") }
	}
	if err := begin(w); err != nil {
		e.log.Warn("fix lane: record a cycle's start", "work", w.ID, "err", err)
		e.refuseStart(ctx, w, "its start could not be recorded: "+err.Error(), true)
		return false
	}
	e.fixRuns[w.ID] = run
	delete(e.fixNotes, w.ID)
	e.event(ctx, w.TaskID, "fix.claim", registry.PhaseInfo, fmt.Sprintf("%s: the factory fixes magnum's review at %s (cycle %d of %d), as %s: "+
		"it claims a checkout", workKey(w), textx.ShortSHA(fp.Head), w.Cycle, w.Cap, run.role.Identity))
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

// fixStartable is PR ref as magnum's registry has it at the start of PR
// work w's queued fix, read under the factory's lease and before worked_at
// is set, or why no fixer starts on it (retry as ownerRefusal's): a read
// that failed is tried again; a PR closed or gone, no review of magnum's
// and a last review that found nothing to fix refuse it, as fixAskable
// refuses the ask (the review a fix was asked on may no longer be magnum's
// last when a free loop starts it); and the held fix magnum left at the
// switch (queuedHeld) is dropped once the PR moved off the head it was
// held at, as magnum's startHeldFix drops it.
func (e *Engine) fixStartable(ctx context.Context, w registry.PRWork, ref PRRef) (fp FixPR, why string, retry bool) {
	fp, err := e.d.Fixes.FixPR(ctx, ref)
	switch {
	case err != nil:
		return FixPR{}, "magnum's registry cannot read the PR (" + err.Error() + ")", true
	case !fp.Found || !fp.Open:
		return FixPR{}, "magnum's registry has the PR closed or has no row of it", false
	}
	held, err := e.queuedHeld(w)
	switch {
	case err != nil:
		return FixPR{}, "the held fix imported from magnum cannot be read (" + err.Error() + ")", true
	case held != nil && fp.Head != held.Head:
		return FixPR{}, fmt.Sprintf("the PR's head moved to %s since the fix magnum held was asked on %s (%s at %s): the held fix is "+
			"dropped, as magnum drops it", textx.ShortSHA(fp.Head), textx.ShortSHA(held.Head), cmp.Or(held.By, "magnum fix"),
			held.At.Local().Format("Jan 2 15:04")), false
	case !fp.HasReview:
		return FixPR{}, "magnum has posted no review of the PR: nothing to fix", false
	case w.Cycle <= 1 && fp.Review.Findings() == 0 && fp.Review.OpenProblems() == 0 && !e.reviewDescribes(w.Repo, w.Number, fp.Review.SHA):
		// a loop's next cycle is never a fix of nothing (the engine's prepareFix: no job of a cycle after the first is
		// alone): its loop's end found work in the re-review, the optional work under autofix = "open" among it
		return FixPR{}, fmt.Sprintf("magnum's last review of the PR, at %s, found nothing to fix", textx.ShortSHA(fp.Review.SHA)), false
	}
	return fp, "", false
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
// the same cycle gets the checkout it holds (claimFix).
func (e *Engine) refuseStart(ctx context.Context, w registry.PRWork, why string, retry bool) {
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
		e.endSpan(w, "") // a start refused after its loop began (the owner row's second read) is at work no more
	}
	e.releaseLease(ctx, w)
	delete(e.fixRuns, w.ID)
	e.fixRefused(ctx, w, why)
}

// dropQueued moves PR work w's queued fix back to idle, saying why
// (fix.refused).
func (e *Engine) dropQueued(ctx context.Context, w registry.PRWork, why string) {
	if w.Cycle > 1 { // a loop's next cycle: the loop ends, its calls with it
		e.cycleNotStarted(ctx, w, why)
		return
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkIdle, nil); err != nil {
		e.log.Warn("fix lane: drop a queued fix", "work", w.ID, "err", err)
	}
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
