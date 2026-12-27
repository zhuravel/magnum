package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Receipted is a payload that a click in Slack may have sent:
// EnqueueRequest keeps its receipt ("" for a request of anything else) on
// the request.
type Receipted interface{ RequestReceipt() string }

// EnqueueRequest inserts a pending request with payload marshalled as JSON
// (nil = {}) and returns its id. A Receipted payload is one request for
// good: with a receipt a request has already, nothing is inserted, whatever
// became of that request, and its id is returned.
func (s *Store) EnqueueRequest(ctx context.Context, kind string, payload any) (int64, error) {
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
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if receipt != "" {
			err := tx.QueryRowContext(ctx, "SELECT id FROM requests WHERE receipt = ?", receipt).Scan(&id)
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO requests (kind, payload_json, state, created_at, receipt) VALUES (?, ?, ?, ?, ?)",
			kind, string(body), RequestPending, FormatTime(s.now()), receipt)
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
func (s *Store) PendingRequests(ctx context.Context, limit int) ([]Request, error) {
	q := "SELECT " + cols("", requestColumns) + " FROM requests WHERE state = ? ORDER BY id"
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.db.QueryContext(ctx, q, RequestPending)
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
// returns, the oldest first: a daemon answers them within a tick, so only
// one that is down for long holds this many.
const RecentPendingMax = 500

// RecentRequests returns every pending request (up to RecentPendingMax)
// and the newest n requests by id, whatever their state, oldest first,
// leaving the kinds of skip out of both: what the factory screen reads of
// the daemon's requests each frame. One read, bounded by its two parts: the
// pending ones by the index on state (requests_state_created), the newest
// by the primary key read backwards, never by handled_at, which has no
// index.
func (s *Store) RecentRequests(ctx context.Context, n int, skip ...string) ([]Request, error) {
	notIn, args := "", anys(skip)
	if len(skip) > 0 {
		notIn = " AND kind NOT IN (" + placeholders(len(skip)) + ")"
	}
	c := cols("", requestColumns)
	q := "SELECT " + c + " FROM (SELECT " + c + " FROM requests WHERE state = '" + RequestPending + "'" + notIn +
		fmt.Sprintf(" ORDER BY id LIMIT %d)", RecentPendingMax) +
		" UNION SELECT " + c + " FROM (SELECT " + c + " FROM requests WHERE 1" + notIn + " ORDER BY id DESC LIMIT ?) ORDER BY id"
	all := append(append(slices.Clone(args), args...), max(n, 0))
	rows, err := s.db.QueryContext(ctx, q, all...)
	if err != nil {
		return nil, fmt.Errorf("recent requests: %w", err)
	}
	reqs, err := collect(rows, scanRequest)
	if err != nil {
		return nil, fmt.Errorf("recent requests: %w", err)
	}
	return reqs, nil
}

// RequestsSince returns the requests of kind created at or after since,
// whatever their state, oldest first: the factory finds by it a request
// of its own whose id a restart cut from its record.
func (s *Store) RequestsSince(ctx context.Context, kind string, since time.Time) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", requestColumns)+" FROM requests WHERE kind = ? AND created_at >= ? ORDER BY id",
		kind, FormatTime(since))
	if err != nil {
		return nil, fmt.Errorf("requests since %s: %w", FormatTime(since), err)
	}
	reqs, err := collect(rows, scanRequest)
	if err != nil {
		return nil, fmt.Errorf("requests since %s: %w", FormatTime(since), err)
	}
	return reqs, nil
}

// RequestByID looks up a request by id.
func (s *Store) RequestByID(ctx context.Context, id int64) (Request, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, "SELECT "+cols("", requestColumns)+" FROM requests WHERE id = ?", id))
	if err != nil {
		return Request{}, notFound(err, "request", id)
	}
	return r, nil
}

// CompleteRequest marks a pending request done or failed with a result
// message. Completing a request twice is ErrConflict.
func (s *Store) CompleteRequest(ctx context.Context, id int64, state, result string) error {
	if state != RequestDone && state != RequestFailed {
		return fmt.Errorf("complete request %d: state must be done or failed, got %q", id, state)
	}
	res, err := s.db.ExecContext(ctx, "UPDATE requests SET state = ?, result = ?, handled_at = ? WHERE id = ? AND state = ?",
		state, result, FormatTime(s.now()), id, RequestPending)
	if err != nil {
		return fmt.Errorf("complete request %d: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("complete request %d: %w: not pending", id, ErrConflict)
	}
	return nil
}

// RequestByReceipt is the request that the click of receipt sent,
// ErrNotFound when none did.
func (s *Store) RequestByReceipt(ctx context.Context, receipt string) (Request, error) {
	r, err := scanRequest(s.db.QueryRowContext(ctx, "SELECT "+cols("", requestColumns)+" FROM requests WHERE receipt = ? AND receipt <> ''", receipt))
	if err != nil {
		return Request{}, notFound(err, "request of receipt", receipt)
	}
	return r, nil
}
