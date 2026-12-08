package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/sqlitetest"
)

// foreignFile is a registry file of this build's schema, opened with Open,
// and its path: the other daemon's registry a foreign read reads.
func foreignFile(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "magnum.db")
	image, err := migratedImage()
	if err != nil {
		t.Fatalf("migrate the template: %v", err)
	}
	if err := os.WriteFile(path, sqlitetest.FileImage(image), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st, path
}

// The read of the other daemon's registry never makes one: a registry that
// is not there is ErrNoRegistry, and the path stays empty.
func TestAForeignReadOfNoRegistryMakesNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magnum.db")
	err := ReadForeign(t.Context(), path, func(*Foreign) error { return nil })
	if !errors.Is(err, ErrNoRegistry) {
		t.Fatalf("ReadForeign = %v, want ErrNoRegistry", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the read left a file at the path: %v", err)
	}
}

// The read finds a PR by its repository, any case, and its sessions with
// their former conversations and the PR's last clear by hand; of a pane's
// environment it keeps the Codex home alone.
func TestAForeignReadFindsAPRsSessionsAndKeepsTheCodexHomeAlone(t *testing.T) {
	st, path := foreignFile(t)
	ctx := context.Background()
	pr := mustPR(t, st, mustRepo(t, st).ID, 7, PRReviewed)
	kind, sid := "codex", "019a0000-0000-7000-8000-000000000001"
	s, err := st.CreateSession(ctx, Session{PRID: pr.ID, Role: "codex-judge", AgentName: new("judge-7"), AgentKind: &kind, SessionID: &sid,
		State: SessionClosed, Env: map[string]string{"CODEX_HOME": "/codex/home", "A_TOKEN": "never read"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, KVSessionFormerConversations(s.ID), `["019a0000-0000-7000-8000-000000000000"]`); err != nil {
		t.Fatal(err)
	}
	cleared := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := st.SetKV(ctx, KVPRCodexFlagCleared(pr.ID), FormatTime(cleared)); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	var got []ForeignSession
	var at time.Time
	err = ReadForeign(ctx, path, func(f *Foreign) error {
		var err error
		if ids, err = f.PRsOf(ctx, "Talkable/TALKABLE", 7); err != nil || len(ids) != 1 {
			return errors.Join(err, errors.New("no PR"))
		}
		if at, err = f.CodexFlagClearedAt(ctx, ids[0]); err != nil {
			return err
		}
		got, err = f.Sessions(ctx, ids...)
		return err
	})
	if err != nil || len(ids) != 1 || ids[0] != pr.ID {
		t.Fatalf("ReadForeign = %v, PR rows %v; want row %d", err, ids, pr.ID)
	}
	if !at.Equal(cleared) {
		t.Fatalf("CodexFlagClearedAt = %v, want %v", at, cleared)
	}
	if len(got) != 1 || got[0].Unread != nil || Deref(got[0].Session.SessionID) != sid || Deref(got[0].Session.AgentKind) != kind ||
		len(got[0].Formers) != 1 || got[0].Session.StartedAt.IsZero() {
		t.Fatalf("Sessions = %+v, want the judge's session with its former conversation", got)
	}
	if env := got[0].Session.Env; len(env) != 1 || env["CODEX_HOME"] != "/codex/home" {
		t.Fatalf("the session's environment = %v, want its CODEX_HOME alone", env)
	}
}

// HasNodes tells whether a row's node id starts with one of the prefixes
// it is given (the factory's rows in its agents store), by its whole
// prefix and nothing shorter.
func TestAForeignReadTellsWhetherARowsNodeHasAPrefix(t *testing.T) {
	st, path := foreignFile(t)
	ctx := context.Background()
	repo := mustRepo(t, st)
	if _, err := st.UpsertPRFromGitHub(ctx, GitHubPR{RepoID: repo.ID, NodeID: "factory:task:1", Number: 1, URL: "https://example.com/1",
		HeadSHA: "sha-1", GHState: GHOpen, InitialState: PRReviewed, Identity: "talkable-app"}); err != nil {
		t.Fatal(err)
	}
	mustPR(t, st, repo.ID, 7, PRReviewed) // PR_7
	for _, c := range []struct {
		prefixes []string
		want     bool
	}{
		{[]string{"factory:task:"}, true},
		{[]string{"factory:liaison:", "factory:task:"}, true},
		{[]string{"factory:fix:"}, false},
		{[]string{"factory:task:12"}, false},
		{[]string{"PR_8"}, false},
		{nil, false},
	} {
		var got bool
		err := ReadForeign(ctx, path, func(f *Foreign) error {
			var err error
			got, err = f.HasNodes(ctx, c.prefixes...)
			return err
		})
		if err != nil || got != c.want {
			t.Fatalf("HasNodes(%q) = %v, %v; want %v", c.prefixes, got, err, c.want)
		}
	}
}

// A registry the other daemon holds locked past the read's wait is an
// error, never a registry with no sessions.
func TestAForeignReadOfALockedRegistryIsAnError(t *testing.T) {
	st, path := foreignFile(t)
	ctx := context.Background()
	mustPR(t, st, mustRepo(t, st).ID, 7, PRReviewed)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=DELETE", "BEGIN EXCLUSIVE"} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	old := foreignBusyMS
	foreignBusyMS = 50
	t.Cleanup(func() { foreignBusyMS = old })
	read := false
	err = ReadForeign(ctx, path, func(f *Foreign) error {
		ids, err := f.PRsOf(ctx, "talkable/talkable", 7)
		read = err == nil && len(ids) == 0
		return err
	})
	if err == nil {
		t.Fatalf("ReadForeign of a locked registry = nil (read none: %v), want an error", read)
	}
}

// readOf7 is a foreign read of the registry at path for PR
// talkable/talkable#7: its sessions and its last clear by hand.
func readOf7(t *testing.T, path string) ([]ForeignSession, time.Time, error) {
	t.Helper()
	ctx := context.Background()
	var got []ForeignSession
	var at time.Time
	err := ReadForeign(ctx, path, func(f *Foreign) error {
		ids, err := f.PRsOf(ctx, "talkable/talkable", 7)
		if err != nil || len(ids) == 0 {
			return errors.Join(err, errors.New("no PR"))
		}
		if at, err = f.CodexFlagClearedAt(ctx, ids[0]); err != nil {
			return err
		}
		got, err = f.Sessions(ctx, ids...)
		return err
	})
	return got, at, err
}

// The T6 fix-4 review's V4 to V6 and V23: a session of the other daemon's
// registry that the read cannot read whole (its environment or its record
// of former conversations does not parse, the registry keeps no key-value
// records the read knows, it lacks the column of a session's conversation)
// is Unread, a read that cannot tell, never a session with no Codex home,
// no former conversation or no conversation.
func TestAForeignSessionTheReadCannotReadWholeIsUnread(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, st *Store, s Session) []string{
		"its environment does not parse": func(t *testing.T, st *Store, s Session) []string {
			t.Helper()
			return []string{"UPDATE sessions SET env_json = '{not json' WHERE id = " + strconv.FormatInt(s.ID, 10)}
		},
		"its former conversations do not parse": func(t *testing.T, st *Store, s Session) []string {
			t.Helper()
			if err := st.SetKV(context.Background(), KVSessionFormerConversations(s.ID), "{not json"); err != nil {
				t.Fatal(err)
			}
			return nil
		},
		"no key-value records the read knows": func(*testing.T, *Store, Session) []string {
			return []string{"ALTER TABLE kv RENAME COLUMN value TO v"}
		},
		"no conversation column": func(*testing.T, *Store, Session) []string {
			return []string{"ALTER TABLE sessions DROP COLUMN session_id"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, path := foreignFile(t)
			ctx := context.Background()
			pr := mustPR(t, st, mustRepo(t, st).ID, 7, PRReviewed)
			s, err := st.CreateSession(ctx, Session{PRID: pr.ID, Role: "codex-judge", AgentKind: new("codex"),
				SessionID: new("019a0000-0000-7000-8000-000000000001"), State: SessionClosed, Env: map[string]string{"CODEX_HOME": "/codex/home"}})
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range spoil(t, st, s) {
				if _, err := st.db.ExecContext(ctx, q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			got, _, err := readOf7(t, path)
			if err != nil || len(got) != 1 || got[0].Session.ID != s.ID {
				t.Fatalf("the read = %+v, %v; want the judge's session", got, err)
			}
			if got[0].Unread == nil {
				t.Fatalf("the session %+v (formers %v) read whole, want it Unread", got[0].Session, got[0].Formers)
			}
		})
	}
}

// The T6 fix-4 review's V7: a clear by hand whose time does not parse
// clears nothing (zero), never "cleared now", which would pass over every
// session of the PR.
func TestAForeignClearWhoseTimeDoesNotParseClearsNothing(t *testing.T) {
	st, path := foreignFile(t)
	pr := mustPR(t, st, mustRepo(t, st).ID, 7, PRReviewed)
	if err := st.SetKV(context.Background(), KVPRCodexFlagCleared(pr.ID), "not a time"); err != nil {
		t.Fatal(err)
	}
	if _, at, err := readOf7(t, path); err != nil || !at.IsZero() {
		t.Fatalf("CodexFlagClearedAt = %v, %v; want zero", at, err)
	}
}

// The T6 fix-4 review's V8: a registry whose path cannot be looked at
// (its folder refuses a search) is an error, a read that cannot tell,
// never ErrNoRegistry, which reads as nothing to read.
func TestAForeignReadOfAPathThatCannotBeLookedAtIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root searches a folder with no permissions")
	}
	_, path := foreignFile(t)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := ReadForeign(t.Context(), path, func(*Foreign) error { return nil })
	if err == nil || errors.Is(err, ErrNoRegistry) {
		t.Fatalf("ReadForeign = %v, want an error other than ErrNoRegistry", err)
	}
}
