package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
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
