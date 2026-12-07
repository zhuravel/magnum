package pipeline

import (
	"fmt"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// refusedText is what the agents manager answers for a text it did not
// type because role's Codex session holds a refusal (a helper agent's that
// outlived the session's last turn and refused after it).
func refusedText(role agents.Role) error {
	return fmt.Errorf("agents: submit r-1: %w", &agents.RefusedError{Session: 7, Role: string(role), End: helperRefusalError})
}

// codexReviewer has claude-review run on Codex, as a configured Codex
// reviewer would.
func (e *env) codexReviewer() {
	e.t.Helper()
	for i := range e.cfg.Roles {
		if e.cfg.Roles[i].Name == string(agents.RoleClaude) {
			e.cfg.Roles[i].Kind, e.cfg.Roles[i].Model = config.KindCodex, ""
			return
		}
	}
	e.t.Fatal("no claude-review role")
}

// A text the agents manager did not type into a role's Codex session,
// because the session holds a refusal no read had seen yet (the T4 fix-2
// review's P2-1, on the review side: a session resumed for a later round,
// or a time-up into a reviewer whose helper refused), ends the round
// refused as the turn's own refusal would: the round names the role and
// the run, the refusal names the helper, the run is abandoned as refused,
// and no other text follows (no nudge, no candidates prompt, no judge).
func TestATextARefusedCodexSessionTookNothingOfEndsTheRound(t *testing.T) {
	helper := func(t *testing.T, res RoundResult) {
		t.Helper()
		// The refusal's own words, as a turn's refusal gives them: the flag
		// shows them to you.
		if want := "helper agent " + helperRefusalError.Helper + ": " + helperRefusalError.Message; res.Refusal.Detail != want {
			t.Errorf("refusal detail %q, want %q", res.Refusal.Detail, want)
		}
	}
	t.Run("the judge's prompt", func(t *testing.T) {
		e := newEnv(t)
		e.ag.refuse[agents.RoleJudge] = refusedText(agents.RoleJudge)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		judge := e.runOf(agents.RoleJudge, store.RunInitial)
		wantRefused(t, res, string(agents.RoleJudge), judge.ID)
		helper(t, res)
		wantRun(t, judge, store.RunAbandoned, string(agents.HealthRefused))
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
			t.Errorf("judge submits = %d, want the one refused", n)
		}
	})
	t.Run("the own pass", func(t *testing.T) {
		e := newEnv(t)
		e.ag.refuse[agents.RoleJudge] = refusedText(agents.RoleJudge)
		e.ag.hangs = map[agents.Role]bool{agents.RoleClaude: true} // at work until the round cancels it
		res, err := e.r.RunRound(e.ctx, e.ownInput(KindInitial))
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		own := e.runOf(agents.RoleJudge, store.RunOwnPass)
		wantRefused(t, res, string(agents.RoleJudge), own.ID)
		helper(t, res)
		wantRun(t, own, store.RunAbandoned, string(agents.HealthRefused))
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 1 {
			t.Errorf("judge submits = %d, want the own pass alone", n)
		}
	})
	t.Run("a reviewer's prompt", func(t *testing.T) {
		e := newEnv(t)
		e.codexReviewer()
		e.ag.refuse[agents.RoleClaude] = refusedText(agents.RoleClaude)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		run := e.runOf(agents.RoleClaude, store.RunInitial)
		wantRefused(t, res, string(agents.RoleClaude), run.ID)
		helper(t, res)
		wantRun(t, run, store.RunAbandoned, string(agents.HealthRefused))
		if rep := res.Reports[agents.RoleClaude]; rep.Status != string(agents.HealthRefused) {
			t.Errorf("claude-review report = %+v, want refused", rep)
		}
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
	t.Run("a reviewer's time-up", func(t *testing.T) {
		e := newEnv(t)
		e.codexReviewer()
		e.ag.behaviors[agents.RoleClaude] = []behavior{hang()}
		e.ag.tellErr = refusedText(agents.RoleClaude)
		res, err := e.r.RunRound(e.ctx, e.input(KindInitial))
		if err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		run := e.runOf(agents.RoleClaude, store.RunInitial)
		wantRefused(t, res, string(agents.RoleClaude), run.ID)
		helper(t, res)
		wantRun(t, run, store.RunAbandoned, string(agents.HealthRefused))
		if n := len(e.ag.submitsFor(agents.RoleJudge)); n != 0 {
			t.Errorf("judge submits = %d, want none", n)
		}
	})
}
