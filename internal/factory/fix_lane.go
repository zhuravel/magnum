package factory

// The fix lane (DECISIONS "The factory's fix lane up to the fixer's turn"):
// the factory's fixes of your PRs, each PR's fix work a pr_work row with no
// task. One row per PR makes a serial queue per PR: a fix asked while one
// is queued moves the queued fix to the newest head (the newest head wins),
// and one asked while a loop is at work is refused until it ends. At most
// [factory] fix_max_active loops are at work at once, across the fix copies
// and the per-PR checkouts together: a loop in a phase that holds an agent
// or a push (fixing, local_review, pushing), and a held one that keeps its
// checkout (a fixer's ended turn that waits for its settle). Each tick,
// while [factory] fix is "on" and magnum's registry is wired (Deps.Fixes),
// the lane imports the records of the PRs magnum handed over
// (fix_import.go), tends the loops at work (fix_session.go: the lease, the
// claim, the fixer's turn) and starts the queued ones it may
// (fix_start.go). With the key off it tends the loops at work and starts
// nothing: no claim, no pane and no lease of a queued fix; the CI workflow
// after a push it confirmed still starts (fix_ci_push.go). The lane is the
// engine's PRWorker (fixLane) unless Deps.PRWork names another.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixLeaseSpan is how long the factory's lease on a PR's fix work runs past
// each tick that renews it: magnum holds its rounds on the PR while it runs,
// and a factory that stopped holds them no longer than this
// (fixLeaseFor: at least three polls).
const fixLeaseSpan = 5 * time.Minute

// fixLeaseFor is the lease's span under the factory's poll: fixLeaseSpan, or
// three polls when that is longer.
func (e *Engine) fixLeaseFor() time.Duration { return max(fixLeaseSpan, 3*e.poll()) }

// newFixHolder is this daemon's name as the holder of its leases: its pid,
// when it started and its engine's number in the process, so a restarted
// daemon takes a lease of its own predecessor's only once it ran out
// (tendFix).
func newFixHolder(now time.Time) string {
	return "factory pid " + strconv.Itoa(os.Getpid()) + " #" + strconv.FormatInt(fixEngines.Add(1), 10) + " since " +
		now.UTC().Format(time.RFC3339)
}

// fixEngines counts the engines this process built (newFixHolder).
var fixEngines atomic.Int64

// fixLane is one pass of the fix lane (the file's doc).
func (e *Engine) fixLane(ctx context.Context) {
	if e.d.Fixes == nil || e.d.Runtime == nil {
		return
	}
	busy, err := e.reg.PRWorkIn(ctx, registry.PRWorkFixing, registry.PRWorkLocalReview, registry.PRWorkPushing)
	if err != nil {
		e.log.Warn("fix lane: read the loops at work", "err", err)
		return
	}
	for _, w := range busy {
		e.tendFix(ctx, w)
	}
	// A loop that waits for magnum's re-review reads its end with the key
	// off too: its next cycle only goes back in line, where it waits.
	reviewing, err := e.reg.PRWorkIn(ctx, registry.PRWorkReviewing)
	if err != nil {
		e.log.Warn("fix lane: read the loops in re-review", "err", err)
		return
	}
	for _, w := range reviewing {
		e.tendReviewing(ctx, w)
	}
	// A loop held for you whose end's attention raise magnum's table did
	// not take asks again with the key off too, and one it took reads
	// magnum's answer: it only tells magnum, and reads it.
	held, err := e.reg.PRWorkIn(ctx, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("fix lane: read the loops held for you", "err", err)
		return
	}
	for _, w := range held {
		e.tendAttention(ctx, w)
	}
	// The park a loop's end owes is paid with the key off too, with the
	// checkout's release that end intended (fix_park.go).
	e.payFixParks(ctx)
	// The CI workflow after a push the factory confirmed starts with the key
	// off too, and its run is read: a push already made is the factory's to
	// finish, and a head that moved by the time the key came back would never
	// get its start (P3-8 of T4b's review).
	e.ciAfterPushes(ctx) // fix_ci_push.go
	// A merge held for your y is checked with the key off too: a drop or a
	// settle starts nothing (fix_held_merge.go).
	e.tendHeldMerges(ctx)
	// A work held for you on a PR that closed or merged, with no merge
	// held, goes back to idle with the key off too (fix_held_merge.go).
	e.healClosedHeld(ctx, held)
	if !e.cfg.Factory.Fixes() {
		e.lookOpen(ctx) // fix_open.go: the look writes its verdicts with the key off too, and starts nothing
		return
	}
	for _, w := range held {
		e.tendHeld(ctx, w)
	}
	e.tendRetakes(ctx) // retake.go: the screenshots the ended loops' fixes made stale
	e.importFixes(ctx)
	e.lookOpen(ctx)   // fix_open.go: after the import, before the starts; its fixes queued under autofix = "open"
	e.autofixOwn(ctx) // fix_autofix.go: autofix = "own"'s, on magnum's reviews with findings
	e.startFixes(ctx)
}

// fixActive counts the fix loops at work among rows, for fix_max_active: a
// phase that holds an agent or a push, and a held loop whose work still
// holds a checkout (reserved, by pr_work id).
func fixActive(rows []registry.PRWork, reserved map[int64]bool) int {
	n := 0
	for _, w := range rows {
		if registry.PRWorkBusy(w.Phase) || (w.Phase == registry.PRWorkHeld && reserved[w.ID]) {
			n++
		}
	}
	return n
}

// fixReserved are the pr_work ids whose work holds a checkout now; nil when
// the copies cannot say (every held loop then counts).
func (e *Engine) fixReserved(ctx context.Context) map[int64]bool {
	if e.d.Copies == nil {
		return map[int64]bool{}
	}
	res, err := e.d.Copies.FixReserved(ctx)
	if err != nil {
		e.log.Warn("fix lane: read the fix checkouts reserved", "err", err)
		return nil
	}
	out := make(map[int64]bool, len(res))
	for _, r := range res {
		out[r.WorkID] = true
	}
	return out
}

// fixNote writes what PR work w waits on as a fix.waits event, once while it
// stays the same (by its cause, which the words of a wait with a clock in
// them would change every tick).
func (e *Engine) fixNote(ctx context.Context, w registry.PRWork, cause, what string) {
	if e.fixNotes[w.ID] == cause {
		return
	}
	e.fixNotes[w.ID] = cause
	e.event(ctx, w.TaskID, "fix.waits", registry.PhaseInfo, workKey(w)+": "+what)
}

// fixRefused writes why the start of PR work w was refused, as fix.refused,
// once while it stays the same.
func (e *Engine) fixRefused(ctx context.Context, w registry.PRWork, why string) {
	if e.fixNotes[w.ID] == "refused: "+why {
		return
	}
	e.fixNotes[w.ID] = "refused: " + why
	e.event(ctx, w.TaskID, "fix.refused", registry.PhaseInfo, workKey(w)+": no fixer starts: "+why)
}

// fixLane is the engine's PRWorker: the PR requests' work on the fix lane.
type fixLane struct{ e *Engine }

// prWorker is the work behind the PR requests: Deps.PRWork when set, else
// the engine's own fix lane when magnum's registry is wired (Deps.Fixes),
// else none.
func (e *Engine) prWorker() PRWorker {
	switch {
	case e.d.PRWork != nil:
		return e.d.PRWork
	case e.d.Fixes != nil:
		return fixLane{e}
	}
	return nil
}

// errLaterBuild is the answer of a PR request whose work comes with a later
// build of the fix lane.
func errLaterBuild(what string) error {
	return fmt.Errorf("%s comes with a later build of the factory's fix lane: nothing was done", what)
}

// Plan answers what a fix, a CI fix or a merge of the parent of pr would do
// now; the other kinds come later.
func (l fixLane) Plan(ctx context.Context, kind string, pr PRRef) (FixPlan, error) {
	switch kind {
	case ReqFixCI:
		return l.e.ciFixPlan(ctx, pr) // fix_ci.go
	case ReqMergeParent:
		return l.e.mergeParentPlan(ctx, pr) // fix_parent_request.go
	case ReqFix:
	default:
		return FixPlan{}, errLaterBuild("a plan of " + kind)
	}
	fp, w, a, err := l.e.fixAskableFor(ctx, pr)
	if err != nil {
		return FixPlan{}, err
	}
	text := fmt.Sprintf("would queue a fix of magnum's review %s on %s at %s (cycle 1 of %d): %d of %d fix loops at work",
		fp.Review.URL, prLabel(pr), textx.ShortSHA(fp.Head), l.e.fixCap(pr.Repo), l.e.fixAtWork(ctx), max(l.e.cfg.Factory.FixMaxActive, 1))
	if words := a.words(); words != "" { // fix_others.go: the other reviewers' items, or the merge alone
		text = fmt.Sprintf("would queue a fix of %s at %s (cycle 1 of %d): %s", prLabel(pr), textx.ShortSHA(fp.Head), l.e.fixCap(pr.Repo), words)
	}
	switch {
	case nextCycleMoved(w, fp.Head): // fixQueue: the loop ends in F2's words, and a new one queues
		text = fmt.Sprintf("would end the fix loop on %s before cycle %d (%s), and %s", prLabel(pr), w.Cycle, headMovedWords(fp.Head, w.Head),
			text)
	case w.Phase == registry.PRWorkQueued:
		text = fmt.Sprintf("a fix of %s is queued: it would fix the newest head, %s", prLabel(pr), textx.ShortSHA(fp.Head))
	}
	return FixPlan{Asked: FixAsked{Head: fp.Head, At: l.e.now().UTC()}, Text: text}, nil
}

// nextCycleMoved reports whether PR work w is a loop's next cycle in line
// (cycle > 1, queued at the head its re-review reviewed) whose PR moved off
// that head to head: F2's rule ends such a loop (fixStartable), and a fix
// asked on it ends it too, then queues a new loop (fixQueue).
func nextCycleMoved(w registry.PRWork, head string) bool {
	return w.Phase == registry.PRWorkQueued && w.Cycle > 1 && w.Head != "" && head != w.Head
}

// headMovedWords are F2's words of a next cycle whose PR moved from the head
// its re-review reviewed (reviewed) to head: the engine's loopMovedOn's.
func headMovedWords(head, reviewed string) string {
	return fmt.Sprintf("the head moved to %s after the re-review of %s", textx.ShortSHA(head), textx.ShortSHA(reviewed))
}

// Fix queues a fix of the PR (fixQueue), whose claim recreates its fix
// copy's databases first when you asked (recreateFix).
func (l fixLane) Fix(ctx context.Context, p FixPayload) (string, error) {
	if p.RecreateDBs {
		return l.e.recreateFix(ctx, p.PRRef)
	}
	return l.e.fixQueue(ctx, p.PRRef)
}

// SwitchFix sets your opt-out of the factory's fixes on the PR, or clears it.
func (l fixLane) SwitchFix(ctx context.Context, p FixSwitchPayload, off bool) (string, error) {
	return l.e.switchFix(ctx, p, off)
}

// StopFix stops the fix loop on the PR (stopFix).
func (l fixLane) StopFix(ctx context.Context, p FixStopPayload) (string, error) {
	return l.e.stopFix(ctx, p.PRRef)
}

// FixDone lifts the attention the PR's fix loop raised for its calls, once
// you did what they asked (doneFix).
func (l fixLane) FixDone(ctx context.Context, p FixDonePayload) (string, error) {
	return l.e.doneFix(ctx, p)
}

// FixDecide posts your replies in the threads the fixer left you on the PR,
// as you, then queues the loop that builds them (fixDecide).
func (l fixLane) FixDecide(ctx context.Context, p FixDecidePayload) (string, error) {
	return l.e.fixDecide(ctx, p)
}

// FixCI starts a CI fix of the PR (ciFixStart, fix_ci.go).
func (l fixLane) FixCI(ctx context.Context, p FixCIPayload) (string, error) {
	return l.e.ciFixStart(ctx, p.PRRef)
}

// MergeParent queues a merge of the PR's parent (fix_parent_request.go), or
// drops the merge the factory holds for your y (Drop: dropHeldRequest,
// fix_held_merge.go).
func (l fixLane) MergeParent(ctx context.Context, p MergeParentPayload) (string, error) {
	if p.Drop {
		return l.e.dropHeldRequest(ctx, p)
	}
	return l.e.mergeParent(ctx, p)
}

func (l fixLane) Handoff(context.Context, HandoffPayload) (string, error) {
	return "", errLaterBuild("a hand-off")
}

// The classes of a fix ask's refusal that only your move clears
// (fixRefusal): magnum still fixes the PR (`magnum fix --handover`), the PR
// is someone else's to magnum, you took the PR out of the factory's fixes
// (`magnum fix --on`), the factory's fix lane is off or no fixer can act as
// its watch says, the fixer's kind is off the PR (a Codex flag), or
// staging QA's bugs file of the QA fix cannot be read (fixRefusedBugs: no
// tick writes it again, only a walk again does; staging QA puts the env on
// you, stagingQABugs).
// fixRefusedWait is no refusal's class: staging QA records with it a
// refusal that clears by itself (fixRefusalClass "": a fix queued or at
// work, the drain, records not imported yet, a settle due, a read that
// failed, a flag that cannot be read now), whose bugs it hands again at a
// next tick.
const (
	fixRefusedHandover = "handover"
	fixRefusedOwner    = "owner"
	fixRefusedFixOff   = "fix_off"
	fixRefusedLaneOff  = "lane_off"
	fixRefusedKindOff  = "kind_off"
	fixRefusedBugs     = "bugs"
	fixRefusedWait     = "wait"
)

// fixRefusal is a fix ask's refusal that only your move clears, of class
// (fixRefused*), in err's words.
type fixRefusal struct {
	class string
	err   error
}

func (r *fixRefusal) Error() string { return r.err.Error() }
func (r *fixRefusal) Unwrap() error { return r.err }

// refusedFix is err as a refusal of class that only your move clears.
func refusedFix(class string, err error) error { return &fixRefusal{class: class, err: err} }

// fixRefusalClass is the class of err when only your move clears it
// (fixRefusal), "" for a refusal that clears by itself.
func fixRefusalClass(err error) string {
	if r, ok := errors.AsType[*fixRefusal](err); ok {
		return r.class
	}
	return ""
}

// fixWorkAskable is PR pr's work as a fix or a CI fix of it may be asked
// (fixAskable, ciFixAsk): magnum's owner row read now names the factory,
// its records are imported for that handover, its fixer can start as the
// PR's watch resolves it and its kind may work on the PR (fixerOff: not
// off it for a Codex flag, and the flag read), you did not take it out of
// the factory's fixes, and no loop is at work on it; else why not, as the
// refusal says it, a refusal only your move clears with its class
// (fixRefusal).
func (e *Engine) fixWorkAskable(ctx context.Context, pr PRRef) (registry.PRWork, error) {
	o, ok, err := e.d.Fixes.FixOwner(ctx, pr)
	switch {
	case err != nil:
		return registry.PRWork{}, fmt.Errorf("magnum's owner row of %s cannot be read (%w): nothing was done; ask again", prLabel(pr), err)
	case !ok:
		return registry.PRWork{}, refusedFix(fixRefusedHandover,
			fmt.Errorf("magnum fixes %s: hand it over first (`magnum fix --handover %s`)", prLabel(pr), prLabel(pr)))
	case !o.Factory():
		return registry.PRWork{}, refusedFix(fixRefusedOwner, fmt.Errorf("%s is %s to magnum: the factory starts no fix on it", prLabel(pr), o.Owner))
	}
	if watch := e.cfg.WatchFor(pr.Repo); watch != nil { // the fixer it would start as, refused before anything is queued
		role, why := e.fixerRoleOf(watch, pr.Repo)
		if why != "" {
			return registry.PRWork{}, refusedFix(fixRefusedLaneOff, errors.New(why))
		}
		switch why, hold := e.fixerOff(ctx, pr, role); { // codex_off.go: a fixer of a kind off the PR's work never starts on it
		case why != "":
			return registry.PRWork{}, refusedFix(fixRefusedKindOff, errors.New(why))
		case hold != "":
			return registry.PRWork{}, errors.New(hold + ": nothing was done; ask again")
		}
	}
	w, err := e.reg.EnsurePRWork(ctx, pr.Repo, pr.Number)
	if err != nil {
		return registry.PRWork{}, err
	}
	switch {
	case !w.FlippedAt.Equal(o.At) || w.ImportedAt.IsZero():
		return w, fmt.Errorf("%s's records from magnum are not imported yet: ask again after the factory's next tick", prLabel(pr))
	case w.FixOff != nil:
		return w, refusedFix(fixRefusedFixOff, fmt.Errorf("you took %s out of the factory's fixes (since %s): switch them on first", prLabel(pr),
			w.FixOff.Since.Local().Format("Jan 2 15:04")))
	case registry.PRWorkBusy(w.Phase):
		return w, fmt.Errorf("a fix loop is at work on %s (%s, cycle %d): ask again after it ends", prLabel(pr), w.Phase, w.Cycle)
	case w.Phase == registry.PRWorkHeld && e.settleDue(w):
		return w, fmt.Errorf("the fixer's last turn on %s waits for its settle, which runs at the factory's next tick: ask again after it",
			prLabel(pr))
	case w.Phase == registry.PRWorkReviewing:
		return w, fmt.Errorf("the fix loop on %s waits for magnum's re-review of its push", prLabel(pr))
	}
	switch acted, err := e.heldBlocksFix(ctx, w, pr); { // fix_held_merge.go: a merge held for your y is pushed first (J3)
	case err != nil:
		return w, err
	case acted: // a held merge settled as pushed, or dropped: the work as it is now
		return e.reg.PRWorkByID(ctx, w.ID)
	}
	return w, nil
}

// fixCap is the cycles a fix loop of repo's PRs may run (the watch's
// fix_cycles, [pipeline]'s else).
func (e *Engine) fixCap(repo string) int { return max(e.cfg.FixCyclesFor(e.cfg.WatchFor(repo)), 1) }

// fixAtWork counts the fix loops at work now, as startFixes does.
func (e *Engine) fixAtWork(ctx context.Context) int {
	rows, err := e.reg.PRWorkIn(ctx, registry.PRWorkFixing, registry.PRWorkLocalReview, registry.PRWorkPushing, registry.PRWorkHeld)
	if err != nil {
		return 0
	}
	return fixActive(rows, e.fixReserved(ctx))
}

// fixAskable is PR pr as a fix of it may be asked: magnum's owner row read
// now names the factory, its records are imported for that handover, you
// did not take it out of the factory's fixes, magnum's registry has it open
// with a review whose findings the fixer fixes (a P3 in the code of an
// earlier fix is none: store.ReviewSummary.WorkFindings), and no loop is at
// work on it; else why not, as the refusal says it. In a manual repository, a head
// that no review of magnum's stands at is asked for the other reviewers'
// items alone (fix_manual.go: foundNothing, unreviewed), on your own PR its
// watch's other filters cover.
func (e *Engine) fixAskable(ctx context.Context, pr PRRef) (FixPR, registry.PRWork, error) {
	w, err := e.fixWorkAskable(ctx, pr)
	if err != nil {
		return FixPR{}, w, err
	}
	fp, err := e.d.Fixes.FixPR(ctx, pr)
	switch {
	case err != nil:
		return FixPR{}, w, fmt.Errorf("magnum's registry cannot read %s (%w): nothing was done; ask again", prLabel(pr), err)
	case !fp.Found:
		return FixPR{}, w, fmt.Errorf("magnum's registry has no %s", prLabel(pr))
	case !fp.Open:
		return FixPR{}, w, fmt.Errorf("%s is not open", prLabel(pr))
	}
	switch unreviewed, err := e.unreviewedAsk(ctx, pr); { // fix_manual.go
	case err != nil:
		return FixPR{}, w, err
	case unreviewed:
		return FixPR{}, w, foundNothing{fp: fp, w: w, unreviewed: true, why: fmt.Sprintf("nothing to fix: no review of magnum's stands at %s",
			textx.ShortSHA(fp.Head))}
	}
	switch {
	case !fp.HasReview:
		return FixPR{}, w, fmt.Errorf("magnum has posted no review on %s: nothing to fix", prLabel(pr))
	case fp.Review.WorkFindings() == 0 && fp.Review.OpenProblems() == 0 && !e.reviewDescribes(pr.Repo, pr.Number, fp.Review.SHA):
		// fix_others.go: the other reviewers' items, then a conflict with the base, are work (askNothing, fixQueue and Plan's)
		return FixPR{}, w, foundNothing{fp: fp, w: w, why: fmt.Sprintf("nothing to fix: the review on %s found nothing",
			textx.ShortSHA(fp.Review.SHA))}
	}
	return fp, w, nil
}

// fixAskableFor is fixAskable, a review that found nothing asked for the
// other reviewers' items that wait for an answer, else for the merge of a
// base the PR conflicts with alone (askNothing: zero for a fix of the
// review).
func (e *Engine) fixAskableFor(ctx context.Context, pr PRRef) (FixPR, registry.PRWork, cleanAsk, error) {
	fp, w, err := e.fixAskable(ctx, pr)
	nothing, ok := errors.AsType[foundNothing](err)
	if !ok {
		return fp, w, cleanAsk{}, err
	}
	a, err := e.askNothing(ctx, nothing)
	if err != nil {
		return FixPR{}, w, cleanAsk{}, err
	}
	return nothing.fp, nothing.w, a, nil
}

// settleDue reports whether held PR work w holds a fixer's turn that waits
// for its settle (T4a.1's build left it so): tendHeld settles it, and no new
// fix is asked over it. A loop held for you (its calls, its cap, a failure)
// takes a new fix, which starts a new loop.
func (e *Engine) settleDue(w registry.PRWork) bool {
	t, ok, err := e.readTurn(w)
	return err != nil || (ok && t.Cycle == w.Cycle && t.Run != "" && t.State == turnSettlePending)
}

// fixQueue queues a fix of pr: idle work moves to queued at the PR's head,
// cycle 1 of its cap; a loop's first cycle already queued moves to the
// newest head. A loop's next cycle in line whose PR moved off the head its
// re-review reviewed (nextCycleMoved: your push) is never moved there, which
// would fix the old head's re-review on the new one with the loop's carried
// calls, past F2's rule (P3-1 of the review of T4b's fix round): the loop
// ends in F2's words first, as its start would end it (cycleNotStarted:
// quietly, or needing you with the calls it carries), and the fix you asked
// queues a new loop's first cycle on magnum's review of the new head, with
// no calls carried; beside an end that needs you it starts as any fix asked
// on a loop held for you starts, over that attention (nextLoop: the calls
// stay asked until you lift them). The answer says what the fix waits for
// (queuedWaitOf: a drain, its fixer's pause, the GitHub budget, a free loop)
// and that it starts only while the PR is still at that head
// (fixStartable).
func (e *Engine) fixQueue(ctx context.Context, pr PRRef) (string, error) {
	fp, w, a, err := e.fixAskableFor(ctx, pr) // fix_others.go: the other reviewers' items, then a conflict, are work too
	if err != nil {
		return "", err
	}
	if why := e.mergeQueuedRefusal(w); why != "" { // fix_parent_request.go: the queued merge keeps its head
		return "", errors.New(why)
	}
	if _, ci := e.queuedCIFix(w); ci && w.Phase == registry.PRWorkQueued { // fix_ci.go: the queued CI fix keeps its head
		return "", fmt.Errorf("a CI fix of %s is queued: its push gets magnum's re-review, whose findings its loop fixes; stop it to fix "+
			"magnum's review now", prLabel(pr))
	}
	ended := ""
	if nextCycleMoved(w, fp.Head) {
		if w, ended, err = e.endMovedCycle(ctx, w, fp.Head); err != nil {
			return "", err
		}
	}
	if err := e.noteConflictAsk(w, fp, a.conflict); err != nil {
		return "", fmt.Errorf("%s: the fix's conflict could not be recorded before its start (%w); nothing was queued", prLabel(pr), err)
	}
	// fix_open_start.go: the fix is yours, the look's or autofix's no more; fix_manual.go: one on a head magnum has not reviewed says so
	if err := e.noteAsk(w, fp.Head, a.others > 0 || a.low, a.alone.unreviewed); err != nil {
		return "", fmt.Errorf("%s: the fix's ask could not be recorded before its start (%w); nothing was queued", prLabel(pr), err)
	}
	e.endAutofixHolds(ctx, w, fp.Head) // fix_autofix_holds.go: your fix ends your stop's hold and the backoff, and is held by neither
	if w.Phase == registry.PRWorkQueued {
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkQueued}, "", func(u *registry.PRWorkUpdate) { u.Set("head", fp.Head) }); err != nil {
			return "", err
		}
		e.event(ctx, w.TaskID, "fix.queued", registry.PhaseInfo, fmt.Sprintf("%s: the queued fix moves to the newest head, %s", workKey(w),
			textx.ShortSHA(fp.Head)))
		return fmt.Sprintf("a fix of %s was queued: it fixes the newest head, %s", prLabel(pr), textx.ShortSHA(fp.Head)), nil
	}
	cycles := e.fixCap(pr.Repo)
	e.dropMergeAsk(w) // fix_parent_request.go: a merge asked before, which ended, is no part of this fix
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", fp.Head)
		u.Set("cycle", 1)
		u.Set("cap", cycles)
	}); err != nil {
		return "", err
	}
	delete(e.fixNotes, w.ID)
	of := "magnum's review"
	if a.alone.unreviewed { // fix_manual.go: no review of magnum's at the head
		of = "the other reviewers' items"
	}
	e.event(ctx, w.TaskID, "fix.queued", registry.PhaseInfo, fmt.Sprintf("%s: a fix of %s at %s is queued (cycle 1 of %d)",
		workKey(w), of, textx.ShortSHA(fp.Head), cycles))
	e.Kick()
	starts := fmt.Sprintf("it starts when one of %d fix loops is free", max(e.cfg.Factory.FixMaxActive, 1))
	if wt := e.queuedWaitOf(ctx, w); wt.after != "" {
		starts = "it starts " + wt.after + " (" + wt.why + ")"
	}
	answer := ended + fmt.Sprintf("queued a fix of %s at %s: %s, if the PR is still at %s", prLabel(pr), textx.ShortSHA(fp.Head), starts,
		textx.ShortSHA(fp.Head))
	if words := a.words(); words != "" {
		answer += "; " + words
	}
	if fp.BaseRef == "" && e.mergeGit() != nil { // fix_parent.go: the merge step merges a base the PR names, never the default branch
		answer += "; no parent merge: the PR's base branch is not known yet"
	}
	return answer, nil
}

// endMovedCycle ends PR work w's loop, whose next cycle waits in line at
// the head its re-review reviewed while the PR is at head now
// (nextCycleMoved), in F2's words (cycleNotStarted, as its start would end
// it), for a fix asked on the new head: w as the end left it (idle, or held
// for the calls the loop carries), and the end in the answer's words, which
// go before the new fix's. An end that did not land (the registry did not
// take it: the loop stays in line) is refused, and nothing is queued: a
// new loop's cycle 1 over the old loop's unended record would carry its
// calls.
func (e *Engine) endMovedCycle(ctx context.Context, w registry.PRWork, head string) (registry.PRWork, string, error) {
	why := headMovedWords(head, w.Head)
	e.cycleNotStarted(ctx, w, why)
	now, err := e.reg.PRWorkByID(ctx, w.ID)
	switch {
	case err != nil:
		return w, "", err
	case now.Phase != registry.PRWorkIdle && now.Phase != registry.PRWorkHeld:
		return w, "", fmt.Errorf("the fix loop on %s could not end before cycle %d (%s): it is %s, cycle %d; nothing was queued; ask again",
			workKey(w), w.Cycle, why, now.Phase, now.Cycle)
	}
	ended := fmt.Sprintf("the fix loop on %s ends before cycle %d: %s; ", workKey(w), w.Cycle, why)
	if now.Phase == registry.PRWorkHeld {
		ended = fmt.Sprintf("the fix loop on %s ends before cycle %d: %s, and the calls it carries stay yours (`magnum status %s`); ",
			workKey(w), w.Cycle, why, workKey(w))
	}
	return now, ended, nil
}

// switchFix sets your opt-out of the factory's fixes on pr (off), or clears
// it. A loop at work ends after its current cycle's re-review, where its
// next cycle would start (continueLoop; --on before then keeps it), and the
// answer says what of the cycle still finishes and names the stop that ends
// it now (offLoopWords); a loop held for you starts no cycle, and the answer
// promises no re-review; a loop's next cycle in line ends now; a queued fix
// goes back to idle. A dry run
// (p.DryRun) answers in the words of magnum's (engine/fix.go: "dry run:
// would switch fix off for …"; on, "would switch fix on again", since the
// factory's opt-out holds every fix, not autofix alone) and changes
// nothing, a PR work row included (switchWork); a switch that would change
// nothing answers as the switch itself.
func (e *Engine) switchFix(ctx context.Context, p FixSwitchPayload, off bool) (string, error) {
	w, err := e.switchWork(ctx, p)
	if err != nil {
		return "", err
	}
	if !off {
		if w.FixOff == nil {
			return fmt.Sprintf("the factory's fixes of %s were on", prLabel(p.PRRef)), nil
		}
		if p.DryRun {
			return "dry run: would switch fix on again for " + prLabel(p.PRRef), nil
		}
		if err := e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.FixOff(nil) }); err != nil {
			return "", err
		}
		e.endAutofixHolds(ctx, w, "") // fix_autofix_holds.go: --on ends your stop's hold and the backoff
		e.event(ctx, w.TaskID, "fix.on", registry.PhaseInfo, workKey(w)+": your fixes of the PR are on again")
		return fmt.Sprintf("the factory fixes %s again", prLabel(p.PRRef)), nil
	}
	if w.FixOff != nil {
		return fmt.Sprintf("the factory's fixes of %s were off", prLabel(p.PRRef)), nil
	}
	if p.DryRun {
		return "dry run: would switch fix off for " + prLabel(p.PRRef), nil
	}
	to := ""
	next := w.Phase == registry.PRWorkQueued && w.Cycle > 1 // a loop's next cycle in line: the loop ends, its calls with it
	if w.Phase == registry.PRWorkQueued && !next {
		to = registry.PRWorkIdle
	}
	by := "magnum fix --off"
	if p.Surface != "" {
		by += " (" + p.Surface + ")"
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, to, func(u *registry.PRWorkUpdate) {
		u.FixOff(&fixwork.FixOff{Since: e.now().UTC(), By: by})
	}); err != nil {
		return "", err
	}
	if to == registry.PRWorkIdle {
		e.ciUnstarted(ctx, w) // fix_ci.go: the queued CI fix's turn never went out
	}
	e.dropRecreate(ctx, w.ID) // fix_recreate.go: your ask to recreate the copy's databases ends with fix off
	e.event(ctx, w.TaskID, "fix.off", registry.PhaseInfo, workKey(w)+": you took the PR out of the factory's fixes")
	if next {
		e.cycleNotStarted(ctx, w, "you took the PR out of the factory's fixes")
	}
	return e.offAnswer(w, prLabel(p.PRRef)), nil
}

// offAnswer is the answer to your opt-out of the factory's fixes of the PR
// label, whose work was w when you took it out. A loop at work runs on to
// its cycle's boundary (DECISIONS "`magnum fix --off` ends a fix loop at
// work at its next cycle boundary"), so the answer says what still finishes
// and names the stop that ends it now (offLoopWords). A held loop whose
// fixer's ended turn still waits for its settle (settleDue) goes on from
// there as a loop in its local review does. A loop held for you starts no
// cycle and has no re-review to come: the answer says that it is held, and
// where to read what it asks.
func (e *Engine) offAnswer(w registry.PRWork, label string) string {
	phase := w.Phase
	if phase == registry.PRWorkHeld && e.settleDue(w) {
		phase = registry.PRWorkLocalReview
	}
	if still := offLoopWords(phase, label); still != "" {
		return fmt.Sprintf("the factory starts no new fix of %s; the loop at work runs on (%s, cycle %d of %d): %s", label, w.Phase, w.Cycle, w.Cap, still)
	}
	answer := "the factory no longer fixes " + label
	if w.Phase == registry.PRWorkHeld {
		answer += fmt.Sprintf("; its loop is held for you (cycle %d of %d) and starts no cycle: `magnum status %s` says what it asks", w.Cycle, w.Cap, label)
	}
	return answer
}

// offLoopWords say, for a loop at work in phase on the PR label that you
// took out of the factory's fixes, what of its cycle still finishes before
// the loop ends, and the command that stops it now: the stop keeps the
// fixer's commits (keepUnpushed), and comes before the push while the cycle
// has not reached it. "" for a phase in which no loop is at work.
func offLoopWords(phase, label string) string {
	still, before := "", ""
	switch phase {
	case registry.PRWorkFixing:
		still, before = "its fixer's turn, local review, push and re-review still finish", ", before the push,"
	case registry.PRWorkLocalReview:
		still, before = "its local review, push and re-review still finish", ", before the push,"
	case registry.PRWorkPushing:
		still = "its push and re-review still finish"
	case registry.PRWorkReviewing:
		still = "magnum's re-review of its push still finishes"
	default:
		return ""
	}
	return fmt.Sprintf("%s, then it ends; `magnum abort %s` stops it now%s and keeps the fixer's commits", still, label, before)
}

// switchWork is the PR work a switch of your opt-out (p) acts on: the PR's
// row, made when it has none, but for a dry run, which makes none (no row:
// an idle work with no opt-out).
func (e *Engine) switchWork(ctx context.Context, p FixSwitchPayload) (registry.PRWork, error) {
	if !p.DryRun {
		return e.reg.EnsurePRWork(ctx, p.Repo, p.Number)
	}
	w, err := e.reg.PRWorkOf(ctx, p.Repo, p.Number)
	if errors.Is(err, registry.ErrNotFound) {
		return registry.PRWork{Repo: p.Repo, Number: p.Number, Phase: registry.PRWorkIdle}, nil
	}
	return w, err
}

// stopFix stops the fix loop on pr: its fixer parked, its checkout let go,
// its lease released and its work back to idle, with fix.stopped. A fixer
// at work is interrupted first (Runtime.StopFixer: its run abandoned, an
// esc, the wait for it to rest and Park's tries), and only one still at
// work after that refuses the stop; the turn it cut is never settled, since
// the idle work's turn is read by no pass and the next loop's start retires
// it (beginLoop). A queued
// fix is dropped as the engine's `magnum abort` drops its held fix: the
// answer and fix.stopped say what it waited for (queuedWaitOf). A loop
// whose forced re-review may be in magnum's requests table (reReviewAsked:
// in reviewing, or in fixing from its settle's decision on, the wait for
// magnum's answer included) asks magnum to take it back. A held fixer's
// turn that waits for its settle is dropped with it: the answer says so,
// and the turn's record stays in the PR work's folder until the next loop's
// start retires it (beginLoop). In any phase, idle included, a loop record
// that does not read is cleared (loopAside: moved aside, its bytes kept),
// as the engine's abort clears a fix row it cannot read, so the open
// verdict's "`magnum abort` clears it" holds once abort reaches the
// factory's stop (T7c); one that reads is left alone when no loop runs.
// The release of the checkout keeps the fixer's commits on no remote under
// a ref of the main clone: the answer and fix.stopped name each one, with
// the clone, how long the ref stays and the git command that takes it
// (keptClause, fix_kept.go); a stop that kept nothing names no commit.
func (e *Engine) stopFix(ctx context.Context, pr PRRef) (string, error) {
	w, err := e.reg.PRWorkOf(ctx, pr.Repo, pr.Number)
	if errors.Is(err, registry.ErrNotFound) {
		return fmt.Sprintf("no fix loop runs on %s", prLabel(pr)), nil
	}
	if err != nil {
		return "", err
	}
	if w.Phase == registry.PRWorkIdle {
		return e.stopIdle(ctx, w)
	}
	if w.Phase == registry.PRWorkPushing { // fix_held_push.go: the push of a merge held for your y
		if res, ok := e.stopHeldPush(w); ok {
			return res, nil
		}
	}
	var waited queuedWait // read before the stop: what the queued fix waits for
	if w.Phase == registry.PRWorkQueued {
		waited = e.queuedWaitOf(ctx, w)
	}
	if err := e.d.Runtime.StopFixer(ctx, w.ID); err != nil {
		return "", fmt.Errorf("the fixer of %s could not be parked (%w): its loop runs on", prLabel(pr), err)
	}
	e.clearParkDebt(w) // fix_park.go: the park an earlier end owed is made
	settling := w.Phase == registry.PRWorkHeld && e.settleDue(w)
	stay := "" // fix_open_loops.go: the cycle you stopped hands nothing, recorded before the phase moves; a final one stands
	if began := w.Phase != registry.PRWorkQueued || w.Cycle > 1; began {
		stay = othersStay(e.endOpenFixCycles(w, e.loopOf(w).StartedAt, cycleEndStopped))
	}
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkIdle, nil); err != nil {
		return "", err
	}
	e.noteDrainWait(w, "", "") // restart.go: a stopped loop waits on no drain
	cleared := e.clearUnreadLoop(w)
	l := e.loopOf(w)
	asked := reReviewAsked(w, l)
	if asked { // its forced re-review goes too, in line or in its round, from the answer wait on (the reviewer's P3-3, the review's P3-3)
		e.abortReReview(ctx, w, l, "you stopped the loop")
	}
	// A queued first fix never began: it writes no loop record, so the next
	// start begins from what this one would have (R-P3-1 of the review of
	// T4a.3a's fix round: a record here made the next loop skip magnum's
	// imported calls).
	if began := w.Phase != registry.PRWorkQueued || w.Cycle > 1; began {
		l.Ended = "stopped"
		l.closeSpan(e.now().UTC())
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record a stopped loop", "work", w.ID, "err", err)
		}
	}
	switch { // fix_ci.go: a CI fix you stopped, or one whose turn never went out
	case (w.Phase != registry.PRWorkQueued || w.Cycle > 1) && l.CIHead != "" && !l.Unstarted:
		e.ciLoopEnd(ctx, w, l, fixwork.CIOutcomeStopped, "", "")
	default:
		e.ciUnstarted(ctx, w)
	}
	if err := e.reg.ReleasePRWorkLease(ctx, w.ID, w.LeaseHolder); err != nil {
		e.log.Warn("fix lane: release a stopped loop's lease", "work", w.ID, "err", err)
	}
	delete(e.fixRuns, w.ID)
	delete(e.fixNotes, w.ID)
	e.dropCompaction(w.ID)
	e.dropParent(w)                   // fix_parent.go: a merge of the parent off the loop stops with it, quietly
	e.dropQAFix(w)                    // fix_qa.go: a QA fix still queued stops with it
	e.stopFixRound(ctx, w)            // fix_local.go: no local round runs on in a checkout let go
	e.endRetakeSession(ctx, w, false) // retake.go: no walk's server runs on in a checkout let go; the retake walks again later
	kept, released := e.releaseFixKept(ctx, w, "", "its fix loop was stopped")
	e.liftStartTrouble(ctx, w, false) // fix_start_trouble.go: a wait's attention lifts at the loop's end
	held := e.holdAutofix(ctx, w)     // fix_autofix_holds.go: your stop holds autofix off the head
	what := fmt.Sprintf("%s: you stopped its fix loop (%s, cycle %d)", workKey(w), w.Phase, w.Cycle)
	answer := fmt.Sprintf("stopped the fix loop on %s", prLabel(pr))
	if asked {
		what += "; magnum is asked to take back its re-review"
		answer += "; magnum is asked to take back its re-review"
	}
	if w.Phase == registry.PRWorkQueued {
		dropped := "the queued fix is dropped"
		if waited.during != "" {
			dropped = "the fix queued " + waited.during + " is dropped"
		}
		what += ": " + dropped
		answer += ": " + dropped
	}
	if settling {
		what += "; the fixer's ended turn that waited for its settle is dropped"
		answer += ": the fixer's ended turn that waited for its settle is dropped (its record stays in " +
			e.d.Layout.FactoryPRWork(w.Repo, w.Number) + " until a new loop starts on the PR)"
	}
	if !released {
		answer += "; its checkout goes once nothing holds it"
	}
	took := keptClause(kept) // fix_kept.go: the fixer's commits on no remote, and the command that takes them
	if !released && len(kept) == 0 {
		// The release is owed (a pane in the checkout, a claim still running), and the keep is a step of
		// it: nothing is kept yet, and the release that goes through records what it keeps on the PR's work.
		later := fmt.Sprintf(": what its fixer committed and did not push is kept under a ref then, and `magnum status %s` names it", prLabel(pr))
		what, answer = what+"; its checkout goes once nothing holds it"+later, answer+later
	}
	what, answer = what+stay+held+cleared+took, answer+stay+cleared+took // the hold is said in the event, the verdict and the status
	e.event(ctx, w.TaskID, "fix.stopped", registry.PhaseInfo, what)
	return answer, nil
}

// stopIdle is your stop of PR work w that no loop runs on (idle): nothing
// stops, and only a loop record that does not read is cleared
// (clearUnreadLoop), as fix.stopped says; one that reads, or none, is left
// as it is, and the answer is that no fix loop runs. Your ask to recreate
// the fix copy's databases ends with the stop (fix_recreate.go).
func (e *Engine) stopIdle(ctx context.Context, w registry.PRWork) (string, error) {
	none := "no fix loop runs on " + workKey(w)
	e.dropRecreate(ctx, w.ID)
	if _, _, err := e.readLoop(w); err == nil {
		return none, nil
	}
	cleared := e.clearUnreadLoop(w)
	if cleared == "" {
		return "", fmt.Errorf("%s, and its loop record, which does not read, could not be cleared: it stays as it is (the factory's log says "+
			"why); ask again", none)
	}
	e.event(ctx, w.TaskID, "fix.stopped", registry.PhaseInfo, workKey(w)+": no fix loop runs"+cleared)
	return none + cleared, nil
}

// clearUnreadLoop clears PR work w's loop record that does not read
// (loopAside) at your stop, and says so after the stop's words ("; the
// fix loop's unreadable record is cleared: moved aside to <path>"), "" when
// it reads, there is none, or it could not be moved (logged).
func (e *Engine) clearUnreadLoop(w registry.PRWork) string {
	aside, err := e.loopAside(w)
	switch {
	case err != nil:
		e.log.Warn("fix lane: clear an unreadable loop record at a stop", "work", w.ID, "err", err)
		return ""
	case aside == "":
		return ""
	}
	return "; the fix loop's unreadable record is cleared: moved aside to " + aside
}

// fixerRoleOf is the fixer of the PRs of watch w (FactoryFixerFor: the
// watch's fix_identity, else the role's identity, else the poll identity),
// or why it may not start on a PR of repo (owner/name): no fixer role, no
// identity, an identity that is a GitHub App magnum reviews, polls or
// approves as (a review App: the fixer's replies would read as magnum's
// own; config.DedicatedFixApp), which the poll identity of a watch with no
// fix_identity is when it is an App, and a fixer App whose tokens do not
// reach repo (its token_repositories: the mint works and the fixer edits
// and commits as the bot, and then every gh call on the PR and its push
// fail; the engine's prepareFix refuses it so).
func (e *Engine) fixerRoleOf(w *config.Watch, repo string) (config.Role, string) {
	role, ok := e.cfg.FactoryFixerFor(w)
	if !ok {
		return config.Role{}, "no fixer role (" + config.FactoryFixerRole + ") is configured"
	}
	id := e.cfg.IdentityByName(role.Identity)
	_, name, _ := strings.Cut(repo, "/")
	switch {
	case role.Identity == "":
		return config.Role{}, "the fixer has no identity to act as"
	case id == nil:
		return config.Role{}, "the fixer's identity " + role.Identity + " is not declared"
	case id.Kind == "app" && !e.cfg.DedicatedFixApp(role.Identity):
		why := "its fix identity " + role.Identity + " is a GitHub App magnum reviews, polls or approves as, and the fixer would post as magnum"
		if w != nil && w.FixIdentity == "" {
			why = "the watch " + w.Owner + " has no fix_identity, and its poll identity " + role.Identity + " is a GitHub App magnum " +
				"reviews or polls as (a review App), as which the fixer would post as magnum"
		}
		return config.Role{}, why + ": set the watch's fix_identity to a fixer App of its own"
	case id.Kind == "app" && !slices.ContainsFunc(id.TokenRepositories, func(r string) bool { return strings.EqualFold(r, name) }):
		return config.Role{}, fmt.Sprintf("the fixer App %s's tokens do not reach %s: add %s to its token_repositories", id.Name, repo, name)
	}
	return role, ""
}
