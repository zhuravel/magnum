package alertspool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// recordFields are the fields of a record of contract v1, each present in
// every file.
var recordFields = []string{"v", "at", "daemon", "kind", "tool", "reason", "until", "pct", "cap", "count", "pr"}

// Check validates a record file's bytes against contract v1 the way the
// watcher reads it: one JSON object with exactly the contract's fields,
// version 1, RFC 3339 UTC times, the enums, the tool's pattern, and numbers
// in their ranges (a bool or a string is no number, a fraction no count or
// PR). It is the golden fixtures' test and what a new field must be added
// to.
func Check(data []byte) error {
	_, _, err := parse(data)
	return err
}

// parse is the record in data and its daemon, held to contract v1 as Check
// holds it.
func parse(data []byte) (Record, Daemon, error) {
	if len(data) > MaxRecordBytes {
		return Record{}, "", refuse("%d bytes, over %d", len(data), MaxRecordBytes)
	}
	m, err := object(data)
	if err != nil {
		return Record{}, "", err
	}
	if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, slices.Sorted(slices.Values(recordFields))) {
		return Record{}, "", refuse("fields %s, want %s", strings.Join(keys, ","), strings.Join(recordFields, ","))
	}
	r := Record{}
	var d Daemon
	if err := common(m, &r.At, &d); err != nil {
		return Record{}, "", err
	}
	if err := fields(m, &r); err != nil {
		return Record{}, "", err
	}
	return r, d, r.check()
}

// fields decodes the record's fields after v, at and daemon into r.
func fields(m map[string]json.RawMessage, r *Record) error {
	var err error
	var kind, tool, reason, until *string
	for name, dst := range map[string]**string{"kind": &kind, "tool": &tool, "reason": &reason, "until": &until} {
		if err := strict(m[name], dst); err != nil {
			return refuse("%s: %v", name, err)
		}
	}
	if kind == nil {
		return refuse("kind is null")
	}
	r.Kind = Kind(*kind)
	if tool != nil {
		if *tool == "" {
			return refuse("tool is empty, not null")
		}
		r.Tool = *tool
	}
	if reason != nil {
		if *reason == "" {
			return refuse("reason is empty, not null")
		}
		r.Reason = Reason(*reason)
	}
	if until != nil {
		if r.Until, err = parseStamp(*until); err != nil {
			return refuse("until: %v", err)
		}
	}
	for name, dst := range map[string]**float64{"pct": &r.Pct, "cap": &r.Cap} {
		if err := number(m[name], dst); err != nil {
			return refuse("%s: %v", name, err)
		}
	}
	for name, dst := range map[string]**int{"count": &r.Count, "pr": &r.PR} {
		if err := integer(m[name], dst); err != nil {
			return refuse("%s: %v", name, err)
		}
	}
	return nil
}

// CheckHeartbeat validates a heartbeat file's bytes: exactly v, at, daemon
// and tick, a whole number.
func CheckHeartbeat(data []byte) error {
	m, err := object(data)
	if err != nil {
		return err
	}
	if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, []string{"at", "daemon", "tick", "v"}) {
		return refuse("heartbeat fields %s", strings.Join(keys, ","))
	}
	var at time.Time
	var d Daemon
	if err := common(m, &at, &d); err != nil {
		return err
	}
	var tick *int
	if err := integer(m["tick"], &tick); err != nil || tick == nil || *tick < 0 {
		return refuse("tick is no whole number")
	}
	return nil
}

// object decodes data as one JSON object and nothing after it.
func object(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var m map[string]json.RawMessage
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, refuse("not a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, refuse("bytes after the object")
	}
	return m, nil
}

// common checks v, at and daemon.
func common(m map[string]json.RawMessage, at *time.Time, d *Daemon) error {
	var v *int
	if err := integer(m["v"], &v); err != nil || v == nil || *v != Version {
		return refuse("v is not %d", Version)
	}
	var s, daemon *string
	if err := strict(m["at"], &s); err != nil || s == nil {
		return refuse("at is no string")
	}
	t, err := parseStamp(*s)
	if err != nil {
		return refuse("at: %v", err)
	}
	*at = t
	if err := strict(m["daemon"], &daemon); err != nil || daemon == nil || (*daemon != string(Review) && *daemon != string(Factory)) {
		return refuse("daemon is not review or factory")
	}
	*d = Daemon(*daemon)
	return nil
}

// parseStamp reads the contract's time: RFC 3339 in UTC, whole seconds,
// as stamp writes it.
func parseStamp(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	if stamp(t) != s {
		return time.Time{}, fmt.Errorf("%q is not RFC 3339 UTC in whole seconds", s)
	}
	return t, nil
}

// strict decodes raw (a string or null) into dst.
func strict(raw json.RawMessage, dst **string) error {
	if string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("not a string")
	}
	*dst = &s
	return nil
}

// number decodes raw (a JSON number or null) into dst.
func number(raw json.RawMessage, dst **float64) error {
	if string(raw) == "null" {
		return nil
	}
	if !isNumber(raw) {
		return fmt.Errorf("not a number")
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	*dst = &f
	return nil
}

// integer decodes raw (a whole JSON number or null) into dst.
func integer(raw json.RawMessage, dst **int) error {
	if string(raw) == "null" {
		return nil
	}
	if !isNumber(raw) || bytes.ContainsAny(raw, ".eE") {
		return fmt.Errorf("not a whole number")
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*dst = &n
	return nil
}

// isNumber reports whether raw is a JSON number: not a bool, a string or
// null.
func isNumber(raw json.RawMessage) bool {
	return len(raw) > 0 && (raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'))
}
