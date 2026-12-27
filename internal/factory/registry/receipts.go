package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// What became of a click in Slack, found by its receipt: for `magnum buttons
// serve`, which sends a click again only when no request holds its receipt,
// and for the daemon, which finishes one whose answer, or whose go-on, is
// stored.

// RequestByReceipt returns the request that a click's receipt sent, pending
// or ended, its payload emptied or not: its State and Result are what became
// of the click. stored reports that what the click does is stored: its
// answer (TakeOffer) or its go-on (TakeGoOn), which it can be while the
// request is pending (what follows is not done) or failed (it could not be
// done). ErrNotFound when no request was ever enqueued with receipt, so the
// click may be sent.
func (r *Registry) RequestByReceipt(ctx context.Context, receipt string) (q Request, stored bool, err error) {
	if receipt == "" {
		return Request{}, false, notFound(sql.ErrNoRows, "request of receipt", receipt)
	}
	var payload string
	err = r.db.QueryRowContext(ctx, "SELECT "+requestColumns+", EXISTS (SELECT 1 FROM answer_receipts a WHERE a.receipt = requests.receipt) "+
		"OR EXISTS (SELECT 1 FROM go_on_receipts g WHERE g.receipt = requests.receipt) "+
		"FROM requests WHERE receipt = ?", receipt).Scan(&q.ID, &q.Kind, &payload, &q.State, &q.Result, timeCol{&q.Created}, timeCol{&q.Handled},
		&q.Receipt, &stored)
	if err != nil {
		return Request{}, false, notFound(err, "request of receipt", receipt)
	}
	q.Payload = json.RawMessage(payload)
	return q, stored, nil
}

// ReceiptResult returns the first result of the answer that receipt gave
// (TakeOffer), "" while what follows the answer is not done; ErrNotFound for
// a receipt that gave none.
func (r *Registry) ReceiptResult(ctx context.Context, receipt string) (string, error) {
	return r.receiptResult(ctx, "answer_receipts", receipt)
}

// GoOnResult is ReceiptResult of the click that let a task go on with
// receipt (TakeGoOn); ErrNotFound for a receipt that let none.
func (r *Registry) GoOnResult(ctx context.Context, receipt string) (string, error) {
	return r.receiptResult(ctx, "go_on_receipts", receipt)
}

func (r *Registry) receiptResult(ctx context.Context, table, receipt string) (string, error) {
	var result string
	if err := r.db.QueryRowContext(ctx, "SELECT result FROM "+table+" WHERE receipt = ?", receipt).Scan(&result); err != nil {
		return "", fmt.Errorf("the result of a receipt: %w", notFound(err, "receipt", receipt))
	}
	return result, nil
}
