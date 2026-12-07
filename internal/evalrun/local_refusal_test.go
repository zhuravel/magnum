package evalrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// lateRollout writes the rollouts of a Codex judge's session sid whose
// turn ended clean while helper agent helper worked on, and whose helper
// then refused, under the Codex home home.
func lateRollout(t *testing.T, home, sid, helper string, at time.Time) {
	t.Helper()
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	write := func(id string, lines ...map[string]any) {
		dir := filepath.Join(home, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, l := range lines {
			raw, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(append(raw, '\n'))
		}
		if err := os.WriteFile(filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+id+".jsonl"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	end := func(at time.Time, msg, info string) map[string]any {
		payload := map[string]any{"type": "task_complete", "turn_id": "t1"}
		if info != "" {
			payload["error"] = map[string]any{"message": msg, "codex_error_info": info}
		}
		return map[string]any{"timestamp": stamp(at), "type": "event_msg", "payload": payload}
	}
	write(sid, map[string]any{"timestamp": stamp(at), "type": "session_meta", "payload": map[string]any{"id": sid}},
		map[string]any{"timestamp": stamp(at.Add(10 * time.Second)), "type": "event_msg", "payload": map[string]any{
			"type": "item_completed", "turn_id": "t1",
			"item": map[string]any{"type": "SubAgentActivity", "id": "call_1", "kind": "started", "agent_thread_id": helper}}},
		end(at.Add(time.Minute), "", ""))
	write(helper, map[string]any{"timestamp": stamp(at.Add(10 * time.Second)), "type": "session_meta", "payload": map[string]any{
		"id": helper, "session_id": sid, "parent_thread_id": sid, "thread_source": "subagent"}},
		end(at.Add(3*time.Minute), "This content was flagged for possible cybersecurity risk.", agents.CodexCyberPolicy))
}

// lateRound runs local round 3 of example/widgets on d's engine (d from
// localFixture), its engine's round (as RunLocal's) leaving a parked Codex
// judge session sid whose helper refused after the session's last turn's
// end was read, and answering what end makes of ctx and the round's app.
func lateRound(ctx context.Context, t *testing.T, d Deps, sid, helper string,
	end func(ctx context.Context, a *app.App) (pipeline.RoundResult, error)) (pipeline.RoundResult, error) {
	t.Helper()
	shortState(t, &d)
	var o opened
	d.Panes, d.backends, d.Runner = rexEval, o.open, &execx.Fake{}
	home := t.TempDir()
	d.runLocal = func(ctx context.Context, a *app.App, lr engine.LocalRound) (pipeline.RoundResult, store.PR, error) {
		r, err := a.Store.UpsertRepo(ctx, store.Repo{NodeID: "R_" + lr.Repo, Owner: lr.Owner, Name: lr.Repo, Mode: store.RepoModePerPR})
		if err != nil {
			return pipeline.RoundResult{}, store.PR{}, err
		}
		up, err := a.Store.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: r.ID, NodeID: fmt.Sprintf("PR_%s_%d", lr.Repo, lr.Number),
			Number: lr.Number, URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", lr.Owner, lr.Repo, lr.Number), HeadSHA: frozenHead,
			GHState: store.GHOpen, InitialState: store.PRIneligible, Identity: "zhuravel"})
		if err != nil {
			return pipeline.RoundResult{}, store.PR{}, err
		}
		if _, err := a.Store.CreateSession(ctx, store.Session{PRID: up.PR.ID, Role: "codex-judge", AgentName: new("judge"),
			AgentKind: new(agents.KindCodex), SessionID: new(sid), Env: map[string]string{"CODEX_HOME": home},
			State: store.SessionParked}); err != nil {
			return pipeline.RoundResult{}, store.PR{}, err
		}
		lateRollout(t, home, sid, helper, time.Now().Add(-time.Hour))
		res, err := end(ctx, a)
		return res, up.PR, err
	}
	layout := d.Layout
	layout.Scratch = t.TempDir()
	storetest.Seed(t, layout.DB())
	return d.runLocalRound(ctx, d.Config, layout, "local-abcdef", engine.LocalRound{
		EvalCase: engine.EvalCase{Owner: "example", Repo: "widgets", Number: 3}})
}

// lateRefused checks that res is refused by the judge's session, naming
// its helper.
func lateRefused(t *testing.T, res pipeline.RoundResult, helper string) {
	t.Helper()
	if res.Outcome != pipeline.OutcomeRefused || res.Refusal == nil || res.Refusal.Role != "codex-judge" ||
		res.Refusal.Kind != agents.KindCodex || !strings.Contains(res.Refusal.Detail, helper) {
		t.Fatalf("result %+v (refusal %+v), want refused by the judge's session, naming its helper", res, res.Refusal)
	}
}

// A local round's Codex session whose helper refused after the session's
// last turn's end was read (no read of the round saw it) makes the round
// refused once its agents are closed: each local round has a registry of
// its own, so no later round's start could read its sessions, and the
// factory marks the task never for Codex from the refused result.
func TestALocalRoundsLateRefusalIsReadAtItsEnd(t *testing.T) {
	const (
		sid    = "019a0c0d-0000-7000-8000-0000000000b1"
		helper = "019a0c0d-0000-7000-8000-0000000000b2"
	)
	d, _ := localFixture(t, cleanResult)
	res, err := lateRound(context.Background(), t, d, sid, helper, func(context.Context, *app.App) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lateRefused(t, res, helper)
}

// A late refusal wins over the round's error (the T6 fix-1 review's P2-2):
// a refused round is not a failed one, so a round that ended in an error
// (a reviewer's stage failed) or that the daemon's stop cut answers the
// refusal and no error, and the factory marks the task never for Codex
// rather than running the round again on Codex, in a registry no read of
// the old round's sessions reaches.
func TestALateRefusalWinsOverTheRoundsError(t *testing.T) {
	const (
		sid    = "019a0c0d-0000-7000-8000-0000000000c1"
		helper = "019a0c0d-0000-7000-8000-0000000000c2"
	)
	t.Run("an error round", func(t *testing.T) {
		d, _ := localFixture(t, cleanResult)
		res, err := lateRound(context.Background(), t, d, sid, helper, func(context.Context, *app.App) (pipeline.RoundResult, error) {
			return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Error: "pipeline: claude-review failed"}, errors.New("pipeline: claude-review failed")
		})
		if err != nil {
			t.Fatalf("err = %v, want none: the round was refused", err)
		}
		lateRefused(t, res, helper)
	})
	t.Run("a round the daemon's stop cut", func(t *testing.T) {
		d, _ := localFixture(t, cleanResult)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		res, err := lateRound(ctx, t, d, sid, helper, func(ctx context.Context, _ *app.App) (pipeline.RoundResult, error) {
			cancel()
			return pipeline.RoundResult{Outcome: pipeline.OutcomeStopped}, ctx.Err()
		})
		if err != nil {
			t.Fatalf("err = %v, want none: the round was refused", err)
		}
		lateRefused(t, res, helper)
	})
}

// A local round whose Codex sessions cannot be read at its end holds an
// unknown refusal, never a clean result (the T6 fix-1 review's P3-6):
// runLocalRound answers a *RefusalUnknownError whatever the round ended
// with, and RunLocal answers it as RefusalUnknown, an error outcome with
// nothing of the round read, also at the daemon's stop, so the factory
// records it and stops the work rather than run it again on Codex.
func TestALocalRoundWhoseSessionsCannotBeReadHoldsAnUnknownRefusal(t *testing.T) {
	const (
		sid    = "019a0c0d-0000-7000-8000-0000000000d1"
		helper = "019a0c0d-0000-7000-8000-0000000000d2"
	)
	for _, ended := range []string{pipeline.OutcomeDryRun, pipeline.OutcomeError} {
		t.Run("runLocalRound, a round that ended "+ended, func(t *testing.T) {
			d, _ := localFixture(t, cleanResult)
			res, err := lateRound(context.Background(), t, d, sid, helper, func(_ context.Context, a *app.App) (pipeline.RoundResult, error) {
				if err := a.Store.Close(); err != nil { // the round's registry, unreadable at its end
					t.Fatal(err)
				}
				if ended == pipeline.OutcomeError {
					return pipeline.RoundResult{Outcome: ended}, errors.New("pipeline: claude-review failed")
				}
				return pipeline.RoundResult{Outcome: ended}, nil
			})
			if _, ok := errors.AsType[*RefusalUnknownError](err); !ok || res.Outcome == pipeline.OutcomeRefused {
				t.Fatalf("runLocalRound = %+v, %v; want a *RefusalUnknownError", res, err)
			}
		})
	}
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "RunLocal", true: "RunLocal at the daemon's stop"}[stop], func(t *testing.T) {
			d, _ := localFixture(t, cleanResult)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.localRound = func(context.Context, *config.Config, paths.Layout, string, engine.LocalRound) (pipeline.RoundResult, error) {
				if stop {
					cancel()
				}
				return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun, ReportDir: t.TempDir()}, &RefusalUnknownError{Err: errors.New("database is locked")}
			}
			out, err := RunLocal(ctx, d, localCase(t, 1))
			if err != nil || out.Outcome != pipeline.OutcomeError || !strings.Contains(out.RefusalUnknown, "database is locked") ||
				out.ResultFile != "" || out.Verdict != "" {
				t.Fatalf("RunLocal = %+v, %v; want an unknown refusal, an error outcome, nothing of the round read, no error", out, err)
			}
		})
	}
}

// RunLocal answers a refused round as refused whatever error comes with it,
// the stop's too (the T6 fix-1 review's P2-2): the factory acts on the
// outcome, and runs an error round again on Codex.
func TestRunLocalAnswersARefusedRoundAsRefusedWhateverItsError(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "an error", true: "the daemon's stop"}[stop], func(t *testing.T) {
			d, _ := localFixture(t, cleanResult)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.localRound = func(context.Context, *config.Config, paths.Layout, string, engine.LocalRound) (pipeline.RoundResult, error) {
				ref := pipeline.Refusal{Role: "codex-judge", Kind: agents.KindCodex, RunID: "r-9", Detail: "helper agent x: flagged"}
				res := pipeline.RoundResult{Outcome: pipeline.OutcomeRefused, Refusal: &ref, Error: ref.Sentence()}
				if stop {
					cancel()
					return res, ctx.Err()
				}
				return res, errors.New("pipeline: claude-review failed")
			}
			out, err := RunLocal(ctx, d, localCase(t, 1))
			if err != nil || out.Outcome != pipeline.OutcomeRefused || out.Refused != agents.KindCodex || out.RefusedRole != "codex-judge" ||
				out.RefusedRun != "r-9" {
				t.Fatalf("RunLocal = %+v, %v; want refused by Codex's judge, no error", out, err)
			}
		})
	}
}
