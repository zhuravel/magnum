package factory

// A fix loop that has not sent its first turn waits to start (DECISIONS "A
// fix loop that has not sent its first turn says it waits to start"). Its
// phase is fixing from its start on (startFix), so it holds its lease and
// magnum's rounds on the PR, as its claim can go through at any tick; but
// no fixer works, and every reader says so in one word
// (fixwork.StartingWord, "starting"), with why, from the loop record's
// unstarted (set at beginLoop, cleared by its first turn: turnStarted) and
// start_wait, which startWait keeps. Under a held drain, such a loop whose
// claim runs no goroutine waits on the drain itself (DrainWait, restart.go,
// pausedTurn's rule): whatever wait its claim met last, the drain holds its
// next claim and its fixer's start back, and it holds no agent, so
// `magnum factory install --drain` does not wait for it. A loop whose claim
// runs is work a restart would cut (goClaim's beginWork) and holds the
// drain.

import (
	"context"
	"errors"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// startDrainWhat is what waits on the drain for a loop that waits to start
// (DrainWait.What).
const startDrainWhat = "the fix loop's start"

// startWait records why PR work w's loop, which has not sent its first turn
// (its record's Unstarted), waits to start (why: fixwork.StartWait*): its
// record's StartWait, written when it changes, and, under a held drain with
// no claim of it running, its wait on the drain (noteDrainWait), named no
// longer once the drain lifts or its claim runs; past the fixer's time
// limit since the loop's start, the loop says once that it cannot start
// (startWaitTooLong). A loop that started, a next cycle, and a record that
// does not read record nothing.
func (e *Engine) startWait(ctx context.Context, w registry.PRWork, why string) {
	if w.Cycle > 1 {
		return
	}
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || !l.Unstarted {
		return
	}
	waits := ""
	if e.drainsHeld() && !e.fixClaimRuns(w.ID) {
		waits = startDrainWhat
	}
	e.noteDrainWait(w, registry.PRWorkFixing, waits)
	if l.StartWait != why {
		l.StartWait = why
		if err := e.writeLoop(w, l); err != nil {
			e.log.Warn("fix lane: record why a loop waits to start", "work", w.ID, "err", err)
		}
	}
	e.startWaitTooLong(ctx, w, l, why) // fix_start_trouble.go: past the fixer's time limit, it says so once
}

// claimWaitKind is why a loop's claim that returned err, a held error,
// waits (fixwork.StartWait*): a tool the claim runs is not on the daemon's
// PATH while a read of the login shell's PATH is due again (the claim's
// wait for it, toolPending, or a retry's run after it), its repository has
// no clone yet (its claim clones it, or waits for another clone step's
// clone, or a retry's run after that wait: fix_clone.go), its claim
// prepares the checkout (a first claim's run), its checkout is not free (no
// checkout free, a guard's hold, a pane in it, or a retry's run after one
// of those), a service of the machine its checkout needs is down
// (services.go), or a hold of the factory's holds the claim (the drain, the
// Mac's memory, a pause, a service of the machine whose answer is unknown:
// no service is down that the words could name). A claim the engine still
// keeps (fixClaims) is the one err is the wait of (fixPreparing), whether
// its goroutine runs or ended since (the next call takes its result), so it
// is read alike: a retry's claim that answers at once, before this read,
// still waits for what the claim before it waited on.
func (e *Engine) claimWaitKind(w registry.PRWork, err error) string {
	e.claimMu.Lock()
	run, wait := e.fixClaims[w.ID], e.fixWaits[w.ID]
	claiming := run != nil
	retry := claiming && run.waitWhat != ""
	shellPATH := claiming && run.waitShellPATH || !claiming && wait != nil && wait.shellPATH && errors.Is(err, wait.err)
	clone := claiming && (run.waitClone || run.cloning.Load() != nil)
	e.claimMu.Unlock()
	if nc, ok := errors.AsType[noCopy](err); ok && nc.clone != nil && !claiming {
		clone = true
	}
	h, ok := errors.AsType[heldError](err)
	switch {
	case ok && h.who == waitService: // services.go: a service of the machine its checkout needs is down
		return fixwork.StartWaitService
	case shellPATH:
		return fixwork.StartWaitShellPATH
	case clone:
		return fixwork.StartWaitClone
	case claiming && !retry:
		return fixwork.StartWaitPreparing
	case retry || errors.Is(err, ErrNoCopy) || ok && h.who == waitCopy:
		return fixwork.StartWaitCheckout
	}
	return fixwork.StartWaitHold
}

// fixClaimRuns reports whether a claim of PR work id runs now.
func (e *Engine) fixClaimRuns(id int64) bool {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	run := e.fixClaims[id]
	return run != nil && !run.ended()
}
