package app

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factory/stacklink"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// factoryStack seeds, in layout l, the factory's registry with task 1 (A)
// published as talkable/talkable#7 and task 2 (B) published as #8 and
// stacked on A (B's stack.json), and its agents store with A's owner row;
// with refused, a closed Codex session of A's fx-cause on conversation
// factorySID, started at at, whose rollouts are in Codex home home.
func factoryStack(t *testing.T, l paths.Layout, home string, at time.Time, refused bool) {
	t.Helper()
	registrytest.Seed(t, l.FactoryDB())
	db, err := sql.Open("sqlite", l.FactoryDB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO tasks (id, jira_key, repo, state, created_at, updated_at) VALUES (1, 'PR-12399', 'talkable/talkable', 'published', '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`,
		`INSERT INTO tasks (id, jira_key, repo, state, created_at, updated_at) VALUES (2, 'PR-12400', 'talkable/talkable', 'published', '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`,
		`INSERT INTO pr_links (task_id, repo, number, opened_at) VALUES (1, 'talkable/talkable', 7, '2026-11-07T18:30:00Z')`,
		`INSERT INTO pr_links (task_id, repo, number, opened_at) VALUES (2, 'talkable/talkable', 8, '2026-11-07T18:30:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	dir := l.FactoryTaskDir(2)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := `{"on": 1, "key": "PR-12399", "base": "abc1234abc1234abc1234abc1234abc1234abc12", "stacked": "2026-11-26T09:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, stacklink.StackFile), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	st := storetest.OpenFile(t, l.FactoryAgentsDB())
	defer st.Close()
	row := prRow(t, st, "magnum-factory", "talkable", "factory:task:1", 1)
	if refused {
		codexSession(t, st, row, "fx-cause", factorySID, home, at)
	}
}

// The review side's gate of a stacked task's PR reads the work of the task
// it is stacked on (the T6 fix-3 review's P2-2): A's quit fx-cause session
// in the factory's agents store, and magnum's own sessions of A's PR; a
// link that cannot be read is a read that cannot tell.
func TestTheReviewGateOfAStackedTasksPRReadsTheTaskBelow(t *testing.T) {
	t.Run("the factory's session of the task below", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, true)
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		err := a.Agents.WorkRefusal(t.Context(), pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-cause" {
			t.Fatalf("WorkRefusal of #8 = %v, want A's fx-cause refusal", err)
		}
		ws, err := PRSessions(t.Context(), nil, l, "talkable/talkable", 8)
		if err != nil || len(ws) != 1 || ws[0].Registry != RegistryFactory {
			t.Fatalf("PRSessions of #8 = %+v, %v; want A's session", ws, err)
		}
	})
	t.Run("magnum's session of the task below's PR", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, false)
		})
		below := codexSession(t, a.Store, prRow(t, a.Store, "talkable", "talkable", "PR_7", 7), "codex-judge", reviewSID, home, at)
		agentstest.RefusedRollout(t, home, reviewSID, at)
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		err := a.Agents.WorkRefusal(t.Context(), pr.ID)
		// The T6 fix-5 review's P3-1: the review daemon's reader names its
		// registry and the linked PR, so the refusal says where it is.
		rerr, ok := errors.AsType[*agents.RefusedError](err)
		if !ok || rerr.Registry != RegistryReview || rerr.Linked != "talkable/talkable#7" || rerr.Session != below.ID {
			t.Fatalf("WorkRefusal of #8 = %v, want the refusal of #7's codex-judge, named so", err)
		}
		if want := "of talkable/talkable#7, which a stack links to it"; rerr.Where() != want {
			t.Fatalf("Where() = %q, want %q", rerr.Where(), want)
		}
	})
	t.Run("the fix row of the task below's PR", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, false)
			db, err := sql.Open("sqlite", l.FactoryDB())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`INSERT INTO pr_work (id, repo, number, created_at, updated_at)
VALUES (5, 'talkable/talkable', 7, '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(l.FactoryAgentsDB())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			codexSession(t, st, prRow(t, st, "magnum-factory", "talkable", "factory:fix:5", 5), "fx-fix", factorySID, home, at)
		})
		agentstest.RefusedRollout(t, home, factorySID, at)
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		err := a.Agents.WorkRefusal(t.Context(), pr.ID)
		if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-fix" {
			t.Fatalf("WorkRefusal of #8 = %v, want the refusal of #7's fixer", err)
		}
	})
	t.Run("a link that cannot be read", func(t *testing.T) {
		home := t.TempDir()
		at := time.Now().Add(-2 * time.Hour)
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			factoryStack(t, l, home, at, false)
			if err := os.MkdirAll(l.FactoryTaskDir(1), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(l.FactoryTaskDir(1), stacklink.HeldFile), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
		if err := a.Agents.WorkRefusal(t.Context(), pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
			t.Fatalf("WorkRefusal of #8 = %v, want ErrRefusalUnknown", err)
		}
	})
}
