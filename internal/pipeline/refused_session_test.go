package pipeline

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
	"github.com/zhuravel/magnum/internal/store"
)

// The Codex session ids of the T6 review's probe A: the judge's session,
// its helper, and the helper's own helper, which refuses.
const (
	probeSession = "019a0c0d-0000-7000-8000-0000000000a1"
	probeHelper  = "019a0c0d-0000-7000-8000-0000000000a2"
	probeNested  = "019a0c0d-0000-7000-8000-0000000000a3"
)

// writeRollout writes the rollout of Codex thread id under home, started
// at at, one JSON line per event.
func writeRollout(t *testing.T, home, id string, at time.Time, lines ...map[string]any) {
	t.Helper()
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
	name := "rollout-" + at.Format("2006-01-02T15-04-05") + "-" + id + ".jsonl"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rolloutStamp is a rollout line's timestamp.
func rolloutStamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// rolloutMeta is a helper's first line, naming its parent thread.
func rolloutMeta(at time.Time, id, parent string) map[string]any {
	return map[string]any{"timestamp": rolloutStamp(at), "type": "session_meta", "payload": map[string]any{
		"id": id, "session_id": parent, "parent_thread_id": parent, "thread_source": "subagent"}}
}

// rolloutHelper is the item a thread's rollout records when it starts
// helper agent thread.
func rolloutHelper(at time.Time, thread string) map[string]any {
	return map[string]any{"timestamp": rolloutStamp(at), "type": "event_msg", "payload": map[string]any{
		"type": "item_completed", "turn_id": "t1",
		"item": map[string]any{"type": "SubAgentActivity", "id": "call_1", "kind": "started", "agent_thread_id": thread}}}
}

// rolloutEnd is a turn's end, with Codex's error info when info is set.
func rolloutEnd(at time.Time, msg, info string) map[string]any {
	payload := map[string]any{"type": "task_complete", "turn_id": "t1"}
	if info != "" {
		payload["error"] = map[string]any{"message": msg, "codex_error_info": info}
	}
	return map[string]any{"timestamp": rolloutStamp(at), "type": "event_msg", "payload": payload}
}

// The T6 review's probe A at the turn's end: the judge's helper agent
// started a helper of its own, which Codex refused within the judge's
// turn. The turn's error read (TurnError: the run's first-level helpers)
// finds nothing, so the judge's turn is read through the session's
// refusals too (agents' SessionRefusal, the helpers' helpers at any
// depth): the round ends refused though the judge posted its review, and
// the refusal names the nested helper.
func TestANestedHelpersRefusalWithinTheTurnEndsTheRound(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	e.ag.m = agents.New(agents.Deps{Store: e.st, Refusals: agents.RegistryReader(e.st), Config: e.cfg, Layout: e.layout, Clock: e.clock.Now, CodexHome: home})
	judge := e.sess[agents.RoleJudge]
	if err := e.st.UpdateSession(e.ctx, judge.ID, func(u *store.SessionUpdate) { u.Set("session_id", probeSession) }); err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	writeRollout(t, home, probeSession, now.Add(-time.Hour),
		map[string]any{"timestamp": rolloutStamp(now.Add(-time.Hour)), "type": "session_meta", "payload": map[string]any{"id": probeSession}},
		rolloutHelper(now.Add(10*time.Second), probeHelper), rolloutEnd(now.Add(time.Minute), "", ""))
	writeRollout(t, home, probeHelper, now.Add(10*time.Second), rolloutMeta(now.Add(10*time.Second), probeHelper, probeSession),
		rolloutHelper(now.Add(20*time.Second), probeNested), rolloutEnd(now.Add(50*time.Second), "", ""))
	writeRollout(t, home, probeNested, now.Add(20*time.Second), rolloutMeta(now.Add(20*time.Second), probeNested, probeHelper),
		rolloutEnd(now.Add(40*time.Second), "This content was flagged for possible cybersecurity risk.", agents.CodexCyberPolicy))
	e.ag.reads[agents.RoleJudge] = "Done.\n"
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(611, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	wantRefused(t, res, string(agents.RoleJudge), e.runOf(agents.RoleJudge, store.RunInitial).ID)
	if !strings.Contains(res.Refusal.Detail, "helper agent "+probeNested) {
		t.Errorf("refusal detail %q does not name the nested helper", res.Refusal.Detail)
	}
	if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
		t.Errorf("judge submits = %d, want 1", n)
	}
}

// startRefused is what the engine's start of the judge answers when one of
// the PR's Codex sessions holds a refusal (engine's prRefusal): nothing
// started.
func startRefused() error {
	return &agents.RefusedError{Session: 9, Role: string(agents.RoleJudge), End: helperRefusalError}
}

// A start of the judge, or the resume of the roles after a push's checkout,
// that finds a refusal in one of the PR's Codex sessions (the engine's
// read before a Codex session starts) ends the round refused, naming the
// refused session's role and its refusal: the own pass's restart, the
// candidates prompt's, and the switch to a pushed head.
func TestAStartThatFindsARefusalEndsTheRoundRefused(t *testing.T) {
	detail := "helper agent " + helperRefusalError.Helper + ": " + helperRefusalError.Message
	t.Run("the own pass's restart", func(t *testing.T) {
		e := newEnv(t)
		e.ag.behaviors[agents.RoleJudge] = []behavior{hang()}
		e.ag.hangs = map[agents.Role]bool{agents.RoleClaude: true} // at work until the round cuts it
		in, restarts := goneJudge(t, e, false, startRefused())
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		if res.Outcome != OutcomeRefused || res.Refusal == nil || res.Refusal.Role != string(agents.RoleJudge) || *restarts != 1 {
			t.Fatalf("result = %+v (restarts %d), want refused", res, *restarts)
		}
		if !strings.Contains(res.Refusal.Detail, helperRefusalError.Helper) {
			t.Errorf("refusal detail %q, want the helper named", res.Refusal.Detail)
		}
	})
	t.Run("the candidates prompt's restart", func(t *testing.T) {
		e := newEnv(t)
		in := e.input(KindInitial)
		e.ag.notReady[agents.RoleJudge] = 1
		in.RestartJudge = func(context.Context) error { return startRefused() }
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		judge := e.runOf(agents.RoleJudge, store.RunInitial)
		wantRefused(t, res, string(agents.RoleJudge), judge.ID)
		if res.Refusal.Detail != detail {
			t.Errorf("refusal detail %q, want %q", res.Refusal.Detail, detail)
		}
	})
	t.Run("a push's switch", func(t *testing.T) {
		e := newEnv(t)
		in := e.input(KindInitial)
		sw := e.withRestarts(&in, 2)
		sw.err = fmt.Errorf("resume %s after the checkout: %w", agents.RoleJudge, startRefused())
		e.ag.behaviors[agents.RoleClaude] = []behavior{pushThen(e, head2, writeReport("## old head\n")), writeReport("## new head\n")}
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		judge := e.runOf(agents.RoleJudge, store.RunInitial)
		wantRefused(t, res, string(agents.RoleJudge), judge.ID)
		if res.Refusal.Detail != detail {
			t.Errorf("refusal detail %q, want %q", res.Refusal.Detail, detail)
		}
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
}

// The T6 review's P3-6, the review side: a judge whose turn ended on its
// model's own limit is continued on a fallback model, after a /model
// switch. A switch into a Codex session that holds a refusal types nothing
// (agents.RefusedError) and ends the round refused, naming the judge's run,
// never a usage limit that pauses Codex.
func TestASwitchIntoARefusedCodexSessionEndsTheRoundRefused(t *testing.T) {
	e := newEnv(t)
	k := e.cfg.Kinds["codex"]
	k.SwitchModel, k.FallbackModels = "/model {model}", []string{"gpt-5"}
	e.cfg.Kinds["codex"] = k
	e.ag.switchErr = fmt.Errorf("agents: switch %s to gpt-5: %w", agents.RoleJudge,
		&agents.RefusedError{Session: e.sess[agents.RoleJudge].ID, Role: string(agents.RoleJudge), End: helperRefusalError})
	e.ag.behaviors[agents.RoleJudge] = []behavior{hitsLimit(fableLimitPane)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	wantRefused(t, res, string(agents.RoleJudge), e.runOf(agents.RoleJudge, store.RunInitial).ID)
	if res.Pause != nil {
		t.Errorf("pause = %+v, want none: a refusal is no usage limit", res.Pause)
	}
	if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
		t.Errorf("judge submits = %d, want the prompt alone", n)
	}
}

// The same for a reviewer: a switch into its session that holds a refusal
// fails its limited run as refused, and the round ends refused naming that
// run, never a usage limit. The reviewer is Claude's, whose pane the limit's
// words are: the fake's switch meets the refusal whatever the kind, and the
// call site maps the error.
func TestASwitchIntoARefusedReviewersSessionEndsTheRoundRefused(t *testing.T) {
	e := newEnv(t)
	e.ag.switchErr = fmt.Errorf("agents: switch %s to opus: %w", agents.RoleClaude,
		&agents.RefusedError{Session: e.sess[agents.RoleClaude].ID, Role: string(agents.RoleClaude), End: helperRefusalError})
	e.ag.behaviors[agents.RoleClaude] = []behavior{hitsLimit(fableLimitPane)}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(706, "COMMENTED", "COMMENT").behavior(t)}

	res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	run := e.runOf(agents.RoleClaude, store.RunInitial)
	if res.Outcome != OutcomeRefused || res.Refusal == nil || res.Refusal.Role != string(agents.RoleClaude) || res.Refusal.RunID != run.ID {
		t.Fatalf("result = %+v, want refused, naming %s's run %s", res, agents.RoleClaude, run.ID)
	}
	if res.Pause != nil {
		t.Errorf("pause = %+v, want none: a refusal is no usage limit", res.Pause)
	}
	wantRun(t, e.runOf(agents.RoleClaude, store.RunInitial), store.RunFailed, string(agents.HealthRefused))
	if runs := e.runsOf(agents.RoleClaude, store.RunContinue); len(runs) != 0 {
		t.Errorf("continuation runs = %+v, want none", runs)
	}
}
