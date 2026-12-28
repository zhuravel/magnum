package factory

// The look's start of a fix loop (DECISIONS "The look's starts"; the port
// of the engine's openStart, slotWait and fix_beside.go's start). On a
// verdict of fixing on work, with [factory] fix on, the look queues the
// loop's first cycle at the PR's head as fixQueue does, asked by autofix
// (lookQueue): beside your calls (the fixer's decision calls alone, each in
// another reviewer's thread, which you did not decide), the loop marks
// their threads waiting and carries the calls to its end. What the start
// carries beyond the pr_work row (who asked, the look's, the keys its fixer
// leaves alone, the calls it carries, the other reviewers' items as its
// whole work) is written to ask.json in the PR work's folder before the
// queue moves (fixAsk), and the start reads it. The queued fix starts only
// while its work stands: at its start it decides the verdict again from the
// look's last whole read, its own queued fix left out, with no GitHub read
// (lookStands), and leaves the queue unstarted otherwise. A look's start
// counts toward autofix_max_loops once its fixer's turn went out
// (Ledger.Starts, at the loop's start; turnStarted), but for a start on a
// conflict with the base alone that the cap left free (fixAsk's Free,
// fixwork.FreeConflict), which records its head (Ledger.ConflictLoop): one
// such loop a head. The look's CI fix
// (fix_open_ci.go) goes through lookQueue too, in CI mode (fixAsk's Mode
// and CIChecks): its record first (noteCIFixStart, by autofix), and at its
// start the same decision again, from the stored records alone, dropped
// when a read is due there (the check of a run magnum named against the
// head's runs among them), which the next look makes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fixAskFile holds, in a PR work's folder, what a queued loop's first cycle
// was asked for beyond the pr_work row (fixAsk).
const fixAskFile = "ask.json"

// fixAsk is ask.json: the head the fix was queued at and when; who asked it
// (By: engine.AutofixBy for autofix's, the look's and autofix = "own"'s;
// "" for yours); whether the look queued it (Look: its start decides the
// verdict again, lookStands); whether its whole work is the other
// reviewers' items on a review of magnum's that found nothing (Others: the
// fixer answers them alone); the keys of the items its fixer leaves alone
// (Waits) and the calls it carries to its end (Carried), which its loop's
// record takes at its start (beginLoop; a CI fix's loop takes the look's
// waits in place of the ledger's last read's); the mode and failed checks
// of a CI fix the look starts (Mode, CIChecks: the CI record's start,
// written before the queue, is what makes the queued cycle a CI fix,
// queuedCIFix); and whether the fix is on a head no review of magnum's
// stands at, in a manual repository (NoReview: its loop has no review and
// asks no re-review, fix_manual.go); and whether the look's start is on a
// conflict with the base alone that the day's cap left free (Free,
// fixwork.FreeConflict: its loop counts no start of the day, and records
// the head instead). It stands for the PR work's queued first cycle at its
// head alone (queuedAsk), and another ask, of yours or of a CI fix or a
// merge, replaces it.
type fixAsk struct {
	Head     string             `json:"head"`
	At       time.Time          `json:"at"`
	By       string             `json:"by,omitempty"`
	Look     bool               `json:"look,omitempty"`
	Others   bool               `json:"others,omitempty"`
	Waits    []string           `json:"waits,omitempty"`
	Carried  []fixwork.FixCarry `json:"carried,omitempty"`
	Mode     string             `json:"mode,omitempty"`
	CIChecks []string           `json:"ci_checks,omitempty"`
	NoReview bool               `json:"no_review,omitempty"`
	Free     bool               `json:"free,omitempty"`
	// Polish are the threads of the optional findings judged worth a fix
	// that the look's start is on (verdicts.go), its review leaving no other
	// work.
	Polish []int64 `json:"polish,omitempty"`
}

// askPath is ask.json of PR work w.
func (e *Engine) askPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), fixAskFile)
}

// queuedAsk is what PR work w's loop's first cycle was asked for (ok false:
// nothing beyond its row: a fix of yours on magnum's findings, or a next
// cycle), at w's head.
func (e *Engine) queuedAsk(w registry.PRWork) (fixAsk, bool) {
	if w.Cycle > 1 {
		return fixAsk{}, false
	}
	b, err := os.ReadFile(e.askPath(w))
	if err != nil {
		return fixAsk{}, false
	}
	var a fixAsk
	if json.Unmarshal(b, &a) != nil || a.Head == "" || !e.sameHead(w, a.Head, w.Head) {
		return fixAsk{}, false
	}
	return a, true
}

// writeAsk records a for PR work w's queued fix.
func (e *Engine) writeAsk(w registry.PRWork, a fixAsk) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.askPath(w)), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.askPath(w), b, 0o600)
}

// noteAsk records the ask of your fix of PR work w at head (fixQueue): one
// whose whole work is the other reviewers' items (others), or one on a head
// no review of magnum's stands at in a manual repository (noReview, with
// the items or the merge alone: fix_manual.go), or drops the ask a fix of
// the look's or of autofix's left (a fix of magnum's findings needs none):
// the fix is yours now.
func (e *Engine) noteAsk(w registry.PRWork, head string, others, noReview bool) error {
	if !others && !noReview {
		e.dropAsk(w)
		return nil
	}
	return e.writeAsk(w, fixAsk{Head: head, At: e.now().UTC(), Others: others, NoReview: noReview})
}

// dropAsk removes PR work w's ask: another ask replaced it, or its loop's
// first turn went out.
func (e *Engine) dropAsk(w registry.PRWork) {
	if err := os.Remove(e.askPath(w)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.log.Warn("fix lane: drop a queued fix's ask", "work", w.ID, "err", err)
	}
}

// autofixQueued reports whether PR work w's queued first cycle is
// autofix's (its ask's, or the held fix magnum's autofix left at the
// switch): nobody asked it.
func (e *Engine) autofixQueued(w registry.PRWork) bool {
	if w.Cycle > 1 {
		return false
	}
	if a, ok := e.queuedAsk(w); ok {
		return a.By == engine.AutofixBy
	}
	held, err := e.queuedHeld(w)
	return err == nil && held != nil && held.By == engine.AutofixBy
}

// launchHold is what holds the start of PR work w's queued fix (mayLaunch:
// a drain, a hold of the machine, the factory's pause), ok when nothing
// does. The pause holds what starts by itself, never a fix you asked: a
// first cycle autofix did not queue starts under it, as the engine's `f`
// does under `magnum pause` (its loop's next cycles, and its cycles' local
// rounds, wait for the pause as before). A service of the machine that w's
// repository needs and that is down holds it too, your fix included
// (services.go), and so does one whose answer is unknown (a start, or an
// answer too old), as held ("waits for the first check of MySQL on …") until
// its probe answers; a fix of a repository that needs none of the services
// down starts as before.
func (e *Engine) launchHold(ctx context.Context, w registry.PRWork) (who, what string, ok bool) {
	who, what, ok = e.mayLaunch()
	if !ok && who == HoldPause && w.Cycle <= 1 && !e.autofixQueued(w) {
		who, what, ok = "", "", true
	}
	if h := e.serviceHoldOf(ctx, w.Repo); ok && h != nil {
		if h.Unchecked { // its check first: the factory holds new fixers for now (fixwork.StartWaitHold), no service is down
			return waitHeld, h.Reason, false
		}
		hw := serviceWait(*h, e.now())
		return hw.who, hw.what, false
	}
	return who, what, ok
}

// lookStart queues the loop the verdict decided on the step's work, last in
// the step after NoteWaited and LoopWaits (the engine's openStart's switch at
// the end of lookOpen), with [factory] fix on: a CI fix in CI mode, with the
// failed required entries it fixes and the step's waits (its next cycles, on
// the re-review's findings, read the other reviewers and leave alone what
// the look leaves you); beside your calls, the calls' threads marked
// waiting (fixwork.CallKeys in its Waits) and the calls carried to its end
// (the step's beside: besideCarry); else with the step's waits. It only
// queues: it makes no Actions call and mints nothing in the step, so the
// step's batch released before it (endActs) is the same as one released at
// the step's end (T4d.2's merge).
func (e *Engine) lookStart(ctx context.Context, s *lookStep) {
	if !e.cfg.Factory.Fixes() || s.v.Verdict != fixwork.OpenFixing || len(s.work) == 0 {
		return
	}
	switch {
	case s.ciWork(): // fix_open_ci.go: the record first, in lookQueue; its next cycles leave alone what waits for you
		s.v = e.lookQueue(ctx, s, fixAsk{Waits: s.waits, Mode: fixwork.FixModeCI, CIChecks: fixwork.CIEntries(s.f.CI.FailedRuns)})
	// the fixer's calls, and what the look raised, wait beside the loop, which leaves their threads alone and carries the calls to its end
	case s.f.Attention != "" && (len(s.f.Calls) > 0 || s.f.RaiseAside):
		s.v = e.lookQueue(ctx, s, fixAsk{Waits: slices.Concat(s.waits, fixwork.CallKeys(s.f.Calls)), Carried: s.beside})
	case s.f.Attention != "" && len(s.f.Left) > 0: // fix_open_left.go: what a held loop left waits beside the loop, which carries it to its end
		s.v = e.lookQueue(ctx, s, fixAsk{Waits: s.waits, Carried: s.f.Left})
	default:
		s.v = e.lookQueue(ctx, s, fixAsk{Waits: s.waits})
	}
}

// lookQueue queues the loop the step's verdict decided, with ask (the port
// of the engine's openStart): a start the fix lane refused as nothing to
// fix needs you (kind loop, its reason fixwork.ReasonRefused, as the
// engine's openStart's) and is not tried again until the PR changes
// (Refused); any other refusal waits with its words and is asked again
// openReadRetry later (WaitAt, WaitWhy), one that only your move clears for
// want of a fixer said as such (NoFixer, WaitNoFixer: no fixer role its watch
// resolves, or its kind off the PR). magnum's row of the PR is read again right before the
// queue: a PR whose state, mute, reviewed head or read fingerprint moved
// since the look began waits for the next look. A review of magnum's that
// found nothing, and in a manual repository a head no review of magnum's
// stands at (NoReview: fix_manual.go), starts on the other reviewers' items
// that wait for an answer, else on the conflict the look's last check
// recorded (lookAlone: the engine's othersWaiting, no fetch), but a CI fix
// (ask's Mode ci) on the failed CI alone. The ask is recorded before the
// queue moves, and a CI fix's record after it (noteCIFixStart, by autofix: a CI fix whose
// record cannot be written is not queued, and one whose queue fails is
// recorded unstarted); the queue's own wait (queuedWaitOf, with this
// tick's earlier queues under fix_max_active) is the verdict's, in its
// words.
func (e *Engine) lookQueue(ctx context.Context, s *lookStep, ask fixAsk) fixwork.OpenVerdict {
	v, l, pr, now := s.v, &s.l, s.f.PR, s.f.Now
	ref := PRRef{Repo: s.c.in.w.Repo, Number: s.c.in.w.Number}
	if stands, ok := s.startStands(); ok { // fix_compare.go: a refusal at the same fingerprint, or a wait of openReadRetry
		return stands
	}
	refused := func(why string) fixwork.OpenVerdict {
		v.Verdict, v.Why = fixwork.OpenWaits, textx.Clip(oneLine(why), 300)
		l.WaitAt, l.WaitWhy, l.WaitNoFixer = now, v.Why, v.NoFixer
		e.log.Info("fix lane: the look: no fix loop queued", "pr", prLabel(ref), "why", v.Why)
		return v
	}
	switch cur, err := e.d.Fixes.FixLook(ctx, ref); {
	case err != nil:
		v.Verdict, v.Why = fixwork.OpenWaits, "the PR's row could not be read again before the start; the next look tries again"
		return v
	case !cur.Found || lookMoved(pr, cur.PR, s.fp):
		v.Verdict, v.Why = fixwork.OpenWaits, "the PR changed during the look; the next look decides on it"
		return v
	}
	w, err := e.fixWorkAskable(ctx, ref) // magnum's owner row now, the import, the fixer, your opt-out, no loop at work, a held merge
	l.WaitNoFixer, v.NoFixer = false, false
	if err != nil {
		c := fixRefusalClass(err) // no fixer can start on it, whenever the look asks again
		v.NoFixer = c == fixRefusedLaneOff || c == fixRefusedKindOff
		return refused(err.Error())
	}
	ask.Head, ask.At, ask.By, ask.Look = pr.HeadSHA, now.UTC(), engine.AutofixBy, true
	ci := ask.Mode == fixwork.FixModeCI // fix_open_ci.go: a CI fix fixes the failed CI alone, on a review that found nothing
	// a start on a conflict with the base alone, by the verdict's own test: the day's cap left it free (once a head)
	ask.Free = !ci && fixwork.FreeConflict(s.f, s.work, s.needs)
	// fix_manual.go: in a manual repository a head no review of magnum's stands at starts on the others alone, with no review
	ask.NoReview = !ci && s.f.Sum == nil && s.f.Manual
	if !ci {
		ask.Polish = fixwork.PolishRoots(s.work)
	}
	var conflict *fixwork.Conflict
	if sum := s.f.Sum; ask.NoReview || !ci && len(ask.Polish) == 0 && sum != nil && !fixwork.ReviewWork(*sum, fixwork.P3Calls{}, s.f.Described) { // magnum's review found nothing
		others, c, err := e.lookAlone(ctx, s, w, ask.Waits)
		var nothing nothingToFix
		switch {
		case errors.As(err, &nothing) && !nothing.unchecked:
			e.log.Warn("fix lane: the look found work that the fix lane refuses", "pr", prLabel(ref), "why", err.Error())
			l.Refused, l.RefusedWhy = s.fp, textx.Clip(oneLine(err.Error()), 300)
			v.Verdict, v.Why = fixwork.OpenNeedsYou, l.RefusedWhy
			v.Needs = append(v.Needs, fixwork.OpenNeed{Kind: "loop", Reason: fixwork.ReasonRefused, URL: pr.URL})
			return v
		case err != nil:
			return refused(err.Error())
		}
		ask.Others, conflict = others, c
	}
	if err := e.writeAsk(w, ask); err != nil {
		return refused("the start could not be recorded before the queue (" + err.Error() + "); the next look tries again")
	}
	if err := e.noteConflictAsk(w, FixPR{Head: pr.HeadSHA}, conflict); err != nil {
		return refused("the start's conflict could not be recorded before the queue (" + err.Error() + "); the next look tries again")
	}
	// fix_ci.go: the CI fix is recorded before it is queued, so the cap of 3 holds across a restart; one whose record
	// cannot be written does not start
	if ci {
		if err := e.noteCIFixStart(ctx, &w, pr.HeadSHA, ask.CIChecks, engine.AutofixBy); err != nil {
			e.dropAsk(w)
			return refused("the CI fix could not be recorded before its start (" + err.Error() + "); the next look tries again")
		}
	}
	cycles := e.fixCap(w.Repo)
	e.dropMergeAsk(w) // fix_parent_request.go: a merge asked before, which ended, is no part of this fix
	if err := e.reg.UpdatePRWork(ctx, w.ID, []string{w.Phase}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("head", pr.HeadSHA)
		u.Set("cycle", 1)
		u.Set("cap", cycles)
	}); err != nil {
		if ci { // no fixer ran: the CI fix does not count
			e.noteCIFixOutcome(ctx, w.ID, pr.HeadSHA, fixwork.CIOutcomeUnstarted, "", "")
		}
		return refused("the fix could not be queued (" + err.Error() + "); the next look tries again")
	}
	delete(e.fixNotes, w.ID)
	l.Refused, l.RefusedWhy, l.WaitAt, l.WaitWhy, l.WaitNoFixer = "", "", time.Time{}, "", false
	msg := "autofix starts a fix loop on " + fixwork.WorkWords(s.work)
	if len(ask.Carried) > 0 && len(s.f.Left) > 0 { // fix_open_left.go: beside what a held loop left
		msg += "; " + fixwork.LeftWords(s.f.Left)
	}
	if ci {
		msg = "autofix " + v.Why // "autofix starts a CI fix of required check Completion at a1b2c3d (CI fix 1 of 3)"
	}
	e.event(ctx, w.TaskID, "autofix.open", registry.PhaseInfo, workKey(w)+": "+msg)
	w.Phase = registry.PRWorkQueued
	if wt := e.lookQueuedWait(ctx, w); wt.after != "" { // what the queue waits for is the verdict's wait
		v.Verdict, v.Why = fixwork.OpenWaits, "a fix is queued: it starts "+wt.after+" ("+wt.why+")"
	}
	e.lookQueued++
	return v
}

// noteLookStart counts a start of the look's on PR work w toward
// autofix_max_loops, once its loop's first turn went out (turnStarted), at
// the loop's own start (at): the ledger's Starts, a memory of the
// factory's work (worked_at). A start on a conflict with the base alone that
// the day's cap left free (free: the head it was queued at) counts none: it
// records that head as the ledger's ConflictLoop, which frees no second
// such loop at the head (fixwork.FreeConflict). A queued start that never
// got its turn out counts nothing, as the engine's loop that found no slot
// did not.
func (e *Engine) noteLookStart(ctx context.Context, w registry.PRWork, at time.Time, free string) {
	cur, err := e.reg.PRWorkByID(ctx, w.ID)
	if err == nil {
		l := cur.Ledger
		if free != "" {
			l.ConflictLoop = free
		} else {
			l.Starts = append(l.Starts, at)
		}
		err = e.reg.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
			u.Ledger(l)
			u.Worked()
		})
	}
	if err != nil {
		e.log.Warn("fix lane: count the look's start", "work", w.ID, "err", err)
	}
}

// lookMoved reports whether magnum's row of a PR moved from pr, as the look
// read it at the read fingerprint fp, to cur, read again before the start:
// its state, its mute, its reviewed head or its fingerprint.
func lookMoved(pr, cur store.PR, fp string) bool {
	return cur.State != pr.State || cur.Muted != pr.Muted || store.Deref(cur.ReviewedSHA) != store.Deref(pr.ReviewedSHA) || openPrint(cur) != fp
}

// lookQueuedWait is what PR work w's fix the look just queued waits for
// (queuedWaitOf), with the fixes the look queued earlier in this tick
// counted at work under fix_max_active: startFixes starts them first, and
// the look starts no more loops in a tick than fix_max_active lets run.
func (e *Engine) lookQueuedWait(ctx context.Context, w registry.PRWork) queuedWait {
	if wt := e.queuedWaitOf(ctx, w); wt.after != "" {
		return wt
	}
	if e.lookQueued == 0 {
		return queuedWait{}
	}
	if active, limit := e.fixAtWork(ctx)+e.lookQueued, max(e.cfg.Factory.FixMaxActive, 1); active >= limit {
		return queuedWait{during: "while it waited for a free loop", after: fmt.Sprintf("when one of %d fix loops is free", limit),
			why: fmt.Sprintf("%d of [factory] fix_max_active = %d are at work or start first", active, limit)}
	}
	return queuedWait{}
}

// lookStands decides the verdict of PR work w's queued fix the look queued
// again at its start (item 2 of T4d.2's brief; F1's re-check, for the
// look): from the look's last whole read (the ledger's), with the queued
// fix left out (the work as if idle, and a CI fix's own start left out of
// the CI record, as ciStartRefusal's withoutQueued leaves it out: else rule
// 11 would see a CI fix tried at the head) and no GitHub read, no fetch and
// no act (magnum's answer to the look's raise or lift is the next look's to
// read: lookFacts; the base's CI and the failed jobs are not read either:
// lookCIBase and lookCIRead read nothing on the decision again), on a copy
// of w's ledger, as the look's step works on one (lookOpenPR), so its prune
// and seed change nothing of the w its caller goes on with. The fix starts
// only while that verdict still says fixing at w's head on the work it was
// queued for: a loop's work for a loop, the CI item for the CI fix (B1 of
// T4d.4's brief check), the read of why the checks failed standing at the
// head. Else it is dropped, with that verdict's words: a read that is due
// at the start (the base's CI, the failed jobs; another failed set makes
// the base's read due, as its record is keyed by the failed set) is not
// made there, the verdict waits for it, and the next look reads it and
// queues again. So is the check of a standing read of a run magnum named
// against the head's runs, once it is due (ciRunCheckDue, which ciRunMoved
// shares: a settle_quiet since the read or its last check; P2-1 of T4d.4's
// review): the fix is dropped, and the next look checks the runs (a re-run
// by hand that passed takes the failure back, one that failed again is
// read) and queues again, one tick later. A read of magnum's registry that
// fails is tried again.
func (e *Engine) lookStands(ctx context.Context, w registry.PRWork) startRefusal {
	watch := e.cfg.WatchFor(w.Repo)
	if watch == nil || e.cfg.AutofixFor(watch) != config.AutofixOpen {
		return startRefusal{why: "the look's queued fix is dropped: its watch's autofix is no longer \"open\"", dropped: true}
	}
	look, err := e.d.Fixes.FixLook(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	switch {
	case err != nil:
		return startRefusal{why: "magnum's registry cannot read the PR (" + err.Error() + ")", retry: true}
	case !look.Found || !look.HasOwner || !look.Owner.Factory() || look.PR.GHState != store.GHOpen:
		return startRefusal{why: "the look's queued fix is dropped: the factory no longer fixes the PR, or GitHub closed it", dropped: true}
	}
	idle := w
	idle.Phase = registry.PRWorkIdle // its own queued fix left out
	_, ci := e.queuedCIFix(w)
	if ci { // fix_ci.go: its own CI start left out of the CI record (M1 of T4b's fix round)
		idle = withoutQueued(idle)
	}
	c := openCand{in: e.lookInputOf(idle), watch: watch, look: look}
	s := &lookStep{c: &c, l: factoryLedger(idle.Ledger), again: true} // its prune changes the copy alone: it writes nothing
	reads := openReadsPerTick                                         // no read of GitHub
	e.lookFacts(ctx, s, e.lookPassOf(ctx, []string{watch.Owner}, e.now()), &reads)
	s.pruneStarts()
	e.lookDecide(s)
	switch {
	case s.v.Verdict != fixwork.OpenFixing || len(s.work) == 0 || s.ciWork() != ci || !e.sameHead(w, s.v.Head, w.Head):
		return startRefusal{why: "the look's queued fix is dropped: the look says " + s.v.Verdict + ": " + s.v.Why, dropped: true}
	case ci && (s.f.CIFix.Read.Head == "" || s.f.CIFix.Read.File == ""):
		return startRefusal{why: "the look's queued CI fix is dropped: why the CI at " + textx.ShortSHA(look.PR.HeadSHA) + " failed is not read; " +
			"the next look reads it", dropped: true}
	case ci && ciRunCheckDue(s.f): // fix_ci_read.go: the check of the head's runs is the next look's (P2-1 of T4d.4's review)
		return startRefusal{why: "the look's queued CI fix is dropped: the run magnum named at " + textx.ShortSHA(look.PR.HeadSHA) +
			" is checked against the head's runs first; the next look checks it", dropped: true}
	}
	return startRefusal{}
}
