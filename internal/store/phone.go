package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// The record of the must-act alerts sent to the phone ([herdr]
// urgent_push): an event per try, and since when the channel fails. The
// daemon and the nudge job both write it; it never holds a message's text.
const (
	// EventPhoneAlert is one try of one alert: data {"alert","key","try",
	// "result"} (PhoneTry).
	EventPhoneAlert = "phone.alert"
	// EventPhoneFailed is written when an alert's tries all failed: data
	// {"alert","key","try","result"} of the last one.
	EventPhoneFailed = "phone.failed"
	// KVPhoneFailed holds PhoneFailure while the phone channel fails: from
	// an alert whose tries all failed until one is accepted.
	KVPhoneFailed = "phone.failed"
)

// phoneAccepted is the one result that says the message reached the server
// (notify.PhoneAccepted).
const phoneAccepted = "accepted"

// PhoneTry is one try of one alert: what alerts (needyou.AlertLogin and the
// others), its key ("pause:claude", "example/shop#7", "daemon:review"),
// which try of its step it was (from 1) and how it ended ("accepted",
// "refused", "timed_out", "program_missing").
type PhoneTry struct {
	Alert  string `json:"alert"`
	Key    string `json:"key"`
	Try    int    `json:"try"`
	Result string `json:"result"`
}

// PhoneFailure is since when the phone channel fails, when the last step
// whose tries all failed ended (zero in a row of an older build, until the
// next such step) and how.
type PhoneFailure struct {
	Since  time.Time `json:"since"`
	Last   time.Time `json:"last,omitzero"`
	Result string    `json:"result"`
}

// ParsePhoneFailure reads a KVPhoneFailed value; false for "" and anything
// else.
func ParsePhoneFailure(v string) (PhoneFailure, bool) {
	var f PhoneFailure
	if json.Unmarshal([]byte(v), &f) != nil || f.Since.IsZero() {
		return PhoneFailure{}, false
	}
	return f, true
}

// phoneFails records a failed step: a failure that goes on keeps its start
// and takes the step's time and result, unless the other daemon wrote a later
// one meanwhile. A row that is no JSON, which ParsePhoneFailure reads as no
// failure, is replaced.
const phoneFails = `INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET updated_at = excluded.updated_at,
	value = CASE WHEN json_valid(kv.value) THEN json_set(kv.value, '$.last', json_extract(excluded.value, '$.last'),
		'$.result', json_extract(excluded.value, '$.result')) ELSE excluded.value END
	WHERE excluded.updated_at >= kv.updated_at`

// RecordPhoneTries is WritePhoneTries on s.
func (s *Store) RecordPhoneTries(ctx context.Context, tries []PhoneTry, gaveUp bool) error {
	return WritePhoneTries(ctx, s.db, s.now(), tries, gaveUp)
}

// WritePhoneTries appends the event of each of tries, the alerts one message
// covered, at at. An accepted one ends the channel's failure; gaveUp says it
// was the last of a step's tries, which starts it or goes on with it (its
// last step and result). It uses only columns
// every schema has, so the nudge job writes a registry of any version.
func WritePhoneTries(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, at time.Time, tries []PhoneTry, gaveUp bool) error {
	event := func(kind, level string, t PhoneTry) error {
		data, err := json.Marshal(t)
		if err != nil {
			return err
		}
		_, err = db.ExecContext(ctx, "INSERT INTO events (at, level, kind, message, data_json) VALUES (?, ?, ?, ?, ?)",
			FormatTime(at), level, kind, fmt.Sprintf("phone alert %s, try %d: %s", t.Alert, t.Try, t.Result), string(data))
		return err
	}
	for _, t := range tries {
		level := "info"
		if t.Result != phoneAccepted {
			level = "warn"
		}
		if err := event(EventPhoneAlert, level, t); err != nil {
			return fmt.Errorf("record phone alert: %w", err)
		}
	}
	if len(tries) == 0 {
		return nil
	}
	last := tries[len(tries)-1]
	var err error
	switch {
	case last.Result == phoneAccepted:
		_, err = db.ExecContext(ctx, "DELETE FROM kv WHERE key = ?", KVPhoneFailed)
	case gaveUp:
		if err = event(EventPhoneFailed, "warn", last); err != nil {
			break
		}
		v, _ := json.Marshal(PhoneFailure{Since: at.UTC(), Last: at.UTC(), Result: last.Result})
		_, err = db.ExecContext(ctx, phoneFails, KVPhoneFailed, string(v), FormatTime(at))
	}
	if err != nil {
		return fmt.Errorf("record the phone channel: %w", err)
	}
	return nil
}

// PhoneHeard is when the phone's server took a message, by the alert's key,
// since since (EventPhoneAlert), whoever sent it. It reads only columns
// every schema has.
func PhoneHeard(ctx context.Context, db interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, since time.Time) (map[string][]time.Time, error) {
	rows, err := db.QueryContext(ctx, "SELECT at, data_json FROM events WHERE kind = ? AND at >= ? ORDER BY at", EventPhoneAlert, FormatTime(since))
	if err != nil {
		return nil, fmt.Errorf("read the phone's record: %w", err)
	}
	defer rows.Close()
	out := map[string][]time.Time{}
	for rows.Next() {
		var at, data string
		var t PhoneTry
		if err := rows.Scan(&at, &data); err != nil {
			return nil, fmt.Errorf("read the phone's record: %w", err)
		}
		if when, err := ParseTime(at); err == nil && json.Unmarshal([]byte(data), &t) == nil && t.Result == phoneAccepted {
			out[t.Key] = append(out[t.Key], when)
		}
	}
	return out, rows.Err()
}

// PhoneHeard is the function PhoneHeard on s.
func (s *Store) PhoneHeard(ctx context.Context, since time.Time) (map[string][]time.Time, error) {
	return PhoneHeard(ctx, s.db, since)
}
