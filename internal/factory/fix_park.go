package factory

// The park of the fixer an earlier loop left (DECISIONS "A fix loop's first
// claim parks the fixer an earlier loop left"). A loop's first turn starts
// its fixer fresh, and the fixer an earlier loop of the PR left live in the
// checkout is parked first. That park comes before the loop's first claim:
// the claim's pane guard (paneInPath, with no atWork) refuses any live
// session in the checkout, the PR's own idle fixer included, so a park
// after the claim (StartFixer's) was never reached, and the loop waited for
// its checkout for good. The one park (parkLeft, on the engine's loop
// goroutine) parks the fixer once nobody is at work in it (the runtime's
// ParkLeft: no run in flight, you in none of its panes); somebody at work,
// or a park herdr shows busy, is a wait of the loop's, tried again at the
// next tick, never its failure.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/textx"
)

// leftPark is what parkLeft did with the fixer an earlier loop left:
// parked, its sessions parked now; renewed, its pane acted as another
// identity than the loop's (fix.pane_renewed); and, when it could not be
// parked now, why the loop waits (wait: its kind, fixwork.StartWait*;
// words: the wait in the event's words).
type leftPark struct {
	parked, renewed bool
	wait, words     string
}

// parkLeft parks the fixer PR work w's earlier loop left (runtime ParkLeft),
// for role with env (the identity the new loop's pane acts as; a zero role
// for none): nobody at work in it and herdr not busy, its sessions are
// parked; a fixer at work, you in its pane, a park herdr refuses as busy,
// or a park that fails otherwise is a wait (leftPark.wait), tried again at
// the next tick. A PR with no live fixer parks nothing.
func (e *Engine) parkLeft(ctx context.Context, w registry.PRWork, role config.Role, env map[string]string) leftPark {
	got, err := e.d.Runtime.ParkLeft(ctx, runtime.FixerLeft{Work: w.ID, Key: workKey(w), Role: role, Env: env})
	switch {
	case errors.Is(err, agents.ErrBusy):
		return leftPark{wait: startWaitEarlierFixer, words: "the fixer an earlier loop left is busy (" + textx.Clip(err.Error(), 200) + ")"}
	case err != nil:
		return leftPark{wait: startWaitEarlierFixer, words: "the fixer an earlier loop left could not be parked (" + textx.Clip(err.Error(), 200) + ")"}
	case got.You:
		return leftPark{wait: startWaitYourPane, words: fmt.Sprintf("you are in the %s pane of the fixer an earlier loop left", got.AtWork)}
	case got.AtWork != "":
		return leftPark{wait: startWaitEarlierFixer, words: fmt.Sprintf("the %s an earlier loop left still works in its checkout", got.AtWork)}
	}
	return leftPark{parked: got.Parked, renewed: got.Renewed}
}

// The kinds of wait of a loop that has not started (its first turn not out).
const (
	startWaitEarlierFixer = "earlier_fixer"
	startWaitYourPane     = "your_pane"
)

// leftFirst parks, before the first claim of PR work w's loop (its first
// cycle, no claim of it held or running, and none waiting out its backoff),
// the fixer an earlier loop left (parkLeft), for run's role: the claim's
// pane guard refuses it otherwise. A fixer of another identity is said once
// (fix.pane_renewed), at the park. false when the loop waits: nobody may
// claim the checkout while the earlier fixer is at work in it.
func (e *Engine) leftFirst(ctx context.Context, w registry.PRWork, run *fixRun) bool {
	if w.Cycle > 1 || !e.fixClaimDue(w) {
		return true
	}
	p := e.parkLeft(ctx, w, run.role, e.fixerEnv(run, FixCheckout{}))
	if p.wait != "" {
		e.fixNote(ctx, w, "park: "+p.wait, "the fix waits to start: "+p.words+"; the factory parks it once nobody is at work in it")
		e.startWait(ctx, w, p.wait) // fix_starting.go
		return false
	}
	e.clearParkDebt(w) // the park an earlier loop's end owed is paid, never twice
	if p.renewed {
		e.paneRenewed(ctx, w, run)
	}
	return true
}

// fixClaimDue says whether PR work w's next claimFix would begin a claim:
// it holds no checkout for its cycle, no claim of it runs or waits to be
// taken, and no claim's wait holds it back (claimBackoff).
func (e *Engine) fixClaimDue(w registry.PRWork) bool {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	if h, ok := e.fixHeld[w.ID]; ok && h.cycle == w.Cycle {
		return false
	}
	if e.fixClaims[w.ID] != nil {
		return false
	}
	wait := e.fixWaits[w.ID]
	return wait == nil || !e.now().Before(wait.next)
}

// parkDebt is the park of the fixer a loop's end could not park (its run
// still at work, you in its pane, herdr busy), which the loop's record owes
// (fixLoop.ParkOwed) until it is paid: since when, and why it waited.
type parkDebt struct {
	Since time.Time `json:"since"`
	Why   string    `json:"why"`
}

// owePark records in loop l of PR work w, which ends, the park of its fixer
// that waits (p), as a debt the lane pays once nobody is at work in the
// fixer (payFixParks): the record a restart reads, and the engine's index
// of the debts. A park that went through owes nothing.
func (e *Engine) owePark(ctx context.Context, w registry.PRWork, l *fixLoop, p leftPark) {
	if p.wait == "" {
		l.ParkOwed = nil
		return
	}
	l.ParkOwed = &parkDebt{Since: e.now().UTC(), Why: p.words}
	e.fixParkOwed[w.ID] = true
	e.event(ctx, w.TaskID, "fix.park_owed", registry.PhaseInfo, fmt.Sprintf("%s: its fixer could not be parked at the loop's end (%s): "+
		"the factory parks it, and lets its checkout go, once nobody is at work in it", workKey(w), p.words))
}

// clearParkDebt clears the park PR work w's loop record owes, once a park
// of the fixer went through or found none live (leftFirst, stopFix,
// payFixParks): it is never paid twice. A record that cannot be read or
// written keeps it (logged), and the next park clears it.
func (e *Engine) clearParkDebt(w registry.PRWork) {
	delete(e.fixParkOwed, w.ID)
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || l.ParkOwed == nil {
		return
	}
	l.ParkOwed = nil
	if err := e.writeLoop(w, l); err != nil {
		e.fixParkOwed[w.ID] = true
		e.log.Warn("fix lane: clear a fixer's park the loop owed", "work", w.ID, "err", err)
	}
}

// payFixParks pays the parks the PR works' loop records owe: each tick,
// with the key off too, the fixer a loop's end could not park is parked
// once nobody is at work in it (parkLeft, the one park), and the checkout
// that end let go is released then, as the end intended, while the work is
// idle or held. A work at work again is its first claim's to park
// (leftFirst), and its checkout stays the PR's: a queued work's park is
// paid with no release. The engine's index of the debts is filled from the
// records once after a start (scanFixParks), so a restart keeps them.
func (e *Engine) payFixParks(ctx context.Context) {
	if !e.fixParkScanned {
		e.scanFixParks(ctx)
	}
	for _, id := range slices.Sorted(maps.Keys(e.fixParkOwed)) {
		w, err := e.reg.PRWorkByID(ctx, id)
		if errors.Is(err, registry.ErrNotFound) {
			delete(e.fixParkOwed, id)
			continue
		}
		if err != nil {
			e.log.Warn("fix lane: read a work whose loop owes a park", "work", id, "err", err)
			continue
		}
		switch w.Phase {
		case registry.PRWorkIdle, registry.PRWorkHeld, registry.PRWorkQueued:
		default:
			continue // at work: its first claim parks the fixer (leftFirst)
		}
		if l, ok, err := e.readLoop(w); err == nil && (!ok || l.ParkOwed == nil) {
			delete(e.fixParkOwed, id)
			continue
		}
		if p := e.parkLeft(ctx, w, config.Role{}, nil); p.wait != "" {
			continue
		}
		e.clearParkDebt(w)
		released := ""
		if w.Phase != registry.PRWorkQueued && !e.retakeHoldsCopy(w) && e.releaseFix(ctx, w, "", "its fix loop ended") {
			released = ", and its checkout let go"
		}
		e.event(ctx, w.TaskID, "fix.park_paid", registry.PhaseInfo, fmt.Sprintf("%s: the fixer its loop's end could not park is parked now%s",
			workKey(w), released))
	}
}

// scanFixParks fills the engine's index of the parks the loop records owe
// from the records of the works that may owe one (idle, held, queued), once
// after a start; a tick whose read fails scans again at the next.
func (e *Engine) scanFixParks(ctx context.Context) {
	ws, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkHeld, registry.PRWorkQueued)
	if err != nil {
		e.log.Warn("fix lane: read the works whose loops may owe a park", "err", err)
		return
	}
	for _, w := range ws {
		if l, ok, err := e.readLoop(w); err == nil && ok && l.ParkOwed != nil {
			e.fixParkOwed[w.ID] = true
		}
	}
	e.fixParkScanned = true
}
