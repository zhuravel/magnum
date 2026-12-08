package evalrun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// liveSID is the conversation of the live PR's Codex judge that refused
// after its last read, with no flag set.
const liveSID = "019a0c0d-0000-7000-8000-0000000000d7"

// liveRefusal records, in the live registry of layout's d, example/widgets#3
// with a closed Codex judge session whose rollout (under a Codex home of the
// test's) holds a refusal no read saw, and no flag.
func liveRefusal(t *testing.T, d Deps) {
	t.Helper()
	ctx := context.Background()
	if err := d.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	live := storetest.OpenFile(t, d.Layout.DB())
	defer live.Close()
	repo, err := live.UpsertRepo(ctx, store.Repo{NodeID: "R_widgets", Owner: "example", Name: "widgets", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := live.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_3", Number: 3, URL: "https://github.com/example/widgets/pull/3",
		HeadSHA: frozenHead, GHState: store.GHOpen, InitialState: store.PRIneligible, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	at := time.Now().Add(-2 * time.Hour)
	if _, err := live.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "codex-judge", AgentKind: new(agents.KindCodex),
		SessionID: new(liveSID), State: store.SessionClosed, StartedAt: at, Env: map[string]string{"CODEX_HOME": home}}); err != nil {
		t.Fatal(err)
	}
	agentstest.RefusedRollout(t, home, liveSID, at)
}

// The T6 fix-2 review's P2-1 b, through the gate: an eval replay of a PR
// whose Codex session in the live registry holds a refusal no read saw, and
// no flag (Refused lets the case run), starts nothing on Codex: the case's
// agents manager reads the live PR's sessions before its Codex judge
// starts (app.Options.Work: app.PRSessions), the start is refused naming
// magnum's registry, the replay ends refused and the case is flagged, never
// replayed again.
func TestAnEvalReplayReadsTheLivePRsCodexSessionsBeforeACodexStart(t *testing.T) {
	f := newPostedFixture(t)
	liveRefusal(t, f.d)
	if why := Refused(context.Background(), f.d, f.ec); why != "" {
		t.Fatalf("Refused = %q, want the case let through (no flag)", why)
	}
	var startErr error
	f.d.evalRound = func(ctx context.Context, a *app.App, _ string, c engine.EvalCase) (pipeline.RoundResult, error) {
		r, err := a.Store.UpsertRepo(ctx, store.Repo{NodeID: "R_" + c.Repo, Owner: c.Owner, Name: c.Repo, Mode: store.RepoModePerPR})
		if err != nil {
			return pipeline.RoundResult{}, err
		}
		up, err := a.Store.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: r.ID, NodeID: "PR_eval", Number: c.Number,
			URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", c.Owner, c.Repo, c.Number), HeadSHA: frozenHead,
			GHState: store.GHOpen, InitialState: store.PRIneligible, Identity: "zhuravel"})
		if err != nil {
			return pipeline.RoundResult{}, err
		}
		startErr = a.Agents.StartAgent(ctx, up.PR, a.Config.JudgeFor(&c.Watch), "p-judge", "") // the round's judge, as its setup starts it
		ref, ok := pipeline.RefusalOf(startErr, "")
		if !ok {
			return pipeline.RoundResult{}, startErr
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeRefused, Refusal: &ref, Error: ref.Sentence()}, nil
	}
	cr := RunCase(context.Background(), f.d, f.ec, f.o)
	rerr, ok := errors.AsType[*agents.RefusedError](startErr)
	if !ok || rerr.Own() || rerr.Registry != app.RegistryReview || rerr.Role != "codex-judge" {
		t.Fatalf("the judge's start: %v, want refused by the live codex-judge session in magnum's registry", startErr)
	}
	if cr.Outcome != pipeline.OutcomeRefused {
		t.Fatalf("case run %+v, want refused", cr)
	}
	flagged, err := eval.LoadFlagged(RunsRoot(f.d.Layout))
	if err != nil {
		t.Fatal(err)
	}
	if fc, ok := eval.FlaggedCase(flagged, f.ec); !ok || !strings.Contains(fc.Reason, "codex-judge") {
		t.Fatalf("flagged %+v, want the case flagged for codex-judge's refusal", flagged)
	}
}
