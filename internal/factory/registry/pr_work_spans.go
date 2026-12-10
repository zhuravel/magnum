package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The kinds of a PR work's span (PRWorkSpan.Kind).
const (
	// SpanPhase is a move of the work's phase (UpdatePRWork).
	SpanPhase = "phase"
	// SpanLook is a verdict of the look that says something new
	// (NotePRWorkLook).
	SpanLook = "look"
)

// PRWorkSpan is one span of a PR's fix work (pr_work_spans, migration
// 0013): of Kind (SpanPhase, SpanLook), the State it began (the phase, or
// the look's verdict) At, who the work then waits on (Who: "" for no one,
// factory, fixer, local review, magnum, you or github), why in plain words
// (Why: the look's; "" for a phase), the Head, and when it ended (Until:
// the next span of its kind of the same work; zero while it lasts).
type PRWorkSpan struct {
	ID, WorkID int64
	Kind       string
	State      string
	Who, Why   string
	Head       string
	At, Until  time.Time
}

// phaseWho is who a PR's fix work waits on in each phase.
var phaseWho = map[string]string{PRWorkIdle: "", PRWorkQueued: "factory", PRWorkFixing: "fixer", PRWorkLocalReview: "local review",
	PRWorkPushing: "factory", PRWorkReviewing: "magnum", PRWorkHeld: "you"}

// lookWho is who a PR waits on under each verdict of the look; a verdict
// that waits names what in its why.
var lookWho = map[string]string{fixwork.OpenFixing: "fixer", fixwork.OpenNeedsYou: "you", fixwork.OpenUnknown: "github"}

// insertPhaseSpan writes, in tx, the span of PR work id's move into its
// phase now (its head as the update left it).
func insertPhaseSpan(ctx context.Context, tx *sql.Tx, id int64, to, at string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO pr_work_spans (work_id, kind, state, who, why, head, at)
		SELECT id, ?, phase, ?, '', head, ? FROM pr_work WHERE id = ?`, SpanPhase, phaseWho[to], at, id)
	if err != nil {
		return fmt.Errorf("write the span of pr work %d -> %s: %w", id, to, mapErr(err))
	}
	return nil
}

// NotePRWorkLook writes the look's verdict v of PR work row id as a span
// (SpanLook, at v.At) when its verdict or its why differs from the look's
// last span of the work; the same words again write nothing.
func (r *Registry) NotePRWorkLook(ctx context.Context, id int64, v fixwork.OpenVerdict) error {
	if v.Verdict == "" || v.At.IsZero() {
		return fmt.Errorf("pr work %d: a look's span needs a verdict and a time", id)
	}
	return r.tx(ctx, func(tx *sql.Tx) error {
		var state, why string
		err := tx.QueryRowContext(ctx, "SELECT state, why FROM pr_work_spans WHERE work_id = ? AND kind = ? ORDER BY id DESC LIMIT 1",
			id, SpanLook).Scan(&state, &why)
		switch {
		case err == nil && state == v.Verdict && why == v.Why:
			return nil
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("read the look's last span of pr work %d: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO pr_work_spans (work_id, kind, state, who, why, head, at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, SpanLook, v.Verdict, lookWho[v.Verdict], v.Why, v.Head, store.FormatTime(v.At)); err != nil {
			return fmt.Errorf("write the look's span of pr work %d: %w", id, mapErr(err))
		}
		return nil
	})
}

// prWorkSpansQuery is PRWorkSpans' one query: what held a PR's fix work,
// and for how long, each span ended by the next of its kind.
const prWorkSpansQuery = `SELECT id, work_id, kind, state, who, why, head, at,
	LEAD(at) OVER (PARTITION BY kind ORDER BY id) AS until
	FROM pr_work_spans WHERE work_id = ? ORDER BY id`

// PRWorkSpans returns PR work row id's spans oldest first (none for a row
// with none, or no row).
func (r *Registry) PRWorkSpans(ctx context.Context, id int64) ([]PRWorkSpan, error) {
	rows, err := r.db.QueryContext(ctx, prWorkSpansQuery, id)
	if err != nil {
		return nil, fmt.Errorf("spans of pr work %d: %w", id, err)
	}
	spans, err := collect(rows, func(sc scanner) (PRWorkSpan, error) {
		var s PRWorkSpan
		err := sc.Scan(&s.ID, &s.WorkID, &s.Kind, &s.State, &s.Who, &s.Why, &s.Head, timeCol{&s.At}, timeCol{&s.Until})
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("spans of pr work %d: %w", id, err)
	}
	return spans, nil
}
