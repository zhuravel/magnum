package app

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The read of the other daemon's registry (the T6 fix-3 review's P2-1 and
// P3-1): read only over SQLite's mode=ro, the columns the gate needs and no
// schema check, so a registry of another schema than this build's (the two
// daemons between `daemon-restart` and `factory install`) is read, and its
// files are never written.

// skewWays are the schemas the other daemon's build may have left its
// registry at: the migration before this build's last (0034: its column,
// that one's index and its table not made yet), and one after it (a column
// and a table this build does not know).
var skewWays = map[string][]string{
	"one schema behind": {"DROP TABLE click_receipts", "DROP INDEX requests_receipt", "ALTER TABLE requests DROP COLUMN receipt",
		fmt.Sprintf("PRAGMA user_version = %d", store.LatestSchemaVersion()-1)},
	"one schema ahead": {"ALTER TABLE sessions ADD COLUMN transport TEXT", "CREATE TABLE future_things (id INTEGER PRIMARY KEY)",
		fmt.Sprintf("PRAGMA user_version = %d", store.LatestSchemaVersion()+1)},
}

// alter runs stmts on the registry file at path, as another build would
// have left it.
func alter(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// reviewRegistry seeds magnum's registry of layout l with PR talkable/
// talkable#7 and a closed codex-judge session on conversation sid, started
// at at, whose rollouts are in Codex home home.
func reviewRegistry(t *testing.T, l paths.Layout, home, sid string, at time.Time) store.Session {
	t.Helper()
	st := storetest.OpenFile(t, l.DB())
	defer st.Close()
	return codexSession(t, st, prRow(t, st, "talkable", "talkable", "PR_7", 7), "codex-judge", sid, home, at)
}

// The review side reads the factory's agents store one schema behind and
// one ahead of this build: its refusal still refuses the PR's Codex work,
// never an unknown read that sends the PR to you.
func TestTheReviewGateReadsTheFactorysStoreOfAnotherSchema(t *testing.T) {
	for way, stmts := range skewWays {
		t.Run(way, func(t *testing.T) {
			home := t.TempDir()
			at := time.Now().Add(-2 * time.Hour)
			a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
				t.Helper()
				factoryTask(t, l, home, factorySID, at)
				alter(t, l.FactoryAgentsDB(), stmts...)
			})
			agentstest.RefusedRollout(t, home, factorySID, at)
			pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
			err := a.Agents.WorkRefusal(t.Context(), pr.ID)
			if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-cause" {
				t.Fatalf("WorkRefusal = %v, want the factory's fx-cause refusal", err)
			}
			if v := userVersion(t, l.FactoryAgentsDB()); v == store.LatestSchemaVersion() {
				t.Fatalf("the factory's agents store was migrated to %d", v)
			}
		})
	}
}

// The factory side reads magnum's registry one schema behind and one ahead
// of this build: the sessions of the PR are there, none of them an unknown.
func TestTheFactorySideReadsMagnumsRegistryOfAnotherSchema(t *testing.T) {
	for way, stmts := range skewWays {
		t.Run(way, func(t *testing.T) {
			l := paths.Layout{Home: t.TempDir()}
			s := reviewRegistry(t, l, t.TempDir(), reviewSID, time.Now().Add(-time.Hour))
			alter(t, l.DB(), stmts...)
			ws, cleared, err := ReviewPRSessions(t.Context(), nil, l, "Talkable/Talkable", 7)
			if err != nil || len(ws) != 1 || ws[0].Session.ID != s.ID || ws[0].Registry != RegistryReview || !cleared.IsZero() {
				t.Fatalf("ReviewPRSessions = %+v, %v, %v; want the codex-judge's session of magnum's registry", ws, cleared, err)
			}
			if store.Deref(ws[0].Session.SessionID) != reviewSID || ws[0].Session.Env["CODEX_HOME"] == "" {
				t.Fatalf("the session %+v, want it read whole", ws[0])
			}
			if v := userVersion(t, l.DB()); v == store.LatestSchemaVersion() {
				t.Fatalf("magnum's registry was migrated to %d", v)
			}
		})
	}
}

// userVersion is the schema version of the registry file at path, read
// only.
func userVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// crashCopy copies the registry at from, open with rows in its WAL, to to
// with its -wal: the files of a daemon that stopped without its close (a
// crash, a kill, an install between its stop and its start).
func crashCopy(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal"} {
		in, err := os.Open(from + suffix)
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(to + suffix)
		if err == nil {
			_, err = io.Copy(out, in)
			err = errors.Join(err, out.Close())
		}
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

// filesOf are the bytes of the registry at path and of its -wal (nil for
// none).
func filesOf(t *testing.T, path string) [2][]byte {
	t.Helper()
	var out [2][]byte
	for i, p := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		out[i] = b
	}
	return out
}

// modeOf is the permission bits of the file at path; 0 for none.
func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// The T6 fix-3 review's probe P1: a read of a stopped daemon's registry,
// whose rows are still in its WAL, leaves its main file and its -wal byte
// for byte as they were (no checkpoint, no journal mode, no chmod), on
// both sides; and it reads the rows the WAL holds. The T6 fix-4 review's
// P3-1: a read of a registry its daemon closed (no -wal, no -shm) leaves
// the main file and its rows as they were, and makes what SQLite makes for
// a reader of a WAL database, an empty -wal and the -shm index, with the
// main file's mode; the daemon then opens it, migrates it and writes to it
// as after its own close, and its open makes the three files 0600.
func TestAReadOfAStoppedDaemonsRegistryWritesNothing(t *testing.T) {
	t.Run("magnum's registry its daemon closed", func(t *testing.T) {
		l := paths.Layout{Home: t.TempDir()}
		s := reviewRegistry(t, l, t.TempDir(), reviewSID, time.Now()) // closed: its close checkpointed and removed the -wal and -shm
		alter(t, l.DB(), skewWays["one schema behind"]...)            // the daemon's next build migrates it at its open
		if err := os.Chmod(l.DB(), 0o640); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"-wal", "-shm"} {
			if m := modeOf(t, l.DB()+p); m != 0 {
				t.Fatalf("the closed registry has a %s (%v)", p, m)
			}
		}
		before := filesOf(t, l.DB())
		ws, _, err := ReviewPRSessions(t.Context(), nil, l, "talkable/talkable", 7)
		if err != nil || len(ws) != 1 || ws[0].Session.ID != s.ID {
			t.Fatalf("ReviewPRSessions = %+v, %v; want the judge's session", ws, err)
		}
		after := filesOf(t, l.DB())
		if !bytes.Equal(before[0], after[0]) || len(after[1]) != 0 {
			t.Fatalf("the read wrote the registry: main %d -> %d bytes, -wal %d bytes", len(before[0]), len(after[0]), len(after[1]))
		}
		for _, p := range []string{"", "-wal", "-shm"} {
			if m := modeOf(t, l.DB()+p); m != 0o640 {
				t.Fatalf("after the read, the registry's %q is %v, want the main file's 0640", p, m)
			}
		}
		if v := userVersion(t, l.DB()); v != store.LatestSchemaVersion()-1 {
			t.Fatalf("schema %d after the read, want %d", v, store.LatestSchemaVersion()-1)
		}
		own, err := store.Open(l.DB()) // the daemon's start on its next build
		if err != nil {
			t.Fatalf("the daemon's open after the read: %v", err)
		}
		next := codexSession(t, own, prRow(t, own, "talkable", "talkable", "PR_7", 7), "codex-review", factorySID, t.TempDir(), time.Now())
		for _, p := range []string{"", "-wal", "-shm"} {
			if m := modeOf(t, l.DB()+p); m != 0o600 {
				t.Fatalf("with the daemon's registry open, its %q is %v, want 0600", p, m)
			}
		}
		if err := own.Close(); err != nil {
			t.Fatal(err)
		}
		if v := userVersion(t, l.DB()); v != store.LatestSchemaVersion() {
			t.Fatalf("schema %d after the daemon's open, want %d", v, store.LatestSchemaVersion())
		}
		ws, _, err = ReviewPRSessions(t.Context(), nil, l, "talkable/talkable", 7)
		if err != nil || len(ws) != 2 || ws[0].Session.ID != s.ID || ws[1].Session.ID != next.ID {
			t.Fatalf("ReviewPRSessions after the daemon's write = %+v, %v; want sessions %d and %d", ws, err, s.ID, next.ID)
		}
	})
	t.Run("magnum's registry", func(t *testing.T) {
		src := paths.Layout{Home: t.TempDir()}
		st := storetest.OpenFile(t, src.DB())
		s := codexSession(t, st, prRow(t, st, "talkable", "talkable", "PR_7", 7), "codex-judge", reviewSID, t.TempDir(), time.Now())
		l := paths.Layout{Home: t.TempDir()}
		crashCopy(t, src.DB(), l.DB())
		st.Close()
		if err := os.Chmod(l.DB(), 0o644); err != nil {
			t.Fatal(err)
		}
		before := filesOf(t, l.DB())
		ws, _, err := ReviewPRSessions(t.Context(), nil, l, "talkable/talkable", 7)
		if err != nil || len(ws) != 1 || ws[0].Session.ID != s.ID {
			t.Fatalf("ReviewPRSessions = %+v, %v; want the session the WAL holds", ws, err)
		}
		if after := filesOf(t, l.DB()); !bytes.Equal(before[0], after[0]) || !bytes.Equal(before[1], after[1]) || len(after[1]) == 0 {
			t.Fatalf("the read wrote the registry: main %d -> %d bytes, -wal %d -> %d bytes", len(before[0]), len(after[0]),
				len(before[1]), len(after[1]))
		}
		if fi, err := os.Stat(l.DB()); err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("the registry's mode %v, %v; want 0644 left alone", fi.Mode(), err)
		}
	})
	t.Run("the factory's agents store", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		src := paths.Layout{Home: t.TempDir()}
		a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryTask(t, src, home, factorySID, at)
			if err := os.MkdirAll(filepath.Dir(l.FactoryDB()), 0o700); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(src.FactoryDB())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(l.FactoryDB(), b, 0o600); err != nil {
				t.Fatal(err)
			}
			st := storetest.OpenFile(t, src.FactoryAgentsDB()+".live")
			defer st.Close()
			row := prRow(t, st, "magnum-factory", "talkable", "factory:task:1", 1)
			codexSession(t, st, row, "fx-cause", factorySID, home, at)
			crashCopy(t, src.FactoryAgentsDB()+".live", l.FactoryAgentsDB())
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		before := filesOf(t, l.FactoryAgentsDB())
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
		err := a.Agents.WorkRefusal(t.Context(), pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory {
			t.Fatalf("WorkRefusal = %v, want the refusal the WAL's session holds", err)
		}
		if after := filesOf(t, l.FactoryAgentsDB()); !bytes.Equal(before[0], after[0]) || !bytes.Equal(before[1], after[1]) ||
			len(after[1]) == 0 {
			t.Fatalf("the read wrote the factory's agents store: main %d -> %d bytes, -wal %d -> %d bytes", len(before[0]),
				len(after[0]), len(before[1]), len(after[1]))
		}
	})
}

// A registry that is not there yet is nothing to read, and the read never
// makes one: no session of the other daemon's, clear. A factory's agents
// store that is missing while the factory ties no task and no PR work to
// the PR is nothing to read either (the factory never worked on it; one
// that does tie them: TestAMissingAgentsStoreBesideTheFactorysWorkOfThePRIsAnUnknown).
func TestAMissingRegistryIsNothingToRead(t *testing.T) {
	none := paths.Layout{Home: t.TempDir()}
	if ws, _, err := ReviewPRSessions(t.Context(), nil, none, "talkable/talkable", 7); err != nil || len(ws) != 0 {
		t.Fatalf("ReviewPRSessions with no registry = %+v, %v; want none", ws, err)
	}
	if ws, err := TaskSessions(t.Context(), nil, none, 1); err != nil || len(ws) != 0 {
		t.Fatalf("TaskSessions with no factory and no agents store = %+v, %v; want none", ws, err)
	}
	home := t.TempDir()
	at := time.Now().Add(-time.Hour)
	a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
		if err := os.Remove(l.FactoryAgentsDB()); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"-wal", "-shm"} {
			_ = os.Remove(l.FactoryAgentsDB() + p)
		}
	})
	pr := prRow(t, a.Store, "talkable", "talkable", "PR_9", 9)
	if err := a.Agents.WorkRefusal(t.Context(), pr.ID); err != nil {
		t.Fatalf("WorkRefusal of a PR the factory never worked on, with no agents store = %v, want clear", err)
	}
	for _, p := range []string{none.DB(), none.FactoryAgentsDB(), l.FactoryAgentsDB()} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: %v, want it never made", p, err)
		}
	}
}

// A registry that cannot be read (its file's permissions taken, not a
// database, its PR rows unreadable) is a read that cannot tell: every
// Codex start and text of the PR waits, never clear (the T6 fix-3
// review's M9 and M10).
func TestAnUnreadableRegistryIsAnUnknownRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	for name, spoil := range map[string]func(t *testing.T, l paths.Layout){
		"the agents store's permissions taken": func(t *testing.T, l paths.Layout) {
			t.Helper()
			if err := os.Chmod(l.FactoryAgentsDB(), 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(l.FactoryAgentsDB(), 0o600) })
		},
		"the factory's registry not a database": func(t *testing.T, l paths.Layout) {
			t.Helper()
			for _, p := range []string{"-wal", "-shm"} {
				_ = os.Remove(l.FactoryDB() + p)
			}
			if err := os.WriteFile(l.FactoryDB(), bytes.Repeat([]byte("not a database "), 512), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"the agents store's PR rows unreadable": func(t *testing.T, l paths.Layout) {
			t.Helper()
			alter(t, l.FactoryAgentsDB(), "ALTER TABLE prs RENAME TO prs_gone")
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			at := time.Now().Add(-time.Hour)
			a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
				t.Helper()
				factoryTask(t, l, home, factorySID, at)
			})
			spoil(t, l)
			pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
			if err := a.Agents.WorkRefusal(t.Context(), pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
				t.Fatalf("WorkRefusal = %v, want ErrRefusalUnknown", err)
			}
		})
	}
	t.Run("magnum's registry's permissions taken", func(t *testing.T) {
		l := paths.Layout{Home: t.TempDir()}
		reviewRegistry(t, l, t.TempDir(), reviewSID, time.Now())
		if err := os.Chmod(l.DB(), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(l.DB(), 0o600) })
		if ws, _, err := ReviewPRSessions(t.Context(), nil, l, "talkable/talkable", 7); err == nil {
			t.Fatalf("ReviewPRSessions = %+v, want an error", ws)
		}
	})
}

// A column of the other daemon's registry that this build reads and that
// file lacks makes its sessions unknown, not the whole read: a refusal in
// the reader's own registry is still found, and with none the read is
// unknown, never clear. A row that records no agent kind (a registry
// older than the column) is read by its conversation.
func TestAColumnTheOtherRegistryLacksIsAnUnknownOfItsSessions(t *testing.T) {
	t.Run("no env_json", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-time.Hour)
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryTask(t, l, home, factorySID, at)
			alter(t, l.FactoryAgentsDB(), "ALTER TABLE sessions DROP COLUMN env_json")
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
		if err := a.Agents.WorkRefusal(t.Context(), pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
			t.Fatalf("WorkRefusal = %v, want ErrRefusalUnknown (where the factory's Codex home is is unknown)", err)
		}
		own := codexSession(t, a.Store, pr, "codex-judge", reviewSID, home, at)
		agentstest.RefusedRollout(t, home, reviewSID, at)
		err := a.Agents.WorkRefusal(t.Context(), pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || !rerr.Own() || rerr.Session != own.ID {
			t.Fatalf("WorkRefusal with a refusal of its own = %v, want its own codex-judge's", err)
		}
	})
	t.Run("no agent_kind", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-time.Hour)
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryTask(t, l, home, factorySID, at)
			alter(t, l.FactoryAgentsDB(), "ALTER TABLE sessions DROP COLUMN agent_kind")
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
		err := a.Agents.WorkRefusal(t.Context(), pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-cause" {
			t.Fatalf("WorkRefusal = %v, want the factory's fx-cause refusal, read by its conversation", err)
		}
	})
}

// A clear by hand lifts only the sessions it was given after: a session of
// the other daemon's registry whose start cannot be read is never passed
// over as cleared, so its read stays an unknown.
func TestAClearByHandNeverPassesOverASessionWhoseStartIsUnknown(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	s := reviewRegistry(t, l, t.TempDir(), reviewSID, time.Now().Add(-time.Hour))
	alter(t, l.DB(), fmt.Sprintf("UPDATE sessions SET started_at = 'not a time' WHERE id = %d", s.ID),
		fmt.Sprintf("INSERT INTO kv(key, value, updated_at) VALUES ('%s', '%[2]s', '%[2]s')", store.KVPRCodexFlagCleared(s.PRID), store.FormatTime(time.Now())))
	ws, cleared, err := ReviewPRSessions(t.Context(), nil, l, "talkable/talkable", 7)
	if err != nil || len(ws) != 1 || cleared.IsZero() {
		t.Fatalf("ReviewPRSessions = %+v, %v, %v; want the judge's session and the clear", ws, cleared, err)
	}
	if ws[0].Cleared || ws[0].Unread == nil {
		t.Fatalf("the session whose start is unknown: cleared %v, unread %v; want it read, an unknown", ws[0].Cleared, ws[0].Unread)
	}
}
