package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// Request states.
const (
	RequestPending = "pending"
	RequestDone    = "done"
	RequestFailed  = "failed"
)

// Request is a CLI to daemon work item.
type Request struct {
	ID      int64
	Kind    string
	Payload json.RawMessage
	State   string
	Result  string
	Created time.Time
	Handled time.Time // the zero time while the request is pending
	Receipt string    // the click in Slack that sent it, "" for none (Receipted)
}

// Receipted is a payload that a click in Slack sent: EnqueueRequest keeps
// its receipt on the request.
type Receipted interface{ RequestReceipt() string }

const requestColumns = "id, kind, payload_json, state, result, created_at, handled_at, receipt"

func scanRequest(sc scanner) (Request, error) {
	var q Request
	var payload string
	err := sc.Scan(&q.ID, &q.Kind, &payload, &q.State, &q.Result, timeCol{&q.Created}, timeCol{&q.Handled}, &q.Receipt)
	q.Payload = json.RawMessage(payload)
	return q, err
}

// EnqueueRequest inserts a pending request with payload marshalled as JSON
// (nil = {}) and returns its id. A Receipted payload is one request for
// good: with a receipt a request has already, nothing is inserted, whatever
// became of that request, and its id is returned.
func (r *Registry) EnqueueRequest(ctx context.Context, kind string, payload any) (int64, error) {
	if kind == "" {
		return 0, errors.New("enqueue request: empty kind")
	}
	body := []byte("{}")
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("enqueue request %s: %w", kind, err)
		}
		body = b
	}
	receipt := ""
	if x, ok := payload.(Receipted); ok {
		receipt = x.RequestReceipt()
	}
	var id int64
	err := r.tx(ctx, func(tx *sql.Tx) error {
		if receipt != "" {
			err := tx.QueryRowContext(ctx, "SELECT id FROM requests WHERE receipt = ?", receipt).Scan(&id)
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO requests (kind, payload_json, state, created_at, receipt) VALUES (?, ?, ?, ?, ?)",
			kind, string(body), RequestPending, store.FormatTime(r.now()), receipt)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("enqueue request %s: %w", kind, err)
	}
	return id, nil
}

// PendingRequests returns up to limit pending requests, oldest first
// (limit <= 0 = all), so a consumer can skip a request it already handed to
// a background worker.
func (r *Registry) PendingRequests(ctx context.Context, limit int) ([]Request, error) {
	q := "SELECT " + requestColumns + " FROM requests WHERE state = ? ORDER BY id"
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := r.db.QueryContext(ctx, q, RequestPending)
	if err != nil {
		return nil, fmt.Errorf("pending requests: %w", err)
	}
	reqs, err := collect(rows, scanRequest)
	if err != nil {
		return nil, fmt.Errorf("pending requests: %w", err)
	}
	return reqs, nil
}

// RecentPendingMax bounds the pending requests one RecentRequests read
// returns, the oldest first: the daemon answers them within a tick and
// expires the rest after 30 minutes, so only a daemon down for long holds
// this many.
const RecentPendingMax = 500

// RecentRequests returns every pending request (up to RecentPendingMax)
// and the newest n requests by id, whatever their state, oldest first,
// leaving the kinds of skip out of both (the screens' own focus reports
// and previews): what the factory screen reads of the daemon's requests
// each frame. One read, bounded by its two parts: the pending ones by the
// partial index requests_pending (its WHERE in the query's words, so the
// planner takes it), the newest by the primary key read backwards, never
// by handled_at, which has no index.
func (r *Registry) RecentRequests(ctx context.Context, n int, skip ...string) ([]Request, error) {
	notIn, args := "", []any{}
	if len(skip) > 0 {
		notIn = " AND kind NOT IN (" + placeholders(len(skip)) + ")"
		for _, k := range skip {
			args = append(args, k)
		}
	}
	q := "SELECT " + requestColumns + " FROM (SELECT " + requestColumns + " FROM requests WHERE state = '" + RequestPending + "'" + notIn +
		fmt.Sprintf(" ORDER BY id LIMIT %d)", RecentPendingMax) +
		" UNION SELECT " + requestColumns + " FROM (SELECT " + requestColumns + " FROM requests WHERE 1" + notIn +
		" ORDER BY id DESC LIMIT ?) ORDER BY id"
	all := append(append(slices.Clone(args), args...), max(n, 0))
	rows, err := r.db.QueryContext(ctx, q, all...)
	if err != nil {
		return nil, fmt.Errorf("recent requests: %w", err)
	}
	reqs, err := collect(rows, scanRequest)
	if err != nil {
		return nil, fmt.Errorf("recent requests: %w", err)
	}
	return reqs, nil
}

// RequestByID looks up a request; a missing one is ErrNotFound.
func (r *Registry) RequestByID(ctx context.Context, id int64) (Request, error) {
	q, err := scanRequest(r.db.QueryRowContext(ctx, "SELECT "+requestColumns+" FROM requests WHERE id = ?", id))
	if err != nil {
		return Request{}, notFound(err, "request", id)
	}
	return q, nil
}

// LastEnded is the newest request of kinds the daemon answered, done or
// failed, at or after since (false for none), a plan's answer left out (a
// dry run's: a JSON line, then its words, which did nothing): the status
// rule's news, read typed. The read scans the requests table (handled_at
// has no index): PruneRequests drops only the screen's own focus reports
// and previews after a day, and every other request stays for good, about
// one per action of yours, so the scan grows with the factory's use, by
// hundreds of rows a year, not by the screen's frames.
func (r *Registry) LastEnded(ctx context.Context, since time.Time, kinds ...string) (Request, bool, error) {
	if len(kinds) == 0 {
		return Request{}, false, nil
	}
	args := []any{RequestPending, store.FormatTime(since)}
	for _, k := range kinds {
		args = append(args, k)
	}
	q, err := scanRequest(r.db.QueryRowContext(ctx, "SELECT "+requestColumns+" FROM requests WHERE state <> ? AND handled_at >= ? AND kind IN ("+
		placeholders(len(kinds))+") AND substr(ltrim(result), 1, 1) <> '{' ORDER BY handled_at DESC, id DESC LIMIT 1", args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, fmt.Errorf("last ended request: %w", err)
	}
	return q, true, nil
}

// DoneRequests returns the requests of kind the daemon took (done), oldest
// first: a history the daemon reads back, for kinds it never prunes.
func (r *Registry) DoneRequests(ctx context.Context, kind string) ([]Request, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+requestColumns+" FROM requests WHERE kind = ? AND state = ? ORDER BY id", kind, RequestDone)
	if err != nil {
		return nil, fmt.Errorf("done requests of kind %s: %w", kind, err)
	}
	qs, err := collect(rows, scanRequest)
	if err != nil {
		return nil, fmt.Errorf("done requests of kind %s: %w", kind, err)
	}
	return qs, nil
}

// PruneRequests deletes the requests of kinds the daemon answered before
// before, and the `request` events of their answers ("request <id>
// (<kind>): ..."), and returns how many requests went. A pending request
// stays.
func (r *Registry) PruneRequests(ctx context.Context, before time.Time, kinds ...string) (int, error) {
	if len(kinds) == 0 {
		return 0, nil
	}
	args := []any{RequestPending, store.FormatTime(before)}
	for _, k := range kinds {
		args = append(args, k)
	}
	n := 0
	err := r.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT "+requestColumns+" FROM requests WHERE state <> ? AND handled_at < ? AND kind IN ("+
			placeholders(len(kinds))+")", args...)
		if err != nil {
			return err
		}
		gone, err := collect(rows, scanRequest)
		if err != nil {
			return err
		}
		like := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)
		for _, q := range gone {
			if _, err := tx.ExecContext(ctx, "DELETE FROM requests WHERE id = ?", q.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE kind = 'request' AND task_id IS NULL AND text LIKE ? ESCAPE '\\'",
				fmt.Sprintf("request %d (%s): %%", q.ID, like.Replace(q.Kind))); err != nil {
				return err
			}
		}
		n = len(gone)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("prune requests: %w", err)
	}
	return n, nil
}

// RequestEnd is how a pending request ends (EndRequest): its State, done or
// failed, and Result; whether its payload, which holds your words, goes
// (Forget); and the Event of its end, one of no kind being none.
type RequestEnd struct {
	State, Result string
	Forget        bool
	Event         Event
}

// EndRequest ends the pending request id as end says, all of it or, with an
// error, none: no stop of the daemon leaves an ended request with your words
// in it, or without its event. Ending a request twice is ErrConflict.
func (r *Registry) EndRequest(ctx context.Context, id int64, end RequestEnd) error {
	if end.State != RequestDone && end.State != RequestFailed {
		return fmt.Errorf("complete request %d: state must be done or failed, got %q", id, end.State)
	}
	err := r.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE requests SET state = ?, result = ?, handled_at = ?, payload_json = CASE WHEN ? THEN '{}' ELSE payload_json END "+
			"WHERE id = ? AND state = ?", end.State, end.Result, store.FormatTime(r.now()), end.Forget, id, RequestPending)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: not pending", ErrConflict)
		}
		if end.Event.Kind == "" {
			return nil
		}
		return r.appendEvent(ctx, tx, end.Event)
	})
	if err != nil {
		return fmt.Errorf("complete request %d: %w", id, err)
	}
	return nil
}

// CompleteRequest marks a pending request done or failed with a result
// message (EndRequest, with nothing else).
func (r *Registry) CompleteRequest(ctx context.Context, id int64, state, result string) error {
	return r.EndRequest(ctx, id, RequestEnd{State: state, Result: result})
}
