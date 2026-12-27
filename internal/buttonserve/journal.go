package buttonserve

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" database/sql driver

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waitact"
)

// schemas are the journal, one step for each version. The first one: waits holds one row per task that ever waited, so a
// wait's revision never goes back.
// offers holds each button by the sha256 of its id, never the id. posted is where a revision's message stands: a
// wait can have several. clicks holds each click by Slack's envelope id with what its button was made for, so it
// needs no other row to be followed or read later. The words typed into a form and the option's label, which can hold
// what Slack shows masked, stay only until it has its outcome.
//
// The second one: act and expect are what a wait and its buttons are for (purpose); rows from before are answers.
var schemas = []string{`
CREATE TABLE waits (
	key            TEXT PRIMARY KEY,
	task           INTEGER NOT NULL,
	revision       INTEGER NOT NULL,
	asked_revision INTEGER NOT NULL,
	idx            INTEGER NOT NULL,
	sign           TEXT NOT NULL,
	minted_at      TEXT NOT NULL,
	remind_at      TEXT NOT NULL DEFAULT '',
	reminded       INTEGER NOT NULL DEFAULT 0,
	ended_at       TEXT NOT NULL DEFAULT '',
	end_words      TEXT NOT NULL DEFAULT ''
);
CREATE TABLE offers (
	hash           TEXT PRIMARY KEY,
	key            TEXT NOT NULL,
	revision       INTEGER NOT NULL,
	task           INTEGER NOT NULL,
	asked_revision INTEGER NOT NULL,
	idx            INTEGER NOT NULL,
	text_hash      TEXT NOT NULL,
	grp            TEXT NOT NULL,
	number         INTEGER NOT NULL, -- of the option, from 1; 0 for the other groups
	option         TEXT NOT NULL,    -- its label
	reminder       TEXT NOT NULL,
	expires_at     TEXT NOT NULL
);
CREATE INDEX offers_wait ON offers (key, revision);
CREATE TABLE posted (
	key      TEXT NOT NULL,
	revision INTEGER NOT NULL,
	channel  TEXT NOT NULL,
	ts       TEXT NOT NULL,
	PRIMARY KEY (key, revision, channel, ts)
);
CREATE TABLE clicks (
	envelope   TEXT PRIMARY KEY,
	receipt    TEXT NOT NULL UNIQUE,
	team       TEXT NOT NULL,
	user       TEXT NOT NULL,
	offer_hash TEXT NOT NULL,
	channel    TEXT NOT NULL,
	ts         TEXT NOT NULL,
	words      TEXT NOT NULL,
	state      TEXT NOT NULL,
	outcome    TEXT NOT NULL,
	at         TEXT NOT NULL,
	done_at    TEXT NOT NULL DEFAULT '',
	key            TEXT NOT NULL, -- '' and 0: no offer had this hash
	revision       INTEGER NOT NULL,
	task           INTEGER NOT NULL,
	asked_revision INTEGER NOT NULL,
	idx            INTEGER NOT NULL,
	text_hash      TEXT NOT NULL,
	grp            TEXT NOT NULL,
	number         INTEGER NOT NULL,
	option         TEXT NOT NULL,
	reminder       TEXT NOT NULL,
	expires_at     TEXT NOT NULL,
	posted         INTEGER NOT NULL -- its message was a posted one
);
CREATE INDEX clicks_open ON clicks (at) WHERE done_at = '';
`, `
ALTER TABLE waits ADD COLUMN act TEXT NOT NULL DEFAULT '';
ALTER TABLE waits ADD COLUMN expect TEXT NOT NULL DEFAULT '';
ALTER TABLE offers ADD COLUMN act TEXT NOT NULL DEFAULT '';
ALTER TABLE offers ADD COLUMN expect TEXT NOT NULL DEFAULT '';
ALTER TABLE clicks ADD COLUMN act TEXT NOT NULL DEFAULT '';
ALTER TABLE clicks ADD COLUMN expect TEXT NOT NULL DEFAULT '';
`}

// Journal is serve's own file: what it offered and what was clicked.
type Journal struct{ db *sql.DB }

// OpenJournal opens the journal at path, creating it and its folder. Its file is 0600.
func OpenJournal(ctx context.Context, path string) (*Journal, error) {
	if path == "" || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("the buttons' journal: the path %q cannot be used", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("the buttons' journal: %w", err)
	}
	// Private from the start: SQLite gives its -wal and -shm files the main file's mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("the buttons' journal: %w", err)
	}
	_ = f.Close()
	// synchronous(FULL): Slack never sends a click again once it is acknowledged.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"+
		"&_pragma=temp_store(MEMORY)&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("the buttons' journal: %w", err)
	}
	j, err := newJournal(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			_ = db.Close()
			return nil, fmt.Errorf("the buttons' journal: %w", err)
		}
	}
	return j, nil
}

// newJournal makes db the journal; it closes db when it fails.
func newJournal(ctx context.Context, db *sql.DB) (*Journal, error) {
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)
	j := &Journal{db}
	err := j.tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		if v < 0 || v > len(schemas) {
			return fmt.Errorf("the buttons' journal is at schema %d and this build reads %d", v, len(schemas))
		}
		for ; v < len(schemas); v++ {
			if _, err := tx.ExecContext(ctx, schemas[v]+fmt.Sprintf("PRAGMA user_version = %d;", v+1)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return j, nil
}

// Close closes the journal.
func (j *Journal) Close() error { return j.db.Close() }

func (j *Journal) tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // after a Commit it does nothing
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// stamp and moment move a time to its column and back; "" is the zero time. The columns sort as the times do.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return store.FormatTime(t)
}

type moment struct{ t *time.Time }

func (m moment) Scan(v any) error {
	s, _ := v.(string)
	if s == "" {
		*m.t = time.Time{}
		return nil
	}
	var err error
	*m.t, err = store.ParseTime(s)
	return err
}

func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

type scanner interface{ Scan(dest ...any) error }

// purpose is what a card and its buttons are for: the act, and the one wait it is bound to. asked and idx are the
// question of an answer, expect is what another act is bound to (waitact.Ask.Expect).
type purpose struct {
	act        waitact.Act
	task       int64
	asked, idx int
	expect     string
}

// wait is a row of waits: revision is the message's.
type wait struct {
	purpose
	key      string
	revision int64
	sign     string
	minted   time.Time
	remind   time.Time // a chosen reminder that is not due yet
	reminded int64     // when the last one came due, in unix seconds
	ended    time.Time
	words    string // how it ended
}

// stands: the wait is known and did not end.
func (w wait) stands() bool { return w.key != "" && w.ended.IsZero() }

const offerColumns = "key, revision, task, asked_revision, idx, act, expect, text_hash, grp, number, option, reminder, expires_at"

const waitColumns = "key, task, revision, asked_revision, idx, act, expect, sign, minted_at, remind_at, reminded, ended_at, end_words"

func scanWait(sc scanner) (w wait, err error) {
	err = sc.Scan(&w.key, &w.task, &w.revision, &w.asked, &w.idx, &w.act, &w.expect, &w.sign, moment{&w.minted}, moment{&w.remind}, &w.reminded, moment{&w.ended}, &w.words)
	return w, err
}

func queryWaits(ctx context.Context, db *sql.DB, where string, args ...any) ([]wait, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+waitColumns+" FROM waits "+where, args...) //nolint:gosec // both are this file's constants
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []wait
	for rows.Next() {
		w, err := scanWait(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// waits are all waits, the ended ones too, by key.
func (j *Journal) waits(ctx context.Context) (map[string]wait, error) {
	ws, err := queryWaits(ctx, j.db, "")
	out := make(map[string]wait, len(ws))
	for _, w := range ws {
		out[w.key] = w
	}
	return out, err
}

// end closes the wait of key; its reminder goes with it.
func (j *Journal) end(ctx context.Context, key, words string, at time.Time) error {
	_, err := j.db.ExecContext(ctx, "UPDATE waits SET ended_at = ?, end_words = ?, remind_at = '' WHERE key = ? AND ended_at = ''", stamp(at), words, key)
	return err
}

// endLost writes down that the wait of key ended, whose card of revision this journal does not know (it was lost, or is
// an older copy).
func (j *Journal) endLost(ctx context.Context, key string, revision int64, words string, at time.Time) error {
	_, err := j.db.ExecContext(ctx, `INSERT INTO waits (key, task, revision, asked_revision, idx, sign, minted_at, ended_at, end_words)
		VALUES (?, 0, ?, 0, 0, '', ?, ?, ?) ON CONFLICT (key) DO UPDATE SET revision = excluded.revision, remind_at = '',
		ended_at = excluded.ended_at, end_words = excluded.end_words WHERE excluded.revision > revision`, key, revision, stamp(at), stamp(at), words)
	return err
}

// remind keeps the wait of click c quiet until due and gives the click its outcome r, both or neither. It does
// nothing, and gives the wait as it is, when the click's message is not the wait's newest or it is quiet already.
func (j *Journal) remind(ctx context.Context, c click, due time.Time, r buttonwire.Result, at time.Time) (w wait, ok bool, err error) {
	err = j.tx(ctx, func(tx *sql.Tx) error {
		if w, err = scanWait(tx.QueryRowContext(ctx, "SELECT "+waitColumns+" FROM waits WHERE key = ?", c.offer.key)); err != nil {
			return err
		}
		if w.revision != c.offer.revision || !w.ended.IsZero() || !w.remind.IsZero() {
			return nil
		}
		ok = true
		if _, err := tx.ExecContext(ctx, "UPDATE waits SET remind_at = ? WHERE key = ?", stamp(due), w.key); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, finishClick, r.State, r.Words, stamp(at), c.receipt)
		return err
	})
	return w, ok && err == nil, err
}

// offer is a row of offers.
type offer struct {
	purpose
	key      string
	revision int64
	textHash string
	group    buttonwire.Group
	number   int
	option   string
	reminder waitact.Reminder
	expires  time.Time
	id       string // set while it is minted, never stored
}

// errMoved says that a click changed the wait after it was read.
var errMoved = errors.New("the wait changed meanwhile")

// show stores wait w, which was old when it was read, with the offers minted for it, and forgets the offers and
// messages that are long over. It stores nothing when the wait is not old any more (errMoved): a reminder that a
// click set meanwhile must stand.
func (j *Journal) show(ctx context.Context, old, w wait, offers []offer, forget time.Time) error {
	return j.tx(ctx, func(tx *sql.Tx) error {
		now, err := scanWait(tx.QueryRowContext(ctx, "SELECT "+waitColumns+" FROM waits WHERE key = ?", w.key))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if now.revision != old.revision || !now.remind.Equal(old.remind) || !now.ended.Equal(old.ended) {
			return errMoved
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO waits ("+waitColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			w.key, w.task, w.revision, w.asked, w.idx, w.act, w.expect, w.sign, stamp(w.minted), stamp(w.remind), w.reminded, stamp(w.ended), w.words); err != nil {
			return err
		}
		for _, o := range offers {
			if _, err := tx.ExecContext(ctx, "INSERT INTO offers (hash, "+offerColumns+`)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, hashID(o.id), o.key, o.revision, o.task, o.asked, o.idx, o.act, o.expect, o.textHash, o.group,
				o.number, o.option, o.reminder, stamp(o.expires)); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM offers WHERE expires_at < ?", stamp(forget)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM posted WHERE NOT EXISTS
			(SELECT 1 FROM offers WHERE offers.key = posted.key AND offers.revision = posted.revision)`)
		return err
	})
}

// post records that a message shows a revision this journal has offers of; it leaves out any other.
func (j *Journal) post(ctx context.Context, p buttonwire.Posted) error {
	_, err := j.db.ExecContext(ctx, `INSERT OR IGNORE INTO posted (key, revision, channel, ts)
		SELECT ?1, ?2, ?3, ?4 WHERE EXISTS (SELECT 1 FROM offers WHERE key = ?1 AND revision = ?2)`, p.Key, p.Revision, p.Channel, p.TS)
	return err
}

// click is a row of clicks. It is open until done is set.
type click struct {
	take    buttonwire.Take // Offer is the hash of the offer's id
	receipt string
	state   buttonwire.State
	outcome string
	at      time.Time
	done    time.Time
	offer   offer // what the button was made for; its key is "" when no offer had the hash
	posted  bool  // the click's message was a posted one of the offer's revision
}

func (c click) result() buttonwire.Result {
	return buttonwire.Result{State: c.state, Words: c.outcome, Receipt: c.receipt}
}

const clickColumns = "envelope, receipt, team, user, offer_hash, channel, ts, words, state, outcome, at, done_at, " +
	offerColumns + ", posted"

func scanClick(sc scanner) (c click, err error) {
	t, o := &c.take, &c.offer
	err = sc.Scan(&t.Envelope, &c.receipt, &t.Team, &t.User, &t.Offer, &t.Channel, &t.TS, &t.Text, &c.state, &c.outcome, moment{&c.at}, moment{&c.done},
		&o.key, &o.revision, &o.task, &o.asked, &o.idx, &o.act, &o.expect, &o.textHash, &o.group, &o.number, &o.option, &o.reminder, moment{&o.expires}, &c.posted)
	return c, err
}

// begin writes click c down with the offer it took; first is false when its envelope came before, and got is the
// click it was.
func (j *Journal) begin(ctx context.Context, c click) (got click, first bool, err error) {
	err = j.tx(ctx, func(tx *sql.Tx) error {
		got, err = scanClick(tx.QueryRowContext(ctx, "SELECT "+clickColumns+" FROM clicks WHERE envelope = ?", c.take.Envelope))
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		got, first = c, true
		t, o := c.take, &got.offer
		err = tx.QueryRowContext(ctx, "SELECT "+offerColumns+`, EXISTS (SELECT 1 FROM posted p WHERE p.key = offers.key AND p.revision = offers.revision
			AND p.channel = ? AND p.ts = ?) FROM offers WHERE hash = ?`, t.Channel, t.TS, t.Offer).Scan(&o.key, &o.revision, &o.task, &o.asked, &o.idx,
			&o.act, &o.expect, &o.textHash, &o.group, &o.number, &o.option, &o.reminder, moment{&o.expires}, &got.posted)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO clicks ("+clickColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", t.Envelope, c.receipt, t.Team,
			t.User, t.Offer, t.Channel, t.TS, t.Text, c.state, c.outcome, stamp(c.at), stamp(c.done), o.key, o.revision, o.task, o.asked, o.idx, o.act, o.expect,
			o.textHash, o.group, o.number, o.option, o.reminder, stamp(o.expires), got.posted)
		return err
	})
	return got, first, err
}

// say changes the words of a click that still runs.
func (j *Journal) say(ctx context.Context, receipt, words string) error {
	_, err := j.db.ExecContext(ctx, "UPDATE clicks SET outcome = ? WHERE receipt = ? AND done_at = '' AND outcome <> ?", words, receipt, words)
	return err
}

const finishClick = "UPDATE clicks SET state = ?, outcome = ?, words = '', option = '', done_at = ? WHERE receipt = ? AND done_at = ''"

// finish keeps the outcome of a click and forgets the words typed for it and its option's label; the first outcome stays.
func (j *Journal) finish(ctx context.Context, receipt string, r buttonwire.Result, at time.Time) error {
	_, err := j.db.ExecContext(ctx, finishClick, r.State, r.Words, stamp(at), receipt)
	return err
}

// byReceipt is the click of a receipt; false: there is none.
func (j *Journal) byReceipt(ctx context.Context, receipt string) (click, bool, error) {
	c, err := scanClick(j.db.QueryRowContext(ctx, "SELECT "+clickColumns+" FROM clicks WHERE receipt = ?", receipt))
	if errors.Is(err, sql.ErrNoRows) {
		return click{}, false, nil
	}
	return c, err == nil, err
}

// receipts are those of the clicks on the act of p on the card of key, the reminders aside, whatever became of them.
func (j *Journal) receipts(ctx context.Context, key string, p purpose) ([]string, error) {
	rows, err := j.db.QueryContext(ctx, "SELECT receipt FROM clicks WHERE key = ? AND act = ? AND expect = ? AND grp <> ? ORDER BY at",
		key, p.act, p.expect, buttonwire.GroupRemind)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// open are the clicks without an outcome, oldest first.
func (j *Journal) open(ctx context.Context) ([]click, error) {
	rows, err := j.db.QueryContext(ctx, "SELECT "+clickColumns+" FROM clicks WHERE done_at = '' ORDER BY at")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []click
	for rows.Next() {
		c, err := scanClick(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
