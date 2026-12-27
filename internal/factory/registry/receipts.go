package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// What became of a click in Slack, for `magnum buttons serve` after its own
// restart: it sends a request again only when the registry holds neither
// the request nor the receipt.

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

// PendingReceipt returns the pending request of kind whose payload names
// receipt; ErrNotFound when none does. A request the daemon answered keeps
// no payload, so its receipt is ReceiptResult's.
func (r *Registry) PendingReceipt(ctx context.Context, kind, receipt string) (Request, error) {
	q, err := scanRequest(r.db.QueryRowContext(ctx, "SELECT "+requestColumns+" FROM requests WHERE state = '"+RequestPending+
		"' AND kind = ? AND json_extract(payload_json, '$.Receipt') = ? ORDER BY id LIMIT 1", kind, receipt))
	if err != nil {
		return Request{}, notFound(err, "pending request of receipt", receipt)
	}
	return q, nil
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
