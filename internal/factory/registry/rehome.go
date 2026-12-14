package registry

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/store"
)

// What `magnum registry rehome` changes in the factory registry, which
// holds no pane id, slot or data-dir path a daemon acts on (an artifact's
// path is relative to its task's folder, a role's transcript is evidence):
// the requests that wait for a daemon of the other machine and, on the way
// back, the push approvals made there.

// KindRehome is the kind of the event Rehome writes.
const KindRehome = store.KindRehome

// RehomeFactory is what Rehome changes.
type RehomeFactory struct {
	// From and To are the data-dir prefixes, named in the event.
	From, To string
	// HoldAfter, when above zero, holds for the operator every decision
	// whose id is above it (made on the other machine after the frozen
	// registry was taken): a push decision then matches no card (its head,
	// report and diff hashes are cleared) and the card asks again.
	HoldAfter int64
}

// rehomeResult is the result of the requests Rehome fails.
const rehomeResult = "rehome: the registry moved to another machine; ask again"

// Rehome writes p in one transaction and returns its counts, one per
// change of a row or more, and an event when it changed anything. Run
// again it changes nothing.
func (r *Registry) Rehome(ctx context.Context, p RehomeFactory) ([]store.RehomeCount, error) {
	var counts []store.RehomeCount
	err := r.tx(ctx, func(tx *sql.Tx) error {
		now := store.FormatTime(r.now())
		res, err := tx.ExecContext(ctx, "UPDATE requests SET state = ?, result = ?, handled_at = ? WHERE state = ?",
			RequestFailed, rehomeResult, now, RequestPending)
		if err != nil {
			return mapErr(err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			counts = append(counts, store.RehomeCount{Table: "requests", What: "pending ones failed", Rows: n})
		}
		if p.HoldAfter > 0 {
			res, err := tx.ExecContext(ctx, `UPDATE decisions SET head_sha = '', report_hash = '', diff_hash = ''
WHERE id > ? AND (head_sha <> '' OR report_hash <> '' OR diff_hash <> '')`, p.HoldAfter)
			if err != nil {
				return mapErr(err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				counts = append(counts, store.RehomeCount{Table: "decisions", What: "made after the frozen registry held for the operator", Rows: n})
			}
		}
		if len(counts) == 0 {
			return nil
		}
		var parts []string
		for _, c := range counts {
			parts = append(parts, fmt.Sprintf("%s: %d %s", c.Table, c.Rows, c.What))
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO events (at, task_id, kind, phase, text) VALUES (?, NULL, ?, ?, ?)",
			now, KindRehome, PhaseInfo, fmt.Sprintf("rehome from %s to %s: %s", p.From, p.To, strings.Join(parts, "; ")))
		return mapErr(err)
	})
	if err != nil {
		return nil, fmt.Errorf("rehome: %w", err)
	}
	return counts, nil
}

// MaxDecisionID is the highest decision id of the factory registry q reads
// (0 for none): a frozen registry's, for RehomeFactory.HoldAfter.
func MaxDecisionID(ctx context.Context, q store.Querier) (int64, error) {
	var n int64
	if err := q.QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM decisions").Scan(&n); err != nil {
		return 0, fmt.Errorf("read the decisions: %w", err)
	}
	return n, nil
}

// FreshSchema is the schema of a factory registry freshly migrated with
// this build's migrations, for the reverse rehome's check.
func FreshSchema(ctx context.Context) ([]store.SchemaObject, error) {
	return store.MigratedSchema(ctx, migrations)
}
