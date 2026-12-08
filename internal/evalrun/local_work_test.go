package evalrun

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// whereRoles are ws as registry/role, in order.
func whereRoles(ws []agents.WorkSession) string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Registry+"/"+w.Session.Role)
	}
	return strings.Join(out, ",")
}

// The work a local round's agents manager reads besides its own registry
// (localWork): the factory's read of the round's task or PR work when the
// factory gives it (LocalCase.Sessions), else, for a replay of a task's
// round, the task's sessions in the factory's agents store and those of
// the PR it published; and the PR's sessions in the live registry. A read
// that fails is the reader's error, and so is a factory's agents store
// missing beside the factory's registry (the T6 fix-4 review's P3-5).
func TestALocalRoundReadsItsWorkAndTheLivePRsSessions(t *testing.T) {
	f := newFreezeFixture(t)
	liveRefusal(t, f.d)
	ctx := context.Background()
	given := agents.WorkSession{Session: store.Session{ID: 41, Role: "fx-cause"}, Registry: app.RegistryFactory}
	ws, err := localWork(f.d, LocalCase{TaskID: 1, Repo: "example/widgets", PR: 3,
		Sessions: func(context.Context) ([]agents.WorkSession, error) { return []agents.WorkSession{given}, nil }})(ctx)
	if want := app.RegistryFactory + "/fx-cause," + app.RegistryReview + "/codex-judge"; err != nil || whereRoles(ws) != want {
		t.Fatalf("the factory's read and the live PR: %s (%v), want %s", whereRoles(ws), err, want)
	}
	if _, err := localWork(f.d, LocalCase{TaskID: 1, Repo: "example/widgets", PR: 3,
		Sessions: func(context.Context) ([]agents.WorkSession, error) { return nil, errors.New("database is locked") }})(ctx); err == nil {
		t.Fatal("a factory read that fails: no error, want the reader's error")
	}
	if ws, err := localWork(f.d, LocalCase{TaskID: 1})(ctx); err == nil {
		t.Fatalf("a replay of a task whose factory has no agents store: %s, want an error (moved aside: whether it holds a refusal is unknown)",
			whereRoles(ws))
	}
	storetest.Seed(t, f.d.Layout.FactoryAgentsDB())
	if ws, err := localWork(f.d, LocalCase{TaskID: 1})(ctx); err != nil || len(ws) != 0 {
		t.Fatalf("a replay of a task with no PR: %s (%v), want none", whereRoles(ws), err)
	}
	factoryExec(t, f.d.Layout, "INSERT INTO pr_links (task_id, repo, number, opened_at) VALUES (1, 'example/widgets', 3, '2026-11-05T12:00:00Z')")
	ws, err = localWork(f.d, LocalCase{TaskID: 1})(ctx)
	if want := app.RegistryReview + "/codex-judge"; err != nil || whereRoles(ws) != want {
		t.Fatalf("a replay of a task that published example/widgets#3: %s (%v), want %s", whereRoles(ws), err, want)
	}
}

// A local round's app reads the work RunLocal gives it before its Codex
// judge starts (runLocalRound: app.Options.Work): a Codex session of the
// live PR that refused, unflagged, refuses the judge's start, naming
// magnum's registry.
func TestALocalRoundsCodexStartReadsTheLivePRsSessions(t *testing.T) {
	d, _ := localFixture(t, cleanResult)
	shortState(t, &d)
	var o opened
	d.Panes, d.backends, d.Runner = rexEval, o.open, &execx.Fake{}
	liveRefusal(t, d)
	var startErr error
	d.runLocal = func(ctx context.Context, a *app.App, lr engine.LocalRound) (pipeline.RoundResult, store.PR, error) {
		r, err := a.Store.UpsertRepo(ctx, store.Repo{NodeID: "R_" + lr.Repo, Owner: lr.Owner, Name: lr.Repo, Mode: store.RepoModePerPR})
		if err != nil {
			return pipeline.RoundResult{}, store.PR{}, err
		}
		up, err := a.Store.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: r.ID, NodeID: "PR_local", Number: lr.Number,
			URL: "https://github.com/example/widgets/pull/3", HeadSHA: frozenHead, GHState: store.GHOpen, InitialState: store.PRIneligible,
			Identity: "zhuravel"})
		if err != nil {
			return pipeline.RoundResult{}, store.PR{}, err
		}
		startErr = a.Agents.StartAgent(ctx, up.PR, a.Config.JudgeFor(&config.Watch{Owner: "example"}), "p-judge", "")
		return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun}, store.PR{}, nil
	}
	layout := d.Layout
	layout.Scratch = t.TempDir()
	storetest.Seed(t, layout.DB())
	d.localWork = localWork(d, LocalCase{Repo: "example/widgets", PR: 3})
	if _, err := d.runLocalRound(context.Background(), d.Config, layout, "local-abcdef", engine.LocalRound{
		EvalCase: engine.EvalCase{Owner: "example", Repo: "widgets", Number: 3}}); err != nil {
		t.Fatal(err)
	}
	if rerr, ok := errors.AsType[*agents.RefusedError](startErr); !ok || rerr.Registry != app.RegistryReview || rerr.Role != "codex-judge" {
		t.Fatalf("the judge's start: %v, want refused by the live codex-judge session in magnum's registry", startErr)
	}
}
