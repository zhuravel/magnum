package factory

import (
	"context"
	"time"

	"github.com/zhuravel/magnum/internal/slots"
)

// pruneSaves removes the saves of the factory's checkouts past
// slots.SaveKeep: its tasks' copies' (FactoryTaskSaves) and its PRs' fix
// checkouts' (FactoryPRWorkSaves), every folder of them
// (slots.PruneSaves over the layout's FactorySaveFolders), at most once
// per pruneEvery. A folder that saves again prunes its own saves at that
// save too.
func (e *Engine) pruneSaves(now time.Time) {
	if !e.d.Layout.Valid() || !e.savesPruned.IsZero() && now.Sub(e.savesPruned) < pruneEvery {
		return
	}
	e.savesPruned = now
	n, err := slots.PruneSaves(e.d.Layout.FactorySaveFolders(), now)
	if err != nil {
		e.log.Warn("prune the checkouts' saves", "err", err)
	}
	if n > 0 {
		e.log.Info("pruned the checkouts' saves", "saves", n, "keep", slots.SaveKeep.String())
	}
}

// deliveryPruner is a runtime whose agents store keeps delivery records
// (runtime.Runtime.PruneDeliveries).
type deliveryPruner interface {
	PruneDeliveries(ctx context.Context, keep time.Duration) (int64, error)
}

// pruneDeliveries prunes the settled delivery records of the factory's
// agents store as magnum's daemon prunes its registry's: those created more
// than [daemon] keep_events ago (default 30 days), at most once per
// pruneEvery. The open ones stay, and so do the store's events, which the
// factory never pruned.
func (e *Engine) pruneDeliveries(ctx context.Context, now time.Time) {
	p, ok := e.d.Runtime.(deliveryPruner)
	if !ok || !e.deliveriesPruned.IsZero() && now.Sub(e.deliveriesPruned) < pruneEvery {
		return
	}
	e.deliveriesPruned = now
	keep := e.cfg.Daemon.KeepEvents.Duration
	n, err := p.PruneDeliveries(ctx, keep)
	switch {
	case err != nil:
		e.log.Warn("prune the agents' delivery records", "err", err)
	case n > 0:
		e.log.Info("pruned the agents' delivery records", "deliveries", n, "keep", keep.String())
	}
}
