package store

// The read of the other daemon's registry for the agents managers' gate
// (DECISIONS "The agents manager reads a work's Codex sessions before every
// Codex start and text"): the factory reads magnum's registry, and magnum
// the factory's agents store, both of this package's schema, for the Codex
// sessions of a work. Their builds may differ by a migration (between
// `daemon-restart` and `factory install`, which waits for the local rounds
// in flight), and the other daemon may be stopped with its rows still in
// its WAL, so the read is the way factoryread reads the factory's registry
// (the T6 fix-3 review's P2-1 and P3-1): over SQLite's mode=ro (never
// created; no journal_mode, no chmod, no migration, no checkpoint: no row
// is written, and the main file and an existing -wal keep every byte),
// with no schema check, in one read transaction (one snapshot), closed
// after each read. A read of a registry its daemon closed (no -wal, no
// -shm) makes what SQLite makes for any reader of a WAL database: an empty
// -wal and the -shm index, which hold no rows, with the main file's mode;
// the daemon's next open uses them and makes them 0600 (Open). They are
// not avoided (the T6 fix-4 review's P3-1): SQLite skips them only for a
// read that takes no locks (immutable=1), which a daemon starting
// meanwhile could checkpoint into the main file under. It knows the schema
// only as far as the gate needs: the PRs by repository and number or by
// node id (repos: id, owner, name; prs: id, repo_id, number, node_id),
// their sessions (sessions: id, pr_id and the columns a read of a session
// needs) and the key-value records of the sessions' former conversations
// and of the PRs' last clear by hand (kv: key, value). A table or a column
// it finds the PRs or their sessions by that the file lacks fails the read
// (a read that cannot tell); any other column of a session it lacks is an
// unknown of each session (ForeignSession.Unread), never a guess, but
// agent_kind, agent_name and role, whose absence is a session that records
// none.

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ErrNoRegistry is ReadForeign's error when there is no registry at the
// path: the other daemon never ran here, so it holds nothing.
var ErrNoRegistry = errors.New("the registry does not exist")

// foreignBusyMS is how long a read of the other daemon's registry waits for
// that daemon's write (the tests' seam: a locked file).
var foreignBusyMS = 2000

// ForeignSession is a session of the other daemon's registry as the read
// finds it: its row, with Env holding its CODEX_HOME alone (the rest of the
// pane's environment is never read), the conversations it ran before its
// agent moved to another (KVSessionFormerConversations), and why the
// session cannot be read when it cannot (a column the read needs that the
// file lacks, a value that does not parse), which the gate takes as a read
// that cannot tell.
type ForeignSession struct {
	Session Session
	Formers []string
	Unread  error
}

// Foreign is one read of the other daemon's registry (ReadForeign), in one
// snapshot.
type Foreign struct {
	tx   *sql.Tx
	cols map[string]map[string]bool // by table: its columns, read once
}

// ReadForeign opens the registry at path read only and runs read on it in
// one read transaction, then closes it. A registry that is not there is
// ErrNoRegistry, and the read never makes one; one that cannot be opened
// or read (its permissions, a path that cannot be looked at, not a
// database, a lock held past the busy timeout) is the error. Of a registry
// its daemon closed, the read leaves an empty -wal and the -shm index
// beside it (see the file's comment).
func ReadForeign(ctx context.Context, path string, read func(*Foreign) error) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return ErrNoRegistry
	} else if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: path,
		RawQuery: "mode=ro&_pragma=busy_timeout(" + strconv.Itoa(foreignBusyMS) + ")&_pragma=temp_store(MEMORY)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return read(&Foreign{tx: tx, cols: map[string]map[string]bool{}})
}

// columns are table's columns in the file (none for a table it lacks).
func (f *Foreign) columns(ctx context.Context, table string) (map[string]bool, error) {
	if c, ok := f.cols[table]; ok {
		return c, nil
	}
	rows, err := f.tx.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		c[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	f.cols[table] = c
	return c, nil
}

// ids are the ids query (with args) selects.
func (f *Foreign) ids(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := f.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PRsOf are the ids of the rows of PR number of repo ("owner/name", any
// case), as RepoByFullName and PRByRepoNumber find it: none when the
// registry holds no such PR.
func (f *Foreign) PRsOf(ctx context.Context, repo string, number int) ([]int64, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok {
		return nil, fmt.Errorf("repo %q: want owner/name", repo)
	}
	ids, err := f.ids(ctx, `SELECT p.id FROM prs p JOIN repos r ON r.id = p.repo_id
WHERE r.owner = ? COLLATE NOCASE AND r.name = ? COLLATE NOCASE AND p.number = ? ORDER BY p.id`, owner, name, number)
	if err != nil {
		return nil, fmt.Errorf("read the PR %s#%d: %w", repo, number, err)
	}
	return ids, nil
}

// HasNodes reports whether a row's node id starts with one of prefixes
// (the factory's rows in its agents store: "factory:task:" and the rest).
func (f *Foreign) HasNodes(ctx context.Context, prefixes ...string) (bool, error) {
	for _, p := range prefixes {
		ids, err := f.ids(ctx, "SELECT id FROM prs WHERE substr(node_id, 1, length(?)) = ? LIMIT 1", p, p)
		if err != nil {
			return false, fmt.Errorf("read the rows of node %s*: %w", p, err)
		}
		if len(ids) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// PRsByNode are the ids of the rows whose node ids are among nodes: none
// for a node the registry holds no row of.
func (f *Foreign) PRsByNode(ctx context.Context, nodes []string) ([]int64, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	ids, err := f.ids(ctx, "SELECT id FROM prs WHERE node_id IN ("+placeholders(len(nodes))+") ORDER BY id", anys(nodes)...)
	if err != nil {
		return nil, fmt.Errorf("read the rows %s: %w", strings.Join(nodes, ", "), err)
	}
	return ids, nil
}

// kv is the value of key, and whether there is one; unknown is set, with
// none, when the file keeps no key-value records the read can read.
func (f *Foreign) kv(ctx context.Context, key string) (v string, found bool, unknown error, err error) {
	c, err := f.columns(ctx, "kv")
	if err != nil {
		return "", false, nil, err
	}
	if !c["key"] || !c["value"] {
		return "", false, errors.New("the registry keeps no key-value records the read knows (kv.key, kv.value)"), nil
	}
	err = f.tx.QueryRowContext(ctx, "SELECT value FROM kv WHERE key = ?", key).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil, nil
	case err != nil:
		return "", false, nil, fmt.Errorf("read %s: %w", key, err)
	}
	return v, true, nil, nil
}

// CodexFlagClearedAt is when `magnum codex-flag clear` last lifted PR row
// prID's Codex flag (KVPRCodexFlagCleared): zero for never, for a time that
// cannot be read, and for a registry that keeps no such record, each of
// which clears nothing. A read that fails is the error.
func (f *Foreign) CodexFlagClearedAt(ctx context.Context, prID int64) (time.Time, error) {
	v, found, _, err := f.kv(ctx, KVPRCodexFlagCleared(prID))
	if err != nil || !found {
		return time.Time{}, err
	}
	if t, err := ParseTime(v); err == nil {
		return t, nil
	}
	return time.Time{}, nil
}

// foreignSessionColumns are the columns of a session the read takes; the
// first two it finds sessions by, and optional the others whose absence is
// a session that records none (no agent kind, no agent name, no role).
var (
	foreignSessionColumns = []string{"id", "pr_id", "role", "agent_name", "agent_kind", "session_id", "env_json", "state", "started_at"}
	foreignOptional       = []string{"role", "agent_name", "agent_kind"}
)

// Sessions are the sessions of rows prIDs, in any state, each with its
// former conversations and why it cannot be read, if it cannot. A column
// sessions are found by (id, pr_id) that the file lacks, or a read that
// fails, is the error; any other column of foreignSessionColumns it lacks
// is each session's Unread, but those foreignOptional names.
func (f *Foreign) Sessions(ctx context.Context, prIDs ...int64) ([]ForeignSession, error) {
	if len(prIDs) == 0 {
		return nil, nil
	}
	c, err := f.columns(ctx, "sessions")
	if err != nil {
		return nil, fmt.Errorf("read the sessions' columns: %w", err)
	}
	var sel []string
	var lacks []string
	for _, col := range foreignSessionColumns {
		switch {
		case c[col]:
			sel = append(sel, col)
		case col == "id" || col == "pr_id":
			return nil, fmt.Errorf("the registry has no column sessions.%s", col)
		default:
			sel = append(sel, "NULL")
			if !slices.Contains(foreignOptional, col) {
				lacks = append(lacks, "sessions."+col)
			}
		}
	}
	var unknown error
	if len(lacks) > 0 {
		unknown = fmt.Errorf("the registry has no column %s, which the read of a session needs", strings.Join(lacks, ", "))
	}
	out, err := f.sessionRows(ctx, sel, unknown, prIDs)
	if err != nil {
		return nil, fmt.Errorf("read the sessions of rows %v: %w", prIDs, err)
	}
	for i := range out {
		if err := f.formers(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sessionRows are the sessions of rows prIDs, the columns sel selected
// (NULL for one the file lacks), each with unknown as its Unread.
func (f *Foreign) sessionRows(ctx context.Context, sel []string, unknown error, prIDs []int64) ([]ForeignSession, error) {
	args := make([]any, len(prIDs))
	for i, id := range prIDs {
		args[i] = id
	}
	rows, err := f.tx.QueryContext(ctx, "SELECT "+strings.Join(sel, ", ")+" FROM sessions WHERE pr_id IN ("+placeholders(len(prIDs))+") ORDER BY id",
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ForeignSession
	for rows.Next() {
		fs, err := scanForeignSession(rows, unknown)
		if err != nil {
			return nil, err
		}
		out = append(out, fs)
	}
	return out, rows.Err()
}

// scanForeignSession scans a row of Sessions' query: a value that does not
// parse (the environment, the start) is the session's Unread, as unknown
// (a column the file lacks) is.
func scanForeignSession(rows *sql.Rows, unknown error) (ForeignSession, error) {
	var s Session
	var role, env, state, started sql.NullString
	if err := rows.Scan(&s.ID, &s.PRID, &role, &s.AgentName, &s.AgentKind, &s.SessionID, &env, &state, &started); err != nil {
		return ForeignSession{}, err
	}
	s.Role, s.State = role.String, state.String
	fs := ForeignSession{Unread: unknown}
	if env.Valid && env.String != "" {
		var all map[string]string
		if err := json.Unmarshal([]byte(env.String), &all); err != nil {
			fs.Unread = cmp.Or(fs.Unread, fmt.Errorf("session %d's environment does not parse: %w", s.ID, err))
		} else if h := all["CODEX_HOME"]; h != "" {
			s.Env = map[string]string{"CODEX_HOME": h}
		}
	}
	if started.Valid {
		t, err := ParseTime(started.String)
		if err != nil {
			fs.Unread = cmp.Or(fs.Unread, fmt.Errorf("session %d's start does not parse: %w", s.ID, err))
		}
		s.StartedAt = t
	}
	fs.Session = s
	return fs, nil
}

// formers reads fs's former conversations (KVSessionFormerConversations): a
// record that does not parse, or a registry that keeps none the read can
// read, is the session's Unread; a read that fails is the error.
func (f *Foreign) formers(ctx context.Context, fs *ForeignSession) error {
	v, found, unknown, err := f.kv(ctx, KVSessionFormerConversations(fs.Session.ID))
	switch {
	case err != nil:
		return fmt.Errorf("session %d: %w", fs.Session.ID, err)
	case unknown != nil:
		fs.Unread = cmp.Or(fs.Unread, unknown)
	case found:
		if err := json.Unmarshal([]byte(v), &fs.Formers); err != nil {
			fs.Formers = nil
			fs.Unread = cmp.Or(fs.Unread, fmt.Errorf("the record of the conversations session %d ran before does not parse: %w",
				fs.Session.ID, err))
		}
	}
	return nil
}
