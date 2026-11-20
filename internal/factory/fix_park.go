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
		return false
	}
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
