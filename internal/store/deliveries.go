package store

// Deliveries (migration 0033): the delivery-intent record. Every text magnum
// types into an agent's pane (a prompt, a continuation, a note, a command)
// gets a row before its first byte, in state intent; it moves to sent when
// the backend's send returns, and settles yes, no or abandoned, or stays
// open as unknown until something proves it. The text is never stored: the
// digest (the agents' PromptDigest) and the byte count stand for it. At most
// one row of a session is open (intent, sent, unknown: the deliveries_open
// index), so a second open row of the session is ErrConflict.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Delivery states (deliveries.state): DeliveryIntent before the first byte,
// DeliverySent once the send returned, and the settled ones: DeliveryYes (the
// agent has it), DeliveryNo (it never had it), DeliveryAbandoned (given up
// with its run or its session, or put aside by a newer prompt on herdr).
// DeliveryUnknown is open: an uncertain send, or a crash with no proof.
const (
	DeliveryIntent    = "intent"
	DeliverySent      = "sent"
	DeliveryYes       = "yes"
	DeliveryNo        = "no"
	DeliveryUnknown   = "unknown"
	DeliveryAbandoned = "abandoned"
)

// What a delivery typed (deliveries.what): a run's prompt, a continuation
// of a turn (a run of kind continue, the text after a denied permission
// prompt), a note within a run (Tell, Retell) and a command (an exit).
const (
	DeliverPrompt   = "prompt"
	DeliverContinue = "continue"
	DeliverTell     = "tell"
	DeliverCommand  = "command"
)

// How a delivery was settled (deliveries.proof): the agent's transcript or
// rollout; the backend's own answer (herdr's ack of a prompt, a refusal that
// typed nothing); the screen or the process (an exit that left the shell, a
// startup dialog that ate a prompt); the operator.
const (
	ProofTranscript = "transcript"
	ProofAck        = "ack"
	ProofScreen     = "screen"
	ProofOperator   = "operator"
)

// The values the schema's CHECKs accept, checked in Go first for a clear
// error, and the open states in deliveries_open's order.
var (
	deliveryWhats   = []string{DeliverPrompt, DeliverContinue, DeliverTell, DeliverCommand}
	deliverySettles = []string{DeliveryYes, DeliveryNo, DeliveryUnknown, DeliveryAbandoned}
	deliveryProofs  = []string{ProofTranscript, ProofAck, ProofScreen, ProofOperator}
	openDeliveries  = []string{DeliveryIntent, DeliverySent, DeliveryUnknown}
)

// OpenDeliveryState reports whether state is an open one (intent, sent,
// unknown): a record that holds its session's next prompt on a backend that
// waits for its proof.
func OpenDeliveryState(state string) bool { return slices.Contains(openDeliveries, state) }

// DeliveryCursor is where the agent's record of its conversation stood at a
// delivery's intent: the transcript or rollout (Path) and its size (Size),
// so the proof reads only what came after; for a fresh Claude conversation,
// whose transcript has no name yet, its project folder (Dir) and the time
// (At) instead.
type DeliveryCursor struct {
	Path string    `json:"path,omitempty"`
	Size int64     `json:"size,omitempty"`
	Dir  string    `json:"dir,omitempty"`
	At   time.Time `json:"at,omitzero"`
}

// Delivery is one text typed, or about to be typed, into an agent's pane
// (deliveries).
type Delivery struct {
	ID        int64 `json:"id"`
	SessionID int64 `json:"session_id"`
	// Generation is the session's generation when the text was typed.
	Generation int `json:"generation"`
	// RunID is the run the text belongs to; nil for none.
	RunID   *string `json:"run_id,omitempty"`
	What    string  `json:"what"`    // Deliver*
	Backend string  `json:"backend"` // herdr, rex or herdr-core
	Pane    string  `json:"pane"`
	// Digest is the sha256 of the text as typed (agents.PromptDigest);
	// Bytes its length. The text itself is never stored.
	Digest string `json:"digest"`
	Bytes  int    `json:"bytes"`
	// Conversation is the agent's session id the text went to: the one
	// expected at the intent, the one the proof found once settled; nil
	// while none is known.
	Conversation *string        `json:"conversation,omitempty"`
	Cursor       DeliveryCursor `json:"cursor"`
	State        string         `json:"state"`           // Delivery*
	Proof        *string        `json:"proof,omitempty"` // Proof*
	CreatedAt    time.Time      `json:"created_at"`
	SentAt       *time.Time     `json:"sent_at,omitempty"`
	SettledAt    *time.Time     `json:"settled_at,omitempty"`
}

var deliveryColumns = []string{"id", "session_id", "generation", "run_id", "what", "backend", "pane", "digest", "bytes",
	"conversation", "cursor_json", "state", "proof", "created_at", "sent_at", "settled_at"}

// openDeliveriesQuery names deliveries_open's predicate as written, and the
// index itself, so SQLite reads the few open rows rather than the table in
// rowid order for its ORDER BY id, and fails rather than scans should the
// index go (see liveSessionsQuery).
var openDeliveriesQuery = "SELECT " + cols("", deliveryColumns) + " FROM deliveries INDEXED BY deliveries_open WHERE state IN (" +
	sqlStrings(openDeliveries) + ")"

func scanDelivery(sc scanner) (Delivery, error) {
	var d Delivery
	err := sc.Scan(&d.ID, &d.SessionID, &d.Generation, &d.RunID, &d.What, &d.Backend, &d.Pane, &d.Digest, &d.Bytes,
		&d.Conversation, jsonCol(&d.Cursor), &d.State, &d.Proof, timeCol(&d.CreatedAt), nullTime(&d.SentAt),
		nullTime(&d.SettledAt))
	return d, err
}

// OpenDelivery writes d as a new record in state intent, created now, and
// returns it: the record a text gets before its first byte is typed. A
// session already holding an open record (intent, sent, unknown) is
// ErrConflict, unless displace: then that record is settled abandoned in the
// same transaction first (herdr, where a new prompt never waits for an old
// one's proof). SessionID, What (Deliver*), Backend and Digest are required.
func (s *Store) OpenDelivery(ctx context.Context, d Delivery, displace bool) (Delivery, error) {
	if d.SessionID == 0 || d.Backend == "" || d.Digest == "" || !slices.Contains(deliveryWhats, d.What) {
		return Delivery{}, fmt.Errorf("open delivery: session, backend, digest and a known what are required (what %q)", d.What)
	}
	cursor, err := json.Marshal(d.Cursor)
	if err != nil {
		return Delivery{}, fmt.Errorf("open delivery: %w", err)
	}
	now := FormatTime(s.now())
	var id int64
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if displace {
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET state = ?, settled_at = ? WHERE session_id = ? AND state IN ("+
				sqlStrings(openDeliveries)+")", DeliveryAbandoned, now, d.SessionID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO deliveries (session_id, generation, run_id, what, backend, pane, digest, bytes, conversation, cursor_json,
  state, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			d.SessionID, d.Generation, d.RunID, d.What, d.Backend, d.Pane, d.Digest, d.Bytes, d.Conversation, string(cursor),
			DeliveryIntent, now)
		if err != nil {
			return mapErr(err)
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return Delivery{}, fmt.Errorf("open delivery of session %d: %w", d.SessionID, err)
	}
	return s.DeliveryByID(ctx, id)
}

// DeliveryByID looks up a delivery record by id.
func (s *Store) DeliveryByID(ctx context.Context, id int64) (Delivery, error) {
	d, err := scanDelivery(s.db.QueryRowContext(ctx, "SELECT "+cols("", deliveryColumns)+" FROM deliveries WHERE id = ?", id))
	if err != nil {
		return Delivery{}, notFound(err, "delivery", id)
	}
	return d, nil
}

// DeliverySent moves record id from intent to sent, at now: the backend's
// send returned. A record no longer in intent (settled meanwhile) is
// ErrConflict, one that is not there ErrNotFound.
func (s *Store) DeliverySent(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, "UPDATE deliveries SET state = ?, sent_at = ? WHERE id = ? AND state = ?",
		DeliverySent, FormatTime(s.now()), id, DeliveryIntent)
	if err != nil {
		return fmt.Errorf("delivery %d sent: %w", id, err)
	}
	return s.changedOne(ctx, res, id, "sent")
}

// SettleDelivery moves open record id (intent, sent or unknown) to state:
// DeliveryYes, DeliveryNo or DeliveryAbandoned, which close it (settled_at
// now), or DeliveryUnknown, which keeps it open. proof (Proof*, "" for none)
// says how it was settled; conversation, when not "", is the agent's session
// id the proof found. A record no longer open is ErrConflict (the first
// settlement stands), one that is not there ErrNotFound.
func (s *Store) SettleDelivery(ctx context.Context, id int64, state, proof, conversation string) error {
	if !slices.Contains(deliverySettles, state) {
		return fmt.Errorf("settle delivery %d: state %q", id, state)
	}
	if proof != "" && !slices.Contains(deliveryProofs, proof) {
		return fmt.Errorf("settle delivery %d: proof %q", id, proof)
	}
	var settled any
	if state != DeliveryUnknown {
		settled = FormatTime(s.now())
	}
	var p, c any
	if proof != "" {
		p = proof
	}
	if conversation != "" {
		c = conversation
	}
	res, err := s.db.ExecContext(ctx, "UPDATE deliveries SET state = ?, proof = ?, settled_at = ?, conversation = COALESCE(?, conversation) "+
		"WHERE id = ? AND state IN ("+sqlStrings(openDeliveries)+")", state, p, settled, c, id)
	if err != nil {
		return fmt.Errorf("settle delivery %d: %w", id, err)
	}
	return s.changedOne(ctx, res, id, state)
}

// changedOne is the error of an update of record id that should have
// changed it: none when it did, ErrNotFound when the record is not there,
// else ErrConflict (its state moved on).
func (s *Store) changedOne(ctx context.Context, res sql.Result, id int64, to string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delivery %d %s: %w", id, to, err)
	}
	if n == 1 {
		return nil
	}
	cur, err := s.DeliveryByID(ctx, id)
	if err != nil {
		return fmt.Errorf("delivery %d %s: %w", id, to, err)
	}
	return fmt.Errorf("delivery %d %s: it is %s: %w", id, to, cur.State, ErrConflict)
}

// OpenDeliveries returns every open record (intent, sent, unknown), oldest
// first.
func (s *Store) OpenDeliveries(ctx context.Context) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, openDeliveriesQuery+" ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("open deliveries: %w", err)
	}
	return collect(rows, scanDelivery)
}

// OpenDeliveryOf returns session id's open record (ErrNotFound when it has
// none).
func (s *Store) OpenDeliveryOf(ctx context.Context, sessionID int64) (Delivery, error) {
	d, err := scanDelivery(s.db.QueryRowContext(ctx, openDeliveriesQuery+" AND session_id = ?", sessionID))
	if err != nil {
		return Delivery{}, notFound(err, "open delivery of session", sessionID)
	}
	return d, nil
}

// DeliveriesOfRun returns the records of run id, oldest first.
func (s *Store) DeliveriesOfRun(ctx context.Context, runID string) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", deliveryColumns)+" FROM deliveries WHERE run_id = ? ORDER BY id", runID)
	if err != nil {
		return nil, fmt.Errorf("deliveries of run %s: %w", runID, err)
	}
	return collect(rows, scanDelivery)
}

// DeliveryCounts counts the records created in a window by how they
// settled.
type DeliveryCounts struct {
	// Proven counts the records settled yes, by proof (Proof*; "" for none).
	Proven map[string]int `json:"proven,omitempty"`
	// HerdrAcks counts those of Proven[ProofAck] whose backend is herdr
	// (its ack, in shadow); the rest are acks of a command or of a kind
	// with no transcript where the records decide.
	HerdrAcks int `json:"herdr_acks"`
	// No counts the records settled no, Abandoned those given up.
	No        int `json:"no"`
	Abandoned int `json:"abandoned"`
	// Unknown counts the records left unknown, Pending those still in
	// intent or sent.
	Unknown int `json:"unknown"`
	Pending int `json:"pending"`
}

// CountDeliveries counts the records created at or after since.
func (s *Store) CountDeliveries(ctx context.Context, since time.Time) (DeliveryCounts, error) {
	return s.countDeliveries(ctx, "SELECT state, COALESCE(proof, ''), backend = 'herdr', COUNT(*) FROM deliveries WHERE created_at >= ? GROUP BY 1, 2, 3",
		FormatTime(since))
}

// CountTranscriptDeliveries counts the newest settled records, newest of
// them at most, among those created at or after since that only their
// agent's transcript proves, of sessions of agent kind kind
// (sessions.agent_kind): its texts (a prompt, a continuation, a note; a
// command is settled by the backend's ack) on a backend whose records decide
// (any but herdr, whose ack settles a record at once). A record still in
// intent or sent is not counted, so Pending is 0. Proven[ProofTranscript] of
// them were proven; with none proven, the kind's transcript no longer shows
// magnum what was typed, however many older records it proved.
func (s *Store) CountTranscriptDeliveries(ctx context.Context, since time.Time, kind string, newest int) (DeliveryCounts, error) {
	return s.countDeliveries(ctx, `SELECT state, proof, 0, COUNT(*) FROM (
SELECT d.state AS state, COALESCE(d.proof, '') AS proof FROM deliveries d JOIN sessions s ON s.id = d.session_id
WHERE d.created_at >= ? AND d.what != ? AND d.backend != 'herdr' AND s.agent_kind = ? AND d.state NOT IN (?, ?)
ORDER BY d.id DESC LIMIT ?) GROUP BY 1, 2`, FormatTime(since), DeliverCommand, kind, DeliveryIntent, DeliverySent, newest)
}

// countDeliveries runs query, whose rows are a state, a proof ("" for
// none), whether the backend is herdr and a count, and sums them up.
func (s *Store) countDeliveries(ctx context.Context, query string, args ...any) (DeliveryCounts, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return DeliveryCounts{}, fmt.Errorf("count deliveries: %w", err)
	}
	defer rows.Close()
	var out DeliveryCounts
	for rows.Next() {
		var state, proof string
		var herdr bool
		var n int
		if err := rows.Scan(&state, &proof, &herdr, &n); err != nil {
			return DeliveryCounts{}, fmt.Errorf("count deliveries: %w", err)
		}
		switch state {
		case DeliveryYes:
			if out.Proven == nil {
				out.Proven = map[string]int{}
			}
			out.Proven[proof] += n
			if herdr && proof == ProofAck {
				out.HerdrAcks += n
			}
		case DeliveryNo:
			out.No += n
		case DeliveryAbandoned:
			out.Abandoned += n
		case DeliveryUnknown:
			out.Unknown += n
		default:
			out.Pending += n
		}
	}
	if err := rows.Err(); err != nil {
		return DeliveryCounts{}, fmt.Errorf("count deliveries: %w", err)
	}
	return out, nil
}
