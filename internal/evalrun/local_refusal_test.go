package evalrun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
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
		return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun}, up.PR, nil
	}
	layout := d.Layout
	layout.Scratch = t.TempDir()
	storetest.Seed(t, layout.DB())
	res, err := d.runLocalRound(context.Background(), d.Config, layout, "local-abcdef", engine.LocalRound{
		EvalCase: engine.EvalCase{Owner: "example", Repo: "widgets", Number: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != pipeline.OutcomeRefused || res.Refusal == nil || res.Refusal.Role != "codex-judge" ||
		res.Refusal.Kind != agents.KindCodex || !strings.Contains(res.Refusal.Detail, helper) {
		t.Fatalf("result %+v (refusal %+v), want refused by the judge's session, naming its helper", res, res.Refusal)
	}
}
