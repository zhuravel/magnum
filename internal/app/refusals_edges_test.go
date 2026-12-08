package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A tagged App whose caller's work cannot be read starts and types
// nothing on Codex: the gate's ErrRefusalUnknown, never clear.
func TestATaggedAppWhoseWorkCannotBeReadStartsNothingOnCodex(t *testing.T) {
	_, l := testAppSeeded(t, testConfig, Options{}, nil)
	scratch := l
	scratch.Scratch = t.TempDir()
	storetest.Seed(t, scratch.DB())
	a, err := newTestApp(t, scratch, Options{AgentTag: "eval", Work: func(context.Context) ([]agents.WorkSession, error) {
		return nil, errors.New("database is locked")
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	row := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
	if err := a.Agents.WorkRefusal(t.Context(), row.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
		t.Fatalf("WorkRefusal = %v, want ErrRefusalUnknown", err)
	}
}

// PRSessions marks each session of magnum's registry that started before
// the PR's flag was last cleared by hand, as it marks the factory's: the
// gate reads those only as the conversation a start resumes.
func TestPRSessionsMarkMagnumsSessionsBeforeYourClear(t *testing.T) {
	a, l := testAppSeeded(t, testConfig, Options{}, nil)
	ctx := t.Context()
	home := t.TempDir()
	pr := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
	cleared := time.Now().Add(-time.Hour)
	before := codexSession(t, a.Store, pr, "codex-judge", reviewSID, home, cleared.Add(-time.Hour))
	after := codexSession(t, a.Store, pr, "codex-review", factorySID, home, cleared.Add(time.Minute))
	if err := a.Store.SetKV(ctx, store.KVPRCodexFlagCleared(pr.ID), store.FormatTime(cleared)); err != nil {
		t.Fatal(err)
	}
	ws, err := PRSessions(ctx, a.Store, l, "talkable/talkable", 8)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]bool{}
	for _, w := range ws {
		got[w.Session.ID] = w.Cleared
	}
	if want := map[int64]bool{before.ID: true, after.ID: false}; len(got) != 2 || got[before.ID] != want[before.ID] || got[after.ID] != want[after.ID] {
		t.Fatalf("cleared marks %v, want %v (the judge started before your clear)", got, want)
	}
}

// TaskSessions are the Codex sessions of the task's owner row and
// of its liaison's, whom you talk with about the task.
func TestTaskSessionsReadTheTasksLiaisonToo(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	_, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
		st, err := store.Open(l.FactoryAgentsDB())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		row := prRow(t, st, "factory-liaison", "liaison", "factory:liaison:1", 1)
		codexSession(t, st, row, "fx-liaison", reviewSID, home, at)
	})
	ws, err := TaskSessions(t.Context(), nil, l, 1)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, w := range ws {
		roles = append(roles, w.Registry+"/"+w.Session.Role)
	}
	slices.Sort(roles)
	if want := []string{RegistryFactory + "/fx-cause", RegistryFactory + "/fx-liaison"}; !slices.Equal(roles, want) {
		t.Fatalf("the task's sessions %v, want %v", roles, want)
	}
}

// The T6 fix-4 review's P3-5: a factory's agents store that is missing
// while the factory's registry ties tasks or a PR work to the PR (moved
// aside, a dangling link) is a read that cannot tell, never a PR with no
// factory session; with no task and no PR work of the PR, a missing store
// is nothing to read (TestAMissingRegistryIsNothingToRead).
func TestAMissingAgentsStoreBesideTheFactorysWorkOfThePRIsAnUnknown(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-time.Hour)
	a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
		fixWork(t, l, 5, 9)
		for _, p := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(l.FactoryAgentsDB() + p)
		}
	})
	ctx := t.Context()
	for _, n := range []int{7, 9} {
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_"+strconv.Itoa(n), n)
		if err := a.Agents.WorkRefusal(ctx, pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
			t.Fatalf("the gate of #%d with no agents store = %v, want ErrRefusalUnknown", n, err)
		}
	}
	if ws, err := TaskSessions(ctx, a.Store, l, 1); err == nil {
		t.Fatalf("TaskSessions with no agents store = %+v, want an error", ws)
	}
	if _, err := os.Stat(l.FactoryAgentsDB()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the agents store: %v, want it never made", err)
	}
}

// The T6 fix-5 review's P3-2, the mirror of the fix-4 review's P3-5: a
// factory's registry that is missing while its agents store still holds
// factory rows (the registry moved aside, the store left) is a read that
// cannot tell, never a PR with no factory session: without the registry no
// row can be tied to the work, so the gate of any PR, an eval replay's
// read of one (PRSessions) and a task's (TaskSessions) refuse to tell. The
// read makes no registry. An agents store with no factory row beside no
// registry is still no factory (TestAMissingRegistryIsNothingToRead has
// none of either).
func TestAMissingFactoryRegistryBesideAnAgentsStoreWithFactoryRowsIsAnUnknown(t *testing.T) {
	const why = "the factory's registry is missing while the factory's agents store holds factory rows"
	home := t.TempDir()
	at := time.Now().Add(-time.Hour)
	a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
		for _, p := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(l.FactoryDB() + p)
		}
	})
	ctx := t.Context()
	for _, n := range []int{7, 9} {
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_"+strconv.Itoa(n), n)
		if err := a.Agents.WorkRefusal(ctx, pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) || !strings.Contains(err.Error(), why) {
			t.Fatalf("the gate of #%d with the factory's registry missing = %v, want ErrRefusalUnknown because %s", n, err, why)
		}
	}
	if ws, err := PRSessions(ctx, nil, l, "talkable/talkable", 7); err == nil || !strings.Contains(err.Error(), why) {
		t.Fatalf("PRSessions of #7 = %+v, %v; want the error because %s", ws, err, why)
	}
	if ws, err := TaskSessions(ctx, a.Store, l, 1); err == nil || !strings.Contains(err.Error(), why) {
		t.Fatalf("TaskSessions of task 1 = %+v, %v; want the error because %s", ws, err, why)
	}
	if _, err := os.Stat(l.FactoryDB()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the factory's registry: %v, want it never made", err)
	}
	t.Run("an agents store with no factory row", func(t *testing.T) {
		a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			st := storetest.OpenFile(t, l.FactoryAgentsDB())
			defer st.Close()
			codexSession(t, st, prRow(t, st, "talkable", "talkable", "PR_7", 7), "codex-judge", factorySID, home, at)
		})
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
		if err := a.Agents.WorkRefusal(t.Context(), pr.ID); err != nil {
			t.Fatalf("the gate of #7 with no factory registry and no factory row = %v, want clear", err)
		}
		if ws, err := TaskSessions(t.Context(), a.Store, l, 1); err != nil || len(ws) != 0 {
			t.Fatalf("TaskSessions of task 1 = %+v, %v; want none", ws, err)
		}
	})
	for _, node := range []string{"factory:liaison:1", "factory:fix:3"} {
		t.Run("an agents store with "+node+" alone", func(t *testing.T) {
			a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
				t.Helper()
				st := storetest.OpenFile(t, l.FactoryAgentsDB())
				defer st.Close()
				prRow(t, st, "talkable", "talkable", node, 3)
			})
			pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
			if err := a.Agents.WorkRefusal(t.Context(), pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) || !strings.Contains(err.Error(), why) {
				t.Fatalf("the gate of #7 with the factory's registry missing and row %s = %v, want ErrRefusalUnknown because %s", node, err, why)
			}
		})
	}
	t.Run("an agents store that cannot be read", func(t *testing.T) {
		a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(l.FactoryAgentsDB()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(l.FactoryAgentsDB(), []byte("not a database"), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
		if err := a.Agents.WorkRefusal(t.Context(), pr.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
			t.Fatalf("the gate of #7 with no factory registry and an agents store that cannot be read = %v, want ErrRefusalUnknown", err)
		}
	})
}

// The T6 fix-5 review's P3-2, its probe C5: the error of a work whose rows
// the factory's agents store, missing beside the factory's registry, would
// hold counts the work's rows, and never says the registry ties a task it
// does not hold to the work.
func TestAMissingAgentsStoreCountsTheWorksRows(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	factoryStack(t, l, t.TempDir(), time.Now(), false)
	for _, p := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(l.FactoryAgentsDB() + p)
	}
	_, err := TaskSessions(t.Context(), nil, l, 99)
	if err == nil || strings.Contains(err.Error(), "ties") || !strings.Contains(err.Error(), "the 2 rows of the work") {
		t.Fatalf("TaskSessions of task 99 with no agents store = %v, want an error that counts the work's 2 rows", err)
	}
}

// fixWork seeds, in the factory's registry of layout l, PR work id on
// talkable/talkable#number, of no task.
func fixWork(t *testing.T, l paths.Layout, id int64, number int) {
	t.Helper()
	db, err := sql.Open("sqlite", l.FactoryDB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO pr_work (id, repo, number, created_at, updated_at)
VALUES (?, 'talkable/talkable', ?, '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`, id, number); err != nil {
		t.Fatal(err)
	}
}

// The T6 fix-4 review's V25: an eval replay of a task reads the factory's
// rows of the task's work with no clear by hand, whatever the clear of the
// task's PR says, as the factory's own gate reads them: a refusal there
// refuses.
func TestTaskSessionsPassOverNoFactorySessionForAClear(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
	})
	agentstest.RefusedRollout(t, home, factorySID, at)
	ctx := t.Context()
	clearPR(t, a.Store, prRow(t, a.Store, "talkable", "talkable", "PR_7", 7))
	ws, err := TaskSessions(ctx, a.Store, l, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws {
		if w.Registry == RegistryFactory && w.Cleared {
			t.Fatalf("the factory's session %d of the task marked cleared", w.Session.ID)
		}
	}
	err = a.Agents.ReadWork(ctx, ws)
	if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-cause" {
		t.Fatalf("the task's work, read = %v, want its fx-cause refusal", err)
	}
}

// The T6 fix-4 review's V11b: the fix rows of a PR the factory fixes but
// published no task of (a PR work of no task) are the PR's work too: a
// refusal of its fixer refuses Codex on the PR.
func TestTheReviewGateReadsTheFixRowOfAPRWithNoTask(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	a, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		registrytest.Seed(t, l.FactoryDB())
		fixWork(t, l, 5, 9)
		st := storetest.OpenFile(t, l.FactoryAgentsDB())
		defer st.Close()
		codexSession(t, st, prRow(t, st, "magnum-factory", "talkable", "factory:fix:5", 5), "fx-fix", factorySID, home, at)
	})
	agentstest.RefusedRollout(t, home, factorySID, at)
	pr := prRow(t, a.Store, "talkable", "talkable", "PR_9", 9)
	err := a.Agents.WorkRefusal(t.Context(), pr.ID)
	if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory || rerr.Role != "fx-fix" {
		t.Fatalf("the gate of #9 = %v, want its fixer's refusal", err)
	}
	ws, err := PRSessions(t.Context(), nil, l, "talkable/talkable", 9)
	if err != nil || len(ws) != 1 || ws[0].Session.Role != "fx-fix" {
		t.Fatalf("PRSessions of #9 = %+v, %v; want its fixer's session", ws, err)
	}
}

// The T6 fix-4 review's V9: a linked PR whose sessions in magnum's
// registry cannot be read makes the PR's read an error (a read that
// cannot tell), never a work without that PR.
func TestALinkedPRWhoseSessionsCannotBeReadIsAnUnknown(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	factoryStack(t, l, t.TempDir(), time.Now().Add(-time.Hour), false)
	reviewRegistry(t, l, t.TempDir(), reviewSID, time.Now().Add(-time.Hour)) // #7 alone; #8 has no row
	alter(t, l.DB(), "ALTER TABLE sessions RENAME TO sessions_gone")
	if ws, err := PRSessions(t.Context(), nil, l, "talkable/talkable", 8); err == nil {
		t.Fatalf("PRSessions of #8 = %+v, want the error of #7's read", ws)
	}
}
