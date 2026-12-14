package store

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// What `magnum registry rehome` changes in a registry of magnum's schema
// (the review registry, the factory's agents store) that moved to another
// machine with both daemons stopped: the ids of the old machine's pane
// server, its slots and checkouts, the data-dir paths of its rows. The CLI
// (internal/cli/registry.go) decides the plan; Rehome writes it in one
// transaction.

// KVRehomed is the record of the registry's last rehome (Rehomed as JSON).
// A rehome run again with the same prefixes finds it and is refused once
// the registry was written to since (RehomeWrites): a daemon ran on it, and
// a second rehome would remove the slots it made and forget its panes.
const KVRehomed = "registry.rehomed"

// KindRehome is the kind of the events Rehome writes, one per table it
// changed.
const KindRehome = "registry.rehome"

// Rehomed is KVRehomed's value: the data-dir prefixes of the last rehome
// and when it ran.
type Rehomed struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

// PrefixMap rewrites a path prefix: a path that is From, or under it, is
// the same path under To. From and To are clean absolute paths.
type PrefixMap struct{ From, To string }

// MapPath is p with the prefix of the map that holds it replaced, the
// longest From first; a From matches p itself or a parent of p, never a
// sibling that shares its letters (/a/b holds /a/b/c, not /a/bc). ok is
// false, and p unchanged, when no map holds it.
func MapPath(p string, maps []PrefixMap) (string, bool) {
	for _, m := range longestFirst(maps) {
		if p == m.From {
			return m.To, true
		}
		if rest, ok := strings.CutPrefix(p, m.From+"/"); ok {
			return m.To + "/" + rest, true
		}
	}
	return p, false
}

// MapPathList is list, folders joined by ":" (a PATH), with each folder
// mapped by MapPath.
func MapPathList(list string, maps []PrefixMap) string {
	dirs := strings.Split(list, ":")
	for i, d := range dirs {
		dirs[i], _ = MapPath(d, maps)
	}
	return strings.Join(dirs, ":")
}

// longestFirst is maps sorted by the length of From, longest first.
func longestFirst(maps []PrefixMap) []PrefixMap {
	out := slices.Clone(maps)
	slices.SortStableFunc(out, func(a, b PrefixMap) int { return cmp.Compare(len(b.From), len(a.From)) })
	return out
}

// PathColumn is a column of magnum's schema that holds a path of the
// machine the registry runs on.
type PathColumn struct{ Table, Column string }

// String is "table.column".
func (c PathColumn) String() string { return c.Table + "." + c.Column }

// PathColumns are the columns of magnum's schema that hold a machine path
// the daemons act on: a run's report folder (the fix loop, late results and
// whiteboards read it), a proposal's scratch and run folders, a critique's
// run folder, a session's working directory (a dead launch's replacement
// starts there), an assignment's checkout and a repository's clone. Rehome
// rewrites their prefixes; the reverse's check holds them to the machine's
// roots. A slot's path and main clone are not here: a rehome marks the
// slots removed, or restores them from the frozen registry, and never
// rewrites them. History (events, prompts, results) keeps its paths.
var PathColumns = []PathColumn{
	{"runs", "report_path"},
	{"notes_proposals", "scratch"},
	{"learn_proposals", "scratch"},
	{"learn_proposals", "run_dir"},
	{"notes_critiques", "run_dir"},
	{"sessions", "cwd"},
	{"assignments", "path"},
	{"repos", "clone_path"},
}

// RehomePlan is what Rehome changes.
type RehomePlan struct {
	// Maps rewrite the prefixes of PathColumns and of the EnvPathKeys
	// values of sessions.env_json: the data dir first of all.
	Maps []PrefixMap
	// EnvPathKeys are the variables of sessions.env_json whose values are
	// machine paths magnum wrote there.
	EnvPathKeys []string
	// EnvListKeys are the variables of sessions.env_json whose values are
	// lists of folders joined by ":" (PATH), mapped folder by folder.
	EnvListKeys []string
	// Panes is the kv herdr.panes record to write (the new machine's
	// endpoint, unbound); "" leaves the record as it is.
	Panes string
	// DropKV are globs of kv keys to delete: the routed bindings and the
	// moves of panes that wait, which name the old machine's servers.
	DropKV []string
	// Restore, when set, restores the slots from a frozen registry of the
	// machine the registry goes back to (the reverse); nil marks every pool
	// and per-PR slot removed.
	Restore *SlotRestore
	// HoldProposals moves the learn proposals that would land by
	// themselves (gating, passed) to held, for the operator, and expires
	// the notes proposals that wait (pending, applying): their worktrees
	// and scratch are on the other machine, and nothing the other machine
	// proposed lands here unseen.
	HoldProposals bool
	// From and To are the data-dir prefixes, recorded in KVRehomed and the
	// events.
	From, To string
}

// SlotRestore is the frozen registry's slots, every row, and its open
// assignments, each as its columns' values.
type SlotRestore struct {
	Slots       []Row
	Assignments []Row
}

// Row is one row of a table: its column names and values, in one order.
type Row struct {
	Columns []string
	Values  []any
}

// RehomeCount is how many rows of Table a rehome changed, and how.
type RehomeCount struct {
	Table string
	What  string
	Rows  int64
}

// rehomeReason is the end reason of the assignments a rehome closes and
// the result of the requests it fails.
const rehomeReason = "rehome: the registry moved to another machine"

// Rehome writes p in one transaction and returns what it changed, a count
// per table and change (none for a change of no row). It writes one event
// (KindRehome) per table it changed and, when it changed anything, the
// record KVRehomed. Run again it changes nothing: the ids are forgotten,
// the slots removed (or restored), no path is under a From any more (the
// CLI refuses a To under a From), no request is pending. Every step is a
// write of the registry alone: no file, folder or database is touched.
func (s *Store) Rehome(ctx context.Context, p RehomePlan) ([]RehomeCount, error) {
	var counts []RehomeCount
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		add := func(table, what string, n int64) {
			if n > 0 {
				counts = append(counts, RehomeCount{Table: table, What: what, Rows: n})
			}
		}
		steps := []func(context.Context, *sql.Tx, time.Time, func(string, string, int64)) error{
			rehomePanes(p), rehomeKV(p), rehomeSlotsStep(p), rehomePaths(p), rehomeEnv(p), rehomeRequests, rehomeProposals(p),
		}
		for _, step := range steps {
			if err := step(ctx, tx, now, add); err != nil {
				return err
			}
		}
		if len(counts) == 0 {
			return nil
		}
		return s.rehomeRecord(ctx, tx, now, p, counts)
	})
	if err != nil {
		return nil, fmt.Errorf("rehome: %w", err)
	}
	return counts, nil
}

// rehomeRecord writes an event per table of counts and KVRehomed.
func (s *Store) rehomeRecord(ctx context.Context, tx *sql.Tx, now time.Time, p RehomePlan, counts []RehomeCount) error {
	byTable := map[string][]RehomeCount{}
	var tables []string
	for _, c := range counts {
		if _, ok := byTable[c.Table]; !ok {
			tables = append(tables, c.Table)
		}
		byTable[c.Table] = append(byTable[c.Table], c)
	}
	for _, t := range tables {
		var parts []string
		var rows int64
		for _, c := range byTable[t] {
			parts = append(parts, fmt.Sprintf("%d %s", c.Rows, c.What))
			rows += c.Rows
		}
		data, _ := json.Marshal(map[string]any{"table": t, "rows": rows, "from": p.From, "to": p.To})
		msg := fmt.Sprintf("rehome from %s to %s: %s: %s", p.From, p.To, t, strings.Join(parts, ", "))
		if _, err := s.appendEvent(ctx, tx, Event{At: now, Kind: KindRehome, Message: msg, Data: data}); err != nil {
			return err
		}
	}
	rec, _ := json.Marshal(Rehomed{From: p.From, To: p.To, At: now.UTC()})
	_, err := tx.ExecContext(ctx, `INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, KVRehomed, string(rec), FormatTime(now))
	return err
}

type rehomeStep = func(context.Context, *sql.Tx, time.Time, func(string, string, int64)) error

// rehomePanes forgets every session's pane ids and moves the starting and
// live ones to lost, as ForgetHerdrIDs does: the old machine's server
// numbered them. A lost row keeps its conversation and resumes by it.
func rehomePanes(RehomePlan) rehomeStep {
	return func(ctx context.Context, tx *sql.Tx, _ time.Time, add func(string, string, int64)) error {
		live := sqlStrings(liveSessionStates)
		n, err := execN(ctx, tx, "UPDATE sessions SET herdr_workspace_id = NULL, herdr_tab_id = NULL, herdr_pane_id = NULL,"+
			" state = CASE WHEN state IN ("+live+") THEN ? ELSE state END"+
			" WHERE "+herdrIDsRecorded+" OR state IN ("+live+")", SessionLost)
		add("sessions", "pane ids forgotten (live ones lost)", n)
		return err
	}
}

// rehomeKV deletes the keys of p.DropKV and writes p.Panes.
func rehomeKV(p RehomePlan) rehomeStep {
	return func(ctx context.Context, tx *sql.Tx, now time.Time, add func(string, string, int64)) error {
		var dropped int64
		for _, glob := range p.DropKV {
			n, err := execN(ctx, tx, "DELETE FROM kv WHERE key GLOB ?", glob)
			if err != nil {
				return err
			}
			dropped += n
		}
		add("kv", "bindings and moves of panes dropped", dropped)
		if p.Panes == "" {
			return nil
		}
		n, err := execN(ctx, tx, `INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
WHERE kv.value IS NOT excluded.value`, KVHerdrPanes, p.Panes, FormatTime(now))
		add("kv", KVHerdrPanes+" set", n)
		return err
	}
}

// rehomeSlotsStep marks every pool and per-PR slot removed and closes their
// open assignments (no folder or database is touched: they are the other
// machine's), or, with p.Restore, restores the frozen registry's slots.
func rehomeSlotsStep(p RehomePlan) rehomeStep {
	return func(ctx context.Context, tx *sql.Tx, now time.Time, add func(string, string, int64)) error {
		if p.Restore != nil {
			return restoreSlots(ctx, tx, now, *p.Restore, add)
		}
		at := FormatTime(now)
		kinds := sqlStrings([]string{SlotKindPool, SlotKindPerPR})
		n, err := execN(ctx, tx, "UPDATE assignments SET ended_at = ?, end_reason = ? WHERE ended_at IS NULL AND slot_id IN "+
			"(SELECT id FROM slots WHERE kind IN ("+kinds+") AND state <> ?)", at, rehomeReason, SlotRemoved)
		if err != nil {
			return err
		}
		add("assignments", "open ones closed", n)
		n, err = execN(ctx, tx, "UPDATE slots SET state = ?, pr_id = NULL, pinned = 0, hold_reason = NULL, updated_at = ?"+
			" WHERE kind IN ("+kinds+") AND state <> ?", SlotRemoved, at, SlotRemoved)
		add("slots", "marked removed (no folder or database touched)", n)
		return err
	}
}

// restoreSlots restores the frozen registry's slots and open assignments:
// it closes the open assignments the frozen registry does not have, marks
// the slots it does not have removed (their PRs freed), and writes every
// frozen slot row and open assignment over the row of its id (or adds it)
// where the two differ. Run again, it changes nothing.
func restoreSlots(ctx context.Context, tx *sql.Tx, now time.Time, r SlotRestore, add func(string, string, int64)) error {
	at := FormatTime(now)
	slotIDs, err := rowIDs("slots", r.Slots)
	if err != nil {
		return err
	}
	openIDs, err := rowIDs("assignments", r.Assignments)
	if err != nil {
		return err
	}
	n, err := execN(ctx, tx, "UPDATE assignments SET ended_at = ?, end_reason = ? WHERE ended_at IS NULL"+notIn(openIDs),
		append([]any{at, rehomeReason}, openIDs...)...)
	if err != nil {
		return err
	}
	add("assignments", "open ones closed", n)
	n, err = execN(ctx, tx, "UPDATE slots SET state = ?, pr_id = NULL, pinned = 0, hold_reason = NULL, updated_at = ?"+
		" WHERE (state <> ? OR pr_id IS NOT NULL)"+notIn(slotIDs), append([]any{SlotRemoved, at, SlotRemoved}, slotIDs...)...)
	if err != nil {
		return err
	}
	add("slots", "of this registry's own marked removed (no folder or database touched)", n)
	slots, err := differing(ctx, tx, "slots", r.Slots)
	if err != nil {
		return err
	}
	// A PR is on one slot at most (slots_pr): free the PRs of the rows
	// about to be written first, so that no order of the writes trips it.
	if ids, _ := rowIDs("slots", slots); len(ids) > 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET pr_id = NULL WHERE id IN ("+placeholders(len(ids))+")", ids...); err != nil {
			return err
		}
	}
	if n, err = writeRows(ctx, tx, "slots", slots); err != nil {
		return err
	}
	add("slots", "restored from the frozen registry", n)
	open, err := differing(ctx, tx, "assignments", r.Assignments)
	if err != nil {
		return err
	}
	n, err = writeRows(ctx, tx, "assignments", open)
	add("assignments", "open ones of the frozen registry restored", n)
	return err
}

// notIn is " AND id NOT IN (?, ...)" for ids, "" for none.
func notIn(ids []any) string {
	if len(ids) == 0 {
		return ""
	}
	return " AND id NOT IN (" + placeholders(len(ids)) + ")"
}

// rowIDs are the ids of rows, each of which must have one and a value per
// column.
func rowIDs(table string, rows []Row) ([]any, error) {
	ids := make([]any, 0, len(rows))
	for _, row := range rows {
		id, ok := row.value("id")
		if !ok || id == nil || len(row.Columns) != len(row.Values) {
			return nil, fmt.Errorf("a frozen %s row has no id or a value per column", table)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// differing are the rows of want whose row of the same id in table is
// absent or holds other values.
func differing(ctx context.Context, tx *sql.Tx, table string, want []Row) ([]Row, error) {
	var out []Row
	for _, row := range want {
		id, _ := row.value("id")
		cur, err := readRows(ctx, tx, "SELECT * FROM "+quoteIdent(table)+" WHERE id = ?", id)
		if err != nil {
			return nil, fmt.Errorf("read %s %v: %w", table, id, err)
		}
		if len(cur) != 1 || !sameRow(cur[0], row) {
			out = append(out, row)
		}
	}
	return out, nil
}

// sameRow says whether a and b hold the same value in every column of b.
func sameRow(a, b Row) bool {
	for i, c := range b.Columns {
		v, ok := a.value(c)
		if !ok || !sameValue(v, b.Values[i]) {
			return false
		}
	}
	return true
}

// sameValue compares two values SQLite returned.
func sameValue(a, b any) bool {
	ab, aBytes := a.([]byte)
	bb, bBytes := b.([]byte)
	switch {
	case aBytes && bBytes:
		return bytes.Equal(ab, bb)
	case aBytes || bBytes:
		return false
	}
	return a == b
}

// value is the value of column name.
func (r Row) value(name string) (any, bool) {
	i := slices.Index(r.Columns, name)
	if i < 0 || i >= len(r.Values) {
		return nil, false
	}
	return r.Values[i], true
}

// writeRows writes each row over the row of table with its id, or adds it
// when there is none, and returns how many it wrote.
func writeRows(ctx context.Context, tx *sql.Tx, table string, rows []Row) (int64, error) {
	var n int64
	for _, row := range rows {
		id, _ := row.value("id")
		var set []string
		for _, c := range row.Columns {
			set = append(set, quoteIdent(c)+" = ?")
		}
		res, err := tx.ExecContext(ctx, "UPDATE "+quoteIdent(table)+" SET "+strings.Join(set, ", ")+" WHERE id = ?", append(slices.Clone(row.Values), id)...)
		if err != nil {
			return n, fmt.Errorf("restore %s %v: %w", table, id, err)
		}
		if k, _ := res.RowsAffected(); k == 0 {
			cols := make([]string, len(row.Columns))
			for i, c := range row.Columns {
				cols[i] = quoteIdent(c)
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+quoteIdent(table)+" ("+strings.Join(cols, ", ")+") VALUES ("+
				placeholders(len(cols))+")", row.Values...); err != nil {
				return n, fmt.Errorf("restore %s %v: %w", table, id, err)
			}
		}
		n++
	}
	return n, nil
}

// quoteIdent quotes an SQL identifier.
func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// rehomePaths rewrites the prefixes of PathColumns by p.Maps.
func rehomePaths(p RehomePlan) rehomeStep {
	return func(ctx context.Context, tx *sql.Tx, _ time.Time, add func(string, string, int64)) error {
		if len(p.Maps) == 0 {
			return nil
		}
		for _, c := range PathColumns {
			n, err := rewriteColumn(ctx, tx, c, p.Maps)
			if err != nil {
				return err
			}
			add(c.Table, c.Column+" rewritten", n)
		}
		return nil
	}
}

// rewriteColumn maps the values of column c by maps and returns how many
// rows changed.
func rewriteColumn(ctx context.Context, tx *sql.Tx, c PathColumn, maps []PrefixMap) (int64, error) {
	col, table := quoteIdent(c.Column), quoteIdent(c.Table)
	vals, err := rowStrings(ctx, tx, "SELECT rowid, "+col+" FROM "+table+" WHERE "+col+" IS NOT NULL AND "+col+" <> ''")
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", c, err)
	}
	var n int64
	for _, r := range vals {
		to, ok := MapPath(r.v, maps)
		if !ok || to == r.v {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+col+" = ? WHERE rowid = ?", to, r.id); err != nil {
			return 0, fmt.Errorf("rewrite %s: %w", c, err)
		}
		n++
	}
	return n, nil
}

// rowString is one row of rowStrings.
type rowString struct {
	id int64
	v  string
}

// rowStrings is every row of query, whose two columns are a rowid and a
// string.
func rowStrings(ctx context.Context, q Querier, query string, args ...any) ([]rowString, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rowString
	for rows.Next() {
		var r rowString
		if err := rows.Scan(&r.id, &r.v); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// rehomeEnv maps the values of p.EnvPathKeys in every session's env_json
// by p.Maps.
func rehomeEnv(p RehomePlan) rehomeStep {
	return func(ctx context.Context, tx *sql.Tx, _ time.Time, add func(string, string, int64)) error {
		if len(p.Maps) == 0 || len(p.EnvPathKeys)+len(p.EnvListKeys) == 0 {
			return nil
		}
		envs, err := rowStrings(ctx, tx, "SELECT rowid, env_json FROM sessions WHERE env_json <> '{}'")
		if err != nil {
			return fmt.Errorf("read sessions.env_json: %w", err)
		}
		var n int64
		for _, r := range envs {
			raw, moved := mapEnvPaths(r.v, p.EnvPathKeys, p.EnvListKeys, p.Maps)
			if !moved {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE sessions SET env_json = ? WHERE rowid = ?", raw, r.id); err != nil {
				return fmt.Errorf("rewrite sessions.env_json: %w", err)
			}
			n++
		}
		add("sessions", "env_json paths rewritten", n)
		return nil
	}
}

// mapEnvPaths is env_json raw with the values of keys mapped by maps, and
// those of listKeys folder by folder, and whether any moved. One that is not
// a JSON object is left: the reverse's check refuses it, and nothing of it
// is a path to map.
func mapEnvPaths(raw string, keys, listKeys []string, maps []PrefixMap) (string, bool) {
	var env map[string]any
	if json.Unmarshal([]byte(raw), &env) != nil {
		return raw, false
	}
	moved := false
	for _, k := range keys {
		if v, ok := env[k].(string); ok {
			if to, ok := MapPath(v, maps); ok && to != v {
				env[k], moved = to, true
			}
		}
	}
	for _, k := range listKeys {
		if v, ok := env[k].(string); ok {
			if to := MapPathList(v, maps); to != v {
				env[k], moved = to, true
			}
		}
	}
	if !moved {
		return raw, false
	}
	b, err := json.Marshal(env)
	if err != nil {
		return raw, false
	}
	return string(b), true
}

// rehomeRequests fails the requests that wait for a daemon: the other
// machine's CLI asked them of a daemon that will not run there again, and
// their payloads name its paths.
func rehomeRequests(ctx context.Context, tx *sql.Tx, now time.Time, add func(string, string, int64)) error {
	n, err := execN(ctx, tx, "UPDATE requests SET state = ?, result = ?, handled_at = ? WHERE state = ?",
		RequestFailed, rehomeReason+"; ask again", FormatTime(now), RequestPending)
	add("requests", "pending ones failed", n)
	return err
}

// rehomeProposals is RehomePlan.HoldProposals.
func rehomeProposals(p RehomePlan) rehomeStep {
	return func(ctx context.Context, tx *sql.Tx, now time.Time, add func(string, string, int64)) error {
		if !p.HoldProposals {
			return nil
		}
		at := FormatTime(now)
		n, err := execN(ctx, tx, "UPDATE learn_proposals SET state = ?, waiting_since = COALESCE(waiting_since, ?) WHERE state IN (?, ?)",
			LearnHeld, at, LearnGating, LearnPassed)
		if err != nil {
			return err
		}
		add("learn_proposals", "held for the operator", n)
		n, err = execN(ctx, tx, "UPDATE notes_proposals SET state = ?, decided_at = ?, decided_by = ?, reason = ? WHERE state IN (?, ?)",
			ProposalExpired, at, DecidedByMagnum, "made on another machine before the registry came back; curate again", ProposalPending, ProposalApplying)
		add("notes_proposals", "waiting ones expired", n)
		return err
	}
}

// execN runs q and returns the rows it changed.
func execN(ctx context.Context, tx *sql.Tx, q string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RehomeWrites is ReadRehome of the registry.
func (s *Store) RehomeWrites(ctx context.Context) (Rehomed, bool, int64, error) {
	return ReadRehome(ctx, s.db)
}

// ReadRehome reads the last rehome of the registry q reads (KVRehomed;
// false for none) and counts the rows written after it: slots changed,
// sessions started and runs made since. The CLI refuses a rehome of a
// registry put elsewhere than its --from-data, and one run again once
// they are not zero.
func ReadRehome(ctx context.Context, q Querier) (Rehomed, bool, int64, error) {
	var v string
	switch err := q.QueryRowContext(ctx, "SELECT value FROM kv WHERE key = ?", KVRehomed).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return Rehomed{}, false, 0, nil
	case err != nil:
		return Rehomed{}, false, 0, fmt.Errorf("read kv %s: %w", KVRehomed, err)
	}
	var rec Rehomed
	if err := json.Unmarshal([]byte(v), &rec); err != nil || rec.At.IsZero() {
		return Rehomed{}, false, 0, fmt.Errorf("kv %s holds no record of a rehome", KVRehomed)
	}
	at := FormatTime(rec.At)
	var n int64
	err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM slots WHERE updated_at > ?) +
(SELECT count(*) FROM sessions WHERE started_at > ?) + (SELECT count(*) FROM runs WHERE created_at > ?)`, at, at, at).Scan(&n)
	if err != nil {
		return rec, true, 0, fmt.Errorf("rows written since the rehome: %w", err)
	}
	return rec, true, n, nil
}
