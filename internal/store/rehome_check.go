package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

// The reads of `magnum registry rehome --verify`, the check of a registry
// that comes back from another machine before this machine's daemons open
// it: SQLite's own check, the schema against a freshly migrated one of this
// build, the paths and the pane variables its rows hold. They read any
// SQLite file of either schema (the factory registry's too) over
// OpenReadOnly and write nothing.

// Querier is what the reads take: a *sql.DB or a *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// OpenReadOnly opens the SQLite file at path for reads alone: mode=ro (the
// file is never created), trusted_schema off (no function that a trigger or
// a view of the file names runs while it is read), query_only, one
// connection. It neither migrates the file nor checks its schema.
func OpenReadOnly(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: path,
		RawQuery: "mode=ro&_pragma=trusted_schema(0)&_pragma=query_only(1)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// CopyInto copies the SQLite file at src into dst, an absent or empty
// file, with VACUUM INTO over a connection opened mode=ro with
// trusted_schema off (VACUUM INTO is refused under query_only): one read
// transaction, so the copy is consistent, and a writer in WAL mode never
// waits for it.
func CopyInto(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: src,
		RawQuery: "mode=ro&_pragma=trusted_schema(0)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	return nil
}

// IntegrityCheck is nil when SQLite's PRAGMA integrity_check finds the
// database whole, else the problems it names.
func IntegrityCheck(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("integrity_check: %w", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return fmt.Errorf("integrity_check: %w", err)
		}
		lines = append(lines, s)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("integrity_check: %w", err)
	}
	if len(lines) == 1 && lines[0] == "ok" {
		return nil
	}
	return fmt.Errorf("integrity_check: %q", strings.Join(lines, "; ")) // names the copy chose
}

// UserVersion is the file's PRAGMA user_version: its schema version.
func UserVersion(ctx context.Context, q Querier) (int, error) {
	var v int
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	return v, nil
}

// SchemaObject is one row of sqlite_schema: a table, an index, a trigger
// or a view, with the SQL that made it.
type SchemaObject struct{ Type, Name, Table, SQL string }

// String is "type name", the name quoted (a copy chose it), and the type
// too when it is none of SQLite's four.
func (o SchemaObject) String() string {
	t := o.Type
	if !slices.Contains([]string{"table", "index", "trigger", "view"}, t) {
		t = strconv.Quote(t)
	}
	return t + " " + strconv.Quote(o.Name)
}

// SchemaObjects are every row of the database's sqlite_master, by type and
// name, but the ones SQLite makes by itself where the file's history may
// differ from a fresh migration's and that run nothing: the automatic
// indexes of UNIQUE and PRIMARY KEY constraints (sqlite_autoindex_*, with no
// SQL), and the tables sqlite_sequence and ANALYZE's sqlite_stat1 to
// sqlite_stat4 when their SQL, its blanks collapsed, makes an ordinary table
// (sqliteOwnTable). A trigger or a view is never skipped, whatever its name:
// writable_schema lets a file hold one named sqlite_*, which CREATE refuses,
// and it fires all the same. The SQL of each is compared with its runs of
// blanks made one space.
func SchemaObjects(ctx context.Context, q Querier) ([]SchemaObject, error) {
	rows, err := q.QueryContext(ctx, `SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master
WHERE NOT (type = 'index' AND name LIKE 'sqlite\_autoindex\_%' ESCAPE '\' AND sql IS NULL)
ORDER BY type, name`)
	if err != nil {
		return nil, fmt.Errorf("read the schema: %w", err)
	}
	defer rows.Close()
	var out []SchemaObject
	for rows.Next() {
		var o SchemaObject
		if err := rows.Scan(&o.Type, &o.Name, &o.Table, &o.SQL); err != nil {
			return nil, fmt.Errorf("read the schema: %w", err)
		}
		o.SQL = strings.Join(strings.Fields(o.SQL), " ")
		if !sqliteOwnTable(o) {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

// sqliteOwnTable reports whether o is one of the tables SQLite makes by
// itself (sqlite_sequence, sqlite_stat1 to sqlite_stat4) as an ordinary
// table: its SQL, blanks collapsed, starts "CREATE TABLE ". A virtual table
// under such a name, however its SQL is spaced or commented, is not.
func sqliteOwnTable(o SchemaObject) bool {
	own := []string{"sqlite_sequence", "sqlite_stat1", "sqlite_stat2", "sqlite_stat3", "sqlite_stat4"}
	return o.Type == "table" && slices.Contains(own, o.Name) && strings.HasPrefix(strings.ToUpper(o.SQL), "CREATE TABLE ")
}

// MigratedSchema is the schema of a database freshly migrated with set, in
// memory.
func MigratedSchema(ctx context.Context, set []Migration) ([]SchemaObject, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, _, err := ApplyMigrations(ctx, db, set, nil); err != nil {
		return nil, err
	}
	return SchemaObjects(ctx, db)
}

// FreshSchema is MigratedSchema of this build's migrations of magnum's
// schema (the review registry's and the factory's agents store's).
func FreshSchema(ctx context.Context) ([]SchemaObject, error) {
	return MigratedSchema(ctx, migrations)
}

// SchemaDiff names what differs between got and want, each object once:
// "extra trigger x", "missing table y", "index z differs". A trigger or a
// view no migration of this build makes is always extra: none does.
func SchemaDiff(got, want []SchemaObject) []string {
	key := func(o SchemaObject) string { return o.Type + "\x00" + o.Name }
	wants := map[string]SchemaObject{}
	for _, o := range want {
		wants[key(o)] = o
	}
	var out []string
	seen := map[string]bool{}
	for _, o := range got {
		seen[key(o)] = true
		w, ok := wants[key(o)]
		switch {
		case !ok:
			out = append(out, "extra "+o.String())
		case w.SQL != o.SQL || w.Table != o.Table:
			out = append(out, o.String()+" differs")
		}
	}
	for _, o := range want {
		if !seen[key(o)] {
			out = append(out, "missing "+o.String())
		}
	}
	slices.Sort(out)
	return out
}

// PathValue is a path a row of magnum's schema holds: a value of one of
// PathColumns, or of a path variable of a session's env_json (Column is
// then "env_json:<name>").
type PathValue struct {
	Table  string
	RowID  int64
	Column string
	Value  string
}

// Where is "table.column of row N", for a refusal.
func (p PathValue) Where() string { return fmt.Sprintf("%s.%s of row %d", p.Table, p.Column, p.RowID) }

// ReadPaths is every non-empty value of PathColumns and of the envPathKeys
// variables of sessions.env_json.
func ReadPaths(ctx context.Context, q Querier, envPathKeys []string) ([]PathValue, error) {
	var out []PathValue
	for _, c := range PathColumns {
		col := quoteIdent(c.Column)
		vals, err := rowStrings(ctx, q, "SELECT rowid, "+col+" FROM "+quoteIdent(c.Table)+" WHERE "+col+" IS NOT NULL AND "+col+" <> '' ORDER BY rowid")
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", c, err)
		}
		for _, r := range vals {
			out = append(out, PathValue{Table: c.Table, RowID: r.id, Column: c.Column, Value: r.v})
		}
	}
	envs, err := ReadSessionEnvs(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, e := range envs {
		for _, k := range envPathKeys {
			if v := e.Env[k]; v != "" {
				out = append(out, PathValue{Table: "sessions", RowID: e.RowID, Column: "env_json:" + k, Value: v})
			}
		}
	}
	return out, nil
}

// SessionEnv is one session's env_json.
type SessionEnv struct {
	RowID int64
	Env   map[string]string
	// Bad is why env_json is no object of strings ("" when it is one).
	Bad string
}

// ReadSessionEnvs is every session's env_json that is not empty, by row.
func ReadSessionEnvs(ctx context.Context, q Querier) ([]SessionEnv, error) {
	rows, err := rowStrings(ctx, q, "SELECT rowid, env_json FROM sessions WHERE env_json <> '{}' ORDER BY rowid")
	if err != nil {
		return nil, fmt.Errorf("read sessions.env_json: %w", err)
	}
	out := make([]SessionEnv, 0, len(rows))
	for _, r := range rows {
		e := SessionEnv{RowID: r.id}
		if err := json.Unmarshal([]byte(r.v), &e.Env); err != nil {
			e.Bad = "not an object of strings"
		}
		out = append(out, e)
	}
	return out, nil
}

// ReadSlotRestore reads every slot row and every open assignment of a
// registry of magnum's schema, each with all its columns, for Rehome's
// Restore.
func ReadSlotRestore(ctx context.Context, q Querier) (SlotRestore, error) {
	var r SlotRestore
	var err error
	if r.Slots, err = readRows(ctx, q, "SELECT * FROM slots ORDER BY id"); err != nil {
		return SlotRestore{}, fmt.Errorf("read the slots: %w", err)
	}
	if r.Assignments, err = readRows(ctx, q, "SELECT * FROM assignments WHERE ended_at IS NULL ORDER BY id"); err != nil {
		return SlotRestore{}, fmt.Errorf("read the open assignments: %w", err)
	}
	return r, nil
}

// readRows is every row of q with its columns.
func readRows(ctx context.Context, q Querier, query string, args ...any) ([]Row, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []Row
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		out = append(out, Row{Columns: slices.Clone(cols), Values: vals})
	}
	return out, rows.Err()
}
