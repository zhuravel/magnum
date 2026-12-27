package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// What became of a click in Slack, found by its receipt: for `magnum buttons
// serve`, which sends a click again only when no request holds its receipt,
// and for the daemon, which finishes one whose answer is stored.

// RequestByReceipt returns the request that a click's receipt sent, pending
// or ended, its payload emptied or not: its State and Result are what became
// of the click. answered reports that the click's answer is stored
// (TakeOffer), which it can be while the request is pending (what follows
// the answer is not done) or failed (it could not be done). ErrNotFound when
// no request was ever enqueued with receipt, so the click may be sent.
func (r *Registry) RequestByReceipt(ctx context.Context, receipt string) (q Request, answered bool, err error) {
	if receipt == "" {
		return Request{}, false, notFound(sql.ErrNoRows, "request of receipt", receipt)
	}
	var payload string
	err = r.db.QueryRowContext(ctx, "SELECT "+requestColumns+", EXISTS (SELECT 1 FROM answer_receipts a WHERE a.receipt = requests.receipt) "+
		"FROM requests WHERE receipt = ?", receipt).Scan(&q.ID, &q.Kind, &payload, &q.State, &q.Result, timeCol{&q.Created}, timeCol{&q.Handled},
		&q.Receipt, &answered)
	if err != nil {
		return Request{}, false, notFound(err, "request of receipt", receipt)
	}
	q.Payload = json.RawMessage(payload)
	return q, answered, nil
}

// ReceiptResult returns the first result of the answer that receipt gave
// (TakeOffer), "" while what follows the answer is not done; ErrNotFound for
// a receipt that gave none.
func (r *Registry) ReceiptResult(ctx context.Context, receipt string) (string, error) {
	var result string
	if err := r.db.QueryRowContext(ctx, "SELECT result FROM answer_receipts WHERE receipt = ?", receipt).Scan(&result); err != nil {
		return "", fmt.Errorf("the result of a receipt: %w", notFound(err, "receipt", receipt))
	}
	return result, nil
}
