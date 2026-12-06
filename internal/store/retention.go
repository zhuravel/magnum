package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// PruneResult counts the rows Prune deleted.
type PruneResult struct {
	Events   int64
	Requests int64
	// Deliveries counts the settled delivery records deleted.
	Deliveries int64
}

// pruneDeliveries deletes the settled delivery records (yes, no,
// abandoned) created before a cutoff.
const pruneDeliveries = "DELETE FROM deliveries WHERE state IN (?, ?, ?) AND created_at < ?"

// PruneDeliveries deletes the settled delivery records created more than
// keep ago (by the store's clock), as Prune does with keepEvents, and
// nothing else; a keep of zero or less prunes nothing. It is for a registry
// whose events are kept for good (the factory's agents store), and returns
// how many records it deleted.
func (s *Store) PruneDeliveries(ctx context.Context, keep time.Duration) (int64, error) {
	if keep <= 0 {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, pruneDeliveries, DeliveryYes, DeliveryNo, DeliveryAbandoned, FormatTime(s.now().Add(-keep)))
	if err != nil {
		return 0, fmt.Errorf("prune deliveries: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune deliveries: %w", err)
	}
	return n, nil
}

// Prune deletes events older than keepEvents and handled requests (state
// done or failed, never pending) created more than keepRequests ago, both
// measured from the store's clock, in one transaction. A keep of zero or less
// disables pruning of that table. It is meant for the daemon's maintenance
// pass: nothing else ever removes these rows.
//
// One kind of old event is kept: the step rows of a subject's current
// generation (kind step, and the step.reset row that opened it), because
// StepDone reads them to resume a sequence, and only while the subject is in
// use, that is while it has an event of any kind inside the window. A subject
// quiet for the whole window is not mid-sequence (subjects carry the head's
// sha, so a finished checkout never comes back), and its step rows are pruned
// like any other; a sequence that did run again would repeat its steps, which
// package steps already requires to be idempotent. Superseded generations are
// pruned by age as before.
//
// The settled delivery records (yes, no, abandoned) go with the events, by
// keepEvents from their creation: they are the history of what was typed,
// as the events are of what was done. An open one (intent, sent, unknown) is
// never pruned, however old: it still holds its session's next prompt where
// the backend waits for its proof.
func (s *Store) Prune(ctx context.Context, keepEvents, keepRequests time.Duration) (PruneResult, error) {
	var out PruneResult
	now := s.now()
	cutoff := now.Add(-keepEvents)
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if keepEvents > 0 {
			res, err := tx.ExecContext(ctx, `
DELETE FROM events
WHERE at < ?
  AND NOT (kind IN (?, ?)
    AND id >= COALESCE((SELECT MAX(r.id) FROM events r WHERE r.subject = events.subject AND r.kind = ?), 0)
    AND EXISTS (SELECT 1 FROM events a WHERE a.subject = events.subject AND a.at >= ?))`,
				FormatTime(cutoff), KindStep, KindStepReset, KindStepReset, FormatTime(cutoff))
			if err != nil {
				return fmt.Errorf("events: %w", err)
			}
			if out.Events, err = res.RowsAffected(); err != nil {
				return fmt.Errorf("events: %w", err)
			}
			res, err = tx.ExecContext(ctx, pruneDeliveries, DeliveryYes, DeliveryNo, DeliveryAbandoned, FormatTime(cutoff))
			if err != nil {
				return fmt.Errorf("deliveries: %w", err)
			}
			if out.Deliveries, err = res.RowsAffected(); err != nil {
				return fmt.Errorf("deliveries: %w", err)
			}
		}
		if keepRequests > 0 {
			res, err := tx.ExecContext(ctx, "DELETE FROM requests WHERE state IN (?, ?) AND created_at < ?",
				RequestDone, RequestFailed, FormatTime(now.Add(-keepRequests)))
			if err != nil {
				return fmt.Errorf("requests: %w", err)
			}
			if out.Requests, err = res.RowsAffected(); err != nil {
				return fmt.Errorf("requests: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return PruneResult{}, fmt.Errorf("prune: %w", err)
	}
	return out, nil
}
