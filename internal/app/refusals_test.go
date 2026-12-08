package app

import (
	"context"
	"database/sql"
	"errors"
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

// The conversations of the tests' Codex sessions.
const (
	factorySID = "019a0c0d-0000-7000-8000-0000000000f1"
	reviewSID  = "019a0c0d-0000-7000-8000-0000000000e1"
)

// prRow is PR number of repo in st, made when missing.
func prRow(t *testing.T, st *store.Store, owner, name, node string, number int) store.PR {
	t.Helper()
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_" + owner + "/" + name, Owner: owner, Name: name, WatchOwner: owner,
		Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: node, Number: number,
		URL: "https://github.com/" + owner + "/" + name + "/pull/1", HeadSHA: strings.Repeat("a", 40), GHState: store.GHOpen, InitialState: store.PRQueued, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	return up.PR
}

// codexSession records a closed Codex session of row pr in st on
// conversation sid, its rollouts in Codex home home, started at at.
func codexSession(t *testing.T, st *store.Store, pr store.PR, role, sid, home string, at time.Time) store.Session {
	t.Helper()
	s, err := st.CreateSession(context.Background(), store.Session{PRID: pr.ID, Role: role, AgentKind: new(agents.KindCodex),
		SessionID: new(sid), State: store.SessionClosed, StartedAt: at, Env: map[string]string{"CODEX_HOME": home}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// factoryTask seeds, in layout l, the factory's registry with task 1
// published as talkable/talkable#7 and its agents store with the task's
// owner row and a closed Codex session of its fx-cause on conversation sid,
// started at at, whose rollouts are in Codex home home.
func factoryTask(t *testing.T, l paths.Layout, home, sid string, at time.Time) {
	t.Helper()
	registrytest.Seed(t, l.FactoryDB())
	db, err := sql.Open("sqlite", l.FactoryDB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO tasks (id, repo, state, created_at, updated_at) VALUES (1, 'talkable/talkable', 'published', '2026-11-07T10:00:00Z', '2026-11-07T10:00:00Z')`,
		`INSERT INTO pr_links (task_id, repo, number, opened_at) VALUES (1, 'talkable/talkable', 7, '2026-11-07T18:30:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st := storetest.OpenFile(t, l.FactoryAgentsDB())
	defer st.Close()
	row := prRow(t, st, "magnum-factory", "talkable", "factory:task:1", 1)
	codexSession(t, st, row, "fx-cause", sid, home, at)
}

// The review side's gate reads the factory's Codex sessions of the PR too:
// a refusal in a quit fx-cause session of the task that published the PR
// starts and types nothing on Codex, and names the factory's agents store.
// A session of magnum's own registry is read as its own. The operator's
// clear of the PR's flag passes over both, which started before it.
func TestTheReviewGateReadsTheFactorysSessionsOfThePR(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	a, _ := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
	})
	agentstest.RefusedRollout(t, home, factorySID, at)
	ctx := t.Context()
	pr := prRow(t, a.Store, "talkable", "talkable", "PR_7", 7)
	err := a.Agents.WorkRefusal(ctx, pr.ID)
	rerr, ok := errors.AsType[*agents.RefusedError](err)
	if !ok || rerr.Own() || rerr.Registry != RegistryFactory || rerr.Role != "fx-cause" {
		t.Fatalf("WorkRefusal = %v, want the factory's fx-cause refusal", err)
	}

	other := prRow(t, a.Store, "talkable", "talkable", "PR_8", 8)
	own := codexSession(t, a.Store, other, "codex-judge", reviewSID, home, at)
	agentstest.RefusedRollout(t, home, reviewSID, at)
	err = a.Agents.WorkRefusal(ctx, other.ID)
	if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || !rerr.Own() || rerr.Session != own.ID {
		t.Fatalf("WorkRefusal of PR 8 = %v, want its own codex-judge's refusal", err)
	}

	for _, p := range []store.PR{pr, other} {
		if err := a.Store.SetKV(ctx, store.KVPRCodexFlagCleared(p.ID), store.FormatTime(time.Now())); err != nil {
			t.Fatal(err)
		}
		if err := a.Agents.WorkRefusal(ctx, p.ID); err != nil {
			t.Fatalf("WorkRefusal of #%d after the clear = %v, want none", p.Number, err)
		}
	}
}

// A tagged App reads no work of its own: without its caller's reader it
// starts and types nothing on Codex (the gate's ErrRefusalUnknown), and
// with one it reads what that reader gives (PRSessions: magnum's registry
// and the factory's agents store, read only).
func TestATaggedAppReadsTheWorkItsCallerGives(t *testing.T) {
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	_, l := testAppSeeded(t, testConfig, Options{}, func(t *testing.T, l paths.Layout) {
		t.Helper()
		factoryTask(t, l, home, factorySID, at)
	})
	agentstest.RefusedRollout(t, home, factorySID, at)
	scratch := l
	scratch.Scratch = t.TempDir()
	storetest.Seed(t, scratch.DB())
	bare, err := newTestApp(t, scratch, Options{AgentTag: "eval"})
	if err != nil {
		t.Fatal(err)
	}
	defer bare.Close()
	row := prRow(t, bare.Store, "talkable", "talkable", "PR_7", 7)
	if err := bare.Agents.WorkRefusal(t.Context(), row.ID); !errors.Is(err, agents.ErrRefusalUnknown) {
		t.Fatalf("a tagged App without a reader: WorkRefusal = %v, want ErrRefusalUnknown", err)
	}
	scratch.Scratch = t.TempDir()
	storetest.Seed(t, scratch.DB())
	read, err := newTestApp(t, scratch, Options{AgentTag: "eval", Work: func(ctx context.Context) ([]agents.WorkSession, error) {
		return PRSessions(ctx, nil, l, "talkable/talkable", 7)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	row = prRow(t, read.Store, "talkable", "talkable", "PR_7", 7)
	err = read.Agents.WorkRefusal(t.Context(), row.ID)
	if rerr, ok := errors.AsType[*agents.RefusedError](err); !ok || rerr.Registry != RegistryFactory {
		t.Fatalf("a tagged App with PRSessions: WorkRefusal = %v, want the factory's refusal", err)
	}
}
